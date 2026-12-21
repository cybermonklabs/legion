# Forward roles in staging

Run `forward-role-staging.sh` in the staging worker environment after the shared staging runner is available. It takes one case and a new private output directory:

```sh
bash scripts/e2e/forward-role-staging.sh retro /path/to/new-private-directory
```

Use `retro`, `merger`, `review-wait` or `required-check`. The shared runner takes its Dispatch URL, project and repository from the staging environment. Set `STAGING_FORWARD_BASE` to the protected test base and `STAGING_FORWARD_CHECK` to its required status context. The review-wait case needs that base to require a review. The required-check case needs a successful status at the base head. The script reads the rules and refuses a missing prerequisite; it does not edit the repository's rules.

The script creates a fresh issue and a pull request with a planted health defect that is not an acceptance criterion. It reads the relevant role's records through the shared runner. Read `snapshots/after/` to confirm defect identity, role completion or wait, and whether the issue's next change carries the defect. The script closes or cancels the issue and closes the pull request if still open. The shared runner deletes only the branch it tracked for this issue. Keep the evidence private.

Run the deterministic route controls first on a scratch Dispatch and daemon:

```sh
(cd packages/daemon && go test -v -count=1 ./internal/daemon -run '^TestForwardRoleRouteControls$')
```

The controls inject the missing defect write, retro return, merger return without a permitted cause, missing defect in a permitted return, and duplicate defect report. Each must fail only its own assertion. The controls do not run a model.
