package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/tests3"
)

// The store against a real S3-compatible server (tests3): the SDK's signing, its checksum
// header, the server's own 404 and NoSuchKey shapes and its checksum validation on read, none of
// which the loopback fake can vouch for. The backfill runs over it too, so a row's bytes make the
// whole trip: Postgres, the bucket, back through the verifying reader, and the row cleared.
func TestS3AgainstAnS3CompatibleServer(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (tests3.Start).
	// Read the service assignment before Start configures the SDK. Its return value alone
	// would let an accidentally started second server prove only that it can read itself.
	assigned := os.Getenv("TESTS3_ENDPOINT")
	const bucket = "example-files-bucket"
	tests3.Start(t, bucket)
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
	// When the target assigns a service, read it independently of the SDK's endpoint.
	// A client that wrote to another server leaves this object absent here.
	if assigned != "" {
		client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{}}
		defer client.CloseIdleConnections()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(assigned, "/")+"/"+bucket+"/"+files.Key(sha), nil)
		if err != nil {
			t.Fatalf("assigned service request: %v", err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("read the client's object from the assigned service: %v", err)
		}
		assignedBody, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusOK || !bytes.Equal(assignedBody, body) {
			t.Fatalf("assigned service read: status %d, %d bytes, %v; want 200 and %d identical bytes",
				response.StatusCode, len(assignedBody), readErr, len(body))
		}
		t.Logf("files: independently read %d bytes from the assigned SeaweedFS service", len(assignedBody))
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
	// The server refuses a body that does not hash to the checksum the store sends with it.
	if err := store.Put(ctx, files.SHA256([]byte("other")), "text/plain", []byte("the bytes")); err == nil {
		t.Fatal("the server stored a body under a hash that is not its own")
	}

	// A row seeded as an upload before the store existed makes the whole trip and ends cleared,
	database := storetest.Open(t)
	id := seedFileVersion(t, database, "trip", []byte("the whole trip"))
	report, err := files.BackfillRows(ctx, database.Pool, store, &strings.Builder{})
	if err != nil || report.Done != 1 || len(report.Failed) != 0 || rowBytes(t, database, id) != nil {
		t.Fatalf("BackfillRows over the server: %+v, %v, row cleared %t", report, err, rowBytes(t, database, id) == nil)
	}
	if report, err := files.VerifyRows(ctx, database.Pool, store, &strings.Builder{}); err != nil || report.Done != 1 || len(report.Failed) != 0 {
		t.Fatalf("VerifyRows over the server: %+v, %v", report, err)
	}
	if report, err := files.RestoreRows(ctx, database.Pool, store, &strings.Builder{}); err != nil || report.Done != 1 || !bytes.Equal(rowBytes(t, database, id), []byte("the whole trip")) {
		t.Fatalf("RestoreRows over the server: %+v, %v", report, err)
	}
}
