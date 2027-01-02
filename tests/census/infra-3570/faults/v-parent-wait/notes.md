
## Joined scenario test (FAULTS-01, 2027-01-02)

# v-parent-wait: joined scenario test

New file: packages/daemon/internal/daemon/parent_wait_story_test.go, test TestAParentsArchitectWaitsOnItsChildAndClosesItInOneSession (target //packages/daemon/internal/daemon:daemon_test_shard_31).
One daemon, one real Dispatch (cmd/dispatch on PostgreSQL), the fake runtime, and a test clock (hourClock) injected as the daemon's outbox clock (`outboxNow`), which decides when a declared wait's deadline is due.
The same P1, its owner task `accept` (same attempt, launch, team run, binding, claim, session and process generation) and the same architect session run from the wait's declaration to the committed close; P4's task `side` keeps its first launch through the whole story.
The rig reuses every method of parentWaitRig (parent_keeps_its_slot_across_its_child_wait_test.go); only the constructor newParentWaitStoryRig (line 297) is new, because the existing constructor cannot take a clock and the existing file may not change. It differs from newParentWaitRig in two things: the outbox clock and the Envoy stand-in stamping each send with the test clock.

## Words -> assertions (sentence numbers of the check's text)

| Words part | Assertion (file:line in parent_wait_story_test.go) |
|---|---|
| Sentence 1 (P1 open while C1 open) | story.read at 78 (after the wait is declared), 91 (just before T), 104 (T), 109 (T, architect awake), 121 (2T): openWhileItsChildIs 242-254 (close state open, no close request, held only by the open child and the check without a pass) and statuses 177 (P1 in_progress, C1 todo); refused close while C1 is open with the pass standing: 129-134 (CLOSE_CHILD_OPEN naming C1, state open, P1 in_progress) |
| Sentence 2 (slot kept across wait and wake) | story.held 181-194 at every reading above and at 135: parentWaitRig.held (same slot row incl. its xmin writer and no release-for-wait mark; C1 and P2 hold no slot), daemon admission active holds P1 and P4 (187-188); separate slots 52-53; the wake is a turn started in the same session at T (107-111, claim working then idle, same claim, session, generation, no relaunch via sameArchitect 176); slot freed only after the committed close (157-159) |
| Sentence 3 (no second admission grant) | sameGrants inside parentWaitRig.held at every reading (one idempotency key of check_admission per issue); after the close 154; P4 161 |
| Sentence 4 (deadline straight to the architect, not via the controller) | no send before T on the test clock: 83-88; one message at or after T: 95 (deadline 271-283); target is the architect's session: 96-98; live-only from the daemon's session: 99-101; no copy on the controller's role topic: 89, 102, 119; still once at 2T: 116-118; the wait ends with reason deadline on the owner attempt, launch and session: endedAtItsTime 285-294 at 103, 120 |
| Sentence 5 (C1's close and P1's passes let the architect ask to close) | before the pass the close is held by the check without a pass (openWhileItsChildIs 248-251); after C1 is done and the pass is published, nothing holds P1 (nothingHolds 257-269 at 140); the same architect (sameArchitect 141) asks through a grant of its own session (126, 142) |
| Sentence 6 (Dispatch commits the close) | 143-153: outcome closed, state closed, disposition verified, P1 done, recorded by the daemon's session that carries the architect's request |
| Sentence 7 (P4 continues while C4 open) | p4Continues (claim working on the first launch, P4 in_progress, C4 triage) and sameLaunch of P4's task at every reading via story.held 191-193; after P2 took the freed slot: 160-163 |
| Run: own work delivered before the wait | parentWaitRig.start (existing file 187-199) then the declaration 60-75 |
| Run: the architect picks T | 60-70 (the wait names the owner attempt and launch and the wake time the architect sent) |
| Run: readings at T and 2T | 94-105 (T), 114-122 (2T) on the test clock, plus 81-92 just before T |

## Reader list (v-parent-wait.list.md)

- Setup: P1 and P4 on separate slots (52-53), team run, binding, exact launch and session preserved (sameLaunch 210-220 with parentWaitStoryLaunchOf 205-208), both children open, one Dispatch, one fake runtime, one injected clock.
- Item 1: the daemon's outbox clock is moved to just before T (81), T (94) and 2T (114); no early notice (86-88), one direct message (95-98), no controller copy (89, 102, 119), wait end (103, 120), statuses, slot, grant and running P4 task at both deadlines (104, 121).
- Item 2: the same trace continues: open-child refusal (129-134), the same C1 closes (138), P1's pass is published (139), the same architect asks to close (141-142), committed verified close (143-153), one admission grant over the whole trace (154 and every reading), P4 on its original launch (162-163).
- P1's pass is also published once before the refusal (124-125): a refusal while the check is still pending would not show the control of sentence 1, since the fault lets a close commit only when nothing but the open child holds P1.

## Controls

| Control | Patch | Local | Build cluster (daemon_test_shard_31, race on) |
|---|---|---|---|
| 1 deadline routed to the controller | existing 1.patch | check-cases 549cb1b base green (logs/treatment-2.log); patched: one failing message, line 97, matches Expect (logs/control-1.log) | ref 9b42a9b (check-cases 57ca850 + patch): FAILED, one failing message at line 97 matching Expect (logs/art-control-1/.../test.log) |
| 2 close ignores open children | existing 2.patch | check-cases dc6e0b0 patched: one failing message, line 130 (answer 200 with state closed), matches Expect (logs/control-2.log) | ref ab43446 (check-cases 57ca850 + patch): FAILED, one failing message at line 130 matching Expect (logs/art-control-2/.../test.log) |

Treatment: local green on check-cases 549cb1b and on origin/main 1f224b4 (logs/main-treatment.log); build cluster PASSED on ref 89eee2a (check-cases 57ca850) in 22.1 s and on ref fe096a3 (origin/main a466d5b) in 21.3 s (logs/art-base-cc, logs/art-base-main).
The two 2-second sleeps (82, 115) are watch windows: the clock stands short of T, or at 2T, while the outbox sweeps every 100 ms; no step waits out T in real time.
Gazelle writes no change (BUILD.bazel globs the test sources; no new dependency). check_targets.py reports no failure on this check's rows.

## Finds

None: every sentence holds on check-cases and on origin/main.
