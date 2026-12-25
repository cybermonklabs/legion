# one-machine-compose-role-send.sh

- `one-machine-compose-role-send.sh`

  the real `packages/envoy/deploy/compose/single-node.compose.yml`, installed by its `single-node-install.sh` through `sudo`, with a session and another user's probe as host processes under OS users of their own: each named case of INFRA-7055's `roles-v-setups` that the one-machine setup carries, the two that need the role service skipping until it exists, and this issue's `setups-v-restart`, `setups-v-renewal`, `setups-v-running-hub` and `setups-v-local-user` for one machine

```sh
bash scripts/e2e/one-machine-compose-role-send.sh     # → "one machine compose role send e2e: PASS in <n>s", exit 0, once every named case passes; until the role service exists, FAIL at cases, naming straight-send and restore as skipped
git push origin <commit>:refs/heads/setup-proofs/<commit>     # both setup proofs at <commit>, on a GitHub-hosted ubuntu-24.04 runner, through .github/workflows/setup-proofs.yaml; delete the branch once the run ends
gh workflow run setup-proofs.yaml -R cybermonklabs/legion --ref <branch> -f script=one-machine-compose-role-send     # the same for this proof alone, once that workflow is on main
gh run download <run id> -R cybermonklabs/legion -n setup-proof-one-machine-compose-role-send-<run id>-<attempt>     # the run's evidence directory, cases.tsv in it
```

A reader of a hosted run downloads its artifact `setup-proof-one-machine-compose-role-send-<run id>-<attempt>`, which holds the evidence directory whatever the outcome, and reads each named case's outcome in its `cases.tsv`.

Runs on a disposable x86_64 Linux machine, such as a GitHub-hosted `ubuntu-24.04` runner, with a rootful Docker Engine and its Compose plugin, passwordless `sudo`, the `go` of `packages/envoy/go.mod`, `git`, `python3` with PyYAML (`python3-yaml`), `curl`, `tar`, `od` and `getent`, whose `net.ipv4.ip_unprivileged_port_start` keeps its default, since the setup publishes its ports below it.
It needs nothing else installed: it fetches the Bun of `.github/ci-tools.yaml`'s `bun-linux-x64` row (`bun-linux-x64-baseline` on a CPU without AVX2) through `.github/scripts/ci-tools.sh`, which holds it to that row's digest, into a scratch directory first on its `PATH`, and runs `bun install --frozen-lockfile --ignore-scripts` in the checkout.
It makes and removes OS users and groups, so it refuses a machine that already has `envoy-single-node`, `envoy-scenario-session`, `envoy-scenario-probe`, `envoy-scenario-dispatch`, `envoy-sessions` or `envoy-dispatch`.
It builds the Envoy image of the checkout's commit once, from `packages/envoy/docker/Dockerfile`, and runs `TestOneMachineComposeRoleSend` (`packages/envoy/internal/singlenodetest`, behind `//go:build onemachine`) with plain `go test -tags onemachine -json` in `packages/envoy`, the image named in `ONEMACHINE_ENVOY_IMAGE` and the compose project in `ONEMACHINE_PROJECT`.
Without `ONEMACHINE_ENVOY_IMAGE` the test skips, and the script counts a skip as a failure.
It proves the head of the checkout it runs in, whose Envoy image it builds.

All the cases share one bring-up, and `restart`, which stops the whole setup, runs last.
The test makes the sessions' user `envoy-scenario-session`, the user who starts Dispatch `envoy-scenario-dispatch` and another user `envoy-scenario-probe` with `useradd`, each with a home of its own and in no group of the Docker socket's.
It copies the compose file and the install script into `<parent>/<project>-setup/compose`, as the guide has the operator do, with a `.env` that sets `ENVOY_IMAGE_TAG` and `ENVOY_MACHINE_ID`, tags the built image as `ghcr.io/cybermonklabs/legion/envoy:<project>`, and runs `sudo single-node-install.sh --sessions-user envoy-scenario-session --dispatch-user envoy-scenario-dispatch --state-dir /var/lib/<project>` there.
The install script refuses a compose directory that any user other than root, the setup's uid and the user who starts Dispatch can write, itself or through a directory above it, and a hosted runner's `/opt` is mode 0777.
So `<parent>` is the first of `/srv` and `/var/lib` that is, with every directory above it, a directory owned by root that neither the group nor other users can write and other users can pass; the test fails, naming each refusal, where neither is.
`/srv` is root's own 0755 directory on Ubuntu, for what the machine serves; `/var/lib` already holds the state directory, which the install script checks by the same rule.
Docker Compose then runs the compose file from that directory with an override file that changes only these: the hub's image becomes `testnats.HubImage`, this repository's copy at the digest the compose file pins, and the test fails where the two digests differ; each service built from the Envoy image is never pulled; each service gets `cpus: 1` and `mem_limit: 1g`, PostgreSQL `cpus: 2` and `mem_limit: 2g`; the issuer runs with `--lifetime=1m`, its shortest token lifetime; and the auth service with `BROKER_ACCESS_TOKEN_SECONDS=60`, so a session's access token lasts one minute.
That setting's floor is 1 second, a token too short to be presented before it ends, so the proof takes one minute, the issuer's own floor.
A service image from outside this repository's ghcr.io package fails the test before anything starts.

The session is `session.ts` beside the test, which `bun build` bundles from the checkout's `packages/envoy-client` and `packages/cipher-client` at the head; the bundle and the `bun` the script fetched are copied into `<parent>/<project>-setup/bin`, which every user can read and only root can write, and the session and the probe run them from there.
The session trades through `brokerCredential` with the guide's session settings (`NATS_AUTH=broker`, `AGENT_SECRETS_MACHINE_IDENTITY=issuer-socket`, the socket the install script made, the auth service's published URL, and `AGENT_SECRETS_KEY_DIR=~/.local/state/envoy-single-node`), so `packages/cipher-client` asks the issuer's socket for a pod token at each trade.
It runs as `envoy-scenario-session` through `sudo -u` and `setsid`, with an environment of only those settings; the person's sign-in record that its state directory holds, with the settings that name a sign-in client for it, is written once, by a session process that the bring-up starts and stops.
Each case that needs a session or a probe starts its own and stops it when the case ends, so a case that fails leaves the next case's processes whole; `renewal` and `restart` keep theirs across their own waits, and `restart` across the setup's stop.
Each process runs in a session of its own, and a process that does not end once its input closes is killed with its process group alone, never with every process of its user.
It takes one JSON request a line on its standard input; the probe is the same program under `envoy-scenario-probe`, holding no credential.

Each named case of the one-machine setup is a subtest of `TestOneMachineComposeRoleSend`.
Five of them, `Postgres`, `Docker-group`, `port-squat`, `port-refusal` and `token-scan`, are subtests of `local-user`, which runs them first and then holds its own rows; so `local-user` fails where any of the five fails.

| case | subtest | what it holds |
| :--- | :--- | :--- |
| `straight-send` | `straight-send` | skips, naming why, until the role service's binary `cmd/role-service` exists: no service of the setup answers a role send made straight to it |
| `restore` | `restore` | skips, naming why, until the role service's binary exists: no service of the setup serves at a generation after a restore |
| `durable-write` | `durable-write` | the hub configuration `init` rendered (`rendered.conf`) parses, and its `jetstream` block sets `sync_interval: always` |
| `running-hub` | `running-hub` | the running hub's `/varz`, read inside its container where its monitor listens, reports `sync_always` and a file store limit at least `reconcile.FileStore(topology.Declared())` |
| `callout` | `callout` | every connection from the listener's address on the setup's network is the callout's user `listener/<machine>` in `connz?auth=1` |
| `database-user` | `database-user` | `role_service` and `broker` each sign in to their own database with the password of their own file, and each is refused the other's for want of `CONNECT` |
| `token-file` | `token-file` | the session trades and the listener answers its broker token 2xx; its key directory is mode 0700 with `key.pem` mode 0600, its own; the listener's, the provisioning job's (token and hub seed) and the issuer's volumes are each mounted by their service, the issuer and `init` alone (the seed by `init` and the provisioning job), Dispatch's two token directories (`DISPATCH_NATS_TOKEN_DIR` and `ENVOY_ACCOUNT_TOKEN_DIR`) and the socket's directory by the issuer alone, and nothing under the session's home by any service; the session is refused (`EACCES`) every regular file of every directory and volume any service mounts; the session connects to the issuer's socket and the probe is refused it; and the install script refuses a state directory on a tmpfs and one under `/run/user`, making neither |
| `Postgres` | `local-user/Postgres` | Postgres at its address on the setup's network answers the session's and the probe's sign-in with no password, as `postgres`, `broker`, `role_generation` and `role_service`, with its password request or its authentication error |
| `Docker-group` | `local-user/Docker-group` | neither the sessions' user nor the probe's is in the Docker socket's group, by the account files and by its running process's own groups |
| `port-squat` | `local-user/port-squat` | the hub's published port is below the floor of unprivileged ports; with the hub stopped, the probe is refused (`EACCES`) that port and binds a free port above the floor |
| `port-refusal` | `local-user/port-refusal` | the install script, run with an env file that sets `NATS_PORT` to the host's `net.ipv4.ip_unprivileged_port_start`, exits 1 with its refusal naming that setting and the floor, and leaves the file as it was |
| `token-scan` | `local-user/token-scan` | a scan, as the sessions' user, of the files it could have made or written in this run finds no JWT and no copy of the session's current access token, and the key directory holds only the key: under `/`, `/dev/shm`, `/run`, `/tmp` and `/var/tmp` (`find -xdev`, `/proc` and `/sys` pruned), the directories that user owns or can write, listed without a stat of any file, then in them each file it owns and each file of another owner it can write whose ctime is past the setup's start; each such file is read up to 1 MiB, and the test logs each file it did not read with why, and how long each pass took |
| `local-user` | `local-user` | its five subtests pass; only the hub's, the auth service's and the listener's ports are published, each on `127.0.0.1`; the probe gets the hub's `-ERR 'Authorization Violation'` there and at the hub's address on the setup's network, the listener's own 401 `{"error":"unauthorized"}` and the auth service's own OAuth error; it reads the hub's monitor neither at `127.0.0.1:8222` nor at the hub's address; the hub admits Dispatch's NATS token and refuses Dispatch's listener token, of the audience `envoy-listener`, with its authorization error; and a pod token the socket answered for a session is refused by the auth service when another key proves it, and traded when that key does |
| `provisioning-rerun` | `provisioning-rerun` | the provisioning job, started again over the store it provisioned, exits 0; each stream, its configuration and creation time, each durable consumer's, and the generation authority's rows are as they were; and every long-running service kept running, unstarted, and the listener's `/readyz` answers 200 |
| `renewal` | `renewal` | past the end of the session's first access token and pod token, every service's first token and both of the listener's first tokens, the listener answers the session's current broker token 2xx with a new access token, and the end of the session's registration in `oauth_pod_sessions` is later after the trade; a new session id, as `/clear` makes, trades, is registered and is answered; the sign-in record is still there |
| `restart` | `restart` | after a broker-token request the listener answered, every container stops; past the end of every token on disk, Docker alone starts the containers whose restart policy is `always` or `unless-stopped`, in the reverse of compose's start order; within 5 minutes the listener's `/readyz` answers 200; past the end of the access token the session traded before the stop, the same session's request with a new token is answered 2xx; and no one-shot service started again |

Not in these cases yet:
the role service's callout row, its token files, and its `/readyz` in `restart` and `renewal`, which need the role service;
the start of Dispatch through `up-dispatch.sh` as the user who starts Dispatch, with its identity preflight and `nats_token_dir_refusal`, and the listener's 2xx to Dispatch after Dispatch's first listener token ended, which need #13147's `dispatch.compose.yml`.

The script writes `cases.tsv` into the evidence directory: one line for each named case, in the table's order, `<case>`, a tab and its outcome, `pass`, `fail`, `skip` or `missing` (no event of its subtest in `go-test.json`), then, for a skip, a tab and the reason the test logged.
It fails unless `go test` exits 0 and every named case passed: a case that is skipped, failed or missing fails the run, and so does a skip of any other test.
So, until the role service exists, the run fails on `straight-send` and `restore`, and `cases.tsv` shows the outcome of every other case.

`ONE_MACHINE_COMPOSE_ROLE_SEND_EVIDENCE_DIR`, a fresh directory under `TMPDIR` when unset, keeps the transcript, `bun.log`, `envoy-image.log`, `go-test.json`, `go-test.stderr` and `cases.tsv`; a failed test logs the last 400 lines of each service's output and each process's own output into `go-test.json`.
The test removes the compose project and its volumes, the users and groups, `<parent>/<project>-setup`, `/var/lib/<project>` and its image tag when it ends; the `EXIT` trap removes what a killed test left, by the project's labels and names, under both parents, the built image and the scratch directory that holds the fetched Bun.
Every `docker run` of the test sets a CPU and a memory limit, and each container it starts is removed when the test ends.

**Controls.**
Each case fails, naming what it read, when the setup breaks its rule:
`durable-write` with a render that leaves `sync_interval` out;
`running-hub` with the hub started from stock flags in place of `nats.conf`;
`callout` with the listener given a static user;
`database-user` with one user shared by the role service and the auth service, or `CONNECT` left to `PUBLIC`;
`token-file` with a service's file written to a host directory the sessions' user can read, Dispatch's parent directory opened to it, the socket's directory opened to all users, or the install script's tmpfs or `/run` refusal removed;
`Postgres` with Postgres trust sign-in;
`Docker-group` with an install script that adds the sessions' user to `docker`;
`port-squat` with the hub's port published above the floor, which the probe then binds;
`port-refusal` with an install script without the floor refusal, which takes the port;
`token-scan` with a client identity that writes its pod token or access token to a file it makes, or to a file of another owner it can write in a directory it can write;
`local-user` with any of those, or with the listener started with no credential setting and `ENVOY_API_ALLOW_UNAUTHENTICATED=1`, the hub's monitor published or bound to every address, a hub user that needs no credential, an issuer that registers a session with no thumbprint, or Dispatch's listener token given the callout's audience;
`provisioning-rerun` with a job that exits non-zero, or recreates a store, on a provisioned hub;
`renewal` with a writer that writes each token once, an issuer that answers without registering again, or a client identity that keeps its first session id;
`restart` with a long-running service whose restart policy is `no`, a service that reads its token once, or a client identity that asks the socket once.

The first hosted run (51622907234) measured two parts: the Envoy image built in 291 seconds, and `go test` ran 72 seconds, 30 of them in the test, before the install script's refusal stopped it.
The rest is an estimate, not measured: about 20 minutes for the bring-up and the cases, so the whole proof takes about 30 minutes; `go test -timeout` is 45 minutes, inside the 120 minutes `setup-proofs.yaml` gives a job.
