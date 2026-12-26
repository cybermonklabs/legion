package outbox

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RelayPoolSize bounds the pool the delivery relay works through: the reads of a relay
// (api.Background.RelayIntent), its claim transactions, its settle, the outbox's fence inside
// that settle, and the intent pass and claim renewal that drive it (Deps.IntentStore). Four, the
// lanes the intent pass relays at once (intentPassWorkers, which is concurrentBatches). A lane
// relays up to four of its intents side by side (chainRelayWindow), so a pass can have up to
// sixteen relays in flight on these four connections, and a burst to one session, which is one
// lane, can take all four. Each relay holds a connection only for one statement or one short
// transaction at a time, so the relays in flight take turns on them; a relay that finds all four
// held - one of the pass's, or one an event's own batch sends - waits for a connection of this
// pool, never for a request's.
//
// It is the case the outbox's own pool and the event horizon's already answer. Under load the
// API's requests queue for the shared pool's connections, and every statement of a relay queued
// behind them holds back the post it is sending: a burst of 40 direct messages to one session grew
// the shared pool from about 12 connections to 41, each built on demand and one at a time, and the
// relay's first send began 1.8 s after the burst committed, so 39 of the 40 creates waited out the
// second their request gives the relay and answered pending. On a pool of its own the relay waits
// for none of those connections and holds none a request could use, and that same burst sent at
// once.
const RelayPoolSize = intentPassWorkers

// RelayPurpose is the delivery relay's own pool (RelayPoolSize), which cmd/dispatch opens beside
// the shared pool before it builds the outbox and serves through the shared pool's relay route
// (NewRelayRoute). It keeps every connection open (store.Purpose.KeepOpen), because a pool that builds
// a connection on demand makes the first relay of a burst wait for that build - the 50 ms of a
// dial, and far longer where the burst is itself what the dials queue behind. Its connections name
// themselves dispatch-relay in pg_stat_activity, as the room, health and compaction pools'
// connections do, so a reader of the database's sessions tells a relay's statement from a
// request's. A test process's connection budget keeps it at one connection at least: a relay holds
// one connection at a time, for one statement or one short transaction, so the relays in flight
// take turns on one (store.Purpose.MinSize).
var RelayPurpose = store.Purpose{Name: "delivery relay", Size: RelayPoolSize, MinSize: 1, ApplicationName: "dispatch-relay", KeepOpen: true}

type relayMark struct{}

// OnRelayPool marks ctx so that every call a pool under the relay route (NewRelayRoute) makes under it
// runs on the delivery relay's pool rather than on the pool's own: a read, a connection it hands
// out (Acquire, AcquireFunc), a copy, a batch, and a transaction that Begin or BeginTx opens with
// every statement of that transaction. The intent pass, the renewal of the claims it holds and
// each relay it runs mark their contexts (intentPasses, keepIntentClaimsRenewed, relayWithTurn), so
// a statement of a relay runs there wherever it is written.
//
// The mark changes which pool a call takes its connection from and nothing else: the
// nested-acquire guard and the hold marks are the same under it, since a relay still holds one
// connection at a time (poolguard.ErrNestedAcquire). A pool under no route, or under one that
// serves no relay pool yet, ignores the mark and runs the call on its own pool, as this package's
// tests and a process before its boot opens the relay's pool run it.
func OnRelayPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayMark{}, true)
}

func onRelayPool(ctx context.Context) bool {
	marked, _ := ctx.Value(relayMark{}).(bool)
	return marked
}

// NewRelayRoute is the shared pool's route to the delivery relay's pool (store.Route): each call made
// under the relay mark (OnRelayPool) goes to the relay's pool once cmd/dispatch serves one
// (store.Route.Serve), and every other call to the shared pool. cmd/dispatch gives it to the shared
// pool before any other decorator, so a pool opened beside it under its decorators takes it too, and
// a relay's statement runs on the relay's pool whichever of them it is written against.
func NewRelayRoute() *store.Route {
	return store.NewRoute(onRelayPool)
}
