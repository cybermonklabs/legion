package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A merge on the context PrepareMerge answers takes the Contents: write token PrepareMerge minted
// and mints none of its own, so the landing's mint comes before its success post. A merge on any
// other context, or of another repository, mints its own.
func TestPrepareMergeMintsTheMergesTokenAhead(t *testing.T) {
	var mu sync.Mutex
	mints, served := 0, 0
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/widgets/installation", "/repos/acme/gadgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"write","metadata":"read"}}`)
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case "/repos/acme/gadgets":
			_, _ = fmt.Fprint(w, `{"id":12,"full_name":"acme/gadgets"}`)
		case "/app/installations/7/access_tokens":
			var body struct {
				RepositoryIDs []int64 `json:"repository_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.RepositoryIDs) == 0 {
				// The installation's own token, which reads the repository's id.
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"token": "read-token", "expires_at": time.Now().Add(time.Hour)})
				return
			}
			mints++
			w.WriteHeader(http.StatusCreated)
			full := map[int64]string{11: "acme/widgets", 12: "acme/gadgets"}[body.RepositoryIDs[0]]
			_ = json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("contents-write-token-%d", mints), "expires_at": time.Now().Add(time.Hour),
				"permissions": map[string]string{"contents": "write"}, "repositories": []map[string]any{{"id": body.RepositoryIDs[0], "full_name": full}}})
		case "/repos/acme/widgets/pulls/7/merge", "/repos/acme/gadgets/pulls/7/merge":
			served++
			if got := r.Header.Get("Authorization"); got != fmt.Sprintf("Bearer contents-write-token-%d", mints) && got != fmt.Sprintf("token contents-write-token-%d", mints) {
				t.Errorf("merge %d under %q, want the latest mint's token", served, got)
			}
			_, _ = fmt.Fprintf(w, `{"sha":%q,"merged":true}`, other)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.land", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	writes := mergebotgithub.NewLandWrites(client, nil)
	prepared, err := writes.PrepareMerge(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	ahead := mints
	mu.Unlock()
	if _, err := writes.SquashMerge(prepared, repo, 7, head); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	after := mints
	mu.Unlock()
	if ahead != 1 || after != 1 {
		t.Fatalf("PrepareMerge minted %d tokens and the merge on its context %d more; want 1 and none", ahead, after-ahead)
	}
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head); err != nil {
		t.Fatal(err)
	}
	if _, err := writes.SquashMerge(prepared, "acme/gadgets", 7, head); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if mints != 3 {
		t.Fatalf("a merge on an unprepared context and one of another repository minted %d tokens, want 2", mints-1)
	}
}
