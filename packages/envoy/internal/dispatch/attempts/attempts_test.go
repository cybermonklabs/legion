package attempts_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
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
		number, _, err = attempts.OpenNext(ctx, tx, attempts.Next{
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
	second := make(chan bool, 1)
	go func() {
		ended := true
		_ = pgx.BeginFunc(ctx, r.db.Pool, func(tx pgx.Tx) (err error) {
			ended, err = attempts.End(ctx, tx, attempt, attempts.Ending{Outcome: model.IntentFailed})
			return err
		})
		second <- ended
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if testwait.Receive(t, "the second end", second) {
		t.Error("the second end answers that it ended the sending")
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
	r.wants("the outcome", before, after, "state", "envelope_id", "session_id")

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

func TestAnOutcomeSaysWhoKeepsThePostAndWhatBecameOfItsCopy(t *testing.T) {
	r := newRig(t)
	envelope, keeper, failure, holder := "envelope-1", model.DeferredByListener, "nobody took it", "5b2f5a52-6c0e-4b7a-9f0e-0c4d53ad1d10"
	for _, tc := range []struct {
		what    string
		outcome attempts.Outcome
		want    map[string]any
	}{
		{"a copy that the listener keeps", attempts.Outcome{State: model.DeliveryStateQueued, EnvelopeID: &envelope, DeferredBy: &keeper},
			map[string]any{"state": "queued", "envelope_id": envelope, "deferred_by": keeper}},
		{"a copy that ended before", attempts.Outcome{State: model.DeliveryStateFailed, Error: &failure, DeferredBy: &keeper, EndedEnvelopeID: &envelope},
			map[string]any{"state": "failed", "error": failure, "deferred_by": keeper, "kept_expiry_envelope_id": envelope}},
		{"a copy that reached a session before", attempts.Outcome{State: model.DeliveryStateSent, EnvelopeID: &envelope, DeferredBy: &keeper, ForwardedTo: holder},
			map[string]any{"state": "sent", "envelope_id": envelope, "deferred_by": keeper, "session_id": holder}},
	} {
		attempt := r.queued(r.post("SENDS-1"), reviewer)
		before := r.row(attempt)
		r.in(func(ctx context.Context, tx pgx.Tx) error {
			stored, err := tc.outcome.Store(ctx, tx, attempt)
			if err == nil && (stored.DeferredBy == nil || *stored.DeferredBy != keeper) {
				t.Errorf("%s: the stored attempt names %v as who keeps it, want %s", tc.what, stored.DeferredBy, keeper)
			}
			return err
		})
		after := r.row(attempt)
		r.wants(tc.what, before, after, slices.Collect(maps.Keys(tc.want))...)
		for name, want := range tc.want {
			if after[name] != want {
				t.Errorf("%s: the attempt holds the %s %v, want %v", tc.what, name, after[name], want)
			}
		}
	}
}

func (r rig) keeps(attempt attempts.Key) attempts.KeptCopy {
	r.Helper()
	const envelope = "envelope-1"
	r.exec(`update comment_deliveries set state = 'queued', envelope_id = $4 where comment_id = $1 and target = $2 and attempt = $3`,
		attempt.PostID, attempt.Target, attempt.Number, envelope)
	return attempts.KeptCopy{PostID: attempt.PostID, Role: strings.TrimPrefix(attempt.Target, "role:"), EnvelopeID: envelope}
}

func (r rig) keptEnds(kept attempts.KeptCopy, end attempts.CopyEnd) (record attempts.CopyRecord) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		record, err = attempts.RecordKeptEnd(ctx, tx, kept, end)
		return err
	})
	return record
}

func (r rig) keptReaches(kept attempts.KeptCopy, session string) (record attempts.CopyRecord) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
		record, err = attempts.RecordKeptForward(ctx, tx, kept, session)
		return err
	})
	return record
}

func (r rig) wantsCopy(what string, kept attempts.KeptCopy, want attempts.CopyRecord) {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		got, err := attempts.ReadKeptCopy(ctx, tx, kept)
		if !reflect.DeepEqual(got, want) {
			r.Errorf("%s: the attempts know %+v with the end %+v, want %+v with %+v", what, got, got.End, want, want.End)
		}
		return err
	})
}

func (r rig) waitsForAnEndedCopy(post string) (waiting []attempts.Key) {
	r.Helper()
	rows, err := r.db.Pool.Query(r.Context(), `select target, attempt from comment_deliveries d where comment_id = $1 and `+attempts.KeptCopyEndedSQL("d"), post)
	if err != nil {
		r.Fatal(err)
	}
	waiting, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (attempts.Key, error) {
		key := attempts.Key{PostID: post}
		err := row.Scan(&key.Target, &key.Number)
		return key, err
	})
	if err != nil {
		r.Fatal(err)
	}
	return waiting
}

func TestEachAttemptOfTheRoleKnowsTheEndOfItsKeptCopy(t *testing.T) {
	r := newRig(t)
	post := r.post("SENDS-1")
	carrier, later, other := r.queued(post, reviewer), r.queued(post, reviewer), r.queued(post, "role:tester")
	kept := r.keeps(carrier)
	r.wantsCopy("before a notice", kept, attempts.CopyRecord{})

	first := attempts.CopyEnd{Cause: "expired"}
	if got := r.keptEnds(kept, attempts.CopyEnd{}); !reflect.DeepEqual(got, attempts.CopyRecord{End: &first}) {
		t.Errorf("the first notice, which names no cause, answers %+v with the end %+v, want %+v", got, got.End, first)
	}
	both := attempts.CopyEnd{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "2h0m0s"}
	for _, repeat := range []attempts.CopyEnd{
		{ForwardUnconfirmed: true, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"}, {Cause: "key_conflict", KeepFor: "3h0m0s"},
	} {
		if got := r.keptEnds(kept, repeat); !reflect.DeepEqual(got, attempts.CopyRecord{End: &both}) {
			t.Errorf("the notice %+v answers %+v with the end %+v, want %+v", repeat, got, got.End, both)
		}
	}
	r.wantsCopy("after three notices", kept, attempts.CopyRecord{End: &both})
	r.wantsCopy("another copy", attempts.KeptCopy{PostID: post, Role: "reviewer", EnvelopeID: "envelope-2"}, attempts.CopyRecord{})
	r.wantsCopy("another role", attempts.KeptCopy{PostID: post, Role: "tester", EnvelopeID: "envelope-1"}, attempts.CopyRecord{})
	if got := r.keptEnds(attempts.KeptCopy{PostID: post, Role: "nobody", EnvelopeID: "envelope-1"}, first); got.End != nil {
		t.Errorf("the end of a copy for a role with no attempt answers %+v, want none", got.End)
	}

	r.exec(`update comment_deliveries set send_ended_envelopes = null where comment_id = $1 and target = $2 and attempt = $3`,
		carrier.PostID, carrier.Target, carrier.Number)
	r.wantsCopy("an attempt beside it", kept, attempts.CopyRecord{End: &both})
	if waiting := r.waitsForAnEndedCopy(post); !slices.Equal(waiting, []attempts.Key{carrier}) {
		t.Errorf("the attempts that wait for a copy that ended are %+v, want %+v", waiting, carrier)
	}

	before := r.row(carrier)
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		if err := attempts.LockRole(ctx, tx, post, "reviewer"); err != nil {
			return err
		}
		failed, err := attempts.FailKeptCopy(ctx, tx, kept, attempts.CopyFailures{ByListener: "unheld", ByRoleService: "unheld by the service", Sent: "unread"})
		if err != nil || len(failed) != 1 || failed[0].Sent || failed[0].Attempt.Attempt != carrier.Number || *failed[0].Attempt.Error != "unheld" {
			t.Errorf("the end of the copy failed %+v (%v)", failed, err)
		}
		return err
	})
	r.wants("the end of the copy", before, r.row(carrier), "state", "error", "envelope_id", "kept_expiry_envelope_id")
	for _, attempt := range []attempts.Key{later, other} {
		if got := r.row(attempt)["state"]; got != model.DeliveryStatePending {
			t.Errorf("the end of another copy left %+v %v", attempt, got)
		}
	}
}

func TestTheEndOfAKeptCopyIsWordedByWhoKeptIt(t *testing.T) {
	r := newRig(t)
	const possibly = rolesend.PossiblyDeliveredWords
	with := attempts.CopyFailures{ByListener: "the listener kept it", ByRoleService: "the service kept it", Sent: "nobody read it"}
	ofService := with
	ofService.FromRoleService = true
	for _, tc := range []struct {
		what, set, want string
		with            attempts.CopyFailures
		sent            bool
	}{
		{"kept by the listener", `deferred_by = 'listener'`, with.ByListener, ofService, false},
		{"kept by the role service", `deferred_by = 'role_service'`, with.ByRoleService, with, false},
		{"that names nobody, with a notice of the listener", `deferred_by = null`, with.ByListener, with, false},
		{"that names nobody, with a notice of the role service", `deferred_by = null`, with.ByRoleService, ofService, false},
		{"sent to a session", `state = 'sent', session_id = 's-1'`, with.Sent, with, true},
		{"whose earlier try may have arrived", `deferred_by = 'listener', send_last_error = '` + possibly + `'`, possibly, with, false},
	} {
		attempt := r.queued(r.post("SENDS-1"), reviewer)
		kept := r.keeps(attempt)
		r.exec(`update comment_deliveries set `+tc.set+` where comment_id = $1`, attempt.PostID)
		r.in(func(ctx context.Context, tx pgx.Tx) error {
			failed, err := attempts.FailKeptCopy(ctx, tx, kept, tc.with)
			if err == nil && (len(failed) != 1 || failed[0].Sent != tc.sent || *failed[0].Attempt.Error != tc.want) {
				t.Errorf("an attempt %s: the end of its copy failed %+v, want the error %q and sent %t", tc.what, failed, tc.want, tc.sent)
			}
			return err
		})
	}
}

func TestAKeptCopyThatReachedASessionIsDeliveredBesideItsEnd(t *testing.T) {
	const holder, second = "5b2f5a52-6c0e-4b7a-9f0e-0c4d53ad1d10", "9d1b1a0e-9f3c-4a55-8d0e-2f6f0d3c7b11"
	end := attempts.CopyEnd{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "2h0m0s"}
	r := newRig(t)
	fails := func(kept attempts.KeptCopy, with attempts.CopyFailures) (failed []attempts.FailedCopy) {
		r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
			failed, err = attempts.FailKeptCopy(ctx, tx, kept, with)
			return err
		})
		return failed
	}
	delivers := func(kept attempts.KeptCopy, session string) (delivered []model.CommentDelivery) {
		r.in(func(ctx context.Context, tx pgx.Tx) (err error) {
			delivered, err = attempts.DeliverKeptCopy(ctx, tx, kept, session)
			return err
		})
		return delivered
	}

	attempt := r.queued(r.post("SENDS-1"), reviewer)
	kept := r.keeps(attempt)
	before := r.row(attempt)
	if got := r.keptReaches(kept, holder); !reflect.DeepEqual(got, attempts.CopyRecord{Session: holder}) {
		t.Errorf("the forward answers %+v, want the session %s and no end", got, holder)
	}
	if got := r.keptReaches(kept, second); got.Session != holder {
		t.Errorf("a second forward answers the session %s, want the first one's %s", got.Session, holder)
	}
	r.keptEnds(kept, end)
	r.wantsCopy("a forward and then an end", kept, attempts.CopyRecord{End: &end, Session: holder})
	if waiting := r.waitsForAnEndedCopy(kept.PostID); len(waiting) != 0 {
		t.Errorf("the attempts %+v of a copy that reached a session wait as of one that reached nobody", waiting)
	}
	if delivered := delivers(kept, holder); len(delivered) != 1 || delivered[0].Attempt != attempt.Number || delivered[0].State != model.DeliveryStateSent {
		t.Errorf("the forward delivered %+v, want attempt %d", delivered, attempt.Number)
	}
	r.wants("the forward", before, r.row(attempt), "state", "session_id", "send_ended_envelopes")
	if failed := fails(kept, attempts.CopyFailures{ByListener: "unheld"}); len(failed) != 0 {
		t.Errorf("the end failed %+v, which a session has", failed)
	}

	attempt = r.queued(r.post("SENDS-1"), reviewer)
	kept = r.keeps(attempt)
	before = r.row(attempt)
	r.keptEnds(kept, end)
	if failed := fails(kept, attempts.CopyFailures{ByListener: "unheld"}); len(failed) != 1 {
		t.Errorf("the end failed %+v, want attempt %d", failed, attempt.Number)
	}
	if got := r.keptReaches(kept, holder); !reflect.DeepEqual(got, attempts.CopyRecord{End: &end, Session: holder}) {
		t.Errorf("a forward after the end answers %+v with the end %+v, want both", got, got.End)
	}
	if delivered := delivers(kept, holder); len(delivered) != 1 || delivered[0].Error != nil || delivered[0].SessionID == nil || *delivered[0].SessionID != holder {
		t.Errorf("the forward after the end delivered %+v, want attempt %d to %s with no error", delivered, attempt.Number, holder)
	}
	r.wants("the end and then the forward", before, r.row(attempt), "state", "session_id", "send_ended_envelopes")
	if delivered := delivers(kept, holder); len(delivered) != 0 {
		t.Errorf("the repeated forward delivered %+v again", delivered)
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
