package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// A merge on the context PrepareMerge answers takes the grant PrepareMerge took, of the land
// profile its workflows choose, and asks the broker for none of its own, so the landing's request
// comes before its success post. A merge on any other context, of another repository, or with the
// other land profile asks for its own.
func TestPrepareMergeTakesTheMergesGrantAhead(t *testing.T) {
	var mu sync.Mutex
	var bearers []string
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/7/merge", "/repos/acme/gadgets/pulls/7/merge":
			_, _ = fmt.Fprintf(w, `{"sha":%q,"merged":true}`, other)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	grants := &brokerGrants{}
	writes := mergebotgithub.NewLandWrites(client, nil, grants)
	prepared, err := writes.PrepareMerge(t.Context(), repo, true)
	if err != nil {
		t.Fatal(err)
	}
	asked := func() []string {
		grants.mu.Lock()
		defer grants.mu.Unlock()
		return slices.Clone(grants.asked)
	}
	ahead := asked()
	if _, err := writes.SquashMerge(prepared, repo, 7, head, "", true); err != nil {
		t.Fatal(err)
	}
	if after := asked(); !slices.Equal(ahead, []string{brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS}) || !slices.Equal(after, ahead) {
		t.Fatalf("PrepareMerge asked the broker for %v and the merge on its context added %v; want %s once and nothing more", ahead, after[len(ahead):], brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS)
	}
	mu.Lock()
	sent := slices.Clone(bearers)
	mu.Unlock()
	if want := "Bearer " + placeholder(brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS); !slices.Equal(sent, []string{want}) {
		t.Fatalf("the merge on the prepared context sent %v; want %q", sent, want)
	}
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := writes.SquashMerge(prepared, "acme/gadgets", 7, head, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := writes.SquashMerge(prepared, repo, 7, head, "", false); err != nil {
		t.Fatal(err)
	}
	want := []string{brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS,
		brokertokens.GITHUB_MERGE_BOT_LAND_WORKFLOWS, brokertokens.GITHUB_MERGE_BOT_LAND}
	if got := asked(); !slices.Equal(got, want) {
		t.Fatalf("merges on an unprepared context, of another repository and of the other profile asked the broker for %v; want %v", got, want)
	}
}
