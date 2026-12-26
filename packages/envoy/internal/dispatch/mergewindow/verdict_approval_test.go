package mergewindow_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An approval Dispatch records reaches the window's verdict at once: the event that approves a
// document a gated step names journals an approval row, whose insert wakes the evaluator, and the
// pass that decides it finds the holder the bot now takes. With no row, only the next periodic
// pass, mergewindow.PassInterval later, would judge the change. The control is a result recorded
// for an issue, which wakes the window through a row of its own, so the rig's wake is shown to
// work; an approval of a document no gated step names journals no row.
func TestMergeWindowDecidesAnApprovalRecordedInDispatchAtOnce(t *testing.T) {
	t.Parallel()
	const bound = 60 * time.Second
	r := newVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.namePullRequestByDaemon(t, 1, "ACME-1", "ACME")
	r.requireApproval("ACME")
	spec := r.document(t, "ACME-1", "spec.md", true)
	notes := r.document(t, "ACME-1", "notes.md", false)
	r.h.Reconcile()

	r.h.Evaluator.Clock, r.h.Evaluator.OnEvaluation = nil, nil
	ctx, cancel := context.WithCancel(context.Background())
	hub := &pglisten.Hub{Owner: "verdict-approval-test", Dial: r.h.Store.Pool.Listener}
	wake := hub.Wake(mergewindow.MergeWindowChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	hubDone, runDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	testcleanup.Add(t, func() { cancel(); <-runDone; <-hubDone })
	testwait.Receive(t, "the window's listener to connect", connected)
	go func() { defer close(runDone); mergewindow.Run(ctx, r.h.Evaluator, r.h.Store.Pool, wake) }()
	testwait.WithinPolling(t, bound, 100*time.Millisecond, "the first decision of #2", func() bool {
		var decided int
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_decisions where repo = $1 and number = 2`, mergewindowtest.Repo).Scan(&decided); err != nil {
			t.Fatal(err)
		}
		return decided == 1
	})
	if _, verdict, holders := decisionOf(t, r, 2); verdict != "free" {
		t.Fatalf("before ACME-1's spec is approved, #2's decision is %s by %s; want free", verdict, holders)
	}

	since := journalLastID(t, r)
	appendIssueEvent(t, r, "ACME-2", "result.recorded")
	requireDecidedWithin(t, r, "the control: a result recorded for ACME-2", since, bound)

	unnamed := r.approve(t, "ACME-1", notes)
	approved := r.approve(t, "ACME-1", spec)
	testwait.WithinPolling(t, bound, 100*time.Millisecond, "the approval of ACME-1's spec to hold #2 behind #1", func() bool {
		var decided bool
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select exists (select 1 from merge_window_events
			where repo = $1 and kind = 'approval' and source_id = $2 and decided_at is not null)`, mergewindowtest.Repo, approved).Scan(&decided); err != nil {
			t.Fatal(err)
		}
		_, verdict, holders := decisionOf(t, r, 2)
		return decided && verdict == "held" && holders == "1"
	})
	var journalled int
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_events where repo = $1 and kind = 'approval' and source_id = $2`,
		mergewindowtest.Repo, unnamed).Scan(&journalled); err != nil || journalled != 0 {
		t.Fatalf("the approval of a document no gated step names journalled %d rows (%v); want none", journalled, err)
	}
}

// document records issue's document name at version 1: its primary document where primary, and
// otherwise a document no role names. It answers the document's id.
func (r *verdictRig) document(t *testing.T, issue, name string, primary bool) string {
	t.Helper()
	var id string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, split_part($1, '-', 1), replace($2, '.', '-'), $2, 'doc', $3, '{"kind":"user","id":"alice"}') returning id::text`,
		issue, name, primary).Scan(&id); err != nil {
		t.Fatalf("record %s of %s: %v", name, issue, err)
	}
	if _, err := r.h.Store.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'Version 1.')`, id); err != nil {
		t.Fatalf("record version 1 of %s of %s: %v", name, issue, err)
	}
	return id
}

// approve records Alice's approval of version 1 of document of issue, with the event Dispatch
// appends for it, and answers the event's id.
func (r *verdictRig) approve(t *testing.T, issue, document string) string {
	t.Helper()
	var event string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `with review as (
			insert into artifact_reviews (artifact_id, version, state, actor) values ($2, 1, 'approved', '{"kind":"user","id":"alice"}'))
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), 'artifact.approved', '{"kind":"user","id":"alice"}',
			jsonb_build_object('artifact_id', $2::text, 'version', 1), false)
		returning id::text`, issue, document).Scan(&event); err != nil {
		t.Fatalf("approve version 1 of %s of %s: %v", document, issue, err)
	}
	return event
}
