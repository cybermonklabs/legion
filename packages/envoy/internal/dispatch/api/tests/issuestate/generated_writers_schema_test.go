//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestStatusChangeSummaryRetriesWithoutRepeatingItsCommittedSteps(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "retry", 2: "refuse"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newStatusChangeRig(t, true)
			root := rig.File(t, "Root put back on the backlog", "in_progress", "")
			child := rig.File(t, "Child in work", "in_progress", root)
			rig.Quiet(t)
			steps := 0
			rig.afterStep(t, func(_ context.Context, step int) {
				steps++
				if step == 1 {
					installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
					apitest.InstallAtDirectCommit(t, installs[:moves]...)
				}
			})
			before := pmdoc.ServedSchema()
			response := rig.Send(t, apitest.StatusChangeOf(root, map[string]any{"status": "backlog", "include_children": true}))
			docs.OnTransactionSchemaCheckForTest(nil)
			if steps != 2 || pmdoc.ServedSchema() == before {
				t.Fatalf("committed steps=%d schema moved=%t, want two steps before the summary install", steps, pmdoc.ServedSchema() != before)
			}
			wantSummary := 1
			if moves == 2 {
				wantSummary = 0
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DOC_SERVICE_UNAVAILABLE" {
					t.Fatalf("summary refusal=%d %s, want 503 DOC_SERVICE_UNAVAILABLE", response.Code, response.Body.String())
				}
			} else if response.Code != http.StatusOK {
				t.Fatalf("summary=%d %s, want 200", response.Code, response.Body.String())
			}
			rig.RequireIssue(t, root, "backlog", "")
			rig.RequireIssue(t, child, "backlog", root)
			var rootComments, childComments, rootEvents, childEvents, updates int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select
				(select count(*) from comments where issue_key = $1),
				(select count(*) from comments where issue_key = $2),
				(select count(*) from events where issue_key = $1 and type = 'comment.created'),
				(select count(*) from events where issue_key = $2 and type = 'comment.created'),
				(select count(*) from events where issue_key = any($3::text[]) and type = 'issue.updated' and payload ->> 'status' = 'backlog')`, root, child, []string{root, child}).Scan(&rootComments, &childComments, &rootEvents, &childEvents, &updates); err != nil {
				t.Fatal(err)
			}
			if rootComments != wantSummary || rootEvents != wantSummary || childComments != 1 || childEvents != 1 || updates != 2 {
				t.Fatalf("root comments/events=%d/%d child=%d/%d updates=%d, want %d/%d, 1/1, 2", rootComments, rootEvents, childComments, childEvents, updates, wantSummary, wantSummary)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAskRepairKeepsItsDebtAndRowsAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	fixture := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, fixture.Handler, "TEST", "Closed before repair", "Plain context.\n")
	ask := apitest.CreateSessionAsk(t, fixture.Handler, issue.Key, "Which region?")
	closer := apitest.RepairActor("session-repair-schema")
	closeWithoutWithdrawing(t, fixture, issue.Key, &closer, time.Now().Add(-time.Hour))
	rows := apitest.AskRowTexts(t, fixture.Database, ask)
	resolved := apitest.AskEventCount(t, fixture.Database, ask, "ask.resolved")
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	repair, _, retry, err := api.ServerRepairIssueAsksForTest(api.NewServerForTest(core.ServerFieldsForTest{Deps: fixture.Deps}), t.Context(), nil, nil)
	if err != nil || repair.Changed() || !slices.Equal(retry, []string{issue.Key}) {
		t.Fatalf("repair=%+v retry=%v error=%v, want unchanged and the issue owed", repair, retry, err)
	}
	if after := apitest.AskRowTexts(t, fixture.Database, ask); !slices.Equal(rows, after) {
		t.Fatalf("the refused repair changed ask rows from %v to %v", rows, after)
	}
	if after := apitest.AskEventCount(t, fixture.Database, ask, "ask.resolved"); after != resolved {
		t.Fatalf("the refused repair appended %d resolution events", after-resolved)
	}
	closed, _, err := usecases.IssueAsksOwed(t.Context(), fixture.Database)
	if err != nil || closed != 1 {
		t.Fatalf("closed issues owing repair=%d error=%v, want one", closed, err)
	}
	docs.OnTransactionSchemaCheckForTest(nil)
	if next := testserver.RepairNow(t, fixture); next.Withdrawn != 1 {
		t.Fatalf("next repair=%+v, want the ask withdrawn", next)
	}
	testserver.RequireWithdrawn(t, fixture.Handler, issue.Key, ask, closer)
	if after := apitest.AskEventCount(t, fixture.Database, ask, "ask.resolved"); after != resolved+1 {
		t.Fatalf("next repair resolution events=%d, want %d", after, resolved+1)
	}
}
