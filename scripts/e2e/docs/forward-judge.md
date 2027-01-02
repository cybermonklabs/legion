# Forward defect and return proof

Tools: `git`, `jq`, `python3`.
Cases: `suppress-defect-write`, `return-retro`, `return-merger-defect-alone`, `omit-distinct-defect`, `double-record-distinct-defect`.

```sh
bash scripts/e2e/forward-judge.sh --controls
bash scripts/e2e/forward-judge.sh --live --source /path/to/clean/merged-main --kit /path/to/kit
```

The first command runs five deterministic controls without launching agents.
Each control writes its own set of Dispatch and GitHub fixture responses, then runs the same reader that reads a live capture.
The command succeeds only if each clean fixture satisfies the mechanical assertions and each mutated fixture fails precisely its named assertion.

Run the live command with the credentials and pinned tools of [single-node acceptance](single-node-acceptance.md) and the [real-agent proof kit](role-proof-kit.md).
The check uses the existing smoke repository's `gate` Actions job, which rejects a pull request containing `.fail-me`.
For the refusal case the driver waits until a merger starts on the candidate, then adds the already failed GitHub check to that issue's scratch Verification document.
The driver preserves the launch record from before the edit and the exact-head Dispatch failure and return after the edit.
The review case needs an existing branch rule that requires approval and a driver able to read the pull request's review decision.
The full driver checks for that rule before starting any agent and records an incomplete run when the rule is absent.
Use `--case retro`, `--case passing-merger`, or `--case required-check-refusal` for a development trial while the review prerequisite is unavailable.
Set `SINGLE_NODE_FIXTURE_BASE` to use an existing dedicated base branch for the fixture pull requests and the captured rules.
With the variable unset, the fixture uses the repository default branch.

The mechanical reader checks the exact head, required check state, Dispatch report authorship, same-issue defect, absence or presence of a return, and protection at delivery.
For a returned change it requires the new attempt to reference the failing merger receipt and requires the distinct finding in that receipt alone.
A judge reads the recorded merger turn to determine whether it waited for the missing review.
The owner-acceptance return has separate evidence under `v-return`.

Each invocation writes one `summary.json` with the subject commit, terminal observations, assertion names, and evidence file digests.
Keep the raw captures private.
A fixture-only summary describes the reader controls and carries no live observations.
