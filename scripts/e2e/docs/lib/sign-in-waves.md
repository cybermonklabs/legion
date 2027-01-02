# lib/sign-in-waves helpers

The helpers serve [`sign-in-waves.sh`](../sign-in-waves.md).
They are not production source.

- `sign-in-waves-driver.go.txt` makes the sides, gives each session a real token, and signs in at the hub.

- `sign-in-waves-measure.go.txt` runs one wave and writes its line of the evidence, with what each process uses in each second.

- `sign-in-waves-stops.go.txt` stops the commits of the server and has the plans.

- `sign-in-waves-size.go.txt` has what `--copies`, `--processors`, `--pool-connections` and `--projects` ask for: the turns of the processes of a side, the size of a pool and how many connections the processes can open.

- `sign-in-waves-again.go.txt` has the wave `again`: what a session does until it is in, and the waits of the client.
  At the hub they are those of `brokerRedialWaitBounds` in `packages/envoy-client/src/nats-connection.ts`, and for a token those of `packages/cipher-client/src/token-client.ts`.
  When a session drops its token is `REFUSALS_BEFORE_DROP` in `packages/envoy-client/src/nats-credential.ts`.
  The configuration in the evidence names the waits.
  It also reads how long the processes went without a beat and without a look for ended rights.

- `sign-in-waves-loss.go.txt` has the person who loses a project in the wave `again`: their connections, the loss as Dispatch sends it (`lossnotes`), and when each connection was gone.

- `sign-in-waves-service.go.txt` has the service that signs in beside each wave.

- `sign-in-waves-judges.go.txt` has the judges of `--judge`: how they start, and what they decided in a wave.

- `sign-in-waves-postgres.sh` starts and stops the PostgreSQL server of `--commit-us`, and divides the processors between it and all else.

- `sync-floor.c` is the library that this server loads before its own.
  Its `fdatasync` makes the real call and then waits until the time is over that stands in the shared file `SYNC_FLOOR_FILE`, in nanoseconds.
  So a slow write waits no longer, and the driver can set the time while the server runs.
  PostgreSQL calls `fdatasync` for its log, and `fsync` for its data files.

- `sign-in-waves-disk.go.txt` measures how long a commit takes and sets that time.
  Before the sides are made, `wavesDiskSettles` holds the calculation to disks whose writes differ, and to a second connection that commits too.
  It also has the processor time of the server, which stands in the same pod as the driver.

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
  `wavesAgain` also lets the paths stand unused for two days, and leaves each session with a token that names no path.

- `wavesSide.withoutPaths` runs a function while no process can read a stored path.

- `wavesSide.front` is where the sessions ask for their tokens, and `renew` gives every session a new one.

- `wavesSide.again` says whether the side has waves `again`.

- `loginURL` is the side's login database, and `mainURL` the broker's.
  On the old path both are the same database.

- `wavesSide.endedRows` counts the ended pods and accounts in each table of the side, and `cutStates` reads from the logs whether its processes cut connections.

- `brokers[i].Log()` is the log of one process of the side.
  Each is also a file of the evidence, `<side>-process-<i>.log`.

## The overlay

The `.go.txt` files become a test overlay on `packages/envoy/cmd/cipherd` through `target-go.sh`, so they make no Go package of the checkout.
They use the test helpers of that package, so each of their top-level names begins with `waves`.
