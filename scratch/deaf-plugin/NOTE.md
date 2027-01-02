# A connection that outlives its NATS connection: kept, not built

INFRA-9352 builds log lines alone.
This branch keeps the shape and the plays for the day when a log shows a state that a fresh connection heals.

## What the plays showed

Run each from the root of a worktree with `bun scratch/deaf-plugin/<name>.ts`.

- `redial-hang.ts`, `close-after-pong.ts`: the library's redial loop went on through eight kinds of failed dial, over TCP and `ws://`, and came back once the server was good. `wss://` was not played.
- `starved.ts`: on a machine short of CPU each redial fails with `Authentication Timeout`. A fresh connection would fail in the same way.
- `clock-and-signals.ts`: when the wall clock steps back by N, the redials pause for N. Only this case is healed by a fresh connection.
- `packages/claude-envoy/tests/channel-nats-outage.test.ts` is red on its log alone. The waiting message arrives without any change once the server answers.

## The shape

One object in `packages/envoy-client` wraps the inner connection, and both hosts hold only that object.

- It offers `subscribe`, `publish`, `flush`, `status`, `closed`, `close`, `drain`, `isClosed`, and also `reconnect`, `stats` and `protocol.connected`. So `keepNatsCredential` and `followNatsCredential` run on it unchanged for its whole life.
- Each subscription copies the library's own message objects from the inner subscription into a queue that stays (`QueuedIteratorImpl` of `@nats-io/nats-core/internal`). An error of the inner subscription ends the queue with that error.
- 60 seconds after `disconnect` it awaits the close of the inner connection and the end of the copying, then waits 10 to 20 seconds, and only then dials. So the old connection is closed before the new one takes a message, and a hub that comes back is not dialed by every session at once.
- Before each dial: `broker.ready({ life, waitForReady: true })`, which keeps a token that lives. A dial that completes while another token is held (`needsReconnect()`) is closed and made again.
- Then it subscribes each open subject again and reports `reconnect`. The hosts act as after any redial.
- An error that no redial cures closes the whole object, so the hosts' path for a connection closed for good goes on.

## What is open

- A handshake in flight cannot be ended from outside. `abandonSignal` of our library patch is read only between two addresses, so a stop during a dial leaves the socket for up to 10 seconds. The patch has to end the handshake itself.
- The close at 60 seconds can cut off the one redial that was about to succeed.
- `brokerDialRefusals` in `connectNats` starts with waits of 2 to 4 seconds. The `delay` hook has to hold them at 10 to 20 seconds.
