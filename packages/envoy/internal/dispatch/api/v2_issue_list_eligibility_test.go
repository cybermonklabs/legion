package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheV2IssueListAnswersTheUnmetBlockersItsReaderSees reads an issue of SEEN blocked by an open
// issue of HIDDEN, an open issue of SEEN and a closed issue of SEEN through the project list, key=
// and changed_after=. Each list answers eligible and unmet_blockers by the rule admission reads
// (store.IssueUnmetBlockersOf), over the blockers its reader sees: a member who sees HIDDEN gets
// every unmet blocker, and a member who does not gets the same without HIDDEN's issue, which the
// list's blocked_by leaves out too.
func TestTheV2IssueListAnswersTheUnmetBlockersItsReaderSees(t *testing.T) {
	t.Parallel()
	var waiting, openBlocker, closedBlocker string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		file := func(title string, body map[string]any) string {
			body["project"], body["title"] = sightSeen, title
			return createdIssue(t, "file "+title, f.rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		openBlocker = file("An open blocker", map[string]any{})
		closedBlocker = file("A closed blocker", map[string]any{})
		wantStatus(t, "close "+closedBlocker, f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+closedBlocker,
			map[string]any{"status": "done"}), http.StatusOK)
		waiting = file("Waiting on three", map[string]any{
			"blocked_by": []string{f.hidden.issue, openBlocker, closedBlocker}, "force": true,
		})
	})
	var unmet []string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), waiting).Scan(&unmet); err != nil {
		t.Fatalf("read the unmet blockers of %s: %v", waiting, err)
	}
	if !slices.Contains(unmet, f.hidden.issue) || !slices.Contains(unmet, openBlocker) {
		t.Fatalf("the unmet blockers of %s are %v, want %s and %s among them, or no list could show the one or leak the other",
			waiting, unmet, openBlocker, f.hidden.issue)
	}
	for _, reader := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		want := slices.DeleteFunc(slices.Clone(unmet), func(key string) bool { return !reader.sees && key == f.hidden.issue })
		send := func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, reader.login)
		}
		project, keyed := "/api/v2/projects/"+sightSeen+"/issues", "/api/v2/issues?key="+waiting
		reads := map[string][]v2IssueListTestItem{}
		reads[project], _ = fetchAllV2IssuePages(t, send, project, 50)
		reads[keyed], _ = fetchAllV2IssuePages(t, send, keyed, 50)
		reads[fromCursor(keyed, 0)], _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
			return decodeChangedAfterPage(t, send(target))
		}, keyed, 0)
		for target, items := range reads {
			at := slices.IndexFunc(items, func(item v2IssueListTestItem) bool { return item.Key == waiting })
			if at < 0 {
				t.Errorf("GET %s as %s lists no %s", target, reader.login, waiting)
				continue
			}
			item := items[at]
			if item.Eligible == nil || *item.Eligible != (len(want) == 0) || !slices.Equal(item.UnmetBlockers, want) {
				t.Errorf("GET %s as %s answers %s eligible %v and unmet_blockers %v, want eligible %t and unmet_blockers %v",
					target, reader.login, waiting, item.Eligible, item.UnmetBlockers, len(want) == 0, want)
			}
		}
	}
}
