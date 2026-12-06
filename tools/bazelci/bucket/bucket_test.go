package bucket_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/bucket/bucketfake"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// testBucket is the stand-in's bucket name: no bucket of any deployment.
const testBucket = "legion-cache-test"

// startBucket serves a stand-in and answers it with a GCS client that reaches it through
// STORAGE_EMULATOR_HOST, as the upload's own client does in the upload's tests.
func startBucket(t *testing.T) (*bucketfake.Server, *bucket.GCS) {
	t.Helper()
	fake := bucketfake.New(testBucket)
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(srv.URL, "http://"))
	rec, err := bucket.NewRecorder(filepath.Join(t.TempDir(), "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	g, err := bucket.NewGCS(context.Background(), testBucket, "", rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return fake, g
}

// TestLayoutMatchesBazelRemoteFixture holds the names of the layout to the objects a real
// bazel-remote --storage_mode=uncompressed wrote for one build (testdata/bazel-remote-bucket): each
// ac/<hash> is an action-cache entry the reader reads, each cas/<hash> a blob whose SHA-256 is
// its name, and each blob an entry names is among them.
func TestLayoutMatchesBazelRemoteFixture(t *testing.T) {
	dir := filepath.Join("..", "testdata", "bazel-remote-bucket")
	data, err := os.ReadFile(filepath.Join(dir, "objects.json"))
	if err != nil {
		t.Fatal(err)
	}
	var objects []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &objects); err != nil {
		t.Fatal(err)
	}
	cas := map[string]bool{}
	entries := map[string]*bucket.ActionResult{}
	for _, o := range objects {
		body, err := os.ReadFile(filepath.Join(dir, "objects", filepath.FromSlash(o.Name)))
		if err != nil {
			t.Fatal(err)
		}
		kind, hash, ok := strings.Cut(o.Name, "/")
		switch {
		case !ok:
			t.Fatalf("object %s has no kind/hash name", o.Name)
		case kind == "cas":
			if got := bucket.Shared.CAS(hash); got != o.Name {
				t.Errorf("Shared.CAS(%s) = %s, and bazel-remote wrote %s", hash, got, o.Name)
			}
			if got := "scratch/" + o.Name; bucket.Scratch.CAS(hash) != got {
				t.Errorf("Scratch.CAS(%s) = %s, want %s", hash, bucket.Scratch.CAS(hash), got)
			}
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != hash {
				t.Errorf("blob %s holds bytes whose SHA-256 is %x", o.Name, sum)
			}
			cas[hash] = true
		case kind == "ac":
			if got := bucket.Shared.AC(hash); got != o.Name {
				t.Errorf("Shared.AC(%s) = %s, and bazel-remote wrote %s", hash, got, o.Name)
			}
			if got := "scratch/" + o.Name; bucket.Scratch.AC(hash) != got {
				t.Errorf("Scratch.AC(%s) = %s, want %s", hash, bucket.Scratch.AC(hash), got)
			}
			a, err := bucket.ParseActionResult(body)
			if err != nil {
				t.Fatalf("entry %s: %v", o.Name, err)
			}
			entries[o.Name] = a
		default:
			t.Errorf("object %s is neither ac/ nor cas/", o.Name)
		}
	}
	if len(entries) == 0 || len(cas) == 0 {
		t.Fatalf("the fixture holds %d entries and %d blobs", len(entries), len(cas))
	}
	for name, a := range entries {
		var named []bucket.Digest
		for _, f := range a.Files {
			named = append(named, f.Digest)
		}
		for _, d := range a.Directories {
			named = append(named, d.TreeDigest)
		}
		for _, d := range []*bucket.Digest{a.StdoutDigest, a.StderrDigest} {
			if d != nil {
				named = append(named, *d)
			}
		}
		for _, d := range named {
			if d.Hash != execlog.EmptySHA256 && !cas[d.Hash] {
				t.Errorf("entry %s names the blob %s, which bazel-remote did not write", name, d.Hash)
			}
		}
	}
}

// TestConditionalCreateRefusesAPassOverAFailure is R5's write rule through Cloud Storage's client:
// a failure written over an entry stays when a pass is then created for the same digest, and the
// create answers ErrExists (412) and changes no generation.
func TestConditionalCreateRefusesAPassOverAFailure(t *testing.T) {
	ctx := context.Background()
	fake, g := startBucket(t)
	name := bucket.Shared.AC(strings.Repeat("ab", 32))
	pass := []byte("a pass entry")
	failure := bucket.FailureEntry(1)

	if err := g.Create(ctx, name, bucket.Bytes(pass), bucket.Meta{Kind: bucket.KindPass, Run: 1, Attempt: 1}); err != nil {
		t.Fatalf("create of the first pass: %v", err)
	}
	if err := g.Put(ctx, name, bucket.Bytes(failure), bucket.Meta{Kind: bucket.KindFailure, Run: 2, Attempt: 2}); err != nil {
		t.Fatalf("the failure over the pass: %v", err)
	}
	before, ok := fake.Object(name)
	if !ok || !bytes.Equal(before.Data, failure) {
		t.Fatalf("after the failure the entry holds %q, want the failure entry", before.Data)
	}
	err := g.Create(ctx, name, bucket.Bytes(pass), bucket.Meta{Kind: bucket.KindPass, Run: 3, Attempt: 1})
	if !errors.Is(err, bucket.ErrExists) {
		t.Fatalf("the create of a pass over the failure answered %v, want ErrExists", err)
	}
	after, _ := fake.Object(name)
	if !bytes.Equal(after.Data, failure) || after.Generation != before.Generation {
		t.Errorf("the pass changed the entry: %q at generation %d, was the failure at %d", after.Data, after.Generation, before.Generation)
	}
	if after.Metadata[bucket.MetaKind] != string(bucket.KindFailure) || !after.CustomTime.IsZero() {
		t.Errorf("the entry's metadata %v and customTime %v, want a failure's with no customTime", after.Metadata, after.CustomTime)
	}
	a, err := bucket.ParseActionResult(after.Data)
	if err != nil || a.ExitCode != 1 || len(a.Paths()) != 0 {
		t.Errorf("the failure entry reads as %+v (%v), want exit code 1 and no output", a, err)
	}
}
