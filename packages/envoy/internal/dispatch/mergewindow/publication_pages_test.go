package mergewindow

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestPublicationObservationFollowsShortHistoryPages(t *testing.T) {
	const head, token = "c0ffee", "test-installation-token"
	const appID = 1
	base := githubtest.Server(t, githubtest.Spec{Token: token, Handle: func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/repos/o/r/commits/"+head+"/check-runs" ||
			q.Get("check_name") != checknames.MergeWindowCheck || q.Get("app_id") != "1" || q.Get("per_page") != "100" {
			githubtest.Unexpected(t, w, r)
			return
		}
		var total, id int
		switch {
		case q.Get("filter") == "latest" && q.Get("page") == "":
			total, id = 1, 31
		case q.Get("filter") == "all" && q.Get("page") == "1":
			total, id = 3, 19
			githubtest.LinkNextPage(w, r, 7)
		case q.Get("filter") == "all" && q.Get("page") == "7":
			total, id = 3, 31
			githubtest.LinkNextPage(w, r, 12)
		case q.Get("filter") == "all" && q.Get("page") == "12":
			total, id = 3, 42
		default:
			t.Errorf("unexpected check-run query %s", r.URL.RawQuery)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":%d,"check_runs":[{"id":%d,"name":%q,"head_sha":%q,"app":{"id":%d}}]}`, total, id, checknames.MergeWindowCheck, head, appID)
	}})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.page-test", PEM: key}, base)
	if err != nil {
		t.Fatal(err)
	}
	e := &Evaluator{GitHub: client}
	reads := publicationReadBudget{remaining: 4}
	got, err := windowJournal.latestPublication(e, t.Context(), "o", "r", token, head, appID, &reads)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{19, 31, 42}; !slices.Equal(got.ids, want) || got.latest.id != 31 || got.highestID != 42 || reads.remaining != 0 {
		t.Fatalf("observed IDs %v, latest %d, highest %d, reads remaining %d; want %v, 31, 42, 0", got.ids, got.latest.id, got.highestID, reads.remaining, want)
	}
}
