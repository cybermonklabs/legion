# single-node-env.sh

```sh
state=$(mktemp -d -p <a scratch directory> single-node.XXXXXX)
bash scripts/e2e/single-node-env.sh up "$state"      # starts it, writes $state/env.sh
. "$state/env.sh"
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev>
bash scripts/e2e/single-node-env.sh down "$state"    # stops what up started; removes nothing
```

The environment the single-node live proofs run in on one machine.
Each proof then runs on the daemon's rig ([`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md)), which starts its own nats-server, Envoy listener, scratch Dispatch and daemon inside it, each on a port the kernel picks, under a fresh random project key.
Nothing is shared with production or staging.

`up STATE` makes, under `STATE`:

| what | where | export |
| :--- | :--- | :--- |
| PostgreSQL in a container of the repository's CI image, which carries the pgvector and pg_textsearch extensions Dispatch's migrations create (`SINGLE_NODE_PG_IMAGE` names another), on a loopback port the kernel picked | the container id in `pg/container` | `LEGION_TEST_PG_DSN` |
| the Oh My Pi `.omp-pin` names (`mise where <pin>`), or `LEGION_OMP_PATH` | | `LEGION_OMP_PATH` |
| a nats-server at the rig's `nats_version`, where one is installed; otherwise each run builds it | | `LEGION_E2E_NATS_BIN` |
| the compiled tmux, git, jj and gh: a machine's `PATH` may lead with a wrapper script of each, which the daemon refuses or should not run | | `LEGION_TMUX_PATH`, `LEGION_GIT_PATH`, `LEGION_JJ_PATH`, `LEGION_GH_PATH` |
| the runs' temporary directories and the Go build cache | `tmp/`, `go-build/` | `TMPDIR`, `GOCACHE` |
| the TMUX_TMPDIR each proof's daemon makes its private tmux server's socket under | `t/` | `SINGLE_NODE_TMUX_TMPDIR` |
| each proof's evidence | `evidence/` | `SINGLE_NODE_STATE` |

`down STATE` removes the PostgreSQL container and ends every tmux server whose socket is under `t/`, each by the pid it answers.
It removes no file, so the evidence stays.
`status STATE` prints what runs.

It exits 2 on a missing input (no `STATE` directory, no docker) and 1 on a failure, naming it.
