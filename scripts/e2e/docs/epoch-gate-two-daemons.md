# epoch-gate-two-daemons.sh

This proof starts two daemon processes for one project on a loopback PostgreSQL database.
It stops the first process, ends its hold session, starts the second, and checks that the first exits without stamping its boot after the second takes a newer epoch.
It then restarts the first and boots the merge-base build against the migrated database.

```sh
bash scripts/e2e/epoch-gate-two-daemons.sh --base-commit <merge-base>
```

Without `--base-commit`, the script fetches `origin/main` and uses its merge base with the checkout.
Each build keeps its `legion` and `legiond` together because `legion start` looks for the daemon beside itself.
Set `LEGION_E2E_PG_DSN` to a loopback PostgreSQL server whose role can create and drop a database: the script starts no PostgreSQL of its own, and refuses to run without it.
The script needs Go, Git, `psql`, `jq`, `curl`, `tar`, Python and tmux.
It keeps the run's logs and prints their directory on failure.

`bazel test //scripts:epoch_gate_two_daemons_test` runs the post-merge case with the checkout's binary pair and its own PostgreSQL server.
The script loads the daemon's schema into its database first, from the SQL that `//bazel/postgres:legion_schema` builds with the checkout's migrations; outside Bazel the first daemon applies the migrations.
On main, the checkout is also its own merge base.
