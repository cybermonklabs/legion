# W-Reply: the outbox's reply path as one type of `internal/bus` (plan step 2)

Read `/legion/scratch/tmp/infra9586/briefs/worker-rules.md` first; it binds you.

## Workspace

`/legion/scratch/tmp/infra9586-reply` (a jj workspace; module at `/legion/scratch/tmp/infra9586-reply/packages/envoy`). Paths below are relative to `packages/envoy`.

## Your slice

Plan step 2 of task w-reply, whole (`plan-v34.md` lines 512-640, from "#### 2. The reply path" to the line before "#### 3."), and these tests of the plan:

- step 1's `internal/bus/reply_path_state_test.go` (`TestTheReplyPathStateTable`, `TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing`, `TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife`), each row the plan lists, with each named mutant (29, 31, 34, 35, the flush-error mutant, the flush-before-callback mutant);
- step 1's `internal/bus/connected_flag_test.go` extension, with its two observer mutants (`installed` given `dialedUp` in place of the kept report; `began` forwarded before the installed check);
- step 6's `internal/bus/reply_path_live_test.go`: `TestTheFirstConfirmationSettlesBeforeDialReturns`, `TestAHandGrantNarrowerThanTheInboxIsRefusedOnTheProbe`, `TestARefusalIsRecognisedByItsSubject`, `TestARedialedConnectionUnderARefusingGrantReadsRefused` (with its redial mutant), `TestARegrantInTheSameLifeReconnectsBeforeTheFenceOpens` (mutant 34). These run on `testnats.StartGranted` (`internal/testnats/grant.go`), whose `Regrant` changes a running user's grant. `natsgrant` imports `bus`, so a test that renders `natsgrant.Dispatch` must be in package `bus_test`; choose the package each test needs.
- The return of this pull request's shared core-subscription changes to main `83ec432b`'s text, exactly as step 2's "Files:" paragraph and "The check that the listener runs main's code" say: `registerSubscription`'s core branches, `confirmCoreSend`, `CoreSubRefused`, `confirmCoreAfterConnect` and the confirmation added to `ResendRefusedCore` in `nats.go`; `recovery.go` to main's text; `TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt` deleted from `core_permission_test.go`. Read main's text with `git -C /legion/scratch/tmp/infra9586-reply show 83ec432bfbab45271b3ecc5d9cdc974c1f869f22:packages/envoy/internal/bus/nats.go` (and `recovery.go`, `core_permission_test.go`). The check: `git diff 83ec432bfbab45271b3ecc5d9cdc974c1f869f22 -- packages/envoy/internal/bus/recovery.go packages/envoy/internal/bus/core_permission_test.go` is empty, and over `nats.go`'s `registerSubscription`, `ResendRefusedCore`, `onAsyncError`, `subscribeCore`, `noteConnectionFlag` and `markConnected` it shows only the observer's calls. Some callers of the removed functions may be in `cmd/dispatch/outbox_connection.go`; that file is deleted by a later worker, so leave it uncompiling if it is the only one and say so in your report.

## Writable paths

`internal/bus/reply_path.go`, `internal/bus/reply_path_state_test.go`, `internal/bus/reply_path_live_test.go`, `internal/bus/nats.go` (only the core-subscription return, the observer field and its calls, the dial setting, `PermissionErrOnSubscribe` in `connectionSettings`, and `outboxInboxCheckEvery`'s new home if you put it there), `internal/bus/connect.go` (only if the observer's events need it), `internal/bus/recovery.go`, `internal/bus/core_permission_test.go`, `internal/bus/connected_flag_test.go`, and `internal/bus/zz_contract_tmp.go` (below). Nothing else: `async.go` and `window_batch.go` belong to another worker who is changing them now.

## What you build on that another worker is adding now

Another worker is adding these to `internal/bus/async.go` in its own workspace; you will not see them in yours. Code against these exact names, and to compile and test in your workspace put minimal working copies of them in `internal/bus/zz_contract_tmp.go`, which the integrator deletes when it merges the two workspaces. Keep that file to these two functions and the one type:

```go
// pinnedLife is the client's connection pinned to one of its lives, as a window pins it.
type pinnedLife struct {
	conn *nats.Conn
	js   nats.JetStreamContext
	life <-chan struct{}
}

// pinLife is pinFirst's loop moved out unchanged (async.go:229-256 at this head): within ctx, ensureConnWithContext,
// read the client's Conn and js under c.mu, lifeOf(conn).current, skip a conn not yet IsConnected, settle, pinIf
// with the connection's Reconnects count, loop until a pin holds. afterConnected and countRead run, when non-nil,
// where the window's hooks run today.
func (c *Client) pinLife(ctx context.Context, afterConnected, countRead func()) (pinnedLife, error)

// fencedWindowUntil is WindowUntil with a fence asked immediately before each send's write; a fence answering
// false refuses the send with ErrReplyPathShut, nothing sent. Probe asks nothing.
func (c *Client) fencedWindowUntil(deadline func() time.Time, fence func() bool) Sender
```

In the temp file, `fencedWindowUntil` may return `c.WindowUntil(deadline)` (no fence) and `ErrReplyPathShut` may be declared there too; your tests that need the fence's refusal of a window send are not yours (`window_fence_test.go` and the cmd/dispatch cases test it); assert the fence through `ReplyPath.Connected()` and `Status()` instead.

## Notes

- `ReplyPath.WindowUntil(deadline)` returns `c.fencedWindowUntil(deadline, rp.Connected)` on its client.
- `DialReplyPath`'s `observe` goes to the client's existing `ObserveAcknowledgedSends` (`internal/bus/acknowledged_sends.go`).
- `outboxInboxCheckEvery` (2 s, `cmd/dispatch/outbox_connection.go:21`) moves into `bus` as the loop's period; `coreSendAnswerWait` stays in `bus`.
- The lock order is `c.mu`, then `connFlagMu`, then the type's lock; no nats.go call under the type's lock; no blocking work on nats.go's callback queue.
- `cmd/dispatch` keeps compiling against `outboxConnection` until a later worker rewrites it; you need not keep it compiling (report it), but keep every other package compiling.

## Acceptance

- Each named test fails first (build or rows), then passes: `go test -count=1 -race -run '^(TestTheReplyPathStateTable|TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing|TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife)$' ./internal/bus/`, the connected-flag pair, and the five live cases by name.
- The return's small cases pass: `go test -count=1 -run 'Core' ./internal/bus/` and, from `packages/envoy`, `go test -count=1 -run 'RoleLane' ./cmd/listener/` (under the lock; report its time).
- Every mutant named above fails its case; report each failure line.
- `go vet` of `./internal/bus/` with no tag, `-tags natslive` and `-tags odatrace`; `gofmt -l` clean.
- Report the bus small case's wall time (the plan asks it for the handoff note).
