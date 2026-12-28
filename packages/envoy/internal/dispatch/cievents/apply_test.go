package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fakeKind = "check_suite"

const applyEpoch int64 = 1_797_000_000_000_001

var applyBase = time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

func published(seq uint64) time.Time { return applyBase.Add(time.Duration(seq) * time.Second) }

func deliveryRaw(t *testing.T, kind string, epoch int64, seq uint64, delivery, body string) Raw {
	t.Helper()
	item := contracts.Envelope{
		EventID: "event-" + delivery, Source: "github", SourceEventID: delivery,
		Topic: contracts.GithubCICopySubject("octo-org", "octo-repo", kind, "completed"), DedupeKey: "github." + delivery,
		IssuedAt: 1, PayloadSummary: kind, Payload: body, TraceID: "trace-" + delivery,
	}
	return envelopeRaw(t, item, epoch, seq)
}

func envelopeRaw(t *testing.T, item contracts.Envelope, epoch int64, seq uint64) Raw {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return Raw{
		Subject: item.Topic, Data: data, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: published(seq),
		CanHold: func() bool { return true }, Hold: func(string, string, func(HeldMessage)) {},
	}
}

func applyCommitted(t *testing.T, pool *store.Pool, registry *Registry, raws ...Raw) []Result {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := ApplyBatch(ctx, tx, registry, raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the batch: %v", err)
	}
	return results
}

type handlerCalls struct {
	mu       sync.Mutex
	messages []Message
}

func (c *handlerCalls) add(msg Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, msg)
}

func (c *handlerCalls) all() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.messages)
}

func recordingHandler(effect string, calls *handlerCalls, answer func(Message) error) Handler {
	return Handler{Kind: fakeKind, Effect: effect, Version: 1, Apply: func(_ context.Context, _ pgx.Tx, msg Message) (Applied, error) {
		calls.add(msg)
		if answer == nil {
			return Applied{}, nil
		}
		return Applied{}, answer(msg)
	}}
}

type parkedRowOf struct {
	kind, reason, errText, payload, delivery string
	attempts                                 int
	notBefore                                time.Time
}

func readParked(t *testing.T, pool *store.Pool, epoch int64, seq uint64) (parkedRowOf, bool) {
	t.Helper()
	var row parkedRowOf
	err := pool.QueryRow(t.Context(), `select kind, reason, error, payload, delivery, attempts, not_before
		from ci_event_parked where stream_epoch = $1 and stream_seq = $2`, epoch, int64(seq)).
		Scan(&row.kind, &row.reason, &row.errText, &row.payload, &row.delivery, &row.attempts, &row.notBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false
	}
	if err != nil {
		t.Fatalf("read the parked row at %d:%d: %v", epoch, seq, err)
	}
	return row, true
}

// A message under none of dispatch-ci's filters is refused before its envelope decodes, so it is
// neither parked nor applied: the CI lane's old subjects, a copy of an event the durable does not
// read (merge_group, a pull request's queue action), a copy subject with no action token, another
// GitHub-lane kind, a subject one token short, and a repair subject with a token more. The same
// message under each filter decodes (the control), under the kind after ci, a status copy's
// included. Mutant: the subject check removed (each decodes; fails).
func TestAMessageUnderNoneOfTheDurablesFiltersIsRefused(t *testing.T) {
	t.Parallel()
	lane := deliveryRaw(t, contracts.GithubCheckRun, applyEpoch, 1, "delivery-1", `{}`)
	for _, row := range []struct{ subject, kind string }{
		{"notifications.github.octo-org.octo-repo.ci.check_run.completed", contracts.GithubCheckRun},
		{"notifications.github.octo-org.octo-repo.ci.check_suite.completed", contracts.GithubCheckSuite},
		{"notifications.github.octo-org.octo-repo.ci.workflow_job.queued", contracts.GithubWorkflowJob},
		{"notifications.github.octo-org.octo-repo.ci.workflow_run.requested", contracts.GithubWorkflowRun},
		{"notifications.github.octo-org.octo-repo.ci.status.success", contracts.GithubStatusKind},
	} {
		raw := lane
		raw.Subject = row.subject
		msg, err := Decode(raw)
		if err != nil || msg.Kind != row.kind {
			t.Errorf("the message under %s = kind %q, %v; want it decoded under %s", row.subject, msg.Kind, err, row.kind)
		}
	}
	for _, subject := range []string{
		"notifications.ci.octo-org.octo-repo.check_run",
		"notifications.github.octo-org.octo-repo.ci.merge_group.checks_requested",
		"notifications.github.octo-org.octo-repo.ci.pull_request.enqueued",
		"notifications.github.octo-org.octo-repo.ci.check_run",
		"notifications.github.octo-org.octo-repo.pr.7.opened",
		"notifications.github.octo-org.ci.check_run.completed",
		"notifications.github.octo-org.octo-repo.ci.repair.extra",
		"notifications.github..octo-repo.ci.check_run.completed",
		"notifications.github.octo-org.octo-repo.ci.check_run.completed.extra",
		"notifications.github.octo-org.octo-repo.ci.check_run..extra",
	} {
		raw := lane
		raw.Subject = subject
		_, err := Decode(raw)
		var refused *Refusal
		if !errors.As(err, &refused) || refused.Reason != RefusedSubject {
			t.Errorf("the message under %s: %v, want refused for its subject", subject, err)
		}
	}
}

// An envelope that does not decode, and a repair payload that is no repair message, are parked as
// undecodable with the error that refused them, under the subject's kind or the payload's, with the
// bytes as they came, and the intake acknowledges them (Acknowledge).
func TestAnUndecodableMessageIsParkedWithItsReasonAndAcknowledged(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	notJSON := Raw{Subject: contracts.GithubCICopySubject("octo-org", "octo-repo", contracts.GithubCheckRun, "completed"), Data: []byte("not json"),
		StreamEpoch: applyEpoch, StreamSeq: 1, PublishedAt: published(1)}
	notRepair := envelopeRaw(t, contracts.Envelope{
		Source: contracts.CIRepairSource, SourceEventID: "repair:check_suite:octo-org/octo-repo:7:1",
		Topic: contracts.GithubCIRepairSubject("octo-org", "octo-repo"), Payload: `{"kind":"check_suite","repair":false}`,
	}, applyEpoch, 2)
	results := applyCommitted(t, pool, NewRegistry(), notJSON, notRepair)
	for i, want := range []struct {
		raw  Raw
		kind string
	}{{notJSON, contracts.GithubCheckRun}, {notRepair, "check_suite"}} {
		result := results[i]
		if result.Parked != ParkedUndecodable || result.Outcome != Acknowledge || result.Err == nil {
			t.Errorf("message %d = %+v, want parked undecodable with its error, acknowledged", i, result)
		}
		row, ok := readParked(t, pool, applyEpoch, want.raw.StreamSeq)
		if !ok || row.reason != ParkedUndecodable || row.kind != want.kind || row.errText == "" || row.payload != string(want.raw.Data) {
			t.Errorf("message %d's parked row = %+v (held %t), want reason undecodable, kind %s, the error text and the bytes as they came",
				i, row, ok, want.kind)
		}
	}
}

func insertTestRun(t *testing.T, pool *store.Pool, runID int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id,
			app_slug, check_suite_id, status, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
			stream_seq, stream_epoch, delivery)
		values ($1, 1, 'octo-org/octo-repo', 'abc123', 'build', 15368, 'github-actions', 77, 'in_progress',
			'https://github.com/octo-org/octo-repo/runs/1', $2, $2, $2, $2, 1, $3, 'delivery-run')`,
		runID, published(1), applyEpoch); err != nil {
		t.Fatalf("store check run %d: %v", runID, err)
	}
}

func checkRunRepair(t *testing.T, runID int64, seq uint64) Raw {
	t.Helper()
	readAt := published(seq)
	item := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: runID, Need: "1", HeadSHA: "abc123",
		Reason: contracts.RepairOverdue, Boundary: seq - 1, BoundaryEpoch: applyEpoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":%d,"status":"completed"}`, runID)),
	})
	return envelopeRaw(t, item, applyEpoch, seq)
}

// A repair answer the intake parks still counts as a read of the object it names (D6, "Parking";
// RecordParkedRead): parked no_handler by a build with no check_run handler, and parked poison by a
// handler that refuses it, each writes its run's read_at, the answer's publish time, with read_status
// 0. Mutant: the park without RecordParkedRead (read_at stays null; fails).
func TestAParkedRepairAnswerCountsAsARead(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	insertTestRun(t, pool, 501)
	insertTestRun(t, pool, 502)
	refusing := NewRegistry(Handler{Kind: contracts.GithubCheckRun, Effect: "ci_check_run_refusing", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) {
			return Applied{}, fmt.Errorf("%w: refused", ErrPoison)
		}})
	if results := applyCommitted(t, pool, NewRegistry(), checkRunRepair(t, 501, 10)); results[0].Parked != ParkedNoHandler {
		t.Fatalf("a check_run repair with no handler = %+v, want parked no_handler", results[0])
	}
	if results := applyCommitted(t, pool, refusing, checkRunRepair(t, 502, 11)); results[0].Parked != ParkedPoison {
		t.Fatalf("a check_run repair its handler refuses = %+v, want parked poison", results[0])
	}
	for runID, seq := range map[int64]uint64{501: 10, 502: 11} {
		var readAt *time.Time
		var status *int
		if err := pool.QueryRow(t.Context(), `select read_at, read_status from ci_check_runs where check_run_id = $1`, runID).
			Scan(&readAt, &status); err != nil {
			t.Fatal(err)
		}
		if readAt == nil || !readAt.Equal(published(seq)) || status == nil || *status != 0 {
			t.Errorf("run %d after its parked answer: read_at %v, read_status %v; want %s and 0", runID, readAt, status, published(seq))
		}
	}
}

// A kind's first handler replays every message parked no_handler before it existed once, in stream
// order, and deletes each row; a second replay finds none and applies nothing. Mutants: the rows
// replayed in another order (fails on the order); a replayed row not deleted (fails on the rows
// left).
func TestAKindsFirstHandlerReplaysItsParkedMessagesOnceInStreamOrder(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	var raws []Raw
	for seq := uint64(1); seq <= 5; seq++ {
		raws = append(raws, deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-%d", seq), `{"action":"completed"}`))
	}
	for i, result := range applyCommitted(t, pool, NewRegistry(), raws...) {
		if result.Parked != ParkedNoHandler || result.Kind != fakeKind {
			t.Fatalf("message %d with no handler = %+v, want parked no_handler under %s", i, result, fakeKind)
		}
	}
	calls := &handlerCalls{}
	replayer := NewReplayer(NewRegistry(recordingHandler("ci_fake", calls, nil)), nil)
	if due, err := replayer.Due(t.Context(), pool, time.Now()); err != nil || !due {
		t.Fatalf("Due with five parked rows of a handled kind = %t, %v; want true", due, err)
	}
	outcome, err := replayer.Batch(t.Context(), pool, time.Now())
	if err != nil || outcome.Rows != 5 || outcome.Applied[fakeKind] != 5 {
		t.Fatalf("the first replay = %+v, %v; want 5 rows applied", outcome, err)
	}
	var order []uint64
	for _, msg := range calls.all() {
		order = append(order, msg.StreamSeq)
		if msg.CanHold() || msg.AfterCommit != nil || msg.Replayed {
			t.Errorf("replayed row %d could be held (CanHold %t, AfterCommit set %t) or read as a replay message (%t)",
				msg.StreamSeq, msg.CanHold(), msg.AfterCommit != nil, msg.Replayed)
		}
	}
	if !slices.Equal(order, []uint64{1, 2, 3, 4, 5}) {
		t.Errorf("the handler was handed sequences %v, want 1 to 5 once each in stream order", order)
	}
	for seq := uint64(1); seq <= 5; seq++ {
		if row, ok := readParked(t, pool, applyEpoch, seq); ok {
			t.Errorf("row %d is still parked after its replay: %+v", seq, row)
		}
	}
	again, err := replayer.Batch(t.Context(), pool, time.Now())
	if err != nil || again.Rows != 0 || len(calls.all()) != 5 {
		t.Errorf("the second replay = %+v, %v with %d calls in all; want no row and no new call", again, err, len(calls.all()))
	}
}

// Two handlers on one kind each claim the message under their own effect and apply it once, live and
// replayed: a delivery seen again applies neither. Mutant: one claim for the message (the second
// handler never applies; fails).
func TestTwoHandlersOnOneKindEachApplyOnce(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	first, second := &handlerCalls{}, &handlerCalls{}
	registry := NewRegistry(recordingHandler("ci_fake_first", first, nil), recordingHandler("ci_fake_second", second, nil))
	live := deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-live", `{}`)
	applyCommitted(t, pool, registry, live)
	again := deliveryRaw(t, fakeKind, applyEpoch, 2, "delivery-live", `{}`)
	applyCommitted(t, pool, registry, again)
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 3, "delivery-parked", `{}`))
	if _, err := NewReplayer(registry, nil).Batch(t.Context(), pool, time.Now()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	for name, calls := range map[string]*handlerCalls{"first": first, "second": second} {
		var ids []string
		for _, msg := range calls.all() {
			ids = append(ids, msg.ID)
		}
		if !slices.Equal(ids, []string{"delivery-live", "delivery-parked"}) {
			t.Errorf("the %s handler applied %v, want delivery-live once and delivery-parked once", name, ids)
		}
	}
}

func fakeRowsTable(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `create table ci_fake_rows (object text primary key, stream_epoch bigint not null,
		stream_seq bigint not null, last_message_at timestamptz not null)`); err != nil {
		t.Fatal(err)
	}
}

func orderingHandler(calls *handlerCalls) Handler {
	return Handler{Kind: fakeKind, Effect: "ci_fake_ordered", Version: 1, Apply: func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
		calls.add(msg)
		if !msg.CanHold() {
			return Applied{}, NeedsMessage
		}
		var body struct {
			Object string `json:"object"`
		}
		if err := json.Unmarshal([]byte(msg.Envelope.Payload), &body); err != nil {
			return Applied{}, fmt.Errorf("%w: %w", ErrPoison, err)
		}
		_, err := tx.Exec(ctx, `insert into ci_fake_rows (object, stream_epoch, stream_seq, last_message_at) values ($1, $2, $3, $4)
			on conflict (object) do update set stream_epoch = excluded.stream_epoch, stream_seq = excluded.stream_seq,
				last_message_at = excluded.last_message_at
			where (excluded.stream_epoch, excluded.stream_seq) > (ci_fake_rows.stream_epoch, ci_fake_rows.stream_seq)`,
			body.Object, msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt)
		return Applied{Changed: true}, err
	}}
}

func readFakeRow(t *testing.T, pool *store.Pool, object string) (int64, uint64, time.Time) {
	t.Helper()
	var epoch, seq int64
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select stream_epoch, stream_seq, last_message_at from ci_fake_rows where object = $1`, object).
		Scan(&epoch, &seq, &at); err != nil {
		t.Fatalf("read %s's row: %v", object, err)
	}
	return epoch, uint64(seq), at
}

// A parked row whose handler needs a hold is published again as a replay message, and that message,
// applied live at a later sequence, writes the parked message's own pair and publish time: a delivery
// of the same object at a sequence between the two is newer than it (D6, V9-2). Mutant: the replay
// message stamped with its own pair (the later delivery reads as older and changes nothing; fails).
func TestAReplayedDeliveryKeepsItsOriginalSequence(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	fakeRowsTable(t, pool)
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
	var republished []contracts.Envelope
	calls := &handlerCalls{}
	registry := NewRegistry(orderingHandler(calls))
	replayer := NewReplayer(registry, func(_ context.Context, item contracts.Envelope) error {
		republished = append(republished, item)
		return nil
	})
	outcome, err := replayer.Batch(t.Context(), pool, time.Now())
	if err != nil || outcome.Republished != 1 || len(republished) != 1 {
		t.Fatalf("the replay of a row whose handler needs a hold = %+v, %v with %d publishes; want one published again",
			outcome, err, len(republished))
	}
	if id := fmt.Sprintf("replay:%s:%d:7", fakeKind, applyEpoch); republished[0].SourceEventID != id {
		t.Errorf("the replay message's id = %q, want %q", republished[0].SourceEventID, id)
	}
	if _, ok := readParked(t, pool, applyEpoch, 7); ok {
		t.Errorf("the row is still parked after its replay message was acknowledged")
	}
	results := applyCommitted(t, pool, registry, envelopeRaw(t, republished[0], applyEpoch, 9000))
	if !results[0].Replay || results[0].Parked != "" {
		t.Fatalf("the replay message applied live = %+v, want a replay applied", results[0])
	}
	live := calls.all()[len(calls.all())-1]
	if live.StreamSeq != 7 || live.StreamEpoch != applyEpoch || !live.PublishedAt.Equal(applyBase.Add(7*time.Second)) || live.ID != "delivery-7" || !live.Replayed || live.Repair != nil {
		t.Errorf("the replay message reached the handler as %+v, want the delivery it stands for at (%d, 7), its publish time and id, Replayed",
			live, applyEpoch)
	}
	if epoch, seq, _ := readFakeRow(t, pool, "run-1"); epoch != applyEpoch || seq != 7 {
		t.Errorf("the replay wrote (%d, %d), want the parked message's own pair (%d, 7)", epoch, seq, applyEpoch)
	}
	applyCommitted(t, pool, registry, deliveryRaw(t, fakeKind, applyEpoch, 8000, "delivery-8000", `{"object":"run-1"}`))
	if epoch, seq, _ := readFakeRow(t, pool, "run-1"); epoch != applyEpoch || seq != 8000 {
		t.Errorf("a delivery at (%d, 8000) after the replay left the row at (%d, %d); want it newer than the replay's (%d, 7)",
			applyEpoch, epoch, seq, applyEpoch)
	}
}

// A parked row whose handler answers RetryLater waits 2^attempts minutes, at most an hour, before
// each next try, and the gauge of attempts follows it to 24; at the 25th RetryLater the row is parked
// poison with that answer's error and leaves the gauge (D6, V9-5; ledger row 22). Mutant: no bound
// (the row stays no_handler; fails).
func TestARowRetriedPast24AttemptsIsParkedPoisonWithItsLastError(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 3, "delivery-3", `{}`))
	calls := &handlerCalls{}
	replayer := NewReplayer(NewRegistry(recordingHandler("ci_fake", calls, func(Message) error {
		return fmt.Errorf("%w: waiting for the attempt row", RetryLater)
	})), nil)
	now := time.Now().Truncate(time.Microsecond)
	for attempt := 1; attempt <= MaxReplayAttempts; attempt++ {
		outcome, err := replayer.Batch(t.Context(), pool, now)
		if err != nil || outcome.Retried != 1 {
			t.Fatalf("try %d = %+v, %v; want the row left to wait", attempt, outcome, err)
		}
		row, ok := readParked(t, pool, applyEpoch, 3)
		wantWait := min(time.Minute<<(attempt-1), time.Hour)
		if !ok || row.reason != ParkedNoHandler || row.attempts != attempt || !row.notBefore.Equal(now.Add(wantWait).Truncate(time.Microsecond)) {
			t.Fatalf("after try %d the row is %+v (held %t), want no_handler with attempts %d and not_before %s on",
				attempt, row, ok, attempt, wantWait)
		}
		if due, err := replayer.Due(t.Context(), pool, now); err != nil || due {
			t.Fatalf("the check after try %d = %t, %v; want the row not due within its backoff", attempt, due, err)
		}
		if gauge := replayer.Attempts()[fakeKind]; gauge != attempt {
			t.Fatalf("after try %d the check set the gauge to %d, want %d", attempt, gauge, attempt)
		}
		if early, err := replayer.Batch(t.Context(), pool, now.Add(wantWait-time.Second)); err != nil || early.Rows != 0 {
			t.Fatalf("a replay a second before try %d's backoff ends = %+v, %v; want no row taken", attempt, early, err)
		}
		now = now.Add(wantWait)
	}
	outcome, err := replayer.Batch(t.Context(), pool, now)
	if err != nil || outcome.Poisoned != 1 {
		t.Fatalf("the 25th try = %+v, %v; want the row parked poison", outcome, err)
	}
	row, _ := readParked(t, pool, applyEpoch, 3)
	if row.reason != ParkedPoison || !strings.Contains(row.errText, "waiting for the attempt row") {
		t.Errorf("after the 25th try the row is %+v, want poison with its last error", row)
	}
	if _, err := replayer.Due(t.Context(), pool, now); err != nil {
		t.Fatal(err)
	}
	if gauge, waiting := replayer.Attempts()[fakeKind]; waiting {
		t.Errorf("the check after the 25th try still sets the gauge to %d for the row parked poison", gauge)
	}
	if len(calls.all()) != MaxReplayAttempts+1 {
		t.Errorf("the handler was called %d times, want %d", len(calls.all()), MaxReplayAttempts+1)
	}
}

func TestDuplicateIdentityIsSourceEventIDNotDedupeKey(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	calls := &handlerCalls{}
	registry := NewRegistry(recordingHandler("ci_fake_identity", calls, nil))
	makeRaw := func(seq uint64, id, key string) Raw {
		item := contracts.Envelope{
			EventID: fmt.Sprintf("event-%d", seq), Source: "github", SourceEventID: id,
			Topic:     contracts.GithubCICopySubject("octo-org", "octo-repo", fakeKind, "completed"),
			DedupeKey: key, Payload: `{}`,
		}
		return envelopeRaw(t, item, applyEpoch, seq)
	}
	first := applyCommitted(t, pool, registry, makeRaw(1, "delivery-1", "github-ci.delivery-1"))
	duplicate := applyCommitted(t, pool, registry, makeRaw(2, "delivery-1", "another-key"))
	distinct := applyCommitted(t, pool, registry, makeRaw(3, "delivery-2", "github-ci.delivery-1"))
	if first[0].Refused != "" || duplicate[0].Refused != RefusedDuplicate || distinct[0].Refused != "" {
		t.Fatalf("results: first=%+v duplicate=%+v distinct=%+v", first[0], duplicate[0], distinct[0])
	}
	if got := len(calls.all()); got != 2 {
		t.Fatalf("handler called %d times, want 2 distinct source event IDs", got)
	}
}

// A batch decodes each message once: the Lock of its kind and its Apply are handed the same decoded
// message, so the payload each sees is one string, not a copy a second decode made. A neighbour that
// does not decode reaches neither the Lock nor an Apply, and is parked undecodable.
func TestABatchDecodesEachMessageOnceForItsLockAndItsApply(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	locked := map[string]*byte{}
	var applied, decodedAgain []string
	handler := Handler{Kind: fakeKind, Effect: "ci_fake_decode_once", Version: 1,
		Lock: func(_ context.Context, _ pgx.Tx, msgs []Message) error {
			for _, msg := range msgs {
				locked[msg.ID] = unsafe.StringData(msg.Envelope.Payload)
			}
			return nil
		},
		Apply: func(_ context.Context, _ pgx.Tx, msg Message) (Applied, error) {
			applied = append(applied, msg.ID)
			if locked[msg.ID] != unsafe.StringData(msg.Envelope.Payload) {
				decodedAgain = append(decodedAgain, msg.ID)
			}
			return Applied{}, nil
		}}
	notJSON := Raw{Subject: contracts.GithubCICopySubject("octo-org", "octo-repo", fakeKind, "completed"), Data: []byte("not json"),
		StreamEpoch: applyEpoch, StreamSeq: 2, PublishedAt: published(2)}
	results := applyCommitted(t, pool, NewRegistry(handler),
		deliveryRaw(t, fakeKind, applyEpoch, 1, "delivery-1", `{"object":"run-1"}`),
		notJSON,
		deliveryRaw(t, fakeKind, applyEpoch, 3, "delivery-3", `{"object":"run-3"}`))
	if got := slices.Sorted(maps.Keys(locked)); !slices.Equal(got, []string{"delivery-1", "delivery-3"}) {
		t.Errorf("the Lock was handed %v, want delivery-1 and delivery-3 and not the message that does not decode", got)
	}
	if !slices.Equal(applied, []string{"delivery-1", "delivery-3"}) {
		t.Errorf("the Apply was handed %v, want delivery-1 then delivery-3", applied)
	}
	if len(decodedAgain) != 0 {
		t.Errorf("the Apply of %v was handed a payload decoded again, not the message its Lock was handed", decodedAgain)
	}
	if results[1].Parked != ParkedUndecodable {
		t.Errorf("the message that does not decode = %+v, want parked undecodable", results[1])
	}
}

func deadlockRowsTable(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `create table ci_deadlock_rows (id text primary key);
		insert into ci_deadlock_rows (id) values ('a'), ('b')`); err != nil {
		t.Fatalf("create deadlock rows table: %v", err)
	}
}

func realDeadlockInTx(t *testing.T, shared *store.Pool, tx pgx.Tx, rowA, rowB string) (func(), error) {
	t.Helper()
	ctx := testwait.Context(t)
	var txPID uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&txPID); err != nil {
		t.Fatalf("read victim backend pid: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1 from ci_deadlock_rows where id = $1 for update`, rowA); err != nil {
		return func() {}, err
	}
	contender := storetest.Traced(t, shared, nil, map[string]string{"deadlock_timeout": "1h"})
	otherTx, err := contender.Begin(ctx)
	if err != nil {
		t.Fatalf("begin contending transaction: %v", err)
	}
	var otherPID uint32
	if err := otherTx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&otherPID); err != nil {
		_ = otherTx.Rollback(context.Background())
		t.Fatalf("read contender backend pid: %v", err)
	}
	if _, err := otherTx.Exec(ctx, `select 1 from ci_deadlock_rows where id = $1 for update`, rowB); err != nil {
		_ = otherTx.Rollback(context.Background())
		t.Fatalf("contender lock %s: %v", rowB, err)
	}
	waited := make(chan error, 1)
	go func() {
		_, err := otherTx.Exec(ctx, `select 1 from ci_deadlock_rows where id = $1 for update`, rowA)
		waited <- err
	}()
	if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: shared}, txPID, otherPID, waited); ended {
		_ = otherTx.Rollback(context.Background())
		t.Fatalf("contender took %s without queueing behind victim (%v)", rowA, err)
	}
	_, deadlockErr := tx.Exec(ctx, `select 1 from ci_deadlock_rows where id = $1 for update`, rowB)
	finish := func() {
		defer func() { _ = otherTx.Rollback(context.Background()) }()
		if err := testwait.Receive(t, "contender to unblock after victim deadlocked", waited); err != nil {
			t.Fatalf("contender was ended in victim's place: %v", err)
		}
	}
	return finish, deadlockErr
}

func realUniqueViolation(t *testing.T, tx pgx.Tx, rowID string) error {
	t.Helper()
	sp, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin savepoint for unique violation: %v", err)
	}
	_, dupErr := sp.Exec(t.Context(), `insert into ci_deadlock_rows (id) values ($1)`, rowID)
	if rbErr := sp.Rollback(t.Context()); rbErr != nil {
		t.Fatalf("rollback unique-violation savepoint: %v", rbErr)
	}
	if dupErr == nil {
		t.Fatalf("insert duplicate %s succeeded, want SQLSTATE 23505", rowID)
	}
	return dupErr
}

func TestApplyAlonePropagatesRealDeadlockAndPreservesPoisonClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		withDup bool
		join    func(error) error
	}{
		{name: "handler deadlock", join: func(err error) error { return err }},
		{name: "handler deadlock joined with ErrPoison", join: func(err error) error {
			return errors.Join(fmt.Errorf("%w: alongside deadlock", ErrPoison), err)
		}},
		{name: "handler deadlock joined after SQLSTATE 23505", withDup: true},
		{name: "handler deadlock joined with RetryLater", join: func(err error) error {
			return errors.Join(fmt.Errorf("%w: alongside deadlock", RetryLater), err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			fakeRowsTable(t, pool)
			deadlockRowsTable(t, pool)
			victim := storetest.Traced(t, pool, nil, map[string]string{"deadlock_timeout": "100ms"})
			raw := deliveryRaw(t, fakeKind, applyEpoch, 11, "delivery-deadlock-alone", `{"object":"run-11"}`)
			failOnce := true
			finish := func() {}
			registry := NewRegistry(Handler{
				Kind: fakeKind, Effect: "ci_fake_alone", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
					if _, err := tx.Exec(ctx, `insert into ci_fake_rows (object, stream_epoch, stream_seq, last_message_at) values ($1, $2, $3, $4)`,
						"run-11", msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt); err != nil {
						return Applied{}, err
					}
					if failOnce {
						failOnce = false
						var pre error
						if tc.withDup {
							pre = realUniqueViolation(t, tx, "a")
						}
						done, dlErr := realDeadlockInTx(t, pool, tx, "a", "b")
						finish = done
						if pre != nil {
							return Applied{}, errors.Join(pre, dlErr)
						}
						return Applied{}, tc.join(dlErr)
					}
					return Applied{Changed: true}, nil
				},
			})

			tx, err := victim.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			res, applyErr := ApplyAlone(t.Context(), tx, registry, raw)
			_ = tx.Rollback(t.Context())
			finish()
			if applyErr == nil || !isDeadlock(applyErr) {
				t.Fatalf("ApplyAlone on real deadlock = %+v, %v; want propagated SQLSTATE 40P01", res, applyErr)
			}
			if res.Parked != "" {
				t.Errorf("ApplyAlone parked deadlocked message as %q, want unparked", res.Parked)
			}
			if row, held := readParked(t, pool, applyEpoch, 11); held {
				t.Errorf("deadlocked ApplyAlone left parked row %+v, want none", row)
			}
			var rows, claims int
			if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
				"delivery-deadlock-alone").Scan(&rows, &claims); err != nil {
				t.Fatal(err)
			}
			if rows != 0 || claims != 0 {
				t.Fatalf("deadlocked ApplyAlone left %d rows and %d claims, want 0 and 0", rows, claims)
			}

			tx2, err := victim.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx2.Rollback(t.Context()) }()
			res2, err := ApplyAlone(t.Context(), tx2, registry, raw)
			if err != nil || res2.Parked != "" {
				t.Fatalf("retry ApplyAlone after deadlock = %+v, %v; want applied", res2, err)
			}
			if err := tx2.Commit(t.Context()); err != nil {
				t.Fatalf("commit retry ApplyAlone: %v", err)
			}
			if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
				"delivery-deadlock-alone").Scan(&rows, &claims); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || claims != 1 {
				t.Errorf("retry ApplyAlone stored %d rows and %d claims, want 1 and 1", rows, claims)
			}
		})
	}

	t.Run("effect-claim deadlock in ApplyAlone", func(t *testing.T) {
		t.Parallel()
		pool := storetest.Open(t).Pool
		fakeRowsTable(t, pool)
		victim := storetest.Traced(t, pool, nil, map[string]string{"deadlock_timeout": "100ms"})
		const delivery = "delivery-claim-deadlock-alone"
		raw := deliveryRaw(t, fakeKind, applyEpoch, 12, delivery, `{}`)
		contend := true
		finish := func() {}
		registry := NewRegistry(
			Handler{
				Kind: fakeKind, Effect: "ci_fake_claim_first", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
					if _, err := tx.Exec(ctx, `insert into ci_fake_rows (object, stream_epoch, stream_seq, last_message_at) values ($1, $2, $3, $4)`,
						"run-12", msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt); err != nil {
						return Applied{}, err
					}
					if !contend {
						return Applied{Changed: true}, nil
					}
					contend = false
					var txPID uint32
					if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&txPID); err != nil {
						t.Fatalf("read victim backend pid: %v", err)
					}
					contender := storetest.Traced(t, pool, nil, map[string]string{"deadlock_timeout": "1h"})
					otherTx, err := contender.Begin(testwait.Context(t))
					if err != nil {
						t.Fatalf("begin contending transaction: %v", err)
					}
					var otherPID uint32
					if err := otherTx.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&otherPID); err != nil {
						_ = otherTx.Rollback(context.Background())
						t.Fatalf("read contender pid: %v", err)
					}
					if _, err := otherTx.Exec(testwait.Context(t), `insert into applied_deliveries (delivery_id, effect) values ($1, $2) on conflict do nothing`,
						delivery, "ci_fake_claim_second"); err != nil {
						_ = otherTx.Rollback(context.Background())
						t.Fatalf("contender claim second effect: %v", err)
					}
					waited := make(chan error, 1)
					go func() {
						_, err := otherTx.Exec(testwait.Context(t), `insert into applied_deliveries (delivery_id, effect) values ($1, $2) on conflict do nothing`,
							delivery, "ci_fake_claim_first")
						waited <- err
					}()
					if err, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, txPID, otherPID, waited); ended {
						_ = otherTx.Rollback(context.Background())
						t.Fatalf("contender did not queue behind first claim (%v)", err)
					}
					finish = func() {
						defer func() { _ = otherTx.Rollback(context.Background()) }()
						if err := testwait.Receive(t, "contender to unblock after claim deadlock", waited); err != nil {
							t.Fatalf("contender was ended in victim's place: %v", err)
						}
					}
					return Applied{Changed: true}, nil
				},
			},
			Handler{
				Kind: fakeKind, Effect: "ci_fake_claim_second", Version: 1,
				Apply: func(context.Context, pgx.Tx, Message) (Applied, error) {
					return Applied{}, nil
				},
			},
		)

		tx, err := victim.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		res, applyErr := ApplyAlone(t.Context(), tx, registry, raw)
		_ = tx.Rollback(t.Context())
		finish()
		if applyErr == nil || !isDeadlock(applyErr) {
			t.Fatalf("ApplyAlone on ClaimEffect deadlock = %+v, %v; want propagated SQLSTATE 40P01", res, applyErr)
		}
		var rows, claims int
		if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
			delivery).Scan(&rows, &claims); err != nil {
			t.Fatal(err)
		}
		if rows != 0 || claims != 0 {
			t.Fatalf("claim-deadlocked ApplyAlone left %d rows and %d claims, want 0 and 0", rows, claims)
		}
		if row, held := readParked(t, pool, applyEpoch, 12); held {
			t.Errorf("claim-deadlocked ApplyAlone left parked row %+v, want none", row)
		}

		tx2, err := victim.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx2.Rollback(t.Context()) }()
		if res2, err := ApplyAlone(t.Context(), tx2, registry, raw); err != nil || res2.Parked != "" {
			t.Fatalf("retry ApplyAlone after claim deadlock = %+v, %v; want applied", res2, err)
		}
		if err := tx2.Commit(t.Context()); err != nil {
			t.Fatalf("commit retry ApplyAlone: %v", err)
		}
		if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
			delivery).Scan(&rows, &claims); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || claims != 2 {
			t.Errorf("retry ApplyAlone stored %d rows and %d claims, want 1 and 2", rows, claims)
		}
	})

	t.Run("non-deadlock classifications keep existing park and retry behavior", func(t *testing.T) {
		t.Parallel()
		pool := storetest.Open(t).Pool
		deadlockRowsTable(t, pool)
		for i, tc := range []struct {
			name        string
			alone       bool
			apply       func(context.Context, pgx.Tx) error
			wantParked  string
			wantOutcome Outcome
		}{
			{
				name: "ApplyAlone statement timeout still parks poison", alone: true, wantParked: ParkedPoison,
				apply: func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '1', true)`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `select pg_sleep(1)`)
					return err
				},
			},
			{
				name: "ApplyBatch SQLSTATE 22P02 still parks poison", wantParked: ParkedPoison,
				apply: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `select 'not-an-int'::integer`)
					return err
				},
			},
			{
				name: "ApplyBatch SQLSTATE 23505 still parks poison", wantParked: ParkedPoison,
				apply: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into ci_deadlock_rows (id) values ('a')`)
					return err
				},
			},
			{
				name: "ApplyAlone ErrPoison still parks poison", alone: true, wantParked: ParkedPoison,
				apply: func(context.Context, pgx.Tx) error {
					return fmt.Errorf("%w: permanent failure", ErrPoison)
				},
			},
			{
				name: "ApplyAlone RetryLater still hands back later", alone: true, wantOutcome: HandBackLater,
				apply: func(context.Context, pgx.Tx) error {
					return fmt.Errorf("%w: retry later", RetryLater)
				},
			},
		} {
			seq := uint64(30 + i)
			raw := deliveryRaw(t, fakeKind, applyEpoch, seq, fmt.Sprintf("delivery-control-%d", seq), `{}`)
			reg := NewRegistry(Handler{Kind: fakeKind, Effect: "ci_fake_control", Version: 1, Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
				return Applied{}, tc.apply(ctx, tx)
			}})
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var res Result
			if tc.alone {
				res, err = ApplyAlone(t.Context(), tx, reg, raw)
			} else {
				var results []Result
				results, err = ApplyBatch(t.Context(), tx, reg, []Raw{raw})
				if len(results) == 1 {
					res = results[0]
				}
			}
			if err != nil {
				_ = tx.Rollback(t.Context())
				t.Fatalf("%s: returned error %v, want handled outcome", tc.name, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("%s: commit: %v", tc.name, err)
			}
			if res.Parked != tc.wantParked || res.Outcome != tc.wantOutcome {
				t.Errorf("%s = parked %q outcome %v, want parked %q outcome %v", tc.name, res.Parked, res.Outcome, tc.wantParked, tc.wantOutcome)
			}
		}
	})
}

func TestReplayerBatchRollsBackOnRealDeadlockAndAppliesOnceAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withPoison bool
		withDup    bool
	}{
		{name: "plain deadlock"},
		{name: "deadlock joined with ErrPoison", withPoison: true},
		{name: "deadlock joined after SQLSTATE 23505", withDup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			fakeRowsTable(t, pool)
			deadlockRowsTable(t, pool)
			victim := storetest.Traced(t, pool, nil, map[string]string{"deadlock_timeout": "100ms"})
			const delivery = "delivery-parked-deadlock"
			applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 21, delivery, `{"object":"run-21"}`))

			failOnce := true
			finish := func() {}
			replayer := NewReplayer(NewRegistry(Handler{
				Kind: fakeKind, Effect: "ci_fake_replay", Version: 1,
				Apply: func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
					if _, err := tx.Exec(ctx, `insert into ci_fake_rows (object, stream_epoch, stream_seq, last_message_at) values ($1, $2, $3, $4)`,
						"run-21", msg.StreamEpoch, int64(msg.StreamSeq), msg.PublishedAt); err != nil {
						return Applied{}, err
					}
					if !failOnce {
						return Applied{Changed: true}, nil
					}
					failOnce = false
					var extra error
					if tc.withDup {
						extra = realUniqueViolation(t, tx, "a")
					}
					done, dlErr := realDeadlockInTx(t, pool, tx, "a", "b")
					finish = done
					switch {
					case tc.withPoison:
						return Applied{}, errors.Join(fmt.Errorf("%w: alongside deadlock", ErrPoison), dlErr)
					case extra != nil:
						return Applied{}, errors.Join(extra, dlErr)
					default:
						return Applied{}, dlErr
					}
				},
			}), nil)

			now := time.Now().Truncate(time.Microsecond)
			_, err := replayer.Batch(t.Context(), victim, now)
			finish()
			if err == nil || !isDeadlock(err) {
				t.Fatalf("Replayer.Batch on real deadlock = %v, want SQLSTATE 40P01", err)
			}
			row, held := readParked(t, pool, applyEpoch, 21)
			if !held || row.reason != ParkedNoHandler || row.attempts != 0 {
				t.Fatalf("after deadlocked replay parked row = %+v (held %t), want no_handler with 0 attempts", row, held)
			}
			var rows, claims int
			if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
				delivery).Scan(&rows, &claims); err != nil {
				t.Fatal(err)
			}
			if rows != 0 || claims != 0 {
				t.Fatalf("deadlocked replay left %d rows and %d claims, want 0 and 0", rows, claims)
			}

			outcome, err := replayer.Batch(t.Context(), pool, now)
			if err != nil || outcome.Rows != 1 || outcome.Applied[fakeKind] != 1 {
				t.Fatalf("second Replayer.Batch = %+v, %v; want 1 applied", outcome, err)
			}
			if _, held := readParked(t, pool, applyEpoch, 21); held {
				t.Errorf("parked row still present after successful replay")
			}
			if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_fake_rows), (select count(*) from applied_deliveries where delivery_id = $1)`,
				delivery).Scan(&rows, &claims); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || claims != 1 {
				t.Errorf("successful replay stored %d rows and %d claims, want 1 and 1", rows, claims)
			}
		})
	}
}
