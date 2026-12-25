# W0: the bus window's new contract, compiling everywhere, with today's behaviour

Read `/legion/scratch/tmp/infra9586/briefs/worker-rules.md` first; it binds you.

## Workspace

`/legion/scratch/tmp/infra9586-w0` (a jj workspace of the repository; module at `/legion/scratch/tmp/infra9586-w0/packages/envoy`). Paths below are relative to `packages/envoy`.

## Why this slice exists

Three other workers will build on your result in parallel: one gives the window's answers, stop and caps their new behaviour (`internal/bus`), one rewrites the outbox's settlement (`internal/dispatch/outbox`), one builds the reply path. They need the new `bus.Sender` contract, the fence plumbing and the extracted pin loop to exist and compile across the module first. Your slice changes the shape and keeps today's behaviour, except where this brief says otherwise. Read plan steps 2 and 3 (`plan-v34.md` lines 512-708) for the whole design you are preparing.

## Writable paths

- `internal/bus/async.go`, `internal/bus/window_batch.go`, `internal/bus/bustest/*.go`;
- every `internal/bus/*_test.go` that calls `PublishBatchAsync` or `BatchRefusals` (`grep -rln 'BatchRefusals(\|PublishBatchAsync(' --include=*.go internal/bus`), except `core_permission_test.go`, `connected_flag_test.go` and any `reply_path*` file;
- every `.go` file of `internal/dispatch/outbox` except `message_ids_test.go`, `message_ids_takeover_test.go`, `THROUGHPUT.md`;
- `natsgrant/dispatch_inbox_live_test.go`;
- each other file outside `internal/bus` that the compiler names because of this change (implementers of `bus.Sender` in `cmd/dispatch`, `cmd/listener`, `internal/dispatch/api`, `internal/dispatch/deliveryaudit`, `internal/dispatch/graphcensus`; find them with `grep -rn ') PublishStoredAsync(' --include=*.go .`).

Not yours: `internal/bus/nats.go`, `recovery.go`, `connect.go`, `conn_lives.go`, `core_permission_test.go`, `connected_flag_test.go`, anything named `reply_path*`, `cmd/dispatch/outbox_connection*.go`, every `.md`.

## The contract (exact; other workers code against these names)

In `internal/bus`:

```go
// ErrWindowStopped answers each send of a window that had no answer when the window stopped, and
// each send asked of it after: nothing of it is known to be stored, and nothing was sent after the stop.
var ErrWindowStopped = errors.New("bus: the window stopped before this send's answer")

// ErrReplyPathShut answers a send that the fence refused, with nothing sent. It wraps ErrUnavailable.
var ErrReplyPathShut = fmt.Errorf("%w: the reply path is not confirmed", ErrUnavailable)

// ErrBatchSubjectTooLong refuses an item whose subject fits a single publish's reply but not a batch's.
var ErrBatchSubjectTooLong = errors.New("bus: the subject leaves a batch message's reply no room")

type BatchSends struct {
	Answers []<-chan error      // one per item, given once
	Outcome <-chan BatchOutcome // the whole batch, once, for counting
}

type Sender interface {
	BatchRefusals(items []BatchItem) (refusals []error, window error)
	PublishBatchAsync(ctx context.Context, items []BatchItem) BatchSends
	PublishAsync(item contracts.Envelope) <-chan error
	PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error
	Request(subject string, item contracts.Envelope, opts RequestOptions) <-chan error
	Probe(timeout time.Duration) error
	// Stop ends the window: from its call, every answer not yet given is ErrWindowStopped, every
	// later publish, request and batch is refused, and it returns once each fast batch the window
	// started has ended. Probe still answers as the connection does.
	Stop()
}

// pinnedLife is the client's connection pinned to one of its lives, as a window pins it.
type pinnedLife struct {
	conn *nats.Conn
	js   nats.JetStreamContext
	life <-chan struct{}
}

// pinLife is the loop that pinFirst runs today, moved out unchanged: it waits within ctx for the
// client's connection (ensureConnWithContext, redialing a closed one), reads lifeOf(conn).current,
// skips a connection not yet connected, settles the life and pins it with pinIf, looping until a
// pin holds. afterConnected and countRead, when non-nil, run where window.afterConnected and
// window.pinCountRead run today. pinFirst calls it inside its Bounded wrapper and keeps its own
// ErrUnavailable wrapping and its connectionWaitEntered hook.
func (c *Client) pinLife(ctx context.Context, afterConnected, countRead func()) (pinnedLife, error)

// fencedWindowUntil is WindowUntil with a fence (window.fence): window.send, window.request and
// publishBatch ask it immediately before the write, after the pin and the window's own checks; a
// fence that answers false refuses the send with ErrReplyPathShut and nothing sent. Probe asks
// nothing. WindowUntil leaves the fence nil, and a nil fence asks nothing.
func (c *Client) fencedWindowUntil(deadline func() time.Time, fence func() bool) Sender
```

In `internal/bus/bustest`:

```go
// FanOutBatch gives each of n items its answer from one batch outcome, for the test senders: it
// reads the outcome once, answers nil for each item below the outcome's Stored and the outcome's
// Err (or ErrBatchStopped where Err is nil) for the rest, and passes the outcome on in Outcome.
func FanOutBatch(n int, outcome <-chan bus.BatchOutcome) bus.BatchSends
```

`bustest.NoBatches` gains `Stop()` that does nothing (it is a test sender with no batch), its `BatchRefusals` returns `(nil-or-per-item refusals, nil)` as today's per-item answer, and its `PublishBatchAsync` returns a `BatchSends` through `FanOutBatch`.

## The window in this slice

- `BatchRefusals`: a deadline passed or a failed pin is answered once as the second result, with a nil slice; otherwise the per-item refusals as today and a nil second result.
- `PublishBatchAsync` returns `BatchSends` whose `Outcome` carries today's outcome and whose `Answers` are derived from it as `FanOutBatch` derives them (an unexported helper in `internal/bus`; `bustest` may call an exported one only if you need it, but prefer keeping `FanOutBatch`'s logic in `bustest` and a private copy in `bus`).
- `Stop()` on the window: in this slice it refuses every later `PublishAsync`, `PublishStoredAsync`, `Request` and `PublishBatchAsync` with `ErrWindowStopped` (answered at once, nothing sent), leaves `Probe` working, and returns. The answer book that turns pending answers into `ErrWindowStopped` and the wait for running batches are the next worker's; do not build them.
- The fence as the contract says. A fenced send's refusal comes after the deadline check, its own refusals and the pin, immediately before `sendJetStream`'s write, `request`'s publish and the batch's first hand-off.

## The outbox in this slice

Adapt `internal/dispatch/outbox` to the contract with today's behaviour:

- `lane_batch.go`: a non-nil second result of `BatchRefusals` is treated as today's "every item refused with that error"; `PublishBatchAsync(...).Outcome` is what today's code reads; `countWindow` and `noteBatches` read `BatchSends.Outcome`.
- Do not call `Stop()` from `sendChains` yet, and do not change any settlement.
- The test senders: those that build answers from scratch (`publishOnly` in `publisher_test.go:44`, `heldWindow` in `window_test.go:126`, `laneStateSender` in `lane_batch_state_test.go`, `outstandingWindow` in `throughput_test.go:409-416`) use `bustest.FanOutBatch`; `outstandingWindow` gets `Stop` from the `bus.Sender` it embeds.
- The four relays of a real window's batch, `passingWindow` (`core_denied_test.go:427`), `countingSender` (`lease_test.go:266`), `reportedTopicWindow` (`role_test.go:1045`) and `laneRecordingSender` (`lane_window_test.go:103-125`), pass the window's `Answers` through and do not rebuild them with `FanOutBatch`. A relay that acts on the outcome forwards each answer only after it has acted: `laneRecordingSender` forwards a batch's answers only once it has recorded that batch's outcome (`answered`, `batchActive--`, `accepted`), and holds the first batch's answers also until `firstGate` opens or `ctx` ends, as it holds the outcome today; `passingWindow` sets `passed` before it forwards. Plan step 3 (`plan-v34.md` line 643) describes these; follow it.

## Acceptance

- `go vet` (no tag, and each tag of each package's `# gazelle:build_tags`) passes for `./internal/bus/ ./internal/bus/bustest/ ./internal/dispatch/outbox/ ./natsgrant/ ./cmd/listener/ ./cmd/dispatch/ ./internal/dispatch/api/ ./internal/dispatch/deliveryaudit/ ./internal/dispatch/graphcensus/` and every other package the compiler names, one at a time under the lock.
- Behaviour unchanged: run under the lock `go test -count=1 ./internal/bus/` once (the whole package is allowed for you), and in `internal/dispatch/outbox` by name with Postgres as the rules say: `TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives`, `TestAStoppedPassDrainsItsLaneBatchBeforeReturning`, `TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner`, and every test of `lane_window_test.go` (`grep -o '^func Test[A-Za-z0-9_]*' internal/dispatch/outbox/lane_window_test.go`). Report each result; a failure that exists unchanged at `ef808e8f` too is reported as such, with its line.
- A short test of the fence and of `pinLife` is the next worker's; you add none.
- `gofmt -l` clean.
