# For the next head (Verification v15), from the reviewer's 764dd361 findings (PR comment 8057433715)
- P1: the delivery reconcile's repair deadlines still shrink under DISPATCH_PERIOD_CAP. c-owning's control "DISPATCH_PERIOD_CAP also shortens the CI reconcile's pass timeout" covers only cireconcile; read the head's fix and whether Dispatch's period-cap target asserts the delivery reconcile too.
- A4: tagged runs never check the account read. c-switch needs "each connection of each run's process ... in that run's account", and its control is "calloutd places a run's process in another run's account fails the account read every time". Run that control against both builds.
- A5: reduced-grant control passes exist only for the reach-back Job. Read the control runs' grants in the report lines.
- A9: report lines must carry readiness read counts with first and last times, and each start's begin and end times (c-switch's readiness and floor conditions). Check every untagged run's report on the hubs v15 names.
- T8 (open at 764dd361): naming judgments read only the output a start wrote before the stop signal.

# Pending spec v11 / Verification v16 (architect, 2026-12-25 08:48; not the bar until approved)
- The audit covers three processes: webhook listener, listener beside Dispatch, Dispatch's server. The reach-back Job is gone (production runs none since agent-infra 560c6fb3bc, #14984).
- Controls that drove the reach-back Job need new targets or are dropped: audit-wrong-account (reach-back first hub), switch-ensure-create (reach-back empty hub), and the reach-back reduced-grant control runs (A5).
- Per-merge set: six targets (three processes x first hub and empty hub), bound in series at 270 s (6 x 45 s). Times come from our ci attempt where it ran all six, else from a builds Job of only the six.
- A ci that fails only by the 20-minute 'Build and test' timeout is no red job; a build or test failure of this change is (INFRA-8494's ruling 23c59f39).

# Verification v17 (published) and v18 (pending approval; architect 09:36)
- c-list v17: if the newest ci attempt at HEAD didn't execute all six per-merge targets, run the six together in one builds Job (--bazel) and keep log and bep.json; each <= 45 s, total <= 270 s; read the first ci attempts of the newest five other PRs that change internal/bus (after #11787) from GitHub's job steps (run, job id, how Build and test ended); PR body records them.
- c-list v18 (pending): any failed build action, FAILED/TIMEOUT test or OOM kill in the attempt fails it; excused only where builds Jobs of one size at HEAD and BASE give the same status and the same non-empty failed cases, never for requires-docker; a timed-out attempt only shows how many selected tests ran; the six's Job runs with --cpus 4, and each of the six that ci ran is held to 45 s there too.
- c-owning v17/v18: one builds Job per Bazel package with all its listed targets (bin/pkgjob); a target with no result there runs alone (v18; v17 also reruns failed ones); FAILED or TIMEOUT counts except as the check states.

# Verification v19: the APPROVED bar for the next head (spec v12, plan v33; architect 09:43)
- c-list: the six's builds Job (when the newest ci attempt didn't execute all six) runs with --bazel --cpus 4.
- c-list: NO attempt of a ci run at HEAD may record a failed build action, a FAILED/TIMEOUT test or an OOM kill, except:
  (a) main's: not requires-docker, and builds Jobs of one size at HEAD and at BASE give the same status and the same non-empty failed cases (keep both logs; name it in the PR body);
  (b) the architect's review on the issue attributes it from the attempt's log to an outside cause (runner/download failure, memory kill from the selection's size, main's flaky test), and the failed build builds or the target (not requires-docker) passes alone three times in builds Jobs at HEAD.
- c-list: the latest attempt's Build and test step succeeded, failed only on excused targets, or ended only by its timeout (then the PR body gives how many selected tests ran, and c-list claims nothing about the rest).
- c-list: each of the six executed and PASSED in the latest attempt (if it ran all six), else in the --cpus 4 Job; each <= 45 s and <= 270 s in series; each of the six that any ci attempt at HEAD ran took <= 45 s there.
- c-owning: one builds Job per Bazel package (bin/pkgjob); only a target with NO result there runs alone. A FAILED/TIMEOUT fails the check unless the same package Job at BASE, in up to three runs, gives the same result (same non-empty failed cases, or a timeout), or the architect's review names an outside cause and the target passes alone three times.

# Verification v21 (approved bar; spec v14, plan v36): only c-messages changed since v19
- Each missing-alone run in which the process serves while a non-copied store is missing: the report line counts at least two lines naming the store between that start's serving point and its stop.
- The listeners' private-projects refresh and Dispatch's stream presence: fake-clock unit tests, one builds Job each, labels in the PR body.
- Control: one of the four old once-only waits logs once -> its proof fails (Dispatch's private-projects writer, the listeners' agent registry: the audit run on the hub lacking that store; the other two: their unit test).
- Audit layout since 4fbaa5d0: one test per target (internal/storeaudit/targets.bzl); mkctl-targets.py and headlist.py read it.
- Verification v22 (architect 10:42, being published): the webhook listener's session relays also repeat the line for a missing ENVOY_CI_COPIES (once per process, at least every 60 s); c-messages' two-line count has no exception for that run; the control names that fifth site.

# Verification v22 (APPROVED bar; spec v15, plan v37; architect 10:45): only c-messages changed since v21
- Two-line count, no exception: covers the webhook listener's run on the hub lacking ENVOY_CI_COPIES.
- Third fake-clock unit test: the session relays' repeat is per process: two waiting sessions give one line per 60 s; a reference unresolved for another reason gives none.
- Controls: a build in which each session repeats fails that test; the session relays logging once is the fifth site of the once-only control (webhook listener's ENVOY_CI_COPIES missing-alone run fails).
- c-messages unit-test labels to run (LABELS_EXTRA of fullrun.sh): private-projects refresh, stream presence, session relays; labels from the PR body.

# To verify at the next head: T9-T20 (comments 61d4a43b, a91435c1). Also at that head, from the report lines: zero readiness reads, floors (began/ended per start), KV_envoy_merge_state and KV_envoy_webhook_redelivery present before the first hub's Apply, SKIPs of reduced-grant runs and their reason.
- Architect's rulings (10:51): T9-T17 and T19 stand (T17: use the uncapped interval). T18 needs no fix (accepted gap, INFRA-8494's architect in ad9fbf80); reopen only with a call shown held in that gap for longer. T20: a test that each of the two binaries logs its cap at start; no per-call-site period test (the reviewer reads those in the diff).
- Controls to run for these at the next head: T10 (storeaudit binary exits 1 at start -> tagged applied/empty targets fail), T11 (no readiness reads -> fail), T12 (floor lines deleted -> fail), T9 (first hub's before-set lacks merge_state -> fail), T13 (violations reader blind -> fail), T15/T16 cap tests, T20 (logPeriodCap call deleted -> fail).

# From the reviewer's 4fbaa5d0 findings (PR comment 8064201803), confirmed in source where marked
- [confirmed] An untagged run's `periodic_tasks` is the register's list, not something observed (run_test.go:495: `case b != storeaudit: out = append(out, task)`). Do NOT take it as proof that a task ran. For c-switch's "each periodic task and event that the run with them drove driven too", judge from requests the servers saw (`requested`), the process's own output or the outbox/binds, in BOTH runs of the added-settings pair.
- Events: ciCopyReference, claimRole and outboxAttempted return a text when they fail; read the event's text, not only its name before the colon.
- Control to add: Dispatch run without the added settings skips its private-projects writer -> the added-settings target must fail.
- Count-for-time class (their finding 2, with T15, T16): self-health restart with a cap that doesn't divide 30 s (try 29 s and 7 s), the window's 3 unknown-mergeable re-reads, the outbox's attempt-10 line.
- A `-test.run` that matches nothing passes: check each audit target's test.log names its own test.

# Bar: spec v16 + Verification v22 (plan v38; architect 11:07). Rulings: comment 799baa90
- Reduced grant: for an absent store it keeps only what release-r.json needs; a line naming a later store with the refusal counts as naming it. No audit run can show this while the two lists are the same: confirm the UNIT ROW exists (a refused read of such a store passes; a run that names it nowhere fails) and run a control that removes the rule -> the row fails. (This replaces the reviewer's `neededStores` suggestion.)
- A limit counted in passes is scaled once: ceil(count * uncapped / capped). T16 included (supersedes "count time"). Check with caps that don't divide the period: 7 s, 29 s.
- A cap below 2 s is refused (was 1 s): check 1s, 1.9s refused and 2s accepted, both binaries, and that the settings docs say 2s.

# Bar: spec v17 + Verification v24 (plan v40; architect 11:27 and 11:29)
- Nine per-merge targets (first hub, empty hub, and missing-alone: webhook listener/KV_envoy_merge_state, listener beside Dispatch/KV_legion_agents, Dispatch/KV_envoy_webhook_redelivery; untagged, release's grant): each <= 45 s, <= 405 s in series. One Job of the nine: --bazel --cpus 4 (bin/pkgjob).
- c-switch/c-messages: group Jobs (bin/auditjob, bin/auditgroups.py, bin/splitlogs.py): --sh, bazelisk on PATH, --nocache_test_results --local_test_jobs=1 --build_event_json_file. No result -> alone. FAILED/TIMEOUT fails unless the architect's review names an outside cause and it passes alone three times.
- switch-ensure-create now fails the three per-merge missing-alone targets; its scratch commit has no start-reordering hunk (checked: kv_ensure.go only).
- Once-only controls: fewer than two lines.
- New c-list control: the register no longer lists KV_legion_agents as needed by the listener beside Dispatch, generated files brought into line -> the small test of the runs (storeaudit_test) fails and names the run that is gone.

# Candidate heads after 267247b8 (12:30Z): bb6e31b1 (r5-head-2, my T21-T24 in comment 6208124a), 7fac399b (r5-head-3: bb6e31b1 + #13661's bazel/casecap fix; reaches c-list's inventory check and bazel/casecap tests only)
- Reviewer's points on reading reports (PR comment 8066128057): naming_lines_after_serving is 0 in every run that is no missing-alone run, whatever its lines; the per-merge runs without KV_legion_agents and KV_envoy_webhook_redelivery say "may stop" though the judge requires them to serve; a passing first-hub pair does NOT show that Dispatch's CI reconcile pass or its CI verification read ran without the added settings: look for those in the untagged run's output or requests before passing c-switch's "driven too" condition.
- T21-T24 to verify at the pushed head; T22 control: storeaudit and untagged builds that panic after connecting (empty hub, start 2) -> fail.
- New controls by rule: bin/newctl.py HEAD OUT; carried ones: ctl-index.txt (s10 copies) with bin/rebase-ctl.sh, then bin/carry.py. Pushed at bb6e31b1: scratch/INFRA-9444-tester-tr12-controls. Pod has 2 CPUs: run at most 8 runner clients at once.

# Next head after ab751eb8 (Verification v26, plan v43)
- The push touches internal/storeaudit's test files and BUILD.bazel (no Postgres for shard_16, 20, 93, 111) and deletes two envoyboundary:allow lines in internal/dispatch/delivery/window_repair.go.
- Run there: c-switch and c-messages (all audit targets), c-list whole (nine through bin/ninejob; inventory at HEAD and HEAD2 on the native class), code_rules_vet, c-owning's packages internal/storeaudit and internal/dispatch/delivery, c-scope, and the 70 controls held back (audit, delivery, code_rules_vet).
- Carry, with an independent reader and the commit's git show: c-rows (1) and (2), c-apply-wait, c-owning's other 26 packages, and the 18 controls outside the audit.
- c-messages: the storeaudit run without KV_legion_agents stops looking for the serving point at its first naming line; read the untagged run (reviewer).
