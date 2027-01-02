# epoch-gate-two-daemons.sh

This proof starts two daemon processes for one project on a loopback PostgreSQL database.
It stops the first process, ends its hold session, starts the second, and checks that the first exits without stamping its boot after the second takes a newer epoch.
It then restarts the first, which must answer `legion state`, and boots the merge-base build against the migrated database.

```sh
bash scripts/e2e/epoch-gate-two-daemons.sh --base-commit <merge-base>
```

Without `--base-commit`, the script fetches `origin/main` and uses its merge base with the checkout.
Each build keeps its `legion` and `legiond` together because `legion start` looks for the daemon beside itself.
[`daemon_needs_serve`](./lib/rig.md#librigsh) serves the stand-ins of what every daemon needs before it starts, for all of the run's daemons.
Set `LEGION_E2E_PG_DSN` to a loopback PostgreSQL server whose role can create and drop a database: the script starts no PostgreSQL of its own, and refuses to run without it.
The script needs Go, Git, jj, gh, `psql`, `jq`, `curl`, `tar`, Python and tmux.
It keeps the run's logs and prints their directory on failure.

`bazel test //scripts:epoch_gate_two_daemons_test` runs the proof with the checkout's binary pair and its own PostgreSQL server, up to the restart.
It boots no merge-base build: under Bazel that is the checkout itself, so whether an older build serves on the new schema needs a run with `--base-commit`.
The script loads the daemon's schema into its database first, from the SQL that `//bazel/postgres:legion_schema` builds with the checkout's migrations; outside Bazel the first daemon applies the migrations.
