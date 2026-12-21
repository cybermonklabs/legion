# GitHub merge verdict probe

Run this check only on a repository authorized for disposal.
It does not deploy the candidate, install Apps, push branches, or change or restore rules.
The operator supplies the actual main-built Dispatch, listener and merge-window images, equivalently scoped identities with no bypass, and a disposable repository that can exercise both the bot and native queue routes.
Keep the authorization and the image-build and deployment records with the results.
Restore and read back the scratch rules even if a check fails.

```
probe=packages/envoy/testdata/merge-verdict/github-probe.sh
bash "$probe" --repo OWNER/DISPOSABLE --candidate candidate.json --record evidence-dir
```

`candidate.json` names the repository and numeric GitHub repository ID, authorization link, exact source commit and image digests (`dispatch`, `listener`, `window`), acting identities (`read`, `stage`, `post`, `merge`, `enqueue`), target profiles under `rules`, and every serving route under `routes`.
A target profile contains the generic approval count, the code-owner rule flag, the required context names with their producing App IDs, and the queue rule flag.
A route names its authorized webhook source, the image role, and the disposable candidate Dispatch URL.
Do not include tokens in these files.

Use separate scratch targets for squash, native queue and zero generic approvals.
Make the ordinary and wrong-App negatives at a fixed head and base, with all other required checks—including `merge-bot`—passing.
Use the same head and base before and after review changes and before and after adding an optional failure.
For the conflict control, keep the head fixed and advance the target with a commit that creates the conflict.
Capture the GitHub facts around each decision, including the live target ref and effective rules.
In particular, a pull request's `baseRefOid` alone is not a read of the live target ref.
Do not use `gh pr merge`: its local refusal is not a GitHub receipt.
For a successful bot or stack merge, save the candidate's protected request and terminal GitHub response, rather than making the request yourself.

Use a fresh capture label for each phase.
With the operator's read token selected for `gh` and the candidate token in `GITHUB_PROBE_DISPATCH_TOKEN`, add `--capture LABEL --pull NUMBER --route bot` or `--route native` to the command above.
For a direct control, add `--attempt merge` or `--attempt enqueue` after selecting the intended GitHub credential and setting `GITHUB_PROBE_ACTOR` to its login and `GITHUB_PROBE_DISPOSABLE_REPO` to the approved repository name.
The read and attempt credentials must be able to read classic protection and the applicable rule sets, without bypass.
A generic `404 Not Found` is not proof of no classic protection.
Only these two options send a protected write.
After a transport failure, inspect the capture and GitHub before trying another label.
Do not rerun an operation whose outcome is unknown.

Use `--capture LABEL --route bot` to save a later staging and landing journal without a pull request read.
Use `--capture LABEL --queue-snapshot` before and after enqueue on the scratch default branch.
Use `--capture LABEL --route ROUTE --delivery ID` with the App credential that can read its webhook deliveries.
Use `--capture LABEL` with the rules reader before setup and after restoration to save the rule configuration.

| Arm | Required observation |
| --- | --- |
| `self_check` | An absent self-check allows selection, but GitHub refuses the pinned squash. The real staging run passes, the candidate posts the self-check for the tested head, and the pinned squash leaves the tested tree. |
| `ordinary`, `wrong_app`, `review` | GitHub refuses the missing check, a green check from the wrong App, the missing approving review, and the changes-requested review. The matched passing arms merge. |
| `optional`, `draft`, `conflict` | An optional failed check still allows a merge. A draft and a conflicting head do not enter and GitHub rejects each actual merge request. |
| `fresh_base` | A target-base change invalidates the old verdict at the same head. The reader can take the head again only with a new base observation. |
| `codeowner` | At zero generic approvals, GitHub refuses the owned head without owner approval and merges the same head once its owner approves. An unowned head merges without approval. Two null review decisions are not proof of owner-filtered holders or slots. |
| `queue` | Two candidates meet the independent inputs. An old failed window check recovers. A terminal enqueue adds the only free entry without displacing existing entries. |
| `two_member` | One passing staging covers two squash units. The second bears a new base observation after the first merge. Each commit has its expected parent and the last tree equals the tested tree. |
| `stack` | Every layer is read at its real target. GitHub's terminal async response and the first-parent chain confirm the stack; a request accepted for scheduling is not a terminal result. |
| Route delivery | For every route, record a real commit-status delivery and an applicable rule change from GitHub, and the matching candidate source and delivery identifier. |

The evidence directory holds the archived GitHub responses and Dispatch reads and `evidence.json`, the index that connects those records to the arms.
The index selects capture labels; it does not supply the GitHub observations or the candidate verdicts.
The offline tests build an example with `github_probe_fixture.py`.
For the live index, `deployments` records the repository ID, build commit, deployed `image_ids`, URL, identity map and provenance link for each serving route.
Each phase names its raw `capture` label and a `decision` selector with the route and the candidate group ID or window event source ID.
An earlier GitHub bracket read may be named by `before_capture`.
For zero-approval controls set `codeowner` in the candidate manifest to the actual owner's GitHub login.
The rules snapshots have labels `rules_before_capture` and `rules_restored_capture` in the index.
For the stale and refreshed observations and later landing units, retain `observation`, the label of the raw candidate observation from `pull_request_window_facts.github_readiness`.
For a staged case, set `staging.capture` to the final journal capture.
For the protected operation, `operation_capture` selects the capture that carries the GitHub request and response.
For the async stack use `request_capture` and `terminal_capture` in the stack arm.
Each operation capture names the repository and contains an `operation` with the actor, method, path, request body, response timestamp, HTTP status, GitHub request ID and raw response body.
For candidate operations, archive those exchanges at the candidate's authorized GitHub transport; a later read of a merged pull request is not the request receipt.
Queue records use `before_capture` and `after_capture` for GitHub's native queue reads.
The first queue phase also captures the effective cap from the candidate's read-only queue-tail endpoint.
Match the new queue entry ID returned by GitHub to the entry for the exact enqueued pull request head.
The optional merge-group commit is not the pull request head.

Each delivery uses `consumed.capture` for the GitHub App delivery and `consumed.effect_capture` for the matching listener envelope and database records.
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
