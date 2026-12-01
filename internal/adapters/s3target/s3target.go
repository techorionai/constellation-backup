// Package s3target is the target adapter for S3-compatible storage (decisions
// D6 and D7 of plan 002).
package s3target

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

const (
	manifestFile = "manifest.json"
	// checkKey is the name of the object that Check writes and deletes.
	checkKey = ".constellation-backup-check"
	// deleteBatch is the largest number of keys of one DeleteObjects call.
	deleteBatch = 1000
	// uploadConcurrency is the number of parts that one upload sends at the
	// same time. The memory of one upload is about this number times the part
	// size.
	uploadConcurrency = 2
)

// Config is the setting of the target.
type Config struct {
	Bucket       string
	Prefix       string
	Region       string
	Endpoint     string
	UsePathStyle bool
	// PartSize is the size of a part of a multipart upload in bytes.
	PartSize int64
	// AccessKeyID and SecretAccessKey are the static credentials. If both are
	// empty, the default AWS credential chain applies.
	AccessKeyID     string
	SecretAccessKey string
}

// client is the part of the S3 client that the target uses.
type client interface {
	manager.UploadAPIClient
	manager.DownloadAPIClient
	HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, opts ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// Target stores sets in an S3 bucket.
type Target struct {
	c        client
	bucket   string
	prefix   string
	partSize int64
}

var (
	_ target.Target  = (*Target)(nil)
	_ target.Checker = (*Target)(nil)
)

// New makes a target. It makes no request.
func New(ctx context.Context, cfg Config) (*Target, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.Region)}
	if cfg.AccessKeyID != "" || cfg.SecretAccessKey != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load the AWS config: %w", err)
	}
	c := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = cfg.UsePathStyle
		// Many S3-compatible stores do not accept the default checksum
		// headers of a new SDK.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	return newWithClient(c, cfg), nil
}

func newWithClient(c client, cfg Config) *Target {
	return &Target{c: c, bucket: cfg.Bucket, prefix: cfg.Prefix, partSize: cfg.PartSize}
}

// wrap adds the bucket name to an error. It never adds a credential.
func (t *Target) wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("s3 %s in bucket %s: %w", op, t.bucket, err)
}

// base returns the key prefix of all sets, with a trailing /. It is empty if
// the prefix is empty.
func (t *Target) base() string {
	if t.prefix == "" {
		return ""
	}
	return t.prefix + "/"
}

// setPrefix returns the key prefix of a set, with a trailing /.
func (t *Target) setPrefix(id domain.SetID) (string, error) {
	if !domain.ValidSetID(string(id)) {
		return "", fmt.Errorf("set ID %q is not valid", id)
	}
	return t.base() + string(id) + "/", nil
}

// objectKey returns the key of a file of a set (decision D7 of plan 002).
func (t *Target) objectKey(id domain.SetID, file string) (string, error) {
	p, err := t.setPrefix(id)
	if err != nil {
		return "", err
	}
	if !domain.ValidFileName(file) {
		return "", fmt.Errorf("file name %q is not valid", file)
	}
	return p + file, nil
}

func isNotFound(err error) bool {
	var nsk *types.NoSuchKey
	var nf *types.NotFound
	if errors.As(err, &nsk) || errors.As(err, &nf) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return true
		}
	}
	return false
}

// List returns the IDs of the sets. A set is a common prefix under the prefix
// of the target. Other keys and other names are ignored.
func (t *Target) List(ctx context.Context) ([]domain.SetID, error) {
	var ids []domain.SetID
	in := &s3.ListObjectsV2Input{Bucket: aws.String(t.bucket), Delimiter: aws.String("/")}
	if b := t.base(); b != "" {
		in.Prefix = aws.String(b)
	}
	for {
		out, err := t.c.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, t.wrap("list", err)
		}
		for _, cp := range out.CommonPrefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(cp.Prefix), t.base()), "/")
			if domain.ValidSetID(name) {
				ids = append(ids, domain.SetID(name))
			}
		}
		if !aws.ToBool(out.IsTruncated) || out.NextContinuationToken == nil {
			break
		}
		in.ContinuationToken = out.NextContinuationToken
	}
	sort.Slice(ids, func(i, j int) bool { return domain.CompareIDs(ids[i], ids[j]) < 0 })
	return ids, nil
}

// Create opens a new file of a set. The writer sends a multipart upload. The
// data goes to the store while the caller writes, so no temporary file is
// needed. Close ends the upload. If the upload fails, the upload manager
// calls AbortMultipartUpload. The caller must call Close, or CloseWithError to
// abort the upload. If the context stops, the upload ends with an error, so the
// upload goroutine does not block.
func (t *Target) Create(ctx context.Context, id domain.SetID, file string) (io.WriteCloser, error) {
	key, err := t.objectKey(id, file)
	if err != nil {
		return nil, err
	}
	uctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	// Decision D6 of plan 002 names the upload manager. The package is marked as
	// deprecated, but it still streams a body that has no size.
	up := manager.NewUploader(t.c, func(u *manager.Uploader) { //nolint:staticcheck // See above.
		u.PartSize = t.partSize
		u.Concurrency = uploadConcurrency
	})
	w := &uploadWriter{pw: pw, done: make(chan struct{}), cancel: cancel, wrap: t.wrap}
	// A stopped context ends the pipe, so the upload goroutine does not wait for
	// a caller that does not call Close.
	stop := context.AfterFunc(uctx, func() { _ = pr.CloseWithError(uctx.Err()) })
	go func() {
		_, err := up.Upload(uctx, //nolint:staticcheck // See above.
			&s3.PutObjectInput{Bucket: aws.String(t.bucket), Key: aws.String(key), Body: pr})
		// A failed upload makes the next Write fail.
		_ = pr.CloseWithError(err)
		stop()
		w.err = err
		close(w.done)
	}()
	return w, nil
}

type uploadWriter struct {
	pw     *io.PipeWriter
	done   chan struct{}
	err    error // Set before done is closed.
	cancel context.CancelFunc
	wrap   func(string, error) error
}

func (w *uploadWriter) Write(p []byte) (int, error) { return w.pw.Write(p) }

// Close ends the stream and waits for the end of the upload.
func (w *uploadWriter) Close() error {
	_ = w.pw.Close()
	<-w.done
	w.cancel()
	return w.wrap("upload", w.err)
}

// CloseWithError aborts the upload. The store gets no complete object, because
// the upload manager sees an error in the stream and calls
// AbortMultipartUpload. It waits for the end of the upload.
func (w *uploadWriter) CloseWithError(cause error) error {
	if cause == nil {
		cause = errors.New("the upload is aborted")
	}
	_ = w.pw.CloseWithError(cause)
	<-w.done
	w.cancel()
	return nil
}

// DeleteFile deletes one file of a set. A missing file is not an error.
func (t *Target) DeleteFile(ctx context.Context, id domain.SetID, file string) error {
	key, err := t.objectKey(id, file)
	if err != nil {
		return err
	}
	return t.deleteKeys(ctx, []string{key})
}

func (t *Target) deleteKeys(ctx context.Context, keys []string) error {
	for len(keys) > 0 {
		n := min(len(keys), deleteBatch)
		ids := make([]types.ObjectIdentifier, 0, n)
		for _, k := range keys[:n] {
			ids = append(ids, types.ObjectIdentifier{Key: aws.String(k)})
		}
		out, err := t.c.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(t.bucket),
			Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return t.wrap("delete", err)
		}
		if len(out.Errors) > 0 {
			e := out.Errors[0]
			return t.wrap("delete", fmt.Errorf("%d keys failed, the first is %s: %s", len(out.Errors), aws.ToString(e.Key), aws.ToString(e.Code)))
		}
		keys = keys[n:]
	}
	return nil
}

// Open opens a file of a set for reading.
func (t *Target) Open(ctx context.Context, id domain.SetID, file string) (io.ReadCloser, error) {
	key, err := t.objectKey(id, file)
	if err != nil {
		return nil, err
	}
	out, err := t.c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(t.bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return nil, t.wrap("get", fmt.Errorf("%w: %s", domain.ErrNotFound, key))
		}
		return nil, t.wrap("get", err)
	}
	return out.Body, nil
}

// WriteManifest writes manifest.json. It is the last object of a set.
func (t *Target) WriteManifest(ctx context.Context, m domain.Manifest) error {
	key, err := t.objectKey(m.ID, manifestFile)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	_, err = t.c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(t.bucket), Key: aws.String(key),
		Body: bytes.NewReader(append(b, '\n')), ContentType: aws.String("application/json"),
	})
	return t.wrap("put", err)
}

// ReadManifest reads manifest.json.
func (t *Target) ReadManifest(ctx context.Context, id domain.SetID) (domain.Manifest, error) {
	var m domain.Manifest
	key, err := t.objectKey(id, manifestFile)
	if err != nil {
		return m, err
	}
	out, err := t.c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(t.bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return m, target.ErrNoManifest
		}
		return m, t.wrap("get", err)
	}
	defer out.Body.Close() //nolint:errcheck // A read-only body.
	// A manifest has no table data. The limit stops a wrong object.
	b, err := io.ReadAll(io.LimitReader(out.Body, 64<<20))
	if err != nil {
		return m, t.wrap("get", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return domain.Manifest{}, fmt.Errorf("%w: %w", target.ErrNoManifest, err)
	}
	if err := m.Validate(); err != nil {
		return domain.Manifest{}, fmt.Errorf("%w: %w", target.ErrNoManifest, err)
	}
	if m.ID != id {
		return domain.Manifest{}, fmt.Errorf("%w: the id does not match the key", target.ErrNoManifest)
	}
	return m, nil
}

// DeleteSet lists the objects of a set and deletes them.
func (t *Target) DeleteSet(ctx context.Context, id domain.SetID) error {
	prefix, err := t.setPrefix(id)
	if err != nil {
		return err
	}
	in := &s3.ListObjectsV2Input{Bucket: aws.String(t.bucket), Prefix: aws.String(prefix)}
	for {
		out, err := t.c.ListObjectsV2(ctx, in)
		if err != nil {
			return t.wrap("list", err)
		}
		keys := make([]string, 0, len(out.Contents))
		for _, o := range out.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
		if err := t.deleteKeys(ctx, keys); err != nil {
			return err
		}
		if !aws.ToBool(out.IsTruncated) || out.NextContinuationToken == nil {
			return nil
		}
		// The deleted keys are gone, so the next page starts at the token.
		in.ContinuationToken = out.NextContinuationToken
	}
}

// Check does HeadBucket, a PutObject of the check object, and a DeleteObjects
// of that object (decision D12 of plan 002).
func (t *Target) Check(ctx context.Context) error {
	if _, err := t.c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(t.bucket)}); err != nil {
		return t.wrap("head bucket", err)
	}
	key := t.base() + checkKey
	if _, err := t.c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(t.bucket), Key: aws.String(key), Body: bytes.NewReader([]byte("check\n")),
	}); err != nil {
		return t.wrap("put", err)
	}
	return t.deleteKeys(ctx, []string{key})
}
