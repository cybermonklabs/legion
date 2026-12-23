package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/lanestest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Every placeholder of the broker is held and recorded under the one rate scope of App 5341240's
// installation, whatever its profile, and counted under that installation: a secondary rate limit
// GitHub answers a merge with, made with GITHUB_MERGE_BOT_LAND's placeholder, holds the next check
// post, made with GITHUB_DISPATCH_CHECKS's, and that post is not sent. The control: the merge was
// sent before the limit.
func TestLandWritesShareTheWriterInstallationsRateScope(t *testing.T) {
	database := storetest.Open(t)
	var mu sync.Mutex
	var sent []string
	counter := githubrate.NewCounter()
	var counted []githubrate.Call
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		counted = append(counted, call)
	})
	client := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	}, githubapp.WithLimits(ratelimit.New(database.Pool, lanestest.Lanes(t, database.Pool))), githubapp.WithRateCounter(counter))
	writes := mergebotgithub.NewLandWrites(client, database.Pool, &brokerGrants{})
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, false); err == nil {
		t.Fatal("a merge GitHub answered with a secondary rate limit succeeded")
	}
	mu.Lock()
	merged := slices.Clone(sent)
	installations := make([]string, 0, len(counted))
	for _, call := range counted {
		installations = append(installations, call.Installation)
	}
	mu.Unlock()
	if want := []string{"PUT /repos/acme/widgets/pulls/7/merge"}; !slices.Equal(merged, want) {
		t.Fatalf("control: GitHub took %v; want the merge alone", merged)
	}
	installation := strconv.FormatInt(brokertokens.WriterInstallationID, 10)
	if !slices.Equal(installations, []string{installation}) {
		t.Fatalf("the merge was counted under installations %q; want %s alone", installations, installation)
	}
	scope := githubapp.InstallationScope(brokertokens.WriterInstallationID)
	if wait := ratelimittest.RecordedWait(t, database, scope); wait <= 0 {
		t.Fatalf("the limit under %s was recorded with wait %v; want GitHub's", scope, wait)
	}
	_, err := writes.PostCheck(t.Context(), repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"})
	if err == nil || !strings.Contains(err.Error(), "the request was not sent") || !strings.Contains(err.Error(), scope) {
		t.Fatalf("the check post after the merge's limit answered %v; want the limit under %s holding it", err, scope)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sent, merged) {
		t.Fatalf("GitHub took %v after the limit; want nothing more than %v", sent, merged)
	}
}
