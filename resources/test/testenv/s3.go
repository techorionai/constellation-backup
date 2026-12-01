//go:build integration

package testenv

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// MinIOImage is the S3-compatible store of the S3 tests. The tag is exact. The
// image minio/minio is not on Docker Hub any more, and the Quay image needs
// a login, so the tests use the archive of the Bitnami image. It gets no
// updates. The risk is low, because the image runs only in tests and holds no
// real data (decision D8 of plan 002). The AWS emulator MiniStack does not
// check the signature of a request (the integration tests of
// constellation-email), and the test I7 of plan 002 needs a refused secret key,
// so all S3 tests use MinIO.
const MinIOImage = "bitnamilegacy/minio:2025.7.23-debian-12-r5"

const (
	// S3AccessKey and S3SecretKey are the root credentials of the MinIO test
	// container.
	S3AccessKey = "backup-access-key"
	S3SecretKey = "backup-secret-key-0123456789"
	// S3Bucket is the bucket that MinIO makes for a test.
	S3Bucket = "constellation-backups"
	// S3Prefix is the prefix of the test target.
	S3Prefix = "prod"
	// S3Region is the region of the test target.
	S3Region = "us-east-1"
	// ConfigDir is the folder of the config file in the image. The tests put
	// the secrets and the identity files in it.
	ConfigDir = "/etc/constellation-backup"
)

// S3 is a MinIO container on the network of an Env.
type S3 struct {
	t     testing.TB
	ctr   testcontainers.Container
	Alias string
	// Client works with the bucket from the test process.
	Client *s3.Client
}

// Endpoint returns the URL of the store for the CLI container.
func (s *S3) Endpoint() string { return "http://" + s.Alias + ":9000" }

// MinIO starts a MinIO container with the network alias alias. It makes the
// bucket S3Bucket.
func (e *Env) MinIO(alias string) *S3 {
	e.t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          MinIOImage,
			Env:            map[string]string{"MINIO_ROOT_USER": S3AccessKey, "MINIO_ROOT_PASSWORD": S3SecretKey},
			ExposedPorts:   []string{"9000/tcp"},
			Networks:       []string{e.Net.Name},
			NetworkAliases: map[string][]string{e.Net.Name: {alias}},
			WaitingFor:     wait.ForHTTP("/minio/health/ready").WithPort("9000/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if ctr != nil {
		e.t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	}
	if err != nil {
		e.t.Fatalf("start minio: %v", err)
	}
	s := &S3{t: e.t, ctr: ctr, Alias: alias}
	s.connect()
	if _, err := s.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(S3Bucket)}); err != nil {
		e.t.Fatalf("make the bucket: %v", err)
	}
	return s
}

// HostEndpoint returns the URL of the store for the test process. The port
// changes after a restart of the container.
func (s *S3) HostEndpoint() string {
	s.t.Helper()
	ctx := context.Background()
	host, err := s.ctr.Host(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	port, err := s.ctr.MappedPort(ctx, "9000/tcp")
	if err != nil {
		s.t.Fatal(err)
	}
	return "http://" + net.JoinHostPort(host, port.Port())
}

func (s *S3) connect() {
	s.t.Helper()
	s.Client = s3.New(s3.Options{
		Region:       S3Region,
		BaseEndpoint: aws.String(s.HostEndpoint()),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(S3AccessKey, S3SecretKey, ""),
	})
}

// Stop stops the container, as a failure of the store.
func (s *S3) Stop() {
	s.t.Helper()
	d := 10 * time.Second
	if err := s.ctr.Stop(context.Background(), &d); err != nil {
		s.t.Fatalf("stop minio: %v", err)
	}
}

// Restart starts the stopped container again. The data stays.
func (s *S3) Restart() {
	s.t.Helper()
	ctx := context.Background()
	if err := s.ctr.Start(ctx); err != nil {
		s.t.Fatalf("start minio again: %v", err)
	}
	s.connect()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if _, err := s.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(S3Bucket)}); err == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.t.Fatal("minio is not ready after the restart")
}

// Keys returns the keys of the bucket that start with prefix.
func (s *S3) Keys(prefix string) []string {
	s.t.Helper()
	var keys []string
	in := &s3.ListObjectsV2Input{Bucket: aws.String(S3Bucket), Prefix: aws.String(prefix)}
	for {
		out, err := s.Client.ListObjectsV2(context.Background(), in)
		if err != nil {
			s.t.Fatalf("list the bucket: %v", err)
		}
		for _, o := range out.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
		if !aws.ToBool(out.IsTruncated) {
			return keys
		}
		in.ContinuationToken = out.NextContinuationToken
	}
}

// OpenUploads returns the number of open multipart uploads.
func (s *S3) OpenUploads() (int, error) {
	out, err := s.Client.ListMultipartUploads(context.Background(), &s3.ListMultipartUploadsInput{Bucket: aws.String(S3Bucket)})
	if err != nil {
		return 0, err
	}
	return len(out.Uploads), nil
}

// SetIDs returns the IDs of the sets under S3Prefix.
func (s *S3) SetIDs() []string {
	s.t.Helper()
	seen := map[string]bool{}
	var ids []string
	for _, k := range s.Keys(S3Prefix + "/") {
		rest := strings.TrimPrefix(k, S3Prefix+"/")
		if id, _, ok := strings.Cut(rest, "/"); ok && setID.MatchString(id) && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// ImageAt builds the image of an earlier version from a Git ref of the
// repository, for the tests of the compatibility with that version. It uses the
// tag from the local clone. If the clone has no such tag, it fetches the tag.
func ImageAt(t testing.TB, ref string) string {
	t.Helper()
	root := repoRoot(t)
	ctx := context.Background()
	git := func(args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).CombinedOutput() //nolint:gosec // A test.
	}
	if _, err := git("rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		if out, err := git("fetch", "--depth=1", "origin", "tag", ref); err != nil {
			t.Fatalf("the ref %s is not in the clone and git fetch failed: %v: %s", ref, err, out)
		}
	}
	tag := "constellation-backup-" + strings.ReplaceAll(ref, ".", "-") + ":test"
	archive := exec.CommandContext(ctx, "git", "-C", root, "archive", "--format=tar", ref) //nolint:gosec // A test.
	var tarball, archiveErr bytes.Buffer
	archive.Stdout, archive.Stderr = &tarball, &archiveErr
	if err := archive.Run(); err != nil {
		t.Fatalf("git archive %s: %v: %s", ref, err, archiveErr.String())
	}
	build := exec.CommandContext(ctx, "docker", "build", "-t", tag, "--build-arg", "VERSION="+ref, "-") //nolint:gosec // A test.
	build.Stdin = &tarball
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("docker build of %s: %v: %s", ref, err, out)
	}
	return tag
}

// Exec runs a command in a started container and returns its exit code and
// output.
func Exec(t testing.TB, c testcontainers.Container, cmd ...string) Result {
	t.Helper()
	code, r, err := c.Exec(context.Background(), cmd, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("exec %v: %v", cmd, err)
	}
	var b bytes.Buffer
	if r != nil {
		_, _ = b.ReadFrom(r)
	}
	return Result{Code: code, Out: b.String()}
}

// Logs returns the log of a started container.
func Logs(t testing.TB, c testcontainers.Container) string {
	t.Helper()
	r, err := c.Logs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	_, _ = b.ReadFrom(r)
	return b.String()
}

// Stop sends SIGTERM to a started container, waits up to d, and returns the
// exit code.
func Stop(t testing.TB, c testcontainers.Container, d time.Duration) int {
	t.Helper()
	ctx := context.Background()
	if err := c.Stop(ctx, &d); err != nil {
		t.Fatalf("stop: %v", err)
	}
	state, err := c.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return state.ExitCode
}

// S3Target returns the target block of a config file for the S3 store.
func S3Target(s *S3, extra string) string {
	return fmt.Sprintf(`target:
  type: s3
  bucket: %s
  prefix: %s
  region: %s
  endpoint: %s
  usePathStyle: true
  partSize: 5MiB
  accessKeyIdFile: %s/s3_access_key_id
  secretAccessKeyFile: %s/s3_secret_access_key
%s`, S3Bucket, S3Prefix, S3Region, s.Endpoint(), ConfigDir, ConfigDir, extra)
}

// S3Files returns the secret files of the S3 target with the given secret key.
func S3Files(secretKey string) map[string]string {
	return map[string]string{
		ConfigDir + "/s3_access_key_id":     S3AccessKey,
		ConfigDir + "/s3_secret_access_key": secretKey,
	}
}
