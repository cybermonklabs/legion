# Budget kit for #13519's fix 3 (scratch, not for merge)

The forced case is `TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy` on the hooked nats-server 2.15.4. Fix 3 is the head's release step in `runOnce` (`release()`). Revert arm R3 is the head with that step reverted alone: a plain `hold.Release()` in both shapes, and the writer's answer received after the switch.

| Arm | Commit | `packages/envoy/internal` tree |
|---|---|---|
| Head 37a3a9af | `37a3a9afdbc1674e394acedc300998e60f208081` | `908bef87ec1e47ee956ccda6d86ba51894b27b29` |
| R3 | `bd0fca8c7367852f6378d72e4795790979835051` | `8a113abf03c64f090bf2dea367b0b30db3f62574` |
| Head + forcing | `edd947c8cebcb0cb07664a16e6b370a5850a6350` | `aae161ef7ab8d6ee19bd150e008368bdb7a15d43` |
| R3 + forcing | `a03e605e1c638701935b16d255ccdb8781f0e11e` | `9374f12eea91af25a51dfb96d51cff5a70c583ab` |

`pair.sh` and `control.sh` build the hooked binaries from this commit, applying `forcing.patch` (and `r3.patch` for R3), and stop unless each tree matches the table.

## The quantities, as each run measures them

- The second writer's budget is 11 s from its write's start. Its send gives up at the send deadline that the head computes in `begin()`: `store.ClaimTriesDeadline(deadline, start) - bus.NoStreamMargin`, about 9.9 s after the start.
- B is the send's budget left when the hold began: the send deadline minus the moment the publish reached the hold.
- L is the hold: from the publish reaching the hold to its release. The forcing releases `gap` before the send deadline, so L = B - gap.
- W, the write time, is how long a released write takes to reach the leader's last-sequence check with no route frozen and no hold. `pair.sh` measures it first, in the same pod, with 3 head runs releasing 1 s before the send deadline.

Each run logs one `forcing: measure:` line with B, L, the send deadline's distance after the release, the writer's deadline's distance after the release, and the check's distance after the release.

## Release timing alone cannot place an L inside (B - W, B)

At ef2f1a31 (run `20261225T015258Z-5187df06ce00-3f7e`), W measured 0.576, 0.712 and 0.957 ms. So an L inside (B - W, B) must release less than 0.58 ms before the deadline. The release instant drifts by more than that: a release aimed at 1 ms before the deadline landed up to 1.28 ms late, and 2 of 3 head runs released after the deadline. At 37a3a9af (run `20261225T022234Z-72907b13d31a-04ff`), W measured 0.861, 1.505 and 1.751 ms. The earlier README's claim that "(budget minus write time) < L < budget" held for the 500 ms pair was wrong: there L = B - 500 ms, far below B - W.

So each L here keeps the released write in flight across the send deadline by a hold, not by timing.

## The forms, and what each arm is expected to show

`pair.sh <mode>:<gap>...` runs head, R3, head, R3, head, R3 for each form.

- **`freeze:500ms` (L1) and `freeze:20ms` (L2, freeze form).** The release comes `gap` before the send deadline. Every route of the cluster is frozen from 20 ms before the release until the writer answered, and then until either the clear restored the blocks or 500 ms passed. The released write is held short of the leader, before its block's load, while the send deadline and the writer's deadline fall: that is, during the released write.
  - Head: the trial fails at the head's named check "the second writer's send gave up … after the write's start, before the released write was answered, so its answer is Envoy's read-back of the record and not the write's". The send gave up before the write reached the check, so the writer's answer comes past the send deadline.
  - R3: with no release step, the clear restores the blocks before the frozen write reaches the check. The check then reads the first claim and refuses the write, and the trial fails at the judge's "Envoy's code shows no harm, and the case expects harm: lost".
- **`checkhold:20ms` (L2, check-hold form).** The release comes 20 ms before the send deadline with no route frozen. The released write's last-sequence check is held until the writer's Write returns. The hook point follows the block's load (`zz_measure_write.go` 150-152), so the check has already met the fault when it is held.
  - Head: the trial fails at the same named check as above.
  - R3: the trial passes with harm: lost. The held write is taken once the hold lets go.

A freeze lasts at most 2.5 s, under nats-server's 4 s minimum election timeout less its 1 s heartbeat. Each run counts the vote requests from the freeze to the released write's check.

## Measured in the uncounted round at 37a3a9af

Run `20261225T022234Z-72907b13d31a-04ff` (this kit's scripts, before this section was added), node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-t6w8`. B was 9.860-9.894 s in every run. The writer answered at its deadline, 11.000-11.001 s after its start. No run counted a vote request between the freeze and the check.

| Form | L | Send deadline after the release | Deadline after the release | Check after the release (head; R3) | Head | R3 |
|---|---|---|---|---|---|---|
| `freeze:500ms` | B - 500 ms, 9.361-9.387 s | 499.7-500.0 ms | 1.600 s | 2.103 s; 1.602-1.604 s | 3/3 fail at the head's named check | 3/3 fail at the judge's assertion |
| `freeze:20ms` | B - 20 ms, 9.857-9.872 s | 17.0-20.0 ms | 1.117-1.120 s | 1.622 s; 1.119-1.123 s | 3/3 fail at the head's named check | 3/3 fail at the judge's assertion |
| `checkhold:20ms` | B - 20 ms, 9.869-9.874 s | 20.0 ms | 1.120 s | 0.711-0.871 ms, held to 1.121 s | 3/3 fail at the head's named check | 3/3 pass, harm: lost |

The 3 write-time runs (head, no route frozen, no hold, released 1 s before the send deadline) also failed at the head's named check that the send gave up before the released write was answered. Under every-copy, no acknowledgement reached the writer before its send gave up.

## Control

`control.sh <late>` starts the first write only once the second writer answered, and `<late>` after its deadline. The send then gives up during the hold, before the release. The head is expected to fail at "the second writer's send gave up … after the write's start, and its held write was released … after it, so its answer is Envoy's read-back of the record and not the write's, and the fault could not meet the write".

In the uncounted run `20261225T022233Z-72907b13d31a-e144` (node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-mnvh`), all 3 runs failed at `lastseqfault.go:316` with that message. The send gave up 9.9 s after the write's start, and the held write was released 12.011-12.014 s after it.

## nats-server 2.10.29

The rig refuses any server but 2.15.4 (`lastseqfault.go`, `start`), and 2.10.29's hooks have no `lastseq.check` or `lastseq.read` point (`testnats/hooks.go`, `missing`), so this case is not forced there. The fault itself exists at 2.10.29 too: `LoadLastMsg` answers a block it cannot load as not found (`filestore.go:7110-7112`), and a check that expects sequence 0 accepts that. The earlier claim that the case cannot arise at 2.10.29 was wrong.
