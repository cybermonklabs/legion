package evals

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
)

// storedDayRows is every stored day row and member as a line of its key and values (no build, no
// update time), sorted: what two databases must hold alike.
func (r *refresherRig) storedDayRows(t *testing.T) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select concat_ws(' ', 'day', project_key, eval_id, writer, deploy_repo, series, repo, day, listed, n, sum, num, den, max,
			samples::text, last_value, counts::text, via_repository) from eval_days
		union all
		select concat_ws(' ', 'member', project_key, family, deploy_repo, row_key, day, repo, shipped_by) from eval_day_members`)
	if err != nil {
		t.Fatalf("read the stored day rows: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the stored day rows: %v", err)
	}
	slices.Sort(lines)
	return lines
}

// differing is the first lines of a not in b and of b not in a, each sorted, the first said to be
// only inA and the second only inB.
func differing(a, b []string, inA, inB string) string {
	gone, made := []string{}, []string{}
	for _, line := range a {
		if _, found := slices.BinarySearch(b, line); !found && len(gone) < 6 {
			gone = append(gone, line)
		}
	}
	for _, line := range b {
		if _, found := slices.BinarySearch(a, line); !found && len(made) < 6 {
			made = append(made, line)
		}
	}
	return fmt.Sprintf("only %s: %q; only %s: %q", inA, gone, inB, made)
}

// TestAnIssueMoveRewritesTheDeliveryDaysItsPullRequestsResolveThrough (dispatch://INFRA-2918, the
// naming at ten times the rate): a pull request's attribution holds its issue to the pull
// request's repository through the issue's own repository or the one its parent chain resolves to,
// so an issue whose repository or parent moves moves the delivery rows of every pull request that
// resolves through it. Over the settled delivery history of DELIV, an issue that a merged pull
// request names moves, once its repository to another and once its parent to an issue of another
// repository (its own repository cleared in both databases beforehand), with the event its write
// logs; the page that reads that event, with no change after it, leaves the stored day rows and
// members a database that walked the whole history with the issue already moved holds, row for row.
// Red where the move rewrites the issue's Legion days alone, which leaves the pull requests'
// delivery days as the old resolution built them until some later change names them.
func TestAnIssueMoveRewritesTheDeliveryDaysItsPullRequestsResolveThrough(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		name    string
		prepare string
		moved   string
		changed string
	}{
		{"its repository", "", `update issues set repo = 'acme/deliv-web' where key = $1`, `["repo"]`},
		{"its parent", `update issues set repo = null where key = $1`,
			`update issues set parent_key = (select key from issues where key <> $1 and project_key = (select project_key from issues where key = $1) and repo = 'acme/deliv-web' order by key limit 1) where key = $1`,
			`["parent","repo"]`},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			paged, walked := newRefresherRig(t), newRefresherRig(t)
			var issue string
			for index, r := range []*refresherRig{paged, walked} {
				deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 10})
				if index == 0 {
					if err := r.database.Pool.QueryRow(t.Context(), `
						select pr.issue_key from delivery_pull_requests pr join issues i on i.key = pr.issue_key
						where pr.merged_at is not null and pr.repo = 'acme/deliv-platform' order by pr.merged_at desc, pr.number limit 1`).Scan(&issue); err != nil {
						t.Fatalf("find an issue a merged pull request names: %v", err)
					}
				}
				r.exec(t, "give an issue of the project acme/deliv-web", `
					update issues set repo = 'acme/deliv-web' where key = (select key from issues where key <> $1 and project_key = (select project_key from issues where key = $1) order by key limit 1)`, issue)
				if move.prepare != "" {
					r.exec(t, "prepare the move", move.prepare, issue)
				}
			}
			walked.exec(t, "move the issue before the walk", move.moved, issue)
			walked.settle(t)
			paged.settle(t)
			paged.pass(t)
			before := paged.storedDayRows(t)
			paged.exec(t, "move the issue", move.moved, issue)
			paged.writeIssueEvent(t, issue, "issue.updated", `{"key":"`+issue+`","changed":`+move.changed+`}`)
			paged.pass(t)
			after, whole := paged.storedDayRows(t), walked.storedDayRows(t)
			if slices.Equal(before, whole) {
				t.Fatalf("the move of %s leaves the whole walk's rows as they stood before it, and the check would show nothing", issue)
			}
			if !slices.Equal(after, whole) {
				t.Errorf("after the page that read the move of %s's %s, the stored rows differ from a whole walk's under the move: %s", issue, move.name,
					differing(after, whole, "after the move's page", "in the whole walk"))
			}
		})
	}
}

// TestAMoveOfAnIssueNoPullRequestNamesWritesNoDeliveryDay: an issue that no pull request's issue
// or candidate sources name, nor any issue above one that is named, moves its repository, and the
// page that reads the move writes no delivery day: no pull request resolves through it.
func TestAMoveOfAnIssueNoPullRequestNamesWritesNoDeliveryDay(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	r.settle(t)
	r.pass(t)
	var issue string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select i.key from issues i
		where not exists (select 1 from issues child where child.parent_key = i.key)
			and not exists (select 1 from delivery_pull_requests pr where pr.issue_key = i.key or i.key = any(pr.attribution_title_keys)
				or i.key = any(pr.attribution_cited_issues) or i.key = any(pr.attribution_branch_keys) or i.key = any(pr.attribution_commit_keys)
				or i.key = any(pr.attribution_body_trailer_keys) or i.key = any(pr.attribution_commit_trailer_keys))
		order by i.key limit 1`).Scan(&issue); err != nil {
		t.Fatalf("find an issue no pull request names: %v", err)
	}
	r.exec(t, "move the issue's repository", `update issues set repo = 'acme/deliv-web' where key = $1`, issue)
	r.writeIssueEvent(t, issue, "issue.updated", `{"key":"`+issue+`","changed":["repo"]}`)
	report, _ := r.pass(t)
	delivery := 0
	for day := range report.days {
		if day.family == walkDelivery {
			delivery++
		}
	}
	if delivery != 0 {
		t.Errorf("the page that read the move of %s, which no pull request names, wrote %d delivery days, want none", issue, delivery)
	}
}
