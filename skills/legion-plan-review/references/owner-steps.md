# The owner's steps

Read this for an owner-step notice, an enabled owner review, or a retro assigned to the owner.
General owner execution remains staged. Only the existing `acceptance:owner` path is currently available.
Do not invent `complete_step` support when the loaded tool does not provide it.
Fresh acceptance is a different agent and never uses owner sign-off.

## Assignment and credential

An enabled `owner`-keyed step belongs to the issue's own architect, not an ancestor architect.
Legion starts no worker for it. `owner-step.reason` supplies the worker-equivalent task.
`ownerStep` supplies its task, step and run identity. Retro has step 0 and no role.
The owner uses its own session and model. A role declaring another model cannot be an owner step.

The owner's slot must hold the step role's GitHub App before the notice is delivered.
Implementation uses the implement App. Review uses the review App.
The owner's retro uses the last owned implementation step's App.
Where credentials cannot be identified, only work using the owner's current App can begin immediately.
Do not borrow an App or submit a second approval under another identity.

Legion restores the owner's App after the assignment ends.
A lingering process defers that restore until launch. A newer different-App assignment takes precedence.
Subsequent notices wait for the required restore. Do not act under a stale credential.

Do the step as its role's worker would. Load that role's skills and required documents.
For an assigned task without a pull request, also read `skill://legion-pr-state/references/no-pull-request.md`.
The architect and its subagents can change code during that owned step or a daemon-requested base merge.
Outside those exceptions, leave repository mutations to phase workers.
An update round's generic commit-and-push instructions create no extra code-writing assignment.
A built-in owned implementer still needs its open pull request before completing.
On `pull-request-missing`, open it yourself only when that implementation step is yours.
Otherwise tell the actual implementation agent. Route `pr-closed-unmerged` work to that same assigned agent.

## Completion after enablement

1. Read the current notice and record. Use no stale `ownerStep` identity.
2. Write any required plan, implement, test or review handoff first.
3. Call `complete_step` with `issue`, `task`, `run`, `step` and `summary` from that assignment.
   Omit task/run only if the loaded tool can derive them from the newest matching notice shown this session.
4. Supply the role's verdict. Supply `return_to` only on failure.
5. For reviewer, acceptance or custom review, give the exact reviewed `commit`.
   It is a 40-character lowercase hexadecimal SHA, never a later workspace read.

Invalid commit shapes send no report. A refusal records nothing.
`NOT_THE_OWNER` and `OWNER_STEP_NOT_RUNNING` identify an ownership or current-place mismatch.
Read the named current place and agent before correcting the call.
An owner review writes a review handoff with `approved` or `changes_requested` matching its pass or fail.
Its `complete_step` verdict decides the step. Its GitHub review alone does not.
Still submit any approving GitHub review required by repository rules or a post-merge approval request.
Read checks yourself before passing an owned review.

Owner acceptance retains `sign_off` and `request_backward_move`.
After generalized completion is enabled, `complete_step` pass/fail can express those same decisions.
A failure returns to its named earlier step, else the first earlier implementation step.
With neither, the task stops for the owner's decision.
After a reported forward merge, use its retold head for `commit` wherever the loaded operation requires it.
Never infer a review or acceptance commit from a moving workspace.

## Repeated notices and failures

Read the current phase and task on each repeated `owner-step`.
A catch-up can repeat an unheard step after launch, hand-over, silence, released-pod backstop or acceptance repair.
A released-pod backstop applies to the architect only during its own step, acceptance or retro.
That work retains the worker's default one-hour event-only backstop until the separate declared-wait cutover.
A session already told receives no duplicate unless its claim failed since. Another pending notice also prevents duplication.
If catch-up names an assignment but sends no new notice, read the earlier notice in this session.
Catch-up acceptance includes owner acceptance or legacy owner work, not fresh-agent acceptance.
A carried assignment resumes through its actual agent or its new owner's notice.

The owner-step notice waits for its own architect while that claim cannot act.
It does not become an ancestor's step. Existing superior sign-off/backward-move authority remains separate.
An owner that fails during its own step or retro is started again at each failure.
Do not stop it merely for that failure. A cause that persists at every start needs a stop or permitted park decision.
A `PLAN_NOT_TAKEN` refusal can require a park decision instead of a stopped-task restart.
A done issue's owner retro ends at its bound. Do not stop or park it for failure.
Read `skill://legion-pr-state/references/owner-recovery.md` before a persistent owner-failure decision.

## Base merges and retro

Use `skill://legion-pr-state/references/merge-the-base.md` for every base-merge trigger and evidence decision.
CI and pre-merging merge requests go to the task's selected implementation agent, including an enabled owner agent.
That is the last implementation step at or before the current place, else the last such step.
While its request stands, an owner uses the implement App and receives no conflicting different-App assignment.
An owner working another current step cannot complete, sign off or return that step through the merge hold.
`OWNER_STEP_WAITS_FOR_MERGE_FORWARD` requires the retold step at the resulting head.
The owner implementation step and owner retro retain their permitted completion paths.
A merge-maker does not wait for a separate landed notice addressed to itself.
A post-merge owner-review request waits for the review App and any approval that the repository requires at that head.
It is the one forward message where the owner also works the current step.
The merge ask ends on its merge, PR close/merge, implementation entry, leave, hold, reset, adoption or a newer ask to another agent.
A lost merge/review assignment requires its recorded recovery. Do not substitute yourself for another failed agent.

The last implementation-type agent does retro as that role after generalized retro ownership is enabled.
The owner does it if no implementation step exists, or if that last step is the owner's.
Read `skill://legion-retro`. Report owner retro with `complete_step`, step 0, `plan_rating` and `plan_reason`.
The same responsibility remains after close where Legion assigns an after-close retro.
When that retro says to tell the architect, the owner acts on the finding itself.
Retro commits nothing, returns no work and waits for no evidence repair.
