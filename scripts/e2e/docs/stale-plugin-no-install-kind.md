# stale-plugin-no-install-kind.sh

- `stale-plugin-no-install-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, the older commit's own daemon launches its Claude Code worker on that commit's image.
  After that daemon stops, HEAD boots over the same store, accepts the worker's genuine ready and activity calls, delivers an operator task, and keeps its process and older pod over two orphan sweeps.

```sh
bash scripts/e2e/stale-plugin-no-install-kind.sh     # → "stale plugin no-install kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/stale-plugin-no-install-kind.sh --old-commit <rev>     # exactly this older commit, whose image the registry must hold
```

An automatic plugin-contract refresh waits for the background work a role reports before it replaces the role's process.
A claim whose launch installs no plugin keeps the policy it had before that wait: a Claude Code role in an issue pod, whose plugin is the pod image's own claude-envoy, is served on the contract it registered with and is never relaunched for its plugin, since only a new image moves that plugin (`supervise.Machine.staleRegistration`, `supervise.StaleRefusesCalls`, `noPluginInstall` in `internal/daemon/daemon_launch.go`, `staleForTheLane` and `claimsToRefresh` in `internal/daemon/daemon_reconciliation.go`, and api's `staleClaim`).
`TestAClaudeCodeClaimOnAnotherContractKeepsItsPod` (`internal/daemon/podupdate_drift_kinds_test.go`) holds that over a fake runtime.
This control holds it with a real Claude Code, the claude-envoy of an older worker image, that commit's own daemon for launch, and HEAD's whole daemon after the upgrade on a real cluster.

Run on amd64 Linux, from a checkout whose `HEAD` is pushed to cybermonklabs/legion, with `docker`, `go`, `git`, `bun`, `openssl`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`.
The proof verifies kind v0.33.0 by SHA-256 and runs its digest-pinned node image ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_install_kind`).
If `LEGION_E2E_KIND` names another kind binary, the proof uses that binary's default node image.
Its cluster is the lib's, `legion-stale-no-install-<pid>`, and its Postgres and its NATS server, on [`lib/nats-image.sh`](./lib/nats-image.md#libnats-imagesh)'s image, are containers of its own on the kind network; each is deleted on any exit.
Every `kubectl` call names the cluster's own kubeconfig and its `kind-…` context, and the driver reads the cluster through kind's internal kubeconfig with that context, so the caller's kubeconfig is never read.
Run it on a Linux host rather than a GKE Autopilot Job, whose policy disallows privileged containers.

The run takes two worker images.
The head's is `LEGION_E2E_IMAGE`, by digest, or, where it is unset, the image [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_worker_image` finds for `HEAD`: the digest of its `test-<full commit SHA>` tag, else of its `sha-<first 12 hex>` tag.
The older one is the newest first-parent ancestor of the head's merge base with `origin/main` that has such an image, read with an anonymous pull token: not every commit of main publishes an image, so the merge base itself may have none.
The script fetches the head's history and main's without blobs for that, as `worker-image-build.yaml` does, and asks at most 200 commits, the merge base first.
A merge-queue group lands each of its pull requests as one first-parent commit and publishes an image only for the last of them, because its newer pushes cancel the release runs of the older ones, so the newest older image can be a whole group back.
Each commit with no image costs three registry requests: the token and one lookup of each tag.
With `--old-commit <rev>` the older one is exactly that commit instead, an ancestor of `HEAD` whose tree does not hold the repair's contract entry yet, as [`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh)'s `stale_plugin_before_repair` and `stale_plugin_ancestor` hold it, and the step fails where the registry holds no image of it under either tag; an empty value or any other argument is refused with exit 2 before anything runs.
Either commit still fails at the driver's seed, after its build, where its store lacks a column HEAD's seed writes or reads (below).
A commit whose tree holds `worker-image-build.yaml` gets an image from a dispatch of that workflow on a ref at it, which publishes its `test-<full commit SHA>` tag.
Each side's contract is what `scripts/daemon-contract.sh <commit>` prints for its commit, the number a build of that tree speaks.
The step fails where the two contracts are one, since the worker would then be no stale claim, and the driver fails where the head's contract is not the one it speaks itself.
`images.txt` in the evidence directory names the head, its contract and image, the merge base, each commit asked that has no image, and the chosen commit, its contract, its image by digest and whether `--old-commit` gave it.
The script reads the older commit's contract-order stamp with HEAD's `scripts/daemon-contract-order.sh --stamp`.
It archives that commit's whole tree for the daemon module's `../envoy` replacement, the partial clone fetching the blobs it lacks from origin, and builds its `legion` with Go alone and that stamp.
It takes those blobs through the partial clone rather than by a fetch with `--depth`, which would make the checkout shallow under the history the script read.
Where that tree has `cmd/legiond`, it builds `legiond` beside `legion` the same way, since that tree's `legion start` runs `legiond` as its sibling.
The build fails early unless the binary's `legion version --contracts` reports the same older contract.

The driver (`TestStalePluginNoInstallKindLive`, `internal/daemon/stale_plugin_no_install_kind_live_test.go`, `-tags e2e`) runs in a container on the kind network, as `shared-clone-kind.sh`'s does.
Boot 1 executes the older binary as `legion start --config <path>` in that container.
Boot 2 boots HEAD in-process through `startDaemonLogging` and its runtime overrides.
Both use `runtime: kubernetes` and the daemon's own configuration loader.
Before boot 1 the driver migrates the store with the older commit's own store migration files, which the script took from that commit by name ([`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh)'s `stale_plugin_migrations`), then the few HEAD migrations its seed needs that only create functions of `legion_` names no other `HEAD` migration creates, which the older daemon never calls, or add a column with a constant default and no constraint but not null that it never names, and that commit lacks (`seedMigrations`, which the driver's output names), and seeds it, so the older daemon reads and writes the store as it does the schema its own release made.
The older commit works only if its store then holds every column HEAD's seed writes or reads: one from before the HEAD migrations that add such a column, which `seedMigrations` cannot take, fails at the seed with SQLSTATE 42703, after its build.
Boot 2's migration applies each of HEAD's migrations the store does not record, as an upgrade does, including any numbered below the older commit's newest that the older commit lacks.
The generated store and session DSNs reach the driver's environment through the run-owned `driver.env`, written with mode `0600` and passed to Docker with `--env-file`, not as Docker argument values.
The driver reads the store by the Postgres container's name, and hands the pods the session database and NATS by their addresses on the kind network.
The runtime is the Agent Sandbox runtime on the cluster, built as the kind proofs build theirs (`burstableLiveRuntime`) over the daemon's own worker stream and store, with the runtime's own agent command.
The issue's implementer runs on Claude Code (`worker_backends: {implementer: claude}`): the pod installs the image's pinned Claude Code from the npm registry at its launch and runs it under the image's `legion claude-bridge`, with the image's claude-envoy as its MCP server.
Its model route is the deployment's own, `ANTHROPIC_API_KEY` through `provider_keys` and `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env`, pointed at a stand-in of the driver's that answers every turn with one WAITING line.
`runtime.kubernetes.plugins` names a pair, so the daemon can relaunch onto a plugin and the no-install rule, not a daemon with no plugin source, is what keeps the claim.

The two daemons use one store, one worker stream address and one set of stand-ins.
The older daemon is configured with its own image and completes the issue's interrupted implementer launch.
Its Sandbox runtime launches the issue pod, whose claude-envoy registers with the older daemon under that daemon's own contract.
The driver runs the same older binary's `legion stop --config <same path>` under the same environment and waits for its exit.
An older tree's `legion stop` exits 0 without signalling when it judges the registered pid gone, which it does for every daemon whose `argv[0]` is not named `legion`; a tree that has `legiond` stops the daemon through its control socket and signals nothing.
Either way the driver takes only the `stopped` answer as a stop.
HEAD then boots over that store, configured with its own image, while the pod stays on the older image.

The recorder holds the worker's genuine initial `claims/ready` request until HEAD serves, then forwards its original authenticated body unchanged.
This client sends ready at boot and when its Envoy role is regained, not simply when the daemon restarts.
An attempt cancelled while held does not count as readiness, and a recorder-default status cannot count as HEAD's answer.
HEAD must answer at least one live ready and one activity call with 2xx.
The driver then delivers a uniquely marked operator task and requires a new Messages request carrying that marker at the model stand-in.
It checks every ready and activity answer again after two orphan sweeps and requires no stale-contract refusal in HEAD's log.

HEAD's boot reconciliation and every HEAD orphan sweep write the Sandbox runtime's image-drift warning for the kept pod (`sandbox runtime: <Sandbox> runs image <older>, the configured image is <head>; …`, `warnPodDrift`).
That warning is how the control counts sweeps.
A sweep writes it before its stale-plugin pass, so the driver waits for the fourth warning, the third sweep's, which shows that the second sweep's pass has run before the driver reads what the passes posted and stops its daemon.
The stale-plugin pass's own line, `daemon: the stale-plugin pass posted its claims`, is written only by a pass that posts a claim.
The run requires no such post and no stale-plugin line naming its claim, as well as `claimsToRefresh = 0` in the state.
The pod reaches the daemon's API through a recorder of the driver's, the `daemon_url` every pod is told, which passes each call on unchanged and keeps the status the daemon answered.

|check|what it holds|
|:---|:---|
|`prerequisites`|the host is amd64 and has the tools; kind installed or named|
|`images`|both images by digest, chosen as above, and their contracts, which differ|
|`older-binary`|the whole older tree builds a static `legion`, and a static `legiond` beside it where the tree has one, with its own contract-order stamp and a matching `version --contracts` answer|
|`binaries`|a static test binary of the driver|
|`cluster`, `agent-sandbox`, `gvisor`|as `burstable-kind.sh`'s, through the lib|
|`worker-image`|the older image, pulled into the node's containerd; the head's image runs no pod, so it is not pulled|
|`broker`|`lib/kind-broker.sh`'s fake secrets broker serves over https in the cluster, on the older image's bun|
|`store`|the Postgres container, with a `sessions` database for the session table the pod's launcher keeps Claude Code's transcript in|
|`nats`|the NATS server with JetStream|
|`proof`|the driver ran; its output, both daemons' logs, both `legion.yaml` files, the worker's pod and its `roles` log are copied to the evidence directory|
|`no-install-register`|the older daemon answered the run's one registration 200 naming the issue's implementer, and its own registration log and the claim record agree on the older contract and generation|
|`no-install-served`|HEAD answered at least one genuine ready and activity call with 2xx, the store holds post-upgrade activity, no call was refused for its contract, and the operator's post-upgrade task reached a new model request carrying its marker|
|`no-install-no-relaunch`|the driver's `check no-install-no-relaunch: pass` line: after the second boot, over four drift warnings for the worker's Sandbox (the boot's and three sweeps'), the claim keeps its generation and its process (`PodUID/generation`), records the older contract with a live process, the run holds one registration, and the pod's `roles` container still runs the older image|
|`no-install-not-counted`|the stale-plugin pass posted nothing and wrote no line naming the claim, and the state's `claimsToRefresh` reads 0 while the project's one claim is stale on every other term the count reads|
|`broker-registrations`|the broker wrote at least one registration of a pod's session|
|`verdict`|the driver exited 0 and printed its test's own `--- PASS` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh))|

The driver prints each of the four as `check <name>: pass <detail>`, or `check <name>: fail <detail>` and ends there, and the script's verdict names the first of the four with no pass line.
Each of the script's own steps prints `== <step>`, what it observed and `ok <step> (<n>s)`; the first that fails ends the run non-zero.
The last line, printed through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh), is `stale plugin no-install kind e2e: PASS in <n>s (evidence: <dir>)` only for a run that reached its last statement with status 0, and otherwise `stale plugin no-install kind e2e: FAIL at <step> after <n>s (evidence: <dir>)`, naming the step that failed.
What the control stands in for lies outside the policy:
Dispatch is the daemon package's board behind `stale-plugin-background.sh`'s front, which hands the board the daemon's own calls and answers each call of the pod's plugins (its session's answers, the open asks) 404, logging it.
Both boots are on `dispatch_token_broker`, since a daemon with a `dispatch_url` boots on nothing else: each trades its Dispatch token at the daemon package's scratch broker, whose answers to that daemon's `whoami` and controller publication the board gives.
Each boot's `runtime.kubernetes.agent_secrets` is `lib/kind-broker.sh`'s fake broker, where the older boot registers the worker's session, and both put the pod on that broker's CA and account, so the kept pod's spec is the same at both boots.
Envoy's listener answers the daemon's publishes and role reads as the package's `noticeListener` does and the pod's session as the plugins' pane harness does.
GitHub serves the public repository (`octocat/Hello-World`), the token-command fixtures' identity and installation reads, and the shared public leak-check tarball.
The older daemon's HTTPS requests use the closed `loopbackGitHub` CONNECT fixture and its ephemeral certificate.
Its `NO_PROXY` names the Kubernetes control-plane host, the kind broker's host, the driver's own address and loopback; no HTTP proxy handles the plain-HTTP stand-ins.
Both boots configure the same leak check, and their GitHub App tokens and the roles' gh files hold placeholders.
Claude Code's model is a stand-in.
Oh My Pi's model route is a ConfigMap of the driver's, mounted in every pod and named in `PI_CONFIG_FILES` at both boots, as the role-profile and automatic-upgrade kind proofs mount theirs: a `models.yml` serving the stand-in's model and an overlay that sets every model role to it.
The older daemon's boot probe runs Oh My Pi in a pod of its own and refuses an image whose prompt-dispatched task agents name a model role (`@deep`, `@oracle`, `@review`) the operator's settings leave unconfigured.
The loader, the daemon, the runtime, Agent Sandbox's pod, the repository cache, the launcher, Claude Code, claude-envoy, Postgres, NATS and gVisor are the real ones.
`STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, `images.txt`, `build-older.log`, `old-contracts.txt`, `driver.log`, `old-daemon.log`, `daemon.log`, `dispatch-pod-requests.log`, `legion-boot-older-image.yaml`, `legion-boot-head-image.yaml`, `fake-broker.log`, `pod.yaml` and `roles.log`, and on a failure the lib's `cluster-at-failure.txt`.
