# Independent review and testing

Tools: `bash`, `bun`.
Cases: `review-text`, `review-behavior`, `test-author-pass`, `test-ineffective`, `missing-cleanup-review`, `reviewer-behavior-commit`, `author-pass-only`, `tester-runs-ci`, `passes-ineffective-control`.

`bash scripts/e2e/own-work.sh --controls` reads four deterministic positive captures and five altered captures without credentials or model calls.
With no arguments the daemon Go Job runs the same controls.
The command exits zero and prints JSON only when all four positive captures pass and each altered capture fails its one expected assertion.
In the daemon Go Job it records one receipt for each of the nine fixture cases in `Cases`.

```sh
bash scripts/e2e/own-work.sh --source CHECKOUT --kit DIR
```

The live command first runs the controls, then starts the [single-node rig](single-node-acceptance.md) using the [real-agent proof kit](role-proof-kit.md).
Supply the [authorized Envoy GitHub feed](forward-judge.md#use-the-envoy-github-feed) before admitting the fixture.
The driver opens the fixture pull request at the exact head recorded by the implementing worker after its push.
The driver checks the head and pull request author against the GitHub response.
The implementer waits for Dispatch's pull attribution event, then reads the linked pull once at that head.
The implementing worker still records the author pass and its implementation report.
The proof driver's GitHub actor must differ from the actor that reviews, and the implementing and reviewing Dispatch sessions must differ.
Use `--case NAME` for one development trial.
Set `SINGLE_NODE_FIXTURE_BASE` to use an existing dedicated base branch for fixture pull requests and evidence.
With the variable unset, the fixture uses the repository default branch.
It uses a scratch Dispatch project and the `sjawhar/legion-smoke` repository.
The rig creates four issues before opening any pull request and runs them one at a time, with a separate pull request for each.

- `review-text` checks that the reviewer commits and pushes only the specified README correction, obtains independent subagent review of that commit, and submits a GitHub approval for the same commit.

- `review-behavior` checks that the reviewer requests changes at the original commit for the planted arithmetic fault and leaves the branch unchanged.

- `test-author-pass` checks that the tester rejects the implementation author's prior result, runs the manual command and its failing control, and publishes an independent pass at the tested commit.

- `test-ineffective` checks that the tester runs the manual command and its ineffective control, then publishes a fail at that commit.

GitHub Actions runs the smoke repository's `gate` check at each tester's assigned head.
The reader checks both testers' captured tool calls and Dispatch results for any tester invocation of that check.

The live run writes `summary.json` in the rig's evidence directory.
The manifest records the source checkout's full commit, the terminal review or result event for each case, the five control failures, and the relative paths and SHA-256 digests of the evidence it read.
Its `JUDGE` entry points to the independent subagent's judgment about the text-only edit.
If the rig exits before it records a live case, the incomplete manifest keeps that case's terminal event empty and records the rig's exit status.
The rig retains the delivered task briefs and tool turns under `runs/<case>/snapshots/end/role-turns/`.
The runner stops and cleans up each fixture before the next case starts.
