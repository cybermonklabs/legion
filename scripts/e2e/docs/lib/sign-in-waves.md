# lib/sign-in-waves helpers

The helpers serve [`sign-in-waves.sh`](../sign-in-waves.md).
They are not production source.

- `sign-in-waves-driver.go.txt` makes the sides, gives each session a real token, and signs in at the hub.

- `sign-in-waves-measure.go.txt` runs one wave and writes its line of the evidence.

- `sign-in-waves-stops.go.txt` stops the commits of the server and has the plans.

- `sign-in-waves-judge.py` holds the evidence to the limits.
  Missing evidence fails.
  `sign_in_waves_judge_test.py` moves one value at a time over its limit.

## A new plan

A new plan is one more `case` of `wavesServer.run` in `sign-in-waves-stops.go.txt`.
The judge has no limits for it until they are written there.
These are its parts:

- `run` gets every side: `legacy`, `main`, `candidate` and those of `LEGION_WAVES_MORE`.
  Each has a build, a hub and databases of its own.
  A side whose name begins with `legacy` takes the old path alone.

- `wavesServer.commits(true)` stops the commits of the server, and `commits(false)` lets them go on.
  The first returns once a commit stands still, the second once none does.

- `wavesServer.longestCommit(from, to)` is the longest that a commit really stood still between two times.

- `wavesSide.signIn` signs in with one session of `sessions` and returns the connection or the error.
  `wavesTold` names the error's kind, and `reasons` counts the auth service's own.

- `wavesSide.prepare(t, wavesNew)` makes the side forget its sessions, and `wavesOver` ends their lists.

- `loginURL` is the side's login database, and `mainURL` the broker's.
  On the old path both are the same database.

- `wavesSide.endedRows` counts the ended pods and accounts in each table of the side, and `cutStates` reads from the logs whether its processes cut connections.

- `brokers[i].Log()` is the log of one process of the side.
  Each is also a file of the evidence, `<side>-process-<i>.log`.

## The overlay

The `.go.txt` files become a test overlay on `packages/envoy/cmd/cipherd` through `target-go.sh`, so they make no Go package of the checkout.
They use the test helpers of that package, so each of their top-level names begins with `waves`.
