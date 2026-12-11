# Work without a pull request

Read this when the enabled runtime assigns a task without a pull request.
Public registration currently retains its missing-implementer and ordering refusals.
This reference does not enable no-pull-request tasks, owner execution or fresh acceptance.

## Read and prove the named work

Use `Task text:`, the assigned working copy, and the earlier step reports at their accepted versions.
Read `skill://legion-pr-state/references/step-protocol.md` for that report selection.
Compare the default branch with the exact reviewed head when there is no pull-request diff.
Use the task's named evidence instead of an absent pull-request body.
No PR, GitHub approval or CI run can be invented to complete the reading.
Fixes still belong to this issue's team through its permitted work route.
Heavy work follows the deployment's heavy-work policy, not an assumed pull-request CI route.

A tester drives the named surface whether or not its task has an implementation step.
Read the latest preceding implementation report first, when one exists.
Without one, `implementerProof` explains that nothing was judged and uses `verified` for that empty judgment only.
That does not pass any behaviour check.
A missing real surface is not proof. Report what could not be driven and what evidence remains absent.
Use the pushed `@-` read before testing as the handoff head, never unpushed `@` or a later workspace head.

A reviewer reads the named work, its reports and the same requirements and review lenses.
Use its own `Last reviewed commit` when valid, otherwise the whole default-branch-to-head change.
GitHub submission, thread-resolution, body and merge instructions apply only where a pull request exists.
The no-PR review handoff holds `head`, the `approved` or `changes_requested` decision and the review body.
Keep the security answers, smaller findings and check gaps in that body.
Then report with `handoff_complete`, summary, pass/fail verdict and the explicit reviewed commit.
Do not infer that commit from the handoff or a moving workspace.
Its failure counts a review round. An owner review failure does not.

Fresh acceptance reads preceding test handoffs and versioned review handoffs, not a fabricated GitHub approval.
Its canonical role and protocol templates define its independent reading and completion.
A fresh acceptance never calls the owner's `sign_off`.
Only last-position acceptance reads the finished whole. A later step can still change it.
Use `acceptance:owner` last when the owner must read the completed whole itself.

## Results and close

Use `skill://legion-pr-state/references/check-results.md` for check placement and independence.
A diagnostic `--at` read creates no required head or standing pass.
A `ci_check` with `no_head` cannot pass. Send its unsuitable wording to the architect.
Never replace that check with a manually recorded CI result.
Write a pull-request Checks block only when that pull request exists.
An absent check is a reported gap, not permission to claim unobserved behaviour.

The enabled runtime decides whether a task has a pull request when its last step passes.
Without one, it runs retro and completes the task when retro ends. It performs no merge.
With one, it follows the ordinary merge route regardless of which steps were listed.
A no-PR close opens no production check. Do not invent after-merge evidence for that close.
A child's close, not necessarily a merge, satisfies child-ordering conditions.
The parent still requires its own acceptance and evidence where its plan requires them.
A no-PR root's completed retro releases its Dispatch claim through the supported close route.

## Retro evidence

Read `skill://legion-retro` for the report and no-return procedure.
Read the last step's reported commit. If none exists, do not invent a `Handoff commit:`.
Read every tester report, and a versioned review verdict where GitHub did not decide review.
List each result-recording step's role, check and result rather than assuming implementer and tester.
The unresolved-bot sweep and body update apply only with a pull request.
Without one, compare the unchanged workspace with the reviewed head.
Use the task, reports and default-branch diff for fresh readers.
Omit production-check, carrier and runner message fields where no production check opens.
A missing pass is a defect to report through the canonical retro route. Retro returns no work.
