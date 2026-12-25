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
