package outbox

import "github.com/sjawhar/envoy/internal/dispatch/store"

// PoolSize bounds the pool the events outbox reads and records events through, and takes and
// renews its publisher hold on (duty.Hold). The outbox's scan is one goroutine that runs one
// statement at a time and closes each cursor before its next statement, and the hold's renewal
// runs beside it on a goroutine of its own, so two connections are every connection it can use: a
// renewal never waits behind a batch's statement, which may take up to the five seconds a batch's
// record is allowed, five times the hold's one second between renewals.
const PoolSize = 2

// PoolPurpose is the events outbox's own pool (Deps.Store), which it reads and records events
// through, reads the followers and authors a publish routes to, and holds its publisher hold on.
// Under load the API's requests queue for the shared pool's connections, and an outbox statement
// queued behind them holds back every event behind it, or lets the hold lapse; on a pool of its own
// it waits for none of them, and holds no connection a request could use. cmd/dispatch opens it
// beside the shared pool, serves it under the shared pool's decorators (store.WithSameDecorators),
// and closes it before the shared pool.
var PoolPurpose = store.Purpose{Name: "events outbox", Size: PoolSize}
