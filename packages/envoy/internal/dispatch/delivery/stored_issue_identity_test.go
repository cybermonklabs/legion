package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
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
			if tc.merged {
				want := func(merge string) {
					t.Helper()
					var repositoryID, pullID int64
					var head, state, landed string
					if err := r.pool.QueryRow(r.ctx, `
						select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0), head_sha, state, merge_commit_sha
						  from pull_request_heads where repo = $1 and number = $2`,
						deliveryRepo, creditedPull).Scan(&repositoryID, &pullID, &head, &state, &landed); err != nil {
						t.Fatal(err)
					}
					if repositoryID != 41 || pullID != 999999 || head != other["head_sha"] || state != "merged" || landed != merge {
						t.Errorf("stored pull = (%d, %d), head %q, state %q, merge %q; want (41, 999999), head %q, merged, merge %q",
							repositoryID, pullID, head, state, landed, other["head_sha"], merge)
					}
				}
				want("")
				if !r.due() {
					t.Error("a complete body does not supply the missing merge commit, so the replacement should still be due")
				}
				other["merge_commit_sha"] = "8282828282828282828282828282828282828282"
				event(0)
				want(other["merge_commit_sha"])
				if moves := attributionEvents(t, r.ctx, r.pool, creditedIssue); len(moves) != 1 {
					t.Errorf("%s has the attribution moves %+v after merge proof, want no second move", creditedIssue, moves)
				}
			}
		})
	}
}

func TestUnavailableReadOffersIdentifiedPullWithUnsettledMergeFacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route string
		unordered   bool
		merge       string
		wantOffer   bool
	}{
		{name: "unordered_base", unordered: true, merge: "7272727272727272727272727272727272727272", wantOffer: true},
		{name: "missing_merge_commit", wantOffer: true},
		{name: "window_unordered_base", route: "window", unordered: true, merge: "7272727272727272727272727272727272727272", wantOffer: true},
		{name: "parent_missing_merge_commit", route: "parent", wantOffer: true},
		{name: "completed_merge", merge: "7272727272727272727272727272727272727272"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCreditedPullRig(t, "merged", &creditedIssue, creditedIssue+": the work", false)
			r.recordProjectID(creditedRepository)
			r.ownEvent("merged", creditedIssue+": the work")
			r.exec(`update pull_request_heads set base_sha_unordered = $2, merge_commit_sha = $3, checked_at = null
				where number = $1`, creditedPull, tc.unordered, tc.merge)
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/772", func(w http.ResponseWriter, req *http.Request) {
				http.NotFound(w, req)
			})
			now := time.Now().UTC().Truncate(time.Second)
			client := fake.newTestClient()
			switch tc.route {
			case "window":
				r.attributor.WithMergeWindow([]string{r.repo})
				if err := r.attributor.RefreshPullRequestHead(r.ctx, r.pool, client, r.broker, nil, r.repo, creditedPull, now); err != nil {
					t.Fatal(err)
				}
			case "parent":
				r.exec(`update pull_request_heads set read_via = 'acme/fork' where number = $1`, creditedPull)
				if _, err := r.attributor.freshPullRequestHead(r.ctx, r.attributor.waits, r.pool, client, r.broker,
					nil, r.repo, creditedPull, now, headReadMode{}); err != nil {
					t.Fatal(err)
				}
			default:
				if _, err := r.attributor.refreshPullRequestHead(r.ctx, r.attributor.waits, r.pool, client, r.broker,
					r.repo, creditedPull, now); err != nil {
					t.Fatal(err)
				}
			}
			var repositoryID, pullID int64
			var stamp time.Time
			var unordered bool
			var merge string
			if err := r.pool.QueryRow(r.ctx, `select pull_repository_id, pull_request_id, checked_at, base_sha_unordered, merge_commit_sha
				from pull_request_heads where repo = $1 and number = $2`, r.repo, creditedPull).
				Scan(&repositoryID, &pullID, &stamp, &unordered, &merge); err != nil {
				t.Fatal(err)
			}
			if repositoryID != creditedRepository || pullID != 772772 || !stamp.Equal(now) || unordered != tc.unordered || merge != tc.merge {
				t.Fatalf("unavailable read left identity (%d, %d), stamp %s, unordered %t, merge %q; want the same identified facts stamped at %s",
					repositoryID, pullID, stamp, unordered, merge, now)
			}
			offers := func(at time.Time) []PullRequestHead {
				t.Helper()
				if tc.route == "parent" {
					rows, err := listDueParentPullRequests(r.ctx, r.pool, at, ReconcileInterval, PullRequestHeadBatch)
					if err != nil {
						t.Fatal(err)
					}
					return rows
				}
				rows, err := StalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch, at, at.Add(-ReconcileInterval/2))
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			if rows := offers(now); len(rows) != 0 {
				t.Fatalf("the failed read has no backoff: %v", rows)
			}
			rows := offers(now.Add(ReconcileInterval))
			if tc.wantOffer && (len(rows) != 1 || rows[0].Number != creditedPull || rows[0].taskBaseDue) {
				t.Errorf("next ordinary repair offers = %v, want the identified pull #%d", rows, creditedPull)
			}
			if !tc.wantOffer && len(rows) != 0 {
				t.Errorf("next ordinary repair offers = %v, want none for a complete merge", rows)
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
					read_via, checked_at, facts_at, attribution_rule, attribution_complete, pull_repository_id, pull_request_id, held_repository_id)
				values ($1, 85, $2, 'legion/work', 'main', 'merged', $3, 'branch', 'the work', $4, $5, $6, $6, $7, true, 41, 4185, $8)
			`, parentRepo, fmt.Sprintf("%040x", 85), issue, "https://github.com/"+parentRepo+"/pull/85", deliveryRepo, checked,
				tc.rule, creditedRepository); err != nil {
				t.Fatal(err)
			}
			for _, want := range []int{0, 1} {
				due, err := listDueParentPullRequests(ctx, pool, checked.Add(ParentPullRequestReadEvery), ParentPullRequestReadEvery, 100)
				if err != nil || len(due) != want {
					t.Errorf("the parent pass offers %+v, %v, want %d", due, err, want)
				}
				seedProjectRepositoryID(t, ctx, pool, deliveryProject, deliveryRepo, creditedRepository)
			}
		})
	}
}
