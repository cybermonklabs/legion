//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestANoticeCountsOnceAtBothItsAddresses posts a notice on an issue that only its project's daemon's
// token opens, whichever address gets the notice first.
func TestANoticeCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	const public, internal = "/notice-comments", "/notices"
	paths := map[string]string{"/api/v2": public, core.InternalPrefix: internal}
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			daemon := daemonOfAStranger(t, tour, issue)
			callers := newIssueCallers(t, tour, issue, daemon)
			notice := func(number int) map[string]any {
				return map[string]any{
					"body":  fmt.Sprintf("The build is red.\n\n<!-- legion-outbox:%d -->", number),
					"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key)),
				}
			}
			post := func(caller testserver.TourCaller, number int, key string) func(string) *http.Request {
				return callers.send(t, http.MethodPost, http.MethodPost, caller, notice(number), key)
			}
			at := func(version string) string { return version + "/issues/" + issue.Key + paths[version] }
			first, other, key := at(order.first), at(order.other), uuid.NewString()

			posted := apitest.WantStatus(t, "the notice", tour.Serve(post(daemon, 7, key)(first)), http.StatusCreated)
			again := apitest.WantStatus(t, "its repeat at the other address", tour.Serve(post(daemon, 7, key)(other)), http.StatusCreated)
			if kept, sent := withoutRecipients(t, again), withoutRecipients(t, posted); !apitest.Replayed(again) || kept != sent {
				t.Errorf("the repeat at the other address answered %s (replayed: %t), want the first answer again: %s", kept, apitest.Replayed(again), sent)
			}
			if comments := apitest.CountRows(t, tour.Database, `select count(*) from comments where issue_key = $1`, issue.Key); comments != 1 {
				t.Errorf("the notice left %d comments, want one", comments)
			}
			reused := tour.Serve(post(daemon, 8, key)(other))
			if code, _ := testserver.RefusalOf(t, reused); code != apicode.KeyReused.Name() {
				t.Errorf("another notice under the key answered %d %s, want %s", reused.Code, reused.Body.String(), apicode.KeyReused.Name())
			}
			callers.requireSame(t, issueTarget{issue.Key, public, internal, []addressedRequest{
				{"a person", http.StatusForbidden, apicode.NoticeDaemonRequired.Name(), post(callers.person, 9, "")},
			}}, issueTarget{missingIssueBeside(issue.Key), public, internal, []addressedRequest{
				{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), post(daemon, 9, "")},
			}})
		})
	}
}
