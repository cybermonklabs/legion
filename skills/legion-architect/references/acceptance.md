# Acceptance, the merge and the close

Read the section for your step of `skill://legion-architect`, sections 4 to 7.
Where it says to ask a person, a child's own architect sends the question to the architect above it.

## Retro's result

Retro's output is in `skill://legion-retro`, steps 3 to 5.
Retro stays in its phase if it cannot compute, read or write the pull request body.
Diagnose the command with retro. Use the deployment instructions to fix the procedure, and ask only for a permission or decision the tree cannot supply.
Send the fix on retro's role topic so it can finish.

## Accepting

Only a task whose steps name `acceptance:owner` enters `accepting`.
Read, against the goal, every check and every requirement:

1. where a tester step comes before your acceptance, the tester's handoff: `dispatch handoff-read --issue <issue> --phase test`;

2. `dispatch results --issue <issue>`: whether a pass stands for each `before_merge` check at the head the step before your acceptance passed;

3. where a reviewer step comes before your acceptance, the reviewer's approval of the head its Legion footer names, never its `commit_id` (`skill://legion-worker/references/merge-gate.md`), and each claim of its prose, against the code at that head;

4. `gh pr view <n> -R <owner>/<repo> --json mergeable,mergeStateStatus`: a `CONFLICTING` head whose checks passed is accepted as any other (*A conflicting head*, below).

- Stacked work, a pull request based on another issue's `legion/<KEY>`: accept it only once that issue has merged and `gh pr view <n> -R <owner>/<repo> --json baseRefName` reads the default branch.
  A `base-merged` notice tells you of that merge, and your prompt's acceptance part gives the whole rule.
  Read 4 does not hold for it after a change of base: a `CONFLICTING` head goes back, as your prompt says.

- `sign_off` works only in `accepting`, where the Dispatch status reads `needs_review`; your `handoff_complete` there is refused (`ACCEPTANCE_IS_SIGN_OFF`).

- A `catch-up` whose `reason` names an issue waiting for your acceptance is its wake: the `phase-finished` may never have reached you.

- `SIGNOFF_CHILD_IN_WORKFLOW` names each issue beneath still in the workflow: run each to done, and sign off again.

- A finding ask holds the acceptance: one a worker sent you, or one `dispatch read` lists under `Open asks:` whose question opens `Finding from ` or `Clear defect from `.
  Follow it (`dispatch follow --ask <id>`) and publish its reference to the controller topic.
  Accept only once it is resolved, or carries the controller's reply (`Filed dispatch://` or `Not filed:`):
  a closed issue hides its open questions from the controller.

- No `after_merge` result is asked here; the production check records it after the close.

## The last round

A parent has a last round only where its task names `acceptance:owner`.
Sign it off only on a head at which its checks pass.
Each check needs a pass at that head; one in another repository needs a pass standing since the close of each child it needs, at a commit on the branch that issue's pull request merged into or on its default branch;
a `default_branch` check needs the default branch.
A criterion proven on a deployed system is proven after that child's deploy, as the repository's deploy skill says.
A child's result proves no check of the parent: a child carrying part of a parent's requirement proves it with a check of its own whose `serves` names it.
Nothing builds on the parent's merge, which comes last.
Until those children close, leave the issue in `accepting`.
Then start the last round: `request_backward_move` to `testing`, or to `implementing` where no tester step comes before your acceptance, its reason naming the children that closed and the checks of the parent that need their code.
The tester sizes that round like any other; with no tester step before your acceptance, the implementer's evidence for those checks at its head is the round.
The last round merges the base only on a trigger every pull request has: GitHub reads the pull request `CONFLICTING` (*A conflicting head*, below), or a check that needs a child's merged code fails at the head without it, and the implementer merges the base on that trigger.

A child's merge while the parent waits needs no move of its own:
the last round tests them all, and the daemon answers a conflict on its head (*A conflicting head*, below).
If the pull request merged before its last round, move nothing back. Once the children close:

1. Run each check with no `ci_check` on the default branch and record each result, yourself or by a subagent you dispatch; `wait` for a subagent's report.
2. Read each `ci_check` result in `dispatch results`.
3. Post the results in the acceptance comment, then `sign_off`.

## After your sign-off

The steps after your acceptance in the task run, then retro, then the merger merges the last step's head under the repository's rules; you start none of it.
A person's request after your sign-off is a requirement of this issue: the role that holds the phase makes the `request_backward_move`.
When the merger reports:

- the issue moved back with `request_backward_move`: you start nothing;

- a merge GitHub refuses: check the rule and the refusal at that head. Arrange the fix the tree can make.
  Open a `dispatch ask` only for a specific repository setting or App permission a person must change. Do not bypass a rule.

- a required approving review that no task step gave: a missing reviewer phase will not start.
  Arrange the eligible review for that head or correct the plan. Ask a person only if the rule requires that person's review.

- a required check that fails on the base too: the change is not the cause, and returning it will not fix the check.
  Track and fix the failure on the base, then tell the merger. See "A check that fails on the base" in acceptance-steps.md.
  The required result can still hold the merge; the merger's `WAITING` line names it after the available work is done.

- a squash into a base other than the default branch:
  tell the implementer of each open pull request of the tree built on that branch whose issue is yours and still in `implementing` to merge that base forward.
  Past `implementing`, the daemon asks for that merge itself (*A conflicting head*, below).

## A conflicting head

A head that conflicts with its base keeps the issue in its phase.
Until the task's last step has run, the daemon asks the implementer to merge the base forward only when the next step needs a mergeable head (*The daemon's ask* in `skill://legion-worker/references/conflicts-and-rewrites.md`).
A conflict it does not act on yet is recorded: the task's steps go on at that head, and a reviewer step's approval of it ends its review round.
Once every step has run, in `retro` or in `accepting` with no step after yours, the conflict waits, so accept the head as any other; once the issue enters `merging` the daemon asks the merger to merge the base forward,
and a check the base's newer code breaks is the merger's to fix in that merge too.
When it asks, the daemon tells you once by `checks-red`, naming the phase the issue stays in, the role asked, the head, the base and why; in `implementing` no notice comes.
You start nothing for the merge.

A forward merge after the reviewer's approval asks no new review: in `accepting`, read the head it left and sign it off with no wait for a new approval, and the merger merges that head once the checks the repository requires pass.
A reviewer step after yours reviews the new head when it runs.

## A review thread GitHub will not resolve

The pull request author's App can resolve a thread, so the implementer resolves the threads.
If GitHub refuses `resolveReviewThread`, read its message and fix what the implementer can, such as the thread ID or its state.
If only a person can resolve it, open a `dispatch ask` with the thread's URL and GitHub's message. Use the options resolved and could not.

## The close

The merge closes the issue (`done`).
A root's close lingers the tree for `linger_hours`.

## Hand-over at a root's linger

Ask the person whether a child's work must end with the root.
Your role prompt says what a `handed_over` catch-up asks of you.
