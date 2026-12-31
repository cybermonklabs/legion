package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func laterSettled(t *testing.T, db *store.Store, intents map[string]model.DeliveryIntent) func() (string, bool) {
	return func() (string, bool) {
		var reading []string
		settled := true
		for _, name := range slices.Sorted(maps.Keys(intents)) {
			now := intentByID(t, db, intents[name].ID)
			reading = append(reading, name+": "+now.State)
			settled = settled && now.State != model.IntentPending
		}
		return strings.Join(reading, "; "), settled
	}
}

type laterOutbox struct {
	outbox     *Outbox
	timers     *clocktest.Fake
	statements *storetest.StatementArgsRecorder
	atRest     func(what string)
}

func (o laterOutbox) passesSince(mark int) (ended bool, passes int) {
	all := o.statements.Matching()
	for index := mark; index < len(all); index++ {
		switch {
		case !slices.ContainsFunc(laterPassRead, func(fragment string) bool { return !strings.Contains(all[index].SQL, fragment) }):
			passes++
		case passes > 0 && strings.Contains(all[index].SQL, laterNextPassRead):
			ended = true
		}
	}
	return ended, passes
}

func (o laterOutbox) awaitPassEnd(t *testing.T, mark int, what string) bool {
	t.Helper()
	var ended bool
	passes := testwait.Until(t, what+" to end", func() (int, bool) {
		var passes int
		ended, passes = o.passesSince(mark)
		return passes, ended || passes >= laterPassChain
	})
	if !ended {
		t.Errorf("%s: the intent pass ran %d passes and read when it is next due after none", what, passes)
	}
	return ended
}

func (o laterOutbox) awaitPass(t *testing.T, what string) bool {
	t.Helper()
	mark := len(o.statements.Matching())
	o.outbox.signalIntents()
	o.outbox.signal()
	return o.awaitPassEnd(t, mark, what)
}

func (o laterOutbox) await(t *testing.T, what string, done func() (string, bool)) bool {
	t.Helper()
	for round := 1; ; round++ {
		reading, held := done()
		if held {
			return true
		}
		if round > laterRounds {
			t.Errorf("%s: not so after %d rounds of the outbox, each run until its intent pass and its holder came to rest: %s",
				what, laterRounds, reading)
			return false
		}
		fireArmed(o.timers)
		if !o.awaitPass(t, fmt.Sprintf("round %d's intent pass, for %s,", round, what)) {
			return false
		}
		o.atRest(fmt.Sprintf("round %d's holder to rest, for %s", round, what))
	}
}

type laterRelay struct {
	pass      int
	pastBound bool
	sends     int
	settled   bool
}

type laterRelays struct {
	t          *testing.T
	listener   *standInListener
	statements *storetest.StatementArgsRecorder
	database   *store.Store
	parked     string

	mu          sync.Mutex
	relayHeld   string
	relayGate   chan struct{}
	renewalGate chan struct{}
	made        map[string][]laterRelay
	renewals    atomic.Int64
}

func (r *laterRelays) holdRelayOf(post string) (release func()) {
	gate := make(chan struct{})
	r.mu.Lock()
	r.relayHeld, r.relayGate = post, gate
	r.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (r *laterRelays) holdRenewal() (release func()) {
	gate := make(chan struct{})
	r.mu.Lock()
	r.renewalGate = gate
	r.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (r *laterRelays) relayGateOf(post string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if post != r.relayHeld {
		return nil
	}
	return r.relayGate
}

func (r *laterRelays) renewalGateNow() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.renewalGate
}

func (r *laterRelays) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, laterRenewalMark) {
		return ctx
	}
	r.renewals.Add(1)
	if gate := r.renewalGateNow(); gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (r *laterRelays) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *laterRelays) wrap(relay model.RelayFunc) model.RelayFunc {
	return func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		if gate := r.relayGateOf(intent.PostID); gate != nil && intent.PostKind != model.IntentPostComment {
			select {
			case <-gate:
			case <-ctx.Done():
				return model.IntentOutcome{}, ctx.Err()
			}
		}
		made := laterRelay{pass: len(r.statements.Matching(laterPassRead...)), pastBound: intent.GivesUp()}
		sendsBefore := len(r.listener.sendsUnder(intent.DedupeID))
		outcome, err := relay(ctx, intent, turn, fence)
		made.sends, made.settled = len(r.listener.sendsUnder(intent.DedupeID))-sendsBefore, err == nil && outcome.Settled
		if err == nil && outcome.Retry && intent.PostID == r.parked {
			if _, parkErr := r.database.Pool.Exec(context.Background(), `
				update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1 and state = 'pending'
			`, intent.ID); parkErr != nil {
				r.t.Errorf("hold the next try of the intent %s an hour out: %v", intent.ID, parkErr)
			}
		}
		r.mu.Lock()
		r.made[intent.ID] = append(r.made[intent.ID], made)
		r.mu.Unlock()
		return outcome, err
	}
}

func (r *laterRelays) of(id string) []laterRelay {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.made[id])
}

func (r *laterRelays) passesOf(id string) []int {
	var passes []int
	for _, relay := range r.of(id) {
		passes = append(passes, relay.pass)
	}
	return passes
}

type laterRunning struct {
	matches func(sql string, args []any) bool
	mu      sync.Mutex
	running map[uint32]int
}

func laterRunningStatement(fragment string) *laterRunning {
	return &laterRunning{
		matches: func(sql string, _ []any) bool { return strings.Contains(sql, fragment) },
		running: map[uint32]int{},
	}
}

func laterAskingOwnerLock(key string) *laterRunning {
	return &laterRunning{
		matches: func(sql string, args []any) bool {
			return sql == store.OwnerLockStatement && slices.ContainsFunc(args, func(arg any) bool {
				keys, ok := arg.([]string)
				return ok && slices.Contains(keys, key)
			})
		},
		running: map[uint32]int{},
	}
}

func (r *laterRunning) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.start(ctx, conn, r.matches(data.SQL, data.Args))
}

func (r *laterRunning) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.end(ctx)
}

func (r *laterRunning) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return r.start(ctx, conn, slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool {
		return r.matches(query.SQL, query.Arguments)
	}))
}

func (*laterRunning) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *laterRunning) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.end(ctx)
}

func (r *laterRunning) start(ctx context.Context, conn *pgx.Conn, matched bool) context.Context {
	if !matched {
		return ctx
	}
	pid := conn.PgConn().PID()
	r.mu.Lock()
	r.running[pid]++
	r.mu.Unlock()
	return context.WithValue(ctx, r, pid)
}

func (r *laterRunning) end(ctx context.Context) {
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
