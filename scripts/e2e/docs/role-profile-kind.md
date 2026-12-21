# role-profile-kind.sh

- `role-profile-kind.sh`

  `role-profile-tmux.sh`'s launches and reads, every role on Oh My Pi, on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof at a branch's head alone: the whole daemon runs on its Sandbox runtime, and every role runs in a pod of the worker image of the checkout's commit

```sh
bash scripts/e2e/role-profile-kind.sh   # -> "role profile kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=role-profile-kind
```

It runs [`role-profile-tmux.sh`](./role-profile-tmux.md#role-profile-tmuxsh)'s driver on the Sandbox runtime, on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor from [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh), `legion-role-profile-<pid>`.
The five legs are `rebuilt`, `rebuilt-replace`, `rebuilt-overlay`, `rebuilt-no-role-files` and `rebuilt-legion-role-files`.
Every role runs Oh My Pi, so ordinary-session controls and negative-control mutations are `role-profile-tmux.sh`'s.
The driver's bound is 300 minutes (`-test.timeout`).
The whole daemon boots its own Sandbox runtime factory, image probe included, and every role runs in a pod of the worker image `ghcr.io/cybermonklabs/legion-worker` publishes for the checkout's commit (`sha-<first 12 hex>`), read anonymously by digest; `LEGION_E2E_IMAGE` names another.
The image is published for a branch's head alone, so the hosted row is `dispatch_only`, and e2e.yaml's `head-worker-image` job builds it before the proof starts.
The driver runs as a static binary in a container on the kind network, every service of its own bound on that container's address, which the pods reach, beside a Postgres container that holds the daemon's store and the pods' session database.
The script builds a static listener and `fixturebuckets` in the driver's binary directory and passes that directory through `LEGION_E2E_PREBUILT_ENVOY`.
The driver provisions its own NATS through the same server's loopback address and port before starting the listener.

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `bun`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `sha256sum` and `sha512sum`; `bun` installs the checkout's `node_modules`, whose shipped skills and start-text markers the driver reads, and bundles the fake broker.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, served over https under a CA `openssl` makes, and the `broker-registrations` check fails a run in which the daemon registered no role's session there.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The cluster, the containers and the work directory are deleted on any exit.
After capture, the driver releases an issue's Sandbox once every selected role is confirmed stopped or failed.
It waits for that issue's pods to disappear before the next issue starts.
An unread or absent claim listing, or a stop that does not land in time, leaves cleanup until the leg ends.
In that case, the next issue can start beside the earlier pod.
The root architect and planner share an issue Sandbox, retained until both captures finish.
The controller and repository cache use separate pods.
After the daemon stops, leg cleanup deletes all remaining Sandboxes labelled with that leg's nonce project.
It waits for their pods to disappear before the next leg boots.
Cleanup lasts at most three minutes, limited further to five seconds before the test deadline.
Deletion, list or timeout errors fail the proof.
Cleanup preserves unrelated projects and the shared model-route ConfigMap.
Before deletion, the driver saves scoped metadata, status, events and available container logs.
Issue evidence uses `legs/<leg>/pre-cleanup/<issue>/`.
Leg-wide evidence uses `legs/<leg>/pre-cleanup/project/`.
Evidence is captured even before successful cleanup because later request assertions can fail.
Pod and Sandbox specs are not saved because they can contain launch credentials.
Snapshots contain `sandboxes.json`, `pods.json`, `events/sandbox-<name>.json`, `events/pod-<name>.json` and `logs/<pod>/<container>.log`.
Restarted containers also have `<container>.previous.log`.
Log capture streams the last 200 lines, up to 1 MiB per log.
Unavailable API reads or log streams produce sibling `.error.txt` files with the reason, not empty success.
Evidence capture has a one-minute budget within the cleanup bound.
Each API or log request has a ten-second limit.
After a log stream opens, any copy or stream/file close error fails the proof before deletion.
The driver saves the reason in a sibling `.error.txt` file when possible.
Other evidence-file write or close errors also prevent deletion.
`ROLE_PROFILE_KIND_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the driver's `proof.log`, every request, each leg's daemon log, each copy of the scratch repository and `report.json`, and, on a failure, what the cluster held.
