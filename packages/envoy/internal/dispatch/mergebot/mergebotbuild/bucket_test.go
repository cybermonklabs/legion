package mergebotbuild

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

// A read that the bucket does not answer ends at the read's time limit, and not at the caller's.
func TestBucketReadHasATimeLimit(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(silent.Close)
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(silent.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	caller, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, found, err := Bucket{Handle: client.Bucket("runs"), Limit: 200 * time.Millisecond}.Read(caller, "out/plan/manifest.json", 0, 1<<20)
	if !errors.Is(err, context.DeadlineExceeded) || found || caller.Err() != nil {
		t.Fatalf("read of a silent bucket: found=%t err=%v after %d requests; want the 200ms limit's deadline, before the caller's own",
			found, err, requests.Load())
	}
}
