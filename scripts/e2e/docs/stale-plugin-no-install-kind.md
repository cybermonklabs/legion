# stale-plugin-no-install-kind.sh

- `stale-plugin-no-install-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof
  at a branch's head alone, the head's daemon serves a Claude Code worker whose launch installs no
  plugin on the older contract its pod image's claude-envoy declares, and never relaunches it for
  its plugin, across a restart onto the head's own image and two orphan sweeps

```sh
bash scripts/e2e/stale-plugin-no-install-kind.sh     # → "stale plugin no-install kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=stale-plugin-no-install-kind     # the same, on a GitHub-hosted runner, at the branch's head
```

An automatic plugin-contract refresh waits for the background work a role reports before it replaces the role's process.
A claim whose launch installs no plugin keeps the policy it had before that wait: a Claude Code role in an issue pod, whose plugin is the pod image's own claude-envoy, is served on the contract it registered with and is never relaunched for its plugin, since only a new image moves that plugin (`supervise.Machine.staleRegistration`, `supervise.StaleRefusesCalls`, `noPluginInstall`, `staleForTheLane` and `claimsToRefresh` in `internal/daemon/daemon.go`, and api's `staleClaim`).
`TestAClaudeCodeClaimOnAnotherContractKeepsItsPod` (`internal/daemon/podupdate_drift_kinds_test.go`) holds that over a fake runtime.
This control holds it with a real Claude Code, the claude-envoy of an older worker image and the head's whole daemon on a real cluster.

Runs on an amd64 (x86_64) Linux host only, whose `HEAD` is pushed to cybermonklabs/legion, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`;
it installs kind v0.33.0 by sha256 and makes the cluster on that release's node image as `.github/ci-images.yaml` copies it by digest ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_install_kind`), unless `LEGION_E2E_KIND` names a kind, whose own default node image it then takes.
Its cluster is the lib's, `legion-stale-no-install-<pid>`, and its Postgres and its NATS server, on [`lib/nats-image.sh`](./lib/nats-image.md#libnats-imagesh)'s image, are containers of its own on the kind network; each is deleted on any exit.
`.github/e2e-scripts.json` lists it as a hosted proof, `dispatch_only`, for [`shared-clone-kind.sh`](./shared-clone-kind.md#shared-clone-kindsh)'s reason, with `head_worker_image`:
e2e.yaml runs it on a `workflow_dispatch` at a branch, whose checkout is the branch's head, after its `head-worker-image` job has built that head's image.

The run takes two worker images.
The head's is `LEGION_E2E_IMAGE`, by digest, or, where it is unset, the digest the registry gives `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`.
The older one is the newest first-parent ancestor of the head's merge base with `origin/main` whose `sha-<12 hex>` tag the registry holds, read with an anonymous pull token: not every commit of main publishes an image, so the merge base itself may have none.
The script fetches the head's history and main's without blobs for that, as `worker-image.yaml` does, and asks at most 30 commits, the merge base first.
Each side's contract is what `scripts/daemon-contract.sh <commit>` prints for its commit, the number a build of that tree speaks.
The step fails where the two contracts are one, since the worker would then be no stale claim, and the driver fails where the head's contract is not the one it speaks itself.
`images.txt` in the evidence directory names the head, its contract and image, the merge base, each commit asked that has no image, and the chosen commit, its contract and its image by digest.

The driver (`TestStalePluginNoInstallKindLive`, `internal/daemon/stale_plugin_no_install_kind_live_test.go`, `-tags e2e`) runs in a container on the kind network, as `shared-clone-kind.sh`'s does, and boots the whole daemon at the head through `run` under `runtime: kubernetes`, its `legion.yaml` read by the daemon's own loader.
The generated store and session DSNs reach the driver's environment through the run-owned `driver.env`, written with mode `0600` and passed to Docker with `--env-file`, not as Docker argument values.
The runtime is the Agent Sandbox runtime on the cluster, built as the kind proofs build theirs (`burstableLiveRuntime`) over the daemon's own worker stream and store, with the runtime's own agent command.
The issue's implementer runs on Claude Code (`worker_backends: {implementer: claude}`): the pod installs the image's pinned Claude Code from the npm registry at its launch and runs it under the image's `legion claude-bridge`, with the image's claude-envoy as its MCP server.
Its model route is the deployment's own, `ANTHROPIC_API_KEY` through `provider_keys` and `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env`, pointed at a stand-in of the driver's that answers every turn with one WAITING line.
`runtime.kubernetes.plugins` names a pair, so the daemon can relaunch onto a plugin and the no-install rule, not a daemon with no plugin source, is what keeps the claim.

The driver boots the daemon twice, on one store, one worker stream address and one set of stand-ins.
The first boot is configured with the older image: the daemon resumes the issue's suspended implementer, the Sandbox runtime launches its issue pod on that image, and its claude-envoy registers, says it is ready and reports its first turn's activity.
The second boot is configured with the head's own image, which is what a deployment's upgrade does: the pod stays on the older image, and every orphan sweep writes the Sandbox runtime's image-drift warning for it (`sandbox runtime: <Sandbox> runs image <older>, the configured image is <head>; …`, `warnPodDrift`).
That warning is how the control counts sweeps.
The stale-plugin pass's own line, `daemon: the stale-plugin pass posted its claims`, is written only by a pass that posts a claim, and the pass never posts a claim whose launch installs no plugin, so a run whose one worker is such a claim writes none.

The pod reaches the daemon's API through a recorder of the driver's, the `daemon_url` every pod is told, which passes each call on unchanged and keeps the status the daemon answered.

|check|what it holds|
|:---|:---|
|`prerequisites`|the host is amd64 and has the tools; kind installed or named|
|`images`|both images by digest, chosen as above, and their contracts, which differ|
|`binaries`|a static test binary of the driver|
|`cluster`, `agent-sandbox`, `gvisor`|as `burstable-kind.sh`'s, through the lib|
|`worker-image`|the older image, pulled into the node's containerd; the head's image runs no pod, so it is not pulled|
|`store`|the Postgres container, with a `sessions` database for the session table the pod's launcher keeps Claude Code's transcript in|
|`nats`|the NATS server with JetStream|
|`proof`|the driver ran; its output, the daemon's log, both `legion.yaml` files, the worker's pod and its `roles` log are copied to the evidence directory|
|`no-install-register`|the driver's `check no-install-register: pass` line: the run's one registration was answered 200 naming the issue's implementer, it declared the older contract, the daemon's own `api: claim registered` line names that contract and the generation, and the claim records it|
|`no-install-served`|the driver's `check no-install-served: pass` line: each ready and activity call of the claim was answered 204, the store holds its report of the registered generation, and the daemon refused no call of it for its plugin contract; where no turn has started within four minutes of the ready, the driver delivers the operator's task, and says so|
|`no-install-no-relaunch`|the driver's `check no-install-no-relaunch: pass` line: after the second boot, over two drift warnings for the worker's Sandbox, the claim keeps its generation and its process (`PodUID/generation`), records the older contract with a live process, the run holds one registration, and the pod's `roles` container still runs the older image|
|`no-install-not-counted`|the driver's `check no-install-not-counted: pass` line: the state's `claimsToRefresh` is on the wire and reads 0, while the project's one claim is stale on every other term the count reads: a session, a capability, a contract other than the daemon's and no update round|
|`verdict`|the driver exited 0 and printed its test's own `--- PASS` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh))|

The driver prints each of the four as `check <name>: pass <detail>`, or `check <name>: fail <detail>` and ends there, and the script's verdict names the first of the four with no pass line.
What the control stands in for lies outside the policy:
Dispatch is the daemon package's board behind `stale-plugin-background.sh`'s front, which hands the board the daemon's own calls and answers each call of the pod's plugins (its session's answers, the open asks) 404, logging it, Envoy's listener answers the daemon's publishes and role reads as the package's `noticeListener` does and the pod's session as the plugins' pane harness does, GitHub's REST root answers the proof's public repository (`octocat/Hello-World`) alone, the App tokens and the roles' gh files are placeholders, the shared public leak check is the kind proofs' stand-in, and Claude Code's model is a stand-in.
The loader, the daemon, the runtime, Agent Sandbox's pod, the repository cache, the launcher, Claude Code, claude-envoy, Postgres, NATS and gVisor are the real ones.
`STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, `images.txt`, `driver.log`, `daemon.log`, `dispatch-pod-requests.log`, `legion-boot-older-image.yaml`, `legion-boot-head-image.yaml`, `pod.yaml` and `roles.log`, and on a failure the lib's `cluster-at-failure.txt`.
