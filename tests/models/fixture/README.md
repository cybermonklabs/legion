# Lock fixture

Two clients can acquire an empty lock and release a lock they hold.
`mutex` checks that at most one client holds the lock at a time.
`bothEntered` observes that both clients can hold it in turn.
`lockTest` runs one acquire, release and acquire sequence.
`acquire-without-guard.patch` removes the check for an empty lock, which lets a second client acquire it while the first holds it.

The fixture does not model fairness, timeouts, crashes or a Go implementation.
It is a template for the pipeline, not a model of a production lock.
