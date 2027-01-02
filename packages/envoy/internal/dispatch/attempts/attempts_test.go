package attempts_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	session  = "session:5b2f5a52-6c0e-4b7a-9f0e-0c4d53ad1d10"
	reviewer = "role:reviewer"
)

type rig struct {
	*testing.T
	db *store.Store
}

func newRig(t *testing.T) rig {
	t.Helper()
	t.Parallel()
	r := rig{T: t, db: storetest.Open(t)}
	r.exec(`insert into projects (key, name, default_assignee) values ('SENDS', 'Sends', 'alice')`)
	for _, number := range []string{"1", "2"} {
		r.exec(`insert into issues (key, project_key, number, title, created_by, rank)
			values ('SENDS-' || $1::text, 'SENDS', $1::text::int, 'Sends', '{"kind":"user","id":"alice"}', 'U000' || $1::text)`, number)
	}
	return r
}

func (r rig) exec(sql string, args ...any) {
	r.Helper()
	if _, err := r.db.Pool.Exec(r.Context(), sql, args...); err != nil {
		r.Fatalf("%s: %v", sql, err)
	}
}

func (r rig) in(write func(ctx context.Context, tx pgx.Tx) error) {
	r.Helper()
	ctx := testwait.Context(r.T)
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		r.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(ctx, tx); err != nil {
		r.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		r.Fatal(err)
	}
}

func (r rig) post(issue string) string {
	r.Helper()
	id := uuid.NewString()
	r.exec(`insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Look at this')`, id, issue)
	return id
}

func (r rig) open(post, target string) attempts.Key {
	r.Helper()
	number := 0
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		number, err = attempts.OpenNext(ctx, tx, attempts.Next{
			PostID: post, Target: target, Delivery: "aside", RequestedBy: model.Actor{Kind: "user", ID: "alice"},
		})
		return err
	})
	return attempts.Key{PostID: post, Target: target, Number: number}
}

func (r rig) queued(post, target string) attempts.Key {
	r.Helper()
	attempt := r.open(post, target)
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		return attempts.OpenSend(ctx, tx, attempts.Send{Key: attempt, EventOwner: "issue:SENDS-1", DedupeID: "key:" + attempt.Wait()}, nil, 7)
	})
	return attempt
}

// row is the whole stored attempt, so that a write that must change nothing shows it.
func (r rig) row(attempt attempts.Key) map[string]any {
	r.Helper()
	var stored []byte
	if err := r.db.Pool.QueryRow(r.Context(), `select to_jsonb(d) from comment_deliveries d where comment_id = $1 and target = $2 and attempt = $3`,
		attempt.PostID, attempt.Target, attempt.Number).Scan(&stored); err != nil {
		r.Fatal(err)
	}
	row := map[string]any{}
	if err := json.Unmarshal(stored, &row); err != nil {
		r.Fatal(err)
	}
	return row
}

func (r rig) claim(attempt attempts.Key) (claimed attempts.Claimed) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		claimed, err = attempts.Claim(ctx, tx, attempt)
		return err
	})
	return claimed
}

func (r rig) begin(attempt attempts.Key, before, during attempts.Tried) (try attempts.Try, ok bool) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		try, ok, err = attempts.BeginTry(ctx, tx, attempt, before, during)
		return err
	})
	return try, ok
}

func (r rig) end(attempt attempts.Key, end attempts.Ending) (ended bool) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		ended, err = attempts.End(ctx, tx, attempt, end)
		return err
	})
	return ended
}

func changed(before, after map[string]any) []string {
	var names []string
	for name, value := range after {
		if !reflect.DeepEqual(before[name], value) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (r rig) wants(what string, before, after map[string]any, names ...string) {
	r.Helper()
	slices.Sort(names)
	if got := changed(before, after); !slices.Equal(got, names) {
		r.Errorf("%s changed %q, want %q", what, got, names)
	}
}

func TestTheQueueTakesAnAttemptOnce(t *testing.T) {
	r := newRig(t)
	attempt := r.open(r.post("SENDS-1"), session)
	before := r.row(attempt)
	send := attempts.Send{Key: attempt, EventOwner: "issue:SENDS-1", DedupeID: "first"}
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.OpenSend(ctx, tx, send, nil, 7) })
	after := r.row(attempt)
	r.wants("the queue", before, after, "send_key", "send_event_owner", "send_event_seq", "send_queued_at", "send_tries")

	send.DedupeID = "second"
	tx, err := r.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := attempts.OpenSend(t.Context(), tx, send, nil, 7); err == nil {
		t.Error("the queue took an attempt that it holds already")
	}
	_ = tx.Rollback(t.Context())
	r.wants("the second key", after, r.row(attempt))
}

func TestAnAttemptNamesItsWaitAsTheDatabaseDoes(t *testing.T) {
	r := newRig(t)
	for _, attempt := range []attempts.Key{
		{PostID: uuid.NewString(), Target: session, Number: 1}, {PostID: uuid.NewString(), Target: "role:prüfer", Number: 12},
	} {
		var want string
		if err := r.db.Pool.QueryRow(t.Context(), `select delivery_attempt_wait_key($1, $2, $3)`,
			attempt.PostID, attempt.Target, attempt.Number).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if got := attempt.Wait(); got != want {
			t.Errorf("the wait of %+v is %q, and the database's %q", attempt, got, want)
		}
	}
}

func TestAClaimSaysWhetherTheAttemptWaits(t *testing.T) {
	r := newRig(t)
	post := r.post("SENDS-1")

	if got := r.claim(attempts.Key{PostID: post, Target: session, Number: 1}); got.Found || got.Waits {
		t.Errorf("the claim of an attempt that does not exist answers %+v", got)
	}
	unqueued := r.open(post, session)
	before := r.row(unqueued)
	if got := r.claim(unqueued); !got.Found || got.Waits || got.Attempt.State != model.DeliveryStatePending {
		t.Errorf("the claim of an attempt outside the queue answers %+v", got)
	}
	r.wants("the claim of an attempt outside the queue", before, r.row(unqueued))

	waiting := r.queued(post, reviewer)
	before = r.row(waiting)
	got := r.claim(waiting)
	if !got.Found || !got.Waits || got.ClaimedAt.IsZero() || got.Attempt.Target != reviewer {
		t.Errorf("the claim of an attempt that waits answers %+v", got)
	}
	r.wants("the claim of an attempt that waits", before, r.row(waiting), "claimed_at")

	if !r.end(waiting, attempts.Ending{Outcome: model.IntentRefused}) {
		t.Fatal("the sending did not end")
	}
	before = r.row(waiting)
	if got := r.claim(waiting); !got.Found || got.Waits {
		t.Errorf("the claim of an attempt whose sending ended answers %+v", got)
	}
	r.wants("the claim of an attempt whose sending ended", before, r.row(waiting))
}

func TestTheFirstEndOfASendingStands(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), session)
	before := r.row(attempt)
	receipt, failure := int64(41), "the first end"
	if !r.end(attempt, attempts.Ending{Outcome: model.IntentFailed, LastError: &failure, ReceiptID: &receipt}) {
		t.Error("the first end answers that it did not end the sending")
	}
	first := r.row(attempt)
	r.wants("the first end", before, first, "send_ended_at", "send_outcome", "send_last_error", "send_receipt_event_id")

	receipt, failure = 42, "the second end"
	if r.end(attempt, attempts.Ending{Outcome: model.IntentSent, LastError: &failure, ReceiptID: &receipt, EndedBefore: true}) {
		t.Error("the second end answers that it ended the sending")
	}
	r.wants("the second end", first, r.row(attempt))

	r.in(func(ctx context.Context, tx pgx.Tx) error {
		return attempts.NextTry(ctx, tx, attempt, "late", time.Minute)
	})
	if _, ok := r.begin(attempt, attempts.Tried{}, attempts.Tried{}); ok {
		t.Error("a try began after the end")
	}
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.NameHolder(ctx, tx, attempt, "late") })
	r.wants("what a relay writes after the end", first, r.row(attempt))
}

func TestTwoEndsOfOneSendingLeaveTheOneThatHeldTheAttempt(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), session)
	ctx := testwait.Context(t)
	holder, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if ended, err := attempts.End(ctx, holder, attempt, attempts.Ending{Outcome: model.IntentSent}); err != nil || !ended {
		t.Fatalf("the first end: %v, %v", ended, err)
	}
	type answer struct {
		ended bool
		err   error
	}
	second := make(chan answer, 1)
	go func() {
		var got answer
		got.err = pgx.BeginFunc(ctx, r.db.Pool, func(tx pgx.Tx) (err error) {
			got.ended, err = attempts.End(ctx, tx, attempt, attempts.Ending{Outcome: model.IntentFailed})
			return err
		})
		second <- got
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the second end", second); got.err != nil || got.ended {
		t.Errorf("the second end answers that it ended the sending: %t (%v), want false", got.ended, got.err)
	}
	if got := r.row(attempt)["send_outcome"]; got != model.IntentSent {
		t.Errorf("the sending ended as %v, want the first end's %s", got, model.IntentSent)
	}
}

func TestATryThatSentNothingLeavesNoMark(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), reviewer)
	before := r.row(attempt)
	cause, holder, epoch := "no session holds the role", "holder-1", int64(3)
	try, ok := r.begin(attempt, r.claim(attempt).Tried, attempts.Tried{LastError: &cause, Holder: &holder, HolderEpoch: &epoch})
	if !ok || !try.Changed {
		t.Fatalf("the first try: %+v, %v", try, ok)
	}
	r.wants("the mark of the first try", before, r.row(attempt),
		"claimed_at", "send_first_tried_at", "send_last_error", "send_holder", "send_holder_epoch")
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.SentNothing(ctx, tx, attempt, try) })
	r.wants("the try that sent nothing", before, r.row(attempt), "claimed_at")

	first, ok := r.begin(attempt, attempts.Tried{}, attempts.Tried{Holder: &holder, HolderEpoch: &epoch})
	if !ok {
		t.Fatal("the try after it did not begin")
	}
	sent := r.row(attempt)
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.SentNothing(ctx, tx, attempt, try) })
	r.wants("the end of an older try", sent, r.row(attempt))

	known := attempts.Tried{FirstTriedAt: &first.FirstTriedAt, Holder: &holder, HolderEpoch: &epoch}
	later, next := "holder-2", int64(4)
	second, ok := r.begin(attempt, known, attempts.Tried{LastError: &cause, Holder: &later, HolderEpoch: &next})
	if !ok || !second.FirstTriedAt.Equal(first.FirstTriedAt) {
		t.Fatalf("the second try: %+v, %v, want the first one's time %s", second, ok, first.FirstTriedAt)
	}
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.SentNothing(ctx, tx, attempt, second) })
	r.wants("the second try that sent nothing", sent, r.row(attempt))

	if _, ok := r.begin(attempt, attempts.Tried{}, attempts.Tried{}); ok {
		t.Error("a try began for a relay that did not know of the first one")
	}
}

// The time in which a failed send is tried again counts from the first try, and no wait for the attempt is part of it.
func TestTheFirstTryIsOfTheMomentWhenTheAttemptWasFree(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), session)
	before := r.claim(attempt).Tried
	ctx := testwait.Context(t)
	holder, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := attempts.Lock(ctx, holder, attempt); err != nil {
		t.Fatal(err)
	}
	var try attempts.Try
	begun := make(chan error, 1)
	go func() {
		begun <- pgx.BeginFunc(ctx, r.db.Pool, func(tx pgx.Tx) error {
			began, ok, err := attempts.BeginTry(ctx, tx, attempt, before, attempts.Tried{})
			if err == nil && !ok {
				err = errors.New("the try did not begin")
			}
			try = began
			return err
		})
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	var held time.Time
	if err := holder.QueryRow(ctx, `select clock_timestamp()`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the try", begun); err != nil {
		t.Fatal(err)
	}
	if try.FirstTriedAt.Before(held) {
		t.Errorf("the first try is of %s, %s before the attempt was free", try.FirstTriedAt, held.Sub(try.FirstTriedAt))
	}
}

func TestAnOutcomeIsStoredWhileTheAttemptHasNone(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), session)
	before := r.row(attempt)
	envelope, holder := "envelope-1", "5b2f5a52-6c0e-4b7a-9f0e-0c4d53ad1d10"
	outcome := attempts.Outcome{
		State: model.DeliveryStateSent, EnvelopeID: &envelope, Session: &attempts.OutcomeSession{SessionID: &holder},
	}
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := outcome.Store(ctx, tx, attempt)
		if err == nil && (stored.State != model.DeliveryStateSent || stored.SessionID == nil || *stored.SessionID != holder) {
			t.Errorf("the stored attempt is %+v", stored)
		}
		return err
	})
	after := r.row(attempt)
	r.wants("the outcome", before, after, "state", "envelope_id", "session_id", "reached_at")

	failure := "too late"
	outcome.State, outcome.Error = model.DeliveryStateFailed, &failure
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := outcome.Store(ctx, tx, attempt); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("a second outcome: %v, want %v", err, pgx.ErrNoRows)
		}
		if _, err := attempts.FailReplaced(ctx, tx, attempt, &failure); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("a replacement after the outcome: %v, want %v", err, pgx.ErrNoRows)
		}
		state, lastError, err := attempts.FailUnreadable(ctx, tx, attempt, failure)
		if state != model.DeliveryStateSent || lastError != nil {
			t.Errorf("the failure of an attempt that was sent answers %s and %v", state, lastError)
		}
		return err
	})
	r.wants("what came after the outcome", after, r.row(attempt))
}

func TestAnAnswerBeforeTheEndLeavesTheSendingOpen(t *testing.T) {
	r := newRig(t)
	post := r.post("SENDS-1")
	for _, tc := range []struct {
		target    string
		receipted bool
	}{{target: session}, {target: reviewer, receipted: true}} {
		attempt, reply := r.queued(post, tc.target), r.post("SENDS-1")
		r.claim(attempt)
		r.in(func(ctx context.Context, tx pgx.Tx) error {
			return attempts.Answer(ctx, tx, attempt, reply, "5b2f5a52-6c0e-4b7a-9f0e-0c4d53ad1d10", tc.receipted)
		})
		var waits, owes bool
		if err := r.db.Pool.QueryRow(t.Context(), `select `+attempts.WaitsSQL("d")+`, `+attempts.OwesReceiptSQL("d")+`
			from comment_deliveries d where comment_id = $1 and target = $2`, post, tc.target).Scan(&waits, &owes); err != nil {
			t.Fatal(err)
		}
		if !waits || owes == tc.receipted {
			t.Errorf("after an answer with its receipt stored %v, the sending waits %v and the relay owes the receipt %v", tc.receipted, waits, owes)
		}
		if claimed := r.claim(attempt); claimed.Waits || claimed.Attempt.State != model.DeliveryStateSent {
			t.Errorf("the claim after the answer is %+v", claimed)
		}
		if !r.end(attempt, attempts.Ending{Outcome: model.IntentSent, EndedBefore: true}) {
			t.Error("the relay did not end the sending of an attempt that was answered")
		}
	}
}

func TestAStopWithdrawsAttemptsOfTwoIssues(t *testing.T) {
	r := newRig(t)
	stopped := []attempts.Key{r.queued(r.post("SENDS-2"), session), r.queued(r.post("SENDS-1"), session)}
	r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.Withdraw(ctx, tx, stopped) })
	for _, attempt := range stopped {
		if r.row(attempt)["withdrawn_at"] == nil {
			t.Errorf("the Stop left %+v", attempt)
		}
	}
	err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error { return attempts.Withdraw(t.Context(), tx, stopped) })
	if err == nil {
		t.Error("a second Stop withdrew the same attempts")
	}
}

func TestTheQueueHoldsWhatWaitsInItsOrder(t *testing.T) {
	r := newRig(t)
	first, second := r.post("SENDS-1"), r.post("SENDS-1")
	r.open(first, "session:outside-the-queue")
	older := r.queued(first, session)
	waiting := r.queued(second, reviewer)
	ended := r.queued(second, session)
	r.end(ended, attempts.Ending{Outcome: model.IntentSent})
	newer := r.queued(first, session)

	read := func(where string, args ...any) []attempts.Key {
		rows, err := r.db.Pool.Query(t.Context(), `select `+attempts.SendColumnsOf("d")+` from comment_deliveries d
			where `+attempts.WaitsSQL("d")+` and `+where+` order by `+attempts.PlaceSQL("d"), args...)
		if err != nil {
			t.Fatal(err)
		}
		intents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) { return attempts.ScanSend(row) })
		if err != nil {
			t.Fatal(err)
		}
		var keys []attempts.Key
		for _, intent := range intents {
			if intent.ID != attempts.KeyOf(intent).Wait() || intent.State != model.IntentPending || intent.DedupeID != "key:"+intent.ID || intent.EventSeq != 7 {
				t.Errorf("the queue holds %+v", intent)
			}
			keys = append(keys, attempts.KeyOf(intent))
		}
		return keys
	}
	if got, want := read(`true`), []attempts.Key{older, waiting, newer}; !slices.Equal(got, want) {
		t.Errorf("the queue holds %+v, want %+v", got, want)
	}
	if got, want := read(`not `+attempts.ReplacedSQL("d")), []attempts.Key{waiting, newer}; !slices.Equal(got, want) {
		t.Errorf("the queue holds %+v that no later attempt replaces, want %+v", got, want)
	}

	var place model.DeliveryIntent
	if err := r.db.Pool.QueryRow(t.Context(), `select send_event_owner, send_event_seq, send_queued_at from comment_deliveries where comment_id = $1 and target = $2`,
		waiting.PostID, waiting.Target).Scan(&place.EventOwner, &place.EventSeq, &place.CreatedAt); err != nil {
		t.Fatal(err)
	}
	place.PostID, place.Target, place.Attempt = waiting.PostID, waiting.Target, waiting.Number
	if got, want := read(attempts.PlaceSQL("d")+` > `+attempts.PlaceParamsSQL(1), attempts.PlaceArgs(place)...), []attempts.Key{newer}; !slices.Equal(got, want) {
		t.Errorf("behind %+v the queue holds %+v, want %+v", waiting, got, want)
	}
}

func TestEachAttemptOfTheRoleKnowsTheEndOfItsKeptCopy(t *testing.T) {
	r := newRig(t)
	post := r.post("SENDS-1")
	carrier, later := r.queued(post, reviewer), r.queued(post, reviewer)
	other := r.queued(post, "role:tester")
	r.exec(`update comment_deliveries set state = 'queued', envelope_id = 'envelope-1' where comment_id = $1 and target = $2 and attempt = $3`,
		carrier.PostID, carrier.Target, carrier.Number)
	kept := attempts.KeptCopy{PostID: post, Role: "reviewer", EnvelopeID: "envelope-1"}
	want := func(copied attempts.KeptCopy, wantForward, wantFound bool) {
		t.Helper()
		r.in(func(ctx context.Context, tx pgx.Tx) error {
			forward, found, err := attempts.KeptCopyEnd(ctx, tx, copied)
			if forward != wantForward || found != wantFound {
				t.Errorf("the end of %+v reads %v and %v, want %v and %v", copied, forward, found, wantForward, wantFound)
			}
			return err
		})
	}
	want(kept, false, false)
	for _, forward := range []bool{false, true, false} {
		r.in(func(ctx context.Context, tx pgx.Tx) error { return attempts.KeptCopyEnded(ctx, tx, kept, forward) })
	}
	want(kept, true, true)
	want(attempts.KeptCopy{PostID: post, Role: "reviewer", EnvelopeID: "envelope-2"}, false, false)
	want(attempts.KeptCopy{PostID: post, Role: "tester", EnvelopeID: "envelope-1"}, false, false)

	r.exec(`update comment_deliveries set send_ended_envelopes = null where comment_id = $1 and target = $2 and attempt = $3`,
		carrier.PostID, carrier.Target, carrier.Number)
	want(kept, true, true)
	rows, err := r.db.Pool.Query(t.Context(), `select target, attempt from comment_deliveries d where `+attempts.KeptCopyEndedSQL("d"))
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attempts.Key, error) {
		key := attempts.Key{PostID: post}
		return key, row.Scan(&key.Target, &key.Number)
	})
	if err != nil || !slices.Equal(waiting, []attempts.Key{carrier}) {
		t.Errorf("the attempts that wait for a copy that ended are %+v (%v), want %+v", waiting, err, carrier)
	}

	r.in(func(ctx context.Context, tx pgx.Tx) error {
		if err := attempts.LockRole(ctx, tx, post, "reviewer"); err != nil {
			return err
		}
		failed, err := attempts.FailKeptCopy(ctx, tx, kept, "unheld", "sent", []string{"arrived"})
		if err != nil || len(failed) != 1 || failed[0].Sent || failed[0].Key != carrier || failed[0].Error != "unheld" {
			t.Errorf("the end of the copy failed %+v (%v)", failed, err)
		}
		return err
	})
	for _, attempt := range []attempts.Key{later, other} {
		if got := r.row(attempt)["state"]; got != model.DeliveryStatePending {
			t.Errorf("the end of another copy left %+v %v", attempt, got)
		}
	}
}

func TestAClaimIsRenewedWhileTheHoldStands(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), session)
	claimedAt := r.claim(attempt).ClaimedAt
	hold := attempts.Hold{Name: "attempts-test", Holder: uuid.New()}
	renew := func(hold attempts.Hold, claimedAt time.Time) {
		t.Helper()
		if err := attempts.Renew(t.Context(), r.db.Pool, hold, attempt, claimedAt); err != nil {
			t.Fatal(err)
		}
	}
	before := r.row(attempt)
	renew(hold, claimedAt)
	r.wants("a renewal without the hold", before, r.row(attempt))
	r.exec(`insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + interval '1 minute')`, hold.Name, hold.Holder)
	renew(hold, claimedAt.Add(-time.Second))
	r.wants("a renewal of another claim", before, r.row(attempt))
	renew(hold, claimedAt)
	r.wants("a renewal", before, r.row(attempt), "claimed_at")
}
