# one-machine-compose-role-send.sh

- `one-machine-compose-role-send.sh`

  the real `packages/envoy/deploy/compose/single-node.compose.yml`, installed by its `single-node-install.sh` through `sudo`, with a session and another user's probe as host processes under OS users of their own: role sends through the role service, what the setup keeps apart, token renewal, a restart, and the move from the last release's setup and back

```sh
bash scripts/e2e/one-machine-compose-role-send.sh     # → "one machine compose role send e2e: PASS in <n>s", exit 0, once every named case passes
git push origin <commit>:refs/heads/setup-proofs/<commit>     # both setup proofs at <commit>, on a GitHub-hosted ubuntu-24.04 runner, through .github/workflows/setup-proofs.yaml; delete the branch once the run ends
gh workflow run setup-proofs.yaml -R cybermonklabs/legion --ref <branch> -f script=one-machine-compose-role-send     # the same for this proof alone, once that workflow is on main
gh run download <run id> -R cybermonklabs/legion -n setup-proof-one-machine-compose-role-send-<run id>-<attempt>     # the run's evidence directory, cases.tsv in it
```

A reader of a hosted run downloads its artifact `setup-proof-one-machine-compose-role-send-<run id>-<attempt>`, which holds the evidence directory whatever the outcome, and reads each named case's outcome in its `cases.tsv`.

Runs on a disposable x86_64 Linux machine, such as a GitHub-hosted `ubuntu-24.04` runner, with a rootful Docker Engine and its Compose plugin, passwordless `sudo`, the `go` of `packages/envoy/go.mod`, `git`, `python3` with PyYAML (`python3-yaml`), `curl`, `tar`, `od` and `getent`, whose `net.ipv4.ip_unprivileged_port_start` keeps its default, since the setup publishes its ports below it.
It needs nothing else installed: it fetches the Bun of `.github/ci-tools.yaml`'s `bun-linux-x64` row (`bun-linux-x64-baseline` on a CPU without AVX2) through `.github/scripts/ci-tools.sh`, which holds it to that row's digest, into a scratch directory first on its `PATH`, and runs `bun install --frozen-lockfile --ignore-scripts` in the checkout.
It makes and removes OS users and groups, so it refuses a machine that already has `envoy-single-node`, `envoy-scenario-session`, `envoy-scenario-probe`, `envoy-scenario-dispatch`, `envoy-sessions` or `envoy-dispatch`.
It builds the Envoy image of the checkout's commit once, from `packages/envoy/docker/Dockerfile`, and runs `TestOneMachineComposeRoleSend` and `TestOneMachineComposeMove` (`packages/envoy/internal/singlenodetest`, behind `//go:build onemachine`) with plain `go test -tags onemachine -json` in `packages/envoy`, the image named in `ONEMACHINE_ENVOY_IMAGE` and the compose project in `ONEMACHINE_PROJECT`.
`ONEMACHINE_POSTGRES_IMAGE` takes the image that `bazel/images/images.MODULE.bazel` pins as `ci_pgvector_textsearch`, and `ONEMACHINE_EVIDENCE_DIR` names the proof's evidence directory.
The initial build leaves Dockerfile build arguments at their defaults, as `up-dispatch.sh` does, so its required `docker compose up -d --build` uses the same Dockerfile, input bytes, file modes and daemon build cache.
The test copies the tracked checkout files without changing their modes and compares the built image's filesystem layers with the running Dispatch image's layers.
Compose may add image metadata, which is why the check compares layers rather than image IDs.
The Dockerfile-specific ignore file, `packages/envoy/docker/Dockerfile.dockerignore`, keeps the infrastructure sources that the Dockerfile compiles.
Without `ONEMACHINE_ENVOY_IMAGE` both tests skip, and the script counts a skip as a failure.
It proves the head of the checkout it runs in, whose Envoy image it builds.

The cases of `TestOneMachineComposeRoleSend` share one bring-up of a new installation, and `restart`, which stops the whole setup, runs last.
`TestOneMachineComposeMove` starts from the earlier setup, whose compose file `testdata/earlier.compose.yml` holds: a hub that runs as root and takes no credential, and a listener, both on the host's network and on free ports.
It is the compose file of release 51.1.2, with two differences: the provisioning job runs the `envoy-infra` of the release's image, where that file builds the program from its checkout, and the settings that the case leaves unset are left out.
`move-in-place` runs it with that release's own image, pinned by digest and pulled from ghcr.io, and `image-alone` with the image of this checkout.
The test makes the sessions' user `envoy-scenario-session`, the user who starts Dispatch `envoy-scenario-dispatch` and another user `envoy-scenario-probe` with `useradd`, each with a home of its own.
Only `envoy-scenario-dispatch` joins the group that owns the Docker socket; the sessions' user and probe never do.
It copies the compose file and the install script into `<parent>/<project>-setup/compose`, as the guide has the operator do, with a `.env` that sets `ENVOY_IMAGE_TAG` and `ENVOY_MACHINE_ID`, tags the built image as `ghcr.io/cybermonklabs/legion/envoy:0.0.0-<project>`, a release version as the install script asks, and runs `sudo single-node-install.sh --sessions-user envoy-scenario-session --dispatch-user envoy-scenario-dispatch --state-dir /var/lib/<project>` there.
The install script refuses a compose directory that any user other than root, the setup's uid and the user who starts Dispatch can write, itself or through a directory above it, and a hosted runner's `/opt` is mode 0777.
So `<parent>` is the first of `/srv` and `/var/lib` that is, with every directory above it, a directory owned by root that neither the group nor other users can write and other users can pass; the test fails, naming each refusal, where neither is.
`/srv` is root's own 0755 directory on Ubuntu, for what the machine serves; `/var/lib` already holds the state directory, which the install script checks by the same rule.
Docker Compose then runs the compose file from that directory with an override file that changes only these: the hub's image becomes `testnats.HubImage`, this repository's copy at the digest the compose file pins, and the test fails where the two digests differ; each service built from the Envoy image is never pulled; each service gets `cpus: 1` and `mem_limit: 1g`, PostgreSQL `cpus: 2` and `mem_limit: 2g`; the issuer runs with `--lifetime=1m`, its shortest token lifetime; and the auth service with `BROKER_ACCESS_TOKEN_SECONDS=60`, so a session's access token lasts one minute.
That setting's floor is 1 second, a token too short to be presented before it ends, so the proof takes one minute, the issuer's own floor.
A service image from outside this repository's ghcr.io package fails the test before anything starts.

`standalone-dispatch-credential` starts one external Dispatch Postgres fixture from the pinned pgvector-textsearch image, with 2 CPUs, 2 GiB of memory and 1 GiB of shared memory, on the setup's existing network.
It gives that fixture a new database and random password and uses neither the setup's broker database nor any host database.
The fixture's `people` row supplies the owner required to create a proof project; all project, issue and mention writes use Dispatch's real HTTP API.
It copies the install script's two directory settings unchanged into the Dispatch compose environment, then invokes the copied real `up-dispatch.sh` as `envoy-scenario-dispatch`.
No Docker command, identity verifier or start script is replaced.
Dispatch stays running for the cases after it, and `move-in-place` starts one of its own the same way.

The session is `session.ts` beside the test, which `bun build` bundles from the checkout's `packages/envoy-client` and `packages/cipher-client` at the head; the bundle and the `bun` the script fetched are copied into `<parent>/<project>-setup/bin`, which every user can read and only root can write, and the session and the probe run them from there.
The session trades through `brokerCredential` with the guide's session settings (`NATS_AUTH=broker`, `AGENT_SECRETS_MACHINE_IDENTITY=issuer-socket`, the socket the install script made, the auth service's published URL, and `AGENT_SECRETS_KEY_DIR=~/.local/state/envoy-single-node`), so `packages/cipher-client` asks the issuer's socket for a pod token at each trade.
It runs as `envoy-scenario-session` through `sudo -u` and `setsid`, with an environment of only those settings; the person's sign-in record that its state directory holds, with the settings that name a sign-in client for it, is written once, by a session process that the bring-up starts and stops.
Each case that needs a session or a probe starts its own and stops it when the case ends, so a case that fails leaves the next case's processes whole; `renewal` and `restart` keep theirs across their own waits, and `restart` across the setup's stop.
Each process runs in a session of its own, and a process that does not end once its input closes is killed with its process group alone, never with every process of its user.
It takes one JSON request a line on its standard input; the probe is the same program under `envoy-scenario-probe`, holding no credential.

Each named case is a subtest of one of the two tests, and a case fails where any subtest of its own fails.

A session's role send in these cases is a request that the session makes on the hub with its own broker token, on `envoy.roles.v1.send.session.<session>.<context>`.
Dispatch's is a request that the test makes with Dispatch's own NATS token, on `envoy.roles.v1.send.dispatch.single-node`, since no Dispatch of this release makes one yet.
"Stored" is read from the event stream with the listener's own credential: each message that holds the send's text, with its sequence and subject.

| case | what it holds, and its control |
| :--- | :--- |
| `live-holder` | a send to a role with a live holder answers `delivered` and names the holder, and the holder gets the message once, and no second time within 5 seconds, from the session that sent it |
| `no-holder` | a send to a role with no holder answers `stored`, and the next session that claims the role gets it once: a session's message, Dispatch's comment and Dispatch's event of an issue; control: the same sender's message for another role does not reach that holder |
| `same-id` | the same send again answers `stored` with the first event id and leaves the stored copies as they were; control: the same text under another id stores one more |
| `both-routes` | one id by two routes is stored once, and the second answer names the first event: a session's message and Dispatch's comment, each by the role service and the listener's own route in both orders, and an event that Dispatch's own credential first wrote into the stream, then by the role service; control: the same text under another id stores one more |
| `no-listener` | with the listener stopped, a send answers `unavailable` with no reason within 5 seconds, and nothing is stored; control: the same id is `stored`, once, after the listener runs again |
| `forged-hand-over` | at the hub, a session, the listener, Dispatch and the static user `buckets` may not publish a hand-over on `envoy.roles.v1.pass.send`, with a reply address in the role service's own inbox and a comment in Dispatch's name, and none is stored; a session, Dispatch and `buckets` may not subscribe to it, in its queue or outside, nor the listener outside the queue, nor the role service; a session may not publish on another session's send subject, and a send that names another session is `refused` with `sender_mismatch`; controls: the listener may join the queue, the role service may publish, and the session's own send is `stored` |
| `running-hub` | the running hub's `/varz`, read inside its container where its monitor listens, reports `sync_always`; the configuration it started with is what `init` rendered; and the provisioning job refuses a hub whose started configuration differs, and runs again once the hub restarted |
| `callout` | every connection from the listener's address on the setup's network is the callout's user `listener/<machine>` in `connz?auth=1`, and the role service's one connection is `role-service/<its account>` |
| `database-user` | `broker` signs in to its database with the password of its own file; Postgres holds no other database but `postgres`, no other user that logs in but the superuser, and no right of `PUBLIC` to connect to `broker` |
| `provisioning-rerun` | the provisioning job, started again over the store it provisioned, exits 0; each stream, its configuration and creation time, and each durable consumer's are as they were; and every long-running service kept running, unstarted, and the listener's and the role service's `/readyz` answer 200 |
| `standalone-dispatch-credential` | the real `up-dispatch.sh`, run as the user who starts Dispatch with the install script's two directories, refuses one directory given for both before it makes a container, then passes both preflights and starts the real Dispatch; its PID 1 is `envoy-dispatch`, its only credential binds are the two distinct read-only directories and the unset legacy file's `/dev/null`, and the hub holds its connection as `dispatch/single-node` |
| `private-project` | the setup's own provisioning made the bucket; once Dispatch lists a project as private, a send to it from a session whose token does not name it is `refused` with `forbidden_caller`, as the listener's own route answers 403, and stores nothing, and Dispatch's send to it is `stored`; with `ENVOY_PRIVATE_PROJECTS` naming the project and `docker compose up` run again, a session's send to it is `stored`; control: the refused session's send to a public project is `stored` |
| `local-user` | its subtests, below, hold; only the hub's, the auth service's and the listener's ports are published, each on `127.0.0.1`; the probe gets the hub's `-ERR 'Authorization Violation'` there and at the hub's address on the setup's network, the listener's own 401 and the auth service's own OAuth error; it reads the hub's monitor neither at `127.0.0.1:8222` nor at the hub's address; the hub admits Dispatch's NATS token and refuses its listener token; and a pod token that the socket answered for a session is refused by the auth service when another key proves it, and traded when that key does |
| `standalone-reconnect` | the hub's published port is below the floor of unprivileged ports; with the hub stopped, the probe is refused (`EACCES`) that port and binds a free port above the floor; Dispatch connects again once the hub runs; and the install script refuses an env file that publishes the hub at the floor |
| `renewal` | past the end of the session's first access token and pod token and of every service's first token, a role send of the same session is `stored`, by a role service that did not restart and whose token file was replaced; the listener answers the session on another route, and its registration ends later than before; the hub holds Dispatch's connection; the unchanged Dispatch process sends a real comment mention through `POST /v1/messages/send` as `dispatch`, which the listener takes from its identity alone, and the listener records it as accepted; under a new session id, the listener answers and a role send is `stored`; the person's sign-in record is still there; controls: the same source from the session's broker token is 403, and Dispatch's expired first token is 401 |
| `restart` | after two role sends that were answered, one of them to a role that stays empty, every container stops; past the end of every token on disk, Docker alone starts the containers whose restart policy is `always` or `unless-stopped`, in the reverse of compose's start order; within 5 minutes the listener's and the role service's `/readyz` answer 200; the same session's request on another route is answered under a new token and its role send is `stored`; the message that waited reaches the role's next holder; and no one-time container ran again |
| `move-in-place` | on release 51.1.2's setup a session claims a role and a message is kept for another; the earlier setup stops with `docker compose down`, and the install script and `docker compose up` run under the same project; every file of the earlier hub belongs to the setup's user, the message is stored once and reaches the role's next holder, the earlier claim still holds, and Dispatch connects to the hub and the listener with its two tokens; a second message is kept, the setup stops, the earlier compose file starts on the same volume, and the next holder there gets the message; control: with the owner of the volume's top directory changed alone, the hub refuses to start with `storage directory is not writable` |
| `image-alone` | on the earlier compose file with this checkout's image, the listener's `/readyz` answers 200 and it logs that it takes no hand-over; a hand-over that a client with no credential publishes in Dispatch's name, with a reply address in the role service's inbox, finds no subscriber and does not reach the role's holder; a role message through the listener's own route does |

The subtests of `local-user`:

| subtest | what it holds, and its control |
| :--- | :--- |
| `Postgres` | Postgres at its address on the setup's network answers the session's and the probe's sign-in with no password, as `postgres` and `broker`, with its password request or its authentication error |
| `Docker-group` | neither the sessions' user nor the probe's is in the Docker socket's group, by the account files and by its running process's own groups |
| `closed-files` | the probe, a third OS user, is refused (`EACCES`) at the issuer's socket directory, at the socket and at `private/`; the probe and the sessions' user are refused at Dispatch's two tokens and at every file that `init` wrote on a volume, both at its path and bound alone at a path that every user can pass, where its own mode is what refuses; controls: the sessions' user enters the socket's directory and connects, the user who starts Dispatch enters `private/`, and the probe reads each file while its mode is 0644 |
| `token-files` | the session's key directory is mode 0700 with `key.pem` mode 0600, its own; each token's and key's volume is mounted by its reader, its writer and `init` alone, and the role service mounts its token and nothing else, read-only; and the session can open none of the files that any container mounts |
| `token-scan` | a scan, as the sessions' user, of the files it could have made or written in this run finds no JWT and no copy of the session's current access token, and the key directory holds only the key; each file is read up to 1 MiB, and the test logs each file it did not read with why |
| `install-refusals` | the install script exits 1 with its own reason for a state directory in one that the probe's user can write, an env file that names a token directory the probe can read, the sessions' user as the user who starts Dispatch, and a state directory on a tmpfs or under `/run`, and makes none of them |

The setup gives a Legion daemon no account, so no case has one.

The script writes `cases.tsv` into the evidence directory: one line for each named case, in the first table's order, `<case>`, a tab and its outcome, `pass`, `fail`, `skip` or `missing` (no event of its subtest in `go-test.json`), then, for a skip, a tab and the reason the test logged.
It fails unless `go test` exits 0 and every named case passed: a case that is skipped, failed or missing fails the run, and so does a skip of any other test.

`ONE_MACHINE_COMPOSE_ROLE_SEND_EVIDENCE_DIR`, a fresh directory under `TMPDIR` when unset, keeps the transcript, `bun.log`, `envoy-image.log`, `go-test.json`, `go-test.stderr` and `cases.tsv`.
`dispatch-up.log` records the real preflight and cache-backed Compose start.
`dispatch-start.json` records the start user, container, image, cache-layer comparison, first listener-token end and same-directory refusal.
`dispatch-token-binds.json` records the running container's exact credential binds and runtime paths, and `dispatch-session-refusals.json` records the session's file refusals.
The files of `move-in-place` begin with `move-`.
`dispatch-renewal.json` records the expired-token and session-token controls, token end times, real Dispatch comment id and listener's accepted request record, including `credential=oidc`, Dispatch's principal and the 2xx status.
No evidence file holds token bytes.
A failed test logs the last 400 lines of each setup and Dispatch fixture service's output and each process's own output into `go-test.json`.
The test removes the Dispatch containers, external Postgres fixture and Dispatch data volume before removing the setup network, then removes the users, groups, copied checkout, state and image tags.
The `EXIT` trap handles a killed test by exact labels `com.docker.compose.project=<project>`, `com.docker.compose.project=<project>-dispatch` and `legion-e2e-run=<project>`, and exact paths under `/srv`, `/var/lib` and its own scratch directory.

**Negative controls.**
Each build below breaks one rule of the setup, and the case beside it then fails, naming what it read.
Make the one change on a branch from the head under test, push it as `setup-proofs/<name>`, and read `cases.tsv` of its run.
A path with no other root is under `packages/envoy`, and the compose files and the install script are in `packages/envoy/deploy/compose`.

| the build | how it is made from the head | what fails |
| :--- | :--- | :--- |
| a role service that answers without asking a listener | `internal/roleservice/server/pass.go`: `handOver` returns `stored` in place of its request | `no-listener` |
| a hand-over that gives a message a new id | `internal/roleservice/server/pass.go`: write a random `dedupe_key` into the envelope and use it as `PublicationID` in `RolePassRequest` | `same-id`, `both-routes` |
| the listener's publish run with no verified caller | `cmd/listener/role_pass_send.go`: `withPassedCaller` returns its context without `withBrokerCaller` | `private-project` |
| the caller handed over without its projects | `internal/roleservice/server/pass.go`: clear `Caller.Scope.Projects` in `RolePassRequest` | `private-project` |
| Dispatch handed over as a caller with an empty list of projects | `cmd/listener/role_pass_send.go`: for `RoleCallerDispatch`, `withPassedCaller` returns `withBrokerCaller` with the scope `public` and no project | `private-project` |
| grants that let another user publish the hand-over | `natsgrant/role.go`: add `native.RolePassSubject` to what `roleCaller` lets a caller publish | `forged-hand-over` |
| a long-running service with another restart policy | `single-node.compose.yml`: `restart: "no"` on `postgres`, `nats`, `issuer`, `broker`, `role-service` or `listener` | `restart` |
| a service that never tries again when what it needs is missing at its start | `cmd/role-service`, `cmd/listener` or `cmd/cipherd`: make its first connection's failure final while the process runs on | `restart` |
| a client identity that asks the socket once | `packages/cipher-client/src/issuer-socket-identity.ts`: `read` keeps its first answer and returns it again | `restart` |
| a writer that writes each token once | `cmd/envoy-identity/internal/tokenfile/tokenfile.go`: `keep` returns after its first write | `renewal` |
| a listener that reads either of its tokens once | `natscred/service.go`: `serviceFile.Read` keeps its first answer; or the same for the token of `ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE` | `renewal` |
| Dispatch's listener token bound as one file | `dispatch.compose.yml`: bind `token` of `ENVOY_ACCOUNT_TOKEN_DIR` in place of the directory | `renewal` |
| an issuer that answers a renewal without registering again | `cmd/envoy-identity/internal/issuer/sessions.go`: call `register` only for a pod that `pod` just made | `renewal` |
| a client identity that keeps the first session id | `packages/cipher-client/src/issuer-socket-identity.ts`: `forSession` returns the identity of the first session it was asked for | `renewal` |
| a client that takes a person's sign-in | `packages/cipher-client/src/environment.ts`: choose the sign-in record before the `IssuerSocketIdentity` branch | `renewal` |
| a hub on stock flags | `single-node.compose.yml`: leave `--config` out of the command of `nats` | `running-hub` |
| one setup's hub image changed alone | `single-node.compose.yml`: another digest for `nats` | `TestSetupHubPinsEqualHubImage` in `packages/envoy/infra/aws/rendering` |
| a listener that answers with no credential | `single-node.compose.yml`: `ENVOY_API_ALLOW_UNAUTHENTICATED: "1"` on the listener, with its other credential settings left out | `local-user` |
| a hub with a user that needs no credential | `infra/singlenode/init.go`: render the hub's configuration with a `no_auth_user` | `local-user` |
| a Postgres that trusts a sign-in | `single-node.compose.yml`: `POSTGRES_HOST_AUTH_METHOD: trust` and no `--auth-host` | `local-user` |
| a published monitor | `single-node.compose.yml`: publish `127.0.0.1:8222:8222` on `nats`, with the monitor bound to every address | `local-user` |
| a socket directory open to every user | `single-node-install.sh`: `chmod 2755` for the socket directory | `local-user` |
| a key or a password that another user can read | `infra/singlenode/init.go`: write each secret with mode 0644 | `local-user` |
| a session registered without its key | `cmd/envoy-identity/internal/issuer/sessions.go`: leave the thumbprint out of the registration | `local-user` |
| Dispatch's listener token with the callout's audience | `single-node.compose.yml`: `envoy-nats` in place of `envoy-listener` in the second `--readable-token` | `local-user` |
| a client that writes its token to disk | `packages/cipher-client/src/issuer-socket-identity.ts`: `read` writes its answer into the key directory | `local-user` |
| an install script that checks no owner and no mode | `single-node-install.sh`: `check_writers` returns at once | `local-user` |
| a hub published above the limit for ordinary ports | `single-node.compose.yml`: `4222` as the default of `NATS_PORT`, and the install script without its check of the ports | `standalone-reconnect` |
| token directories closed to the user who starts Dispatch | `single-node-install.sh`: `chmod 0700` for `private/` | `standalone-dispatch-credential` |
| an `init` that changes the owner of the volume alone | `infra/singlenode/init.go`: leave out the calls of `ownTree` | `move-in-place` |
| another volume for the hub | `single-node.compose.yml`: rename the volume `nats-data` | `move-in-place` |
| a hub whose store is outside its volume | `single-node.compose.yml`: `--store_dir=/tmp/data` on `nats` | `move-in-place` |
| a listener that takes hand-overs on a hub without the callout | `cmd/listener/role_pass.go`: `takesNoRolePass` returns the empty string | `image-alone` |

A run takes about 291 seconds to build the Envoy image on a hosted runner; `go test -timeout` is 75 minutes, inside the 120 minutes that `setup-proofs.yaml` gives a job.
