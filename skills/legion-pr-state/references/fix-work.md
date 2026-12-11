# Fix work beside a later step

Read this for a fix assignment, a beside-fix notice, `ci-failed`, or a fix/CI hold.
Fix mode remains off until its separate source enables it.
These procedures apply only when the runtime actually assigns a fix or identifies a fix-taking task.
Do not set a switch, start a worker or create a fix merely because this reference exists.

## Assigned implementation

A fix repeats the first implementation step in its own copy beside a later step.
Its task names `Phase: implementing`, failed check, head, CI job, directory and branch.
The issue remains in the later step's phase.
`read_record` exposes that fix and its head. An already-running step can instead receive a beside-fix notice.
An architect receives fix-start only while owning acceptance, including acceptance starting during the fix.
This assigned copy permits no request for isolated work.

1. Read the named job's log. Apply `skill://legion-pr-state/references/red-at-the-head.md`.
2. Use the fix directory for every edit, command, commit, subagent and completion-head read.
   Substitute it wherever another instruction names `$LEGION_WORKSPACE`.
   Write nothing in the shared copy while another task step works there.
3. Until the fix ends, push only its named `legion-beside` branch, including during update rounds.
4. Treat `Fix it in this step.` and `It is part of your fix.` as assignments of the named failures.
   Add reported beside-step failures and commits to the existing fix. Assign no duplicate repair.
5. If a base merge was already owed, make it first in the fix copy.
   Include it in the fix's end push. Push no merge from the shared task copy.
   While the fix holds that branch, new merge-forward asks and `checks-red` assignments do not arrive.
6. Before the one task-branch end push, fetch the current task head.
   Use the supplied take commands to place beside-step commits unchanged beneath the fix's own commits.
   Rebase only the fix's own commits. Its own pushed fix-branch commits can change before this end push.
   Never rebase, describe or squash another step's original commit.
   Where needed, duplicate an unpushed reported commit into the fix copy with the supplied `jj duplicate --insert-before @` command.
7. Push the integrated fix to the task branch once, at its end.
   Write the full `implement` handoff with that pushed fix-copy head, then complete.

A fix with only outside failures makes no commit.
Wait for its permitted rerun to settle under the red-head procedure.
If no beside step contributed a commit, complete at the fix's start head.
Repeat its preserved `redAtTheHead` evidence in the full handoff.
A request to return before the fix's own step ends the fix failed and returns the task there.
Otherwise completion ends the fix, whatever phase the issue displays.
Legion selects the next work after the task's running steps end.

## A step beside the fix

Continue the assigned step at its start PR head. Record results and handoff head there, not at an own-branch commit.
The notice's branch and push command replace the ordinary task-branch recipe until the step ends.
Report the branch and every contributed commit id. Do not create a PR or inspect PR checks for that beside branch.
If GitHub refuses the push, push nothing else. Report each commit id and the refusal.
Use that branch in update rounds too. After a replacement pod, fetch its named pushed branch before resuming.
A fix still reading its job can receive an explicit no-push instruction. Obey it.

Leave the fix's named failure and job to the fix. Do not rerun its job or fail your report solely for it.
A tester pushes its red test only to its named beside branch. The fix makes that test pass without weakening it.
A failure beside the fix ends the step and holds the task until the fix ends.
A return to the fix's own step gives that report to the running fix.
Legion then chooses an earlier return, reruns the later steps or retains their results.
A resumed step reads its new task, fix report and reason at the task head.
Take retained reported commits that are absent from that head unchanged before normal pushes resume.
Delete none of these branches. Legion retains them until no task step can run again, including after stops or fix failure.

## Review and acceptance beside a fix

The reviewer decides at its step-start PR head, even after the fix's end push moves the PR.
Its review `commit_id`, footer and handoff identify that reviewed head.
The fix's push asks for no new round by itself. The next review reads through the fix from this agent's own baseline.

The fix owns its named check and the job identified by that check's `ci_check`.
That check's `no` and that job's red do not hold reviewer approval or architect acceptance.
Resolve any required aggregate into prerequisites.
An aggregate red is exempt only when the fix's job alone explains it and all other prerequisites succeeded or skipped.
Every other check and every goal requirement remains required.
The owner reads the beside reviewer's approval at its step-start head under this exception.
Acceptance work changing no file pushes nothing. Other acceptance work uses only its explicitly named beside branch.
The task still waits before retro for the fix to end and each CI-run check to pass at the task head.
Repository-required checks, including that job and aggregate, must be green before merge.

## Holds, failure and settlement

A fix-taking task can wait before retro for a running fix (`fix_running`) or CI (`ci_at_head`).
`heldBy` identifies checks and heads, not necessarily child issues.
Parents also wait for their needed children. Retro starts only after every applicable hold clears.
These holds ask no action of the architect.
Opening a missing PR after the final implementation step need not clear either hold.
An accepted ancestor held here can move back for a child only as its hold permits.
A task that takes no fix gets neither of these new holds.
Only a no-fix task without reviewer or owner acceptance can leave unsettled or unreadable CI solely to the base gate.
Retry or escalation cannot release them (`FIX_RUNNING`, `CI_PENDING`). A root `todo` also leaves them intact.
Only the fix moves a fix-held task back. During a CI hold, the owner can return or stop it where stops are allowed.
A task without implementation stops on an end failure or an impossible merger return instead of inventing an implementation step.
Its `task-stopped` reason names the failed check and head, or the merger's return reason.

A failed check opens at most one fix per check/head when an implementation step exists.
After that fix, `ci-failed` arrives once for that check/head and explains why no new fix can open.
Without a tester or reviewer to report a misnamed check, the pre-retro hold tells the architect its name.
Decide with the person whether to return the task or stop it where allowed.
A fix claim's `worker-died` means the fix ended and holds nothing. Keep its named work branches.
Do not retry it as a held phase. If the failure remains at task end, an authorized backward move restarts implementation.
A stop that ends a fix sends one task-stopped notice even to the stopping architect. It names retained branches.

Settlements report GitHub conclusions.
A state-change prompt names no verdict. Wait for it if needed, then read ordinary `dispatch results`.
Neither assigns another repair nor proves a pass. A report naming Legion's next act asks nothing further now.
During retro or merging, a new red starts no fix or pre-retro hold. The merger decides it under its ordinary procedure.
Retro reruns no job, returns no work and waits for no repair.
