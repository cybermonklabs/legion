# upgrade-row-kind.sh

The first replacement of a Claude Code worker pod across the upgrade, on Kubernetes: from the worker image every deployment on record runs onto the image of the checkout's head.
The deployed image is the one `.github/workflows/worker-image.yaml` built at `f050e034025bbf29e0a20e24251e38f65dc922c7`, whose `legion claude-bridge` keeps no journal.
The head image's bridge keeps one.
The pod runs its image's bridge and its image's claude-envoy, and the resumed session's transcript is the one the new pod's launcher restores from the session store.

Run from the checkout on an amd64 Linux host with Docker and the tools listed below.
The checkout commit needs a published worker image.
If the image tag is missing, run `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>` on a branch at that commit and wait for the build to finish.

```sh
bash scripts/e2e/upgrade-row-kind.sh
```

The script resolves the checkout commit's worker image by digest through `kind_sandbox_worker_image`.
The deployed image is pinned by digest: `ghcr.io/cybermonklabs/legion-worker@sha256:65228db123a485da3cb12e49aa0be82a8e05ce81a63d540a6f591657568b0ba0` (tag `sha-f050e034025b`).
The script refuses a deployed image whose `org.opencontainers.image.revision` label is not that commit, and a head image whose `legion version` does not name the checkout.

## The verdict

Four gates, each of which fails the run:

- No person's Send is lost.
  A Send is lost where no model request that carried it as its newest input was answered, and no model request of the resumed session carries it at all.

- No Send reaches the model twice: more than one model request carries it as its newest input, one request holds it twice, or the final transcript holds two user rows of it.

- No Send comes back as a card: a user message or transcript row holds its token in anything other than its own body, which is how claude-envoy renders a frame it does not take as the person's own turn.

- The session resumes as the same session.
  The daemon lists the same session id after the replacement, and the model request that carries the anchor after the replacement holds the anchor before the upgrade.

The driver prints `upgrade row: K/<Send> <verdict>, …` as its last line, and `table.md` in the evidence holds the per-Send table.

## The Sends

Every Send is a person's: the driver posts it to the run's real Dispatch (`POST /api/v1/agents/<session>/messages`, as the trusted header's person), which delivers it through the run's Envoy listener to the session's claude-envoy.
Every call a pod makes to Dispatch reaches that same Dispatch, under the token its role traded at the run's secrets broker.

|Send|when|what it stages|
|:---|:---|:---|
|`A0`|before the upgrade, at rest|an anchor, answered once|
|`S1`|45 s before the round's bound|starts the turn the bound steps over; the stand-in holds its answer|
|`S3`|25 s before the bound, while S1's answer is held|queues in the old bridge; S1's answer goes 10 s before the bound, Claude Code takes S3 as the turn's next input, and the stand-in holds S3's answer until the pod is killed: taken just before the kill|
|`S2`|the moment the old pod's deletion begins|arrives during the stop grace|
|`A1`|after the resume, at rest|an anchor, answered once, whose request must hold A0|

## Why the bound is where a Send can be in flight

Before the round's bound, the round's wait for no running turn keeps a Send from being in flight at the replacement.
A turn that runs holds the replacement (`readReplacement`'s `waitsForTurn`, `packages/daemon/internal/daemon/podupdate.go:1523-1525`).
The last word the runtime asks one statement before it suspends the pod (`packages/daemon/internal/runtime/sandbox/drift.go:719-724`) refuses a turn that runs, and a turn that started after the workspace read (`replacementDue`, `podupdate.go:2558-2567`).

Two windows are left, and the driver stages both:

- At the bound the round waits for no turn (`roundEnd.holding`, `podupdate.go:1339-1344`), and a turn that started before the read runs on into the replacement (`podupdate.go:2501-2505`).
  S1 and S3 are in that turn.

- After the last word, whatever the bound, a Send that reaches the pod between the suspension's write and the old bridge's SIGTERM to Claude Code meets a pod that is going.
  At `f050e034`, `claudebridge/bridge.go`'s `end` sends Claude Code SIGTERM as soon as the bridge is told to stop and SIGKILL after `Grace`, 3 s.
  No reading of the round can see such a Send.
  S2 is one.

The stand-in answers no round's ask, so no answer ends the round before its bound.

## Steps

|step|what it holds|
|:---|:---|
|`boot-on-the-deployed-image`|the whole daemon boots on the deployed image and seeds one task in implementing, its implementer on Claude Code started|
|`the-implementer-runs-claude-code-on-the-deployed-image`|the implementer registers in a gVisor pod of the deployed image; the listener lists its session live and Dispatch lists it among a person's agents|
|`anchor-A0-before-the-upgrade`|A0 is answered and the implementer is at rest|
|`the-daemon-and-image-upgrade-keeps-the-pod`|the daemon stops and boots on the head image; the pod keeps running on the deployed image, the implementer is adopted at the launch it had, and no round opens|
|`the-plan-names-a-slot-and-a-round-opens-over-the-pod`|the driver writes the plan in force with a second implementer step, a slot the pod was built without, and the daemon opens an update round over the pod; the round's bound is its opening plus `pod_update_grace_minutes` (4)|
|`the-sends-meet-the-replacement-at-the-round-bound`|S1, S3 and S2 as above; the round replaces the pod at its bound, the old pod is gone, and the driver reads the transcript the session store holds then|
|`the-implementer-resumes-in-its-session-on-the-head-image`|the implementer launches in a new pod of the head image in the session it had (a gate); the driver reads the new pod's transcript file|
|`anchor-A1-after-the-replacement`|A1 is answered and its request holds A0 (a gate)|
|`no-late-delivery-within-two-quiet-minutes`|two minutes with no model request and the implementer at rest; its running out is a finding|
|`per-send-verdict`|the table, and the loss, twice and card gates|

No build of this head names a numbered agent in a plan, so the driver writes the plan in force itself, as `automatic_upgrade_live_test.go`'s part 2 does; the drift, the round, its read, the replacement and the resume are the daemon's own.
A round whose workspace read finds work that origin does not hold keeps the pod and ends with no replacement; the driver then fails at the staging step and names the decline.

## The world

The driver is `TestUpgradeRowCaseKLive` in `packages/daemon/internal/daemon/upgrade_row_kind_live_test.go` (`-tags e2e`), with its stand-in, its Dispatch front, the Sends and the table in `upgrade_row_kind_world_live_test.go`, and each boot's `legion.yaml` in `upgrade_row_kind_config_test.go`, under the same tag, whose `TestTheUpgradeRowKindFilesLoad` loads both boots' files through the real loader with no cluster.
It boots the daemon through `overrides.runtime` with `burstableLiveRuntime`, as [`claude-plugin-layout-kind.sh`](./claude-plugin-layout-kind.md) does: the image's own Claude Code, bridge and claude-envoy run, and no image probe runs, since the deployed image's plugins speak an older contract than this daemon and only the probe refuses that.
The daemon is on `dispatch_token_broker`: it trades its own Dispatch token at the driver's broker, and its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, where it registers each role's session for its pod.
Each role, on either image, trades its pod's exchange identity there for a Dispatch token of its own session; no launch carries a Dispatch token.
The task's repository is the public `octocat/Hello-World`, cloned with no credential.

The run's Dispatch is this checkout's `cmd/dispatch`, built static by the script and started by `startScratchDispatchOn` in the driver's container on its own database.
It serves on loopback, and the `dispatch_url` of both boots, every pod's `DISPATCH_URL`, is a front on the kind network: the daemon's own calls, which carry the `legion-daemon/` user agent, reach the run's board as the role-profile proofs' Dispatch answers them, and every other call reaches the real Dispatch unchanged, logged in `dispatch-pod-calls.log`.
The run's Dispatch reads every broker token back at that same broker (`DISPATCH_AGENT_SECRETS_URL`), and takes a DPoP proof that names the front's origin (`DISPATCH_PROOF_ORIGINS`), since a pod signs each request for the URL it calls.
Dispatch presents an identity of its own to the listener, as a deployment gives it one and as [`lib/dispatch-identity.sh`](../lib/dispatch-identity.sh) gives the tmux rigs theirs: `dev-oidc-issuer`, built static by the script, keeps Dispatch's token for the audience `envoy-listener-e2e` in a file (`ENVOY_ACCOUNT_TOKEN_FILE`), and the listener verifies it against that issuer and takes `system:serviceaccount:e2e:dispatch` as Dispatch's principal (`ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`, `ENVOY_DISPATCH_PRINCIPAL`).
A Dispatch with no identity refuses every person's Send before it calls the listener.

The model is the stand-in, an Anthropic Messages endpoint every pod's Claude Code reaches through `ANTHROPIC_BASE_URL`.
It answers each request with `OK <tokens>`, records every request whole, and holds a request whose newest user message names a token the driver holds, writing a ping every fifteen seconds, until the driver lets it go or the client goes.
Once the old pod is gone the driver lets every hold go, so a redelivered Send is answered.

## Evidence

`UPGRADE_ROW_KIND_EVIDENCE_DIR` names the evidence directory.
If unset, the script prints the temporary directory it creates and leaves the evidence there on success or failure.

|path|what it holds|
|:---|:---|
|`run.json`, `images/{deployed,head}/`|the checkout, both images' digests, labels, versions, contracts, Claude Code pins, claude-envoy packages and the node's CRI identity|
|`proof.log`, `transcript.log`|the driver's and the script's output|
|`report.json`|every step with its notes, both pods, the round and its bound, the timeline of every staged act, the daemon's lines about the round, both session ids and the per-Send rows|
|`table.json`, `table.md`|per Send: the reached-model count with each request (old or new pod, own or card, answered or aborted), the most times in one model context, whether the resumed session carries it, its rows in the restored, new-pod and final transcripts, its journal lines, Dispatch's attempts and replies, and the verdict|
|`model/`|every request body and `requests.jsonl`, each request's arrival and end|
|`transcript/restored.jsonl`|the transcript the session store held once the old pod was gone, which the new pod's launcher restores|
|`transcript/new-pod.jsonl`|the transcript file in the new pod once the resumed session registered|
|`transcript/final.jsonl`, `transcript/journal-final.jsonl`|the session store's transcript and the head bridge's journal at the end|
|`sends/`, `dispatch/`|each Send as posted, and Dispatch's record of it|
|`boot-1/`, `boot-2/`|each boot's `legion.yaml` and daemon log|
|`dispatch.log`, `dispatch-pod-calls.log`, `listener.log`, `nats.log`|the run's services|
|`fake-broker.log`|the secrets broker's log: each registration of a role's session for its pod and each pod's trade|
|`failure/`, `*-at-failure.json`|on a failure: each pod's metadata, status and roles-container log, the Sandboxes' metadata and status, and the namespace's events; no PodSpec or Sandbox spec|

## Host and time bounds

The host needs amd64 Linux, `docker`, `go`, `git`, `bun`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, GNU `tar` with `--zstd`, `awk`, `sha256sum`, `sha512sum` and `timeout`.
`bun` bundles the fake broker, which the cluster serves over https under a CA `openssl` makes; the script's `broker-registrations` check fails a run in which the daemon registered no role's session there.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The driver's deadline is 100 minutes.
The outer guard sends TERM at 135 minutes and allows five more.
These are hang guards, not measured latency.
The cluster, the containers and the work directory are deleted on exit.
