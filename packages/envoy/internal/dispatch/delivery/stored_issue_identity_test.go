package delivery

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	creditedPull       = 772
	creditedRepository = 31
)

var creditedIssue, otherIssue = "HEAD-78", "HEAD-79"

type creditedPullRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	attributor *Attributor
	fake       *fakeGitHub
	broker     *events.Broker
	repo       string
}

func newCreditedPullRig(t *testing.T, state string, issue *string, title string, timeline bool) *creditedPullRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 78)
	seedHeadIssue(t, ctx, pool, 79)
	r := &creditedPullRig{t: t, ctx: ctx, pool: pool, attributor: NewAttributor(), fake: newFakeGitHub(t), broker: events.NewBroker(), repo: deliveryRepo}
	r.recordProjectID(0)
	at := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	head := PullRequestHead{
		Repo: deliveryRepo, Number: creditedPull, HeadSHA: "7171717171717171717171717171717171717171", HeadRef: "topic", BaseRef: "main",
		State: state, IssueKey: issue, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		Title: title, URL: "https://github.com/" + deliveryRepo + "/pull/772", EventAt: &at, CheckedAt: &at,
	}
	if issue == nil {
		head.AttributionSource = string(sourceNone)
	}
	repository := map[string]any{"id": creditedRepository, "full_name": deliveryRepo}
	pull := map[string]any{
		"id": 772772, "number": creditedPull, "title": title, "html_url": head.URL, "state": "open", "merged": false,
		"user": map[string]any{"login": "octocat"}, "created_at": at.Format(time.RFC3339), "updated_at": at.Format(time.RFC3339),
		"head": map[string]any{"ref": "topic", "sha": head.HeadSHA, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": "7373737373737373737373737373737373737373", "repo": repository},
	}
	var mergedAt *time.Time
	if state == "merged" {
		mergedAt = &at
		head.MergeCommitSHA, head.MergedAt = "7272727272727272727272727272727272727272", mergedAt
		pull["state"], pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = "closed", true, at.Format(time.RFC3339), head.MergeCommitSHA
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	r.exec(`update pull_request_heads set attribution_rule = 18 where number = $1`, creditedPull)
	if timeline {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: deliveryRepo, Number: creditedPull, Title: title, URL: head.URL, Author: "octocat", CreatedAt: &at, MergedAt: mergedAt,
			Attribution: ownHead(deliveryRepo, attributionInputsFrom(attributionFacts{Repo: deliveryRepo, URL: head.URL, Title: title})),
		}); err != nil {
			t.Fatal(err)
		}
		r.exec(`update delivery_pull_requests set issue_key = $2 where number = $1`, creditedPull, issue)
	}
	r.fake.handle("GET /repos/acme/widgets/pulls/772", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
	r.fake.handle("GET /repos/acme/widgets/pulls/772/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": head.HeadSHA, "commit": map[string]any{"message": "the work"}}})
	})
	return r
}

func (r *creditedPullRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, statement, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *creditedPullRig) recordProjectID(id int64) {
	r.t.Helper()
	seedProjectRepositoryID(r.t, r.ctx, r.pool, deliveryProject, deliveryRepo, id)
}

func (r *creditedPullRig) storedPass() {
	r.t.Helper()
	if _, err := r.attributor.AttributePullRequests(r.ctx, r.pool, r.broker, AttributionResolveBatch); err != nil {
		r.t.Fatal(err)
	}
}

func (r *creditedPullRig) refresh() {
	r.t.Helper()
	if err := r.attributor.RefreshPullRequestHead(r.ctx, r.pool, r.fake.newTestClient(), r.broker, nil, r.repo, creditedPull, time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *creditedPullRig) due() bool {
	r.t.Helper()
	heads, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		r.t.Fatal(err)
	}
	return len(heads) == 1
}

func (r *creditedPullRig) want(when string, issue *string, rule int, due bool) {
	r.t.Helper()
	read := readHead(r.t, r.ctx, r.pool, r.repo, creditedPull)
	if !sameText(read.IssueKey, issue) || read.attributionRule != rule {
		r.t.Errorf("%s the pull request is credited to %q under rule %d, want %q under rule %d",
			when, creditedTo(read.IssueKey), read.attributionRule, creditedTo(issue), rule)
	}
	if offered := r.due(); offered != due {
		r.t.Errorf("%s the reconcile offers the pull request a refresh: %t, want %t", when, offered, due)
	}
}

// A pull request credited before Dispatch learned GitHub's repository ids keeps its issue in
// whichever order the ids, the pass over stored rows and the refresh from GitHub arrive.
func TestACreditedPullRequestKeepsItsIssueUntilItsRepositoryIDsAreKnown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state          string
		timeline, idRecorded bool
	}{
		{name: "merged, on the timeline, the project's id first", state: "merged", timeline: true, idRecorded: true},
		{name: "merged, on the timeline, refreshed before the project's id", state: "merged", timeline: true},
		{name: "merged, not on the timeline, refreshed before the project's id", state: "merged"},
		{name: "open, not on the timeline, refreshed before the project's id", state: "open"},
		{name: "merged, not on the timeline, the project's id first", state: "merged", idRecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := creditedIssue
			r := newCreditedPullRig(t, tc.state, &issue, issue+": the work", tc.timeline)
			if tc.idRecorded {
				r.recordProjectID(creditedRepository)
			}
			r.storedPass()
			r.want("after a stored pass", &issue, 18, true)

			answer, err := r.attributor.ReadPullRequestHead(r.ctx, r.pool, r.fake.newTestClient(), nil, deliveryRepo, creditedPull, time.Now(), HeadAnswers{})
			if err != nil || len(answer.Heads) != 1 || !sameText(answer.Heads[0].IssueKey, &issue) {
				t.Errorf("a read that stores nothing answers %+v, %v, want one head of %s", answer.Heads, err, issue)
			}

			r.refresh()
			if tc.idRecorded {
				r.want("after its refresh", &issue, AttributionRuleVersion, false)
			} else {
				r.want("after its refresh", &issue, attributionRuleUnidentified, false)
				r.recordProjectID(creditedRepository)
				r.storedPass()
				r.want("once the project's id is recorded", &issue, attributionRuleUnidentified, true)
				r.refresh()
				r.want("after the refresh that knows both ids", &issue, AttributionRuleVersion, false)
			}
			if moves := attributionEvents(t, r.ctx, r.pool, issue); len(moves) != 0 {
				t.Errorf("%s has the attribution moves %+v, want none", issue, moves)
			}
		})
	}
}

func TestACreditedPullRequestIsJudgedOnceItsRepositoryIDsAreKnown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, title string
		projectID   int64
		want        *string
	}{
		{name: "the ids are the same and the title still names the issue", title: creditedIssue, projectID: creditedRepository, want: &creditedIssue},
		{name: "the ids are the same and the title names another issue", title: otherIssue, projectID: creditedRepository, want: &otherIssue},
		{name: "the ids differ", title: creditedIssue, projectID: creditedRepository + 1},
	} {
		for _, state := range []string{"open", "merged"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				t.Parallel()
				r := newCreditedPullRig(t, state, &creditedIssue, tc.title+": the work", false)
				r.refresh()
				r.want("before the project's id is recorded", &creditedIssue, attributionRuleUnidentified, false)
				r.recordProjectID(tc.projectID)
				r.want("once the project's id is recorded", &creditedIssue, attributionRuleUnidentified, true)
				r.refresh()
				rule := AttributionRuleVersion
				if tc.want == nil {
					rule = attributionRuleUncredited
				}
				r.want("after the refresh that knows both ids", tc.want, rule, false)
			})
		}
	}
}

func TestTheStoredPassTakesAnIssueOnlyByIDsThatDiffer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		pullID, projectID int64
		want              *string
	}{
		{name: "neither id is known", want: &creditedIssue},
		{name: "the pull request's id is not known", projectID: creditedRepository, want: &creditedIssue},
		{name: "the project's id is not known", pullID: creditedRepository, want: &creditedIssue},
		{name: "the ids are the same", pullID: creditedRepository, projectID: creditedRepository, want: &creditedIssue},
		{name: "the ids differ", pullID: creditedRepository, projectID: creditedRepository + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCreditedPullRig(t, "merged", &creditedIssue, creditedIssue+": the work", true)
			r.recordProjectID(tc.projectID)
			r.exec(`update pull_request_heads set pull_repository_id = nullif($2::bigint, 0), pull_request_id = nullif($3::bigint, 0) where number = $1`,
				creditedPull, tc.pullID, testPullIDOf(tc.pullID, creditedPull))
			r.storedPass()
			r.storedPass()
			if head := readHead(t, r.ctx, r.pool, deliveryRepo, creditedPull); !sameText(head.IssueKey, tc.want) {
				t.Errorf("the head row is credited to %q, want %q", creditedTo(head.IssueKey), creditedTo(tc.want))
			}
			var timeline *string
			if err := r.pool.QueryRow(r.ctx, `select issue_key from delivery_pull_requests where number = $1`, creditedPull).Scan(&timeline); err != nil {
				t.Fatal(err)
			}
			if !sameText(timeline, tc.want) {
				t.Errorf("the delivery row is credited to %q, want %q", creditedTo(timeline), creditedTo(tc.want))
			}
		})
	}
}

func TestAPullRequestGainsNoIssueBeforeItsRepositoryIDsAreKnown(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := newCreditedPullRig(t, state, nil, creditedIssue+": the work", true)
			r.storedPass()
			r.want("after a stored pass", nil, 18, true)
			r.refresh()
			r.storedPass()
			r.want("after its refresh", nil, attributionRuleUncredited, false)
		})
	}
}

func TestATaskOwnsNoPullRequestThatOnlyKeepsItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		projectID int64
		want      bool
	}{
		{name: "the project's id is not known"},
		{name: "the project's id is known", projectID: creditedRepository, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCreditedPullRig(t, "open", &creditedIssue, creditedIssue+": the work", false)
			r.recordProjectID(tc.projectID)
			head, err := r.attributor.ReadOriginalTaskPull(r.ctx, r.pool, r.fake.newTestClient(), deliveryRepo, creditedPull, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(r.ctx) }()
			if owns, err := TaskPullAttributedTo(r.ctx, tx, head, creditedIssue); err != nil || owns != tc.want {
				t.Errorf("a task of %s owns the pull request: %t, %v, want %t", creditedIssue, owns, err, tc.want)
			}
		})
	}
}

func TestAMergedParentPullRequestIsReadAgainOnceItsRepositoryIDIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		credited bool
		rule     int
	}{
		{name: "it keeps its issue", credited: true, rule: attributionRuleUnidentified},
		{name: "it is credited to nobody", rule: attributionRuleUncredited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			var issue *string
			if key := seedHeadIssue(t, ctx, pool, 78); tc.credited {
				issue = &key
			}
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, 0)
			checked := time.Now().Add(-2 * time.Hour)
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url,
					read_via, checked_at, attribution_rule, attribution_complete, pull_repository_id, pull_request_id, held_repository_id)
				values ($1, 85, $2, 'legion/work', 'main', 'merged', $3, 'branch', 'the work', $4, $5, $6, $7, true, 41, 4185, $8)
			`, parentRepo, fmt.Sprintf("%040x", 85), issue, "https://github.com/"+parentRepo+"/pull/85", deliveryRepo, checked,
				tc.rule, creditedRepository); err != nil {
				t.Fatal(err)
			}
			for _, want := range []int{0, 1} {
				due, err := listDueParentPullRequests(ctx, pool, checked, 100)
				if err != nil || len(due) != want {
					t.Errorf("the parent pass offers %+v, %v, want %d", due, err, want)
				}
				seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, creditedRepository)
			}
		})
	}
}
