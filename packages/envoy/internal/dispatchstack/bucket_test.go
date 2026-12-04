package dispatchstack

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Each stack of a run of more than one gets a bucket of its own, made with one PUT to the store
// the caller started; a run of one keeps the caller's bucket, and a run with no store gets none.
func TestEachStackOfARunOfManyGetsABucketOfItsOwn(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var made []string
	endpoint := standInServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		made = append(made, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/uploads-worker-2" {
			http.Error(w, "BucketAlreadyOwnedByYou", http.StatusConflict)
		}
	}))
	ctx := context.Background()
	s := Settings{FileStoreEndpoint: endpoint, FileStoreBucket: "uploads"}
	if bucket, err := stackBucket(ctx, s, 1, 3); err != nil || bucket != "uploads-worker-1" {
		t.Fatalf("stack 1 of 3 got the bucket %q: %v", bucket, err)
	}
	if bucket, err := stackBucket(ctx, s, 0, 1); err != nil || bucket != "uploads" {
		t.Fatalf("the one stack of a run got the bucket %q: %v", bucket, err)
	}
	if bucket, err := stackBucket(ctx, Settings{}, 1, 3); err != nil || bucket != "" {
		t.Fatalf("a run with no file store got the bucket %q: %v", bucket, err)
	}
	_, err := stackBucket(ctx, s, 2, 3)
	if err == nil || !strings.Contains(err.Error(), "refused stack 2's bucket uploads-worker-2: 409 Conflict BucketAlreadyOwnedByYou") {
		t.Fatalf("a refused bucket answered %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"PUT /uploads-worker-1", "PUT /uploads-worker-2"}; strings.Join(made, ",") != strings.Join(want, ",") {
		t.Fatalf("the store was asked %v, not %v", made, want)
	}
}
