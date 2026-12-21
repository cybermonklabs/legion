# shared-clone-kind.sh

Two issue pods on a throwaway kind cluster under gVisor each provision one blobless clone of `tmux/tmux`.
Each clone starts with narrow refs, no tags and no legacy repository directory or mount.

```sh
bash scripts/e2e/shared-clone-kind.sh     # → "shared clone kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=shared-clone-kind     # the same, on a GitHub-hosted runner, at the branch's head
```

Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`;
it installs kind v0.33.0 by sha256 and makes the cluster on that release's node image as `.github/ci-images.yaml` copies it by digest ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_install_kind`), unless `LEGION_E2E_KIND` names a kind, whose own default node image it then takes.
Its cluster is the lib's, `legion-shared-clone-<pid>`, deleted on any exit.
A GKE Autopilot cluster cannot run it in a Job, since its policy refuses a privileged container (`autogke-disallow-privilege`), so `.github/e2e-scripts.json` lists it as a hosted proof, `dispatch_only`:
e2e.yaml runs it on a `workflow_dispatch` at a branch, whose checkout is the branch's head, and never on the nightly's main.
The pods run the worker image of the checkout's own commit, since the image's `legion` runs each
pod's `workspace-init`:
`LEGION_E2E_IMAGE`, by digest, or, where it is unset, the digest the registry gives
`ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which a dispatch of `worker-image.yaml`
on the branch publishes, and which e2e.yaml's `head-worker-image` job builds before the proof starts; the run fails naming the tag when the registry has none.
`sharedCloneLiveResources` lets both issue pods fit on one hosted runner.

| Check | What it proves |
| --- | --- |
| `launch` | The daemon's runtime starts both issue pods under gVisor using the same repository. |
| `provision` | Both pods have one init container, `workspace-init`, which exits 0. |
| `gvisor-kernel` | The `roles` container sees the gVisor kernel. |
| `no-feed` | Neither pod has the old `/legion/feed` directory or a mount there. |
| `refs` | Each clone holds the default branch, its own issue ref and the expected origin refs, without tags. |
| `blobless` | Both clones store the `blob:none` filter, name `origin` as the promisor remote, and leave objects from the default branch's history absent locally. |
| `clone-config` | The refspecs, no-tags settings and disabled automatic maintenance apply to the clone. |
| `fsck` | `git fsck --connectivity-only --no-dangling` passes on both clones. |
| `keep-refs-packed` | The launcher packs the initial refs and all 500 planted refs within 150 seconds without changing their targets. |
| `logs` | Git and Jujutsu agree on `origin/master` when the architect reads it. |
| `plain-fetch` | Plain Git and Jujutsu fetches keep the narrow refs. |
| `named-fetch` | Jujutsu can fetch a branch by name and find its `@origin` bookmark. |

The agent is a sleep stub, the store answers for the issue's first launch, and the credentials are placeholders for a public repository.
The daemon's loader and runtime, Agent Sandbox pods, Git and Jujutsu run as they do in a deployment.
`SHARED_CLONE_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the `legion.yaml` and both issue pods' manifests.
