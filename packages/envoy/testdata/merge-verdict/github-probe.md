# GitHub merge verdict probe

Run this check only on a repository authorized for disposal.
It does not deploy the candidate, install Apps, push branches, or change or restore rules.
The operator supplies the actual main-built Dispatch, listener and merge-window images, equivalently scoped identities with no bypass, and a disposable repository that can exercise the routes of the profile it judges.
Keep the authorization and the image-build and deployment records with the results.
Restore and read back the scratch rules even if a check fails.

The trusted runner sets `GITHUB_PROBE_DISPOSABLE_REPO` to the authorized `owner/name` and `GITHUB_PROBE_PRODUCTION_REPOS` to a nonempty JSON array of every production `owner/name` it must exclude.
The probe requires both values even in fixture mode, where the runner uses neutral repository names.
It checks the exclusion list without regard to case and checks the candidate's repository identity.
It never accepts `cybermonklabs/legion` as the disposable repository, compared without regard to case, even when the exclusion list omits it.

```
probe=packages/envoy/testdata/merge-verdict/github-probe.sh
export GITHUB_PROBE_DISPOSABLE_REPO=example-org/disposable
export GITHUB_PROBE_PRODUCTION_REPOS='["example-org/production"]'
bash "$probe" --repo "$GITHUB_PROBE_DISPOSABLE_REPO" --profile legion --candidate candidate.json --record evidence-dir
```

`--profile` selects the rules that the judge reads, and judging requires it:

- `legion` has the rules of Legion's cutover: the required checks are `ci` from its App, `merge-bot` from App 5341240 and `merge-window` from App 5341305, and no target has a merge queue.
  The judge refuses a target that lacks one of the three, requires `ci` from no App, requires `merge-bot` or `merge-window` from another App, or requires any other check, such as `ci-ok`.
  The candidate's posting identity (`actor_app_ids.post`) must be App 5341240, so the judged `merge-bot` is the one that identity posts.
  It runs every arm but `queue`, and records `queue` as not applicable, with its reason.
  It needs no `enqueue` actor and no `native` route, and refuses an `enqueue` actor.
- `queue` is for a repository that holds a merge queue: it needs both the `bot` and `native` routes and the `enqueue` actor, and runs every arm.

`evidence.json` records the profile under `profile`, and the judge refuses evidence of another profile or of none.
A pass names the profile, and on `legion` names the `queue` arm as not applicable with its reason.

`candidate.json` names the repository and numeric GitHub repository ID, authorization link, exact source commit, image digests (`dispatch`, `listener`, `window`), `actors` and their `actor_app_ids`, target profiles under `rules`, and every serving route under `routes`.
The actor keys are `read`, `stage`, `post` and `merge`, and on the profile `queue` also `enqueue`; their values are GitHub App bot logins and numeric App IDs, respectively.
A target profile contains the generic approval count (`approvals`), code-owner rule flag (`codeowners`), required context names with their producing App IDs (`checks`), and queue rule flag (`queue`).
Under `effective_rules`, list the complete intended GitHub branch rules, including every parameter, with the three ruleset source fields omitted and the rule objects sorted by their canonical JSON encoding.
Under `bypass_actors`, list the intended applicable bypass entries, sorted by the same encoding; no entry can grant a candidate App bypass.
A route names its authorized webhook `source`, numeric `app_id`, image role, disposable candidate Dispatch URL, and `deployment_id` for the deployment from which the operator reads its listener and database evidence.
Do not include tokens in these files.

Use separate scratch targets for squash, native queue and zero generic approvals; the profile `legion` has no native queue target.
On the profile `queue`, make the ordinary and wrong-App negatives at a fixed head and base, with all other required checks—including `merge-bot`—passing.
On the profile `legion`, GitHub must refuse each of them by a rule that the profile holds: `ordinary` keeps the required review unmet while each required check passes from its pinned App, and the candidate leaves the head out as `not_approved`; `wrong_app` has `merge-bot` from another App passing and none from the pinned App, with `ci`, `merge-window`, the review and every other input met.
Use the same head and base before and after review changes and before and after adding an optional failure.
For the changes-requested control, keep the required number of approvals from reviewers with write permission at the same head.
For the conflict control, keep the head fixed and advance the target with a commit that creates the conflict.
Capture the GitHub facts around each decision, including the live target ref and effective rules.
In particular, a pull request's `baseRefOid` alone is not a read of the live target ref.
Do not use `gh pr merge`: its local refusal is not a GitHub receipt.
For a successful bot or stack merge, save the candidate's protected request and terminal GitHub response, rather than making the request yourself.

Use a fresh capture label for each phase.
With the operator's read token selected for `gh` and the candidate token in `GITHUB_PROBE_DISPATCH_TOKEN`, add `--capture LABEL --pull NUMBER --route bot` or `--route native` to the command above.
For a direct control, add `--attempt merge` or `--attempt enqueue` after selecting the intended GitHub credential and setting `GITHUB_PROBE_ACTOR` to its login.
Put the separate rules-reader credential in `GITHUB_PROBE_RULES_TOKEN`.
It must be allowed to read classic protection and the applicable rule sets, including their bypass actors.
The probe uses that credential only for rule and protection reads, including immediately before and after a direct operation.
The read, merge and enqueue credentials do not need that access.
Use the installation credential for the listed App when you capture a direct attempt.
The environment variable names the intended actor; it does not identify the token to GitHub.
Keep the credential grant or equivalent source receipt, and match the App IDs to the candidate deployment record.
A generic `404 Not Found` is not proof of no classic protection.
Only these two options send a protected write.
After a transport failure, inspect the capture and GitHub before trying another label.
Do not rerun an operation whose outcome is unknown.

Use `--capture LABEL --route bot` to save a later staging and landing journal without a pull request read.
Use `--capture LABEL --queue-snapshot` before and after enqueue on the scratch default branch.
Use `--capture LABEL --route ROUTE --delivery ID` with the webhook App's JWT, not its installation credential.
This mode reads `GET /app` with that JWT and refuses a different App ID before it reads the delivery.
It also checks the repository ID in the delivery payload.
Use `--capture LABEL` with the rules reader before setup and after restoration to save the rule configuration.
The final judge uses the rules-reader credential for the rule read-back, and a separate GitHub read credential for the scratch repository, the candidate Apps' `GET /apps/{slug}` records and the comparison to `cybermonklabs/legion` main.

| Arm | Required observation |
| --- | --- |
| `self_check` | An absent self-check allows selection, but GitHub refuses the pinned squash. The real staging run passes, the candidate posts the self-check for the tested head, and the pinned squash leaves the tested tree. |
| `ordinary`, `wrong_app`, `review` | GitHub refuses the missing check, a green check from the wrong App, the missing approving review, and the changes-requested review. On the profile `legion`, `ordinary` is the unmet required review with `ci`, `merge-bot` and `merge-window` passing, and `wrong_app` is a green `merge-bot` from another App only, with `ci` and `merge-window` passing. The matched passing arms merge. |
| `optional`, `draft`, `conflict` | An optional failed check still allows a merge. A draft and a conflicting head do not enter and GitHub rejects each actual merge request. |
| `fresh_base` | A target-base change invalidates the old verdict at the same head. The reader can take the head again only with a new base observation. |
| `codeowner` | At zero generic approvals, GitHub refuses the owned head without owner approval and merges the same head once its owner approves. An unowned head merges without approval. Two null review decisions are not proof of owner-filtered holders or slots. |
| `queue` | Two candidates meet the independent inputs. An old failed window check recovers. A terminal enqueue adds the only free entry without displacing existing entries. Not applicable on the profile `legion`, which records it so with its reason. |
| `two_member` | One passing staging covers two squash units. The second bears a new base observation after the first merge. Each commit has its expected parent and the last tree equals the tested tree. |
| `stack` | Every layer is read at its real target. GitHub's terminal async response and the first-parent chain confirm the stack; a request accepted for scheduling is not a terminal result. |
| Route delivery | For every route, record a real commit-status delivery and an applicable rule change from GitHub, and the matching candidate source and delivery identifier. |

The evidence directory holds the archived GitHub responses and Dispatch reads and `evidence.json`, the index that connects those records to the arms.
The index selects capture labels; it does not supply the GitHub observations or the candidate verdicts.
For the live index, `deployments` records the repository ID, build commit, deployed `image_ids`, URL, identity map and provenance link for each serving route.
Include `actor_app_ids`, the webhook `app_id`, and `deployment_id` in each deployment record.
Image and App identity here are attested by the deployment's provenance, not discovered from an HTTP health response.
Each phase names its raw `capture` label and a `decision` selector with the route and the candidate group ID or window event source ID.
An earlier GitHub bracket read may be named by `before_capture`.
For zero-approval controls set `codeowner` in the candidate manifest to the actual owner's GitHub login.
The rules snapshots have labels `rules_before_capture` and `rules_restored_capture` in the index.
For the stale and refreshed base phases, retain `observation`, the label of the raw candidate observation from `pull_request_window_facts.github_readiness`.
For the stale-base control, keep the window admission free and both GitHub reads mergeable so the group reports `fact_not_read` for its head/base state, not a second independent reason to deny it.
For a staged case, set `staging.capture` to the final journal capture.
Set `staging.run.id` to the GitHub run ID; the probe reads that run's first-attempt workflow path, ref, actors and result from GitHub.
Only a staging push of `.github/workflows/ci.yaml` can pass.
Capture each staged member before the bot posts its success.
For an ordinary two-member group, capture both members open at the staging base; the bot need not pause between squashes.
In `staging.rereads`, map each later pull request number to the database observation that the candidate read after the previous squash and before this merge.
That observation must name the repository, pull request, exact head and target ref, and the previous merge commit as its base.
The judge reads that published check by ID after landing and compares its completion time to GitHub's merge time and the candidate's confirmed landing time.
For the protected operation, `operation_capture` selects the capture that carries the GitHub request and response.
For the async stack use `request_capture` and `terminal_capture` in the stack arm.
Each operation capture names the repository and contains an `operation` with the actor, method, path, request body, response timestamp, HTTP status, GitHub request ID and raw response body.
For candidate operations, archive those exchanges at the candidate's authorized GitHub transport; a later read of a merged pull request is not the request receipt.
Queue records use `before_capture` and `after_capture` for GitHub's native queue reads.
The first queue phase also captures the candidate's count of the queue and its effective cap.
Run `envoy-dispatch merge-window-tail owner/name` in the candidate just before that capture, save what it prints, and name that file in `GITHUB_PROBE_QUEUE_TAIL_FILE` for each capture with `--route native`.
The probe refuses a file whose queue was read more than 15 minutes from the capture.
Match the new queue entry ID returned by GitHub to the entry for the exact enqueued pull request head.
Record `second_attempt` after the winning enqueue, with a terminal refusal for the second head and the window verdict that names the winning head as its holder.
Read the final queue after that refusal.
The optional merge-group commit is not the pull request head.

Each delivery uses `consumed.capture` for the GitHub App delivery and `consumed.effect_capture` for the matching listener envelope and database records.
Use a distinct delivery identifier for each route and event type, even where routes share an App.
Include the source deployment's `deployment_id` in the effect capture.
In the disposable candidate, capture the normalized envelope on `notifications.github.<owner>.<repository>.repository`.
Keep its `source_event_id`, which is GitHub's delivery identifier, and the `applied_deliveries` row for that identifier and effect `merge_window`.
Save these as `envelope` and `applied`, with an `observation` containing the repository, pull request number, `github_readiness_invalidated_at`, and the `before` and `after` observations from `pull_request_window_facts.github_readiness`.
A parked delivery can still have an applied-delivery row; the refreshed observation must be newer than the invalidation and keep the exact subject.
Change a required commit status with a timestamp for the status control.
Edit the required approval count of a branch ruleset that explicitly includes the target ref for the policy control.
Record those actual events through every authorized serving route; a window decision-journal entry is not a receipt for either kind.
Capture the Dispatch group, staging and merge journal from `/api/v2/merge-bot/{groups,staging,journal}` and the window decision from `/api/v2/merge-window/decisions`, with the same `repo` and UTC `day` on each read.
The window decision does not return its target base.
Bracket it with matching GitHub reads of both the exact head and current target ref, and retain the candidate observation for the second merge's refreshed base.
Compare the repository's effective rules and intended GitHub App IDs, not just the names of the check runs.

An incomplete arm, permission error, missing delivery, or a response that does not identify a terminal outcome is unknown and exits nonzero.
The fixture mode is offline and prints `PASS fixture`, which cannot authorize a rollout.
