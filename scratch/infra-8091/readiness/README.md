# Readiness pair kit (#13519, fix 1) — scratch, not for merge

`readiness-pair.sh` builds and runs the forced case of fix 1: the head arm (the pinned head with `packages/envoy/internal/testnats/forced_order_readiness_test.go` added) and revert arm R1 (the head arm with `r1.patch`, which takes fix 1 out of `Cluster.serving`). The script's header gives the usage, the pinned commits and trees, and the rule for the 2.10.29 run.

## Why R1 passed in run 20261225T054956Z-91ec86f042bf-70c2 (frc9, at 577da3c2)

In that round the forced state arose. Member n1 held its apply of `readiness.held`, every member holding stream READINESS named n1 leader with every copy current, and n1 stored through sequence 2 while its peer stored 3. Even so, neither `AwaitAgreedStreamLeader` nor `MoveAgreedStreamLeader` returned within the test's 3 s quiet window, so R1 passed where it must fail.

With fix 1 removed, both helpers return once the members agree. Before the first agreement read, though, each helper opens its own connection, and `Connect` waits in `AwaitJetStream` until `$JS.API.INFO` answers. The test had stopped two of the three members and started them again. It opened the window as soon as the stream's own group had elected n1 and the views agreed. Nothing in the test waited for the JetStream meta group to settle, or for every member's record of the others to come back online.

When the meta group or those records lagged behind the stream's election, R1's helpers spent the window waiting for JetStream to answer, or for a replica no longer marked offline, instead of returning on the agreement. The window then ended with no return, for a reason that has nothing to do with fix 1. The run's log does not show which of the two waits the helpers were in. This explanation comes from the helpers' code path and the restart sequence, and from the head arm and every earlier R1 run behaving as expected.

## What the new wait changes (frc10)

After the views first agree, the test calls `c.AwaitReady(t)`. It waits until the meta group is ready on every running member over settled routes, every member's records of the others are online with statistics, every member answers a JetStream request, and the reply routes are in place.

The test then waits again for the members to agree that the same member leads, and checks that the leader still stores the sequence it stored at the first agreement. Only then does it open the 3 s window.

At R1 the helpers' connections now answer at once, and their first agreement read holds, so they return within the window and the named `testwait.Quiet` assertion fails. At the head, the hold still keeps the leader from leading in its own state and from answering the message get, so the helpers still wait through the window.

The change is in the test file alone. The head arm's tree differs from the pinned head only by that file.
