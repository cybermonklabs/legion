package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	updated    string
	refuses    bool
}

func newCreditedPullRig(t *testing.T, state string, issue *string, title string, timeline bool) *creditedPullRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 78)
	seedHeadIssue(t, ctx, pool, 79)
	r := &creditedPullRig{t: t, ctx: ctx, pool: pool, attributor: NewAttributor(), fake: newFakeGitHub(t), broker: events.NewBroker(), repo: deliveryRepo}
	r.recordProjectID(0)
	at := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	r.updated = at.Format(time.RFC3339)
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
		if r.refuses {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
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

func (r *creditedPullRig) event(updated string, facts map[string]string) {
	r.t.Helper()
	payload := map[string]string{
		"kind": "pr", "action": "edited", "merged": "false", "state": "open", "repo": r.repo, "number": strconv.Itoa(creditedPull),
		"head_repo": r.repo, "base_ref": "main", "base_sha": "7373737373737373737373737373737373737373", "updated_at": updated,
	}
	maps.Copy(payload, facts)
	intake := newIntake(tuningFor(r.t), nil, r.pool, nil, r.fake.newTestClient(), r.broker, nil, r.attributor)
	if _, err := intake.pullRequestWriter().recordPullRequestHead(r.ctx, payload, creditedPull); err != nil {
		r.t.Fatal(err)
	}
}

func (r *creditedPullRig) ownEvent(state, title string) {
	r.t.Helper()
	facts := map[string]string{"title": title, "head_ref": "topic", "head_sha": "7171717171717171717171717171717171717171",
		"pull_repository_id": strconv.Itoa(creditedRepository), "pull_request_id": "772772"}
	if state == "merged" {
		facts["merged"], facts["state"], facts["merge_commit_sha"] = "true", "closed", "7272727272727272727272727272727272727272"
		facts["merged_at"] = r.updated
	}
	r.event(r.updated, facts)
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

// GitHub refuses some commit lists for good. The row then keeps its issue, so the rule it stores is
// that of a row with an issue, whatever a pull request without one would wait for.
func TestARefusedCommitListLeavesACreditedPullRequestTheRuleOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, title string
		own, other  int64
		rule        int
	}{
		{name: "its ids are known", title: "fix UTF-8 names", own: creditedRepository, rule: AttributionRuleVersion},
		{name: "only another project's id is known", title: "fix names", other: creditedRepository, rule: attributionRuleUnidentified},
	} {
		for _, state := range []string{"open", "merged"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				t.Parallel()
				r := newCreditedPullRig(t, state, &creditedIssue, tc.title, false)
				r.refuses = true
				r.recordProjectID(tc.own)
				if tc.other != 0 {
					seedProjectRepositoryID(t, r.ctx, r.pool, "OTHR", deliveryRepo, tc.other)
				}
				r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
				r.refresh()
				r.want("after its refresh", &creditedIssue, tc.rule, false)
				if tc.own == 0 {
					r.recordProjectID(creditedRepository)
					r.want("once its project's id is recorded", &creditedIssue, tc.rule, true)
				}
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

// The pass reads its verdict before it takes its locks, and an id can be recorded in between.
func TestAStoredPassTakesNoIssueThatItsVerdictDidNotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		before, while func(r *creditedPullRig)
		want          *string
		moves         int
	}{
		{
			name: "the project's id",
			before: func(r *creditedPullRig) {
				r.exec(`update pull_request_heads set pull_repository_id = $2, pull_request_id = $3 where number = $1`,
					creditedPull, creditedRepository, testPullIDOf(creditedRepository, creditedPull))
			},
			while: func(r *creditedPullRig) { r.recordProjectID(creditedRepository) },
			want:  &creditedIssue,
		},
		{
			name:   "the pull request's id",
			before: func(r *creditedPullRig) { r.recordProjectID(creditedRepository) },
			while:  func(r *creditedPullRig) { r.refresh() },
			want:   &creditedIssue,
		},
		{
			name: "a refresh that credits the pull request",
			before: func(r *creditedPullRig) {
				r.recordProjectID(creditedRepository)
				r.exec(`update pull_request_heads set issue_key = null, attribution_source = 'none' where number = $1`, creditedPull)
			},
			while: func(r *creditedPullRig) { r.refresh() },
			want:  &creditedIssue,
			moves: 1,
		},
		{
			name: "the event of another pull request",
			before: func(r *creditedPullRig) {
				r.recordProjectID(creditedRepository)
				r.exec(`update pull_request_heads set issue_key = null, attribution_source = 'none', pull_repository_id = $2, pull_request_id = $3 where number = $1`,
					creditedPull, creditedRepository, testPullIDOf(creditedRepository, creditedPull))
				r.exec(`update delivery_pull_requests set issue_key = null where number = $1`, creditedPull)
			},
			while: func(r *creditedPullRig) {
				at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
				r.event(at, map[string]string{"title": "other work", "head_ref": "other", "head_sha": "8181818181818181818181818181818181818181",
					"pull_repository_id": "41", "pull_request_id": "999999", "state": "closed", "merged": "true", "merged_at": at,
					"merge_commit_sha": "9292929292929292929292929292929292929292"})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCreditedPullRig(t, "merged", &creditedIssue, creditedIssue+": the work", true)
			tc.before(r)
			pause := &pauseAfterQuery{sql: r.attributor.batchQuery, paused: make(chan struct{}), release: make(chan struct{})}
			traced := storetest.Traced(t, r.pool, pause, nil)
			walked := make(chan error, 1)
			go func() {
				_, err := r.attributor.AttributePullRequests(r.ctx, traced, r.broker, AttributionResolveBatch)
				walked <- err
			}()
			select {
			case <-pause.paused:
			case err := <-walked:
				t.Fatalf("the pass ended before its judgement paused: %v", err)
			}
			tc.while(r)
			close(pause.release)
			if err := <-walked; err != nil {
				t.Fatal(err)
			}
			r.storedPass()
			if head := readHead(t, r.ctx, r.pool, deliveryRepo, creditedPull); !sameText(head.IssueKey, tc.want) {
				t.Errorf("the head row is credited to %q, want %q", creditedTo(head.IssueKey), creditedTo(tc.want))
			}
			if moves := attributionEvents(t, r.ctx, r.pool, creditedIssue); len(moves) != tc.moves {
				t.Errorf("%s has the attribution moves %+v, want %d", creditedIssue, moves, tc.moves)
			}
		})
	}
}

// Another project's record of the same repository lets the read ask for the commits, and the judgement
// after them is the one that answers: the id is recorded during that one.
func TestAReadDuringWhichTheProjectsIDIsRecordedAnswersTheStoredIssue(t *testing.T) {
	t.Parallel()
	r := newCreditedPullRig(t, "open", &creditedIssue, creditedIssue+": the work", false)
	seedProjectRepositoryID(t, r.ctx, r.pool, "OTHR", deliveryRepo, creditedRepository)
	pause := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
	pause.skip.Store(1)
	traced := storetest.Traced(t, r.pool, pause, nil)
	type read struct {
		answer CommitPulls
		err    error
	}
	answered := make(chan read, 1)
	go func() {
		answer, err := r.attributor.ReadPullRequestHead(r.ctx, traced, r.fake.newTestClient(), nil, deliveryRepo, creditedPull, time.Now(), HeadAnswers{})
		answered <- read{answer, err}
	}()
	select {
	case <-pause.paused:
	case got := <-answered:
		t.Fatalf("the read ended before its judgement paused: %+v, %v", got.answer, got.err)
	}
	r.recordProjectID(creditedRepository)
	close(pause.release)
	if got := <-answered; got.err != nil || len(got.answer.Heads) != 1 || !sameText(got.answer.Heads[0].IssueKey, &creditedIssue) {
		t.Errorf("the read answers %+v, %v, want one head of %s", got.answer.Heads, got.err, creditedIssue)
	}
}

func TestAPullRequestWithOnlyADeliveryRowKeepsItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state  string
		unread bool
	}{{state: "open"}, {state: "merged"}, {state: "merged", unread: true}} {
		t.Run(fmt.Sprintf("%s, its inputs never read: %t", tc.state, tc.unread), func(t *testing.T) {
			t.Parallel()
			state := tc.state
			r := newCreditedPullRig(t, state, &creditedIssue, creditedIssue+": the work", true)
			r.exec(`delete from pull_request_heads where number = $1`, creditedPull)
			if tc.unread {
				r.exec(`update delivery_pull_requests set attribution_title_keys = null, attribution_cited_issues = null,
					attribution_branch_keys = null, attribution_commit_keys = null where number = $1`, creditedPull)
			}
			answer, err := r.attributor.ReadPullRequestHead(r.ctx, r.pool, r.fake.newTestClient(), nil, deliveryRepo, creditedPull, time.Now(), HeadAnswers{})
			if err != nil || len(answer.Heads) != 1 || !sameText(answer.Heads[0].IssueKey, &creditedIssue) {
				t.Errorf("a read that stores nothing answers %+v, %v, want one head of %s", answer.Heads, err, creditedIssue)
			}
			r.ownEvent(state, creditedIssue+": the work")
			r.want("after its first event", &creditedIssue, attributionRuleUnidentified, false)
			r.refresh()
			r.want("after a refresh", &creditedIssue, attributionRuleUnidentified, false)
			if moves := attributionEvents(t, r.ctx, r.pool, creditedIssue); len(moves) != 0 {
				t.Errorf("%s has the attribution moves %+v, want none", creditedIssue, moves)
			}
		})
	}
}

// An event of the row's own second decides the row's issue. It keeps the row's read time, unless it
// changes that issue. The rule must follow, or a pull request that waits for an id is never read again.
func TestAnEventOfTheRowsOwnSecondLeavesThePullRequestWaitingForAnID(t *testing.T) {
	t.Parallel()
	const other = creditedRepository + 1
	title := creditedIssue + ": the work"
	first := func(r *creditedPullRig, state, title string, issue *string) {
		r.t.Helper()
		r.exec(`update pull_request_heads set event_at = event_at - interval '1 hour' where number = $1`, creditedPull)
		r.ownEvent(state, title)
		r.want("after the first event", issue, AttributionRuleVersion, false)
	}
	for _, tc := range []struct {
		name   string
		before func(r *creditedPullRig, state string)
		want   *string
		rule   int
		unread bool
	}{
		{name: "the first event takes the delivery row's issue", rule: attributionRuleUncredited, before: func(r *creditedPullRig, _ string) {
			r.recordProjectID(other)
			r.exec(`delete from pull_request_heads where number = $1`, creditedPull)
		}},
		{name: "a second event takes the issue", rule: attributionRuleUncredited, unread: true, before: func(r *creditedPullRig, state string) {
			r.recordProjectID(creditedRepository)
			first(r, state, title, &creditedIssue)
			r.recordProjectID(other)
		}},
		{name: "a second event keeps the issue", want: &creditedIssue, rule: attributionRuleUnidentified, before: func(r *creditedPullRig, state string) {
			r.recordProjectID(creditedRepository)
			first(r, state, title, &creditedIssue)
			r.exec(`update project_repository_ids set repository_id = null`)
		}},
		{name: "a second event names an issue", rule: attributionRuleUncredited, before: func(r *creditedPullRig, state string) {
			seedProjectRepositoryID(r.t, r.ctx, r.pool, "OTHR", deliveryRepo, creditedRepository)
			r.exec(`update pull_request_heads set issue_key = null, attribution_source = 'none' where number = $1`, creditedPull)
			r.exec(`update delivery_pull_requests set issue_key = null where number = $1`, creditedPull)
			r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
			first(r, state, "the work", nil)
		}},
	} {
		for _, state := range []string{"open", "merged"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				t.Parallel()
				r := newCreditedPullRig(t, state, &creditedIssue, title, true)
				tc.before(r, state)
				r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
				r.ownEvent(state, title)
				r.want("after the event of the row's own second", tc.want, tc.rule, tc.unread)
				r.recordProjectID(creditedRepository)
				r.exec(`update project_repository_ids set recorded_at = now()`)
				r.want("once its project's id is recorded", tc.want, tc.rule, true)
				r.refresh()
				r.want("after its refresh", &creditedIssue, AttributionRuleVersion, false)
			})
		}
	}
}

// A repository that takes the name of another gives its pull requests the numbers of the other's.
func TestAnotherPullRequestOfTheSameNameAndNumberKeepsNoIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		cut, merged bool
	}{
		{name: "its first event is whole"},
		{name: "its first event has a cut body", cut: true},
		{name: "its first event has a cut body and names a merge without its commit", cut: true, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCreditedPullRig(t, "open", &creditedIssue, creditedIssue+": the work", false)
			r.refresh()
			r.want("before the other pull request's event", &creditedIssue, attributionRuleUnidentified, false)
			other := map[string]string{"title": "other work", "head_ref": "other", "head_sha": "8181818181818181818181818181818181818181",
				"pull_repository_id": "41", "pull_request_id": "999999"}
			if tc.cut {
				other["body_truncated"] = "true"
			}
			if tc.merged {
				other["state"], other["merged"], other["merged_at"] = "closed", "true", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			}
			event := func(ago time.Duration) {
				t.Helper()
				r.event(time.Now().Add(-ago).UTC().Format(time.RFC3339), other)
				if head := readHead(t, r.ctx, r.pool, deliveryRepo, creditedPull); head.IssueKey != nil {
					t.Errorf("pull request 999999 of repository 41 keeps %s, the issue of another pull request", *head.IssueKey)
				}
			}
			event(time.Hour)
			if tc.cut && !r.due() {
				t.Error("after an event with a cut body the reconcile does not offer the pull request a refresh")
			}
			delete(other, "body_truncated")
			event(time.Minute)
			if moves := attributionEvents(t, r.ctx, r.pool, creditedIssue); len(moves) != 1 {
				t.Errorf("%s has the attribution moves %+v, want the one that takes the pull request from it", creditedIssue, moves)
			}
		})
	}
}

func TestAMergedPullRequestWithoutAnIssueIsOfferedWhileAnotherWaitsForAnID(t *testing.T) {
	t.Parallel()
	r := newCreditedPullRig(t, "merged", &creditedIssue, creditedIssue+": the work", false)
	r.refresh()
	r.want("while its project's id is unknown", &creditedIssue, attributionRuleUnidentified, false)
	at := time.Now().UTC().Add(-time.Hour)
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: deliveryRepo, Number: 773, HeadSHA: fmt.Sprintf("%040x", 773), HeadRef: "topic", BaseRef: "main", State: "merged",
		AttributionSource: string(sourceNone), AttributionComplete: true, EventAt: &at, CheckedAt: &at,
		MergeCommitSHA: fmt.Sprintf("%040x", 774), MergedAt: &at, FromEvent: true,
	}); err != nil {
		t.Fatal(err)
	}
	due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil || len(due) != 1 || due[0].Number != 773 {
		t.Errorf("the reconcile offers %+v, %v, want #773, whose event carried no GitHub ids", due, err)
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
		name        string
		credited    bool
		projectID   int64
		creditAfter bool
	}{
		{name: "keeps existing credit", credited: true, projectID: writerForkID, creditAfter: true},
		{name: "waits for new credit", projectID: writerForkID, creditAfter: true},
		{name: "clears credit when the ID differs", credited: true, projectID: writerOtherID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, p, reads := newUninstalledMergedParentRig(t)
			seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, 0)
			var issue string
			rule := attributionRuleUncredited
			if tc.credited {
				issue, rule = r.issue, attributionRuleUnidentified
			}
			r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, issue: issue})
			attributor, broker := NewAttributor(), events.NewBroker()
			now := time.Now()
			firstRead := now.Add(-2 * ParentPullRequestReadEvery).Truncate(time.Microsecond)
			if err := attributor.RefreshPullRequestHead(r.ctx, r.pool, r.client, broker, nil, p.repo, p.number, firstRead); err != nil {
				t.Fatal(err)
			}
			r.check("after reading before the project records an ID", p, writerWant{
				issue: issue, headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, commits: -1,
			})
			if head := readHead(t, r.ctx, r.pool, p.repo, p.number); head.State != "merged" || head.attributionRule != rule {
				t.Errorf("the first read stored state %s and rule %d, want merged and rule %d", head.State, head.attributionRule, rule)
			}
			var parentID, forkID int64
			var factsAt time.Time
			var projects []string
			if err := r.pool.QueryRow(r.ctx, `
				select pull_repository_id, held_repository_id, facts_at,
					array(select b.project from project_repository_ids b
						where b.repository_id = coalesce(h.held_repository_id, h.pull_repository_id) order by b.project)
				from pull_request_heads h where h.repo = $1 and h.number = $2
			`, p.repo, p.number).Scan(&parentID, &forkID, &factsAt, &projects); err != nil {
				t.Fatalf("read the stored repository IDs and first read time: %v", err)
			}
			if parentID != testRepositoryID(parentRepo) || forkID != writerForkID || !factsAt.Equal(firstRead) || len(projects) != 0 {
				t.Errorf("first read stored parent ID %d, held fork ID %d, facts_at %s, and matching projects %v, want IDs %d and %d at %s with no matching project",
					parentID, forkID, factsAt, projects, testRepositoryID(parentRepo), writerForkID, firstRead)
			}
			reconcile := NewReconcile(r.pool, r.client, broker, attributor)
			if err := reconcile.ReadParentPullRequests(r.ctx, now); err != nil {
				t.Fatalf("parent pass while the project ID is unknown: %v", err)
			}
			if got := reads.Load(); got != 1 {
				t.Errorf("pull request reads before the project ID is recorded = %d, want 1 (the initial refresh)", got)
			}
			if head := readHead(t, r.ctx, r.pool, p.repo, p.number); head.CheckedAt == nil || !head.CheckedAt.Equal(firstRead) {
				t.Errorf("before a project records the fork ID, checked_at = %v, want the first read time %s", head.CheckedAt, firstRead)
			}

			seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, tc.projectID)
			if err := reconcile.ReadParentPullRequests(r.ctx, now); err != nil {
				t.Fatalf("parent pass after recording the project ID: %v", err)
			}
			if got := reads.Load(); got != 2 {
				t.Errorf("pull request reads after the project ID is recorded = %d, want 2 (including the eligible retry)", got)
			}
			issue = ""
			if tc.creditAfter {
				issue = r.issue
			}
			r.check("after the parent pass retries with a recorded project ID", p, writerWant{
				issue: issue, headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, commits: -1,
			})
		})
	}
}

func TestAFirstParentReadThroughKeepsTheForkWhenItsCreditIsOvertaken(t *testing.T) {
	t.Parallel()
	r, p, reads := newUninstalledMergedParentRig(t)
	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, writerForkID)
	attributor, broker := NewAttributor(), events.NewBroker()
	pulls, err := attributor.ReadCommitPulls(r.ctx, r.pool, r.client, nil, forkRepo, p.sha(), time.Now())
	if err != nil || !pulls.AtHead || len(pulls.Heads) != 1 {
		t.Fatalf("read through the fork: got %+v, %v, want one parent head", pulls, err)
	}
	if head := pulls.Heads[0]; head.Repo != p.repo || head.ReadVia != forkRepo || creditedTo(head.IssueKey) != r.issue {
		t.Fatalf("the read returned %+v, want %s read via %s and credited to %s", head, p.repo, forkRepo, r.issue)
	}
	if row := r.row(p.repo, p.number); row.found {
		t.Fatalf("the parent already has a row: %+v", row)
	}

	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, 0)
	if written, err := StoreCommitPulls(r.ctx, r.pool, broker, pulls, StoredCommitPulls{}); err != nil || written != 1 {
		t.Fatalf("store the overtaken read: wrote %d rows, %v, want one", written, err)
	}
	if row := r.row(p.repo, p.number); !row.found || row.issue != "" || row.complete || row.read || row.readVia != forkRepo {
		t.Errorf("first row after the recheck refused credit: %+v, want unread and uncredited with read_via %s", row, forkRepo)
	}

	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, writerForkID)
	if err := NewReconcile(r.pool, r.client, broker, attributor).ReadParentPullRequests(r.ctx, time.Now()); err != nil {
		t.Fatalf("retry the overtaken read: %v", err)
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("the retry read the parent pull request %d times, want 1 using the fork's installation", got)
	}
	r.check("after the parent pass retries the overtaken read", p, writerWant{
		issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, commits: -1,
	})
}

func newUninstalledMergedParentRig(t *testing.T) (*writerRig, writerPull, *atomic.Int32) {
	t.Helper()
	r := newWriterRig(t, false)
	seedProjectRepositoryID(t, r.ctx, r.pool, "OMP", writerRenamed, 0)
	p := r.serve(writerPull{number: 85, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "the work"})
	payload := parentPullJSON(p.number, p.title, p.headRef, p.sha(), "closed")
	payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
	r.fake.handle(fmt.Sprintf("GET /repos/%s/commits/%s/pulls", forkRepo, p.sha()), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{payload})
	})
	reads := &atomic.Int32{}
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, p.number), func(w http.ResponseWriter, req *http.Request) {
		if got := installationIDFromToken(req); got != r.fake.installID {
			t.Errorf("parent pull request read used installation %d, want the fork's installation %d", got, r.fake.installID)
		}
		reads.Add(1)
		mustEncode(t, w, payload)
	})
	return r, p, reads
}
