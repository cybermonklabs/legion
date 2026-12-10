# configmap-rollout-kind.sh

- `configmap-rollout-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, the real daemon runs as a process of its own, `legion start` from the daemon image in a container on the kind network, beside the run's own Postgres, NATS, the listener built from the checkout and the driver's stand-ins for Dispatch, GitHub and the model;
  its own boot launches the issue pod a seeded claim left mid-launch, its controller keeper launches the controller's pod, each role records what it read at its start through the setup hook, and two of its own update passes replace neither pod

```sh
bash scripts/e2e/configmap-rollout-kind.sh     # → "configmap rollout kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/configmap-rollout-kind.sh --daemon-image <ref@sha256> --worker-image <ref@sha256>
```

Runs on an amd64 (x86_64) Linux host only, with docker, go, git, kubectl, curl, jq, zstd and a tar that supports `--zstd`.
It installs kind v0.33.0 by sha256 unless `LEGION_E2E_KIND` names a kind binary.
The worker image is `--worker-image`, else `LEGION_E2E_IMAGE`, else the worker image of the checkout's own commit, read by digest with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_worker_image`.
The daemon image is `--daemon-image`, else the worker image, whose entrypoint is `legion`.
`--config-bundle <manifest>` and `--control stale-digest` belong to the later slice, and a run that names either is refused with exit 2 and the words `not in this slice`; `--control none` is this slice's own run.

This is the first slice of the proof: the boot and the baseline.
The data-change cases, the negative-control mutant and the published-image row come later, on the same driver and the same result shape.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | amd64, the tools, the flags, and both images by digest |
| `drivers` | the static test binary of `TestTheConfigMapRolloutLive` (`internal/daemon/configmap_rollout_live_test.go`, `-tags e2e`) and the listener of the checkout |
| `cluster`, `agent-sandbox`, `gvisor`, `image` | the kind library's; the worker image in the node's containerd and the daemon image in the host's docker |
| `services` | one network namespace on the kind network, at one address, holding Postgres (databases `legion` and `sessions`), NATS with JetStream, the listener and the stand-ins, each answering there |
| `stage-files` | the stage act writes the stage's `legion.yaml`, ConfigMaps and the run's own bundle, and holds them to the loader, `configdigest.Records`, `configdigest.Digest`, `configdigest.ReadBundle` and the proof's coverage; the run applies the ConfigMaps and keeps every file |
| `seed` | the seed act writes the issue, its experiment draws, its slot, its tree's lifecycle, its implementer's claim stored `launching` with its start's task pending, the role's prompt and the providers Secret |
| `daemon-boot` | the daemon container passes its real boot, its log naming its image probe passing, and `/readyz` answers ready |
| `pods-ready` | the daemon's claim listing, its state route and the API server show the issue pod and the controller's pod Ready under gVisor; each pod's uid, start time, Sandbox and claim locator are kept |
| `startup-receipts` | each role's setup receipt names its pod's uid and its role and the stage's bytes of every consumed input, its `PI_CONFIG_FILES` names every overlay wired to it, and Oh My Pi reached the scripted model under the model the operator route selects |
| `steady` | the daemon store's count of reads of `pod_replacements`, which each update pass makes once, rises by two or more while neither pod is replaced |
| `cleanup` | the stand-ins stop with their own `--- PASS` line, the daemon stops, and the run removes the containers it started by name; the `EXIT` trap deletes the kind cluster and the work directory |

The stage's ConfigMaps carry every route the canonical records cover and every family of startup data a pod consumes:
the operator route's `models.yml`, a `sub_path` file whose key is not its projected path, and its overlay in `PI_CONFIG_FILES`;
the project overlay in `PI_CONFIG_FILES`;
the implementer's and the controller's overlays through `role_config_files`;
the memory group's overlay through `memory.config_files`;
an experiment arm's overlay through its `config_files`;
the subagent rules at the profile's `RULES.md` through the project rules volume;
a directory mount of selected items, a whole-map mount holding a `binaryData` key, and a projected volume whose sources include `legion-kube-namespace`'s `namespace`.

What the proof stands in for:
the GitHub Apps, whose `token_command` prints a fixture installation release that the stand-in GitHub answers, reached through `HTTPS_PROXY` under the stand-in's own certificate;
Dispatch, which is `liveDispatch` behind the driver's own front (`configMapRolloutDispatch`), which answers the reads the pods' Oh My Pi plugins make that the board does not model, as Dispatch answers a session and an issue with nothing to show: the people's answers, the session's open asks, `whoami`, and the capability report's `dispatch read` of the issue's references, its reference graph and its coverage, each counted by route in the `stand-ins` result's `dispatchPluginReads`;
and the model, which is `paneStandin`, a Go stand-in rather than `lib/live-stop-model.ts`, since the driver's acts run in a busybox container that carries no bun.
The setup hook's command is the proof's own reader, the same in every stage, and the evidence names it as a fixture.
The daemon, its boot and image probe, its supervision, the pods, and the workers' launcher, Oh My Pi and plugins are the real ones.

`configmap_rollout_kind_test.go`, untagged, writes every stage's files on every `go test`, loads each through `config.Load` with the run's environment, holds its digest to its records and its bundle to `configdigest.ReadBundle`, holds its coverage and its difference from the before stage, and builds its runtime through `sandbox.New` against a stand-in API server.

`CONFIGMAP_ROLLOUT_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, `stages/` with every stage file and the bundle, `results/<case>/<check>.json` with each act's one JSON object, `standins/` with every request each stand-in answered, every container's log, the pods' YAML, and on a failure what the cluster held.
