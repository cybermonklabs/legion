# Acts and read-back

For send, receipt and recovery steps, read `skill://owner-proxy/references/act-procedure.md`.

Only the item judge writes its act. Reload the config, principles and ledger before acting. Proceed for an `act` verdict in effective `decide` mode if the sample did not select the item and the ledger permits sending. With no live write grant, record the verdict in `shadow` and report the missing grant.

The parent makes a facts packet and an argument packet for each item. The argument packet holds the asker's summary or argument, all offered option labels and descriptions, and the asker's own comments on the item after it opened. The facts packet identifies each withheld piece by source, ID and field. Open the argument packet after the ledger confirms the first verdict and its hash.

| Kind | Write and binding | Read before and after the write |
| --- | --- | --- |
| `approvals` | Approve or request changes on the request, using each judged document and its listed version. | Read the request and every document version. Check that the request is open and each version is current. Read the reviews at the source and verify the verdict and version of every document in the request. |
| `questions` | Answer a Dispatch ask with a fitting offered option or in your own words. Bind the write to the ask's `edited_at`. Link the evidence behind the answer. | Read the ask's state and `edited_at`. Read the answer from the ask after writing. |
| `code_owner_reviews` | Approve or request changes at the judged `commit_id`. | Read the pull request's head and review request. Read back the review and verify its head, then compare with the current head. |
| `deployments` | Approve or reject the judged run at its environment gate. Bind the act to its run ID, attempt and environment IDs. | Read the run, its gate and newer runs for the same job. Read the review decision and current gate state from the source. |

1. **Bind the act.** Use the recorded act text with its disclosure. Record an `intent` with the verdict, item, judged revision and `judge_session`. The parent uses its broker grant to give the credential to the child command for one call. Verify the configured owner in the environment that sends the request. Keep the credential out of the long-lived judge, files and logs. With the request recorder enabled, use its proxy and trust roots and send `X-Owner-Proxy-Judge-Session` with the same `judge_session`. Leave stored credentials, issuers, scopes, grants and sign-ins untouched.

2. **Check and send.** Read the current item just before sending and check the stop record. Cancel an unsent intent if the proxy has stopped or the source shows an answered or changed item. A new revision gets its own judgment. Record `sending` before the request leaves and `sent` when it has left. Dispatch can refuse stale document versions and ask edit times. GitHub can accept a review of an old head or an approval of a superseded run, so the final source read matters on both sides of the write.

3. **Confirm at the source.** Record the read-back and confirm only the act identifiable as this judge's write. If it is unconfirmed, record `unknown` and report once. Recovery inspects the source for `sending` and `sent` entries without resending them. If a review landed at a head that had already moved, dismiss it and judge the new head. If an approval landed on a run that had already been superseded, reject it where the gate is still pending. If the job was already released, report the released and newer runs to the owner. Record either stale write as `stale_caught`. After confirming a GitHub act, answer any linked Dispatch question that requested only that act, with a link to it.

## Deployment verdict

Read the run, its preview and the reviewed changes it deploys. A job is identified by workflow file, job name and environment. Read the preview published for that gate (`preview` or the configured artifact). Compare the proposed changes with the contents of the diffs approved at the merged pull request heads. Check for mandatory holds before applying the rules below.

| Read | Verdict |
| --- | --- |
| The preview read failed | Follow rule 5 of `SKILL.md`. If it fails again at least 30 minutes after the first failure and every intervening attempt failed, record `cannot_judge` with the read and its first and last failure times. Otherwise, record a non-final retry. |
| The read answered without a readable preview for this run | Record `cannot_judge` at once and name the read. |
| The preview includes a change outside the merged and reviewed changes | Reject, naming the uncovered change. |
| An approved newer run of the same job replaces it | Reject, naming the newer run. |
| It is the newest run of the job pending a deployment review, its head is merged on the default branch, and the preview is covered by review | Approve. |
| The preview is readable and no rule applies | `cannot_judge`, with the facts that leave the rule inapplicable. |
