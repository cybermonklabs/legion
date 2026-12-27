# one-machine-compose-role-send.sh

`one-machine-compose-role-send.sh` runs the real one-machine setup, its copied installation commands and the production role service on a disposable Linux host.
Sessions and an unrelated user's probe run as host processes without Docker access.
A passing run requires every selected case and control to finish successfully; a missing, skipped or failed case fails the script.

```sh
bash scripts/e2e/one-machine-compose-role-send.sh
ONEMACHINE_AUTHORITY_PATH=host bash scripts/e2e/one-machine-compose-role-send.sh

git push origin <commit>:refs/heads/setup-proofs/<commit>
gh workflow run setup-proofs.yaml -R cybermonklabs/legion --ref <branch> -f script=one-machine-compose-role-send
gh run download <run-id> -R cybermonklabs/legion -n setup-proof-one-machine-host-<run-id>-<attempt>
```

The push starts both setup proofs at that commit; delete the temporary branch after the run ends.
Workflow dispatch selects this proof alone once `.github/workflows/setup-proofs.yaml` is on the default branch.
The script prints `one machine compose role send e2e: PASS in <n>s` and exits 0 only after its cases pass.

## Inputs and partitions

The workflow builds one image at the selected commit and passes that same-run artifact to four independent jobs:

| `ONEMACHINE_AUTHORITY_PATH` | Setup |
| --- | --- |
| `integrated` | A new Dispatch on the setup's Docker network, with public-project classification. |
| `host` | An existing host-network Dispatch, adopted with its browser, database, identity, data volume and active updater preserved. |
| `host-disabled` | The host-preserving path with its updater initially stopped; the lifecycle must leave it stopped. |
| `named` | Dispatch-free role delivery under explicitly named private scope, plus standalone Dispatch compatibility controls. |

Unset, the script runs all four configurations in sequence.
Set, the variable must name exactly one row.
The workflow always runs all four selected Compose jobs, with `fail-fast: false`, and uploads each one's evidence on either outcome.
Its `setup-proofs-complete` job refuses a failed, cancelled, skipped or missing selected job; an AWS-only selection requires the Compose jobs to be skipped instead.

Each partition runs `TestOneMachineComposeRoleSend` in `packages/envoy/internal/singlenodetest` with `go test -tags onemachine -count=1 -timeout 45m -json`.
These are hosted proofs, not Bazel tests.
The 45-minute process bound and the workflow's 120-minute job bound remain separate from readiness, SEND and recovery bounds.
Provisioning may use the lifecycle's 2460-second startup transport allowance so that the common topology command can finish its own retirement wait.
The first start can take up to 20 minutes longer.
The setup adds no separate wait, freshness flag, observer or capacity override.

`ONEMACHINE_ENVOY_IMAGE` may name an image already loaded on the host.
The script checks its `org.opencontainers.image.revision` against the checkout's full commit; an image tag alone is insufficient.
Without that input it builds `packages/envoy/docker/Dockerfile` with `LEGION_COMMIT` set to the same commit.
`tested-image.txt` records the commit and actual image ID.
The workflow distributes `setup-image-<sha>-<run-id>-<attempt>`, never a prior run's verdict.

## Host and isolation

Use a disposable x86_64 Linux host with a rootful Docker Engine, Docker Compose, passwordless `sudo`, the Go version of `packages/envoy/go.mod`, `git`, `python3` with PyYAML, `curl`, `tar`, `od`, `ip` and `getent`.
The host's `net.ipv4.ip_unprivileged_port_start` must leave the setup's new published ports below the unprivileged floor.
The script fetches digest-pinned Bun and jj through `.github/scripts/ci-tools.sh` into its scratch directory, then installs the checkout's declared Bun dependencies.

The script refuses a host that already has any OS user or group it creates.
The sessions' user and probe have no membership in the Docker socket's group, including in their running processes.
Only the separate Dispatch operator gets Docker access.
The copied release lives below a root-owned, non-writable parent under `/srv` or `/var/lib`, not the hosted runner's writable `/opt`.
The real `single-node-install.sh` runs through `sudo` and creates the production directory permissions and groups.
No ownership, startup command, identity verifier or Docker command is replaced.

The setup's NATS image must match the repository's hub digest.
Postgres uses `testpg.Image`, the repository's PostgreSQL image with pgvector and pg_textsearch.
The external Dispatch database is separate from the setup's broker and generation databases and from any shared host database.
Each proof container has explicit CPU and memory limits.
Token writers use their supported one-minute lifetime, and the broker's access-token lifetime is shortened for renewal observations.

The session harness bundles the checkout's `envoy-client` and `cipher-client`, then runs under each process's real OS user, session ID and private key.
It uses issuer-socket identity and keeps session tokens in memory.
Each case owns and stops its processes, including their process groups, rather than killing every process of an OS user.
The operator-example case instead copies `/usr/local/share/legion/single-node-role.js` from the tested image and runs that self-contained artifact outside the checkout.
The independent holder uses its receive mode; the sender's service answer alone supplies no receipt.

## What the cases exercise

The `cases` array in `scripts/e2e/one-machine-compose-role-send.sh` is the required case inventory and assigns each case to its partition.
The Go subtests produce the outcomes; the script does not accept source inspection as a runtime result.

| Area | Required observations and controls |
| --- | --- |
| Installed lifecycle | Install and start the copied release; check image pins, identity, protected token directories and database compatibility before effects. Update Dispatch independently, preserve an explicit pin across setup upgrades, and exercise updater-driven changes. |
| Host adoption | Preserve the actual host-network composition, database, signing identity, browser address, trusted proxies and updater ownership. Refused adoption leaves the old service intact. Interrupted changes recover from the protected journal; a migrated or unreadable database never silently starts an older image. |
| Legacy role delivery | Wait for real readiness, perform authenticated READ and SEND through the callout, inspect the durable admission and physical copy, and receive that exact event through the holder's consumer relay. Retry the same authorized publication without another copy or executor action. |
| Project authority | Require current restricted Dispatch classification for public-only reach. On the same project key, missing, preparing and private states refuse delivery, while unreadable or stopped authority remains unavailable. Named-private delivery works without Dispatch. |
| Restricted transports | Exercise the normal verifier and public-visibility route on protected Unix sockets; refuse unrelated routes and queries. Require discovery and JWKS refresh through the configured socket. Stopped sockets or SOCKS routes must not fall back to live TCP, proxy, redirect or direct-TLS alternatives. |
| Capture authority | Use the production provisioning process and common topology command. Refuse mixed broker/provisioner releases and delay provisioning until the sole broker is healthy. Judge the final resolved static users and account layout before creation or subject widening. |
| Loaded hub config | Keep the NATS image unchanged while init renders changed configuration. An old-only user must be refused after the lifecycle restarts the stale hub and before capture. The control without that restart still admits the user and fails. |
| Recovery | Restore an older authority beside newer generation-qualified records. Recover above every observed generation, preserve admission/action identities and original times, replay the answered publication, and complete a stored-but-uncompleted action without another copy. |
| Durability and capacity | Parse the actual rendered configuration and read the running hub's `/varz`: `sync_always` and the canonical file-store capacity must hold. Stock flags without the required configuration fail. |
| Callout and database users | Observe distinct listener, Dispatch and role RPC/storage identities. Each database user signs into its own database and is refused another service's database. |
| Credentials and local users | Exercise distinct read-only Dispatch token directories, legitimate standalone and installed starts, and same-directory refusal. The unrelated user cannot trade a token, access Postgres without its password, use Docker, bind a protected port or read the monitor. Wrong-key token exchange and wrong-audience callout controls are refused. |
| Token persistence | Scan the session user's writable files and key directory for token bytes; retain the per-file unreadable/oversize diagnostics. The key remains private and no session JWT is stored on disk. |
| Renewal | Outlast the first session, pod, service and separate role-to-Dispatch credentials. Fresh role delivery and Dispatch's actual listener publication must succeed without process replacement. Initial-token-only readers fail. |
| Restart | Stop services past the expiry of their tokens, then let Docker alone restart the long-running containers out of dependency order. Require readiness and fresh delivery, including host Dispatch and both sockets, without rerunning one-shot jobs. |
| Provisioning rerun | Reapply to the already-provisioned store and preserve streams, consumers, creation times and authority rows, with the long-running services still serving. |

These requirements do not report a passing run.
The common topology implementation supplies the old-grant retirement rule; the setup does not duplicate its historical-connection experiment or infer an exemption from an empty volume.

## Evidence and cleanup

`ONE_MACHINE_COMPOSE_ROLE_SEND_EVIDENCE_DIR` names the output directory; unset, the script makes a fresh directory under `TMPDIR`.
Each partition's artifact is `setup-proof-one-machine-<partition>-<run-id>-<attempt>`.
Read all four artifacts and the aggregate job before qualifying a full Compose proof.

The directory holds the transcript, tool-install and image-build logs, `tested-image.txt`, `go-test.json`, `go-test.stderr` and `cases.tsv`, plus each configuration's detailed evidence.
`cases.tsv` records each required case as `pass`, `fail`, `skip` or `missing`; a skip also records its reason.
A successful parent test cannot hide a missing or skipped child case.
Admission/copy records, holder receipts, token expiry times, actual identity and transport observations, lifecycle journals and negative-control results remain separate evidence.
No evidence file may contain token bytes.

Failure output includes service logs and each process's own output.
Cleanup removes only this run's containers, volumes, copied release, state, users, groups and image tags, by the run's exact names and labels.
The external Dispatch fixture is removed before its setup network.
The script's `EXIT` trap handles a killed test as well as an ordinary exit.

The workflow and transcript record image-build and test durations separately.
A local harness or compile-only pass does not establish Docker startup, loaded hub configuration, auth-callout isolation or successful public delivery.
