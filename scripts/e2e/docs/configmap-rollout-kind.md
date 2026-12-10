# configmap-rollout-kind.sh

- `configmap-rollout-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, the real daemon runs as a process of its own, `legion start` from the daemon image in a container on the kind network, beside the run's own Postgres, NATS, the listener built from the checkout and the driver's stand-ins for Dispatch, GitHub and the model;
  its own boot launches the issue pod a seeded claim left mid-launch, its controller keeper launches the controller's pod, each role records what it read at its start through the setup hook, and each deployment of changed ConfigMap data and its `config_digest` has the daemon replace both pods on its own, while an unchanged deployment, a held claim and an unrelated Pod and Job see no replacement, and a mutant daemon that never reads a digest as moved fails the same assertions

```sh
bash scripts/e2e/configmap-rollout-kind.sh     # → "configmap rollout kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/configmap-rollout-kind.sh --daemon-image <ref@sha256> --worker-image <ref@sha256>
```

Runs on an amd64 (x86_64) Linux host only, with docker, go, git, kubectl, curl, jq, zstd and a tar that supports `--zstd`.
It installs kind v0.33.0 by sha256 unless `LEGION_E2E_KIND` names a kind binary.
The worker image is `--worker-image`, else `LEGION_E2E_IMAGE`, else the worker image of the checkout's own commit, read by digest with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_worker_image`.
The daemon image is `--daemon-image`, else the worker image, whose entrypoint is `legion`.
`--config-bundle <manifest>` and `--control stale-digest` belong to the published-image slice, and a run that names either is refused with exit 2 and the words `not in this slice`; `--control none` is this run.

A deployment of a stage applies the stage's ConfigMaps, then stops the daemon's container and starts a new one on the stage's `legion.yaml`, as a `Recreate` deployment does.
Nothing of the run launches, suspends the Sandbox of, deletes or replaces a pod of the project under test: every replacement a check reads is the daemon's own.
Each stage differs from `before` in its ConfigMap data and its `runtime.kubernetes.pod.config_digest` line alone, with every volume and mount name unchanged:
`after` changes every family of startup data a pod consumes, and `hold` changes the operator route's `models.yml`, the `sub_path` file whose ConfigMap key is not its projected path, alone.
Each act keeps one JSON object at `results/<case>/<check>.json`: the case is `baseline` for the project `CMROLL`, `mutant` for the fresh project `CMMUT` under the mutant daemon, and `restored` for `CMMUT` under the daemon image again.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | amd64, the tools, the flags, and both images by digest |
| `drivers` | the static test binary of `TestTheConfigMapRolloutLive` (`internal/daemon/configmap_rollout_live_test.go`, `-tags e2e`), the listener of the checkout, and the mutant daemon: the checkout's two Go modules copied, `configDigestMoved` (`internal/runtime/sandbox/drift.go`) given `return false` as its first statement and nothing else, the diff kept as `mutant.diff`, built with the image `legion`'s commit and contract order stamp, and held to that `legion`'s `version` and `version --contracts` |
| `cluster`, `agent-sandbox`, `gvisor`, `image` | the kind library's; the worker image in the node's containerd and the daemon image in the host's docker |
| `services` | one network namespace on the kind network, at one address, holding Postgres (databases `legion`, `legion_cmmut` and `sessions`), NATS with JetStream, the listener and the stand-ins, a Dispatch stand-in for each project among them, each answering there |
| `stage-files` | the stage act writes the `before` stage's `legion.yaml`, ConfigMaps and the project's own bundle, and holds them to the loader, `configdigest.Records`, `configdigest.Digest`, `configdigest.ReadBundle` and the proof's coverage; the run applies the ConfigMaps and keeps every file |
| `bundle-refusals` | before any deployment of them, `configdigest.ReadBundle` refuses each invalid bundle built from that genuine bundle with its cause's sentinel error (`errors.Is`): the consumed `legion-kube-namespace/namespace` record omitted with the claimed digest recomputed over the shortened list (`ErrOmittedInput`), the file `sub_path` record's destination moved to `mount_path` plus its projected path and to the bare key, each with its digest recomputed (`ErrUnconsumedInput`), a missing ConfigMap (`ErrMissingConfigMap`) and a missing key (`ErrMissingKey`), a record named twice (`ErrDuplicateReference`), a key in both `data` and `binaryData` (`ErrDataAndBinaryData`), and changed raw bytes under the claimed digest (`ErrDigestMismatch`); `configdigest.Digest` refuses a duplicate record (`ErrDuplicateRecord`) and reproduces both canonical vectors; it touches no cluster |
| `seed` | the seed act writes the issue, its experiment draws, its slot, its tree's lifecycle, its implementer's claim stored `launching` with its start's task pending, the role's prompt and the providers Secret |
| `daemon-boot` | the daemon container passes its real boot, its log naming its image probe passing, and `/readyz` answers ready; every daemon's log is followed into the evidence as `daemon-<n>.log` |
| `pods-ready` | the daemon's claim listing, its state route and the API server show the issue pod and the controller's pod Ready under gVisor; each pod's uid, start time, Sandbox and claim locator are kept |
| `startup-receipts` | each role's setup receipt names its pod's uid and its role and the stage's bytes of every consumed input, its `PI_CONFIG_FILES` names every overlay wired to it, and Oh My Pi reached the scripted model under the model the operator route selects |
| `steady` | the daemon store's count of reads of `pod_replacements`, which each update pass makes once, rises by two or more while neither pod is replaced |
| `bystanders` | an unrelated bare Pod and a once-only Job (`completions: 1`, `backoffLimit: 0`, `restartPolicy: Never`), neither with the project's labels, each mounting the operator route's ConfigMap by `sub_path`, run and complete; their uids, creation and start times, restart counts, the container's `startedAt`, the Job's `completionTime`, `succeeded` count and its one pod are kept |
| `after` | the `after` stage deployed: within 10 minutes, a new issue pod and a new controller pod Ready under gVisor, the claims' locators naming them, the daemon's log line of the issue pod's update round (`podupdate.go`'s `roundOpensLine`) with its kinds `config_digest` alone, the controller's relaunch (`supervise`'s `repoint` line) naming `runtime.kubernetes.pod.config_digest` moved from the `before` digest to the `after` one, each new pod's receipts of the `after` bytes, and a Messages request at the scripted model naming the model only the `after` route serves |
| `repeat` | a new daemon on the unchanged `after` stage: through two update passes and two of its probe intervals, neither pod's uid changes, no claim's generation moves, its log holds no round, relaunch or repoint, and no claim records a round |
| `hold` | both claims suspended through the daemon's operator routes (`POST /legion/v1/operator/claims/<token>/suspend`) and the `hold` stage deployed: both pods stand unchanged past `pod_update_grace_minutes` and two passes; then both resumed, and both replaced by pods whose receipts show the `hold` bytes |
| `exec` | in the final issue pod, the implementer reads the `sub_path` file through `kubectl exec` and `lib/role-namespaces.sh`'s `role_enter_sh`, and in the final controller pod plain `cat` reads it, each as the `hold` stage holds it |
| `bystanders-unchanged` | the bystanders' snapshot is exactly the one `bystanders` kept |
| `mutant` | the first project's daemon stops and its Sandboxes are deleted, for the runner's capacity, which the evidence names; the fresh project `CMMUT`'s baseline under the mutant daemon passes `pods-ready` and `startup-receipts`, and its `after` stage then fails the `after` check's uid and new-value assertions while the daemon's evidence shows it ready, its controller registered, its claims holding pods and two or more update passes: the caught mutant, whose result (`results/mutant/mutant.json`) names each assertion that failed and its observed value; a setup error, a failed boot, an absent controller or a daemon that never reconciled fails the run instead; then the daemon image on the same project and stage passes the `after` check |
| `cleanup` | the stand-ins stop with their own `--- PASS` line, the daemon stops, and the run removes the containers it started by name; the `EXIT` trap deletes the kind cluster and the work directory |

The stage's ConfigMaps carry every route the canonical records cover and every family of startup data a pod consumes:
the operator route's `models.yml`, a `sub_path` file whose key is not its projected path, and its overlay in `PI_CONFIG_FILES`;
the project overlay in `PI_CONFIG_FILES`;
the implementer's and the controller's overlays through `role_config_files`;
the memory group's overlay through `memory.config_files`;
an experiment arm's overlay through its `config_files`;
the subagent rules at the profile's `RULES.md` through the project rules volume;
a directory mount of selected items, a whole-map mount holding a `binaryData` key, and a projected volume whose sources include `legion-kube-namespace`'s `namespace`.
Each project's stage serves and selects a model of its own on the scripted model, so a Messages request names the stage whose operator route the role that sent it read.

What the proof stands in for:
the GitHub Apps, whose `token_command` prints a fixture installation release that the stand-in GitHub answers, reached through `HTTPS_PROXY` under the stand-in's own certificate;
Dispatch, which is `liveDispatch` behind the driver's own front (`configMapRolloutDispatch`), one for each project, which answers the reads the pods' Oh My Pi plugins make that the board does not model, as Dispatch answers a session and an issue with nothing to show: the people's answers, the session's open asks, `whoami`, and the capability report's `dispatch read` of the issue's references, its reference graph and its coverage, each counted by project and route in the `stand-ins` result's `dispatchPluginReads`;
and the model, which is `paneStandin`, a Go stand-in rather than `lib/live-stop-model.ts`, since the driver's acts run in a busybox container that carries no bun.
The setup hook's command is the proof's own reader, the same in every stage, and the evidence names it as a fixture.
The daemon, its boot and image probe, its supervision and rollout, the pods, and the workers' launcher, Oh My Pi and plugins are the real ones.

`configmap_rollout_kind_test.go`, untagged, writes every stage of both projects on every `go test`, loads each through `config.Load` with the run's environment, holds its digest to its records and its bundle to `configdigest.ReadBundle`, holds its coverage, its difference from the `before` stage and from the stage it is deployed over, builds every invalid bundle and holds each to its refusal, reproduces both canonical vectors, and builds the runtime through `sandbox.New` against a stand-in API server.

`CONFIGMAP_ROLLOUT_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, `stages/<project>/` with every stage file and the bundle, `results/<case>/<check>.json` with each act's one JSON object, `refusals/` with every invalid bundle, `mutant.diff`, `standins/` with every request each stand-in answered, every container's log and every daemon's (`daemon-<n>.log`), the pods' YAML after each deployment, the bytes each `exec` read, and on a failure what the cluster held.
