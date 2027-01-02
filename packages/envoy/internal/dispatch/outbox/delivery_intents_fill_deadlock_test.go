package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reply is one that the build before release 1 stored. Its delete goes from the comment to the message, whose first
// keys lock the message's row while the fill of messages runs, and then to the attempt. The relay's claim holds
// the attempt, and the stamps of the rows that it writes lock the message's row for their keys.
func TestARelayRetriesItsClaimAfterADeleteWinsAFillStartDeadlock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	const session = "s-fill-deadlock"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	message := unfilledRelayReply(t, ctx, rig, session)
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	if intent.PostKind != model.IntentPostMessage || intent.Attempt != 1 || intent.DedupeID != message+":steer" {
		t.Fatalf("the committed message intent is %+v, want attempt 1 under the message's steer key", intent)
	}
	if intent.ClaimedAt == nil || intent.FirstTriedAt != nil {
		t.Fatalf("the new intent lacks its committed claim or already has a first send: %+v", intent)
	}
	var attemptBefore string
	if err := rig.database.Pool.QueryRow(ctx, `
		select to_jsonb(d)::text from comment_deliveries d where comment_id = $1 and attempt = 1
	`, message).Scan(&attemptBefore); err != nil {
		t.Fatal(err)
	}

	claimGate := holdRelayRecoveryGate(t, ctx, rig.database, 1)
	deleteGate := holdRelayRecoveryGate(t, ctx, rig.database, 2)
	installRelayRecoveryGates(t, ctx, rig.database, message)

	type relayAnswer struct {
		outcome model.IntentOutcome
		err     error
	}
	firstAnswer := make(chan relayAnswer, 1)
	var completed atomic.Int32
	deps := rig.deps(t)
	// Relay-only is a deployed outbox mode; no event batch can provide a second retry path.
	deps.Publisher = nil
	deps.Intents = func(ctx context.Context, in model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		outcome, err := rig.relay(ctx, in, turn, fence)
		if attempts.KeyOf(in) == attempts.KeyOf(intent) && completed.Add(1) == 1 {
			firstAnswer <- relayAnswer{outcome: outcome, err: err}
		}
		return outcome, err
	}
	outbox := New(deps)
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	deleteDone := make(chan struct{})
	deleteStarted := false
	var deleted *httptest.ResponseRecorder
	t.Cleanup(func() {
		stopWorker()
		cancel()
		_ = claimGate.Rollback(context.Background())
		_ = deleteGate.Rollback(context.Background())
		testwait.ReceiveInCleanup(t, "the recovery outbox to stop", workerDone)
		if deleteStarted {
			testwait.ReceiveInCleanup(t, "the delete request to finish", deleteDone)
		}
	})
	go func() {
		defer close(workerDone)
		outbox.Run(workerCtx)
	}()

	workerPID := awaitRelayRecoveryBackend(t, ctx, rig.database, "relay-recovery-claim", storetest.ConnOf(claimGate).PgConn().PID(), nil)
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/messages/"+message, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	deleteStarted = true
	go func() {
		defer close(deleteDone)
		deleted = httptest.NewRecorder()
		rig.handler.ServeHTTP(deleted, request)
	}()
	deletePID := awaitRelayRecoveryBackend(t, ctx, rig.database, "relay-recovery-delete", workerPID, deleteDone)
	if err := claimGate.Commit(ctx); err != nil {
		t.Fatalf("release the real worker's claim update: %v", err)
	}
	first := testwait.Receive(t, "the actual worker's first relay result", firstAnswer)
	state := store.ReadSQLState(first.err)
	if !state.Is(pgerrcode.DeadlockDetected) || first.outcome.Settled {
		t.Fatalf("the actual worker returned %+v / %v, want an unsettled relay with SQLSTATE 40P01", first.outcome, first.err)
	}
	deadlock := state.PgError()
	for _, pid := range []uint32{workerPID, deletePID} {
		if !strings.Contains(deadlock.Detail, fmt.Sprintf("Process %d ", pid)) {
			t.Fatalf("the worker's deadlock does not name backend %d: %+v", pid, deadlock)
		}
	}
	if !strings.Contains(deadlock.Where, "_row_security_stamp()") || !strings.Contains(deadlock.Where, `relation "messages"`) {
		t.Fatalf("the worker's deadlock came from %q, want a row-security stamp of its claim that reads the message", deadlock.Where)
	}
	t.Logf("actual relay worker backend %d lost SQLSTATE %s to delete backend %d: %s; %s", workerPID, deadlock.Code, deletePID, deadlock.Detail, deadlock.Where)

	awaitRelayRecoveryBackend(t, ctx, rig.database, "relay-recovery-delete", storetest.ConnOf(deleteGate).PgConn().PID(), deleteDone)
	var attemptAfter string
	if err := rig.database.Pool.QueryRow(ctx, `
		select to_jsonb(d)::text from comment_deliveries d where comment_id = $1 and attempt = 1
	`, message).Scan(&attemptAfter); err != nil {
		t.Fatal(err)
	}
	if attemptAfter != attemptBefore {
		t.Fatalf("the aborted claim changed the committed attempt:\nbefore: %s\nafter:  %s", attemptBefore, attemptAfter)
	}
	var unchanged bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select d.state = 'pending' and d.claimed_at is not distinct from $2::timestamptz and d.first_tried_at is null
			and m.body = 'a reply that must not be sent' and m.deleted_at is null
			and not exists (select from events e where e.type = 'comment.delivery' and e.payload->>'comment_id' = m.id::text)
		from delivery_intents d join messages m on m.id = d.post_id where d.id = $1
	`, intent.ID, intent.ClaimedAt).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("the aborted claim or uncommitted delete exposed a partial write: unchanged=%t err=%v", unchanged, err)
	}
	if err := deleteGate.Commit(ctx); err != nil {
		t.Fatalf("release the delete's settlement: %v", err)
	}
	testwait.Receive(t, "the actual delete route's response", deleteDone)
	if deleted.Code != http.StatusOK {
		t.Fatalf("the delete returned %d: %s, want one successful request", deleted.Code, deleted.Body.String())
	}
	var response model.Message
	if err := json.Unmarshal(deleted.Body.Bytes(), &response); err != nil || response.ID != message || response.Body != "" || response.DeletedAt == nil {
		t.Fatalf("the delete response is not the deleted message: %s (%v)", deleted.Body.String(), err)
	}

	var settled model.DeliveryIntent
	testwait.Eventually(t, "the same intent to fail on the outbox's automatic retry", func() bool {
		rows, err := readDeliveryIntents(ctx, rig.database, `id = $1`, intent.ID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("read the same intent during recovery: rows=%d err=%v", len(rows), err)
		}
		settled = rows[0]
		return settled.State != model.IntentPending && completed.Load() >= 2
	})
	if settled.ID != intent.ID || settled.State != model.IntentFailed || settled.SettledAt == nil || settled.LastError == nil || *settled.LastError != contracts.DeletedPostDeliveryError || settled.FirstTriedAt != nil {
		t.Fatalf("the recovered intent is %+v, want the same intent failed for deletion without a send", settled)
	}
	attempt := commentAttempt(t, rig.database, message, "session:"+session, 1)
	if attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != contracts.DeletedPostDeliveryError || attempt.duplicate {
		t.Fatalf("the attempt is %+v, want failed for deletion and not duplicate", attempt)
	}
	var gone bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select c.body = '' and c.deleted_at is not null and m.body = '' and m.deleted_at is not null
		from comments c join messages m on m.id = c.id where c.id = $1
	`, message).Scan(&gone); err != nil || !gone {
		t.Fatalf("the stored message is not deleted: gone=%t err=%v", gone, err)
	}
	var receipts, failures, deletions, attempts, intents int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where payload->>'state' = 'failed'
			and payload->>'error' = $2 and payload->>'attempt' = '1'),
			(select count(*) from events where type = 'comment.deleted' and payload->>'id' = $1),
			(select count(*) from comment_deliveries where comment_id = $1::uuid),
			(select count(*) from delivery_intents where post_id = $1::uuid)
		from events where type = 'comment.delivery' and payload->>'comment_id' = $1
	`, message, contracts.DeletedPostDeliveryError).Scan(&receipts, &failures, &deletions, &attempts, &intents); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 || failures != 1 || deletions != 1 || attempts != 1 || intents != 1 {
		t.Fatalf("recovery left receipts=%d matching failures=%d deletions=%d attempts=%d intents=%d, want one of each", receipts, failures, deletions, attempts, intents)
	}
	stopWorker()
	testwait.Receive(t, "the recovered outbox to stop", workerDone)
	if sends := listener.allSends(); len(sends) != 0 {
		t.Fatalf("the listener received %v, want no Send for the deleted reply", sends)
	}
	if sends := sendsOnLane(listener.lanes.of(session)); len(sends) != 0 {
		t.Fatalf("the session received %v, want no delivered reply", sends)
	}
}

func unfilledRelayReply(t *testing.T, ctx context.Context, rig *relayRig, session string) string {
	t.Helper()
	var root string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'an old question') returning id::text
	`, relayIssue).Scan(&root); err != nil {
		t.Fatalf("write the question as the older build does: %v", err)
	}
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		columns := append(store.RowSecurityClasses.KeyColumns("messages"), "copied_project_keys", "copied_owner_required", "copied_parties")
		clear := make([]string, len(columns))
		for i, column := range columns {
			clear[i] = pgx.Identifier{column}.Sanitize() + " = null"
		}
		_, err := tx.Exec(ctx, "update messages set "+strings.Join(clear, ", ")+" where id = $1", root)
		return err
	}); err != nil {
		t.Fatalf("restore the question's pre-fill protection state: %v", err)
	}
	reply := rig.baseMessage(t, session, model.Message{
		IssueKey: new(relayIssue), Body: "a reply that must not be sent", InReplyTo: &root, RepliesToBlock: new("b1"),
	}, new("an old question"))
	if _, err := rig.database.Pool.Exec(ctx, `
		update messages set body = 'an old question, edited', edited_at = now() where id = $1
	`, root); err != nil {
		t.Fatalf("give the old question its first keys: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into key_fills (table_name, started_at) values ('messages', now())`); err != nil {
		t.Fatalf("begin the messages fill: %v", err)
	}
	var ready bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select parent.project_key = 'TT' and parent.target_project_keys is not null
			and child.project_key = 'TT' and child.target_project_keys is null
			and d.target_project_keys is null and d.state = 'pending' and d.claimed_at is not null
			and child.replies_to_quote = 'an old question'
			and exists (select from key_fills where table_name = 'messages' and started_at is not null)
			and not exists (select from key_fills where table_name = 'message_blocks' and started_at is not null)
		from messages parent join messages child on child.in_reply_to = parent.id
		join message_deliveries d on d.message_id = child.id and d.attempt = 1
		where parent.id = $1 and child.id = $2
	`, root, reply).Scan(&ready); err != nil || !ready {
		t.Fatalf("the fixture is not a quoted reply awaiting its first second-project keys during messages fill: ready=%t err=%v", ready, err)
	}
	return reply
}

func holdRelayRecoveryGate(t *testing.T, ctx context.Context, database *store.Store, gate int) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(1160019, $1::integer)`, gate); err != nil {
		t.Fatal(err)
	}
	return tx
}

func installRelayRecoveryGates(t *testing.T, ctx context.Context, database *store.Store, message string) {
	t.Helper()
	// The sequence survives a rollback, so only the first real claim waits at the gate.
	// Different detector timeouts choose the relay victim without a scheduler-timing assumption.
	for _, statement := range []string{
		`create sequence relay_recovery_claims`,
		`create function relay_recovery_claim_gate() returns trigger language plpgsql as $$ begin
			perform set_config('application_name', 'relay-recovery-claim', true);
			perform set_config('deadlock_timeout', '100ms', true);
			if nextval('relay_recovery_claims') = 1 then
				perform pg_advisory_xact_lock(1160019, 1);
			end if;
			return new;
		end $$`,
		fmt.Sprintf(`create trigger aa_relay_recovery_claim before update of claimed_at on comment_deliveries
			for each row when (new.comment_id = '%s'::uuid and old.state = 'pending' and new.state = 'pending')
			execute function relay_recovery_claim_gate()`, message),
		`create function relay_recovery_delete_detector() returns trigger language plpgsql as $$ begin
			perform set_config('application_name', 'relay-recovery-delete', true);
			perform set_config('deadlock_timeout', '1h', true);
			return new;
		end $$`,
		fmt.Sprintf(`create trigger aa_relay_recovery_delete before update of deleted_at on messages
			for each row when (new.id = '%s'::uuid and old.deleted_at is null and new.deleted_at is not null)
			execute function relay_recovery_delete_detector()`, message),
		`create function relay_recovery_delete_gate() returns trigger language plpgsql as $$ begin
			perform pg_advisory_xact_lock(1160019, 2);
			return new;
		end $$`,
		fmt.Sprintf(`create trigger aa_relay_recovery_settle before update of state on comment_deliveries
			for each row when (new.comment_id = '%s'::uuid and old.state = 'pending' and new.state = 'failed')
			execute function relay_recovery_delete_gate()`, message),
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the private database's recovery barriers: %v", err)
		}
	}
}

func awaitRelayRecoveryBackend(t *testing.T, ctx context.Context, database *store.Store, application string, blocker uint32, answered <-chan struct{}) uint32 {
	t.Helper()
	var pid uint32
	testwait.Eventually(t, application+" to wait behind its expected backend", func() bool {
		select {
		case <-answered:
			t.Fatalf("%s returned before it waited behind backend %d", application, blocker)
		default:
		}
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select pid from pg_stat_activity
				where datname = current_database() and application_name = $1
				and $2::integer = any(pg_blocking_pids(pid))), 0)
		`, application, blocker).Scan(&pid); err != nil {
			t.Fatalf("read %s waiting behind backend %d: %v", application, blocker, err)
		}
		return pid != 0
	})
	return pid
}
