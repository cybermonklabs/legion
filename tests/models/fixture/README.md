# Lock fixture

Two clients can acquire an empty lock and release a lock they hold.
`mutex` checks that at most one client holds the lock at a time.
`bothEntered` observes that both clients can hold it in turn.
`lockTest` runs one acquire, release and acquire sequence.
`acquire-without-guard.patch` removes the check for an empty lock, which lets a second client acquire it while the first holds it.

`lockAgrees` replays four Quint traces at seed `0x51a7` against the [Go lock](../../../packages/envoy/internal/modelreplay/fixturelock/).
The Go test compares holders after every state and checks that Go also refuses the actions disabled in that state.
Run this check with `python3 tests/models/models.py run fixture --depth ci --stage go-tests`.

The fixture does not model fairness, timeouts or crashes.
It is a template for the pipeline, not a model of a production lock.
