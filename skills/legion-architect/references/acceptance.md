# Acceptance, the merge and the close

Read the section for your step of `skill://legion-architect`, sections 4 to 7.
Where it says to ask a person, a child's own architect sends the question to the architect above it.

## Retro's result

Your `sign_off`, where your acceptance is the last step, else that step's pass, starts the merger and the retro together, or holds a parent before both.
Never message the implementer to start retro.
The retro moves no work back, holds neither merge nor close, and waits for no answer.
A run started before this release keeps its retro before the merge.

Retro's output is in `skill://legion-retro`, steps 3 to 5.
When it reports it cannot compute, read or write the pull request body, it has not completed:
answer it on its role topic from the deployment instructions, or open a `dispatch ask` naming the missing instruction.

## Accepting

Only a task whose steps name `acceptance:owner` enters `accepting`.
Read, against the goal, every check and every requirement (a view's as `skill://legion-architect/references/view.md` says):

1. where a tester step comes before yours, the tester's handoff: `dispatch handoff-read --issue <issue> --phase test`; otherwise the implementer's evidence;

2. `dispatch results --issue <issue>`: whether a pass stands for each `before_merge` check at the head the step before yours passed;

3. where a reviewer step comes before yours, the reviewer's approval of the head its Legion footer names, never its `commit_id` (`skill://legion-worker/references/merge-gate.md`), and each claim of its prose, against the code at that head;

4. `gh pr view <n> -R <owner>/<repo> --json mergeable,mergeStateStatus`: a `CONFLICTING` head whose checks passed is accepted as any other (*A conflicting head*, below).

Accept only when every requirement has a serving check with a current latest result of `pass`, in this issue's Verification document or that of an issue under it on the `child_of` chain.
Read coverage and results as "Reading requirement coverage" in `skill://legion-architect/references/acceptance-steps.md` says.
Count a check of an issue under it only once that issue is `done`, at its final head (`after_merge` results after the merge); until then, hold acceptance.
A view that is another tree's root still proves parts of the parent's requirements with its own checks: count only the parts its `Delivers:` line names.
Count a requirement delivered in parts only when those parts make the whole; name any undelivered part as unmet.
In the acceptance comment, name every requirement and each part with the issue and check that proved it.

- Stacked work, a pull request based on another issue's `legion/<KEY>`: accept it only once that issue has merged and `gh pr view <n> -R <owner>/<repo> --json baseRefName` reads the default branch.
  A `base-merged` notice tells you of that merge; your prompt gives the whole rule.
  Read 4 does not hold for it after a change of base: a `CONFLICTING` head goes back, as your prompt says.

- `sign_off` works only in `accepting`, where the Dispatch status reads `needs_review`; your `handoff_complete` there is refused (`ACCEPTANCE_IS_SIGN_OFF`).

- A `catch-up` naming an issue waiting for your acceptance, or its `owner-step`, is its wake: the `phase-finished` may never have reached you.

- `SIGNOFF_CHILD_IN_WORKFLOW` names each issue beneath in the workflow, `verifying` aside: run each to done, and sign off again yourself only where this issue's pull request has merged.
  Otherwise the daemon holds the parent and brings it back itself.

- A finding ask holds the acceptance: one a worker sent you, or one `dispatch read` lists under `Open asks:` whose question opens `Finding from ` or `Clear defect from `.
  Follow it (`dispatch follow --ask <id>`) and publish its reference to the controller topic.
  Accept only once it is resolved, or carries the controller's reply (`Filed dispatch://` or `Not filed:`):
  a closed issue hides its open questions from the controller.

- No `after_merge` result of this issue is asked here; the production check records it after the merge.

## A parent's head

Accept a parent on its own head, which need not carry its children's merges.
Each check a role runs needs a pass at that head whose observed line names a base commit that carries every child merge that check needs.
Read `ci_check` and `after_merge` checks as for any issue; a check in another repository needs a pass standing since the close of each child it needs, at a commit on the branch that issue's pull request merged into or on its default branch;
a `default_branch` check needs the default branch.
A criterion proven on a deployed system is proven after that child's deploy, as the repository's deploy skill says.
A child's result proves no check of the parent: a child carrying part of a parent's requirement proves it with a check of its own whose `serves` names it.
Nothing builds on the parent's merge, which comes last.
Send the tester no message and move nothing back for a child's merge, move out of the workflow, final close or a conflict during the wait.
For a pass naming an older base commit or none, use `request_backward_move` to `testing`, naming the children whose merges that base lacks; ask for no forward merge.
With no tester step before acceptance, move it to `implementing` instead, with a reason telling the implementer to run those checks on the head merged with the base tip in a checkout of its own, push that merge nowhere, and record the results at the head with that base commit.

If the parent's pull request merged before its children's, move nothing back.
Once the children close, follow "A parent that merged first" in `skill://legion-architect/references/acceptance-steps.md`.

## After your sign-off

Read `skill://legion-architect/references/acceptance-steps.md#after-your-sign-off` when the steps after your acceptance run or the merger reports.

## A conflicting head

A head that conflicts with its base keeps its issue's phase.
Until the task's last step has run, the daemon asks the implementer to merge the base forward only when the next step needs a mergeable head (*The daemon's ask* in `skill://legion-worker/references/conflicts-and-rewrites.md`).
A conflict it does not act on yet is recorded: the task's steps go on at that head, and a reviewer step's approval of it ends its review round.
Once only your step is left, in `accepting`, the conflict waits: accept the head as any other; once the issue enters `merging` the daemon asks the merger to merge the base forward,
and a check the base's newer code breaks is the merger's to fix in that merge too.
When it asks, the daemon tells you once by `checks-red`, naming the phase the issue stays in, the role asked, the head, the base and why; in `implementing` no notice comes.
You start nothing for the merge.

A forward merge after the reviewer's approval asks no new review: in `accepting`, read the head it left and sign it off, and the merger merges that head once the checks the repository requires pass.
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
