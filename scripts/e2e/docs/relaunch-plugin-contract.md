# relaunch-plugin-contract.sh

- `relaunch-plugin-contract.sh`

  a relaunch of a claim registers on this daemon's plugin contract, and a relaunch into a pod whose plugins already speak that contract installs nothing, driven through the daemon package's idle rig with real processes under the real Sandbox runtime:
  eight rows, each on a claim of its own issue, read what the runtime's install decision did by what really ran, the start wrapper, the files bun installed, the plugins Oh My Pi loaded and the contract its pi-legion registered on.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `bun` with the checkout's `node_modules`, `node`, `jq`, `flock` and `jj`; the script starts the NATS server the rig runs on; no Docker, no cluster and no tmux

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/relaunch-plugin-contract.sh     # → "relaunch plugin contract e2e: PASS in <n>s", exit 0
```

Let D be `api.DaemonAPIVersion()`.
A claim whose process registered on D carries no plugin set of its own in its relaunch's spec (`internal/daemon/specs.go`, `stalePluginInstall`).
When such a claim is relaunched into the pod it already runs in, the Sandbox runtime keeps that pod and decides whether the start installs the set the daemon pins (`sandbox.Options.Plugins`), in `relaunch` (`internal/runtime/sandbox/relaunch.go`).
It decides by the contract the pod's template records of the daemon that made it (`anotherContract`, `internal/runtime/sandbox/podcontract.go`), and by the pod's image where the template records none (`podImageDrift`).
A Resume into a kept pod on another image than the configured one whose template records no contract, or one below the task-branch adoption contract (`api.DaemonAPITaskBranchAdoption()`), never reaches that decision: that pod's Oh My Pi may not take `--resume-in-cwd`, so the runtime refuses the Resume (`resumeDirectoryUnknown`, wrapping `runtime.ErrResumeDirectoryUnknown`).
The claim then starts a fresh agent in the same pod in its place (`internal/supervise/machine.go`, `startFresh`), a Spawn whose spec carries `InPlaceOfResume` and the set the daemon's configuration names (`stalePluginInstall`), which that Spawn installs.
This proof holds both to what each process does.

## The backend

The daemon package's idle rig (`internal/daemon/idle_rig_test.go`) runs the real daemon `run` over an isolated PostgreSQL and NATS, and the real Sandbox runtime over the rig's Kubernetes API stand-in (`issueSandboxAPI`).
The stand-in starts one real single-role `launcher.Run` per role of each pod it reports Ready.
Each launcher starts the launch adapter (`internal/daemon/testdata/launch-adapter`) as the role's `legion`.
The adapter puts the pod root of that role, a directory of the run's own, in front of each path of the start command under `/legion/`, `/opt/legion/` or `/var/run/legion/` and in front of `/usr/local/bin/bun`, refuses the launch where the rewritten command differs from the original in any other token (`internal/testlaunch`, `Compare`), writes a diff of the launch that masks each environment value but the launch's names and the role's directories, and each argument of a credential's flag, and execs the real `legion worker-shim` built from this checkout.
That rewrite is the run's one instrumentation, and the adapter computes no contract, reads no package manifest and chooses no extension path.
So the shim runs the real start wrapper with its install block and plugin check (`internal/runtime/rolestart/argv.go`: `startScript`, `installBlock`, `pluginCheckScript`), the run's own bun and node, and the real Oh My Pi `LEGION_TEST_OMP` names.
That Oh My Pi loads the plugins its `--extension` roots name and registers through the daemon's API.
Each of the stand-in's launchers says `nestedFiles` in its hello, so for each generation it starts here the daemon also writes its Oh My Pi rules (`internal/runtime/omprules`) as start files and names their directory, `/var/run/legion/private/g<generation>/omp-rules`, as a third `--extension` after the two plugin roots (`launcherCommand` and `agentArgv`, `internal/runtime/sandbox`).
Container isolation, uid 1000, gVisor and the worker image's own file layout are not proven here: the kind proofs and the Sandbox runtime's live lifecycle test (`internal/runtime/sandbox/live_lifecycle_test.go`) cover them.
`internal/daemon/launch_adapter_test.go` holds the adapter's rule to the four start commands the runtime renders (`internal/daemon/testdata/launch-adapter/*.json`, which `TestCaptureLaunchAdapterFrames` in `internal/runtime/sandbox` writes and compares with the current render).

The driver packs four builds once with [`lib/pack-plugin.sh`](./lib/pack-plugin.md): pi-envoy, pi-dispatch, a pi-legion that declares D, and a pi-legion that declares D-1 (`--daemon-contract`).
It refuses a D-1 below `api.DaemonAPIFloor()`, since a pod below the floor may no longer run a role under this daemon, and the row would prove nothing.
It also refuses a D-1 below `api.DaemonAPITaskBranchAdoption()`, since the runtime refuses a Resume into a pod on another image that records a contract below it, so `older-contract` and `operator-resume` would start a fresh agent in place of their Resume.
Each image the stand-in serves has a directory of its own holding its three plugin roots (pi-envoy, pi-legion and pi-dispatch when present), each tarball unpacked as `packages/daemon/docker/worker.Dockerfile` unpacks the image's.
The configured image and another image carry the pi-legion that declares D, and the older image carries the one that declares D-1, each beside pi-envoy.
A pod root's `/opt/legion/pi-envoy`, `/opt/legion/pi-legion` and `/opt/legion/pi-dispatch` follow the image the stand-in records for the issue's pod, which the driver moves whenever it moves that image.
The set the daemon pins is the D pi-legion, the pi-envoy and the pi-dispatch tarballs as the pack wrote them, set as the runtime's `Plugins` where the rig builds its options.
The set the daemon's configuration names (`runtime.kubernetes.plugins`), which a stale claim's own launch spec carries and so does the Spawn of a fresh agent in place of a refused Resume, is a copy of the same tarballs at paths of their own, so the start wrapper's install line says which set a start installed.

Every role runs Oh My Pi in an Oh My Pi home and profile of the run's own, with one model stand-in that answers every turn.
Every role's memory overlay turns Hindsight on at a stand-in of the driver's own, which a row has hold the recall of the next prompt carrying that row's marker past the daemon's wait for the turn.
The rig's runtime has no secrets broker, so it names no Dispatch URL to a role, and the plugins read nothing from Dispatch.
With `prompt_failure_limit` at 1, that one acknowledged prompt that starts no turn retires the process, and the retirement keeps the claim's session, so its relaunch asks the runtime a Resume of that session.
The script starts one nats-server with JetStream and HTTP monitoring for the rig, `LEGION_E2E_NATS_BIN`'s or v2.15.4, the version `packages/envoy` pins, built into a directory of the run's own, and names its client and monitoring endpoints to the driver in `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`.
`internal/testnats` lends the rig that server and refuses one older than nats-server 2.15.3, and the driver prints the version it connected to.
[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md) starts its own broker beside it, which this driver does not use.

## What each row reads

| Read | Where it comes from |
| :--- | :--- |
| the relaunch's spec | every Spawn and Resume the daemon asks of the runtime, with its plugin set, the session it continues, whether it is a fresh agent's in place of a refused Resume (`InPlaceOfResume`), and the runtime's answer, kept by a recorder around the runtime that the rig hands the daemon in place of the runtime |
| the refusal | on `no-record/other-image`, the runtime's answer to the Resume, which must wrap `runtime.ErrResumeDirectoryUnknown`, and the daemon's own line `supervise: the pod cannot show that its Oh My Pi takes --resume-in-cwd, …` for the claim, written once before the fresh agent's Spawn; a Resume the runtime answered any other way fails the row at `refused`, before any read of what ran |
| the start command | The launch adapter records the original wrapper and package list, or a command without a wrapper. The new command loads `pi-envoy`, `pi-legion` and the generation’s `omp-rules` directory in order. An install also loads `pi-dispatch` last. |
| the install | On a row that installs plugins, `legion/scratch/state/<slot>/legion-plugins/g<generation>/node_modules/@sjawhar` under the pod root holds `pi-envoy`, `pi-legion` and `pi-dispatch`. Each has a `package.json`. The installer removes the earlier generation planted by the test. The new directory is absent on rows without an install. |
| the loaded plugins | Each plugin root has the expected `package.json`. On a row without an install, each plugin root resolves to its image directory. The `omp-rules` directory contains exactly the files the daemon sends through `omprules.Files`. |
| the registration | every `POST /legion/v1/claims/register`, kept with the daemon's answer by a recorder in front of the daemon's API that every role's `LEGION_DAEMON_URL` names, and `GET /legion/v1/operator/claims?token=` for the claim's `pluginContract`, `generation` and `session`; the first registration of the relaunched generation must be on D, and a later generation on D after a refusal is no pass |
| the stale registration's refusal | on `stale-claim/explicit-pair` and `replaced-pod`, the daemon's own `api: refused a claim request` line for the row's claim, request `register` and contract D-1; the relaunch can stop the registering process before the daemon's answer reaches the recorder |
| the retirement | on every row but `Spawn` and `operator-resume`, the daemon's own `supervise: retired after prompt failures` line for the row's claim, and the Hindsight stand-in's recall of the task carrying the row's marker, which the retirement must cut off before its hold has run |
| the pod | its uid on the stand-in and its launcher starts |

## The rows

Each row prints `== <row>`, what it read and `ok <row> (<s>s)` only after every read the table above names for that row holds, or `FAIL <row> at <assertion> (<s>s)`.
Each runs as a subtest of its own, so a row that fails does not keep the next from running.
Before its relaunch, every row but `Spawn` reads back that its claim is registered on D in a session of its own, so its relaunch's spec carries no set of the claim's own.

| Row | The claim and its pod | Held to |
| :--- | :--- | :--- |
| `older-contract` | registered on D, idle; its pod's template records D-1, at or above the task-branch adoption contract, and the pod runs the older image, whose own set speaks D-1; one silent prompt failure retires it | a Resume of the same session into the same pod (same uid, no new launcher start) whose spec carries no set; the pinned set installed, with the earlier generation's planted directory removed, and loaded; the first registration on D |
| `no-record/other-image` | as `older-contract`, but the template records no contract (the stand-in deletes the key) | first a Resume of the same session whose spec carries no set, which the runtime refuses with `runtime.ErrResumeDirectoryUnknown`, and the daemon's line of it (`refused`); then, in the same try and at the same generation, a Spawn of the claim carrying `InPlaceOfResume` and the configured set; the same pod (same uid, no new launcher start); a new session; the configured set installed, with the earlier generation's planted directory removed, and loaded; the first registration on D |
| `daemons-contract/other-image` | the template records D and the pod runs another image, whose set speaks D | a Resume of the same session into the same pod; no start wrapper and no install directory; the image's own roots loaded; the first registration on D |
| `no-record/configured-image` | no recorded contract, the configured image | a Resume of the same session into the same pod; nothing installed; the configured image's set loaded, which registers D |
| `stale-claim/explicit-pair` | its pod runs the older image while its template records D, so the Resume after its silent failure installs nothing and its process registers on D-1, which the daemon refuses: the claim is stale, and its next launch spec carries the configured set | that next relaunch a Resume of the same session into the same pod, its spec carrying the configured set; that set installed and loaded; its first registration on D |
| `replaced-pod` | such a stale claim; the recorder holds the Resume that carries the set while the stand-in reports the pod ended (phase `Failed`) | the launch replaces the pod onto the configured image: a new pod uid and a second launcher start; no install directory, since a replacement clears the set; the image's set registers D |
| `Spawn` | the root architect's new claim, with no session, started in the implementer's kept pod on the configured image, whose template records D-1 | a Spawn whose spec carries no set; a new session; nothing installed; the configured image's set registers D |
| `operator-resume` | as `older-contract`, but relaunched by the operator's `POST /legion/v1/operator/claims/<token>/suspend` and then `/resume`, which end only the role's process and keep the pod | a Resume of the same session into the same pod; the pinned set installed and loaded; the first registration on D |

## Prerequisites

It runs on a Linux host with `go`, `git`, `jj` 0.38 or later, `awk`, `tar`, `python3`, `jq`, `bun` (after `bun install --frozen-lockfile` at the checkout's root), `node` and `/usr/bin/flock`.
A role's `PATH` is the one its pod is told, the launcher's directory and then the image's, so where `node` or `jj` is in none of the image's directories, `/opt/legion/bin`, `/opt/omp/bin`, `/opt/codegraph/bin`, `/usr/local/bin`, `/usr/bin` and `/bin`, the driver links the run's own into the adapter's own directory, which leads that `PATH`; the start wrapper names `flock` by its path.
`LEGION_OMP_PATH` is required and names the Oh My Pi every role runs, an absolute executable; the script exports it as `LEGION_TEST_OMP`, the name the driver reads, since the daemon package's `TestMain` drops each `LEGION_*` variable it guards but `LEGION_TEST_*`, `LEGION_E2E*` and a few it names (`internal/fixtureenv`).
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on, on a loopback host.
`LEGION_E2E_NATS_BIN` names a nats-server to run in place of the one the script builds.
The run's work directory, the driver's `TMPDIR`, must be outside `/legion`, `/opt/legion` and `/var/run/legion`: the adapter moves every path under those, and the driver refuses to start where its own files would be one, so a Legion issue pod, whose `TMPDIR` is under `/legion`, does not run it.
A `builds` Job runs it.

## Evidence

`RELAUNCH_PLUGIN_CONTRACT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps:

- `transcript.log` and `proof.log`, the run's and the driver's output;

- `nats-driver.log`, the log of the nats-server the rig runs on, and `nats.log`, the helper's broker's;

- `daemon.log`, the daemon's own log;

- `launch-adapter/`, the adapter's masked diff of every launch, one file per issue, role and generation;

- `registrations.json`, every registration with its boot token and its secret redacted;

- `install-<row>.txt`, each row's install-directory listing.

## Duration

The driver runs under a 40-minute deadline.

## Negative controls

Each control changes one thing in a disposable copy of the pushed head and runs the same script; the targeted row fails at its named observation:

| Control | Row that fails |
| :--- | :--- |
| reverse only the install of the pinned set for a Resume into a kept pod on another contract (`relaunch`'s block that sets `r.plugins`) | `older-contract` and `operator-resume`: the first registration after the relaunch is a refusal on D-1, with the claim registered on D and no set in the spec read back before it |
| remove only `stalePluginInstall`'s clause for a fresh agent in place of a refused Resume (`SessionLossResumeDirectoryUnknown`, `internal/daemon/specs.go`) | `no-record/other-image` at `spec`, `registration`, `install` and `load`: the in-place Spawn carries no set, nothing is installed, and the fresh agent loads the older image's set, whose registration on D-1 is refused |
| decide the install from `podImageDrift` alone | `daemons-contract/other-image`: an install directory |
| drop the explicitly supplied set before the start | `stale-claim/explicit-pair`: the supplied set neither installed nor loaded |
| keep the set on a replaced pod | `replaced-pod`: an install directory in the new pod |
| drop the guard that installs for a Resume alone | `Spawn`: an install directory |
| install wherever the template records no contract | `no-record/configured-image`: an install directory |
| return no refusal for a registration on an older contract once the relaunch it raises has run (`staleRegistration`, `internal/supervise/plugin.go`) | `stale-claim/explicit-pair` and `replaced-pod` at `stale`: the daemon writes no `api: refused a claim request` line for the claim on D-1 |
| let the Hindsight stand-in hold a recall for its whole hold after the client has gone (`hindsightStandin.ServeHTTP`, `internal/daemon/busy_relaunch_live_test.go`) | every row a prompt failure retires, which is every row but `Spawn` and `operator-resume`, at `recall-held`: the recall ran its whole hold, so nothing shows that the retirement cut it off |
| name no rule extension for a relaunch (`l.ompRules = false`, `relaunch`, `internal/runtime/sandbox/relaunch.go`) | every row at `load`: the generation's Oh My Pi loads the two plugin roots alone |
