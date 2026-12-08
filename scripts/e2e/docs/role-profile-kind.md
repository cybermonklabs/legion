# role-profile-kind.sh

- `role-profile-kind.sh`

  `role-profile-tmux.sh`'s launches and reads, every role on Oh My Pi, on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof at a branch's head alone: the whole daemon runs on its Sandbox runtime, and every launch is a pod of the worker image of the checkout's commit

```sh
bash scripts/e2e/role-profile-kind.sh   # -> "role profile kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=role-profile-kind
```

It runs [`role-profile-tmux.sh`](./role-profile-tmux.md#role-profile-tmuxsh)'s driver on the Sandbox runtime, on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor from [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh), `legion-role-profile-<pid>`.
The five legs are `rebuilt`, `rebuilt-replace`, `rebuilt-overlay`, `rebuilt-no-role-files` and `rebuilt-legion-role-files`.
Every role runs Oh My Pi, so ordinary-session controls and negative-control mutations are `role-profile-tmux.sh`'s.
The driver's bound is 300 minutes (`-test.timeout`).
The whole daemon boots its own Sandbox runtime factory, image probe included, and each launch is a pod of the worker image `ghcr.io/cybermonklabs/legion-worker` publishes for the checkout's commit (`sha-<first 12 hex>`), read anonymously by digest; `LEGION_E2E_IMAGE` names another.
The image is published for a branch's head alone, so the hosted row is `dispatch_only`: run `worker-image.yaml` on the branch first.
The driver runs as a static binary in a container on the kind network, every service of its own bound on that container's address, which the pods reach, beside a Postgres container that holds the daemon's store and the pods' session database.

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `bun`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `sha256sum` and `sha512sum`; `bun` installs the checkout's `node_modules`, whose shipped skills and start-text markers the driver reads.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The cluster, the containers and the work directory are deleted on any exit.
One role runs at a time, so the cluster holds one issue pod of the run at a time.
`ROLE_PROFILE_KIND_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the driver's `proof.log`, every request, each leg's daemon log, each copy of the scratch repository and `report.json`, and, on a failure, what the cluster held.
