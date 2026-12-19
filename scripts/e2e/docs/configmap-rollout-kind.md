# configmap-rollout-kind.sh

- `configmap-rollout-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, the real daemon runs as a process of its own, `legion start` from the daemon image in a container on the kind network, beside the run's own Postgres, NATS, the listener built from the checkout and the driver's stand-ins for Dispatch, GitHub and the model;
  its own boot launches the issue pod a seeded claim left mid-launch, its controller keeper launches the controller's pod, each role records what it read at its start through the setup hook, and each deployment of changed ConfigMap data and its `config_digest` has the daemon replace both pods on its own, while an unchanged deployment, a held claim and an unrelated Pod and Job see no replacement, and a mutant daemon that never reads a digest as moved fails the same assertions

```sh
bash scripts/e2e/configmap-rollout-kind.sh     # → "configmap rollout kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/configmap-rollout-kind.sh --worker-image <ref@sha256>
bash scripts/e2e/configmap-rollout-kind.sh --release-commit <40 hex> [--config-bundle <manifest>] [--control none|stale-digest]
bash scripts/e2e/configmap-rollout-kind.sh --daemon-image <ref@sha256> --worker-image <ref@sha256> [--config-bundle <manifest>] [--control none|stale-digest]
```

Runs on an amd64 (x86_64) Linux host only, with docker, go, git, kubectl, curl, jq, zstd and a tar that supports `--zstd`.
It installs kind v0.33.0 by sha256 unless `LEGION_E2E_KIND` names a kind binary.
A run is in checkout mode unless it names `--release-commit`, or both `--daemon-image` and `--worker-image`, which make it a [published run](#published-mode).
In checkout mode the worker image is `--worker-image`, else `LEGION_E2E_IMAGE`, else the worker image of the checkout's own commit, read by digest with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_worker_image`.
The daemon image is `--daemon-image`, else the worker image, whose entrypoint is `legion`.
Every image is named by digest, and a tag is refused with exit 2.
`--config-bundle <manifest>` and `--control stale-digest` belong to published mode, and a checkout run that names either is refused with exit 2; `--control none` is the default.

A deployment of a stage applies the stage's ConfigMaps, then stops the daemon's container and starts a new one on the stage's `legion.yaml`, as a `Recreate` deployment does.
Nothing of the run launches, suspends the Sandbox of, deletes or replaces a pod of the project under test: every replacement a check reads is the daemon's own.
Each stage differs from `before` in its ConfigMap data and its `runtime.kubernetes.pod.config_digest` line alone, with every volume and mount name unchanged:
`after` changes every family of startup data a pod consumes, and `hold` changes the operator route's `models.yml`, the `sub_path` file whose ConfigMap key is not its projected path, alone.
Each act keeps one JSON object at `results/<case>/<check>.json`: the case is `baseline` for the project `CMROLL`, `mutant` for the fresh project `CMMUT` under the mutant daemon, and `restored` for `CMMUT` under the daemon image again.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | amd64, the tools, the flags, and both images by digest |
| `drivers` | the static test binary of `TestTheConfigMapRolloutLive` (`internal/daemon/configmap_rollout_live_test.go`, `-tags e2e`), the listener and envoy's `fixturebuckets` of the checkout, and the mutant daemon: the checkout's two Go modules copied, `configDigestMoved` (`internal/runtime/sandbox/drift.go`) given `return false` as its first statement and nothing else, the diff kept as `mutant.diff`, built with the image `legion`'s commit and contract order stamp, and held to that `legion`'s `version` and `version --contracts` |
| `cluster`, `agent-sandbox`, `gvisor`, `image` | the kind library's; the worker image in the node's containerd and the daemon image in the host's docker |
| `services` | one network namespace on the kind network, at one address, holding Postgres (databases `legion`, `legion_cmmut` and `sessions`), NATS with JetStream holding the buckets a listener copies, which envoy's `fixturebuckets` of the checkout creates on loopback there since no listener creates them, the listener and the stand-ins, a Dispatch stand-in for each project among them, each answering there |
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
Dispatch, which is `liveDispatch` behind the driver's own front (`configMapRolloutDispatch`), one for each project, which answers the reads the pods' Oh My Pi plugins make that the board does not model, as Dispatch answers a session and an issue with nothing to show: the people's answers, the session's open asks, `whoami`, and the capability report's `dispatch read` of the issue's references, its reference graph (including the incoming `kind=child_of,blocked_by` read) and its coverage, each counted by project and route in the `stand-ins` result's `dispatchPluginReads`;
and the model, which is `paneStandin`, a Go stand-in rather than `lib/live-stop-model.ts`, since the driver's acts run in a busybox container that carries no bun.
The setup hook's command is the proof's own reader, the same in every stage, and the evidence names it as a fixture.
The daemon, its boot and image probe, its supervision and rollout, the pods, and the workers' launcher, Oh My Pi and plugins are the real ones.

`configmap_rollout_kind_test.go`, untagged, writes every stage of both projects on every `go test`, loads each through `config.Load` with the run's environment, holds its digest to its records and its bundle to `configdigest.ReadBundle`, holds its coverage, its difference from the `before` stage and from the stage it is deployed over, builds every invalid bundle and holds each to its refusal and its sentinel names, reproduces both canonical vectors, writes the stale-digest control of the `after` stage and holds it to its one changed line, derives a published run's fixture from the proof's own bundle written for other addresses and another image and holds the substitution record and the binding, and builds the runtime through `sandbox.New` against a stand-in API server.

`CONFIGMAP_ROLLOUT_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, `stages/<project>/` with every stage file and the bundle, `results/<case>/<check>.json` with each act's one JSON object, `refusals/` with every invalid bundle, `mutant.diff`, `standins/` with every request each stand-in answered, every container's log and every daemon's (`daemon-<n>.log`), the pods' YAML after each deployment, the bytes each `exec` read, and on a failure what the cluster held.

## Published mode

A run that names `--release-commit <40 hex>`, or both `--daemon-image` and `--worker-image`, runs published images and builds no daemon and no image.
Every daemon it starts is the daemon image's own `legion start`, its own entrypoint; the run builds no mutant, runs no `restored` case, and a start that would run any other `legion` fails the run.
It builds the driver and the listener from the checkout, as checkout mode does, and keeps checkout mode's seed, stand-ins, observe acts and assertions.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as checkout mode's; `--release-commit` is refused beside either image flag, and `--config-bundle` must name a readable file |
| `release` | `--release-commit` alone: the commit's Legion release, a `legion-v<version>` tag of `cybermonklabs/legion` at the commit (`git ls-remote`), whose release's `## Worker image` section names the digest that `ghcr.io/cybermonklabs/legion-worker:sha-<12 hex>` names, an image labelled with the commit as `org.opencontainers.image.revision`, the version as `org.opencontainers.image.version` and `https://github.com/cybermonklabs/legion` as `org.opencontainers.image.source`; that one image is the daemon image and the base worker image; a commit with no such release, tag, section or label is refused with exit 2 |
| `compatibility` | both images pulled, a missing one refused with exit 2; the daemon image's entrypoint is `["legion"]`; each image's own `legion version`, the commit it names and `legion version --contracts`; the worker's contracts equal the daemon's; a worker image that is not the daemon image is the Legion base worker published for the commit its `legion` names, or carries that base's `legion` byte for byte, whatever its own revision label; each image's digest, labels, base and attestation are kept in `results/published/` |
| `drivers` | the driver, the listener and `fixturebuckets`, and no daemon |
| `bundle` | `--config-bundle` alone, before any cluster: `configdigest.ReadBundle` validates the producer's bundle whole, a refusal ending the run with exit 2 and its sentinel errors; each family names a stage (lowercase words joined by dashes); both canonical vectors are reproduced |
| `cluster`, `agent-sandbox`, `gvisor`, `image`, `services` | as checkout mode's, with the bundle's namespace made and its project's Dispatch stand-in at port 8093 |
| `stage-files` | the driver's own `before` and `after` stages of `CMROLL`, or the fixture derived from the bundle; with `--control stale-digest`, each after case's control |
| `bundle-refusals` | as checkout mode's, on the driver's own stages alone |
| `published-<case>-before`, `published-<case>` | for each after case (`after`, or each family of the bundle), from a fresh deployment of the project: the seed, a daemon on `before`, `pods-ready`, `startup-receipts` and `steady`, the case's own baselines; then the case's data and digest deployed and the `after` check, whose assertions must hold |
| `stale-digest-<case>-before`, `stale-digest-<case>` | with `--control stale-digest`, from another fresh deployment: the case's data deployed under the `before` digest; the same `after` check must fail every one of its UID and new-value assertions (`new-issue-pod`, `new-controller-pod`, `receipts`) while the same published daemon shows `/readyz` ready, its controller registered, both claims holding pods, its last sweep run and two or more update passes; `results/<case>/control.json` names each failed assertion and its observed value; an act with no result, a failed boot or a daemon that never reconciled fails the run |
| `cleanup` | as checkout mode's |

A fresh deployment after the first stops the daemon, deletes the project's Sandboxes and waits for their pods and the volume claims they own to go, restarts NATS and the listener (keeping each one's earlier log), gives the project's Dispatch stand-in a fresh board, makes the project's store and the session database anew and empties the daemon's state directory; `results/<case>/reset.json` names what it deleted.
The control is the after case's `legion.yaml` with its `runtime.kubernetes.pod.config_digest` line alone set to the `before` payload's digest, written only once `configdigest.ReadBundle` has accepted the bundle it is written over, and never passed to bundle validation, which would refuse it.

With `--config-bundle`, the derivation copies each payload's ConfigMaps and inputs files byte for byte and substitutes only the environment settings of the producer's `legion.yaml`: its state directory, store, ports and addresses, token files, Dispatch and its broker, the listener, NATS and its credentials, its private-name rules file and leak check, its GitHub Apps, and in `runtime.kubernetes` its worker image, storage class, cluster credentials, scheduling, resources, session store, agent secrets, repository cache, setup hook, Sandbox runtime and its pods' service accounts, each set as the run's own `legion.yaml` sets it or removed where that file sets none.
The substitution record in `results/published/stage-files.json` names each key, what was done, the sha256 of the producer's value and the fixture's value, never the producer's value.
The producer binding, `runtime.kubernetes.namespace` and the pod's volumes, mounts and `config_digest` as `config.ReadKubernetesFile` reads them, must be byte for byte the producer's, and `configdigest.ReadBundle` must read the fixture at the producer's digests and records; any difference fails the run.
The producer's `legion.yaml` must launch its controller with the daemon (`controller: daemon`).
A bundle is private: the run copies none of its files into the evidence, keeps no pod YAML, and its setup hook prints the sha256 of each input and no bytes, so its evidence is names, digests and the substitution record.
Its operator route names its own provider, which the run does not serve, so the `model` assertion is neither read nor required on a bundle, and the rollout bound grows by twice the part of `pod_update_grace_minutes` above one minute.

## configmap-rollout-published-kind.sh

- `configmap-rollout-published-kind.sh`

  `configmap-rollout-kind.sh` in published mode, the hosted row that runs a Legion release's images, or two images by digest, with the stale-digest control, and builds no image

It runs `configmap-rollout-kind.sh --release-commit <commit>`, the commit `CONFIGMAP_ROLLOUT_RELEASE_COMMIT` names or the checkout's `HEAD`, or `--daemon-image` and `--worker-image` from `CONFIGMAP_ROLLOUT_DAEMON_IMAGE` and `CONFIGMAP_ROLLOUT_WORKER_IMAGE`, given together, with `--control` from `CONFIGMAP_ROLLOUT_CONTROL` (`stale-digest` by default).
`e2e.yaml` sets the four from its dispatch inputs `release_commit`, `daemon_image`, `worker_image` and `control`:

```sh
gh workflow run e2e.yaml --ref main -f script=configmap-rollout-published-kind -f release_commit=<40 hex>
gh workflow run e2e.yaml --ref <branch> -f script=configmap-rollout-published-kind -f daemon_image=<ref@sha256> -f worker_image=<ref@sha256>
```

`.github/e2e-scripts.json` marks the row `dispatch_only` and gives it no `head_worker_image`, so the run builds no head image.
`CONFIGMAP_ROLLOUT_EVIDENCE_DIR` is its evidence directory, as for checkout mode.
