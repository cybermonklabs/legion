# Control 4343: rows-md 126's product bound, R1 control of #4343, form 2

## The pair

| | commit | how it is fetched |
| --- | --- | --- |
| BASE | `d85d81e626c1f2b5138c4444daa5ac2967651cbf`, the merge base of HEAD with the squash's parent | the commit (on `main`) |
| HEAD | `8691e2a386a38cf4c0963a776af43105a2e0ee94`, #4343's `headRefOid` | the commit. `git ls-remote origin refs/pull/4343/head` answers `2a1128682ae3cc8719d20349bcf245aba680035d`, which is not HEAD, so the manifest's ref is the commit itself |

Form 2's proof, read 2026-12-22:

- `gh pr view 4343 --repo cybermonklabs/legion --json state,headRefOid,mergeCommit,mergedAt` answers `"headRefOid":"8691e2a386a38cf4c0963a776af43105a2e0ee94"`, `"mergeCommit":{"oid":"109477b487175f38186e34dbacb20f092b23e169"}`, `"mergedAt":"2026-11-18T17:04:34Z"`, `"state":"MERGED"`.
- `git cat-file -p 109477b487` has one `parent` line, and `git merge-base --is-ancestor 109477b487 origin/main` holds.
- `git merge-base 8691e2a386 109477b487^` answers `d85d81e626c1f2b5138c4444daa5ac2967651cbf`, which is BASE.
- `git diff BASE HEAD | git patch-id --stable` equals `git diff 109477b487^ 109477b487 | git patch-id --stable`.

## The test

`TestARaisedBucketServesItsKeysAtOnce`, package `internal/bus` (`packages/envoy/internal/bus/kv_catchup_test.go`): lines 211-229 at BASE, 238-256 at HEAD, and 307-326 at today's `origin/main` `c9f4d5508c` (where it also calls `t.Parallel()`). The test is in all three trees, so the control speaks for code that is still there.

On a three-member cluster (`testnats.StartCluster(t, 3)`) a start creates the bucket `envoy_catchup_test` at one copy (`EnsureKeyValue`, `Replicas: 1`) and puts a key in it. A second start then ensures the bucket at three copies, which raises it. At BASE that raise runs `awaitReplicasCurrent` (`kv.go:301`), the start's wait for the raised copies, which gives up at `bucketAppliedDeadline` (`kv.go:91`: `bucketAppliedDeadline = RequestTimeout`, 10 s). At HEAD the same step (`kv_ensure.go:223`) waits until the copies are current, the caller's context ends, or the start's hang guard passes (`kv_ensure.go:125`, `start_wait.go:79`: `const startHangGuard = 36 * time.Second`). The test runs no fake of its own: the cluster, the create, the put, the raise and the read are all real.

## The recorded assertion

`kv_catchup_test.go:223: raise the bucket to three copies: raise KV_envoy_catchup_test: 3 copies were not current within 10s`

At BASE, `kv_catchup_test.go:223` is `t.Fatalf("raise the bucket to three copies: %v", err)`, and the error is the one `bucketAppliedDeadline`'s wait returns, `kv.go:369-370`:

```go
		if time.Since(start) >= bucketAppliedDeadline {
			return fmt.Errorf("raise %s: %d copies were not current within %s: %s", stream, replicas, bucketAppliedDeadline, behind)
```

The text stops before `behind`, the copies' own report (`n2 not current, lag 0, n3 not current, lag 0` in the base runs below), because which members it names depends on which member held the one copy. A run that fails anywhere else holds no such line and reads 2: the start's other steps name other errors (`raise KV_envoy_catchup_test: read the raised stream: ...`, `KV_envoy_catchup_test STREAM.INFO: ...`, `open the jetstream handle of KV bucket ...`), and the test's other lines (`create the one-copy bucket`, `put`, `get after the raise`) are other lines. At HEAD the wait has no 10 s give-up, and the text cannot appear.

## The forcing

Two overlay files, the same bytes at both trees:

- `packages/envoy/internal/testnats/forced4343.go`, which neither tree holds (`absent`).
- `packages/envoy/internal/testnats/cluster.go`, the tree's file with two changes in `StartClusterConfig`: `hold := forced4343For(t)` before the route relays are made (with a one-line comment above it), and each route relay serving `forced4343Routes(listener, hold)` instead of `listener`.

What it does: a cluster's members reach each other only through the route relays the test process owns (`StartClusterConfig`'s doc comment: "A member's routes, like its clients, go through a relay this process owns"). In `TestARaisedBucketServesItsKeysAtOnce` alone (`forced4343For` compares `t.Name()`; every other test gets `nil`, and its listeners are not wrapped), each connection a route relay accepts is read in both directions as nats-server's route parser reads it. A control line ends at its LF. A routed message's line (`RMSG`, `HMSG`, `LMSG`) is followed by as many bytes as its last field says and a CRLF. A routed message whose subject (the first or second argument) starts with `$NRG.AE.S-` is dropped with its payload: an append entry of a stream's Raft group (`raftAppendSubj = "$NRG.AE.%s"`, `server/raft.go:2686` at nats-server v2.15.1). The first such entry starts the hold, and the filter drops the entries for `forced4343Hold`, 20 s, from then on. After that it passes them all. Vote requests, the replies to entries (`$NRG.R.<id>`), the meta group's traffic, consumer groups' traffic and every other routed message pass unchanged. The filter is the one control 126's `forced126.go` uses, with the subject prefix and the test name changed.

Why it holds the start's wait: a one-copy stream has no Raft group (`createRaftGroup`, `server/jetstream_cluster.go:4004-4008`), so the create and the put send no stream-group traffic, and the hold starts only at the raise. The raise is answered at once by the member that held the one copy (`jetstream_cluster.go:6873`). That member starts the raised group as a group of itself (`jetstream_cluster.go:4059` and `:4091`, the old peers in `rg.Peers`), elects itself (`:4119-4120`), and then sends the two copies the raise added their entries over the routes. With those entries dropped, the two new copies receive nothing from the leader, and the stream reports them not current (`n2 not current, lag 0, n3 not current, lag 0`). After the hold the leader's next entries pass, and the copies catch up.

Why BASE fails at exactly the recorded line: the hold starts at the first entry, which the leader sends after the raise was answered, so after `awaitReplicasCurrent` began. In every base run, the wait's first-read line (`WARN envoy nats kv raised copies not current yet, waiting ... behind="the stream has no leader yet"`) comes before the guard line. The wait gives up 10 s after it began, at the first read past `bucketAppliedDeadline`, while at least 10 s of the hold remain. Nothing before the raise waits on a stream group, so no earlier line can fail first.

Why HEAD passes: HEAD's wait (`awaitStream`, `start_wait.go:163-195`) reads the stream every 25 ms until the copies are current, bounded by the 36 s hang guard counted from the start of that `EnsureKeyValue`. The hold ends 20 s after the first entry, and the copies are current soon after.

The guard line: `FORCED 4343`, printed alone by `fmt.Println` when the relays drop the first append entry of a stream group in this test's cluster, and never again in the process: only this test's cluster has a hold. Each dropped entry also prints a `forced 4343: dropped <subject>, <time> into the hold` line, and the end of the hold prints `forced 4343: the hold ended ...` once.

What differs between the two overlays: nothing. `cluster.go` has the same blob at both trees (`3600ea7214f4e3793eabad2b41a9f6181f560f48`, sha256 `0b2d2fbf…d617`), since #4343 does not change it, so both arms take the same copy. `forced4343.go` is the same file at both trees. #4343 changes only `nats.go` and `cmd/refillrig/seed.go` in `internal/testnats`, and the overlay touches neither, nor any other file #4343 changed. No overlay file holds the `uri := fmt.Sprintf("nats://%s:%s@%s", ...)` line of `testnats/nats.go`.

## The hold: 20 s

- Against BASE's 10 s: the hold starts at the first append entry, after BASE's wait began (the order of the lines above), and lasts 20 s. When BASE's wait gives up, 10 s after it began, the hold has run at most 10 s, so at least 10 s of it remain. `bucketAppliedDeadline` and the hold both count wall-clock time, so `-race` stretches neither of them. It slows the reads in between, and that only adds time BASE has already waited. For BASE to pass, one read would have to start before the deadline and come back after the hold, more than 10 s later. The legacy context's `MaxWait` of 10 s (`memberJetStream`, `kv_catchup_test.go:23`) ends such a read with an error first (`raise KV_envoy_catchup_test: read the raised stream: ...`), which reads 2, not 0. Each read is a `STREAM.INFO` that the stream's leader answers. The leader was up through BASE's whole wait, since it is the member that sends the entries the relays drop: in the base runs they were dropped up to 9.5 s into the hold.
- Against HEAD's 36 s guard: the guard counts from the start of the raising `EnsureKeyValue`. That call begins after the cluster start, the one-copy create and the put, so it lasts less than the whole test. The whole test took 21.34 s, 21.23 s and 21.32 s in the three head runs, so the raising call ended more than 14.6 s inside its 36 s guard. The hold ended 20.022 s, 20.03 s and 20.085 s after the first entry (each at the first entry past the 20 s). Everything else in the test took 1.2 s to 1.3 s: the cluster start, the create, the put, the raise, the catch-up after the hold, the get and the cleanup. `-race` slows that 1.3 s, not the hold. To reach the guard, that 1.3 s would have to grow to about 16 s.

## Departure from the stated forcing

INFRA-7852's architect stated the control in dispatch://INFRA-7852/comment/fa31a739-ae93-437a-bf7c-5c528fcbf790:

> A base can fail: at #4343's merge base, a start whose bucket's first leader election is held past 10 s fails at that wait. So the part owes form 2 for #4343, on a retained test that makes a start create a bucket on a three-node cluster. Under one forcing that holds the first leader election past 10 s, the base must fail 3 of 3 at the start's bucket wait, and the head must pass 3 of 3.

This control holds the raised copies' append entries, not a leader election. A held first election cannot fail BASE at `bucketAppliedDeadline` on nats-server v2.15.1 (BASE's `go.mod` line 35), for these reasons.

1. **A held create election fails BASE after the start, not at its bucket wait.** #4343's own head says so, `packages/envoy/internal/bus/kv_ensure.go:238-243` at `8691e2a3`:

   > A create of more than one copy can be answered before the bucket's stream has a leader:
   > the first send of it is answered at the stream's first leader election, but a send made
   > again while that election runs is an equal create, which the server answers at once
   > (measured with nats-server v2.15.1, the election held 11 s and 30 s: the second send of
   > a create through a 2 s wait answered, and the first write to the bucket then failed
   > "no response from stream").

   The trace `dev/trace/vote-create/` runs the stated forcing on `TestASecondStartOpensABucketAMemberHasNotAppliedYet`, whose first start creates a three-copy bucket. The forcing is control 126's filter: it drops the vote requests `$NRG.V.S-<group>` for 20 s. At BASE (`dev/trace/vote-create/base.log`) the relays dropped 46 vote requests of `$NRG.V.S-R3F-djuBL7Tb`, from 0 s to 9.868 s into the hold. The create's first send drew no answer (`WARN envoy nats stream request unanswered; sending it again request="KV_envoy_catchup_test create" sent=1 error="context deadline exceeded"`). The second send was answered, and the start opened its handle without its bucket wait running out: the log has no `bucket not applied yet` line, and the test passed in 10.55 s (forced-run exit 0). This test writes nothing after the create. None of the three-copy creates in BASE's `internal/bus` tests (the `Replicas: 3` lines of `kv_catchup_test.go`, `keeper_test.go` and `stream_replicas_test.go`) is followed right away by a write. So the trace shows only that the start returns with no leader, and the failing write rests on #4343's own measurement, quoted above.

2. **A raise has no routed first election to hold.** `awaitReplicasCurrent` is the one `bucketAppliedDeadline` wait that a slow stream fails, and INFRA-4317's spec names it, line 63 (`dispatch doc-read --issue INFRA-4317 --artifact spec`), verbatim:

   > - The product's 10 s wait for the copies of a raised bucket (`bus.awaitReplicasCurrent`, `bucketAppliedDeadline`). A late first election of a raised bucket also makes that wait fail. It is a different defect, with its own evidence in dispatch://INFRA-3904.

   But on nats-server v2.15.1, the raised group's first election happens inside one member. The raise keeps the group's old peers and puts the new ones in `Desired` (`server/jetstream_cluster.go:11444-11448`: "This is scale up from being a singleton, set preferred to that singleton." … `rg = osa.Group.withDesired(rg)`; `withDesired`, `:320-337`, sets `ng.Name = target.Name` on a copy of the old group and the new peers in `ng.Desired`). `createRaftGroup` bootstraps the node with those old peers, the single member that held the copy (`:4059` `rgPeers := copyStrings(rg.Peers)`, `:4091` `s.bootstrapRaftNode(cfg, rgPeers, true)`). That member is the preferred one, and it campaigns at once (`:4119-4120`: `if n.ID() == preferred && n.Term() == 0 { n.CampaignImmediately() }`). A group of one wins on its own vote, so no vote request crosses a route. The trace `dev/trace/vote-raise/` runs the stated forcing on this control's test at BASE, with one addition: it prints the first and every 50th of each routed `$NRG.` subject that is not the meta group's, reply subjects included. In `dev/trace/vote-raise/base.log`, no `$NRG.V.S-` subject crossed the relays. The only stream-group subject was `$NRG.AE.S-R3F-SAaz5Qdr`, the new leader's append entries, with the catch-up replies `$NRG.CR.…` after it. The test passed in 1.26 s with the guard at 0 lines (forced-run exit 2). `dev/trace/vote-raise/first-attempt.base.log` is the same forcing without the print, run through `run-dev.sh`: it passed in 1.29 s, also with no guard line.

So the forcing holds what the raised stream's wait waits for: its new copies. The test (a start creates the bucket on a three-node cluster, and a second start raises it), the wait, its 10 s bound and the relay hook follow the architect's statement. The forcing's effect does not: it holds the copies' append entries, not an election. A real late election of a raised bucket reaches the same wait and the same give-up. That is the case INFRA-4317 names, and #4343's changelog measured it at up to 11.9 s under load (`.changes/unreleased/pr4343-start-waits-on-the-cluster.yaml` at HEAD: "the stream then has no leader until its new copies elect one, which took up to 11.9 s under load").

### How to reproduce the traces

`dev/trace/run-trace.sh <trace> <BASE worktree> <TestName> <log>` writes the overlay of `dev/trace/<trace>/{cluster.go,forced4343.go}` over the worktree's `internal/testnats` (it checks that the tree's `cluster.go` has sha256 `0b2d2fbf…d617`), then runs `forced-run.sh` without `-race`, under the compile lock:

- `dev/trace/run-trace.sh vote-raise <BASE worktree> TestARaisedBucketServesItsKeysAtOnce dev/trace/vote-raise/base.log`
- `dev/trace/run-trace.sh vote-create <BASE worktree> TestASecondStartOpensABucketAMemberHasNotAppliedYet dev/trace/vote-create/base.log`

Each log starts with its forcing's sha256 (vote-raise `3ec8af48…9b6b`, vote-create `aa06b82b…50b8`), its overlay and its `TRACE_CMD`. The two `forced4343.go` copies there are trace files and no control input. Each is the vote-drop forcing first written for this control, with the print described above added, and the two differ only in `forced4343Test`. The traces pass the manifest's text to `forced-run.sh` only so that it gives a verdict. `dev/trace/vote-raise/first-attempt.base.log` ran before the text was cut to its final form, so its `FORCED_CMD` carries the longer text that ended `... within 10s: the stream has no leader yet`. Its forcing was the vote-drop file without the print, sha256 `77136f37…29a6`: the vote-raise trace copy with its `TRACE` comment, its `forcedDebugSeen` loop in `message` and the code below `message` removed.

## The manifest's other fields

- goflags `-race -p=1`: neither tree holds a `BUILD.bazel` file (`git ls-tree -r --name-only <commit> | grep -c 'BUILD.bazel$'` answers 0 at both), so no Bazel target sets race. CI races this package at both trees, `.github/workflows/ci-job-envoy-go-race.yaml` line 64: `go test -count=1 -race -timeout 30m ./internal/dispatch/delivery/... ./internal/dispatch/store/... ./internal/bus/ ./cmd/listener/ ...`. The label field says so in place of a Bazel label.
- timeout `5m`: the longest bound on either path is HEAD's 36 s hang guard on each of the test's two `EnsureKeyValue` calls, and the cluster start's own waits (`connectTimeout`, 30 s, in `internal/testnats/nats.go`). 5 minutes covers all of them with `-race` and still ends a hung run.
- want 1 at BASE and 0 at HEAD; guard `guard`; env `-`.

## Development runs

Each run goes through `forced-run.sh` as job.sh's `control()` calls it, by `dev/run-dev.sh <arm> <worktree> <log>`. The script builds the overlay JSON as job.sh's `overlay()` does, checking each input's sha256 against the worktree and the copy here. Then, from the worktree's root, it runs `env FORCED_RUN_GOFLAGS=-p=1 bash forced-run.sh --timeout 5m packages/envoy internal/bus TestARaisedBucketServesItsKeysAtOnce '<text>' <json>` under `flock /legion/scratch/tmp/i8446/compile.lock`, with `GOMAXPROCS=2 GOGC=20`, `CGO_ENABLED=1` and `GOFLAGS` unset. The runs went one at a time, with the final forcing (`forced4343.go` sha256 `cf8df92b…31ae`) and without `-race`; the recording runs carry the manifest's `-race -p=1`. The worktrees were `git worktree add --detach` of BASE and HEAD under `/legion/scratch/tmp/f4343.c35W/` and were removed afterwards, so the overlay JSONs under `dev/overlays/` name paths that no longer exist. job.sh writes its own.

| run | log | forced-run | the test's time | seconds, with the lock wait and the build | the hold |
| --- | --- | --- | --- | --- | --- |
| base 1 | `dev/base.1.log` | exit 1: `--- FAIL: TestARaisedBucketServesItsKeysAtOnce at the recorded text, FORCED 4343 once` | 10.44 s | 95 (first build) | 58 entries of `$NRG.AE.S-R3F-XYhR5jhS` dropped, 0 s to 9.513 s into the hold |
| base 2 | `dev/base.2.log` | exit 1, the same verdict | 10.76 s | 14 | 58 dropped, 0 s to 9.521 s |
| base 3 | `dev/base.3.log` | exit 1, the same verdict | 10.46 s | 14 | 58 dropped, 0 s to 9.508 s |
| head 1 | `dev/head.1.log` | exit 0: `--- PASS: TestARaisedBucketServesItsKeysAtOnce, FORCED 4343 once` | 21.34 s | 36 | 120 dropped, 0 s to 19.845 s; `the hold ended 20.022s after the first append entry` |
| head 2 | `dev/head.2.log` | exit 0, the same verdict | 21.23 s | 24 | 120 dropped, 0 s to 19.848 s; ended at 20.03 s |
| head 3 | `dev/head.3.log` | exit 0, the same verdict | 21.32 s | 24 | 120 dropped, 0 s to 19.852 s; ended at 20.085 s |

Each base run's failing line is `kv_catchup_test.go:223: raise the bucket to three copies: raise KV_envoy_catchup_test: 3 copies were not current within 10s: n2 not current, lag 0, n3 not current, lag 0`. In all six runs the guard line `FORCED 4343` comes once, at log line 14, right after the wait's first read at line 13 (`WARN envoy nats kv raised copies not current yet, waiting ... behind="the stream has no leader yet"`). The go command line, as each log shows it: `'go' 'test' '-count=1' '-v' '-p=1' '-timeout' '5m' '-overlay=/legion/scratch/tmp/step7/4343/dev/overlays/4343/<arm>/4343.json' '-run' '^TestARaisedBucketServesItsKeysAtOnce$' './internal/bus/'`.

## What is not made deterministic

Nothing on the path to the recorded line. BASE's failure needs only that the copies are not current 10 s after its wait began, and while the relays drop the stream group's append entries the new copies receive nothing, for 20 s from the first entry. That entry comes after the wait began. HEAD's pass needs the copies current within its 36 s guard. They catch up after the hold, about 20 s in. Two assumptions remain. First, the routes are plain NATS protocol, which holds while each member's cluster compression stays at its default `accept`. If they were compressed, the filter would read no append entry, print no guard line, and the run would read 2. Second, the raise elects its leader without a routed vote. If a later server version made the raised group elect over the routes, entries would still be dropped once a leader exists, so the forcing would still hold the copies.
