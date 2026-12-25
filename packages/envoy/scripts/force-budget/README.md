# Budget kit for #13519's fix 3 (scratch, not for merge)

The forced case is `TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy` on the hooked nats-server 2.15.4. Fix 3 is the head's release step in `runOnce` (`release()`). Revert arm R3 is the head with that step reverted alone: a plain `hold.Release()` in both shapes, and the writer's answer received after the switch. `releaseMargin`, which only the release step uses, goes with it. `Rig.requireOwnAnswer`, `requireFaultedCheck`, `leaderRecordOwners` and `ownersText` stay, since the before-reads path (`unheld`) and the stored copies use them; this trial does not take that path.

| Arm | Commit | `packages/envoy/internal` tree |
|---|---|---|
| Head 135e84be | `135e84be78e1e039e34e4273ae2762f3a4191369` | `339abaf6c939e3b5a0b709910761804a114d0cdd` |
| R3 | `0fae811d02a07ccb99cca175b4d7e82e3ad0f3c7` | `e4b300b5a3f91f7e325e885a9f6e8328c935b6ec` |
| Head + forcing | `a255907e9f9b91569ed42f0829e0c74ca74d8bfe` | `3b8138d3c978d7f16fbe13e177193c607735559c` |
| R3 + forcing | `c577b791efdb02d938bbd92d3f71bcbdaacd9061` | `5b8b295bcace3562fbabdf7de8fdc2a62133998e` |

At 135e84be, as at 577da3c2, the late-answer rules are a Rig method, `requireOwnAnswer(t, c, first, second, check)`, which `release()` and the before-reads path call. (a) fails whenever the check's moment (`testnats.Event.At`, as the server reported it under the hooks' lock) is not before the send deadline, whatever the answer. A `declined(where)` closure takes the no-write decisions of the seam and of the before-reads path. `Contender.Write` takes an `answered` callback (from bd984199); the role claim ignores it, so its answer is still the moment `Write` returns.

Both patches were made again for 577da3c2, and apply to 135e84be unchanged: 0a8d4c27 moves one comment in `lastseqfault.go`, and 135e84be changes one doc comment in `case.go`. `forcing.patch` adds the same lines at the same seven places as at f994227a; only hunk context changed: the `finish` hunk (`who.Write(wctx, answered)` and `answered()`, from bd984199) and the `land` hunk (`declined("reached the seam")`). `r3.patch` removes `release()` and `releaseMargin`, as at f994227a, but no longer removes `requireFaultedCheck`, `leaderRecordOwners` or `ownersText`, which the head now uses outside the release step. `pair.sh` and `control.sh` build the hooked binaries from this commit, applying `forcing.patch` (and `r3.patch` for R3), and stop unless each tree matches the table.

## The quantities, as each run measures them

- The second writer's budget is 11 s from its write's start. Its send gives up at the send deadline that the head computes in `begin()`: `store.ClaimTriesDeadline(deadline, start) - bus.NoStreamMargin`, about 9.9 s after the start.
- B is the send's budget left when the hold began: the send deadline minus the moment the publish reached the hold.
- L is the hold: from the publish reaching the hold to its release. The forcing releases `gap` before the send deadline, so L = B - gap.
- W, the write time, is how long a released write takes to reach the leader's last-sequence check with no route frozen and no hold. `pair.sh` measures it first, in the same pod, with 3 head runs releasing 1 s before the send deadline.

Each run logs one `forcing: measure:` line with B, L, the send deadline's distance after the release, the writer's deadline's distance after the release, and the check's distance after the release.

## Release timing alone cannot place an L inside (B - W, B)

At ef2f1a31 (run `20261225T015258Z-5187df06ce00-3f7e`), W measured 0.576, 0.712 and 0.957 ms. So an L inside (B - W, B) must release less than 0.58 ms before the deadline. The release instant drifts by more than that: a release aimed at 1 ms before the deadline landed up to 1.28 ms late, and 2 of 3 head runs released after the deadline. At 37a3a9af (run `20261225T022234Z-72907b13d31a-04ff`), W measured 0.861, 1.505 and 1.751 ms. The earlier README's claim that "(budget minus write time) < L < budget" held for the 500 ms pair was wrong: there L = B - 500 ms, far below B - W.

So each L here keeps the released write in flight across the send deadline by a hold, not by timing.

## The head's named checks at 135e84be

- (c) Right after `hold.Release()`: the release came less than 100 ms (`releaseMargin`) before the send deadline: "the second writer's send gives up … after the write's start, and its held write was released … after it, less than 100ms before, so the write's own answer could miss the give-up and the answer be Envoy's read-back of the record".
- (a) In `Rig.requireOwnAnswer`, after the answer: the released write's check ran (`check.At`, as the server reported it) at or after the send deadline, whatever the answer: "the second writer's send gives up … after the write's start, and its write's last-sequence check ran … after it, so the fault cannot be shown to have met the write while the send waited: …".
- (b) In `Rig.requireOwnAnswer`, after the answer: the answer came past the send's give-up and is a success, and the stream leader's current record is not the writer's alone: "… and its answer after that is a success, which Envoy gives from a read-back of the record; the stream leader's current record of … is owned by …, not by that writer alone, …". In this case the writer's answer past the give-up is an error, so (b) does not apply.

## The forms, and what each arm is expected to show

Which rule each case reaches, as the architect ruled (dispatch://INFRA-8091/comment/2a1a3d30-0807-4364-bf3e-21c9adde50ec, items 3 and 5):

- L1, `freeze:500ms`, is the in-flight case. The release is past the 100 ms margin, and the released write is still on its way to the leader's check when the send gives up, so the head reaches (a).
- L2, at 20 ms, is a release inside the margin, so the head reaches (c). The ruling counts the check-hold form as L2 ("L2's check-hold form is the one that counts", item 3). It does not name the freeze form at 20 ms, which the kit also runs.

`pair.sh <mode>:<gap>...` first runs the 3 write-time runs at the head, then head, R3, head, R3, head, R3 for each form.

- **Write-time runs** (released 1 s before the send deadline, no route frozen, no hold). The check comes about 1 ms after the release. (c) and (a) pass, and the answer is an error, so (b) passes too.
  - Head: the trial passes with harm: lost, as the plain trial does.
- **`freeze:500ms` (L1).** Every route of the cluster is frozen from 20 ms before the release until the writer answered, and then until either the clear restored the blocks or 500 ms passed. The released write is held short of the leader, before its block's load, while the send deadline and the writer's deadline fall.
  - Head: (c) passes, and the trial fails at (a): the check runs 1.6-2.1 s after the release, past the send deadline.
  - R3: with no release step, the clear restores the blocks before the frozen write reaches the check. The check then reads the first claim and refuses the write, and the trial fails at the judge's "Envoy's code shows no harm, and the case expects harm: lost".
- **`freeze:20ms` (L2, freeze form).** Frozen as for L1.
  - Head: the trial fails at (c).
  - R3: as for L1, it fails at the judge's assertion.
- **`checkhold:20ms` (L2, check-hold form).** No route is frozen. The released write's last-sequence check is held until the writer's Write returns. The hook point follows the block's load (`zz_measure_write.go` 150-152), so the check has already met the fault when it is held. The hooks' `report` sets the event's `At` and appends it before it parks on the hold, so `Hooks.Await` returns and `check.At` is about 1 ms after the release, before the hold lets go.
  - Head: the trial fails at (c).
  - R3: the trial passes with harm: lost. The held write is taken once the hold lets go.

`pair.sh` judges each run against these expectations: a head run whose gap is at most 100 ms must fail at (c); a freeze head run with a longer gap must fail at (a); and no run may fail at (b). A freeze lasts at most 2.5 s, under nats-server's 4 s minimum election timeout less its 1 s heartbeat. Each run counts the vote requests from the freeze to the released write's check.

## Measured at 577da3c2, the kit's round

Run `20261225T055804Z-e3b150f2f702-82dd` (kit `e3b150f2`, this kit's scripts before this section was added), node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-54lh`, with the arms, trees and patches above. The runner read the Job as Complete and exited 0. Every run came out as stated above. B was 9.876-9.894 s, and no run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Check after the release | Head | R3 |
|---|---|---|---|---|---|
| write-time, 1 s, nothing held | 8.888-8.893 s | 1.000 s | W = 0.844, 0.900 and 1.363 ms | 3/3 pass, "a value lost" | not run |
| `freeze:500ms` | 9.378-9.391 s | 499.5-500.0 ms | head 2.101-2.103 s, `check.At` 11.502-11.503 s after the start; R3 1.603-1.605 s | 3/3 fail at (a), `lastseqfault.go:330` | 3/3 fail at the judge's assertion, `:57` |
| `freeze:20ms` | 9.867-9.874 s | 19.9-20.0 ms | R3 1.122-1.123 s | 3/3 fail at (c), `lastseqfault.go:321` | 3/3 fail at the judge's assertion, `:57` |
| `checkhold:20ms` | 9.856-9.874 s | 20.0 ms | R3 0.60-3.99 ms, held to 1.121-1.122 s | 3/3 fail at (c), `lastseqfault.go:321` | 3/3 pass, "a value lost" |

A head run that fails at (c) ends at the release. The forcing's figures for its check and thaw then come from the test's cleanup, which thaws the routes and cancels the writer, so the table leaves them out.

The control at 577da3c2 (`20261225T055805Z-e3b150f2f702-e7dd`, node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-fs9c`) failed 3/3 at (c), `lastseqfault.go:321`; the held write was released 12.011-12.016 s after the write's start. Its pod succeeded and the runner read the Job as Complete (`LEGION_REMOTE_TEST_EXIT=0`), then could not store the run record (no gcloud access token) and exited 70.

## Measured at bd984199

Run `20261225T051815Z-01fcc3b5173c-1b75` (kit `01fcc3b5`), node `gke-theorem-us-centr-nap-e2-highcpu-8-31a4a50b-jvdv`. The arms were `fc686e0f` (R3), `9388fe7b` (head + forcing) and `ffcc25ea` (R3 + forcing), with `forcing.patch` sha256 `0ca501d4…` and `r3.patch` `9ad3f7de…`. There (a) still required that the answer came past the give-up, and read the check's moment from `check.At`. Every run came out as stated above. B was 9.883-9.894 s, and no run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Check after the release | Head | R3 |
|---|---|---|---|---|---|
| write-time, 1 s, nothing held | 8.892-8.893 s | 1.000 s | W = 0.651, 0.538 and 0.664 ms | 3/3 pass, "a value lost" | not run |
| `freeze:500ms` | 9.390-9.394 s | 500.0 ms | head 2.102-2.103 s, `check.At` 11.502-11.503 s after the start; R3 1.601-1.602 s | 3/3 fail at (a), `lastseqfault.go:314` | 3/3 fail at the judge's assertion, `:57` |
| `freeze:20ms` | 9.863-9.873 s | 19.9-20.0 ms | R3 1.122 s | 3/3 fail at (c), `lastseqfault.go:331` | 3/3 fail at the judge's assertion, `:57` |
| `checkhold:20ms` | 9.872-9.873 s | 20.0 ms | R3 0.77-1.07 ms, held to 1.120-1.121 s | 3/3 fail at (c), `lastseqfault.go:331` | 3/3 pass, "a value lost" |

The control at bd984199 (`20261225T051815Z-01fcc3b5173c-9a87`, node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-6mxr`) failed 3/3 at (c), `lastseqfault.go:331`; the held write was released 12.011-12.015 s after the write's start. Both pods succeeded and both logs are whole. The pair's runner read the Job as Complete (`LEGION_REMOTE_TEST_EXIT=0`), then could not store the run record (no gcloud access token) and exited 70. The control's runner could not read the Job's end from the manager and exited 70.

## Measured at f994227a

Run `20261225T044849Z-dc36c4284429-58e2` (kit `dc36c428`), node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-54lh`. The arms were `74a28589` (R3), `de58d00b` (head + forcing) and `927c4885` (R3 + forcing), with `forcing.patch` sha256 `3bece95a…` and `r3.patch` `8edcb67f…`. (a) there still read the check's moment as `time.Now()` after `Hooks.Await`. The pod succeeded and its log ends "the pair holds"; the runner then could not read the Job's end from the manager and exited 70. Every run came out as stated above. B was 9.846-9.885 s, and no run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Check after the release | Head | R3 |
|---|---|---|---|---|---|
| write-time, 1 s, nothing held | 8.864-8.881 s | 1.000 s | W = 1.217, 0.882 and 1.737 ms | 3/3 pass, "a value lost" | not run |
| `freeze:500ms` | 9.351-9.385 s | 499.6-500.0 ms | head 2.103 s, seen 11.507-11.511 s after the start; R3 1.602-1.609 s | 3/3 fail at (a), `lastseqfault.go:329` | 3/3 fail at the judge's assertion, `:57` |
| `freeze:20ms` | 9.841-9.863 s | 20.0 ms | R3 1.122-1.123 s | 3/3 fail at (c), `lastseqfault.go:316` | 3/3 fail at the judge's assertion, `:57` |
| `checkhold:20ms` | 9.826-9.860 s | 20.0 ms | R3 0.86-1.19 ms, held to 1.121 s | 3/3 fail at (c), `lastseqfault.go:316` | 3/3 pass, "a value lost" |

The control at f994227a (`20261225T044849Z-dc36c4284429-255c`) did not run: the manager did not answer the Job's dry run, twice, and nothing was submitted.

## Measured at e17921e5

Run `20261225T034610Z-79700ff6bffb-12d8` (kit `79700ff6`), node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-hk68`. The arms were `076a98d1` (R3), `28c0d3e0` (head + forcing) and `4c07ea3d` (R3 + forcing), with that kit's `forcing.patch` (sha256 `3bece95a…`) and `r3.patch` (`85f719a0…`). There (a) read the check's moment as `time.Now()` after `Hooks.Await`, and its message said "before the released write's check was seen". Every run came out as stated above. B was 9.857-9.894 s, and no run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Check after the release | Head | R3 |
|---|---|---|---|---|---|
| write-time, 1 s, nothing held | 8.878-8.884 s | 999.9-1000.0 ms | W = 1.310, 1.847 and 3.348 ms | 3/3 pass, "a value lost" | not run |
| `freeze:500ms` | 9.357-9.389 s | 499.0-500.0 ms | head 2.102-2.104 s, seen 11.507-11.515 s after the start; R3 1.603-1.607 s | 3/3 fail at (a), `lastseqfault.go:329` | 3/3 fail at the judge's assertion, `:57` |
| `freeze:20ms` | 9.858-9.874 s | 20.0 ms | R3 1.121-1.131 s | 3/3 fail at (c), `lastseqfault.go:316`, released 9.88 s after the start | 3/3 fail at the judge's assertion, `:57` |
| `checkhold:20ms` | 9.863-9.874 s | 19.9-20.0 ms | R3 0.75-3.43 ms, held to 1.120-1.122 s | 3/3 fail at (c), `lastseqfault.go:316` | 3/3 pass, "a value lost" |

## Measured at 7b427f8d

Run `20261225T024813Z-b2196c7fbde4-dc1d` (kit `b2196c7f`), node `gke-theorem-us-centr-nap-e2-highcpu-8-1be71e95-skqq`. The arms were `d6a633b9` (R3), `21e00f93` (head + forcing) and `d8efa04d` (R3 + forcing). Every run came out as stated above. B was 9.888-9.894 s, and no run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Check after the release | Head | R3 |
|---|---|---|---|---|---|
| write-time, 1 s, nothing held | 8.888-8.894 s | 1.000 s | W = 0.664-0.772 ms | 3/3 pass, "a value lost" | not run |
| `freeze:500ms` | 9.390-9.393 s | 500.0 ms | head 2.102 s, seen 11.51 s after the start; R3 1.602 s | 3/3 fail at (a), `lastseqfault.go:329` | 3/3 fail at the judge's assertion, `:57` |
| `freeze:20ms` | 9.872-9.874 s | 20.0 ms | R3 1.122 s | 3/3 fail at (c), `lastseqfault.go:316`, released 9.88 s after the start | 3/3 fail at the judge's assertion, `:57` |
| `checkhold:20ms` | 9.872-9.874 s | 20.0 ms | R3 0.62-0.74 ms, held to 1.12 s | 3/3 fail at (c), `lastseqfault.go:316` | 3/3 pass, "a value lost" |

A head run that fails at (c) ends at the release. The forcing's figures for its check and thaw then come from the test's cleanup, which thaws the routes and cancels the writer, so the table leaves them out.

## Measured at 37a3a9af

Run `20261225T022234Z-72907b13d31a-04ff`, before the release margin and the narrower post-answer check. B was 9.860-9.894 s, and the writer answered at its deadline, 11.000-11.001 s after its start.

| Form | L | Send deadline after the release | Check after the release (head; R3) | Head | R3 |
|---|---|---|---|---|---|
| `freeze:500ms` | 9.361-9.387 s | 499.7-500.0 ms | 2.103 s; 1.602-1.604 s | 3/3 fail at the then post-answer check | 3/3 fail at the judge's assertion |
| `freeze:20ms` | 9.857-9.872 s | 17.0-20.0 ms | 1.622 s; 1.119-1.123 s | 3/3 fail at the then post-answer check | 3/3 fail at the judge's assertion |
| `checkhold:20ms` | 9.869-9.874 s | 20.0 ms | 0.711-0.871 ms, held to 1.121 s | 3/3 fail at the then post-answer check | 3/3 pass, harm: lost |

The write-time runs failed at that check there too. 7b427f8d narrows it to (a) and (b).

## Control

`control.sh <late>` starts the first write only once the second writer answered, and `<late>` after its deadline. The send then gives up during the hold, before the release. The head is expected to fail at (c), since the release comes after the send deadline.

In the uncounted run at 7b427f8d, `20261225T024813Z-b2196c7fbde4-4641` (node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-sqmr`), all 3 runs failed at (c), `lastseqfault.go:316`. The send gives up 9.9 s after the write's start, and the held write was released 12.011-12.015 s after it.

In the uncounted run at e17921e5, `20261225T034638Z-79700ff6bffb-2174` (node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-ptmj`), all 3 runs failed at (c), `lastseqfault.go:316`. The send gives up 9.9 s after the write's start, and the held write was released 12.013-12.014 s after it.

## nats-server 2.10.29

The rig refuses any server but 2.15.4 (`lastseqfault.go`, `start`), and 2.10.29's hooks have no `lastseq.check` or `lastseq.read` point (`testnats/hooks.go`, `missing`), so this case is not forced there. The fault itself exists at 2.10.29 too: `LoadLastMsg` answers a block it cannot load as not found (`filestore.go:7110-7112`), and a check that expects sequence 0 accepts that. The earlier claim that the case cannot arise at 2.10.29 was wrong.
