# single-node-env.sh

```sh
state=$(mktemp -d -p <a scratch directory> single-node.XXXXXX)
bash scripts/e2e/single-node-env.sh up "$state"                     # PostgreSQL, env.sh, compose settings
bash scripts/e2e/single-node-env.sh envoy-image "$state" <rev>      # optional: the listener of <rev>
bash scripts/e2e/single-node-env.sh compose "$state"                # NATS and Envoy, as a service of yours
. "$state/env.sh"
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev>
bash scripts/e2e/single-node-env.sh down "$state"                   # stops what up and compose started
```

The environment the single-node live proofs run in on one machine.
Envoy and NATS come from the compose file Verification names for the single-node deployment, [`packages/envoy/deploy/compose/single-node.compose.yml`](../../../packages/envoy/deploy/compose/single-node.compose.yml).
Each proof then runs on the daemon's rig ([`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md)) in its external mode: it reaches that NATS and that listener, and starts its own scratch Dispatch and daemon, each on a port the kernel picks, under a fresh random project key.
Nothing is shared with production or staging.

`up STATE` makes, under `STATE`:

| what | where | export |
| :--- | :--- | :--- |
| PostgreSQL in a container of the repository's CI image, which carries the pgvector and pg_textsearch extensions Dispatch's migrations create (`SINGLE_NODE_PG_IMAGE` names another), on a loopback port the kernel picked | the container id in `pg/container` | `LEGION_TEST_PG_DSN` |
| the compose file's settings: production's listener image by tag and digest, its three ports, each the kernel's pick, and a bearer of the run's own for the listener's `/v1` (`ENVOY_API_TOKEN`) | `compose/.env`, `compose/envoy-token` | `LEGION_E2E_RIG_NATS_URL`, `LEGION_E2E_RIG_NATS_MONITOR_URL`, `LEGION_E2E_RIG_LISTENER_URL`, `LEGION_E2E_RIG_LISTENER_TOKEN_FILE`, `SINGLE_NODE_COMPOSE_PROJECT` |
| the Oh My Pi `.omp-pin` names (`mise where <pin>`), or `LEGION_OMP_PATH` | | `LEGION_OMP_PATH` |
| a nats-server at the rig's `nats_version`, where one is installed, for a run of the rig's own NATS | | `LEGION_E2E_NATS_BIN` |
| the compiled tmux, git, jj and gh: a machine's `PATH` may lead with a wrapper script of each, which the daemon refuses or should not run | | `LEGION_TMUX_PATH`, `LEGION_GIT_PATH`, `LEGION_JJ_PATH`, `LEGION_GH_PATH` |
| the runs' temporary directories and the Go build cache | `tmp/`, `go-build/` | `TMPDIR`, `GOCACHE` |
| the TMUX_TMPDIR each proof's daemon makes its private tmux server's socket under | `t/` | `SINGLE_NODE_TMUX_TMPDIR` |
| each proof's evidence | `evidence/` | `SINGLE_NODE_STATE` |

`envoy-image STATE REV` builds the listener of commit `REV` of this checkout as `lib/live-rig.sh` builds a pinned one (`packages/envoy` taken with `git archive`, `CGO_ENABLED=0`, its commit stamped), lays it over production's image in place of `/usr/local/bin/envoy-listener`, tags the result `ghcr.io/cybermonklabs/legion/envoy:candidate-<12 hex>` on this machine alone, and names that tag in `compose/.env`.
A candidate daemon needs its own listener: a released listener may not carry the wake copies the candidate reads (a role message to an unheld role then wakes no daemon).
`compose/envoy-candidate.txt` keeps the commit, the binary's SHA-256 and the image id.

`compose STATE` runs in the foreground: start it as a persistent service of yours (an omp `bash` with a name, ready on the line `single-node-env: compose ready`), never detached.
It brings the stack up (`docker compose up -d --wait`), writes `compose/images.txt` (the compose file's commit and blob, each service's image and digest, and the candidate listener's build where `envoy-image` made one), prints that line, and follows the services' logs into `compose/compose.log`.
A TERM or INT stops the services and keeps their NATS volume.

`down STATE` removes the PostgreSQL container and the compose services, keeping their NATS volume, and ends every tmux server whose socket is under `t/`, each by the pid it answers.
It removes no file, so the evidence stays.
`status STATE` prints what runs.

It exits 2 on a missing input (no `STATE` directory, no docker, no compose settings) and 1 on a failure, naming it.
