package cancel_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

// A delivery is recorded once, keyed by its dedupe key and its workflow, due at its receipt, with
// a notification on cancel.Channel naming its repository. A repeated delivery records no second
// event: it opens again an event decided failed or handed off, due at its own receipt with no
// reads and no decision, and leaves an open event and one decided cancelled or kept as they stand,
// with no notification. The same delivery is one event for each workflow of its repository.
func TestARepeatedDeliveryAddsNoEventAndReopensOnlyAFailedOrHandedOffOne(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	d := delivery("guid-1")
	// A marker of another repository, never due in this test, whose notification follows each
	// step that should notify nothing, so a notification a step made in error comes first.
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
	if err := cancel.Persist(ctx, pool, failed.ID, failed.Owner, cancel.Progress{NextDueAt: at(15), First: &cancel.RefSnapshot{At: at(10), Base: "base-0"},
		Asking: &cancel.AskingRun{ID: 101, CreatedAt: at(9)}}); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Decide(ctx, pool, failed.ID, failed.Owner, at(11), cancel.OutcomeFailed); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(20)); got != cancel.EventReopened {
		t.Fatalf("a delivery of the failed event again = %s, want reopened", got)
	}
	notices = append(notices, notified())
	reopened := want
	reopened.ReceivedAt, reopened.NextDueAt = at(20), at(20)
	if again := due(t, pool, at(20)); !reflect.DeepEqual(again, []cancel.Event{reopened}) {
		t.Fatalf("the failed event delivered again = %+v, want it open, due at its receipt, with no reads: %+v", again, reopened)
	}

	handedOff := claim(t, pool, at(21))
	if err := cancel.Decide(ctx, pool, handedOff.ID, handedOff.Owner, at(22), cancel.OutcomeHandedOff); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(30)); got != cancel.EventReopened {
		t.Fatalf("a delivery of the handed-off event again = %s, want reopened", got)
	}
	notices = append(notices, notified())

	cancelled := claim(t, pool, at(31))
	if err := cancel.Decide(ctx, pool, cancelled.ID, cancelled.Owner, at(32), cancel.OutcomeCancelled); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(40)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the cancelled event again = %s, want unchanged", got)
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
	if got := record(t, pool, keptDelivery, at(60)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the kept event again = %s, want unchanged", got)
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

	wantNotices := []string{testRepo, "acme/gadgets", testRepo, testRepo, testRepo, testRepo, "acme/gadgets"}
	if !slices.Equal(notices, wantNotices) {
		t.Fatalf("the notifications = %q, want %q: one for each insert and reopen, none for a delivery left as it stands", notices, wantNotices)
	}
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from merge_group_cancel_events where delivery_key = $1`, d.Key).Scan(&count); err != nil || count != 2 {
		t.Fatalf("the events of delivery %s = %d (%v), want one for each of its two workflows", d.Key, count, err)
	}
}

// A merge_group run's first hint makes due at its receipt each open checks_requested event of its
// entry, branch and head that falls due later, counts the wake on each such event, guid-early among
// them, though it is due earlier and so stays due then, and notifies cancel.Channel naming its
// repository. It leaves as they stand a decided event, a destroyed one, and one of another head. A
// repeated hint of the run, and the first record of a workflow_dispatch run of the same branch and
// head, change no event and notify nothing.
func TestARunHintWakesOnlyTheOpenAskingEventsOfItsBranchAndHead(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	branch := "gh-readonly-queue/main/pr-7-g"
	for _, event := range []struct {
		guid, head string
		action     cancel.Action
	}{
		{"guid-waiting", "h", cancel.ChecksRequested}, {"guid-early", "h", cancel.ChecksRequested}, {"guid-decided", "h", cancel.ChecksRequested},
		{"guid-destroyed", "h", cancel.Destroyed}, {"guid-other-head", "h2", cancel.ChecksRequested},
	} {
		d := delivery(event.guid)
		d.HeadRef, d.HeadSHA, d.Action = "refs/heads/"+branch, event.head, event.action
		record(t, pool, d, at(0))
		notified()
	}
	// As passes whose listings named no asking run leave them: all but guid-early due at 100 s.
	if _, err := pool.Exec(ctx, `update merge_group_cancel_events set next_due_at = $1 where source_guid <> 'guid-early'`, at(100)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update merge_group_cancel_events set decided_at = $1, outcome = 'kept' where source_guid = 'guid-decided'`, at(1)); err != nil {
		t.Fatal(err)
	}
	type state struct {
		due   time.Time
		wakes int64
	}
	events := func() map[string]state {
		t.Helper()
		rows, err := pool.Query(ctx, `select source_guid, next_due_at, hint_wakes from merge_group_cancel_events`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]state{}
		for rows.Next() {
			var guid string
			var s state
			if err := rows.Scan(&guid, &s.due, &s.wakes); err != nil {
				t.Fatal(err)
			}
			s.due = s.due.UTC()
			got[guid] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	hint := cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: branch, HeadSHA: "h", RunID: 77}

	if recorded, woken, err := cancel.RecordRunHint(ctx, pool, hint, at(10)); err != nil || recorded != cancel.RunInserted || woken != 2 {
		t.Fatalf("the run's first hint: %s, woke %d, %v; want inserted, waking guid-waiting and guid-early", recorded, woken, err)
	}
	if notice := notified(); notice != testRepo {
		t.Fatalf("the first hint notified %q, want %q", notice, testRepo)
	}
	want := map[string]state{
		"guid-waiting": {at(10), 1}, "guid-early": {at(0), 1}, "guid-decided": {at(100), 0}, "guid-destroyed": {at(100), 0},
		"guid-other-head": {at(100), 0},
	}
	if got := events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the events once the run's first hint is recorded at 10 s are %v, want %v", got, want)
	}

	if _, err := pool.Exec(ctx, `update merge_group_cancel_events set next_due_at = $1 where source_guid = 'guid-waiting'`, at(100)); err != nil {
		t.Fatal(err)
	}
	if recorded, woken, err := cancel.RecordRunHint(ctx, pool, hint, at(20)); err != nil || recorded != cancel.RunUnchanged || woken != 0 {
		t.Fatalf("the run's hint again: %s, woke %d, %v; want unchanged, waking none", recorded, woken, err)
	}
	dispatch := cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: branch, HeadSHA: "h", RunID: 78, Event: "workflow_dispatch", Attempt: 1, Status: "queued"}
	if recorded, woken, err := cancel.RecordRunHint(ctx, pool, dispatch, at(21)); err != nil || recorded != cancel.RunInserted || woken != 0 {
		t.Fatalf("a dispatch run of the branch and head: %s, woke %d, %v; want inserted, waking none", recorded, woken, err)
	}
	want["guid-waiting"] = state{at(100), 1}
	if got := events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the events once the run's hint is recorded again and a dispatch run's first are %v, want %v", got, want)
	}
	// A marker of another repository, whose notification comes first unless the repeated hint or
	// the dispatch run notified.
	marker := delivery("guid-marker")
	marker.Repo = "acme/gadgets"
	record(t, pool, marker, at(1_000_000))
	if notice := notified(); notice != "acme/gadgets" {
		t.Fatalf("the next notification is %q, want the marker's: the repeated hint and the dispatch run notify nothing", notice)
	}
}

// A run's record holds its latest attempt, and that attempt's end once a delivery names it: a
// repeated status of the attempt, a status of an earlier attempt delivered late, and an unfinished
// status of a completed attempt each change neither. Each record of the run is RunChanged or
// RunUnchanged, never another first record, and each moves its delivered_at, whatever it names.
func TestARunRecordKeepsItsLatestAttemptAndThatAttemptsEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	type row struct {
		attempt   int
		status    string
		delivered time.Time
	}
	read := func() row {
		t.Helper()
		var got row
		if err := pool.QueryRow(ctx, `select run_attempt, status, delivered_at from merge_group_cancel_run_hints where run_id = 91`).
			Scan(&got.attempt, &got.status, &got.delivered); err != nil {
			t.Fatal(err)
		}
		got.delivered = got.delivered.UTC()
		return got
	}
	run := func(attempt int, status string) cancel.RunHint {
		return cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: "gh-readonly-queue/main/pr-7-a", HeadSHA: "h", RunID: 91,
			Attempt: attempt, Status: status}
	}
	for i, step := range []struct {
		hint    cancel.RunHint
		want    cancel.RunRecorded
		attempt int
		status  string
	}{
		{run(1, "queued"), cancel.RunInserted, 1, "queued"},
		{run(1, "in_progress"), cancel.RunUnchanged, 1, "queued"},
		{run(1, "completed"), cancel.RunChanged, 1, "completed"},
		{run(1, "in_progress"), cancel.RunUnchanged, 1, "completed"},
		{run(2, "queued"), cancel.RunChanged, 2, "queued"},
		{run(1, "completed"), cancel.RunUnchanged, 2, "queued"},
		{run(2, "queued"), cancel.RunUnchanged, 2, "queued"},
		{run(2, "completed"), cancel.RunChanged, 2, "completed"},
	} {
		recorded, woken, err := cancel.RecordRunHint(ctx, pool, step.hint, at(i))
		if err != nil || recorded != step.want || woken != 0 {
			t.Fatalf("step %d, attempt %d %s: %s, woke %d, %v; want %s", i, step.hint.Attempt, step.hint.Status, recorded, woken, err, step.want)
		}
		if got, want := read(), (row{step.attempt, step.status, at(i)}); got != want {
			t.Fatalf("step %d, attempt %d %s: the record is %+v, want %+v", i, step.hint.Attempt, step.hint.Status, got, want)
		}
	}
	if _, _, err := cancel.RecordRunHint(ctx, pool, run(2, "queued"), at(3)); err != nil {
		t.Fatal(err)
	}
	if got, want := read(), (row{2, "completed", at(7)}); got != want {
		t.Fatalf("a delivery received before the last one left the record %+v, want %+v", got, want)
	}
}

// A hint recorded while a pass holds its event, after the pass read the hints, moves the event's
// HintWakes past the count the pass read, and the pass's Wait then leaves the event due at once
// rather than at the next listing's time; a Wait that read the count as it stands, or names no
// count, keeps its due time. A hint recorded after the Wait makes the waiting event due at the
// hint's receipt.
func TestAHintRecordedWhileAPassHoldsItsEventMakesItsWaitDueAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	branch := "gh-readonly-queue/main/pr-7-g"
	asking := delivery("guid-asking")
	asking.HeadRef, asking.HeadSHA = "refs/heads/"+branch, "h"
	record(t, pool, asking, at(0))
	held := claim(t, pool, at(0))
	if held.HintWakes != 0 {
		t.Fatalf("the claimed event counts %d hint wakes, want none", held.HintWakes)
	}
	hint := func(run int64, receivedAt time.Time) {
		t.Helper()
		if recorded, woken, err := cancel.RecordRunHint(ctx, pool, cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: branch,
			HeadSHA: "h", RunID: run}, receivedAt); err != nil || recorded != cancel.RunInserted || woken != 1 {
			t.Fatalf("the hint of run %d: %s, woke %d, %v; want inserted, waking the held event", run, recorded, woken, err)
		}
	}
	nextDue := func() time.Time {
		t.Helper()
		var next time.Time
		if err := pool.QueryRow(ctx, `select next_due_at from merge_group_cancel_events where id = $1`, held.ID).Scan(&next); err != nil {
			t.Fatal(err)
		}
		return next.UTC()
	}
	hint(201, at(2))
	if due := nextDue(); due != at(0) {
		t.Fatalf("the held event is due at %s after the hint, want at its receipt still, 0 s", due)
	}
	for _, wait := range []struct {
		name string
		wake *cancel.HintWake
		due  time.Time
	}{
		{"no count", nil, at(15)},
		{"the count as it stands", &cancel.HintWake{Seen: 1, DueAt: at(3)}, at(15)},
		{"the count before the hint", &cancel.HintWake{Seen: 0, DueAt: at(3)}, at(3)},
	} {
		if err := cancel.Wait(ctx, pool, held.ID, held.Owner, claimer, cancel.Progress{NextDueAt: at(15), HintWake: wait.wake}, at(75)); err != nil {
			t.Fatalf("the wait with %s: %v", wait.name, err)
		}
		if due := nextDue(); due != wait.due {
			t.Fatalf("the wait with %s left the event due at %s, want %s", wait.name, due, wait.due)
		}
	}
	if err := cancel.Wait(ctx, pool, held.ID, held.Owner, claimer, cancel.Progress{NextDueAt: at(30)}, at(90)); err != nil {
		t.Fatal(err)
	}
	hint(202, at(20))
	if due := nextDue(); due != at(20) {
		t.Fatalf("the waiting event is due at %s after a hint at 20 s, want then", due)
	}
}

// The due events are the open events whose next due time has come, held or not, in the order they
// fell due; the next due time is the earliest time an open event can be claimed. A pass persists
// when its event is next due and its reads, and a read the event holds already is kept.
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
	firstAsking := cancel.AskingRun{ID: 201, CreatedAt: at(8)}
	if err := cancel.Persist(ctx, pool, b.ID, b.Owner, cancel.Progress{NextDueAt: at(100), First: &firstRead, Asking: &firstAsking}); err != nil {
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
	// A pass decides with its own token after its claim expired, while no pass has taken it.
	if err := cancel.Decide(ctx, pool, a.ID, a.Owner, at(61), cancel.OutcomeKept); err != nil {
		t.Fatal(err)
	}
	if next, _ := nextDue(); next != at(100) {
		t.Fatalf("the next due time = %s, want guid-b's 100 s", next)
	}

	again := claim(t, pool, at(100))
	secondRead := cancel.RefSnapshot{At: at(105), Branch: "moved", Base: "base-2"}
	if err := cancel.Persist(ctx, pool, again.ID, again.Owner, cancel.Progress{NextDueAt: at(105),
		First: &cancel.RefSnapshot{At: at(100), Branch: "other", Base: "base-9"}, Second: &secondRead,
		Asking: &cancel.AskingRun{ID: 202, CreatedAt: at(99)}}); err != nil {
		t.Fatal(err)
	}
	persisted := due(t, pool, at(105))
	if len(persisted) != 1 || persisted[0].NextDueAt != at(105) || persisted[0].First == nil || *persisted[0].First != firstRead ||
		persisted[0].Second == nil || *persisted[0].Second != secondRead || persisted[0].Asking == nil || *persisted[0].Asking != firstAsking {
		t.Fatalf("guid-b after its second pass = %+v, want due at 105 s with its first read and asking run kept and its second read persisted", persisted)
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

// The purge deletes each event received more than 72 hours ago that has no active attempt, each
// call row older than that which is not attempting and which no event left standing names, and
// each run hint no delivery named in the last 72 hours. It keeps an event whose call is
// attempting, one a live claim holds, one received again since, the old call that event names, a
// recent call no event names, a recent hint, and an old hint whose rerun was recorded since.
func TestPurgeKeepsACallARetainedEventNames(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	now := t0.Add(100 * time.Hour)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	// step records guid at receivedAt, has a pass claim it at claimAt and attempt run, answer it
	// status (none for 0), and decide outcome (none for "").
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
	if got := record(t, pool, delivery("guid-reopened"), ago(time.Hour)); got != cancel.EventReopened {
		t.Fatalf("guid-reopened delivered again = %s", got)
	}
	record(t, pool, delivery("guid-held"), ago(75*time.Hour))
	if held, ok, err := cancel.Claim(ctx, pool, claimer, ago(time.Second), now.Add(30*time.Second), now.Add(time.Minute)); err != nil || !ok || held.GUID != "guid-held" {
		t.Fatalf("claim guid-held: %+v, %t, %v", held, ok, err)
	}
	step("guid-active", ago(80*time.Hour), ago(80*time.Hour), 3, 0, "")
	for run, receivedAt := range map[int64]time.Time{91: ago(73 * time.Hour), 92: ago(71 * time.Hour), 93: ago(73 * time.Hour)} {
		hint := cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: "gh-readonly-queue/main/pr-7-a", HeadSHA: "h", RunID: run,
			Attempt: 1, Status: "completed"}
		if recorded, _, err := cancel.RecordRunHint(ctx, pool, hint, receivedAt); err != nil || recorded != cancel.RunInserted {
			t.Fatalf("hint run %d: %s, %v", run, recorded, err)
		}
	}
	rerun := cancel.RunHint{Repo: testRepo, Workflow: testWorkflow, HeadBranch: "gh-readonly-queue/main/pr-7-a", HeadSHA: "h", RunID: 93,
		Attempt: 2, Status: "queued"}
	if recorded, _, err := cancel.RecordRunHint(ctx, pool, rerun, ago(time.Hour)); err != nil || recorded != cancel.RunChanged {
		t.Fatalf("run 93's rerun: %s, %v", recorded, err)
	}

	events, purgedCalls, hints, err := cancel.Purge(ctx, pool, now)
	if err != nil || events != 2 || purgedCalls != 1 || hints != 1 {
		t.Fatalf("the purge deleted %d events, %d calls and %d hints (%v), want guid-old and guid-recent-call, run 1, and run 91's hint", events, purgedCalls, hints, err)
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
	hinted, err := pool.Query(ctx, `select run_id from merge_group_cancel_run_hints order by run_id`)
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := pgx.CollectRows(hinted, pgx.RowTo[int64]); err != nil || !slices.Equal(kept, []int64{92, 93}) {
		t.Fatalf("the hints the purge kept = %v (%v), want run 92's, received 71 hours ago, and run 93's, rerun an hour ago", kept, err)
	}
	if events, purgedCalls, hints, err := cancel.Purge(ctx, pool, now); err != nil || events != 0 || purgedCalls != 0 || hints != 0 {
		t.Fatalf("a second purge deleted %d events, %d calls and %d hints (%v), want none", events, purgedCalls, hints, err)
	}
}
