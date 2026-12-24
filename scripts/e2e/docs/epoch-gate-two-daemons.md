# epoch-gate-two-daemons.sh

This proof starts two daemon processes for one project on a loopback PostgreSQL database.
It stops the first process, ends its hold session, starts the second, and checks that the first exits without stamping its boot after the second takes a newer epoch.
It then restarts the first and boots the merge-base build against the migrated database.

```sh
bash scripts/e2e/epoch-gate-two-daemons.sh --base-commit <merge-base>
```

Without `--base-commit`, the script fetches `origin/main` and uses its merge base with the checkout.
Each build keeps its `legion` and `legiond` together because `legion start` looks for the daemon beside itself.
If the base predates the split, the proof uses its single `legion` binary.
Set `LEGION_E2E_PG_DSN` to a loopback PostgreSQL server whose role can create and drop a database, or leave it unset to start the pinned CI PostgreSQL container.
The script needs Go, Git, Docker when no database is supplied, `psql`, `jq`, `curl`, Python and tmux.
It keeps the run's logs and prints their directory on failure.

`bazel test //scripts:epoch_gate_two_daemons_test` runs the post-merge case with the checkout's binary pair and its own PostgreSQL server.
On main, the checkout is also its own merge base.
Use the shell command with `--base-commit` to test an older build.

The hosted workflow runs it with `gh workflow run e2e.yaml -f script=epoch-gate-two-daemons --ref <branch>`.
