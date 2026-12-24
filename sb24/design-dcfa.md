# Design for ruling dcfa3432 (diagnosis §2), from be6e937f

Base: `b323e1c0`'s operation and ask code (with `8db08519`'s comment deletions and the merges of `main` since), changed as below.
Nothing from the late-decision or same-pass-ask mechanisms survives.

## 1. The replacement operation: one decision, at its start

`makePodReplacement` (both paths) runs, in order:

1. **Cache check, one function** (`replacementCache`): the informer (`IssueRepositoryCacheWait`); where it says ready, `main`'s live `CheckIssueRepositoryCache` under a bound of `orphanSweep/4` (15 s), cancelled by a timer of the plan's clock (kind `pod_update_cache_check`), so a test drives the bound.
   A wait, an unread repository, a refusal or the bound's expiry each give a hold. No memo: every operation runs the live check again.
   The repository comes from the walk: `podReplacement` gains `origin`, set from `roundRepository` where the walk builds it (`completePodUpdate`, `replacementByIssue`); the round's repository is set at its opening and does not change.
2. **Gates, read fresh after that check**: `replacePodForRound` and `replaceIssuePodForRound` as at `b323e1c0` (claims, pause clock, `readReplacement` with its waits, `decidingWhilePaused`, `issuePodKept`), then `roundOver` and `decidingNamed`.
   The walk's drift reading and path are taken as given; `roundEligibility` goes back into the walk (`completePodUpdate` as at `b323e1c0`).
3. **Branch:**
   - A gate holds: today's hold line, nothing else, no operation line.
   - Cache held, and the round breaks the pod without needing all heads: `main`'s cache-hold line and `tellLateRound` (its told mark sends one notice). No read, no operation line.
   - Cache held, and the round can keep its pod (non-breaking drift, or all heads): **the keep-only probe** (§2).
   - Cache ready: the decision line from these claims and this clock, then `main`'s order: the read, the keep, the informer check after the read (`cache-wait`), the record, and the runtime call with `main`'s live check and due check.
     The operation line starts at the decision line, so it covers the read.
     A refusal at any point ends the operation; the next walk's operation runs step 1 again.
4. `roundPodEndsAtLaunch` and the launch path after the bound stay as `main` has them.

Outcomes: `kept`, `cache-wait`, `cancelled` (probe only), `unrecorded`, `refused`, `released`, `error`, `completed`. `held` and `stopped` go.

## 2. The keep-only probe

- At its start, the probe tells the controller the round is late, once (`tellLateRound` with `cacheHeldReason`, only for a cache wait, not for an unread repository, as `main`).
- It reads the workspace under a cancellable context, and runs step 1's check every `orphanSweep/4` (15 s; the existing `pod_update_cache` timer kind, so the watch's delay is asserted).
- The read ends first: `main`'s keep condition (`roundKeeps` and, unless a stop covers the pod, no confirmation) calls `keepPodForRound`, outcome `kept`; otherwise the cache-hold line, outcome `cache-wait`.
  A read that could not be made keeps the pod, as `main`'s `roundKeeps` already says.
- The check sees the cache ready first: the probe cancels the read, waits for it to return, throws it away, and ends with outcome `cancelled`.
  `runPodOperation` ends the operation's registration and only then sends `rewalk`, so the next walk (which a rewalk starts at once) can start the issue's operation.
  A cancelled read never reaches `roundKeeps`.
- The probe never writes a decision line or a record. It writes one operation line, from its start.

**Timing (R2).** Production's `orphanSweep` is fixed at one minute (`orphanSweepInterval`); a periodic walk runs every minute and a rewalk runs one at once.
After the cache clears past the bound:
- probe round: at most one watch interval (15 s), plus the live check's bound (15 s), plus the read's return on cancel, plus a rewalk walk, plus the next operation's live check (15 s): 45 s plus two walks;
- breaking round: at most the next periodic walk (60 s), plus the live check's bound (15 s): 75 s plus a walk.

Both stay under two minutes.
Tests drive both worst cases with the fake clock: the clear lands just after a check said held, and each live check takes its full bound.
Their control is a watch of `orphanSweep` and a live bound of `orphanSweep`, which puts the probe's worst case at 180 s.

## 3. Asks read stored state only

- `askRound` and `unaskedClaims` are as `main` has them: an ask row only for a claim whose stored state records the round.
- The walk's `openPodUpdate` and `askLivePodRound` (the ask pass and the walk's held path) ask from the group they read, and post opens through `postRoundOpen`: the walk to `postedClaims`, the ask pass before the bound to `joiningClaims`.
  So a role is asked at the first pass after its open lands and its last ready: about one minute at worst, plus pass time.
- `postRoundOpen` keeps only its fence, under `podUpdateEndedMu`: where the ended mark names the round and some claim still records it, it posts nothing; where no claim records it, it clears the stale mark and posts.
- `endPodUpdates`, under the same lock, sets the ended mark and posts `PodUpdateEnded` to every machine of the issue (`machinesGroup`).
  The inbox is first in, first out, so an open posted before the end is followed by it, and a machine in no round, or in another, logs that the end decides nothing (`endPodUpdate`).
  `keepEndedRound` is `main`'s.
- Deleted: `recordingRound`, the memo (`podupdate_memo.go`, `podUpdateMemos`), the outbox's `openPending`, `pendingOpenRetryMost` and `roundOpenPending`, and their attach and rig lines. `main`'s left-round finish stays.

## 4. Delete and keep

- **Deleted:** `readWhileHeld`, `decide`, `decisionGates`, `gateVerdict`, `readRound`, `roundRead`, `roundGates`, `roundStanding`, `roundEligibility` as a shared function, `changedHoldLog`, `tellCacheHeldLate`, `replacementCacheHold`, `cacheRefusedLive`, `rememberCacheRefusal`, the kept read (`keepRoundRead`, `takeRoundRead`, `podQuietSince`), `forgetRoundMemos`, and the outcomes `held` and `stopped`.
- **Kept:** the proof's cache-gate forwarding (`pod_update_scheduling_cache_gate_test.go`), `8db08519`'s comment deletions, standing records, the release hold, the request's wait, the scheduler loop, `joiningClaims` and the ended mark.
- **Restored:** `TestProjectReleaseHoldsThePeriodicWork` and the tests of `podupdate_undelivered_ask_test.go`, as before `c7862518`.
- **`packages/daemon/ARCHITECTURE.md`:** the four invariants of §2, beside the scheduler's decision; the lines on deferred decisions, kept reads and pending opens go.

## 5. Tests, each with a control

- **Cache hold** (rows: informer cold on a breaking round; informer ready and the live check refusing; the live check reaching its bound): several walks give no decision line and no runtime call, and the controller is told once; after the clear, exactly one decision line, whose time is within two minutes of the clear.
  Control: the decision line written before step 1.
- **Worst-case timing** (probe; breaking round), as in §2, with each check's delay asserted (`delaysOfKind`).
  Control: the watch and the live bound at `orphanSweep`.
- **Probe keeps:** a cold cache and unpushed work keep the pod with no decision line and one operation line, `kept`, from the probe's start. `main`'s `TestAColdCacheDoesNotHoldARoundThatKeepsItsPod` passes too.
  Control: a probe that writes the decision line.
- **Probe cancelled:** the cache warms while the probe's read is blocked; the read ends through its context (the fake read waits on its context and records the cancellation: item (j)), the operation line says `cancelled`, and one decision follows within two minutes on a second, fresh read.
  Control: a watch that does not cancel.
- **R1 join:** a role started in the round's pod at least two minutes before the bound, once while an operation of the issue runs and once with none, gets its ask published within two minutes, in exactly one row.
  Control: no join while an operation runs.
- The three rows of `TestPodUpdateAJoinNeverReopensAnEndedRound` stay, and a row shows the end reaching a claim that joined after the end's group was read.
- `runtimeCalls` counts `ReplaceIssuePod` (item (j)).
- Deleted with their code: `TestPodUpdateADeferredDecision*`, `TestPodUpdateADecisionAfterALiveRefusal…`, `TestPodUpdateAWalkThatReadsNoMember…`, `TestPodUpdateAHoldAfterTheRead…`, `TestPodUpdateAReadThatEndsUnderAHold…`, `TestPodUpdateAKeptRead*`, and the ask-on-open rows; `TestPodUpdateARoleStartedInTheRoundsPodIsAskedOnceItsOpenLands` becomes the R1 join rows.
- The proof script's holdgate mutant anchors again on the `readReplacement` gate sites of `completePodUpdate` and `replacePodForRound`; its bun mutation step runs on the head's tree before the push.

## 6. Docs and body

- `docs/kubernetes/the-disk-dies-with-its-pod.md` and `scripts/e2e/docs/pod-update-scheduling-kind.md`: the decision comes before the read again; the probe; the ask pass posts opens to joining roles and asks at the next pass; the near-bound boundary (a role ready within about one pass of the bound may get no ask before it, as on `main`); the outcomes; the structured lines.
- The changelog fragment, rewritten for the above.
- The body: the entry-point table names `postRoundOpen` (item (h)); "Findings at be6e937f" maps each finding to this ruling.

## 7. How it lands

One push after your joint answer: the tests above with their controls run in the pod, the proof script's mutation step passes on the head's tree, then the checks the change reaches.
The four checks come from one full proof at that head.
