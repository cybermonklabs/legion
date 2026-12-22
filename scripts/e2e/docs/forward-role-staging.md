# Forward roles in staging

Run `forward-role-staging.sh` in the staging worker environment after the shared staging runner is available.
It takes one case and a new private output directory:

```sh
bash scripts/e2e/forward-role-staging.sh retro /path/to/new-private-directory
```

Use `retro`, `merger`, `review-wait` or `required-check`.
The shared runner takes its Dispatch URL, project and repository from the staging environment.
Set `STAGING_FORWARD_BASE` to the protected test base and `STAGING_FORWARD_CHECK` to its required status context.
The review-wait case needs that base to require a review.
The required-check case needs a successful status at the base head.
The script reads the rules and refuses a missing prerequisite; it does not edit the repository's rules.

The script creates a fresh issue and a pull request with a planted health defect that is not an acceptance criterion.
It observes the relevant role through the shared runner, then runs the same offline check described below.
The script closes or cancels the issue and closes the pull request if still open.
The shared runner deletes only the branch it tracked for this issue.
Keep the evidence private.

Run the deterministic route controls first on a scratch Dispatch and daemon:

```sh
(cd packages/daemon && go test -v -count=1 ./internal/daemon -run '^TestForwardRoleRouteControls$')
```

The controls inject the missing defect write, retro return, merger return without a permitted cause, missing defect in a permitted return, and duplicate defect report.
Each must fail only its own assertion.
The controls do not run a model.

## Check a captured run without staging access

```sh
bash scripts/e2e/forward-role-staging-check.sh \
  --run-dir /path/to/captured-private-run --case required-check \
  --issue ACME-42 --check-context 'Staging / Verify'
```

Use the issue key assigned to the run and the scenario the writer ran.
For `required-check`, pass the exact required status context used by the writer (`STAGING_FORWARD_CHECK`).
The other cases do not need `--check-context`.
The checker reads `snapshots/before/events.json`, `outcome.json`, and `snapshots/after/steps.json` from the supplied directory.
It requires a matching message after the baseline and checks the recorded step result or wait for that case.
Capture `before` before the role acts, then select the matching native Dispatch `message.created` event and save it as `outcome.json`.
Capture `after` once the recorded assertion is visible in `steps.json`.
For `retro` and `merger`, that is a passed role step.
For `required-check`, it is a failed merge step that returned work.
For `review-wait`, capture the matching wait message and a recorded merge step, with no passed or returned merge step.
The last two cases cannot use a watch that waits only for a passed step.
It exits nonzero if the inputs are missing or the evidence does not match.
It does not create, start, or clean up a run.

The protected Job must pin the image by digest with Bash, `jq` and its runtime libraries, `scripts/e2e/forward-role-staging-check.sh`, and `scripts/e2e/forward-role-staging-assertions.jq` alongside it.
The assertion module imports nothing else.
Mount the captured run directory read-only before invoking the checker.
Run the checker with network access disabled and no credentials or package installation.
