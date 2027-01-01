# Acts and read-back

The item judge sends its act in effective `decide` mode after the ledger records an unsampled draw for that revision. An undrawn revision waits for its draw. A sampled revision stays with the owner. The sender reloads the configuration and ledger and verifies the guidance and cited decisions before writing. With no live write grant, record the verdict in `shadow` and report the missing grant.

The parent makes a facts packet and an argument packet for each item. The argument packet holds the asker's summary or argument, all offered option labels and descriptions, and the asker's own comments on the item after it opened. The facts packet identifies each withheld piece by source, ID and field. Open the argument packet after the ledger confirms the first verdict and its hash.

| Kind | Write and binding | Read before and after the write |
| --- | --- | --- |
| `approvals` | Approve or request changes on the request, using each judged document and its listed version. | Read the request and every document version. Check that the request is open and each version is current. Read the reviews at the source and verify the verdict and version of every document in the request. |
| `questions` | Answer a Dispatch ask with a fitting offered option or in your own words. Bind the write to the ask's `edited_at` and expected recipient. Link the evidence behind the answer. | Read the ask's state, `edited_at` and recipient. Verify the selected options in both the answer history and the numbered answer event. |
| `code_owner_reviews` | Approve or request changes at the judged `commit_id`. | Read the pull request's head and review request. Read back the exact review and compare its submission time with source evidence of any head movement. |
| `deployments` | Approve or reject the judged run at its environment gate. Bind to the run, head SHA, workflow path, and environment ID. | Read the run, its gate and newer runs for the same job. Verify that the judged gate still waits immediately before sending. Read back the exact decision and record the attempt when GitHub proves it. |

1. **Run the act.** From the judge that recorded the verdict run `bun "$SKILL_DIR/scripts/owner-proxy.ts" act --entry <verdict-id> --config <path>`. The judge runner also calls this path after it records its verdict. The command reloads the configuration and ledger, checks the current source revision, and uses the broker's recorded write grant for one act. A sampled verdict stays in the ledger.
   For HTTPS Dispatch, set `OWNER_PROXY_LIVE_DISPATCH_ATTESTATION` to the absolute path of a private file with mode `0600` owned by the proxy process user.
   The file contains the exact HTTPS origin from `DISPATCH_URL`.

2. **Read the receipt.** Find the confirmed row with the original `judge_session`, the authenticated `token_id`, and the source receipt in `source_id`.
   `mode_scope` records whether the owner's round or the item's project round authorized the act.
   A Dispatch receipt links to the independently read `ask.answered` event and records that event in `source_event_id`.
   An approval also records each requested document's review in `read_back.reviews`.
   A GitHub review uses its review ID.
   A deployment receipt ties the decision text to its run and environment.
   GitHub does not offer an attempt condition on the deployment write.
   The receipt records a proved attempt difference or uncertainty, and the proxy reports it once to the owner.
   A linked Dispatch answer names the attempt or says that GitHub could not identify it.

3. **Recover a stopped judge.** Give `bun "$SKILL_DIR/scripts/owner-proxy.ts" act --entry <entry-id> --recover --config <path>` to a recovery worker. It takes the original judge's process lock, cancels an unsent intent, and reads back a `sending` or `sent` intent. After a complete source read finds no matching receipt for an uncertain Dispatch write, the worker can replay the exact stored request and key while the key and authority are still current. An `unknown` result leaves the item for the owner. A `stale_caught` row records the source receipt and the outcome of any reversal.
   Before sending a GitHub write, check the stop and the current authority after the final source refresh.
   Dismiss a stale review only when source evidence places the head change before the original review.
   The dismissal receipt identifies the actor who dismissed that exact review.
   Wakes deliver queued act notices to the configured `report_to` destination within the per-wake limit.

## Deployment verdict

Read the run, its preview and the reviewed changes it deploys. A job is identified by workflow file, job name and environment. Read the preview published for that gate (`preview` or the configured artifact). Compare the proposed changes with the contents of the diffs approved at the merged pull request heads. Check for mandatory holds before applying the rules below.

After an approval, reject the original gate if it still waits and GitHub proves a different, newer run of the same job was approved.
If the original job has passed the gate, report the newer run unless GitHub's timestamps show that run was created after the approval.

| Read | Verdict |
| --- | --- |
| The preview is unreadable | `cannot_judge`, with the failed read. |
| The preview includes a change outside the merged and reviewed changes | Reject, naming the uncovered change. |
| An approved newer run of the same job replaces it | Reject, naming the newer run. |
| It is the newest run of the job pending a deployment review, its head is merged on the default branch, and the preview is covered by review | Approve. |
| The preview is readable and no rule applies | `cannot_judge`, with the facts that leave the rule inapplicable. |
