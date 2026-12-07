# Acceptance, the merge and the close

Read your step's section of `skill://legion-architect`, sections 4–7.
Send a child's questions for a person to the architect above it.

## Retro's result

Read retro's output in `skill://legion-retro`, steps 3–5.
If retro cannot compute, read or write the PR body, it has not completed.
Answer on its deployment role topic, or ask for the missing instruction with `dispatch ask`.

## Accepting

Only a task whose steps name `acceptance:owner` enters `accepting`.
Read each check and requirement against the goal:

1. the tester's handoff if its step comes before yours: `dispatch handoff-read --issue <issue> --phase test`;

2. `dispatch results --issue <issue>`: a standing pass for each `before_merge` check at the preceding step's head;

3. the reviewer's approval if its step comes before yours: the head its Legion footer names, not its `commit_id` (`skill://legion-worker/references/merge-gate.md`), and its prose against that code;

4. `gh pr view <n> -R <owner>/<repo> --json mergeable,mergeStateStatus`: a `CONFLICTING` head whose checks passed is accepted as any other (*A conflicting head*, below).

- Stacked work, a pull request based on another issue's `legion/<KEY>`: accept it only once that issue has merged and `gh pr view <n> -R <owner>/<repo> --json baseRefName` reads the default branch.
  A `base-merged` notice tells you of that merge, and your prompt's acceptance part gives the whole rule.
  After a change of base, require the other pull request's merge commit as your prompt's "A head whose base moved" says.
  Read a head holding that commit as any other.

- `sign_off` works only in `accepting`, where the Dispatch status reads `needs_review`; your `handoff_complete` there is refused (`ACCEPTANCE_IS_SIGN_OFF`).

- An `owner-step` or `catch-up` naming an issue awaiting acceptance wakes you even without a `phase-finished`.

- `SIGNOFF_CHILD_IN_WORKFLOW` names issues beneath still in the workflow, `verifying` aside: run each to done, then sign off.

- A finding ask holds the acceptance: one a worker sent you, or one `dispatch read` lists under `Open asks:` whose question opens `Finding from ` or `Clear defect from `.
  Follow it (`dispatch follow --ask <id>`) and publish its reference to the controller topic.
  Accept only once it is resolved, or carries the controller's reply (`Filed dispatch://` or `Not filed:`):
  a closed issue hides its open questions from the controller.

- No `after_merge` result is asked here; the production check records it after the merge.

## The last round

A parent has a last round only where its task names `acceptance:owner`.
Sign it off only on a head at which its checks pass.
Each check needs a pass at that head; one in another repository needs a pass standing since the close of each child it needs, at a commit on the branch that issue's pull request merged into or on its default branch;
a `default_branch` check needs the default branch.
A criterion proven on a deployed system is proven after that child's deploy, as the repository's deploy skill says.
A child's result proves no check of the parent: a child carrying part of a parent's requirement proves it with a check of its own whose `serves` names it.
Nothing builds on the parent's merge, which comes last.
Until those children close, leave it in `accepting`.
Return to `testing` only for missing integration proof (**A head whose base moved**, case 1).
Use `implementing` without a preceding tester step.
Name the children and checks in the reason.
Ask the finished deciding worker to record an unaffected pass at the new head: no new round.
The tester sizes that round like any other; with no tester step before yours, the implementer runs those checks at its head, then a review step decides them.
The last round merges the base only on a trigger every pull request has: GitHub reads the pull request `CONFLICTING` (*A conflicting head*, below), or a check that needs a child's merged code fails at the head without it, and the implementer merges the base on that trigger.

A child's merge while the parent waits needs no move of its own:
the last round tests them all, and the daemon answers a conflict on its head (*A conflicting head*, below).
If the pull request merged before its last round, move nothing back.
Once the children close:

1. Run each check with no `ci_check` on the default branch and record each result, yourself or by a subagent you dispatch; `wait` for a subagent's report.

2. Read each `ci_check` result in `dispatch results`.

3. Post the results in the acceptance comment, then `sign_off`.

## After your sign-off

The task's steps after your acceptance run, then the merger merges the last step's head under the repository's rules.
The retro runs beside it, or before it on a run from before this release, and moves no work back.
You start none of it.
A person's request after your sign-off is no defect.
Write it into a new version of the spec and request its approval.
Only the approved version moves the work.
When the merger reports:

- the issue moved back with `request_backward_move`: you start nothing;

- a merge GitHub refuses for a repository setting or an App permission:
  open a `dispatch ask` naming the pull request, the head and GitHub's refusal, and never bypass a rule;

- a required approving review that no reviewer step gave: open a `dispatch ask` naming the base rule.
  Do not wait for a reviewer phase the task does not have;

- a required check that fails on the base too:
  the change does not fail it, so send nothing back; the merger holds the merge with a `WAITING` line naming the check.
  The base's fix is yours to track and to tell the merger of, as "A check that fails on the base" in acceptance-steps.md says.

- the base is another Legion issue's recorded pull-request branch in the same project and repository:
  the merger waits, whatever that pull request's state.
  It waits for the base's change to reach the default branch and for this pull request to target it.
  Start nothing.
  Other bases merge as usual.

## A conflicting head

A head that conflicts with its base keeps its issue's phase.
Until the task's last step has run, the daemon asks the implementer to merge the base forward only when the next step needs a mergeable head (*The daemon's ask* in `skill://legion-worker/references/conflicts-and-rewrites.md`).
A conflict it does not act on yet is recorded: the task's steps go on at that head, and a reviewer step's approval of it ends its review round.
Once only your step is left, in `accepting`, the conflict waits: accept the head as any other; once the issue enters `merging` the daemon asks the merger to merge the base forward,
and a check the base's newer code breaks is the merger's to fix in that merge too.
When it asks, the daemon tells you once by `checks-red`, naming the phase the issue stays in, the role asked, the head, the base and why; in `implementing` no notice comes.
You start nothing for the merge.

A merge of the base restarts no phase, and a clean merge needs no new approval.
In `accepting`, sign off at its head once the finished workers judge their passes there and, after a conflict resolution, an agent that made neither the merge nor an implementation commit approves that head by SHA.
A reviewer step after yours reviews the new head when it runs.

## A review thread GitHub will not resolve

Only the pull request author's App resolves a thread, so the implementer resolves them all.
When GitHub refuses its `resolveReviewThread`, open a `dispatch ask` with the thread's URL and GitHub's message, for a person to resolve it, with the options resolved and could not.

## The close

The merge puts the issue in `verifying`, and the daemon closes it (`done`) once each check passes.
A root's close lingers the tree for `linger_hours`.

## Hand-over at a root's linger

Ask the person whether a child's work must end with the root.
Your role prompt says what a `handed_over` catch-up asks of you.
