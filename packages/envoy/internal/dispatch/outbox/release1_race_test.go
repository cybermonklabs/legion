package outbox

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laterRaceRun struct {
	rig        *relayRig
	post       string
	read       model.DeliveryIntent
	relays     *laterRelays
	relayReads *laterRunning
	reads      []string
	before     map[string]string
	passEnded  chan struct{}
}

type laterRace func(ctx context.Context, t *testing.T, run *laterRaceRun) (verdict func())

func laterRelayAcrossTheRetry(t *testing.T, race laterRace) {
	t.Helper()
	ctx := testwait.Context(t)
	listener := newStandInListener(t, map[string]string{laterRaced: answersStored}, nil)
	relayReads := &laterRunning{text: laterRelayLockedRead, running: map[uint32]int{}}
	rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Store = tracedStore(t, input.Store, relayReads) })
	run := &laterRaceRun{
		rig: rig, post: seedLaterCommentRetryOfAMirror(t, rig.database, rig), relayReads: relayReads,
		reads: slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads), passEnded: make(chan struct{}),
	}
	for _, intent := range intentsOfPost(t, rig.database, run.post) {
		if intent.PostKind == model.IntentPostComment {
			run.read = intent
		}
	}
	if key := model.MessageIdempotencyKey(run.post, "aside"); run.read.DedupeID != key {
		t.Fatalf("the later release's comment intent of the mirrored attempt carries the key %q, want the message's own, %q",
			run.read.DedupeID, key)
	}
	commits := storetest.NewCommitBetweenReads(laterDueReadMark)
	deps := rig.deps(t)
	traced := tracedStore(t, rig.database, commits)
	deps.Store, deps.IntentStore = traced, traced
	run.relays = &laterRelays{
		t: t, listener: listener, statements: &storetest.StatementArgsRecorder{}, database: rig.database,
		made: map[string][]laterRelay{},
	}
	deps.Intents = run.relays.wrap(deps.Intents)
	var verdict func()
	commits.Arm(func() { verdict = race(ctx, t, run) })
	if _, failed, fenced, _ := holding(t, deps).relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Errorf("the relay pass failed (%t) or was fenced (%t)", failed, fenced)
	}
	close(run.passEnded)
	if !commits.Fired() {
		t.Fatalf("the relay pass ran no due read, so nothing committed between it and the relay")
	}
	verdict()
}

func (run *laterRaceRun) rows(t *testing.T) map[string]string {
	t.Helper()
	return storetest.LaterReleaseRows(t, run.rig.database, []string{run.post}, run.reads...)
}

func laterNoRace(_ context.Context, t *testing.T, run *laterRaceRun) func() {
	run.before = run.rows(t)
	return func() { laterSentOnce(t, run) }
}

func laterRetryCommits(_ context.Context, t *testing.T, run *laterRaceRun) func() {
	what := "the Retry of this build in aside of the message whose attempt 2 the later release opened"
	if attempt := createdAttempt(t, what, dispatchAs(t, run.rig.handler, http.MethodPost,
		"/api/v1/messages/"+run.post+"/deliveries", map[string]any{"delivery": "aside"})); attempt != 2 {
		t.Errorf("%s answered attempt %d, want 2: the pending attempt, its claim lapsed, resumed", what, attempt)
	}
	committed := slices.DeleteFunc(intentsOfPost(t, run.rig.database, run.post), func(intent model.DeliveryIntent) bool {
		return intent.PostKind != model.IntentPostMessage || intent.Attempt != 2
	})
	if len(committed) != 1 || committed[0].State != model.IntentPending {
		t.Errorf("%s committed the message intents %+v of attempt 2, want one, pending", what, committed)
	} else {
		target := "session:" + laterRaced
		claim := laterClaimAttempt(t, run.rig.database.Pool, "the Retry's claim, lapsed on the message side and as the "+
			"mirror copies it", run.post, 2, 2*model.DeliveryClaimLapse, target)
		laterExec(t, run.rig.database, "that claim on the Retry's message intent",
			`update delivery_intents set claimed_at = $2 where id = $1`, committed[0].ID, claim)
		requireLaterInStep(t, run.rig.database, "the attempt 2 the Retry took", run.post, target, 2, committed[0].ID)
	}
	run.before = run.rows(t)
	return func() { laterNeitherClaimedNorSent(t, run) }
}

func laterTakeQueuesTheRelay(ctx context.Context, t *testing.T, run *laterRaceRun) func() {
	var ended <-chan laterQueuedBehind
	run.before, ended = laterHoldATake(ctx, t, run)
	return func() {
		queued := testwait.Receive(t, "the take to commit once the relay's locked read queued behind it or the pass ended", ended)
		if !queued.relay {
			t.Errorf("the relay's locked read never queued behind the transaction that took the attempt, the "+
				"statements queued behind it being %q, want that read to wait for it", queued.others)
		}
		laterNeitherClaimedNorSent(t, run)
	}
}

func laterSentOnce(t *testing.T, run *laterRaceRun) {
	t.Helper()
	relayed, now, sends := run.relays.of(run.read.ID), intentByID(t, run.rig.database, run.read.ID), run.rig.listener.allSends()
	if len(relayed) != 1 || now.State != model.IntentSent || len(sends) != 1 || sends[0].key != run.read.DedupeID {
		t.Errorf("with no message intent naming its attempt the comment intent reads %+v (last error %v) after the "+
			"pass, relayed %+v, the stand-in taking %v, want it sent once by that pass, under its own key %s",
			now, now.LastError, relayed, sends, run.read.DedupeID)
	}
}

func laterNeitherClaimedNorSent(t *testing.T, run *laterRaceRun) {
	t.Helper()
	relayed, now := run.relays.of(run.read.ID), intentByID(t, run.rig.database, run.read.ID)
	if len(relayed) != 1 || relayed[0].sends > 0 || len(run.rig.listener.allSends()) > 0 {
		t.Errorf("the relay pass relayed the comment intent %+v, the stand-in taking %v, want it reached once and nothing sent",
			relayed, run.rig.listener.allSends())
	}
	if now.State != model.IntentPending || now.AttemptCount != run.read.AttemptCount || now.FirstTriedAt != nil ||
		now.NextAttemptAt != nil || now.LastError != nil ||
		now.ClaimedAt == nil || run.read.ClaimedAt == nil || !now.ClaimedAt.Equal(*run.read.ClaimedAt) {
		t.Errorf("the comment intent reads %+v after the relay reached it, want it as the due read handed it: pending, "+
			"untried, with no back-off and no error, under the claim %v", now, run.read.ClaimedAt)
	}
	if after := run.rows(t); !maps.Equal(after, run.before) {
		t.Errorf("the relay of the comment intent changed the post's rows:\n%s", storetest.LaterReleaseDiff(run.before, after))
	}
}

func laterHoldATake(ctx context.Context, t *testing.T, run *laterRaceRun) (map[string]string, <-chan laterQueuedBehind) {
	t.Helper()
	db := run.rig.database
	target := "session:" + laterRaced
	take, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the take of the mirrored attempt: %v", err)
	}
	watching := false
	defer func() {
		if !watching {
			_ = take.Rollback(context.Background())
		}
	}()
	claim := laterClaimAttempt(t, take, "the take of the mirrored attempt with a new claim on both sides", run.post, 2, 0, target)
	if _, err := take.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		values ('message', $1, $2, 2, 'issue:' || $3, $4, 'direct', 'aside', $5, $6)
	`, run.post, target, relayIssue, laterRaced, model.MessageIdempotencyKey(run.post, "aside"), claim); err != nil {
		t.Fatalf("commit this build's message intent over the attempt in the take: %v", err)
	}
	taken := map[string]string{}
	for _, read := range run.reads {
		var name, rows string
		if err := take.QueryRow(ctx, read, []string{run.post}).Scan(&name, &rows); err != nil {
			t.Fatalf("read the post's rows as the take leaves them: %v\n%s", err, read)
		}
		taken[name] = rows
	}
	watching = true
	ended := make(chan laterQueuedBehind, 1)
	go func() {
		var queued laterQueuedBehind
		holder := int64(take.Conn().PgConn().PID())
		if err := testwait.InHelper("laterHoldATake", "the relay's locked read to queue behind the take, or the relay pass "+
			"to end", func() bool {
			seen, err := queued.read(ctx, t, db, take, holder, run.relayReads)
			if err != nil {
				t.Errorf("read the backends queued behind the take: %v", err)
				return true
			}
			select {
			case <-run.passEnded:
				return true
			default:
				return seen
			}
		}); err != nil {
			t.Errorf("%v", err)
		}
		if err := take.Commit(ctx); err != nil {
			t.Errorf("commit the take of the mirrored attempt: %v", err)
		}
		ended <- queued
	}()
	return taken, ended
}

type laterQueuedBehind struct {
	relay  bool
	others []string
}

func (q *laterQueuedBehind) read(
	ctx context.Context, t *testing.T, db *store.Store, take pgx.Tx, holder int64, relayReads *laterRunning,
) (bool, error) {
	running := []int64{}
	for _, pid := range relayReads.backends() {
		queued, err := storetest.QueuedBehind(ctx, take, pid)
		if err != nil {
			return false, err
		}
		if queued && relayReads.runs(pid) {
			q.relay = true
			return true, nil
		}
		running = append(running, int64(pid))
	}
	rows, err := db.Pool.Query(ctx, `
		select query from pg_stat_activity
		where datname = current_database() and $1::bigint = any(pg_blocking_pids(pid)) and pid <> all($2::bigint[])
	`, holder, running)
	if err != nil {
		return false, err
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, statement := range statements {
		if !slices.Contains(q.others, statement) {
			t.Logf("a statement other than the relay's locked read queued behind the take: %s", statement)
			q.others = append(q.others, statement)
		}
	}
	return false, nil
}

type laterRunning struct {
	text    string
	mu      sync.Mutex
	running map[uint32]int
}

func (r *laterRunning) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, r.text) {
		return ctx
	}
	pid := conn.PgConn().PID()
	r.mu.Lock()
	r.running[pid]++
	r.mu.Unlock()
	return context.WithValue(ctx, r, pid)
}

func (r *laterRunning) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	pid, ok := ctx.Value(r).(uint32)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[pid]--; r.running[pid] <= 0 {
		delete(r.running, pid)
	}
}

func (r *laterRunning) backends() []uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Collect(maps.Keys(r.running))
}

func (r *laterRunning) runs(pid uint32) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[pid] > 0
}
