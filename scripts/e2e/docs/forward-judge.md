# Forward defect and return proof

Tools: `git`, `jq`, `python3`, and Bun for live runs.

```sh
bash scripts/e2e/forward-judge.sh --controls
SINGLE_NODE_EVIDENCE_DIR=/path/to/evidence bash scripts/e2e/forward-judge.sh --live --source /path/to/clean/merged-main --kit /path/to/kit
bash scripts/e2e/forward-judge.sh --compose "$SUBJECT_COMMIT" /path/to/evidence /path/to/staging-run /path/to/combined.json
```

The first command runs deterministic controls without launching agents.
Each control writes its own Dispatch and GitHub fixture responses and checks that the reader fails the named assertion.

Use the pinned tools, credentials and serving build described in [single-node acceptance](single-node-acceptance.md) and the [real-agent proof kit](role-proof-kit.md).
Run `retro`, `passing-merger`, and `required-check-refusal` on the single-node rig.
The passing merger must deliver the implementer's original pull and head to protected `main`.
The reader checks the GitHub and Dispatch defaults, the required checks, the merger's completed report and the exact merge commit.
The fixture keeps plan version 1 before admission.
It requires a later architect-authored `plan.recorded` event after protected delivery with a new implementer task that links and directs the diagnostic fix.
For the refusal case, the driver waits until a merger starts on the candidate, then adds the already failed GitHub Actions `gate` check to that issue's scratch Verification document.
The driver keeps the launch record from before the edit and the exact-head Dispatch failure and return after it.

Run `review-wait` separately through the [staging runner](staging-run.md) on an admitted build.
Set its ordinary staging options and `STAGING_RUN_CASE=review-wait`, `STAGING_RUN_BASE_BRANCH`, `STAGING_RUN_REPOSITORY_ID`, and `STAGING_RUN_RULESET_ID` for the existing review fixture target.
Generate the inputs with `forward-judge.sh --review-fixture NEW_DIRECTORY`.
Create `--case review-wait` with all three files and start the resulting runner issue after the initial plan and Verification read back.
Use `track-pr` to bind the issue's one pull and `qualify-review` to check the driver, pull author and eligible reviewer at that head.
Take `capture --label before-review --session MERGER_SESSION` and run `forward-judge.sh --review-hold RUN_DIR`.
After that command passes, the independently authorized reviewer sends the approval with the exact head as GitHub's `commit_id`.
Once the merger resumes, take `capture --label end --session MERGER_SESSION` for the same session and run `forward-judge.sh --review-release RUN_DIR`.

The first capture must show the assigned merger's open native wait, the missing review, passing checks and its recorded defect.
Save the delivered merger brief and native session entries before and after through the authorized transcript reader.
Use the controller reader's `github_reviews` list to identify the exact approval and Envoy delivery, with `repository`, `repository_id`, `number`, `pull_id`, `head`, `review_id`, `action`, `state`, `delivery_id`, `delivery_key`, `received_at` and `launcher_message_id`.
Its `merger_mailbox` identifies the converted task's issue, task key, attempt, launch, session and wait, supplies the complete bounds of the read (`covered_from` and `covered_through`), and lists all `news` delivered in that interval.
Set `turns_complete` from the coverage of the underlying launcher records.
Supply `turns` with the native `id`, `conversation`, `kind`, `started` and `message` fields and `messages` keyed by launcher message ID with `conversation`, `proof` and `proof_turn`.
The `resumed_turn` gives the corresponding `id`, `session`, `conversation`, `message_id`, `started_at` and `delivery_ids`.
Keep the original records that link the approval delivery to the launcher message and establish the first ordinary turn after the hold.
The review release passes when the same wait ends as `interrupted` before its deadline, the same merger consumes that exact delivery in its first resumed turn and the bounded mailbox read shows no competing news.
An open wait without a subsequent release leaves the case incomplete.

The mechanical reader checks the exact head, required check state, Dispatch report authorship, same-issue defect, the presence or absence of a return, and protected delivery where applicable.
For a returned change it requires the new attempt to reference the failing merger receipt and requires the distinct finding in that receipt alone.
The owner-acceptance return has separate evidence under `v-return`.

Use `--case NAME` for a partial development trial.
The default single-node invocation writes `summary.json` with the three single-node observations, the staged review marked pending, and evidence file digests.
Once the staged review capture is available, use `--compose` to regrade the four cases against the requested merged commit and write the combined result.
For composition, each staged `controller-receipts.json` supplies the same `serving_build` read from the admitted deployment.
Its `source_verification` uses the same `sha` and `verification: { verified, reason }` fields as the single-node signature record.
Its `components` map has `daemon`, `worker`, `dispatch` and `envoy` entries with `commit`, `workload_uid` and the digest-qualified `image` actually serving each capture.
Keep the raw captures private.
A fixture-only summary describes the reader controls and carries no live observations.
