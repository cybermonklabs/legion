# Lock fixture

Two clients can acquire an empty lock and release a lock they hold.
`mutex` checks that at most one client holds the lock at a time.
`bothEntered` observes that both clients can hold it in turn.
`mutexProved` is `mutex` again, which the inductive stage proves in every reachable state: `mutexInductive` holds initially, every step keeps it, and it implies `mutexProved`; `TypeOK` gives each variable the finite range the check needs.
`lockTest` runs one acquire, release and acquire sequence.
`acquire-without-guard.patch` removes the check for an empty lock, which lets a second client acquire it while the first holds it.
`acquire-without-guard-proved` plants the same patch against `mutexProved`.

`lockAgrees` replays four Quint traces at seed `0x51a7` against the [Go lock](../../../packages/envoy/modelreplay/fixturelock/).
The Go test compares holders after every state and checks that Go also refuses the actions disabled in that state.
Install the pinned Quint tools as described in [Tools](../README.md#tools).
Run `go -C packages/envoy test -count=1 -v ./modelreplay/fixturelock` from the repository root.

The fixture does not model fairness, timeouts or crashes.
It is a template for the pipeline, not a model of a production lock.
