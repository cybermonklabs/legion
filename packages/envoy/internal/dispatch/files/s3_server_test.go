package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/tests3"
)

// The store against a real S3-compatible server (tests3): the SDK's signing, its checksum
// header, the server's own 404 and NoSuchKey shapes, its checksum validation on read and its
// answers to a delete, none of which the loopback fake can vouch for. The backfill runs over it
// too, so a row's bytes make the whole trip: Postgres, the bucket, back through the verifying
// reader, and the row cleared.
func TestS3AgainstAnS3CompatibleServer(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (tests3.Start).
	if os.Getenv("DISPATCH_TEST_NO_CONTAINERS") == "1" {
		t.Skip("DISPATCH_TEST_NO_CONTAINERS=1: this box runs no test containers")
	}
	const bucket = "example-files-bucket"
	tests3.Start(t, bucket)
	t.Log("s3 test: tests3.Start returned")
	ctx := context.Background()
	store, err := files.NewS3(ctx, bucket)
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := store.Healthy(ctx); err != nil {
		t.Fatalf("Healthy: %v", err)
	}

	body := bytes.Repeat([]byte("seaweed "), 400_000) // 3.2 MB, past one TCP window and the SDK's buffers
	sha := files.SHA256(body)
	if err := store.Put(ctx, sha, "application/octet-stream; charset=binary", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Put(ctx, sha, "application/octet-stream", body); err != nil {
		t.Fatalf("second Put of the same bytes: %v", err)
	}
	object, err := store.Get(ctx, sha)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(object.Body)
	_ = object.Body.Close()
	if err != nil || object.Size != int64(len(body)) || !bytes.Equal(got, body) {
		t.Fatalf("Get read %d bytes (size %d, %v), want %d identical bytes", len(got), object.Size, err, len(body))
	}
	if _, err := store.Get(ctx, strings.Repeat("ab", 32)); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get of an absent hash: %v, want ErrNotFound", err)
	}
	// The server's own answers to a delete: an object put then deleted is gone, and a delete of a
	// key it no longer holds is a success. No row here forces a refused delete: the server runs
	// with no identities and takes every request, an anonymous one too (tests3.Start creates the
	// bucket with one), so no grant can be withheld; the fake's AccessDenied stands in for it
	// (TestFileDeleteS3).
	gone := []byte("a file a person deleted")
	goneSHA := files.SHA256(gone)
	if err := store.Put(ctx, goneSHA, "text/plain", gone); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Delete(ctx, goneSHA); err != nil {
		t.Fatalf("Delete of a stored object: %v", err)
	}
	if _, err := store.Get(ctx, goneSHA); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get after the delete: %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, goneSHA); err != nil {
		t.Fatalf("Delete of an object that is gone: %v, want nil", err)
	}
	// The server refuses a body that does not hash to the checksum the store sends with it.
	if err := store.Put(ctx, files.SHA256([]byte("other")), "text/plain", []byte("the bytes")); err == nil {
		t.Fatal("the server stored a body under a hash that is not its own")
	}

	// A row seeded as an upload before the store existed makes the whole trip and ends cleared,
	database := storetest.Open(t)
	t.Log("s3 test: storetest.Open returned")
	id := seedFileVersion(t, database, "trip", []byte("the whole trip"))
	report, err := files.BackfillRows(ctx, database.Pool, store, &strings.Builder{}, files.PassOptions{})
	if err != nil || report.Done != 1 || len(report.Failed) != 0 || rowBytes(t, database, id) != nil {
		t.Fatalf("BackfillRows over the server: %+v, %v, row cleared %t", report, err, rowBytes(t, database, id) == nil)
	}
	if report, err := files.VerifyRows(ctx, database.Pool, store, &strings.Builder{}, files.PassOptions{}); err != nil || report.Done != 1 || len(report.Failed) != 0 {
		t.Fatalf("VerifyRows over the server: %+v, %v", report, err)
	}
	if report, err := files.RestoreRows(ctx, database.Pool, store, &strings.Builder{}, files.PassOptions{}); err != nil || report.Done != 1 || !bytes.Equal(rowBytes(t, database, id), []byte("the whole trip")) {
		t.Fatalf("RestoreRows over the server: %+v, %v", report, err)
	}
	t.Log("s3 test: its own work ended")
}
