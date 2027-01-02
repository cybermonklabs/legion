//go:build testhooks

package going_test

import (
	"cmp"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func TestAutoReviewWaitsForAChangeThatAControllerFeedCarries(t *testing.T) {
	t.Parallel()
	const created, renamed = "Fit a new ferry ramp", "Service the ferry ramp again"
	for _, change := range []struct {
		name    string
		fed     bool
		row     func(t *testing.T, issue string) agentwire.PlanChange
		written func(t *testing.T, w testserver.CommandWitness, issue string) bool
	}{
		{"a create", true, func(t *testing.T, _ string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": apitest.CommandWitnessProject, "title": created})
		}, func(t *testing.T, w testserver.CommandWitness, _ string) bool {
			var filed bool
			if err := w.Db.Pool.QueryRow(t.Context(), `select exists (select from issues where title = $1)`, created).Scan(&filed); err != nil {
				t.Fatal(err)
			}
			return filed
		}},
		{"a close", true, func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.GoingClose(t, issue)
		}, testserver.AutoReviewClosed},
		{"a new priority", true, func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"priority": 1})
		}, func(t *testing.T, w testserver.CommandWitness, issue string) bool {
			var priority *int
			if err := w.Db.Pool.QueryRow(t.Context(), `select priority from issues where key = $1`, issue).Scan(&priority); err != nil {
				t.Fatal(err)
			}
			return priority != nil && *priority == 1
		}},
		{"a rename", false, func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.AutoReviewRename(t, issue, renamed)
		}, func(t *testing.T, w testserver.CommandWitness, issue string) bool {
			return w.IssueTitle(t, issue) == renamed
		}},
	} {
		for _, published := range []string{"", "before the plan", "after the plan"} {
			t.Run(change.name+", controller published "+cmp.Or(published, "never"), func(t *testing.T) {
				t.Parallel()
				w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
				w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
				issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Service the ferry ramp")
				apitest.SeedExec(t, w.Db, "the issue has no priority", `update issues set priority = null where key = $1`, issue)
				if published == "before the plan" {
					apitest.PublishControllers(t, w.Db, apitest.CommandWitnessProject)
				}
				r := w.ProposeReviewed(t, change.name+" in the ferry project", change.row(t, issue))
				waits := change.fed && published != ""
				switch {
				case waits && published == "before the plan":
					if got := r.Released(); len(got) != 0 {
						t.Fatalf("the plan answer releases %v, want none", got)
					}
				case waits:
					if got := r.Released(); !slices.Equal(got, []int{0}) {
						t.Fatalf("the plan answer releases %v, want the passed row", got)
					}
					apitest.PublishControllers(t, w.Db, apitest.CommandWitnessProject)
					apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
				default:
					if got := r.Released(); !slices.Equal(got, []int{0}) {
						t.Fatalf("the plan answer releases %v, want the passed row", got)
					}
					if published == "after the plan" {
						apitest.PublishControllers(t, w.Db, apitest.CommandWitnessProject)
					}
					if err := r.Write(t, 0); err != nil {
						t.Fatalf("the passed row was not written: %v", err)
					}
				}
				plan := w.ReadPlan(t, r.Path)
				want := apiMoveGoing.ReviewAskedForTest
				if waits {
					want = apiMoveGoing.ReviewAgentSessionForTest
				}
				if review := apitest.ReviewOf(t, plan.Rows[0]); review.Reason != want || waits != (plan.Rows[0].State == "waiting") {
					t.Fatalf("the row is %s with the review %+v, want the reason %s", plan.Rows[0].State, review, want)
				}
				if got := change.written(t, w, issue); got == waits {
					t.Fatalf("the %s was written: %t, want %t", change.name, got, !waits)
				}
				var feeds int
				if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'controller.feed'`).Scan(&feeds); err != nil || feeds != 0 {
					t.Fatalf("the controller was sent %d feeds (%v), want none", feeds, err)
				}
			})
		}
	}
}
