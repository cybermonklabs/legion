# Acts and read-back

Only the item judge writes its act. Reload the config, principles and ledger before acting. Proceed for an `act` verdict in effective `decide` mode if the sample did not select the item and the ledger permits sending. With no live write grant, record the verdict in `shadow` and report the missing grant.

The parent makes a facts packet and an argument packet for each item. The argument packet holds the asker's summary or argument for the question, the recommended option, and the asker's own comments on the item after it opened. The facts packet identifies each withheld piece by source, ID and field. Open the argument packet after the ledger confirms the first verdict and its hash.

| Kind | Write and binding | Read before and after the write |
| --- | --- | --- |
| `approvals` | Approve or request changes on the request, using each judged document and its listed version. | Read the request and every document version. Check that the request is open and each version is current. Read the reviews at the source and verify the verdict and version of every document in the request. |
| `questions` | Answer a Dispatch ask with a fitting offered option or in your own words. Bind the write to the ask's `edited_at`. Link the evidence behind the answer. | Read the ask's state and `edited_at`. Read the answer from the ask after writing. |
| `code_owner_reviews` | Approve or request changes at the judged `commit_id`. | Read the pull request's head and review request. Read back the review and verify its head, then compare with the current head. |
| `deployments` | Approve or reject the judged run at its environment gate. Bind the act to its run ID, attempt and environment IDs. | Read the run, its gate and newer runs for the same job. Read the review decision and current gate state from the source. |

1. **Run the act.** From the judge that recorded the verdict run `bun "$SKILL_DIR/scripts/owner-proxy.ts" act --entry <verdict-id> --config <path>`. The judge runner also calls this path after it records its verdict. The command reloads the configuration and ledger, checks the current source revision, and uses the broker's recorded write grant for one act. A sampled verdict stays in the ledger.

2. **Read the receipt.** Find the confirmed row with the original `judge_session`, the authenticated `token_id`, and the source receipt in `source_id`. `mode_scope` records whether the owner's round or the item's project round authorized the act. On Dispatch, `source_event_id` holds the numeric ID of the independently read `ask.answered` event. `source_id` holds the same ID as text, and `source_id_kind` is `event`. An approval's `read_back.reviews` also holds the review of each requested document. A GitHub review uses its review ID. If a deployment approval history lacks a native row ID, the matching comment identifies the act in its run, attempt and environment. Both ledger backends carry these fields.

3. **Recover a stopped judge.** Give `bun "$SKILL_DIR/scripts/owner-proxy.ts" act --entry <entry-id> --recover --config <path>` to a recovery worker. It takes the original judge's process lock. It cancels an unsent intent and reads back a `sending` or `sent` intent. An `unknown` result leaves the item for the owner. A `stale_caught` row records the source receipt and the outcome of any reversal.

## Deployment verdict

Read the run, its preview and the reviewed changes it deploys. A job is identified by workflow file, job name and environment. Read the preview published for that gate (`preview` or the configured artifact). Compare the proposed changes with the contents of the diffs approved at the merged pull request heads. Check for mandatory holds before applying the rules below.

| Read | Verdict |
| --- | --- |
| The preview is unreadable | `cannot_judge`, with the failed read. |
| The preview includes a change outside the merged and reviewed changes | Reject, naming the uncovered change. |
| An approved newer run of the same job replaces it | Reject, naming the newer run. |
| It is the newest run of the job pending a deployment review, its head is merged on the default branch, and the preview is covered by review | Approve. |
| The preview is readable and no rule applies | `cannot_judge`, with the facts that leave the rule inapplicable. |
