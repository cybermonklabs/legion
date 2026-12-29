package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type joinedMergeRig struct {
	taskWorkflowRig
	producer, freed string
}

func newJoinedMergeRig(t *testing.T) joinedMergeRig {
	t.Helper()
	const repo = "acme/widgets"
	rig := joinedMergeRig{taskWorkflowRig: newTaskWorkflowRig(t)}
	rig.producer, rig.freed = rig.routeTour.issue(t).Key, rig.routeTour.issue(t).Key
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	at := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	repositoryID, boundID := testPullIDs(repo, 73)
	bound := delivery.PullRequestHead{
		Repo: repo, Number: 73, HeadSHA: taskWorkflowHead, HeadRef: "deps/x", BaseRef: "main", BaseSHA: originalPullBaseCommit,
		State: "merged", MergeCommitSHA: strings.Repeat("d1", 20), PullRepositoryID: repositoryID, PullRequestID: boundID,
		VerifiedHeadRepository: repo, PullRequestAuthor: "renovate[bot]", URL: "https://github.com/acme/widgets/pull/73",
		AttributionSource: "none", AttributionComplete: true, EventAt: &at, CheckedAt: &at, MergedAt: &at,
	}
	joined := bound
	joined.Number, joined.URL, joined.HeadRef = 72, "https://github.com/acme/widgets/pull/72", "work"
	joined.HeadSHA, joined.MergeCommitSHA = strings.Repeat("a1", 20), bound.HeadSHA
	joined.IssueKey, joined.AttributionSource = &rig.producer, "branch"
	_, joined.PullRequestID = testPullIDs(repo, 72)
	for _, head := range []delivery.PullRequestHead{bound, joined} {
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
			t.Fatalf("store the merged pull request #%d: %v", head.Number, err)
		}
	}
	return rig
}

func (rig joinedMergeRig) blockFreed(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "block an issue by the one that the merge delivers", `
		insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, rig.freed, rig.producer)
}

func (rig joinedMergeRig) planWaitsFor(t *testing.T, issue string, whileItWaits func()) []string {
	t.Helper()
	ctx := t.Context()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	recorder := &storetest.StatementRecorder{}
	config := rig.served.deps.Store.Pool.Config()
	config.ConnConfig.Tracer = recorder
	_, handler, pid := oneConnectionServerOn(t, rig.served.deps, config)
	request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	answers := make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		answers <- answer
	}()
	defer func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the plan writer to stop before its pool closes", finished)
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answers); early {
		t.Fatalf("the plan answered before it waited for %s: %d %s", issue, answer.Code, answer.Body)
	}
	if holds, err := storetest.HoldsTransactionID(ctx, rig.database, pid); err != nil || holds {
		t.Fatalf("the plan waits for %s with a transaction id: %t, %v", issue, holds, err)
	}
	var xid *string
	if err := rig.database.Pool.QueryRow(ctx, `select backend_xid::text from pg_stat_activity
		where pid = $1 and datname = current_database()`, pid).Scan(&xid); err != nil || xid != nil {
		t.Fatalf("plan backend %d has backend_xid %v, %v; want NULL", pid, xid, err)
	}
	var locks int
	if err := holder.QueryRow(ctx, `select count(*) from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&locks); err != nil || locks != 1 {
		t.Fatalf("holder has %d advisory locks, %v; want only %s", locks, err, issue)
	}
	whileItWaits()
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "save the plan once "+issue+" is free", testwait.Receive(t, "the plan's answer", answers), http.StatusOK)
	return recorder.Statements()
}

func (rig joinedMergeRig) requireBindingEvents(t *testing.T) {
	t.Helper()
	for _, want := range []struct{ issue, event string }{
		{rig.issue.Key, delivery.FinalizedEventType}, {rig.issue.Key, delivery.AttributionEventType}, {rig.freed, model.IssueEligibilityChangedEventType},
	} {
		var found int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`, want.issue, want.event).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != 1 {
			t.Errorf("%s holds %d %s events, want 1", want.issue, found, want.event)
		}
	}
}

func TestAPlanThatBindsAMergedPullRequestTakesEachIssueItFreesBeforeItWrites(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]func(joinedMergeRig) string{
		"the plan's issue":           func(rig joinedMergeRig) string { return rig.issue.Key },
		"an issue the merge unlocks": func(rig joinedMergeRig) string { return rig.freed },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newJoinedMergeRig(t)
			rig.blockFreed(t)
			rig.planWaitsFor(t, held(rig), func() {})
			rig.requireBindingEvents(t)
		})
	}
}

func TestAPlanBeginsAnewWhenItsPullRequestFreesAnotherIssueWhileItWaits(t *testing.T) {
	t.Parallel()
	rig := newJoinedMergeRig(t)
	statements := rig.planWaitsFor(t, rig.issue.Key, func() { rig.blockFreed(t) })
	begins := 0
	for _, statement := range statements {
		if strings.Contains(statement, "pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)") {
			begins++
		}
	}
	if begins != 2 {
		t.Fatalf("plan took the dependency lock in %d transactions, want a rollback followed by one new transaction", begins)
	}
	rig.requireBindingEvents(t)
}
