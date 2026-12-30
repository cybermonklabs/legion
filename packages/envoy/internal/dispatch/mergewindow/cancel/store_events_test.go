package cancel_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

func TestARepeatedDeliveryAddsNoEventAndReopensOnlyAFailedOrHandedOffOne(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	d := delivery("guid-1")
	marker := func(guid string) {
		t.Helper()
		m := delivery(guid)
		m.Repo = "acme/gadgets"
		if got := record(t, pool, m, at(1_000_000)); got != cancel.EventInserted {
			t.Fatalf("record the marker %s = %s, want inserted", guid, got)
		}
	}
	var notices []string

	if got := record(t, pool, d, at(0)); got != cancel.EventInserted {
		t.Fatalf("the first delivery = %s, want inserted", got)
	}
	notices = append(notices, notified())
	events := due(t, pool, at(0))
	if len(events) != 1 {
		t.Fatalf("the due events = %+v, want the delivery's one", events)
	}
	recorded := events[0]
	want := cancel.Event{ID: recorded.ID, DeliveryKey: d.Key, GUID: d.GUID, Repo: d.Repo, Workflow: d.Workflow, Action: d.Action,
		HeadRef: d.HeadRef, HeadSHA: d.HeadSHA, BaseRef: d.BaseRef, BaseSHA: d.BaseSHA, IssuedAt: d.IssuedAt, ReceivedAt: at(0), NextDueAt: at(0)}
	if !reflect.DeepEqual(recorded, want) {
		t.Fatalf("the recorded event = %+v, want %+v", recorded, want)
	}

	if got := record(t, pool, d, at(5)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the open event again = %s, want unchanged", got)
	}
	if again := due(t, pool, at(5)); !reflect.DeepEqual(again, []cancel.Event{want}) {
		t.Fatalf("the open event after it was delivered again = %+v, want it as it was: %+v", again, want)
	}
	marker("guid-marker-1")
	notices = append(notices, notified())

	failed := claim(t, pool, at(10))
	if err := cancel.Persist(ctx, pool, failed.ID, failed.Owner, cancel.Progress{NextDueAt: at(15), First: &cancel.RefSnapshot{At: at(10), Base: "base-0"}}); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Decide(ctx, pool, failed.ID, failed.Owner, at(11), cancel.OutcomeFailed); err != nil {
		t.Fatal(err)
	}
	stale := d
	stale.IssuedAt = d.IssuedAt.Add(-time.Second)
	if got := record(t, pool, stale, at(15)); got != cancel.EventUnchanged {
		t.Fatalf("an older issuance of the failed event = %s, want unchanged", got)
	}
	if outcome := decision(t, pool, recorded.ID); outcome != string(cancel.OutcomeFailed) {
		t.Fatalf("the failed event after an older issuance is %q, want still failed", outcome)
	}
	marker("guid-marker-failed")
	notices = append(notices, notified())
	if got := record(t, pool, d, at(16)); got != cancel.EventReopened {
		t.Fatalf("a repeat of the failed event's own issuance = %s, want reopened", got)
	}
	notices = append(notices, notified())
	reopened := want
	reopened.ReceivedAt, reopened.NextDueAt = at(16), at(16)
	if again := due(t, pool, at(16)); !reflect.DeepEqual(again, []cancel.Event{reopened}) {
		t.Fatalf("the failed event replayed at the same issuance = %+v, want it open, due at its new receipt, with no reads: %+v", again, reopened)
	}
	retried := claim(t, pool, at(17))
	if err := cancel.Decide(ctx, pool, retried.ID, retried.Owner, at(18), cancel.OutcomeFailed); err != nil {
		t.Fatal(err)
	}

	reissued := d
	reissued.IssuedAt = at(19)
	if got := record(t, pool, reissued, at(20)); got != cancel.EventReopened {
		t.Fatalf("a later issuance of the failed event = %s, want reopened", got)
	}
	notices = append(notices, notified())
	reopened.IssuedAt, reopened.ReceivedAt, reopened.NextDueAt = at(19), at(20), at(20)
	if again := due(t, pool, at(20)); !reflect.DeepEqual(again, []cancel.Event{reopened}) {
		t.Fatalf("the failed event issued again = %+v, want it open, due at its receipt, with no reads: %+v", again, reopened)
	}

	handedOff := claim(t, pool, at(21))
	if err := cancel.Decide(ctx, pool, handedOff.ID, handedOff.Owner, at(22), cancel.OutcomeHandedOff); err != nil {
		t.Fatal(err)
	}
	for _, repeat := range []cancel.Delivery{reissued, d} {
		if got := record(t, pool, repeat, at(30)); got != cancel.EventUnchanged {
			t.Fatalf("a repeat issued at %s of the handed-off event issued at %s = %s, want unchanged", repeat.IssuedAt, reissued.IssuedAt, got)
		}
	}
	if outcome := decision(t, pool, recorded.ID); outcome != string(cancel.OutcomeHandedOff) {
		t.Fatalf("the handed-off event after repeats of its own and an earlier issuance is %q, want still handed off", outcome)
	}
	marker("guid-marker-handed-off")
	notices = append(notices, notified())
	reissued.IssuedAt = at(29)
	if got := record(t, pool, reissued, at(30)); got != cancel.EventReopened {
		t.Fatalf("a later issuance of the handed-off event = %s, want reopened", got)
	}
	notices = append(notices, notified())

	cancelled := claim(t, pool, at(31))
	if err := cancel.Decide(ctx, pool, cancelled.ID, cancelled.Owner, at(32), cancel.OutcomeCancelled); err != nil {
		t.Fatal(err)
	}
	later := reissued
	later.IssuedAt = at(39)
	for _, repeat := range []cancel.Delivery{reissued, later} {
		if got := record(t, pool, repeat, at(40)); got != cancel.EventUnchanged {
			t.Fatalf("a repeat issued at %s of the cancelled event issued at %s = %s, want unchanged", repeat.IssuedAt, reissued.IssuedAt, got)
		}
	}
	if outcome := decision(t, pool, recorded.ID); outcome != string(cancel.OutcomeCancelled) {
		t.Fatalf("the cancelled event delivered again is %q, want still cancelled", outcome)
	}

	keptDelivery := delivery("guid-kept")
	record(t, pool, keptDelivery, at(50))
	notices = append(notices, notified())
	kept := claim(t, pool, at(50))
	if err := cancel.Decide(ctx, pool, kept.ID, kept.Owner, at(51), cancel.OutcomeKept); err != nil {
		t.Fatal(err)
	}
	keptAgain := keptDelivery
	keptAgain.IssuedAt = at(59)
	if got := record(t, pool, keptAgain, at(60)); got != cancel.EventUnchanged {
		t.Fatalf("a later issuance of the kept event = %s, want unchanged", got)
	}
	if outcome := decision(t, pool, kept.ID); outcome != string(cancel.OutcomeKept) {
		t.Fatalf("the kept event delivered again is %q, want still kept", outcome)
	}

	second := d
	second.Workflow = "merge.yml"
	if got := record(t, pool, second, at(70)); got != cancel.EventInserted {
		t.Fatalf("the delivery for its repository's second workflow = %s, want inserted", got)
	}
	notices = append(notices, notified())
	marker("guid-marker-2")
	notices = append(notices, notified())

	wantNotices := []string{testRepo, "acme/gadgets", "acme/gadgets", testRepo, testRepo, "acme/gadgets", testRepo, testRepo, testRepo, "acme/gadgets"}
	if !slices.Equal(notices, wantNotices) {
		t.Fatalf("the notifications = %q, want %q: one for each insert and reopen, none for a delivery left as it stands", notices, wantNotices)
	}
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from merge_group_cancel_events where delivery_key = $1`, d.Key).Scan(&count); err != nil || count != 2 {
		t.Fatalf("the events of delivery %s = %d (%v), want one for each of its two workflows", d.Key, count, err)
	}
}

func TestTheDueEventsAndTheNextDueTime(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	nextDue := func() (time.Time, bool) {
		t.Helper()
		next, ok, err := cancel.NextDue(ctx, pool, claimer)
		if err != nil {
			t.Fatal(err)
		}
		return next.UTC(), ok
	}
	if _, ok := nextDue(); ok {
		t.Fatal("a next due time with no event")
	}
	record(t, pool, delivery("guid-a"), at(0))
	record(t, pool, delivery("guid-b"), at(10))
	guids := func(events []cancel.Event) []string {
		var names []string
		for _, e := range events {
			names = append(names, e.GUID)
		}
		return names
	}
	if got := guids(due(t, pool, at(0))); !slices.Equal(got, []string{"guid-a"}) {
		t.Fatalf("due at 0 s: %v", got)
	}
	if got := guids(due(t, pool, at(10))); !slices.Equal(got, []string{"guid-a", "guid-b"}) {
		t.Fatalf("due at 10 s: %v", got)
	}
	if next, ok := nextDue(); !ok || next != at(0) {
		t.Fatalf("the next due time = %s, %t; want 0 s", next, ok)
	}
	a := claim(t, pool, at(0))
	if next, _ := nextDue(); next != at(10) {
		t.Fatalf("the next due time with guid-a held until 60 s = %s, want guid-b's 10 s", next)
	}
	if held := due(t, pool, at(10)); len(held) != 2 || held[0].Owner != a.Owner {
		t.Fatalf("due at 10 s with guid-a held: %+v", held)
	}

	b := claim(t, pool, at(10))
	firstRead := cancel.RefSnapshot{At: at(10), Base: "base-1"}
	if err := cancel.Persist(ctx, pool, b.ID, b.Owner, cancel.Progress{NextDueAt: at(100), First: &firstRead}); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Release(ctx, pool, b.ID, b.Owner); err != nil {
		t.Fatal(err)
	}
	if next, _ := nextDue(); next != at(60) {
		t.Fatalf("the next due time = %s, want 60 s, when guid-a's claim and request deadline have passed", next)
	}
	if got := guids(due(t, pool, at(99))); !slices.Equal(got, []string{"guid-a"}) {
		t.Fatalf("due at 99 s: %v, want guid-b due at 100 s", got)
	}
	if err := cancel.Decide(ctx, pool, a.ID, a.Owner, at(61), cancel.OutcomeKept); err != nil {
		t.Fatal(err)
	}
	if next, _ := nextDue(); next != at(100) {
		t.Fatalf("the next due time = %s, want guid-b's 100 s", next)
	}

	again := claim(t, pool, at(100))
	secondRead := cancel.RefSnapshot{At: at(105), Branch: "moved", Base: "base-2"}
	if err := cancel.Persist(ctx, pool, again.ID, again.Owner, cancel.Progress{NextDueAt: at(105),
		First: &cancel.RefSnapshot{At: at(100), Branch: "other", Base: "base-9"}, Second: &secondRead}); err != nil {
		t.Fatal(err)
	}
	persisted := due(t, pool, at(105))
	if len(persisted) != 1 || persisted[0].NextDueAt != at(105) || persisted[0].First == nil || *persisted[0].First != firstRead ||
		persisted[0].Second == nil || *persisted[0].Second != secondRead {
		t.Fatalf("guid-b after its second pass = %+v, want due at 105 s with its first read kept and its second persisted", persisted)
	}
	if err := cancel.Decide(ctx, pool, again.ID, again.Owner, at(106), cancel.OutcomeHandedOff); err != nil {
		t.Fatal(err)
	}
	if next, ok := nextDue(); ok {
		t.Fatalf("a next due time %s with every event decided", next)
	}
	if left := due(t, pool, at(1000)); len(left) != 0 {
		t.Fatalf("due events with every event decided: %+v", left)
	}
}

func TestPurgeKeepsACallARetainedEventNames(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	now := t0.Add(100 * time.Hour)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	step := func(guid string, receivedAt, claimAt time.Time, run int64, status int, outcome cancel.Outcome) {
		t.Helper()
		record(t, pool, delivery(guid), receivedAt)
		owner := claim(t, pool, claimAt)
		if owner.GUID != guid {
			t.Fatalf("the claim at %s took %s, want %s", claimAt, owner.GUID, guid)
		}
		if _, recorded, err := cancel.RecordAttempt(ctx, pool, owner.ID, owner.Owner, run, cancel.Call{}, claimAt.Add(time.Second)); err != nil || !recorded {
			t.Fatalf("attempt run %d: %t, %v", run, recorded, err)
		}
		if status != 0 {
			if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, run, owner.Owner, status, claimAt.Add(2*time.Second)); err != nil || !answered {
				t.Fatalf("answer run %d: %t, %v", run, answered, err)
			}
		}
		if outcome != "" {
			if err := cancel.Decide(ctx, pool, owner.ID, owner.Owner, claimAt.Add(3*time.Second), outcome); err != nil {
				t.Fatal(err)
			}
		}
	}
	step("guid-old", ago(73*time.Hour), ago(73*time.Hour), 1, 202, cancel.OutcomeKept)
	step("guid-recent-call", ago(73*time.Hour), ago(2*time.Hour), 4, 202, cancel.OutcomeKept)
	step("guid-reopened", ago(74*time.Hour), ago(74*time.Hour), 2, 409, cancel.OutcomeFailed)
	reissued := delivery("guid-reopened")
	reissued.IssuedAt = ago(time.Hour)
	if got := record(t, pool, reissued, ago(time.Hour)); got != cancel.EventReopened {
		t.Fatalf("guid-reopened issued again = %s", got)
	}
	record(t, pool, delivery("guid-held"), ago(75*time.Hour))
	if held, ok, err := cancel.Claim(ctx, pool, claimer, ago(time.Second), now.Add(30*time.Second), now.Add(time.Minute)); err != nil || !ok || held.GUID != "guid-held" {
		t.Fatalf("claim guid-held: %+v, %t, %v", held, ok, err)
	}
	step("guid-active", ago(80*time.Hour), ago(80*time.Hour), 3, 0, "")
	for run, receivedAt := range map[int64]time.Time{4201: ago(73 * time.Hour), 4202: ago(time.Hour)} {
		if _, err := cancel.RecordRun(ctx, pool, cancel.RunRecord{
			Repo: testRepo, Workflow: testWorkflow, ID: run, Attempt: 1, Event: "merge_group", HeadBranch: branchOf(7, int(run)),
			HeadSHA: sha(int(run)), Status: "in_progress", UpdatedAt: receivedAt,
		}, receivedAt); err != nil {
			t.Fatalf("record run %d: %v", run, err)
		}
	}

	events, purgedCalls, purgedRuns, err := cancel.Purge(ctx, pool, now)
	if err != nil || events != 2 || purgedCalls != 1 || purgedRuns != 1 {
		t.Fatalf("the purge deleted %d events, %d calls and %d runs (%v), want guid-old and guid-recent-call, call 1 and run 4201",
			events, purgedCalls, purgedRuns, err)
	}
	if left := storedRuns(t, pool); len(left) != 1 || left[4202].Status != "in_progress" {
		t.Fatalf("the runs the purge kept = %v, want run 4202, delivered an hour ago, alone", left)
	}
	rows, err := pool.Query(ctx, `select source_guid from merge_group_cancel_events order by source_guid`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"guid-active", "guid-held", "guid-reopened"}; !slices.Equal(left, want) {
		t.Fatalf("the events the purge kept = %v, want %v", left, want)
	}
	var runs []int64
	for _, call := range calls(t, pool, 1, 2, 3, 4) {
		runs = append(runs, call.RunID)
	}
	if want := []int64{2, 3, 4}; !slices.Equal(runs, want) {
		t.Fatalf("the calls the purge kept = %v, want %v: run 2, which guid-reopened names, run 3, attempting, and run 4, recent", runs, want)
	}
	if events, purgedCalls, purgedRuns, err := cancel.Purge(ctx, pool, now); err != nil || events != 0 || purgedCalls != 0 || purgedRuns != 0 {
		t.Fatalf("a second purge deleted %d events, %d calls and %d runs (%v), want none", events, purgedCalls, purgedRuns, err)
	}
}
