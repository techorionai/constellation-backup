package s3target

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/techorionai/constellation-backup/internal/domain"
	"github.com/techorionai/constellation-backup/internal/ports/target"
)

// memClient is a small in-memory S3 for the unit tests of the listing, the
// delete, and the manifest. The integration tests use a real store. The page
// size is 2 keys, so that each test uses the continuation token.
type memClient struct {
	client
	objects map[string][]byte
	puts    []string
	deletes []string
}

func newMem() *memClient { return &memClient{objects: map[string][]byte{}} }

const pageSize = 2

func (m *memClient) sortedKeys(prefix string) []string {
	var keys []string
	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func (m *memClient) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	prefix := aws.ToString(in.Prefix)
	keys := m.sortedKeys(prefix)
	delim := aws.ToString(in.Delimiter)
	out := &s3.ListObjectsV2Output{}
	if delim != "" {
		seen := map[string]bool{}
		for _, k := range keys {
			rest := strings.TrimPrefix(k, prefix)
			if i := strings.Index(rest, delim); i >= 0 {
				p := prefix + rest[:i+1]
				if !seen[p] {
					seen[p] = true
					out.CommonPrefixes = append(out.CommonPrefixes, types.CommonPrefix{Prefix: aws.String(p)})
				}
			}
		}
		return out, nil
	}
	start := 0
	if in.ContinuationToken != nil {
		for i, k := range keys {
			if k > aws.ToString(in.ContinuationToken) {
				start = i
				break
			}
			start = len(keys)
		}
	}
	end := min(start+pageSize, len(keys))
	for _, k := range keys[start:end] {
		out.Contents = append(out.Contents, types.Object{Key: aws.String(k)})
	}
	if end < len(keys) {
		out.IsTruncated = aws.Bool(true)
		out.NextContinuationToken = aws.String(keys[end-1])
	}
	return out, nil
}

func (m *memClient) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	for _, o := range in.Delete.Objects {
		delete(m.objects, aws.ToString(o.Key))
		m.deletes = append(m.deletes, aws.ToString(o.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (m *memClient) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	b, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.objects[aws.ToString(in.Key)] = b
	m.puts = append(m.puts, aws.ToString(in.Key))
	return &s3.PutObjectOutput{}, nil
}

func (m *memClient) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	b, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(b))}, nil
}

func (m *memClient) HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	return &s3.HeadBucketOutput{}, nil
}

func goodManifest(id string) domain.Manifest {
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	return domain.Manifest{
		FormatVersion: 1, ID: domain.SetID(id), StartedAt: now, FinishedAt: now,
		CLIVersion: "t", ServerVersion: "18.7", PgDumpVersion: "pg_dump (PostgreSQL) 18.7",
		Databases: []domain.DatabaseEntry{{Name: "aa", File: "aa.dump", SHA256: "x", Owner: "o", Status: domain.StatusOK}},
	}
}

// P2U16: the list returns the set IDs under the prefix and ignores other keys.
func TestP2U16_List(t *testing.T) {
	m := newMem()
	for _, k := range []string{
		"prod/20261202T020000Z/manifest.json",
		"prod/20261201T020000Z/aa.dump",
		"prod/.constellation-backup-check",
		"prod/notaset/file",
		"other/20261203T020000Z/manifest.json",
		"20261204T020000Z/manifest.json",
	} {
		m.objects[k] = []byte("x")
	}
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "prod"})
	ids, err := tgt.List(context.Background())
	if err != nil || len(ids) != 2 || ids[0] != "20261201T020000Z" || ids[1] != "20261202T020000Z" {
		t.Fatalf("ids %v, err %v", ids, err)
	}
	empty := newWithClient(m, Config{Bucket: "b"})
	ids, err = empty.List(context.Background())
	if err != nil || len(ids) != 1 || ids[0] != "20261204T020000Z" {
		t.Fatalf("empty prefix: ids %v, err %v", ids, err)
	}
}

// The manifest is the marker of a complete set (decision D7 of plan 002).
func TestP2_ManifestStates(t *testing.T) {
	ctx := context.Background()
	m := newMem()
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "p"})
	m.objects["p/20261201T020000Z/aa.dump"] = []byte("data")
	if err := tgt.WriteManifest(ctx, goodManifest("20261202T020000Z")); err != nil {
		t.Fatal(err)
	}
	bad := goodManifest("20261203T020000Z")
	bad.FormatVersion = 3
	m.objects["p/20261203T020000Z/manifest.json"] = []byte(`{"formatVersion":3}`)
	sets, err := target.LoadSets(ctx, tgt)
	if err != nil || len(sets) != 3 {
		t.Fatalf("sets %v, err %v", sets, err)
	}
	want := map[domain.SetID]domain.SetState{
		"20261201T020000Z": domain.StateIncomplete,
		"20261202T020000Z": domain.StateComplete,
		"20261203T020000Z": domain.StateIncomplete,
	}
	for _, s := range sets {
		if s.State != want[s.ID] {
			t.Errorf("set %s state %s, want %s", s.ID, s.State, want[s.ID])
		}
	}
	if _, err := tgt.ReadManifest(ctx, "20261203T020000Z"); !errors.Is(err, target.ErrNoManifest) {
		t.Fatalf("err = %v", err)
	}
	// A manifest with the wrong ID is not valid.
	m.objects["p/20261204T020000Z/manifest.json"] = m.objects["p/20261202T020000Z/manifest.json"]
	if _, err := tgt.ReadManifest(ctx, "20261204T020000Z"); !errors.Is(err, target.ErrNoManifest) {
		t.Fatalf("wrong id: err = %v", err)
	}
}

// DeleteSet deletes all objects of the set, in more than one page, and no
// object of another set.
func TestP2_DeleteSet(t *testing.T) {
	m := newMem()
	for _, f := range []string{"a.dump", "b.dump", "c.dump", "d.dump", "manifest.json"} {
		m.objects["p/20261201T020000Z/"+f] = []byte("x")
	}
	m.objects["p/20261202T020000Z/manifest.json"] = []byte("x")
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "p"})
	if err := tgt.DeleteSet(context.Background(), "20261201T020000Z"); err != nil {
		t.Fatal(err)
	}
	if len(m.objects) != 1 || m.objects["p/20261202T020000Z/manifest.json"] == nil {
		t.Fatalf("objects left: %v", m.sortedKeys(""))
	}
}

// Check writes and deletes the check object, under the prefix.
func TestP2U12_Check(t *testing.T) {
	m := newMem()
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "p"})
	if err := tgt.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(m.puts) != 1 || m.puts[0] != "p/.constellation-backup-check" || len(m.objects) != 0 {
		t.Fatalf("puts %v, objects %v", m.puts, m.sortedKeys(""))
	}
}

func TestP2_OpenMissing(t *testing.T) {
	tgt := newWithClient(newMem(), Config{Bucket: "b"})
	_, err := tgt.Open(context.Background(), "20261201T020000Z", "aa.dump")
	if !errors.Is(err, domain.ErrNotFound) || !strings.Contains(err.Error(), "bucket b") {
		t.Fatalf("err = %v", err)
	}
}

// R5: an aborted writer does not make an object. A closed writer does.
func TestR5_AbortedUploadMakesNoObject(t *testing.T) {
	m := newMem()
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "p"})
	w, err := tgt.Create(context.Background(), "20260101T000000Z", "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("partial"))
	a, ok := w.(interface{ CloseWithError(error) error })
	if !ok {
		t.Fatal("the writer cannot abort")
	}
	_ = a.CloseWithError(errors.New("dump failed"))
	_ = w.Close()
	if len(m.puts) != 0 {
		t.Fatalf("puts after an abort: %v", m.puts)
	}

	w, err = tgt.Create(context.Background(), "20260101T000000Z", "b.dump")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("whole"))
	if err := w.Close(); err != nil || len(m.puts) != 1 {
		t.Fatalf("close: %v, puts %v", err, m.puts)
	}
}

// R6: a stopped context ends the upload goroutine, so Close does not block.
func TestR6_ContextStopsUpload(t *testing.T) {
	m := newMem()
	tgt := newWithClient(m, Config{Bucket: "b", Prefix: "p"})
	ctx, cancel := context.WithCancel(context.Background())
	w, err := tgt.Create(ctx, "20260101T000000Z", "a.dump")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("partial"))
	cancel()
	time.Sleep(200 * time.Millisecond) // The stop reaches the pipe by a goroutine.
	done := make(chan struct{})
	go func() { _ = w.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocks after the context stops")
	}
	if len(m.puts) != 0 {
		t.Fatalf("puts after a stopped context: %v", m.puts)
	}
}
