package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/google/go-github/v93/github"
)

func TestALegacyListingTakesAndReleasesOneSlotPerPage(t *testing.T) {
	t.Parallel()
	var held, taken, released atomic.Int32
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		if held.Load() != 1 {
			t.Errorf("page %s holds %d slots, want one", r.URL.Query().Get("page"), held.Load())
		}
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", fmt.Sprintf("<%s://%s%s?filter=all&page=2&per_page=100>; rel=\"next\"", "http", r.Host, r.URL.Path))
		}
		fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
	})
	ctx := WithPageCallSlot(t.Context(), func(context.Context) (func(), error) {
		taken.Add(1)
		if n := held.Add(1); n != 1 {
			t.Errorf("a new page acquired its slot before the previous one released: %d", n)
		}
		return func() { held.Add(-1); released.Add(1) }, nil
	})
	if err := client.ScanCommitCheckRuns(ctx, "token", "acme", "widgets", "c0ffee", 3, func([]github.CheckRun) {}); err != nil {
		t.Fatal(err)
	}
	if taken.Load() != 2 || released.Load() != 2 || held.Load() != 0 {
		t.Errorf("two pages took %d slots, released %d and left %d held", taken.Load(), released.Load(), held.Load())
	}
}
