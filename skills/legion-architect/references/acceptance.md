# Acceptance, the merge and the close

Read the section for your step of `skill://legion-architect`, sections 4 to 7.
Where it says to ask a person, a child's own architect sends the question to the architect above it.

## Retro's result

Retro's output is in `skill://legion-retro`, steps 3 to 5.
When it reports it cannot compute, read or write the pull request body, it has not completed:
answer it on its role topic from the deployment instructions, or open a `dispatch ask` naming the missing instruction.

## Accepting

Only a task whose steps name `acceptance:owner` enters `accepting`.
Read, against the goal, every check and every requirement:

1. where a tester step comes before yours, the tester's handoff: `dispatch handoff-read --issue <issue> --phase test`;

2. `dispatch results --issue <issue>`, the results recorded against the issue's checks: whether a pass stands for each `before_merge` check at the head the step before yours passed;

3. where a reviewer step comes before yours, the reviewer's approval of the head its Legion footer names, never its `commit_id` (`skill://legion-worker/references/merge-gate.md`), and each claim of its prose, against the code at that head;

4. `gh pr view <n> -R <owner>/<repo> --json mergeable,mergeStateStatus`: a `CONFLICTING` head whose checks passed is accepted as any other (*A conflicting head*, below).

- Stacked work, a pull request based on another issue's `legion/<KEY>`: accept it only once that issue has merged and `gh pr view <n> -R <owner>/<repo> --json baseRefName` reads the default branch.
  A `base-merged` notice tells you of that merge, and your prompt's acceptance part gives the whole rule.
  After a change of base, follow `skill://legion-worker/references/conflicts-and-rewrites.md#reintegrating-the-base` for that base while the issue stays in `accepting`.
  For `main`, ask its implementer on its role topic to run checks that need the merged code on an unpushed integration checkout and record each result at the reviewed head with that base commit.
  A retarget or a missing squash ancestor alone requires no pushed merge of `main`.
  Request a pushed merge only on a trigger of that rule, named in your ask.
  Accept the reviewed head, or the head a triggered merge leaves, once the required evidence stands, with no move back for the merge.

- `sign_off` works only in `accepting`, where the Dispatch status reads `needs_review`; your `handoff_complete` there is refused (`ACCEPTANCE_IS_SIGN_OFF`).

- A `catch-up` naming an issue waiting for your acceptance, or its `owner-step`, is its wake: the `phase-finished` may never have reached you.

- `SIGNOFF_CHILD_IN_WORKFLOW` names each issue beneath in the workflow, `verifying` aside: run each to done, then sign off.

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
Then ask the tester (the implementer where no tester step comes before your acceptance) on its role topic for the last round where the parent stands.
Name the children that closed and the checks of the parent that need their code.
That role runs those checks on the head merged with the base tip, in a checkout of its own.
It pushes that merge nowhere and records each result at the head with that base commit.
Nothing moves back for it.
A check that fails there is a defect.
The last round pushes a merge of the base only on a trigger of `skill://legion-worker/references/conflicts-and-rewrites.md#reintegrating-the-base` for that base, named in the request to the implementer.

A child's merge while the parent waits needs no move of its own:
the last round tests them all, and the daemon answers a conflict on its head (*A conflicting head*, below).
If the pull request merged before its last round, move nothing back.
Once the children close:

1. Run each check with no `ci_check` on the default branch and record each result, yourself or by a subagent you dispatch; `wait` for a subagent's report.

2. Read each `ci_check` result in `dispatch results`.

3. Post the results in the acceptance comment, then `sign_off`.

## After your sign-off

The task's steps after your acceptance run, then the merger merges the last step's head under the repository's rules, the retro beside it (before it on a run from before this release) moving no work back; you start none of it.
A person's request after your sign-off is a requirement of this issue: the role that holds the phase makes the `request_backward_move`.
When the merger reports:

- the issue moved back with `request_backward_move`: you start nothing;

- a merge GitHub refuses for a repository setting or an App permission:
  open a `dispatch ask` naming the pull request, the head and GitHub's refusal, and never bypass a rule;

- a required approving review that no reviewer step gave: open a `dispatch ask` naming the base rule.
  Do not wait for a reviewer phase the task does not have;

- a required check that fails on the base too:
  the change does not fail it, so send nothing back; the merger holds the merge with a `WAITING` line naming the check.
  The base's fix is yours to track and to tell the merger of, as "A check that fails on the base" in acceptance-steps.md says.

- a squash into a base other than the default branch:
  tell the implementer of each open pull request of the tree built on that branch whose issue is yours and still in `implementing` to merge that base forward.
  Past `implementing`, the daemon asks for that merge itself (*A conflicting head*, below).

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
