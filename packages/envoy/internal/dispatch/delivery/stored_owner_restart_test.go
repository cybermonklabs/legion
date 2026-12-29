package delivery

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireWriteBeginsAnew(t *testing.T, pool *store.Pool, issue string, whileItWaits func(), write func(*store.Pool) error) {
	t.Helper()
	holder := holdIssueOwnerLock(t, t.Context(), pool, issue)
	recorder := &storetest.StatementRecorder{}
	writer, pid := oneConnectionPool(t, storetest.Traced(t, pool, recorder, nil))
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- write(writer)
	}()
	defer func() {
		_ = holder.Rollback(t.Context())
		testwait.Receive(t, "the restarted write to stop before its pool closes", finished)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("the write answered before it waited for %s: %v", issue, err)
	}
	whileItWaits()
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the restarted write", done); err != nil {
		t.Fatal(err)
	}
	begins := 0
	for _, statement := range recorder.Statements() {
		if strings.HasPrefix(statement, "begin") {
			begins++
		}
	}
	if begins != 2 {
		t.Errorf("the write began %d transactions, want a rollback followed by one new transaction", begins)
	}
}

func blockIssue(t *testing.T, pool *store.Pool, dependent, blocker string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, blocker); err != nil {
		t.Fatal(err)
	}
}

func freedIssueEvent(issue, blocker string) model.Event {
	return model.Event{IssueKey: &issue, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor,
		Payload: model.IssueEligibilityChangedEventPayload{Key: issue, IssueEligibility: model.NewIssueEligibility([]string{blocker})}}
}

func TestAStoredPassBeginsAnewWhenItsPullRequestChangesWhileItWaits(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"another write moves the pull request", "the merge comes to free another issue"} {
		t.Run(race, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			if _, err := m.pool.Exec(m.ctx, `insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, gadgetsRepo); err != nil {
				t.Fatal(err)
			}
			const number = 2831
			m.merge(number, &firstSourcePull{title: "the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"the work"}})
			m.link(m.issues.own, firstSourceURL(number))
			before := issueWindowEvents(t, m.pool)
			left := m.issues.bystander
			var freed []model.Event
			requireWriteBeginsAnew(t, m.pool, m.issues.bystander, func() {
				if race == "the merge comes to free another issue" {
					blockIssue(t, m.pool, m.issues.other, m.issues.own)
					freed = []model.Event{freedIssueEvent(m.issues.other, m.issues.own)}
					return
				}
				left = m.issues.other
				if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, gadgetsRepo, number, left); err != nil {
					t.Fatal(err)
				}
			}, func(writer *store.Pool) error {
				_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
				return err
			})
			m.credited(number, "the restarted stored pass", m.issues.own)
			reason := "the external link " + firstSourceURL(number) + " on " + m.issues.own
			want := attributionMoveEvents(gadgetsRepo, number, firstSourceURL(number), &left, &m.issues.own, string(sourceExternalLink), reason)
			want = append(want, model.Event{IssueKey: &m.issues.own, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{
				Repository: gadgetsRepo, Number: number, Head: firstSourceHead(number), Merge: firstSourceMerge(number), State: "merged", Base: "main", Protected: true,
			}})
			requireIssueWindowEvents(t, m.pool, before, append(want, freed...)...)
		})
	}
}

func TestADefaultBranchWriteBeginsAnewWhenItsCorrectionFreesAnotherIssueWhileItWaits(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue, dependent := seedHeadIssue(t, ctx, pool, 2841), seedHeadIssue(t, ctx, pool, 2842)
	if err := recordRepositoryBranch(ctx, pool, broker, "acme/widgets", "trunk", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	head := attributedHeadRow(2841, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	before := issueWindowEvents(t, pool)
	requireWriteBeginsAnew(t, pool, issue, func() { blockIssue(t, pool, dependent, issue) }, func(writer *store.Pool) error {
		return recordRepositoryBranch(ctx, writer, broker, "acme/widgets", "main", time.Now())
	})
	requireIssueWindowEvents(t, pool, before,
		model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{
			Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true,
		}},
		freedIssueEvent(dependent, issue))
}
