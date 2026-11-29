# Live proofs

Each script here runs real binaries built from the checkout against real dependencies on this box and fails loudly on the first step that does not hold.
Some are a stage's gate for the Go coordinator
— unit tests do not gate a stage, these do; others prove one capability end to end against the world it will run in.
A later stage's script lands beside these;
`lib/` holds what the stage scripts share:
standalone helpers they run, and the files they source, which `shellcheck` follows from this directory through `scripts/e2e/.shellcheckrc`:

- [`lib/rig.sh`](#librigsh)

- [`lib/process-tree.sh`](#libprocess-treesh)

- [`lib/workflow.sh`](#libworkflowsh)

- [`lib/github-apps.sh`](#libgithub-appssh)

- [`lib/namespace-rig.sh`](#libnamespace-rigsh)

- [`lib/session-db.sh`](#libsession-dbsh)

- [`lib/claude-transcript.sh`](#libclaude-transcriptsh)

- [`lib/kind-sandbox.sh`](#libkind-sandboxsh)

- [`lib/omp-home.sh`](#libomp-homesh)

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
A new script's section, and its item in the index list below, go next to the script it is most like, never after the last script or before the first `lib/` section unless that is where it belongs.
`bun scripts/semantic-line-breaks.ts scripts/e2e/README.md` checks the layout, and `--write` fixes it.

Every `docker run` in these scripts sets a CPU and a memory limit inline, and its container is removed when the run ends (an `EXIT` trap's `docker rm -f -v`, or `--rm`):
the proofs run on a shared devbox, where an unbounded container takes cores and memory from every other run there.
A container is named for the pid of the driver that started it, and the kernel hands a pid out again, so Stage 4b's teardown removes by label rather than by name:
every container it starts carries that run's own id as the docker label `legion.dev/e2e-run`, and the teardown removes a name only while the container at it carries that id (`remove_run_container`, `lib/stage4b-run-containers.test.ts`).
What an earlier run left stays for [`lib/leftovers.sh`](#libleftoverssh) to name to the operator.
Every scratch Postgres keeps its data directory on `tmpfs`, so no run leaves a volume behind, and tmpfs is charged to the container's memory.
Every scratch Postgres gets `--cpus 2 --memory 2g`, except the session databases of Stage 4a and Stage 4b, which get `--cpus 2 --memory 4g`:
they hold every pod's Oh My Pi session for the whole run, hours for Stage 4b.
NATS gets `--cpus 1` (0.5 in `lib/nats-stream.test.ts`) `--memory
512m`, enough for one run's JetStream streams.
A kind proof's containers on the kind network get `--cpus 2 --memory 2g`:
each runs one static binary from the work directory, a Go test driver that runs the daemon against the cluster or, in `share-volumes-kind.sh`'s probe, `legion probe-boot`.
The one exception is kind's node container, which `kind create cluster` starts ([`lib/kind-sandbox.sh`](#libkind-sandboxsh)):
it has no limit, because the kubelet inside it reads the host's capacity, not a cgroup cap.
`burstable-kind.sh`'s pods declare memory limits of 8 Gi and 32 Gi, which the kubelet admits against the host's memory;
a smaller cap on the node lets the kernel kill pod processes below their own limits, and the kubelet does not see why.

Every `legion.yaml` a proof writes for a Go daemon sets `worker_wakes_per_minute: 0`, which turns the daemon's wake pacing off (INFRA-976).
A proof starts roles and waits on bounded times, and at the default of 8 wakes a minute every wake after the first would spend those waits queueing for its turn.
The three kind proofs write no such file: the Go live tests they drive write theirs, and each launches through the Sandbox runtime itself, where no wake is paced.

Every stage proof marks each process it starts with `LEGION_E2E_RUN=$work` once its transcript runs, and its teardown and its checks that no process remains take only the processes that carry the mark ([`lib/process-tree.sh`](#libprocess-treesh)'s `marked_processes`):
a person's shell or `tail -f` working under the run's directory is never signalled or waited on.
A host that runs them needs GNU findutils 4.9 or later (`find -files0-from`, which Ubuntu 24.04 ships and 22.04's 4.8 does not): with an older `find` the port-holder read (`listening_holders`) and the leftovers check (`refuse_leftovers`) exit 2 at every call.

Each item below names a script, then what it proves.

- `stage1-skeleton.sh`

  `legion start` boots against a local Postgres, serves `/healthz` and `GET /legion/v1/state`, answers `GET /readyz` 200 once it serves, read after `/healthz` at the first boot and again after the restart, since the readiness latch is one-way and the booting process's own, so a daemon that answers `/healthz` while it never latches is what each of the two reads catches;
  answers `legion state` with the 22-row capability report on it (`resource-limits` open under tmux, carrying the `capabilities.decided` line to write;
  `pool-capacity` present, since tmux runs no probe pod; `repository-cache-room` present with `source` `caches`, since tmux runs no repository cache), registers itself in the Go daemon's own legions registry, survives a restart against the same store with its first boot time intact, refuses a wrong Postgres password at once by the host and never by the password, and, as a second daemon behind a proxy that resets its first two connections to that Postgres, opens its store by trying again 1 s and then 2 s later, and serves

- `stage4a-sandbox-runtime.sh`

  the Agent Sandbox runtime (`internal/runtime/sandbox`) on the production cluster, driven through the Legion daemon's restricted identity and nothing more, every check of the run keeping its sessions in a scratch Postgres of the run's own (`session_store: postgres`;
  the daemon requires a store that keeps sessions in a database):
  the Agent Sandbox install check accepts and refuses by name;
  the image probe Sandbox passes; a root provisions its workspace, registers, runs under gVisor and adopts its working copy's author;
  every container of its pod reserves the issue pod's one cpu and memory reservation with request equal to limit (the rig's overrides and the daemon's defaults both), the pod is `Guaranteed` with no affinity, and the checkpoint reads that one reservation, which all six roles share, back inside the pod:
  `nproc` and `MemTotal` on AWS, the pod's cgroup cpu quota and `MemTotal` on GKE, where a sandboxed pod on the container-optimized compute platform reads `nproc` 2 whatever it reserves;
  a second role joins the root's issue pod;
  suspend, resume, a same-agent refusal of a session the table lacks, a pod killed in place, and a relaunch before registration each hold;
  a new tree's root and child spawned at once each provision an issue pod whose Sandbox owns no claim template and whose disk is that pod's own, neither able to read the other's workspace;
  a fresh runtime re-adopts every live pod, and the pod it killed meanwhile comes back with a disk of a new uid and an empty marker on it, the claim resuming from the table;
  the orphan sweep honours its grace and takes the swept issue's pod and that pod's disk;
  releasing one role leaves the issue's pod and disk, and the tree's cleanup takes both;
  a launch that replaces an issue pod another role still runs in names the replaced pod on its Sandbox, and the running role is observed displaced and resumes into the new pod;
  closing an issue deletes its Sandbox with the role Secrets and leaves no disk, and the resume after it brings Sandbox, pod and disk afresh with `LEGION_WORKSPACE_RECREATED=true`; and the namespace matches its snapshot.
  Devbox only

- `pack-memory-job.sh`

  git and jj stay within memory in a large workspace under gVisor, measured as one Kubernetes Job on the worker image digest the caller names, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role", for the checks `c-git-rows`, `c-jj-snapshot-memory`, `c-handoff-head-read-memory`, `c-shim-adoption-memory` and `c-budget-under-gvisor`:
  the image's own `legion workspace-init cache` and `provision` make the clone and jj workspace on the Job's disk volume, as an issue pod's are made, with each jj command of provisioning measured through a measuring `jj` first on `PATH`;
  for `c-pack-window-config` and `c-release-source`, the image's `git config --system --get` of the four pack settings, and its `jj --version` against `worker.Dockerfile`'s `ARG JJ_TOOL`;
  under the role's own `GIT_CONFIG` block, which the harness builds from its checkout (`go run ./internal/runtime/sandbox/rolegitconfig` in `packages/daemon`), the four pack settings read at command scope, beside the clone's values;
  `git log --first-parent -- <file>`, `git status`, a push of a new commit to a `git daemon` outside every measured process tree, and a fetch from GitHub of the default branch's newer commits (100 MiB or more) into a clone lacking them, each with the role's settings and with git's defaults forced;
  on the workspace and on a copy of the provisioning root, the same edits, then `jj diff`, `jj diff --name-only`, a commit made and pushed with git, `handoff-record.ts`'s `STANDING` read, unmeasured, `git fetch` of the provisioned clone's heads as refs the copy lacks (`refs/remotes/source/*`) and `git commit` at fixed dates, then `describedArgs`, importing both, another commit, and `adoptionArgs`, with the image's jj on the workspace and with jj `0.45.1-sami.20260910-043938` on the copy;
  and R10's rows: the seven role commands R10 names, with the same fetch and commits, and provisioning's jj commands replayed on a fresh clone, each on a copy of its own, with jj `0.46.0-sami.20261008-234600`, the control, and the image's jj at `JJ_PACK_MAPPED_LIMIT` `64m`, `256m`, `512m` and `1g`.
  Copies hardlink the clone's packs and `cp -a` the rest; a disk too small stops it.
  Each measured command runs under GNU time and `lib/pack-memory-peak.py`, which every 0.1 s stops its tree (lest jj's chunk churn be read twice) to read `smaps`, and prints its largest total, that sample's pack `Rss` and anonymous memory, each part's peak, each process's split, the time stopped and the pod's cgroup charge;
  with the settings, a git row holds when the pod's charge, or the push's own tree, is under 2 GiB, and an image jj row when both figures are; a control under 2 GiB (git) or the pack (jj) is void.
  An R10 row holds when its stdout equals the control row's, its pack figure (largest pack `Rss`) is within its budget plus 8 MiB per object store plus 32 MiB, and its derived figure (GNU time's peak less its largest anonymous and other-file memory) within that plus 128 MiB; a control under 90% of the pack fails.
  The probe the Job runs is `pack-memory-probe.sh` beside the harness, which writes it and the sampler into the Job's command, since a Job holds no checkout to read them from, so the three files are one recipe and none is changed without the others;
  the harness refuses to run when `packages/daemon/internal/shim/commands.go` or `packages/pi-shared/src/handoff-record.ts` no longer builds a command the probe copies.
  Needs a pod whose projected credential may create a Job (`kubectl -n <namespace> auth can-i create jobs` answers `yes`), `go` and a checkout of the head measured, the image to measure by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's compute class, storage class, labels and annotations (`--node-selector`, `--storage-class`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--repo` and `--walk-file` name another public repository and file than firefox's;
  `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where this pod may create a Job, else `kubectl`'s own schema), creates nothing, and exits.
  Legion pod only

- `repository-cache-burst-job.sh`

  a burst of 20 `legion workspace-init provision` runs at once leaves the repository cache pod's CPU below 0.2 CPU while the cache's bucket is on, and above 0.5 CPU while it is off (check `o2` of INFRA-5789), measured as one Kubernetes Job on the worker image digest the caller names, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role":
  the image's own `legion workspace-init cache` and `provision` run against a double of Cloud Storage, IAM Credentials' `signBlob` and the metadata server (`packages/daemon/internal/repocache/fakegcs`), because no identity a Job may use can sign an address (`iam.serviceAccounts.signBlob`), so a real bucket's signed addresses are proved in production alone, and not by this run.
  Each provision runs as an issue pod's one init container does: `--issue BURST-<n> --repo <owner>/<repo> --default-branch <the clone's> --root <a directory of its own> --credential-helper '!legion git-credential'`, with `LEGION_PROVISION_TOKEN_FILE`, `LEGION_REPOSITORY_CACHE_URL`, `LEGION_REPOSITORY_CACHE_TOKEN_FILE` and a `TMPDIR` of its own, and the probe reads its `workspace-init:` lines.
  The Job is one gVisor pod of three containers, `double`, `cache` and `fetchers`, each with a directory of its own on one disk volume mounted at `/scratch`, and two init containers that stage the files.
  The `double` is the non-test Go files of the package and of `cmd/fakegcs` in the harness's checkout, written into the Job's command and compiled there with the worker image's Go, never installed in the image.
  The probe the Job runs is `repository-cache-burst-probe.sh` beside the harness, which writes it and the double's sources into the Job's command, since a Job holds no checkout to read them from, so the files are one recipe and none is changed without the others, and the harness is run from a checkout of the commit whose worker image `--image` names.

  - Measuring.
    The `cache` container's request and limit are the production cache's default, 1 CPU and 4Gi, the same in both arms, and its sampler reads only that container's cumulative CPU counter (cgroup v2 `cpu.stat` `usage_usec`, or v1 `cpuacct.usage`, found from `/proc/self/cgroup` and `/proc/self/mountinfo`), so the double's and the fetches' CPU is not in it.
    The probe prints both files once, with no pod uid, and keeps a sanitized copy of their shape under `testdata/repository-cache-burst/`, which its `self-test` parses.
    Before the arms, the image's real `legion config check` passes a fixture `legion.yaml` with both `runtime.kubernetes.repository_cache` keys, passes one with neither, and refuses the bucket alone naming `service_account`.
    An attribution check then runs: a 3-second CPU loop in the `fetchers` container must move the `cache` container's counter by under 0.5 CPU-seconds, the same loop in the `cache` container by 2.4 to 3.6, and the measuring loop's own cost, idle for 20 seconds, must be under 0.02 CPU, a tenth of the enabled arm's ceiling, or the run is void.

  - The arms and the verdict.
    The enabled arm starts the cache with `STORAGE_EMULATOR_HOST` at the double and `LEGION_REPOSITORY_CACHE_BUCKET` set, waits for `/healthz` ready and for `GET /packs` to answer 200 with a manifest of every pack and index of the clone with its size (printed: the count, the bytes and the names, never an address), reads the counter, releases 20 provisions at one barrier (a file on the volume), reads it every 10 seconds and when the last provision exits, and stops the cache.
    `--refresh` is `24h`, so no refresh or repack lands in a timed interval.
    The 20 issue roots are deleted, and the disabled arm starts the cache on the same clone root with neither variable and does the same.
    Each arm prints the clone's refs count and pack sizes once, and each provision's exit status, wall time, `workspace-init: source=` line and reason, and `workspace-init: bucket object=` lines, never a URL, a query, a token or a ref's contents: every output is searched for `X-Goog-`, `Bearer`, `Authorization` and both tokens first, and a hit fails the run and prints nothing of that file.
    Each interval's CPU is the counter's change over its wall seconds, the final partial interval included.
    The run passes when, in the enabled arm, 20 provisions exit 0, each with `source=bucket` and the object lines of the manifest it was given, none with `source=/tar`, at least one sample read `/healthz`'s stream count and none found a `/tar` stream in flight, and every interval below 0.2 CPU;
    and, in the disabled arm, 20 provisions exit 0, each with `source=/tar reason=/packs is not served`, `/packs` answers 404, and at least one full interval (9.5 seconds or more) is above 0.5 CPU.
    A disabled arm with no such interval is void, not a pass: the run is too short to tell the arms apart.
    The probe's last line is `JOB-RESULT pass`, `JOB-RESULT fail` or `JOB-RESULT void`, and the harness reads that line, never the Job's phase.
    A leak fails the run, even one that stopped before any arm ended.
    `bash scripts/e2e/repository-cache-burst-probe.sh self-test` runs on any Linux host with bash 4 or later, GNU coreutils, `jq` and `awk`: the cgroup parser against the fixtures, the counter reads, the manifest check, and the verdict against synthetic series (a passing one, an enabled interval at 0.25 and at exactly 0.2, a disabled arm that never crosses 0.5 in a full interval or only in a partial one, a wrong source, an enabled arm whose `/healthz` was never read and one read once, a leak, a run stopped before any arm ended with a leak and without one, a failed attribution).
    `scripts/e2e/lib/repository-cache-burst-probe.test.ts` runs that self-test under `bun test`.

  - Inputs and running.
    Needs a pod whose projected credential may create a Job (`kubectl -n <namespace> auth can-i create jobs` answers `yes`), `kubectl` and `jq`, the image to test by digest (`--image`, from the `Worker Image` run's `Record digest` step), and the deployment's compute class, storage class, labels and annotations (`--node-selector`, `--storage-class`, `--label`, `--annotation`, or one file of them, `--job-settings`, whose lines are `<name>=<value>` with the names `node-selector`, `storage-class`, `namespace`, `service-account`, `label` and `annotation`), whose values are in that deployment's own declaration and in no file of this repository.
    The pod's CPU, memory and disk are inputs too (`--fetch-cpu`, `--fetch-memory`, `--double-cpu`, `--double-memory`, `--disk`), and the harness prints their totals for the cost annotations.
    The default disk, 120Gi, is sized for the default repository (`nodejs/node`, one pack and index of 1,777,396,269 bytes, measured 2026-11-26 in Job `infra-5789-cache-burst-fbmgg`): the cache's clone, the double's copy and 20 fresh issue roots at once, each the clone's packs, jj's import of them and a checkout of the default branch's files; the probe reads the clone's real size and the bytes of its default branch's files and refuses (void) when the volume cannot hold 20 roots beside it.
    The default fetchers' CPU, 16, is sized for 20 `git fsck --connectivity-only` runs at once: on firefox's history, 20 of them on 8 CPU ran out of both the bucket attempt's 15-minute bound and `/tar`'s 30-minute bound, and on the default repository 16 CPU ran each of the 20 fills of the burst's runs of 2026-11-26, before the provision took the fill over, in 91 to 208 s; a provision runs its jj steps and its checkout after its fill.
    A deployment whose admission lowers a CPU request that equals its limit gives the opt-out label of a timed run with `--label`, and the harness reads the cache container's request back from the admitted Job and refuses the run when it is not 1 CPU.
    `--repo` names another public repository than node's;
    `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where this pod may create a Job, else `kubectl`'s own schema), prints the cache container's CPU request as admitted, creates nothing, and exits.
    Run it detached, as `docs/kubernetes.md`, "Running a workload in the cluster from a role", and the harness's own header set out (`flock "$log" setsid -f bash …`): it runs about twenty minutes on the default repository (its pod ran 19m17s and 20m31s in the two runs of 2026-11-26 and 2026-11-27), and its clean-up is a trap that a tool killing a long call does not let run.
    Exit statuses: 0 pass; 1 the Job ran and a check failed; 2 the harness could not run, or the run is void; 3 the Job reached no verdict inside its deadline.

  Legion pod only

- `dispatch-session-settings.sh`

  Dispatch's live view shows a real Oh My Pi session's current model and thinking level and switches them (INFRA-195), run in an issue pod:
  Oh My Pi in `--mode rpc` with this checkout's Envoy plugin, a real listener, `nats-server`, Postgres and Dispatch, and one held-open Chromium page.
  Each value the header shows matches the session's own RPC answers, its `/effort` output and its session file:
  before any turn; within 20 s of a change at the terminal, by a message or by a fallback;
  after a pick from either picker, including `auto` kept across a model pick, the level a model pick leaves (compared with a twin session), a pick during a turn, a refusal, and a pick to a stopped session that ends in the no-answer line and is refused `ACCEPT_STALE` once it resumes.
  A forged switch, an Envoy message and an agent's bearer change nothing.
  Another session, a resumed session and a new session each keep their own values.
  A session on the released pi-envoy shows the restart notice.
  A switch is stored under the person who sent it

- `envoy-session-states.sh`

  a session is live, unresponsive or gone by its registration record's age alone (INFRA-392), run in a Legion pod against a listener and a NATS of its own and real sessions of both plugin hosts
  — Oh My Pi on this checkout's `@sjawhar/pi-envoy` and Claude Code on its `packages/claude-envoy`:
  a `SIGSTOP`ped session reads `unresponsive` with its own `last_seen`, is left out of the default list and answered the old `no live session` 404, is listed by `include=unresponsive`, and is read the same by a second listener and across a restart, `SIGCONT` returning it to `live`;
  two stalled sessions keep their role claim and their issue claim across a three-minute bus outage;
  a send to a stalled self-subscribed session is accepted `recipient_state: unresponsive` and a send to a stalled session that receives on a serving port is refused `404` naming that state, while a stored mention and message each reach the session once when it answers again, with nothing on `notifications.envoy.exceptions.*`;
  a role publish to that stalled holder is kept `202` with `kept_reason: holder_lapsed` naming it, and the registration that makes the holder live again hands it to the session once, which the check waits up to a minute for after the stored mention and message have reached the session, keeping no margin for the five-minute sweep to stand in for that handover;
  five lookups, a publish, a direct NATS publish and a reaper pass leave `envoy_roles` holder and `claimed_at` untouched, each lookup answers `holder_lapsed` with `claim_released: false`, the publish is kept `202` with `kept_reason: holder_lapsed`, and only a soft claim takes the role;
  another agent's `dispatch claim` and release are refused naming the state and since when, which `dispatch read --issue` prints with the takeable time;
  a `SIGKILL`ed session is `unresponsive` until a 90-second gone horizon and then `gone`, the latency measured and printed, its role claim released only then, while `/clear` and `new_session` leave the id each replaces `gone` at once and `claude --resume` gets its topics back;
  both hosts show their model the peer's state and `last_seen`;
  and a listener of the run's own raising `ENVOY_SESSION_MAX_AGE` to 2 h reaches both running listeners' `/healthz`, a session stalled seven minutes after that raise reading `unresponsive` where the 5 minutes of a bucket an older listener created would already have dropped its key, and the rollback reaching both the same way.
  Legion pod only

- `clean-session-stop-tmux.sh`

  the daemon's clean stop of a dead role's Envoy session, measured (INFRA-392), run in a Legion pod against a listener and a NATS built from this checkout, over a real `legion start` daemon under `runtime: tmux` with a private tmux server of its own:
  an architect on Oh My Pi and an implementer `worker_backends` puts on Claude Code each register, and the agent process of each — the `omp` under `legion worker-shim`, the `claude` under `legion claude-bridge` — `SIGKILL`ed in its pane, is read `gone` by `GET /v1/registry/<session>?include=unresponsive` within ten seconds, the latency measured and printed, with the daemon's own log line naming the session it stopped;
  while the control, a session of the run's own outside any shim, killed the same way, still reads `live` ten seconds later and reaches `gone` only past the 90-second horizon, so the ten seconds measure the clean stop and not the horizon.
  `legion start` requires tmux, and a worker image from dispatch://INFRA-3257 on carries Debian's at `/usr/bin/tmux`, which the proof uses as it stands.
  A pod on an older digest has no tmux and no root or package manager to install one, so there the proof builds one under `$TMPDIR` and puts it first on `PATH`, and its header says which sources it builds.
  `CLEAN_SESSION_STOP_HEARTBEAT_MS` (default 5000) is how often every session of the run heartbeats its registration: the heartbeat decides how often a kill lands just after a registration, which is the window a clean stop dated before the moment its probe judged refused a stop that was owed in (dispatch://INFRA-2064), so a small value makes a kill inside that window likely (3 of 4 runs at main with 500) and the defect's reproduction a command rather than an edit.
  Legion pod only

- `claude-backend-sandbox.sh`

  `worker_backends` under `runtime: kubernetes`, on a real cluster:
  the implementer's pod launches and its claim registers that pod's Claude Code transcript, under the `CLAUDE_CONFIG_DIR` the launch places on the pod's own disk, as its session, which its launcher keeps as a row of the session table;
  its command line, read in the implementer's own namespaces of the pod's one `roles` container, holds `claude-bridge --` and `--session-id <id>`, runs the pinned Claude Code its generation's start script installed on the pod's disk (the image carries the pin and no Claude Code), and reads its `mcp.json` from the launcher file of its own generation;
  Claude Code's own `Stop` hook reminds it when a turn of its ends with its phase still open;
  it completes that phase through the `legion` MCP tool's `handoff_complete` naming the Dispatch handoff record it wrote under that session beside its pushed commit;
  and, the pod deleted, its replacement installs its own generation's copy and runs `claude --resume <that id>` on the transcript its launcher restored from the table, its earlier bytes unchanged, and an earlier marker quoted back out of its context.
  Devbox only

- `verifiers-staging-token.sh`

  `dispatch` and the Envoy listener authenticate a projected service-account token the staging EKS cluster actually minted
  — the right audience is accepted, the other binary's audience and a missing bearer are refused, each shared token still works, half an OIDC pair refuses either boot, Dispatch starts and serves against an issuer that does not answer (`/healthz` `service_tokens` false, a JWT-shaped bearer `503 OIDC_ISSUER_UNAVAILABLE` until it discovers it in the background), the listener does the same (`/healthz` `oidc` false, `envoy_listener_oidc_issuer_discovered{issuer="cluster"} 0`, a JWT-shaped bearer 503 with `Retry-After: 1`, the shared token served), and a refused token leaves its failure class in the log and nowhere else

- `burstable-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, an issue pod Legion's own loader, `sandboxOptions` and Sandbox runtime build from a `legion.yaml` giving the issue pod `issue: {memory: 32Gi, memory_request: 8Gi}` is admitted, scheduled and recorded `Burstable`, its `roles` container carrying exactly that request and limit, while one from a file with no `resources` block stays `Guaranteed`;
  `legion config check` names the Burstable issue pod and refuses a request past its limit or that is no quantity, naming the key

- `controller-sweep-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, the project controller Legion's own loader, `sandboxOptions` and boot's Sandbox runtime factory launch from a `controller: daemon` `legion.yaml` over a real Postgres store keeps its Sandbox and volume through five orphan sweeps at grace 0 told claims read before its launch, because the store holds its claim unretired, and loses both to the first sweep once the claim is retired;
  the same launch and sweep on a driver whose sweep reads no claim (the sweep before the fix) deletes the launched controller's Sandbox

- `share-volumes-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, an issue pod Legion's own loader, `sandboxOptions` and Sandbox runtime build from a `legion.yaml` whose `runtime.kubernetes.pod` mounts an existing NFS share twice
  — through a PersistentVolumeClaim (read-only by default) and as an `nfs` export with `read_only: false` — reads the server's seed file through the claim, is refused a write there, and writes a file through the export that the server then holds;
  `legion config check` refuses a volume naming two sources, and `legion probe-boot` mounts both shares and refuses a missing claim, a missing export and a server that never answers, each naming the volume and its share, and an image digest the registry does not have, naming the image

- `shared-clone-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof
  at a branch's head alone, two issue pods Legion's own loader, `sandboxOptions` and Sandbox runtime
  build hold one clone of `tmux/tmux`, with no legacy repository directory or mount, narrow refs,
  no tags and a default-branch-only repository cache

- `dispatch-claimant-delivery.sh`

  Dispatch's outbox delivers a person's answer, comment or untargeted message on an issue a session has claimed to that session's own `notifications.agent.<session>`, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names and a NATS of the run's own:
  a person's answer to an ask another session opened reaches the asker and the claimant, a person's reply in a person's thread on the issue's spec and a person's untargeted message reach the claimant, while a message targeted at another session, another session's comment and a person's comment on an unclaimed issue reach no claimant.
  A person's comment mentioning a session skips that session's own copy only when the mention's send landed:
  a delivered mention of the claimant leaves its topic out, a failed one reaches it, and a failed mention of an ask's follower still reaches the follower.
  Run against a base binary (`DISPATCH_BIN`), it is the change's negative control

- `dispatch-served-addresses.sh`

  Dispatch serves a list of addresses and reads links at its former ones (INFRA-5491), driven through the real `envoy-dispatch` behind a TLS front door the Go test serves for the example hosts, signing in through `dev-oidc-issuer`, against a loopback PostgreSQL the caller names:
  a cookie write, the sign-in and a broker token's proof are each taken at a served address by the request's `Host` alone and refused at a former one, a proof naming a `DISPATCH_PROOF_ORIGINS` origin is taken beside them, a start the lists cannot be answered under is refused, and a server with no list answers as the base commit's build does;
  each `dispatch: request` line names its `Host`, and a sign-in's callback line names its person, address and user agent;
  a link at a served or a former address is a reference to the API, to `rebuild-refs` and to the `dispatch` command configured with either served address, and one at another address is none;
  behind a trusted proxy each caller is logged and limited by the client the proxy appended, never by an entry it wrote, a peer in no range keeps the rightmost entry, and a range that is no network or trusts every peer refuses the start.
  Run against a base binary (`DISPATCH_BIN`) or the base commit's command (`DISPATCH_CLI`), it is the change's negative control

- `hook-prompt-two-builds.sh`

  the daemon that keeps a hook prompt's row waiting while no live session holds its role ships before the listener that refuses to keep a role publish naming no source session, driven through `TestIdleReleaseAndWake/TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce` (a real daemon, a real listener binary, a `nats-server` container and a loopback PostgreSQL the caller names) from two trees — the tree of the commit `--base-commit` names, taken with `git archive` into the run's own work directory, which for this proof is `legion-v23.21.0`, the daemon release before that change, and this checkout — with the listener of either tree (`LEGION_E2E_REPO_ROOT`):
  the base tree's test passes with the base tree's listener, which is the negative control;
  with this checkout's listener the base tree's test fails on the line that says no message reached the released role's woken session, since that daemon ends each prompt's row at the listener's 404;
  and this checkout's test passes with this checkout's listener, each prompt reaching the woken session once.
  Run by hand from a full checkout with go, git, tar and docker.
  Each case reads its subtest's own result: PASS only with the subtest's `--- PASS` line and `go test` exiting 0, FAIL only with its `--- FAIL` line and a non-zero exit, and SKIP or UNKNOWN, which no case takes, for a skip or anything else; [`lib/hook-prompt-two-builds.test.ts`](lib/hook-prompt-two-builds.test.ts) (`bun test scripts/e2e/lib`) drives that reader over a stand-in `go`

- `verification-results.sh`

  a recorded check result says where its commit stands against the commits and branches its check compares with, and the head it is compared with moves with the pull-request events Dispatch takes off the bus, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub:
  a result is read back under its check;
  a push that moves the pull request's head, published as the normalized `pull_request` envelope, leaves the earlier result at none of the commits the check compares with, and no write of Dispatch's does it, while the result at the new head stands at that head;
  a closed issue takes a result for an `after_merge` check and still refuses a document write 409 `ISSUE_CLOSED`;
  a `default_branch` result stands at the branch for a commit the compare calls `behind` and at no basis for one it calls `diverged`;
  and a result whose issue resolves to a repository the installation lookup does not find is answered unknown, with the unreadable repository as the reason.
  Three more cases run the `dispatch` command as a process against that server.
  The command refuses a bare `-` given to any text flag its help lists but `dispatch artifact --path`, with exit 2 and a line that names the flag's `-file` twin.
  It keeps every other value of a text flag byte for byte.
  Run against a base binary (`DISPATCH_BIN`) or against the command of another tree (`VERIFICATION_RESULTS_E2E_DISPATCH_CLI`), it is the change's negative control

- `child-adoption.sh`

  a labelled root still queued in admission, which a person then makes a child of a live tree, joins that tree and runs there, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own:
  Dispatch's re-parent event takes it out of `admission.waiting` and into the tree, where it plans with its own architect, which its first phase start starts, on the slot the tree's root gives back while a child of it is open (dispatch://INFRA-3320 R9, R11);
  `release_children` adopts one the daemon saw no re-parent of before it answers, from todo, from backlog (writing todo, whose event runs it) and from the state INFRA-214 reached (backlog, label off, todo), each then waiting for a slot of its own, and the old linger's close stops none of it;
  a todo root under an unreleased child of the live tree is recorded but waits in no line, even with a slot free and a root of its own parked between it and the tree, until its release, and its own todo child waits with it, is refused 409 `CHILD_IN_OTHER_TREE` naming it and the held root when released alone, and joins the tree with it;
  such a root takes the free slot once a person moves an ancestor out from under the tree, unrecorded or recorded;
  a root that ran as a tree of its own is never held so, and takes the free slot;
  and a child recorded in another live tree is refused 409 `CHILD_IN_OTHER_TREE` naming it and that tree, with nothing changed or written

- `sub-architect.sh`

  every child that starts runs under an architect of its own (dispatch://INFRA-3915), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with each claim the proof needs played over the daemon's own HTTP routes and worker stream:
  a child's first phase start starts its own architect beside its planner, whether the root's architect released it, a person moved it to todo under the live tree, or a person closed the issue its `blocked_by` link named;
  at its ready, that architect is told its own issue and every issue under it in a `catch-up` on its own topic and no other, which the daemon logs as it publishes it;
  it files and releases a child of its own with its own grant, and that grandchild's `child-status` reaches it rather than the root's architect;
  its `rerun_child` of its sibling and of the root is refused 403 `ISSUE_NOT_OWNED` with nothing written, and its own `backlog` in Dispatch is set back on its sibling and on the root and stands on its own child;
  when its claim fails because its launches ran out, the root's architect is told in a `worker-died` and hears the child's next notice too, and the child's next phase start relaunches the claim in the same session with fresh budgets;
  and a child's architect is suspended with the child when the root's architect writes `backlog` on it, and the child's rerun resumes that session

- `conflict-no-takeover.sh`

  a head that starts conflicting with its base keeps the issue in its phase and takes no role's turn over (dispatch://INFRA-4374), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the push onto the base, the implementer's push and its synchronize as GitHub envelopes and each role's registration, turns and completions over the daemon's own HTTP routes and worker stream:
  the daemon's first conflicting read is logged and sends nothing to any role or its connection while the tester's turn runs;
  the second read, a minute on, finds a check the base requires not passed on the head, so the issue stays in `testing` while the implementer is asked on its own role topic to merge the base forward, the tester is told on its own to hold, the architect is told once in a `checks-red` notice naming `testing`, and nothing at all is sent to the tester's connection;
  once the merge lands the tester is told so, its completion at the head the merge replaced is refused `409 HANDOFF_HEAD_MERGED_FORWARD` with nothing recorded, and its completion at the new head is taken;
  and a second issue whose required check passed on its conflicting head gets nothing from its second read

- `conflict-merger.sh`

  a pull request that conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the push onto the base, the merger's push and its synchronize, CI's settlement and the merge as GitHub envelopes and each role's registration, turns, sign-off and completions over the daemon's own HTTP routes and worker stream:
  in `accepting` the daemon's two reads a minute apart record the conflict and send nothing to any role, the architect's `checks-red` notice included;
  the sign-off and `retro` ask nothing either, and the move into `merging` starts the merger and asks it on its own role topic to merge the base forward, while the implementer's topic takes no merge-forward message and the architect is told once in a `checks-red` notice naming `merging` and the merger;
  once the merger's merge lands it is told to merge only once the reviewer's approval of the new head is on the pull request, and the reviewer is asked to read the merge with `git show --remerge-diff`;
  a required check that settles red on the new head is told to the merger and the architect, not the implementer;
  GitHub's merge closes the issue, every move the daemon logged for it went from `accepting` to `retro`, `merging` and `done`, no read of the state ever showed it in `implementing`, nor did the daemon write `in_progress`;
  and the merger's launch names the role prompt parts the daemon composed for a merger, not the driver's own prompt, whose headings are printed beside the messages the daemon sent it

- `provider-error-retry.sh`

  a turn that ends in a provider error keeps its task, and the operator restarts the claims such turns leave (dispatch://INFRA-956 R2 and R3), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with three real `omp --mode rpc` panes under the real `legion worker-shim`, each carrying this checkout's two plugins and answered by a model stand-in of the driver's own:
  a 529 keeps the task on the claim and the daemon sends it to the same session again after 30 s, 60 s and 120 s;
  the sixth such turn in a row tells the project's controller once and holds nothing (the daemon tells the issue's architect too, and this script reads the controller's copy alone);
  an OpenAI `finish_reason: content_filter` with no fallback model left carries no HTTP status at all, so the task goes again after 30 s, holding the issue for nobody;
  an HTTP 400, a client error that is none of 401, 403, 408 and 429, fails the claim and holds its issue for its architect;
  and `legion claims stop`, `legion claims retry --fresh-session` and `legion claims list`, the built binary against that daemon, drive and read the claims the first and the fourth leave.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and `jj` 0.38 or later; no cluster and no tmux, so a Legion pod and a devbox both run it

- `claim-compaction.sh`

  the compaction and the fresh session an operator and a project's controller have over a claim whose provider keeps refusing its session (dispatch://INFRA-956 R3), each driven through both of its doors, over the whole daemon `legion start` boots, a PostgreSQL the caller names and a `nats-server` of the run's own, with four real `omp --mode rpc` panes under the real `legion worker-shim`, each on the overlays a deployment renders — the claim's one model and a small `compaction.keepRecentTokens`:
  a compacted worker keeps its session, that session holds a compaction entry of method `handoff` with a text document, since the daemon asks Oh My Pi for a handoff and never for a `compact` (dispatch://INFRA-5798), and the task it owes goes once and only after the compaction, while a root architect that owes nothing is sent nothing;
  a compaction whose endpoint holds the handoff past `worker_rpc_timeout_seconds` and past 30 s still returns its real answer, and a `fresh_session` asked for while it runs is refused;
  a refused handoff and an already compacted session are reported to the caller, with the owed task sent again all the same;
  a compaction that ran puts the run of provider-error turns back to zero, so six more such turns tell the project's controller a second time;
  a suspended, a stopped, a failed and a Claude Code worker, a worker in a turn and role `controller` are each refused in their own words through both doors;
  a fresh session starts the phase worker on its issue's current phase task and the root architect on its catch-up;
  and a fresh session starts a worker whose pane's process group was killed out from under a daemon that took no report of that death, the planner through the operator's command and the root architect through the controller's door, where the same request against the same pane while its process is alive and in a turn is refused.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and `jj` 0.38 or later; no cluster, no Claude Code and no tmux, so a Legion pod and a devbox both run it

- `busy-relaunch-delivery.sh`

  a worker in a turn is sent its task once and again only after that turn, the turn that serves a task settles it, and a relaunched process reads what the relaunch ended in the first prompt it is sent (dispatch://INFRA-3276 R4 and R3), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with five real `omp --mode rpc` panes under the real `legion worker-shim`, each carrying this checkout's two plugins and answered by a model stand-in of the driver's own, one of them recalling from a Hindsight stand-in whose held recall is the measured wait between Oh My Pi's acknowledgement of a prompt and that prompt's turn:
  a task whose prompt waits on that recall past the daemon's five-second wait for its turn is answered busy at most once, its late turn confirms it and that turn's result retires it, no prompt result is dropped as stale and nothing is sent after it;
  a task queued while a turn of Oh My Pi's own runs, the one an `async` bash job's result starts, is sent only after that turn;
  a newer task `legion claims deliver` queues during a late turn is taken and sent after it, and a worker in no turn is sent its task at once;
  and a phase worker and a root architect that die with a `task` subagent running, the architect a second time holding a task in its turn, and a worker that dies in its task's turn with an `async` bash job running are each sent a first prompt that names that work and the death, the root architect's catch-up opens with the same sentence, and each claim row's `ended_work` records it.
  `--base-commit <rev>` makes the same run over a `git archive` of that commit, which is the negative control: five of the steps fail there, each at the assertion it names.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and `jj` 0.38 or later; no cluster, no Claude Code and no tmux, so a Legion pod and a devbox both run it

- `refusal-fallback-omp.sh`

  a Legion worker a provider refused stays off that model for the plugin's cooldown and returns when it ends, measured on four real panes of the pinned Oh My Pi:
  two panes get content-filter refusals, before and after streamed text, and two get HTTP 429 with `retry-after: 60`, one retried by the transport and one with `x-should-retry: false`;
  each pane's first request goes to the refused model and the next to the chain's next one;
  the arming the pane recorded carries the cause and the due time that fallback calls for;
  no request at all reaches the refused model between the fifth minute and the cooldown's end at the tenth, which is the window a restore of Oh My Pi's own would show in;
  the first request after the cooldown goes to that model again;
  the retried 429 ends as a timeout after ten minutes, and its return waits on the host's five-minute suppression;
  the final 429 returns after its sixty-second suppression, with requests ten seconds apart so an early return is observable.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `go` for its NATS server, `bun` with the checkout's dependencies and twenty-one minutes of driving time; no cluster, no PostgreSQL and no tmux, so a Legion pod and a devbox both run it.

- `handoff-records.sh`

  a phase's handoff is a record on its Dispatch issue (sjawhar/legion#2354), driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, through the real `dispatch` CLI and `POST /legion/v1/handoff/complete`:
  a 40 KB body reads back byte for byte and two writes are versions 1 and 2, a body one byte over the cap refused 413 `CAP_EXCEEDED` by Dispatch, which owns every bound, both through the CLI and sent raw;
  a record another session wrote is refused `HANDOFF_SESSION_MISMATCH` and the planner's own moves the issue on;
  a record the daemon's own session wrote, as the issues carry from before handoffs moved to Dispatch, is refused the tester, which rewrites it, and the reviewer's task names the rewrite;
  a round-1 record named in round 2 is refused `HANDOFF_NOT_NEW`;
  the completion the real `findHandoffReport` would send carries as its commit the head the phase's newest record names under `head`, for the tester, the planner and the reviewer alike, and no commit at all where that record names none;
  with Dispatch stopped the write fails and the completion is refused `DISPATCH_READ_FAILED`, and once it is back both land and the issue's handoff list holds the record.
  No GitHub, no cluster

- `approved-version-news.sh`

  one approval request covers a root's spec and its Verification document, and an approved new version reaches the worker holding each affected issue's phase, naming what changed, without the daemon moving an issue or stopping a turn (dispatch://INFRA-175's check `c-live`).
  Part one is a driver with no agent, against the real Dispatch server this checkout builds, its events on a `nats-server` of the run's own, and the whole daemon `legion start` boots, over a PostgreSQL the caller names:
  the news of an approved spec version waits behind a reviewer's open turn, then names the changed section and both versions, and the issue stays in reviewing until the reviewer's `request_backward_move`;
  one request names both documents, `register_gate` takes `criteria` beside `spec` under `root-issues`, one approval opens both rows, and a new Verification version closes one;
  a checks-only version reaches the architect holding an accepting root, an implementing root's implementer, the reviewer a tester's pass starts, the merger a closed gate held back, and, in a tree with children, the root's holder alone;
  an answered decision block, a merged root and a daemon under `gates.design: off` send nothing, each in a window a delivery of the same run arrives in.
  Part two is real Oh My Pi sessions on this checkout's role prompts and on the base commit's, three runs of each of three steps in each arm it runs in, `a4` and `answers` in the head arm alone since each one's base arm passed every run of the measurement that retired it, so `off` is the one step whose control can bite at its base:
  an architect that writes a new version tells the holders with its own Envoy message, a child's own architect once its parent's review approved the version, and a reviewer told of an approved version moves its issue back when its review is stale and comments when it is current.
  The steps, their arms and the count of runs are the driver's step table's, which the driver prints as its plan and the script reads.
  `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` and `APPROVED_VERSION_NEWS_RUNS` narrow part two to one step, one arm and a count of runs, so one command measures one arm.
  Such a run is a measurement, and its last line reads `MEASURED`, never `PASS`.
  A run of both parts is the default, and `--part one` runs part one alone.
  `--control` runs part one against the daemon and the Dispatch of the base commit, the parent of the first commit in `HEAD`'s history that adds a news mark, taken with `git archive`.
  `--base-commit <rev>` does the same against another commit.
  That run must fail at A2's first one-approval check, in that check's own words.
  A model for part two and a loopback PostgreSQL; no GitHub, no cluster

- `dispatch-broker.sh`

  every Dispatch client a Legion deployment runs writes with a token the secrets broker issued (dispatch://INFRA-4425's K2, K3 and K4), and a tool's reads go through `dispatch proxy` with one trade for each renewal of the role's token (dispatch://INFRA-4799's C2), driven against the broker's own test rig on a PostgreSQL the caller names, the real Dispatch server this checkout builds on a database of its own behind a recording proxy, and the real clients — the daemon's own Dispatch client, the `dispatch` command, and one process holding the client that command builds and the client the pi-envoy plugin builds:
  the daemon's client writes on an issue of its project and on an issue of another, an issue message on each and on the other a status and its step, rating, plan and role holder records, each accepted under `DPoP`;
  a write of it whose proof names an origin outside `DISPATCH_PROOF_ORIGINS` is refused 401 `BROKER_TOKEN_PROOF_INVALID`;
  `dispatch whoami`, in a role's environment read from the launch golden `pod-with-dispatch-broker.json`, acts for the role's person and names the project its token names, and without the setting both messages carry `Bearer` and whoami runs under the shared token;
  with a role's token of its project every kind of write a role makes, through the command and through the plugin's client, three writes of the command on another project's issue, and with the daemon's token every method of the daemon's client, is answered 2xx, while with a token of another project each write on the first project's objects is accepted too, but for the daemon script's step record, its rating and its plan, refused 403 `STEP_WRITER`, and its role holders, refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token's session is no daemon's, and an upload into another session's conversation is refused 403 `SESSION_SCOPE`;
  with `LEGION_E2E_TOKEN_RENEWAL=1`, in place of those, the three long-lived clients write over three lifetimes of a 420 s token with no restart, and once their pod's token is one the broker refuses for good they stop with the broker's refusal and send Dispatch nothing, which takes about fifteen minutes;
  and with `LEGION_E2E_PROXY=1`, alone, in place of all of those and of the `LEGION_E2E_TOKEN_RENEWAL=1` run, `TestTheProxyServesAToolRunWithOneTradeForEachRenewal` runs `dispatch proxy` in a role's environment with a Python standard-library client over its unix socket for 480 s, longer than two renewal periods, 420 s, of a 420 s token: a file's version reads back with the bytes uploaded, one comment POST sent twice under one `Idempotency-Key` is answered 201 both times and replayed the second, the client makes at least 2,000 requests and each read is answered 200, and the trades, counted as distinct tokens at the recording proxy, are exactly 3, the second and the third each traded at the half life of the one before, at most 1 + T / (L - 300) and the count the proxy's exit line names, while the same proxy without `DISPATCH_TOKEN_BROKER` exits 2 and runs no command, which takes about nine minutes past the rig's start.
  Each test writes its tables to `TMPDIR` and logs their path.
  The Envoy listener and GitHub are stand-ins that know no session and no installation; no cluster

- `step-records.sh`

  each phase of an issue leaves a step record on its Dispatch issue, and a person reads the records back with the real `dispatch steps` command, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with one issue that walks planning to done with one failed review:
  with the Dispatch process stopped once the issue is in reviewing for the second time, the review, the acceptance, the retro and the merge walk it to done, `dispatch steps` fails naming the unreachable server, and once Dispatch is back the records of those steps reach it, each ended;
  `dispatch steps --issue <KEY>`, run as a person with their personal token, prints `<KEY>: 10 steps in 1 tasks`, the line `task default needs …` of the default plan, which the check passes over, and the ten runs, each ended with its result and an agent, each of kind `step` with its model, and reports the failed review missing once its record is deleted from Dispatch's database;
  a step write that names another session is refused `403 STEP_WRITER`, and the same body as the daemon's own session is taken.
  No GitHub, no cluster

- `step-records-read.sh`

  the read, after the merge, of the step records of one issue a deployed Legion ran to done, judged by its plan: `dispatch steps --issue <ISSUE>` and `dispatch plans --project <PROJECT>`, each run once in the operator's own shell with the operator's own credential.
  It passes only when each step of the issue's plan, from 1 to its last, has a record in the role the plan names, the retro and the merge each have a record, every record has ended, every record of kind `step` or `retro` names an agent and every record of kind `step` a model;
  a read that lists no record, or that fails, or a plan read that gives no plan of the issue, is `UNKNOWN` and never a pass.
  A deployed Dispatch and the operator's credential; it starts nothing

- `plan-ratings.sh`

  each retro of an issue rates the plan the issue ran, and a person lists the finished issues of a project with the real `dispatch plans` command, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with four issues of one project:
  three walk planning to done, the first with one failed review, and their retros rate the plan 3, 4 and 5;
  `dispatch plans --project <PROJECT>`, run as a person with their personal token, prints the three, newest close first, each with the default plan, its one rating with its reason, its time and `failed steps` 1, 0 and 0, and reports the first issue's `failed steps 0` once the failed review's record is deleted from Dispatch's database;
  [`plan-ratings-read.sh`](#plan-ratings-readsh), which runs that command itself against the same Dispatch, passes on the first issue and fails on the fourth, which is not finished;
  the fourth issue's retro, completed with no rating from a claim at the contract that added the rating, is refused `400 PLAN_RATING_REQUIRED`, and the same completion with a rating is taken.
  No GitHub, no cluster

- `plan-ratings-read.sh`

  the read, after the merge, of the plan and the ratings of one issue a deployed Legion ran to done: `dispatch plans --project <PROJECT>` run once in the operator's own shell with the operator's own credential, and the line of `<ISSUE>` judged.
  It passes only when the issue is listed with a plan and at least one rating, each with a reason, and prints the issue's time as `unknown` where Dispatch knows none;
  a read that lists no finished issue, or that fails, is `UNKNOWN` and never a pass.
  A deployed Dispatch and the operator's credential; it starts nothing

- `step-models-check.sh`

  the check `c-real`: the step records of each issue, read with `dispatch steps`, against their agents' transcripts and the daemon's read lines.
  For each harness it takes one step its agent ended, with both reads more than 2 s from any response.
  The end read leaves out the response of the step's completion call, which the count includes.
  That step's set model must be the settings', and its counts known, at least 1, and the transcript's between the reads.
  No record may name a model its transcript does not hold.
  `live-at-both-reads` holds a step that another fact ended to the same four things, as a second verdict.
  A deployed Dispatch, the operator's credential, the daemon's JSON log and each agent's transcript, and it starts nothing

- `review-range.sh`

  a later review round is told the commit the review before it read, driven against the real Dispatch server this checkout builds and the whole daemon booted with `dispatch_url` at it, as `handoff-records.sh` drives them, with the review App's review, the implementer's push and GitHub's synchronize as GitHub envelopes:
  the reviewer's task of a first round ends with ` Last reviewed commit: none.` and its ` Review entry: <n>.`;
  after the reviewer requests changes at head X, the implementer pushes a new head and the tester passes, the reviewer's task of the second round holds ` Last reviewed commit: X.`;
  with that commit cleared from the reviewer's phases row between the rounds, the second round's task names `none`;
  and a first round's `REQUEST_CHANGES` from another review-App session is set aside, leaving the issue in reviewing and no commit recorded.
  No GitHub, no cluster

- `envoy-session-delivery.sh`

  every Envoy event reaches a real Oh My Pi session and a real Claude Code session under `legion claude-bridge` exactly once
  — agent sends and Dispatch messages, comments on a followed Dispatch issue (in their publish order), role publishes through the listener, core role publishes through the role lane, and a publish to the team topic both sessions follow
  — also when it was published while the session was killed and resumed, its NATS connection was cut, either of two listeners was killed, or Dispatch was SIGKILLed right after its writes, all built from the checkout and run in an issue pod;
  and a message stored on a session's own agent subject before that session first registers reaches it once;
  with `--build-from` an earlier revision's listener and plugins show the losses under a session restart.
  Manual, never CI.

  `--serve` runs the same stack and leaves it up instead of driving the windows, which is how a check that drives a browser gets a live stack to open.
  It builds Dispatch's web app from the checkout and serves that build, gives both sessions a Dispatch-enabled `envoy.json` naming the run's own Dispatch and its agent token (a person's Send from the page becomes that person's own turn only after the session's plugin asks Dispatch to accept the delivery attempt), and prints the Dispatch URL, the Agents page, both session ids, the Claude Code session's `CLAUDE_CONFIG_DIR` and transcript, and the evidence directory, then holds until it is stopped.
  Dispatch runs with `DISPATCH_IDENTITY=header:X-Dispatch-User` and `DISPATCH_IDENTITY_HEADER_TRUSTED=1`, so the header alone signs a browser in:
  every request it makes must carry `X-Dispatch-User: live-delivery`, which Playwright sends as `extraHTTPHeaders`.
  `--log-model-requests`, which only `--serve` takes, puts a logging proxy in front of the model gateway `ANTHROPIC_BASE_URL` names and gives both sessions that proxy, so what a turn asks the model is evidence:
  one JSON line per request in `logs/model-requests.jsonl` under the evidence directory, holding the request's header names, its model and its thinking configuration, and never a header value or a message.

  The browser those checks drive is Playwright's own, kept on the issue's own volume rather than on the container's disk, which is small enough that filling it evicts the pod.
  From `packages/dispatch`, once per pod:

  ```sh
  PLAYWRIGHT_BROWSERS_PATH="$TMPDIR/ms-playwright" bunx playwright install chromium
  ```

  That installs Chrome Headless Shell 156.0.8078.4 under that directory, and a run that exports the same `PLAYWRIGHT_BROWSERS_PATH` launches it with no `executablePath` of its own.
  No script CI runs downloads it

## stage1-skeleton.sh

```sh
bash scripts/e2e/stage1-skeleton.sh     # → "stage 1 e2e: PASS", exit 0
```

Needs:

- `go`

- `docker`

- `jq`

- `curl`

- `python3`

- `tmux`

It builds the binary from the checkout (`packages/daemon/cmd/legion`), so it proves the tree you are standing in.
When the first tmux on `PATH` is a script or mise itself, as on a devbox, the run's `PATH`, and so the daemon's, starts with the real binary that `mise which tmux` names in `packages/daemon`, the daemon's working directory ([`real_bin_path`](#librigsh) says why).
Such a devbox needs tmux pinned in mise.
CI's tmux is the runner's apt binary, which the run leaves alone.

The daemon supervises its agents under tmux, and it refuses to start without what a launch needs
— tmux on `PATH`, an `operator_token_file`, and an OMP to run
— and before anything else its plugin gate holds the Oh My Pi plugin a pane would load to this daemon's contract (`packages/daemon/internal/daemon/bootgate.go`).
The run supplies all of it: its `legion.yaml` names a 0600 operator token file in the work directory;
`LEGION_OMP_PATH` points at a stub there that answers the gate's load probe (`omp models --extension <probe> --json`) as a pane loading both plugins does
— `LEGION_PLUGIN_LOADED=yes` and, beside it, `LEGION_PLUGIN_LOADED_FROM=file://…/dist/legion.js` inside the `@sjawhar/pi-legion` package the gate read and `LEGION_PLUGIN_ENVOY_INTERFACE=1`, then `LEGION_ENVOY_INTERFACE=1` (one number on both lines, whatever the plugins' own version:
the gate compares the two with each other, never with a constant) and `LEGION_ENVOY_LOADED_FROM=file://…/dist/envoy.js` inside an `@sjawhar/pi-envoy` package;
`LEGION_PROMPT_AGENTS=resolved` and `LEGION_PROMPT_SKILLS=resolved` when the gate asks for the task agents and skills the role prompts name;
and `LEGION_AGENT_MODELS=resolved` when it asks whether those agents' models resolve
— and exits 1 on anything else, because this proof launches no agent;
and the daemon runs with `HOME=<work>/home` and no `OMP_PROFILE`/`PI_PROFILE`, where `<work>/home/.omp/plugins/node_modules/@sjawhar/pi-legion/package.json` is the checkout's `name` and `version` with the `legion` block a pack writes, since the checkout's own manifest declares no contract: its `daemonApiVersion` is the number `scripts/daemon-contract.sh` prints for the working tree, so it declares the contract this checkout's daemon requires, and `@sjawhar/pi-envoy/package.json` beside it owns the file the stub says the Envoy plugin loaded from.
The real gate against a real Oh My Pi is proven where a proof installs the plugins (`lib/install-plugin-profile.sh`); this one proves the skeleton.

Each item below names an input and its default, then what it means.

- `LEGION_E2E_PG_DSN` — unset

  the Postgres to run against.
  Unset, the script starts its own PostgreSQL 18 container (`legion-e2e-pg-<pid>`) on an ephemeral loopback port and removes it on the way out — the devbox path.
  Set, it starts no container: that is how CI hands it the job's service.
  Either way the run reads the DSN's host, port, user, password and database once, with Python's `urllib.parse`, and writes the DSNs of its first two steps from them;
  the server must check passwords, as CI's service and the container do, because the first step's wrong password must be refused.

Everything the run takes is its own, so two runs on one box
— a CI job and a devbox session, or two sessions — neither collide nor report each other as a leftover:

- a `mktemp -d` work directory (`$TMPDIR/legion-e2e.XXXXXXXX`, under `/tmp` where `TMPDIR` is unset)
  — the built binary, the three `legion.yaml`s (the daemon's, the wrong password's and the proxied daemon's), the operator token file and the OMP stub, the daemons' `home` with the plugin manifest, the two state documents, the refusal log, and in `logs/` each daemon's, keeper's and the proxy's log.
  Removed when the run passes; **kept when it fails**, and its path printed, because those documents are the evidence.

- `XDG_STATE_HOME=<work>/xdg` — so the legions registry the run writes is its own, never the box's `~/.local/state/legion/legions.json`.

- a per-run project key (`E2E` and the sum of the pid and the epoch, modulo 1,000,000), and that key with `R` after it for the daemon behind the proxy, each a Dispatch project key of at most ten characters, which is the one shape the loader takes
  — boots are counted per project, so a fresh key is what makes `boots == 1` true on a store that has served other runs, and the proxied daemon's boot is not counted in it.

- a daemon port the kernel chose, held for the whole run by a keeper ([`lib/rig.sh`](#librigsh)'s `keep_port`, [`lib/held-port.py`](#libheld-portpy)):
  `legion.yaml` names it, and each start serves on a copy of the keeper's socket (`LEGION_LISTEN_FD`, `start_kept`), so the restart serves the same port and nothing else can take it in between;
  the proxied daemon has a port and a keeper of its own, and the proxy a port the kernel chose;
  and on the devbox path the container `legion-e2e-pg-<pid>`.

After each of the main daemon's two healthy starts, the first and the restart, the run checks that the socket the daemon serves on is held by the daemon's and the keeper's processes alone (`held_only_by`:
the socket's inode from the `LISTEN` row of `127.0.0.1:PORT` in `/proc/net/tcp`, its holders from `/proc/*/fd`):
a copy that leaked into the daemon's tmux server, a pane or a `legion` CLI call would keep the port listening after the daemon stops.

After each healthy start the run also reads `GET /readyz` and requires 200, the daemon's own account of having reached serving (the `servingLatch` the boot sets once its runtime is built, its launcher acceptor installed and the goroutine that serves this API begun), over a route that carries no token and reads no database.
It polls that read for 5 seconds, because the daemon sets the latch on a goroutine of its own that starts when the serving goroutine does, so `/healthz` can be answered in the instant before it runs;
a daemon that answers `/healthz` and never latches fails the run all the same.
It is read at the first boot and again after the restart, never at one of them alone:
the latch is one-way and the booting process's own, so every start begins unlatched, and `/healthz` is answered whether or not the latch was set — a daemon that answers `/healthz` while it never latches is the state this read catches, at either boot.

After the first boot, the run also reads `legion state`'s `P0:` line and requires it to carry `P0 bound 3 in force, 3 in legion.yaml; none set while the daemon runs`: `admission_p0_bound: 3` from its `legion.yaml` as the bound in force and in `legion.yaml`, with none set while the daemon runs.
It then runs `legion project set-p0-bound --bound 0 --reason …` and requires exit 1 with the daemon's 400 named on stderr, and reads `400` `INVALID_P0_BOUND` off the same operator route.
Stage 1's daemon has no `dispatch_url`, so it runs no workflow and refuses every valid live change `P0_BOUND_UNAVAILABLE`, and an invalid bound `INVALID_P0_BOUND` first;
this step proves the configured bound and the floor of 1 on the real binary, so it reads neither the counts the `P0:` line gives before the bound nor the words of the refusal.

After any exit — pass, failure, or an interrupt
— the `EXIT` trap removes the container and signals the daemon, the proxy and the keepers;
`docker ps -a --filter name=legion-e2e-pg` comes back empty and nothing is left holding the run's ports.
A failed run prints each log of `<work>/logs` that holds anything: the two daemons' (`daemon.log`, `retry_daemon.log`), the proxy's and the keepers'.

### How it fails

Every step is fatal and names its reason:
a keeper that never held a port, a wrong password the daemon does not refuse, a refusal that does not name its host or that prints the password, a proxy that exits or holds no port, a first tmux that is a script or mise itself while `mise which tmux` names no tmux (`real_bin_path` refuses), a daemon that exits before it answers `/healthz` (the run stops at once and names the daemon's exit status; a daemon behind the proxy that exits at the first reset, as one that opens its store once does, stops it there), a `/healthz` that never answers (each poll times out after 2 s:
the kept port queues a request no daemon accepts), a `/readyz` that answers anything but 200 at either boot or behind the proxy (the failure names the status it got and the body with it, which says whether the daemon called itself starting or stopping), a daemon behind the proxy whose log does not hold exactly its two waits to open the store, attempt `1/10` with `retryIn` `1s` and `2/10` with `2s`, a socket held by any process but the daemon and its keeper, a state document that is not boot 1 with cap 4 and no issues, a `P0:` line that does not report 3 in force and in `legion.yaml` with none set while the daemon runs, a `legion project set-p0-bound --bound 0` that does not exit 1 with the daemon's 400 named on stderr, an operator route that does not answer the same set `400` `INVALID_P0_BOUND`, a registry without exactly one entry for this run, a `firstBootAt` that moved across the restart, a daemon that ignored a stop (SIGKILLed on the way out) or exited non-zero on one.
`stop_daemon` reads and judges the exit status, because `daemon.Run` returns 0 on a cancelled context — a non-zero status there is a defect, not a stop.

Two notes on what the script had to learn about its own surface:

- Postgres readiness is probed **over TCP** (`pg_isready -h 127.0.0.1`).
  The container entrypoint's bootstrap phase answers on the unix socket while nothing listens on 5432 yet, and a daemon that connects in that window is reset by the peer.

- The "never the password" assertion is written `grep -q … && exit 1`, not `! grep -q …`:
  `set -e` ignores a negated pipeline (shellcheck SC2251), so the negated form could never fail the run.

### In CI

On every pull request whose diff selects them, the `typecheck` job of `.github/workflows/ci.yaml` runs `go vet -tags e2e ./...` (which also compiles the e2e-tagged Stage 4a harness) in `packages/daemon`, and its `daemon-go` job installs `tmux` — the tmux runtime's tests drive a real tmux server and skip without one, and the daemon refuses to start without it
— and the pinned `jj` (through mise, as the pi-legion job does)
— the workspace tests drive a real jj, and the daemon resolves jj at boot and refuses to start without it
— then runs `go test ./...` against its Postgres service (`LEGION_TEST_PG_DSN`, and `BROKER_TEST_DATABASE_URL` for the real broker that `internal/cipher`'s contract tests drive, which fail there rather than skip without it), then this script with `LEGION_E2E_PG_DSN` pointing at the same service, so the script runs no docker of its own there.
`daemon-go` is the Go daemon's own job: that suite left the `test` job in dispatch://INFRA-1413, where one filter had to cover both it and the shell-script harnesses.

## claude-backend-sandbox.sh

```sh
LEGION_E2E_RUNTIME_CONTEXT=<restricted context> \
LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<digest of the branch's image> \
LEGION_E2E_STORAGE_CLASS=gp2 \
LEGION_E2E_POD_SERVICE_ACCOUNT=<ServiceAccount the pods run as> \
LEGION_E2E_CLAUDE_KEY_FILE=<file holding an Anthropic API key> \
LEGION_E2E_CLAUDE_MODEL=<model id> \
[LEGION_E2E_MODEL_BASE_URL=<gateway base URL>] \
LEGION_E2E_POD_REACHABILITY=aws-private-ip \
LEGION_E2E_MODEL_ROUTE=gateway \
LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic \
LEGION_E2E_MODEL_GATEWAY_AUDIENCE=<gateway audience> \
LEGION_E2E_DAEMON_PORT=<port> LEGION_E2E_WORKER_STREAM_PORT=<port> \
LEGION_E2E_DISPATCH_PORT=<port> LEGION_E2E_ENVOY_PORT=<port> LEGION_E2E_NATS_PORT=<port> \
LEGION_E2E_SESSION_DB_PORT=<port> \
LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/claude-backend-sandbox.sh     # → "claude backend sandbox e2e: PASS", exit 0

# A cluster whose pods cannot reach the devbox at all (GKE's shape), with no Hawk gateway; the six
# ports are free ports on the devbox, and the runtime kubeconfig is built as below. The two
# optional lines put both lanes on an Anthropic-compatible model gateway whose gateway key the key
# file holds, the second for a gateway the pods reach at a cluster address the devbox cannot:
LEGION_E2E_OPERATOR_CONTEXT=<operator context> \
LEGION_E2E_RUNTIME_KUBECONFIG=<file> \
LEGION_E2E_RUNTIME_CONTEXT=<restricted context> \
LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<digest of the branch's image> \
LEGION_E2E_STORAGE_CLASS=standard-rwo \
LEGION_E2E_POD_SERVICE_ACCOUNT=<ServiceAccount the pods run as> \
LEGION_E2E_CLAUDE_KEY_FILE=<file holding an Anthropic API key, or the gateway key> \
LEGION_E2E_CLAUDE_MODEL=<model id> \
LEGION_E2E_POD_REACHABILITY=bridge \
LEGION_E2E_MODEL_ROUTE=key-file \
[LEGION_E2E_MODEL_BASE_URL=<gateway base URL as the pods reach it>] \
[LEGION_E2E_MODEL_PREFLIGHT_BASE_URL=<the same gateway as the devbox reaches it>] \
LEGION_E2E_DAEMON_PORT=<port> LEGION_E2E_WORKER_STREAM_PORT=<port> \
LEGION_E2E_DISPATCH_PORT=<port> LEGION_E2E_ENVOY_PORT=<port> LEGION_E2E_NATS_PORT=<port> \
LEGION_E2E_SESSION_DB_PORT=<port> \
LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/claude-backend-sandbox.sh     # the same, through the bridge; needs docker
```

**Devbox only; CI does not run this script.**
It proves `worker_backends` under the Kubernetes runtime:
a Claude Code implementer on the cluster of [`stage4a-sandbox-runtime.sh`](#stage4a-sandbox-runtimesh).
A real Go daemon on the devbox, whose `legion.yaml` carries `worker_backends: {implementer: claude}` and `runtime: kubernetes`, drives one scratch Dispatch issue;
a real Oh My Pi architect and planner take it to implementing in the issue's pod, and the implementer then runs in that pod's one `roles` container, in namespaces of its own (`legion launcher role-init`), as `legion claude-bridge -- claude -p
…` — the Claude Code its pod's start script installed at launch from the image's pin (the image carries the pin, `/opt/legion/claude-code`, and no Claude Code), the image's `@sjawhar/claude-envoy` as its MCP server and Legion plugin, its `mcp.json` written by the launcher into the generation's private directory, and its `CLAUDE_CONFIG_DIR` at `/legion/scratch/state/implementer/claude`, the role's own state home on the pod's own disk, which dies with the pod (`docs/kubernetes.md`, "The disk dies with its pod").
Every pod of the run keeps its sessions in a scratch session database of the run's own (`session_store: postgres`):
the architect's and planner's Oh My Pi sessions are only there, and the implementer's launcher saves its transcript there as a row keyed by the file's absolute path and restores it from there in a replacement pod (`docs/kubernetes.md`, "Where a Claude Code session lives across pods").
It runs `runtime: kubernetes`, so it reads a role's processes and files with `kubectl exec` and `kubectl get` against that pod, and the session table with `psql` in the session database's container;
it judges the transcript, read in the pod, with the checks of [`lib/claude-transcript.sh`](#libclaude-transcriptsh), and starts the session database with Stage 4b's `session_db_start` ([`lib/session-db.sh`](#libsession-dbsh)).
The planner, told to plan, has 2700 s to reach implementing, Stage 4b's planning budget (its plan checks, gap analyst and plan-review rounds run on the operator route's own models), and the run prints the time it took beside that budget.
The checks, in order:

- `claude-implementer-registers`: the implementer's pod launches and its claim registers that pod's Claude Code transcript, `<CLAUDE_CONFIG_DIR>/projects/<cwd>/<session id>.jsonl`, as its session file and the session id as its session.
  `CLAUDE_CONFIG_DIR` is read back from the environment of the container's Claude Code (`/proc/<pid>/environ`, through `kubectl exec`), not from the pod's spec:
  the runtime sets only the kubelet-resolved variables on the container and carries every plain `NAME=value`, this one among them, in the launcher's start command (`launchEnvironment` in `packages/daemon/internal/runtime/sandbox/manifest.go`).
  The transcript is read in the pod and is not empty, and the session table already holds its row:
  the claim registers it only once the launcher's first save has committed.

- `claude-pod-runs-the-bridge`: the container's command line holds `claude-bridge --` and `--session-id <that id>`;
  the binary the bridge names, and the process under it, is the Claude Code this generation's start script installed, `/legion/scratch/state/implementer/legion-claude-code/g<generation>/node_modules/@anthropic-ai/claude-code-linux-x64/claude` on the pod's disk (`claudeCodeBinary`, `packages/daemon/internal/runtime/sandbox/plugins.go`), never `/usr/local/bin/claude`, which the pod's image does not carry;
  that binary, run in the pod, prints the version the image's pin names;
  and the `--mcp-config` it names is a file of this generation's private directory, which the launcher wrote there.

- `stop-hook-reminds-the-open-phase`: while the implementer still holds its phase
  — open in the daemon's record since its start task, and not yet completed
  — it is told to answer in one line of prose, to call nothing and to begin no line with WAITING, so it ends a turn with that phase open and the pod's `legion` MCP server answers Claude Code's `Stop` hook with `{"decision":"block","reason":…}`.
  The instruction is an Envoy delivery, which puts the run of reminders back at zero (the `inbound` case of `packages/pi-shared/src/phase-stall.ts`).
  Once the daemon has the phase's completion, it answers that the claim owes nothing and no reminder comes:
  that is why this check runs before `claude-implementer-handoff` completes the phase, never after.
  The transcript holds the block's reason as one `Stop hook feedback` user turn carrying the reminder's own wording, "This reminder repeats at the end of every turn" (a sentence that both `owedReminder` and `UNREAD_REMINDER` in `packages/pi-shared/src/phase-stall.ts` carry, so a later rewording of the rest of either text does not break the proof silently), and an assistant turn follows that feedback, so the block carried the turn on in the same session.
  The run moves no `LEGION_STALL_*` number.

- `claude-implementer-handoff`: told through Dispatch to make the spec's one-file change, push it, write its handoff with `dispatch handoff-write` and call the `legion` tool's `handoff_complete`, it does:
  the daemon records the completion's Dispatch handoff record, which Dispatch holds as the issue's `implement` handoff written by the implementer's claim session (its Claude Code session, `assert_handoff_record`), and its commit, which the implement App authored and committed (read with `jj` in the pod's own workspace), which is on `sjawhar/legion-smoke` and which changes nothing under `.legion/`, and the transcript holds the `mcp__legion__legion` call with a result that is not an error.
  No pull request is opened.

- `pod-deleted-resumes-the-same-claude-session`:
  the transcript's size and the `sha256sum` of those bytes are read in the pod, and the pod is deleted, its disk and the transcript's file with it.
  Once no pod holds the deleted one's uid, and before the replacement's turn, the session table is read from the devbox (`docker exec … psql` in the session database's container):
  the transcript's row has a `byte_len` of at least that size, and the row's content followed by its parts in `start_offset` order, as Oh My Pi and `ompsessions.Read` reassemble it, begins with those bytes (the same `sha256sum` of its first *n* bytes).
  The claim relaunches at a later generation
  — its `generation` in `legion claims list`, read just before the deletion, which the daemon state's claim view does not carry
  — in a pod of another uid, registers the same session id and the same session file, runs `claude --resume <that id>` — the copy the replacement's own start script installed under the new generation's directory, the deleted generation's install gone with the deleted pod's disk
  — and the transcript its launcher restored from the table begins with the same bytes (the same `sha256sum`, taken in the new pod).
  The issue's architect and planner, which ran in the same pod, each run a later generation in the replacement pod (its uid) and register there:
  each is an Oh My Pi that loads its session index from the table with the Claude Code rows in it.
  The resumed session, asked to quote the marker its implementation instruction carried, quotes it, so the earlier turns are in its context and not only in the table.

The image.
`LEGION_E2E_IMAGE` must be the branch's own published worker image, by digest:
a pull-request run of `.github/workflows/worker-image.yaml` publishes `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of the built commit>` and records that tag's digest, so the image must be built from the branch under test
— the one carrying Claude Code's pin and the `@sjawhar/claude-envoy` plugin in the image — before this proof can run, and a tag is refused.
Iteration may run the same script body against a throwaway kind cluster with Agent Sandbox and gVisor ([`lib/kind-sandbox.sh`](#libkind-sandboxsh), the pattern of the three kind proofs), which loads the same image by digest into the node's containerd;
the recorded run is the one against the cluster.

Inputs, every one of them refused by name when unset, before the run reads a tool, a key or the cluster.
`LEGION_E2E_RUNTIME_CONTEXT` (required) and `LEGION_E2E_RUNTIME_KUBECONFIG` (default `~/.kube/legion-daemon-production`) name the restricted identity the runtime runs as, which the operator supplies and the run never builds or stands in for (the operator context is never it;
[The runtime identity on GKE](#the-runtime-identity-on-gke) builds one), and `LEGION_E2E_OPERATOR_CONTEXT` (default `production`) the admin context this script's own reads of the namespace, the pods and its teardown use.
`prerequisites` holds the runtime identity to listing the namespace's Sandboxes.
`LEGION_E2E_IMAGE` (required, by digest) and `LEGION_E2E_STORAGE_CLASS` (required:
the StorageClass of the issue pod's own disk, a generic ephemeral volume, since the cluster has no default) are the pod's.
`LEGION_E2E_PRIORITY_CLASS` (optional) names a PriorityClass of the cluster for the run's pods:
the bridge pod's `priorityClassName`, and `runtime.kubernetes.scheduling.priority_class` in the run's `legion.yaml`, so the daemon gives it to the issue pod, the image probe and the repository cache through the product's own setting.
Unset, none of them has one and the `legion.yaml` carries no `scheduling` block.
Set, the run's pods preempt lower-priority work on a full node, and only a higher class (a cluster's own system pods) preempts them;
`prerequisites` refuses a class the operator context cannot read on the cluster.
A priority-0 bridge pod on a full GKE node was preempted by the cluster's `kube-dns` mid-run on 2026-10-26, which is why the input exists.
`LEGION_E2E_CLAUDE_KEY_FILE` (required) names a file holding the key the Claude Code implementer reaches its model with, an Anthropic API key or the gateway key of the endpoint `LEGION_E2E_MODEL_BASE_URL` names;
the run copies it once (0600), holds the endpoint to accepting it (`GET /v1/models`, the key in a 0600 header file and never an argv), and creates the providers Secret the runtime names for the project with it, which `provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY}` hands every pod
— so the key travels as a mounted Secret the shim exports into the agent's environment, and never in the pod's spec, which refuses a credential-shaped name.
`LEGION_E2E_CLAUDE_MODEL` (required) is that lane's non-credential `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env`.
`LEGION_E2E_MODEL_BASE_URL` (optional; an `http://` or `https://` URL with no credentials, refused by name otherwise) is the endpoint the key is for, Anthropic's own when unset:
an Anthropic-compatible model gateway (a LiteLLM proxy, say) whose gateway key the key file holds, so the run needs no Anthropic key.
The pod's Claude Code calls it under either route, as the non-credential `ANTHROPIC_BASE_URL` in the same `pod.env`, and under `key-file` the Oh My Pi roles call it too:
the run's copy of `models-key-file.yml` names it as the `anthropic` provider's `baseUrl` in place of Anthropic's own, and the repository's file stays as it is.
`LEGION_E2E_MODEL_PREFLIGHT_BASE_URL` (optional, and only with `LEGION_E2E_MODEL_BASE_URL`, which it defaults to) is the same endpoint as the devbox reaches it, for a gateway the pods reach at a cluster address the devbox cannot resolve: the key's preflight reads it.
With a base URL named the preflight holds the endpoint to more ([`lib/model-endpoint.sh`](#libmodel-endpointsh)):
`GET /v1/models` with no key must not answer 200, or the endpoint checks no key, and the alias its `GET /key/info` names for the key is noted (or that it names none).
`LEGION_E2E_MODEL_ROUTE` (required, `gateway` or `key-file`) is the route the pod's *Oh My Pi* roles take, the operator route's own as Stage 4a takes it:
under `gateway`, `{pod,models}.yml` with `LEGION_E2E_MODEL_GATEWAY_URL` and `LEGION_E2E_MODEL_GATEWAY_AUDIENCE` (both required then);
under `key-file`, `{pod,models}-key-file.yml`, which carry no projected token and read the same Secret's `ANTHROPIC_API_KEY`.
`LEGION_E2E_POD_SERVICE_ACCOUNT` (required, under both routes) is the ServiceAccount the deployment's pods run as, checked by [`lib/pod-service-account.sh`](#libpod-service-accountsh).
The run puts it in place of the `${POD_SERVICE_ACCOUNT}` placeholder in its copy of the chosen route's pod fixture, `pod.yml` or `pod-key-file.yml`.
`LEGION_E2E_POD_REACHABILITY` (required, `aws-private-ip` or `bridge`) is how the pods reach the run's services on the devbox ([Pod reachability](#pod-reachability), below), and `LEGION_E2E_DAEMON_CONTAINER_MOUNTS` (optional, `bridge` only) the extra read-only mounts of the daemon's container there.
The App inputs ([`lib/github-apps.sh`](#libgithub-appssh)) name the two role Apps:
`LEGION_E2E_IMPLEMENT_APP_ID`, `LEGION_E2E_IMPLEMENT_APP_SECRET` and `LEGION_E2E_REVIEW_APP_ID` are optional, and a run here sets none of them and takes this deployment's own;
`LEGION_E2E_REVIEW_APP_KEY_COMMAND`, shell text that prints the review App's PEM private key on stdout, is required and has no default.
`prerequisites` refuses a malformed one by name, never printing it, and proves each App from its token ([`read_app_logins`](#libworkflowsh)) before the run's first write;
the daemon's `github_apps` is the block proved, and no process the run starts inherits an App secret.
`CLAUDE_SANDBOX_E2E_EVIDENCE_DIR` names the evidence directory;
by default it is a fresh one under `/tmp`, kept and printed, holding the transcript of the run, the daemon's log, the `legion.yaml` and pod fixture the run wrote, the implementer's Claude Code transcript as the session table holds it, and the namespace snapshots.

The six ports are required in both modes, have no default and must differ:
`LEGION_E2E_DAEMON_PORT`, `LEGION_E2E_WORKER_STREAM_PORT`, `LEGION_E2E_DISPATCH_PORT`, `LEGION_E2E_ENVOY_PORT`, `LEGION_E2E_NATS_PORT` and `LEGION_E2E_SESSION_DB_PORT`;
`prerequisites` refuses one that is unset, not a number, the same as another, or taken.
The rig is a scratch Postgres, NATS, Envoy listener and native Dispatch from [`lib/rig.sh`](#librigsh), the workflow's vocabulary from [`lib/workflow.sh`](#libworkflowsh), `admission_cap: 1`, the design gate off, and the smoke repository `sjawhar/legion-smoke`, where the implementer pushes a branch and opens no pull request
— plus the scratch session database, a second Postgres (the pinned image CI tests against, on tmpfs, `--cpus 1`), whose password reaches docker through an owner-only env file and whose pod-facing URL, `postgres://legion:<password>@<host>:<port>/sessions`, is written only to an owner-only file the providers Secret's `SESSION_DSN` key is made from (`session_dsn_secret: SESSION_DSN`), neither printed.
Its services are dialled from inside a pod, so every one of them binds the address [Pod reachability](#pod-reachability) picks:
the devbox's private address under `aws-private-ip`, on a port the devbox's security group admits from the Legion nodes ([Port admission](#port-admission)), or its loopback under `bridge`, on a port that need only be free on the devbox.
The daemon's and Dispatch's own Postgres is theirs alone and stays on loopback.
Legion's role Apps resolve through the implement App's `token_command` and the review App's `private_key_command`, and in neither mode does the daemon run the operator's key command:
that command runs here, once, in this shell's own environment, and the review App's `private_key_command` is a `cat` of the 0600 file it wrote, under `aws-private-ip` in `$work/app-key` ([`write_github_apps --key-dir`](#libgithub-appssh)) and under `bridge` in the App credential directory below ([Pod reachability](#pod-reachability));
no token and no key passes through this shell either way, and the proof human is the devbox's ordinary `gh` acting as `sjawhar-agent[bot]` ([`require_proof_human`](#libworkflowsh)), so the run starts from the operator's own Oh My Pi session.

Everything the run creates in namespace `legion` carries its own `legion.dev/project` label
— the run's Dispatch project lowercased, which is the daemon's own claim token for it
— and [`lib/namespace-rig.sh`](#libnamespace-rigsh) owns it:
`prerequisites` refuses to start while the namespace holds anything under that label, `snapshot` records the run's own objects before it, and the `EXIT` trap copies the implementer's transcript out of the session table, stops the daemon, removes its container and then (under `bridge`) stops the token refresher and removes the App credential files, stops the scratch services, removes the other containers, deletes everything under that label, closes any pull request of the run's project and deletes the issue's branch, and then compares the namespace with its snapshot.
Under `bridge`, the bridge's own pod, Service and auth Secret carry the same label, and `bridge_stop` deletes them by their one exact name before that comparison runs.
Nothing outside `legion` is touched.

### Pod reachability

`LEGION_E2E_POD_REACHABILITY` picks how the pods reach the run's six services on the devbox, as Stage 4a's does ([The bridge](#the-bridge-legion_e2e_pod_reachabilitybridge)):

- **`aws-private-ip`**: the pods reach the devbox at its private address, which `prerequisites` reads from instance metadata, refusing the run when it is unreachable or holds no `local-ipv4`.
  The six services bind that address, each on a port the devbox's security group admits from the Legion nodes ([Port admission](#port-admission)).
  This mode needs no bridge, and the daemon runs on the devbox as a plain process.

- **`bridge`**: for a cluster whose pods cannot reach the devbox at all (no tailnet, no routable private address — GKE's shape).
  The six services bind the devbox's loopback, each on a port that need only be free on the devbox, and `begin bridge`, right after `begin snapshot`, stands up [`lib/bridge-tunnel.sh`](#libbridge-tunnelsh) over all six:
  one pod and one ClusterIP Service of the run's own, both named `bridge-` and the run's project label, whose Service carries one port per service, named `p<port>`, and whose reverse tunnel forwards each back to `127.0.0.1:<port>` on the devbox.
  The pods dial the Service's cluster-DNS name, `bridge-<label>.legion.svc.cluster.local`.

The daemon and the pods read one `legion.yaml`, so under `bridge` its URLs name that Service, which the devbox cannot resolve.
The daemon alone runs in a container on the devbox's own network:
`docker run --network host --add-host <that name>:127.0.0.1`, so the services it dials on loopback and the API and worker stream it binds are the devbox's, and that name maps to loopback in the container's `/etc/hosts` alone.
Production runs this daemon in a pod, so a static binary in a container is close to how operators run it;
the mode needs docker, which both modes need anyway, and no root.

Neither `agent-secrets` nor the operator's review key command can run in that container:
a broker that checks a process's ancestry (`agent-secrets` refuses with `NOT_A_SESSION`) finds none across the container's pid namespace, and the key command is the operator's own shell text, written for the devbox and for whatever holds the key there.
The key command is the driver's in every mode — no daemon of any proof runs it — so what `bridge` moves to the devbox is the implement App's `agent-secrets` call, and what it changes for the review App is only the directory its key file goes in.
So under `bridge` `prerequisites` runs both on the devbox instead, minting the implement App's releases through `agent-secrets` and writing the review App's private key once from its key command, into owner-only files of a directory of the run's own, `$XDG_RUNTIME_DIR/legion-e2eccs-app-tokens.<pid>.<random>` ([`mint_app_tokens`](#libgithub-appssh)):
`implement/_all.json` (every installation), `implement/<owner>.json` and `implement/<owner>.read.json` (the run's repository owner's, read-write and read-only), and `review/key.pem`, each written to a temporary file of the same directory and renamed over the old one, each file 0600 in a directory of mode 0700.
Each role's one credential command in `legion.yaml` then reads its own file with `cat`, which is what [`write_github_apps --token-dir`](#libgithub-appssh) writes, naming the directory `mint_app_tokens` already wrote rather than resolving the key again:
the implement App's `token_command` the release of the owner and read-only flag the daemon asks for, and the review App's `private_key_command` the key, as in every other mode — the block `check_github_apps` proves against GitHub, and the very commands it runs.
An installation token lasts an hour, so a background refresher ([`start_app_token_refresher`](#libgithub-appssh)) mints every release file again every 15 minutes, well before the daemon runs its command again once fewer than 20 minutes remain on a lease;
a refresh that fails prints one line naming the App and keeps the last good files.
It never touches the key file: a private key does not expire, and that App asks the broker for nothing.
The App credentials exist as owner-only files on the devbox user's tmpfs for the run's lifetime alone:
`prerequisites` refuses, by name and before the run reads a tool, an `XDG_RUNTIME_DIR` that is unset, not the devbox user's own, not of mode 0700, or not a tmpfs (by `stat -f -c %T`, tmpfs or ramfs);
the `EXIT` trap stops the refresher and removes the directory once the daemon's container is gone, on every exit it sees (a failure, a signal, a run stopped while the credentials are minted), and when the directory is still there it prints `FAIL cleanup: the App credential files remain in <dir>` and the run exits 1.
A driver killed outright cannot clean up, so `prerequisites` also removes, naming each in a note, any such directory whose driver is gone:
its pid is no live process that started no later than the directory last changed ([`lib/leftovers.sh`](#libleftoverssh)'s `leftover_owner`), so a later process given a dead driver's pid is not taken for it.
A secret whose grant asks a person's approval waits there for the approval, with no bound — the implement App's github-app secret, where a deployment holds it at human tier rather than the agent tier this deployment's default has;
a denial or an expired request fails the run, naming the App by its role and id, and the `EXIT` trap removes what was minted.
The container:

- runs the run's own `legion`, built static (`CGO_ENABLED=0`), in `mirror.gcr.io/library/busybox:1.37@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e`, pinned by digest:
  the daemon needs nothing of an image, and busybox carries the `sh`, `tr` and `cat` the two Apps' credential commands run there ([`lib/github-apps.sh`](#libgithub-appssh));

- runs as the devbox user (`--user <uid>:<gid>`), with `--init`, whose reaper at pid 1 hands the daemon the TERM docker delivers and reaps whatever a credential command or auth plugin leaves orphaned;

- mounts every path at its own path, so every path `legion.yaml` names works unchanged:
  the run's scratch directory read-write (the binary, `legion.yaml`, the state directory, the token files);
  read-only, the runtime kubeconfig, the auth plugin its context's user execs (if it names one), resolved on the devbox as the daemon resolves it, the devbox's `/etc/ssl/certs`, the file `GOOGLE_APPLICATION_CREDENTIALS` names (if it names one), the App credential directory, each existing absolute path a passed variable below names (a gcloud configuration directory), and each path of `LEGION_E2E_DAEMON_CONTAINER_MOUNTS` (optional), a colon-separated list of absolute host paths for what the auth plugin reads beyond its own binary (a gcloud configuration directory, say), refused by name with the other inputs when an entry is not an existing absolute path or holds a comma;

- has `HOME` a directory of the scratch directory's (0700) and `PATH` the image's `/bin` followed by the auth plugin's directory, and takes from the caller's environment only the variables whose names start with `CLOUDSDK_`, `GOOGLE_APPLICATION_CREDENTIALS` and `KUBECACHEDIR`, each by name (`-e NAME`, never a value on an argv);
  nothing else of the caller's enters it, so neither the App secrets nor the review App's key command nor `agent-secrets`' settings nor the NATS seeds nor `ANTHROPIC_API_KEY` can.
  `agent-secrets` is neither mounted nor run there, so the devbox's may be a version manager's shim.

The docker client runs attached in the background, its output appended to the daemon's log, and is the pid the run stops:
its default `--sig-proxy` hands the container the TERM, and the `EXIT` trap then removes the container by name (`legion-e2eccs-daemon-<pid>`, which `refuse_leftovers` reads like the run's other containers) before the App credential files, the bridge and the teardown.
The bridge's watchdog stops the daemon with `docker kill --signal TERM` on that name.

`prerequisites` proves the container before the run creates anything, once the App credentials are minted and proved:
`getent hosts <that name>` must resolve nothing on the devbox;
the auth plugin must resolve to a regular executable;
and a probe container run with exactly the daemon's `docker run` arguments, which one helper builds for both, must print the devbox user's own uid and gid, an `/etc/hosts` line mapping the name to `127.0.0.1`, and the auth plugin, looked up by name, at the path the devbox resolves it to, started once with `--help` inside it and refused when the container's shell cannot execute it (126 or 127):
busybox holds no dynamic loader and no interpreter, so a dynamically linked binary or a script cannot run there.
The same probe runs each App's one credential command from `github-apps.yaml` — the implement App's `token_command`, with no owner named, and the review App's `private_key_command` — with its stdout, the release or the key, sent to `/dev/null`, which is what shows the file each reads is mounted and readable there, and refuses either one's non-zero exit, naming the command and its stderr.
A role whose block carries both credential fields, or neither, is refused there by name too, since exactly one a role is what the daemon admits.
A second run of that container then runs the auth plugin as client-go runs it
— the kubeconfig exec stanza's args and env (handed to docker in an owner-only env file, never on an argv) and `KUBERNETES_EXEC_INFO` set to `{"apiVersion":"<the stanza's apiVersion>","kind":"ExecCredential","spec":{"interactive":false}}` — and requires an `ExecCredential` of that apiVersion with a non-empty `status.token`, printing the token's length alone.
When it refuses, the remedy is a runtime kubeconfig whose user runs `gke-gcloud-auth-plugin --use_application_default_credentials` with `GOOGLE_APPLICATION_CREDENTIALS` naming an application-default credentials file, which the container already mounts and is passed:
by default the plugin shells out to `gcloud`, which busybox cannot run.
Each observed value is printed.
`getent` is required beside the tools both modes need (`sha256sum` among them, which holds the session table's copy of the transcript to the pod's).

### The runtime identity on GKE

The runtime runs as the Legion daemon's restricted identity, never the operator's, and that identity stays the operator's input:
on GKE it is the ServiceAccount `legion-daemon` in namespace `legion`, which the run reads from a kubeconfig the operator builds outside the repository, owner only (0600).
Its cluster server and certificate authority are the operator context's, and its user is a token for `legion-daemon` that outlives the run.
The token is written into the file by a here-document, never given to `kubectl config set-credentials --token`, whose arguments every process on the machine can read;
and it is written into the kubeconfig itself rather than a `tokenFile` beside it, because `claude-backend-sandbox.sh` mounts the kubeconfig alone into the daemon's container:

```sh
kubeconfig=<file>     # owner-only, outside the repository; not ~/.kube/legion-daemon-production
operator='<operator context>'
(umask 077 && : >"$kubeconfig")
server=$(kubectl config view --raw --minify --context "$operator" -o jsonpath='{.clusters[0].cluster.server}')
ca=$(kubectl config view --raw --minify --context "$operator" -o jsonpath='{.clusters[0].cluster.certificate-authority-data}')
token=$(kubectl --context "$operator" -n legion create token legion-daemon --duration=<longer than the run, e.g. 8h>)
cat >"$kubeconfig" <<EOF
apiVersion: v1
kind: Config
clusters:
- name: legion-runtime
  cluster:
    server: $server
    certificate-authority-data: $ca
users:
- name: legion-daemon
  user:
    token: $token
contexts:
- name: '<restricted context>'
  context:
    cluster: legion-runtime
    user: legion-daemon
    namespace: legion
EOF
unset token
chmod 0600 "$kubeconfig"
kubectl --kubeconfig "$kubeconfig" --context '<restricted context>' -n legion auth can-i --list
```

The last line is the identity check: its list holds `sandboxes.agents.x-k8s.io` with `create`, `get`, `list`, `watch`, `patch` and `delete`, and none of the operator context's own rights.
Name the file as `LEGION_E2E_RUNTIME_KUBECONFIG` and the context as `LEGION_E2E_RUNTIME_CONTEXT`, and name the cluster's admin context as `LEGION_E2E_OPERATOR_CONTEXT` (default `production`) when it has another name.
A token that expires mid-run takes the runtime's access with it, so its duration must outlast the whole run.

## Port admission

The devbox's security group admits TCP 13370-13375 from the Legion nodes, six ports, and nothing wider:
widening it is a change to the deployment repository's infrastructure, not either stage script.
The Legion daemon that once ran on the devbox and held 13370/13371 there has moved into the cluster; nothing on the devbox holds them today.
That makes all six ports available to a lane's own identity, not five beside a fixed occupant
— confirm with `ss` before relying on it, since the harness's own `ports_free` and taken-port checks are the authority at run time and this note only the architecture behind them.

The admitted range matters under `LEGION_E2E_POD_REACHABILITY=aws-private-ip` alone, where pods dial the devbox's private address.
Under `bridge` (Stage 4a's and the Claude Code sandbox proof's) the pods dial the run's own bridge Service and never the devbox, so no security-group admission is needed:
each port need only be free on the devbox, and a bridge run takes none of the six.

Each lane needs the ports it binds itself, and the scripts need different sets, which is where "two or three" confusion comes from:

- **Stage 4b**: three, `LEGION_E2E_DAEMON_PORT` (default `13372`), `LEGION_E2E_WORKER_STREAM_PORT` (default `13373`) and `LEGION_E2E_SESSION_DB_PORT` (required, no default), the port of the run's own scratch Postgres, which every pod of the run keeps its Oh My Pi session in:
  the daemon requires a store that keeps sessions in a database, since an issue pod's disk dies with the pod and a session kept on it would die too, and the run's is Postgres.

- **Stage 4a**: two, `LEGION_E2E_WORKER_STREAM_PORT` (default `13373`, the same name and default Stage 4b reads) and `LEGION_E2E_SESSION_DB_PORT` (required, no default:
  the run's own scratch Postgres, which every check's pods read).

- **[`claude-backend-sandbox.sh`](#claude-backend-sandboxsh)**:
  six, `LEGION_E2E_DAEMON_PORT`, `LEGION_E2E_WORKER_STREAM_PORT`, `LEGION_E2E_DISPATCH_PORT`, `LEGION_E2E_ENVOY_PORT`, `LEGION_E2E_NATS_PORT` and `LEGION_E2E_SESSION_DB_PORT`, all required with no default, all distinct:
  its daemon's API and worker stream, and the scratch Dispatch, Envoy listener, NATS and session database its pods dial, which are the devbox's own.
  Under `aws-private-ip` it takes all six admitted ports, leaving none for another lane, so it runs alone;
  under `bridge` the six need only be free on the devbox.

Both stage scripts default `LEGION_E2E_WORKER_STREAM_PORT` to `13373`, so two lanes at their defaults
— two Stage 4b's, two Stage 4a's, or one of each
— collide there; set at least one override to run two lanes together, and give each lane its own session-database port, which neither defaults.
With six admitted ports, a Stage 4a lane takes two and a Stage 4b lane three, so three Stage 4a lanes or two Stage 4b lanes fit at once; more needs the admitted range widened.
A Claude Code sandbox run under `aws-private-ip` takes all six and names every one of them itself, so it runs while no stage lane does.

## stage4a-sandbox-runtime.sh

```sh
LEGION_E2E_RUNTIME_CONTEXT=<restricted context> \
LEGION_E2E_RUNTIME_IDENTITY_KIND=aws-iam-role \
LEGION_E2E_PLATFORM=eks \
LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<digest> \
LEGION_E2E_POD_REACHABILITY=aws-private-ip \
LEGION_E2E_MODEL_ROUTE=gateway \
LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic \
LEGION_E2E_MODEL_GATEWAY_AUDIENCE=<gateway audience> \
LEGION_E2E_STORAGE_CLASS=gp2 \
LEGION_E2E_POD_SERVICE_ACCOUNT=<ServiceAccount the pods run as> \
LEGION_E2E_SESSION_DB_PORT=<port> \
LEGION_E2E_REPO_SECOND_OWNER=<owner>/<name> \
LEGION_E2E_PREVIOUS_IMAGE=<worker image of main at contract 37 or 38, before one container@sha256> \
  bash scripts/e2e/stage4a-sandbox-runtime.sh     # → "stage 4a e2e: PASS", exit 0

# A cluster whose pods cannot reach the devbox at all (GKE's shape), with no model gateway:
LEGION_E2E_RUNTIME_CONTEXT=<restricted context> \
LEGION_E2E_RUNTIME_IDENTITY_KIND=kubernetes-service-account \
LEGION_E2E_PLATFORM=gke-autopilot \
LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<digest> \
LEGION_E2E_POD_REACHABILITY=bridge \
LEGION_E2E_MODEL_ROUTE=key-file \
LEGION_E2E_STORAGE_CLASS=standard-rwo \
LEGION_E2E_POD_SERVICE_ACCOUNT=<ServiceAccount the pods run as> \
LEGION_E2E_SESSION_DB_PORT=<port> \
LEGION_E2E_REPO_SECOND_OWNER=<owner>/<name> \
LEGION_E2E_PREVIOUS_IMAGE=<worker image of main at contract 37 or 38, before one container@sha256> \
  bash scripts/e2e/stage4a-sandbox-runtime.sh     # → "stage 4a e2e: PASS", exit 0
```

**Devbox only, against a real cluster; CI compiles the harness (`go vet -tags e2e ./...` in the `typecheck` job of `ci.yaml`) and does not run it.**
Stage 4a's gate: `internal/runtime/sandbox` drives Agent Sandbox pods in namespace `legion` from the devbox, the way the 4b daemon will.
Four independent inputs — never auto-detected from one another
— pick the cluster's shape: `LEGION_E2E_RUNTIME_IDENTITY_KIND` (`aws-iam-role` or `kubernetes-service-account`, how the runtime authenticates), `LEGION_E2E_PLATFORM` (`eks` or `gke-autopilot`, which platform-specific Go-harness relaxations apply
— the gVisor cpu floor, the ephemeral-storage clamp, the extended-duration affinity, the cgroup cpu quota in place of `nproc`), `LEGION_E2E_POD_REACHABILITY` (`aws-private-ip`, today's shape, or `bridge`, for a cluster whose pods cannot reach the devbox at all
— GKE's shape; [below](#the-bridge-legion_e2e_pod_reachabilitybridge)) and `LEGION_E2E_MODEL_ROUTE` (`gateway`, today's shape, or `key-file`, for a cluster with no model gateway in front of Anthropic).
The script needs:

- `go`

- `kubectl`

- `curl`

- `ss`

- `agent-secrets`

- `diff`

- `docker` (the scratch session database)

- `jq` and `bun` (the `plugins` step, below)

- `aws` only under `LEGION_E2E_RUNTIME_IDENTITY_KIND=aws-iam-role` (the runtime kubeconfig's `aws eks get-token`)

- the secrets broker holding the implement App's github-app secret under the name `LEGION_E2E_IMPLEMENT_APP_SECRET` gives (agent tier:
  no person's grant), with `LEGION_E2E_IMPLEMENT_APP_ID` that App's id ([`lib/github-apps.sh`](#libgithub-appssh);
  both optional, defaulting to the default pair, and each refused by name when it is set and malformed)

Stage 4a acts as the implement App alone, so it reads no review App input.
`prerequisites` proves the App from its token (`check_github_apps implement`:
GraphQL's viewer under the token names the bot, and GitHub's `GET /apps/<slug>` must answer that id and `contents: write`) before the run writes anything.
The harness's token manager runs, with `sh -c`, the implement App's token command the script hands it (`LEGION_E2E_IMPLEMENT_APP_TOKEN_COMMAND`, the lib's own `app_token_command`, [`lib/github-apps.sh`](#libgithub-appssh)), `agent-secrets <SECRET> --ttl 12h --reason=legion-live-proof-github-app-token … -- sh -c 'printf %s "$<SECRET>"'`, with the owner, the repositories and the read-only flag each lease needs in its environment:
the `agent-secrets` client asks the broker for a release of the App's installation tokens and puts it in the environment of that one `sh` child, which prints it on a pipe the harness reads into memory.
No key exists on the devbox; the release is written to no file and appears in no argv, and only an installation token enters each claim's Secret.
`previous-layout`'s harness, an older commit's, read a key instead;
the script copies `testdata/previouslayout/live_app_test.go.txt` over that commit's `live_app_test.go` before it builds it, so it mints from the same `LEGION_E2E_IMPLEMENT_APP_TOKEN_COMMAND`, which its environment carries on.

The `plugins` step packs this checkout's own `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` for `stale-plugin-install`'s own Resume through `lib/pack-plugin.sh`, as every proof that installs a branch-built plugin does:
it points a staged copy of each package's manifest at its built `dist` bundle exactly as the release workflow does before publishing (`scripts/pi-plugin-prepack.sh` packs no other manifest), runs `bun pm pack` in that copy with the prepack's build report on stderr, writes nothing in the checkout, and prints the tarball's path alone (the checkout needs `bun install --frozen-lockfile` first, since the bundle resolves `@legion/*` through the root's `node_modules`).
That checkpoint's negative control packs nothing of its own:
it names the published `@sjawhar/pi-legion@9.6.1` by exact version, which the daemon-rendered install script resolves to `@sjawhar/pi-legion@9.6.1` for `bun add` and bun fetches from the registry inside the pod.

Every pod carries the operator route's pod fixture for the chosen `LEGION_E2E_MODEL_ROUTE`, read through the daemon's own loader (`config.ReadPodFile`):
the ServiceAccount `LEGION_E2E_POD_SERVICE_ACCOUNT` names, which the pods run as, and a ConfigMap holding the route's `models.yml` and `overlay.yml` (every role Legion's prompts reach, `enabledModels` holding each session to anthropic, and each provider a pod could reach without the route disabled).
Legion holds none of it.
Before the harness runs, the script creates the run's own copy of that ConfigMap as the operator, `legion-operator-route-<project>`, labelled with the run's project, so another run in the namespace can neither see nor delete this one's route.

- **`gateway`** ([`pod.yml`](../../deploy/kubernetes/operator-route/pod.yml), [`models.yml`](../../deploy/kubernetes/operator-route/models.yml)):
  one projected token for the model gateway's audience;
  `models.yml`'s `baseUrl` gets `LEGION_E2E_MODEL_GATEWAY_URL` in place of its `${MODEL_BASE_URL}` placeholder, `pod.yml`'s token audience gets `LEGION_E2E_MODEL_GATEWAY_AUDIENCE` in place of its `${MODEL_TOKEN_AUDIENCE}` placeholder, so `operator-token` checks the token against it, and its ServiceAccount gets `LEGION_E2E_POD_SERVICE_ACCOUNT` in place of its `${POD_SERVICE_ACCOUNT}` placeholder.

- **`key-file`** ([`pod-key-file.yml`](../../deploy/kubernetes/operator-route/pod-key-file.yml), [`models-key-file.yml`](../../deploy/kubernetes/operator-route/models-key-file.yml)):
  no projected token at all (`operator-token`'s ServiceAccount, automount and no-API-token checks still run and pass;
  its one projected-token check is skipped, since there is nothing for it to read);
  `models.yml`'s `baseUrl` is Anthropic's own endpoint directly, keyed by `ANTHROPIC_API_KEY` read back from a `provider_keys` entry the shim exported into the agent's environment.
  `pod-key-file.yml`'s ServiceAccount gets `LEGION_E2E_POD_SERVICE_ACCOUNT` in place of its `${POD_SERVICE_ACCOUNT}` placeholder, as the gateway route's does.
  Neither `LEGION_E2E_MODEL_GATEWAY_URL` nor `LEGION_E2E_MODEL_GATEWAY_AUDIENCE` is read in this mode.
  No check anywhere in the harness makes a real model round trip (the pods run a stub agent, decision 7;
  Legion's own image probe makes none either), so the script generates `ANTHROPIC_API_KEY` as a local, never-printed placeholder
  — this proves the key-file plumbing (`provider_keys`, the shim's export, `models.yml`'s command reading it back), never a working Anthropic credential.

It also creates the run's providers Secret, `legion-<project>-providers`, with one key (`stage4a`, a random value no model route reads) that the harness's `provider_keys` hands every agent as `STAGE4A_PROVIDER_KEY`, so every pod and the probe run with the providers Secret mounted, as a deployment with `provider_keys` does;
a second key, `stage4a_sessions`, the scratch session database's URL, which every runtime of the run projects (`session_dsn_secret`), since the run's store is `session_store: postgres`, whose key that is (the daemon requires a store that keeps sessions in a database, and the run's scratch Postgres is one);
and, under `LEGION_E2E_MODEL_ROUTE=key-file`, the placeholder `ANTHROPIC_API_KEY` key above.

The script starts that session database itself:
a throwaway Postgres (the pinned image CI tests against) in a docker container on the devbox, bound to the devbox's private address under `LEGION_E2E_POD_REACHABILITY=aws-private-ip` or to loopback behind the bridge under `=bridge`, at `LEGION_E2E_SESSION_DB_PORT`, which pods reach as they reach the worker stream, and removes it on every exit.
Its password is the run's own, reaches docker through an owner-only env file, and the URL (with the host every pod dials, not the devbox's own bind address) is written only to an owner-only file the harness and the providers Secret read; neither is printed.
It is what a role carries across a pod now that a pod's disk dies with it:
the harness records each claim's session there as `legion sessions import` copies one, and every resume of the run names that recorded path, which the role launcher looks up in the table and never on a disk.

### The bridge (`LEGION_E2E_POD_REACHABILITY=bridge`)

GKE's pods have no route to the devbox at all:
no tailnet bridge, no routable private address (measured live, 2026-10-17:
the devbox's tailnet address timed out from a `legion` pod, which could reach only in-cluster Services).
[`lib/bridge-tunnel.sh`](#libbridge-tunnelsh) stands in for that reachability with a reverse tunnel, entirely of the run's own.
It serves two callers: this stage, over two ports (the worker stream's and the session database's), and [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh), over six (its daemon's API and worker stream, the scratch Dispatch, Envoy listener, NATS and session database; [Pod reachability](#pod-reachability)).
Here:

1. **`begin bridge`**, right after `begin snapshot` (so a leaked bridge object shows up in `namespace-clean`'s before/after diff even if its own teardown fails) and before `begin session-db`:
   the operator context creates one pod and one ClusterIP Service, both named `bridge-<project>` and labelled `legion.dev/project=<project>`, running `mirror.gcr.io/jpillora/chisel` (pinned by digest) as a reverse-tunnel server
   — non-root, read-only root filesystem, every capability dropped, and carrying the same eviction-protection annotation pair every Legion issue pod does (`cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, `karpenter.sh/do-not-disrupt: "true"`)
   — without them the bridge pod, alone on its own node, is fair game for GKE's node consolidation mid-run.
   Only the chisel server's *data* ports, the ones the caller names, are on the Service, each a Service port named `p<port>` (here the worker stream's and the session database's);
   its control port is never exposed by the Service or the cluster network, reachable only through `kubectl port-forward` under the operator context.

2. The devbox holds a `kubectl port-forward` to the bridge pod's control port, and a `chisel` client
   — built from pinned source (`go install github.com/jpillora/chisel@v1.11.8`) into the run's scratch directory, never installed system-wide
   — asks the server, over that port-forward, to open one reverse listener per named port, each proxying back to 127.0.0.1 on the devbox, where the caller's services already bind (here the worker stream listener and the scratch Postgres).
   The harness waits for every listener's `tun: proxy#R:<port>=>` line in the bridge pod's log before any pod under test is started.

3. **A dropped `kubectl port-forward` is recovered, not fatal**:
   the watchdog that polls both processes every 5s restarts a dead port-forward itself, on the same local port, so the chisel client's own bounded reconnect (`--max-retry-count 30 --max-retry-interval 2s`, finite rather than chisel's default of forever) can pick the tunnel back up without reconfiguring anything.
   Only two things still send the script itself `SIGTERM`, failing the run loudly:
   a port-forward that cannot be restarted within 60s of dropping, or the chisel client exiting because its own retry budget is exhausted.
   On either, the watchdog prints the bridge pod's last events, read with the operator context (its node's when the pod's are gone), so a preemption or an eviction is named with what caused it, then calls the caller's `kill_harness`, which stops what the run drives (here the Go test process;
   in the Claude Code sandbox proof, its daemon), and signals the script, whose `EXIT` trap tears the run down at once.
   The Claude Code sandbox proof then ends with `FAIL bridge: <reason>; the bridge pod <name>: <its events>`, whatever check was running.
   Every command on that path is guarded, since the watchdog runs under the caller's `errexit`:
   a failing `kill` of a port-forward already gone once ended the watchdog before it signalled, and the run failed minutes later at an unrelated check (2026-10-26).

4. Pods dial `tcp://bridge-<project>.legion.svc.cluster.local:<port>` for the worker stream and the same host at the session-database port
   — the advertised host (`LEGION_E2E_STREAM_ADVERTISE_HOST`, internal to the harness) the Go runtime hands every launch, distinct from the host its own listener binds (`LEGION_E2E_STREAM_HOST`, loopback in this mode).

5. **Teardown** (`bridge_stop`, the first step of `teardown_sequence`, the one function both a passing run's own flow and `cleanup`'s fallback call, so it always runs before `namespace_clean` takes its snapshot):
   stops the watchdog, the chisel client and the port-forward, then deletes the bridge's auth Secret, pod and Service by their one exact name
   — never by broader selection, the same discipline [`lib/namespace-rig.sh`](#libnamespace-rigsh) holds every other object the run creates to.

Each item below names an input and its default, then what it means.

- `LEGION_E2E_RUNTIME_CONTEXT` — required

  the kubeconfig context of the Legion daemon's restricted identity

- `LEGION_E2E_RUNTIME_KUBECONFIG` — `~/.kube/legion-daemon-production`

  the kubeconfig file holding that context, kept apart from the devbox's own

- `LEGION_E2E_RUNTIME_IDENTITY_KIND` — required

  `aws-iam-role` (an assumed IAM role mapped to RBAC group `legion-daemon`, EKS's shape) or `kubernetes-service-account` (a plain `system:serviceaccount:<namespace>:legion-daemon` with no such mapping, GKE's shape);
  `identity`'s assertions and a `network path` failure's diagnostics branch on it

- `LEGION_E2E_PLATFORM` — required

  `eks` or `gke-autopilot`: the cluster's own platform, independent of identity and pod reachability.
  Every platform-specific relaxation in the Go harness (the gVisor cpu floor, the ephemeral-storage clamp, the extended-duration-pods affinity, the cgroup cpu quota check in place of `nproc`) keys off this field alone

- `LEGION_E2E_OPERATOR_CONTEXT` — `production`

  the devbox's admin context, for operator steps only

- `LEGION_E2E_IMAGE` — required

  the worker image under test, by digest: a `worker-image.yaml` build of the branch under test (ci.yaml's `worker-image` job on its pull request, or a dispatched run)

- `LEGION_E2E_POD_REACHABILITY` — required

  `aws-private-ip` (the devbox's private address, directly routable) or `bridge` (a reverse tunnel through a scratch pod+Service of the run's own, for a cluster whose pods cannot reach the devbox at all;
  [above](#the-bridge-legion_e2e_pod_reachabilitybridge))

- `LEGION_E2E_MODEL_ROUTE` — required

  `gateway` (a model gateway, today's shape) or `key-file` (no gateway: `ANTHROPIC_API_KEY` reaches the agent as a provider key)

- `LEGION_E2E_STORAGE_CLASS` — required

  the issue volumes' StorageClass — AWS's `gp2`, GKE's `standard-rwo`, or whatever else the cluster under test defaults to;
  the cluster has no default of its own to fall back on

- `LEGION_E2E_POD_SERVICE_ACCOUNT` — required

  the ServiceAccount the deployment's pods run as, put in place of the `${POD_SERVICE_ACCOUNT}` placeholder in the run's copy of the operator route's `pod.yml` or `pod-key-file.yml`;
  checked by [`lib/pod-service-account.sh`](#libpod-service-accountsh)

- `LEGION_E2E_MODEL_GATEWAY_URL` — required under `LEGION_E2E_MODEL_ROUTE=gateway`, unused under `key-file`

  the model gateway's Anthropic endpoint, the `baseUrl` the run's copy of the fixture's `models.yml` names;
  checked by [`lib/model-gateway-url.sh`](#libmodel-gateway-urlsh)

- `LEGION_E2E_MODEL_GATEWAY_AUDIENCE` — required under `LEGION_E2E_MODEL_ROUTE=gateway`, unused under `key-file`

  the audience the model gateway accepts on a worker's projected ServiceAccount token, put in place of the `${MODEL_TOKEN_AUDIENCE}` placeholder in the run's copy of the operator route's `pod.yml`;
  checked by [`lib/model-gateway-audience.sh`](#libmodel-gateway-audiencesh)

- `LEGION_E2E_WORKER_STREAM_PORT` — `13373`

  the port the harness binds for the worker stream;
  the same name and default Stage 4b reads for its own worker-stream port, so two runs
  — two Stage 4a's, or a Stage 4a and a Stage 4b — collide on it by default and need distinct values to run at once

- `LEGION_E2E_SESSION_DB_PORT` — required

  a port the scratch session database listens on, reachable everywhere the worker-stream port is (under `aws-private-ip`, one the devbox's security group admits from the Legion nodes;
  under `bridge`, forwarded through the same tunnel); refused when it is not a number, is the worker stream's port, or is taken

- `LEGION_E2E_REPO_SECOND_OWNER` — required

  `<owner>/<name>`, a repository under an owner other than `sjawhar` on which both Legion Apps are installed, where `second-owner` provisions an issue;
  refused when unset, not `<owner>/<name>`, or under `sjawhar`.
  Nothing is pushed to it

- `LEGION_E2E_PREVIOUS_IMAGE` — required

  a worker image, by digest, built from a commit of `main` at daemon API contract 37 (the pod-owned disk, whose harness records each claim's session for the fixture) or 38 (the blocked issues, the same harness) and before one container (its issue pods run six role containers) that this checkout contains;
  refused when not pinned by digest, when its `org.opencontainers.image.revision` is a commit `origin/main` or this checkout does not contain, when that commit already runs one container, or when the daemon API contract `scripts/daemon-contract.sh <rev>` prints for that commit is neither 37 nor 38.
  `previous-layout` builds that commit's own harness and runs it on the image

- `LEGION_E2E_IMPLEMENT_APP_ID` — the default pair's implement App

  the App's numeric id, which GitHub's `GET /apps/<slug>` must answer under the App's token ([`lib/github-apps.sh`](#libgithub-appssh))

- `LEGION_E2E_IMPLEMENT_APP_SECRET` — the default pair's implement App secret

  the agent-tier secrets broker github-app secret the `agent-secrets` client releases that App's installation tokens from;
  `prerequisites` proves it is that id's App, and the harness mints the App's installation tokens from it

- `STAGE4A_FROM` — unset

  a development entry point: any check after `identity` except `stale-incarnation`, which rides `kill-role-init`'s relaunch;
  the harness refuses any other name at `identity`, before it creates anything.
  `identity` always runs; the checks before the entry point are skipped, and each later check first puts the claims it needs where the full run would have left them, through the same runtime calls
  — `STAGE4A_FROM=pod-update` launches that checkpoint's own issue pod and runs the update round in it, and `STAGE4A_FROM=pod-update-fleet` launches both of its issue pods and runs a round in each, as every other entry point does for its own claims.
  A run that reaches `cache-lost-volume`, `pod-update` or `pod-update-fleet`, entered there or before it, pushes that checkpoint's own branch to the run's repository
  — one per issue, so two for `pod-update-fleet` — and deletes each again when the run ends.
  The run ends `stage 4a e2e: every check from <check> passed — a development run, never the proof`, and is never cited as the proof

- `STAGE4A_EVIDENCE_DIR` — a fresh `/tmp/legion-e2e4a-evidence.XXXXXXXX`

  kept on every outcome and printed at exit:
  `transcript.log` (the whole run), `runtime.log` (the runtime's and the listener's JSON log lines), and the two namespace snapshots

- `LEGION_E2E_AGENT_SECRETS_URL` — unset (the `secrets-*` checks report `SKIPPED-BLOCKED`)

  the agent-secrets broker the run enrolls pods with
  — the **production** broker (Plan D, the broker design's AWS deployment plan), never a development slot (below).
  The `secrets-*` checks run only when this input, `LEGION_E2E_AGENT_SECRETS_ACCOUNT` and `LEGION_E2E_AGENT_SECRETS_AUTO_SHA256` are all set, and each one of them left unset holds every `secrets-*` check at `SKIPPED-BLOCKED`.
  The stage is unattended: `secrets-approval-ask` makes one request for `LEGION_E2E_APPROVAL`, asserts the approver the broker names for it is that secret's single owner and not the shared marker `anyone`, and then cancels its own request, so no card waits on a person and none is left behind.
  The run's own broker login asks no one either: it logs in as the daemon does, with a token for `LEGION_E2E_AGENT_SECRETS_ACCOUNT`

- `LEGION_E2E_AGENT_SECRETS_ACCOUNT` — unset

  `<namespace>/<name>` of a ServiceAccount of the proof's own that the production broker's `BROKER_SERVICE_LOGINS` lets log in as `legion-daemon` and that no pod runs as, never the production daemon's:
  each account holds one launcher credential, which every login moves to its own key, so a run logging in as a running daemon's account would take that daemon's credential, and the two would trade it for the whole run.
  The script refuses an account any pod in its namespace runs as, naming the pods.
  It mints an hour-long token for the account with the operator context (`kubectl create token … --audience <audience> --duration 1h`;
  the broker refuses a longer one) into an owner-only file it never prints, and mints it again every half hour while the run lasts;
  the harness logs in with that token, reading the file afresh at each login, as a daemon off the cluster does; no person approves it.
  The audience is the one the namespace's daemons enroll their pods for, read through the operator context from each ConfigMap's `legion.yaml` ([`lib/broker-audience.ts`](#libbroker-audiencets)), and the harness enrolls the run's pods for the same one:
  so the run proves enrollment against the broker the deployment enrolls with.
  With this or any other `LEGION_E2E_AGENT_SECRETS_*` input unset, the harness starts no login and every `secrets-*` check reports `SKIPPED-BLOCKED`;
  a refused login blocks them with the broker's answer, never fails the stage

- `LEGION_E2E_AGENT_SECRETS_AUTO_SHA256` — unset

  the `sha256sum` of the dummy value Sami seeded into the production broker's secret store for `LEGION_E2E_AUTO` (`owner=shared`, `tier=agent`:
  every session and pod gets it automatically) — the harness never sees the value itself, only its hash

- `LEGION_E2E_AGENT_SECRETS_BIN` — `$work/agent-secrets` (built by the script; not read from the environment)

  the checkout's `agent-secrets` CLI (`packages/envoy/cmd/cipher`), run directly from the devbox for the `secrets-old-uid-and-revocation` check's before/after-revocation reads

**Why the production broker, with dummy secrets, and not a development slot.**
A dispatch-project development slot cannot host this proof, for three reasons Plan D established:
its broker verifies tokens of the *staging* cluster's issuer, and the pods this harness launches carry the production cluster's;
it lives in the staging VPC and cannot reach production Dispatch;
and it may not run a Dispatch of its own (the GitHub App's credentials cannot cross accounts), so no person could sign in to decide a credential record there.
Instead the proof runs against the **production broker** with two throwaway secrets in its namespace, tagged (`LEGION_E2E_AUTO`:
`owner=shared`, `tier=agent`, granted automatically to every pod;
`LEGION_E2E_APPROVAL`: `tier=human` under a single owner no person holds, so a request for it stays pending on that owner's page alone and on no signed-in person's
— a pod has no operator, and the broker's policy names no issue assignee;
Sami's values seeded after Plan D's apply, its owner retagged away from `shared` for INFRA-1665)
— "before any real secret moves" is exactly this state, and it is what spec Acceptance 2's "a live worker pod on a development slot" means here.

Two identities, so the runtime is proven under exactly the RBAC it ships with.
The runtime and the harness's own reads use the restricted one;
the admin context only runs what an operator does beside the daemon
— `kubectl exec`, PVC phases, the pod uid cross-checks, a Secret's boot token (hashed in process, never printed), the namespace list, and, on a network-path failure, the diagnostic that identity kind calls for:
under `aws-iam-role`, the node the pod ran on and its EC2NodeClass's security groups (Karpenter's CRD, meaningless off AWS);
under `kubernetes-service-account` (GKE), the reverse-tunnel bridge's own processes and pod log instead
— [`lib/bridge-tunnel.sh`](#libbridge-tunnelsh)'s `chisel` client and `kubectl port-forward`, since there is no node mapping to read.
Every evidence line names which one observed it (`[runtime]`, `[operator]`, or `[harness]` for the listener and its resolver).

The harness hosts the worker stream itself, bound at `LEGION_E2E_STREAM_HOST` (the devbox's private address from instance metadata under `aws-private-ip`, or loopback under `bridge`) and advertised to pods at `LEGION_E2E_STREAM_ADVERTISE_HOST` (the same address under `aws-private-ip`;
the bridge's ClusterIP Service DNS name under `bridge`) and port `LEGION_E2E_WORKER_STREAM_PORT` (default 13373)
— within the devbox's admitted range ([Port admission](#port-admission)) under `aws-private-ip`;
the bridge's own tunnel in `bridge` mode, so no devbox port needs admitting from the cluster — and refuses to start while anything holds it, naming the holder.
Its resolver accepts only each claim's current generation and records every hello with the claim, the generation, and the hash of the token presented.
The pods run a stub agent under the real Go shim:
it appends its pod's uid to a marker file on the pod's own disk and sleeps, so the runtime's whole path runs with no model and no provider key.
That marker proves a role's identity within one pod and nothing across pods
— the disk dies with the pod, so a replacement starts with an empty one — and continuity across a pod is read from the session table instead.
The runtime's settings: a 5-minute boot timeout, 3 registration intervals, a 15-second termination grace, a 10-second probe interval, storage class `LEGION_E2E_STORAGE_CLASS` (AWS's `gp2`, GKE's `standard-rwo`), a 20Gi issue volume, the daemon's default reservations with the issue pod's overridden field by field (`liveIssueOverride`:
2500m CPU and 4 GiB, request equal to limit, and a 10Gi ephemeral-storage limit and request), as a deployment's `runtime.kubernetes.resources.issue` does, the controller's pod at the defaults, and no scheduling, so no pod selects or tolerates anything of a node pool:
no pod asks for or keeps off another pod's node.

The checks, in order, each printing what it observed and then `CHECK <name>: PASS`:

Each item below names a check, then what it does and what it requires.

- `identity`

  refuses to start unless the runtime context is set and authenticates as someone other than the operator;
  under `LEGION_E2E_RUNTIME_IDENTITY_KIND=aws-iam-role` a SelfSubjectReview shows the assumed `…legion-daemon` role in group `legion-daemon`, and under `=kubernetes-service-account` the bare `system:serviceaccount:<namespace>:legion-daemon` identity with no such mapping;
  `list secrets -n legion` is 403; a SelfSubjectRulesReview (`can-i --list`) in every namespace finds no grant beyond the plan's and the repository cache's Service reads (`services` list, watch in `legion`);
  access reviews, which reach the cluster's webhook authorizer that a rules review cannot enumerate, deny every kind of impersonation, `serviceaccounts/token`, pod create and exec, secret list and create, PVC get, nodes, RBAC create/update/patch/escalate/bind, and Sandboxes outside `legion`, beside three positive controls, one of them `watch services` in `legion`

- `installed`

  `CheckInstalled` with production's `InstallRef` passes under the `resourceNames` grants

- `boot-refusal-negative`

  `CheckInstalled` naming `legion-no-such-controller` refuses, naming that Deployment and the 403 the `resourceNames` grant answers, without blaming the CRD

- `image-probe`

  `ProbeImage` on the image under test, with the daemon's own probe command (`--role-references` with the checkout's role prompts' references, and `--provider-env-dir`, the run having a provider key), its probe pod carrying the operator's pod, passes;
  its log confirms `daemon-api-version` equal to the daemon's contract, `agent-models=resolved` (every task agent the prompts dispatch resolved its model under the operator's pod) and `capabilities=checked` (every image-site capability of the list every worker is held to present, the table printed before the OK line), and the report carries the `model-fallback=<on|off>` mark the pod read;
  the probe pod, read while the probe runs, carries one container whose cpu and memory request equals its limit and equals the probe's own reservation (`probeReservation()`, 500m and 1Gi over a 5Gi disk bound and a 1Gi disk request, the one the daemon's `imageProbe` hands it and no issue pod's share), `status.qosClass` `Guaranteed` and no affinity, and the same pod with its cpu limit raised past its request is refused by the reservation rule naming the container (the negative control); and the probe Sandbox is deleted

- `image-probe-negative`

  with `modelRoles.oracle` removed from the run's ConfigMap, `ProbeImage` on the same image is refused naming `task agent oracle` and `role oracle is not configured`;
  the ConfigMap is restored before the check ends, so every later check boots on it

- `image-probe-capability-negative`

  on a second runtime built from the run's Options with `PUPPETEER_EXECUTABLE_PATH=/nonexistent/chromium` added to the operator's pod env (the shared runtime's pod untouched), `ProbeImage` on the same image is refused naming `capability browser is missing`:
  the probe runs the browser the variable names as Oh My Pi would, so a wrong value in an operator's pod env is caught at boot; the probe Sandbox is deleted

- `image-probe-missing-volume-negative`

  on a second runtime built from the run's Options with a volume `operator-missing`, from ConfigMap `<operator ConfigMap>-missing`, which does not exist, added to the operator's pod volumes and mounted at `/etc/legion-operator-missing` (the shared runtime's pod untouched), `ProbeImage` on the same image is refused naming `cannot mount volume "operator-missing"`, `ConfigMap "<name>"` and the kubelet's `configmap "<name>" not found`, within 45 s of the probe pod's `PodScheduled` transition (two 15 s event rechecks and slack for the poll's tick and the kubelet's first volume sync;
  the noted durations show how soon after scheduling it came) and with no retry (no `never completed within its retry budget`):
  a FailedMount for an operator volume whose object is missing is read on the first event read after the kubelet records it, not waited out to the budget; the probe Sandbox is deleted

- `root-ready`

  Spawn of the root: its Sandbox Ready, the returned locator's `podUid`, container (`roles`) and
  process incarnation, the init log (`pods/log`) carrying `workspace-init: /legion/workspaces/sjawhar/legion-smoke/s4a-1 on legion/S4A-1`, and a hello registered at generation 1 with that generation's token.
  The root is the run's first issue pod, so its launch makes the repository cache Sandbox
  (`legion-<project>-cache-<owner>-<repo>-<hash>`, recorded for teardown first).
  Once the cache is Ready, the root's provision log carries `workspace-init: <n> bytes from the
  repository cache http://<cache>.<namespace>.svc:8418 in <d>, its history verified in <d>; <m>
  bytes from GitHub for the delta (<k> refs)`, with `<m>` under 1 MiB.

- `gvisor`

  `uname -r` in the root pod is gVisor's emulated kernel (`…-gvisor`), not the node's, and the pod's `runtimeClassName` is `gvisor`

- `resources`

  the root pod's one `roles` container and its init container each reserve the issue pod's one reservation, `runtime.kubernetes.resources.issue` as the rig sets it (`liveIssueOverride`:
  2500m CPU, 4Gi of memory, and ephemeral-storage 10Gi as both request and limit), cpu and memory with request equal to limit, so the pod is `Guaranteed`;
  it carries no affinity but GKE Autopilot's own extended-duration one under `LEGION_E2E_PLATFORM=gke-autopilot`;
  `/proc/meminfo`'s `MemTotal` inside the pod is within 3 % of the `roles` container's memory limit on both platforms, the pod cgroup's own limit as gVisor sizes the sandbox;
  on AWS `nproc` inside the pod is max(2, ⌈cpu⌉), gVisor taking the cpu count there from the pod's own cgroup;
  on GKE Autopilot's container-optimized compute platform the check reads the pod's cgroup cpu quota directly instead (`/sys/fs/cgroup/cpu/cpu.cfs_quota_us` and `cpu.cfs_period_us`, identical in every container of the pod) and asserts it is Σ cpu limits, since a sandboxed pod there reads `nproc` 2 whatever it reserves (measured 2026-11-05 at 2, 2.5, 3, 4 and 6 CPU, each on an 8-vCPU node, dispatch://INFRA-928/artifact/measurements-2026-11-05-md)

- `operator-token`

  the root pod runs as the fixture's ServiceAccount with `automountServiceAccountToken: false` and no API server token, in every mode;
  under `LEGION_E2E_MODEL_ROUTE=gateway` the fixture's one projected token, at its mount, is also checked
  — a JWT for the fixture's audience, subject the pod's ServiceAccount, and exactly the fixture's lifetime, read into the harness's memory and only its claims printed.
  Under `=key-file`, only that one projected-token check is skipped:
  `pod-key-file.yml` mounts no projected token, there being no gateway to authenticate to, and the check still passes

- `pod-baseline`

  the stub agent the root's shim started (read from `/proc/<pid>/environ`) has `PI_CONFIG_FILES` = the operator's overlays alone, exactly as the pod carries them, since Legion writes no overlay of its own;
  `PI_CONFIG_DIR=.omp`, `OMP_SESSION_STORAGE=sql` with `OMP_SESSION_SQL_DSN_FILE` naming the session database's URL file (no pod keeps a session on its disk, which dies with it), `XDG_STATE_HOME=/legion/scratch/state/architect` (the root claim's role:
  the state home is the one directory of the issue's scratch a role has to itself, so Oh My Pi's browser broker lock, an abstract unix socket named from a path under the state root, is one name per container of the pod rather than one across it), `TMPDIR=/legion/scratch/tmp` (the issue's own temporary directory, the one every role of the pod is told:
  the runtime names it, so an agent falling back to the image's `/tmp` is the regression this value catches), and the operator's other variables;
  neither `OTEL_SDK_DISABLED` nor `PI_AUTO_QA` (no baseline sets them);
  `/legion/scratch/state/architect/omp/profiles/legion` is a directory in the root's container (the shim makes it before Oh My Pi starts;
  Oh My Pi reads the state home only where it already exists);
  `/legion/scratch/tmp`, the agent's `TMPDIR`, is a directory in the root's container too, made by the shim before Oh My Pi started, since nothing else creates the temporary directory a role is told;
  the shim itself (the agent's parent `legion worker-shim`;
  the container's PID 1 is its `legion launcher`) has the operator's `PI_CONFIG_FILES` alone;
  and the image's `omp config get`, run under the agent's environment in a repository whose `.omp/config.yml` sets it, reads `compaction.remoteEndpoint` as the repository set it, and with an operator overlay setting the endpoint named after the agent's overlays reads the operator's endpoint

- `setup-ran`

  the shared runtime's `runtime.kubernetes.setup` runs before every successful role stub agent:
  each record in the issue marker precedes that role's own `<role>:<pod uid>/<generation>` record;
  it ran in the agent's resolved working directory, as the pod's configured uid, and its parent pid became the agent through the wrapper's later `exec`.
  Every git the setup runs starts under `env -i` with an allowlist alone:
  the role's `PATH` and `LEGION_GH_OWNERS_DIR` (the one variable `legion git-credential` reads for an owner the bundle holds a directory for, sjawhar's here), its `GIT_CONFIG_COUNT/KEY/VALUE` entries, an empty temporary `HOME`, `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0` and `LC_ALL=C`, so no `GIT_CONFIG`, `GIT_DIR`, askpass, token, locale or other variable of the role's environment reaches it.
  `git ls-remote https://github.com/sjawhar/legion-smoke HEAD` succeeds from a fresh empty directory (`mktemp -d`, recorded as `git_from` and removed when the setup exits) outside the issue clone, with `GIT_CEILING_DIRECTORIES` at that directory's parent, so a `.git` above it (an operator's volume at `/tmp`, or one an earlier generation's agent wrote) cannot rewrite or authenticate either call.
  The same ls-remote with every command-scope helper value emptied, the negative control, must be refused for want of a credential:
  git's own `fatal: could not read Username for '<url>': terminal prompts disabled` (or `Password`, when it already has a username), as the whole of its stderr, since a remote's error message reaches stderr after git's own `fatal: remote error:` line and could otherwise supply that text.
  Since legion-smoke is private, that refusal is what proves the success came from the role's helper.
  The record names the control `ok`, `refused` or `failed`, and for `failed` its exit status and first stderr line with control characters removed and any GitHub token, JWT or URL user info replaced by `***`.
  The check refuses a `git_from` that is not absolute or lies in the setup's directory, and one still present in the pod after the setup exited.
  A control that succeeded fails the check as a repository that needs no helper, and one that failed any other way (no DNS, a GitHub error, its 60-second timeout) fails it as `the negative control failed for another reason: <that line>`, so an outage reads as an outage.
  From the agent's directory, the issue clone, the setup reads every `credential.*.helper` key with `git config -z`, so a newline in a value cannot forge a record, in git's read order, as git runs them for one github.com request.
  An empty `credential.helper` or `credential.https://github.com.helper` resets the list;
  any other helper key, which git applies to github.com under several URL forms, counts as an entry.
  It classifies the list as `expected` when it is exactly one command-scope `!legion git-credential`, `other` otherwise, and records only the classification, the nonempty-helper count, the list's length after the last reset and the record count, never helper text or a token.
  Stage 4a builds `sandbox.Options` directly, so the `runtime.kubernetes.setup` configuration-to-Options boundary is held by `TestKubernetesSetupReachesTheSandboxRuntime`

- `setup-negative`

  a second runtime built from the run's Options but with setup `[/bin/sh, -c, exit 7]` launches throwaway issue `S4A-8`.
  Its shim hello registers before it spawns any child;
  then the role is observed `Gone` with exit code 7, the agent's stub marker is absent, and the `roles` container's log carries, behind the role's prefix, `legion setup: runtime.kubernetes.setup exited 7; not starting Oh My Pi`.
  The check deletes the throwaway Sandbox, and its pod's own disk goes with its pod

- `provider-key`

  the stub agent's environment (`/proc/<pid>/environ`) carries `STAGE4A_PROVIDER_KEY` equal to the run's providers Secret's `stage4a` key, read back through the admin context and never printed;
  the shim's (the agent's parent) carries no such variable

- `adopt-working-copy`

  `AdoptWorkingCopy` with the implement App's bot identity; `jj log -r @ -T author` in `$LEGION_WORKSPACE` shows it

- `worker-shares-issue-pod`

  a second role of the issue starts in the root issue's existing pod:
  the same `podUid`, the locator's container `roles` for both roles, and the root's init-container identities unchanged (no init container runs again)

- `secrets-two-roles-enrolled`

  the root and worker share one actual pod UID but each hello enrolls under its own role-generation slot;
  each role has a private 0600 `key.pem` and enrollment id and the two ids differ, while one projected token for the broker's audience remains shared by the pod

- `secrets-automatic-grant`

  the root's `agent-secrets LEGION_E2E_AUTO -- …` runs with the automatic secret's value (proven by its sha256 against the operator's `LEGION_E2E_AGENT_SECRETS_AUTO_SHA256`, never the value itself);
  the root's and the worker's separate `request`s each grant, with two distinct grant ids

- `secrets-cross-pod-negative`

  the worker cannot touch the root's request or grant
  — reading the request (GET /v1/requests/{id}) or revoking the grant (POST /v1/grants/{id}/revoke) is 403 `NOT_YOURS`, and the root's grant still works after the attempt
  — nor use its own key beside the root's enrollment id (401 `PROOF_INVALID`: the proof's thumbprint is not the enrollment's)

- `secrets-copied-token-negative`

  the root pod's projected token presented for another pod UID is refused 403 `POD_IDENTITY_MISMATCH`;
  sharing that token inside its one issue pod does not prove a different pod

- `secrets-self-enroll-negative`

  from inside the root's pod, an enrollment attempt without the daemon's launcher proof is refused and the pod's enrollment (`agent-secrets self`) is unchanged after

- `secrets-approval-ask`

  a request for the approval-gated secret comes back pending with a credential-request record id (decision 16:
  the secret's owner and tier pick the approver at request time, naming no issue);
  the approver the broker names for it is `LEGION_E2E_APPROVAL`'s single owner, not the shared marker `anyone`, so the card is on that one owner's page and not on every signed-in person's, and the check's evidence line names the approver it read;
  the harness then cancels its own request (`agent-secrets cancel <request id>`) and reads the request back `cancelled`
  — unattended, waiting on nobody and leaving no pending card behind

- `suspend`

  Suspend of the worker: when it returns the runtime's watch no longer holds that claim and its old locator probes `Gone`;
  the shared Sandbox stays `Running`, the pod UID and root role stay alive, nothing answers to the Sandbox-owned claim name an issue's volume had before this release (`issue-<sandbox>`), and the pod's own disk (`<pod>-issue`) is `Bound` and owned by that pod
  — a role's stop takes neither the pod nor its disk

- `role-isolation`

  a second role starts as a process of its own namespaces in the same `roles` container.
  Entered as its agent sees the pod (`nsenter -t <its role-init> -U -m -p -i`, then the shim's `-U`), it reads its own gh bundle at `/var/run/legion/gh`, finds `/var/run/legion/roles` empty (no sibling's gh, private or agent-secrets directory, and no launcher token, its own neither), and its `/proc` lists only its own role-init (PID 1), shim and agent, not the root's; it stops while the root stays Alive.
  That a role cannot signal a sibling is proven by `internal/launcher`'s role-init tests (`TestRoleInit*`, "signal-outside"), not live

- `resume`

  Resume of the first worker: a new process incarnation and hello generation in the unchanged shared pod;
  the marker holds exactly the old and new process incarnations

- `stale-plugin-install`

  a Resume the harness marks as installing a stale-plugin pair (LEGION-164), naming the checkout's own packed `@sjawhar/pi-legion` and `@sjawhar/pi-envoy` tarballs `kubectl cp`'d into the worker's pod:
  the pod's uid and creation time are unchanged and its Sandbox is `Running`, the installed pair under `legion-plugins/g<generation>` matches the packed versions and the daemon's contract, and the shim's own `/proc/<pid>/cmdline` (the one process of the launch chain the agent's own execs never touch) carries `--extension` for both installed roots in place of the image's.
  Negative control: naming the published `@sjawhar/pi-legion@9.6.1` by exact version
  — no tarball of its own, installed from the registry inside the pod, so this proves the version→package mapping (LEGION-164:
  a bare version reaches `bun add` as `@sjawhar/pi-legion@9.6.1`, never a bare dist-tag) end to end too
  — a second Resume installs it (contract 23) but the wrapper's own check ends the child before `exec`, the runtime observes it `Gone`, the pod is still the same uid, and the first generation's own install directory is gone, replaced by the second's

- `same-agent-negative`

  a Resume naming a session the table lacks is refused by the role launcher before any child runs (`resume session <path>: the session table holds no such session`), observed as gone;
  the shared pod remains available, then a correct resume writes the second marker and never the refused process.
  A file on the pod's disk decides nothing either way: the launcher never looks there

- `kill-role-init`

  the operator SIGKILLs the worker's role-init from the `roles` container (the container's PID 1, the launcher, serves every role, so it is never killed):
  the runtime reports `Gone` from the launcher's report of that generation's exit (killed by a signal), no process of the worker's PID namespace is left, the root stays Alive in the same pod, and `Resume(prev=dead)` starts a new generation in that pod with the Sandbox generation unchanged;
  the pod's own disk is the same claim at the same uid — only one role's processes died, so neither the pod nor its disk went

- `stale-incarnation`

  across that relaunch, every observation carrying the new process is alive or uncertain, the gone carried the old process, and `Suspend(old)` leaves the Sandbox `Running` on the same pod

- `secrets-old-uid-and-revocation`

  a separate issue pod is deleted and resumed to a new pod UID.
  Its copied old key fails after revocation, and a replacement's identity under the old UID is refused 403 `POD_IDENTITY_MISMATCH`

- `respawn-before-register`

  a role spawned on a token the resolver withholds, stopped before any hello, starts again in its existing issue pod at generation 2 and registers only that second token

- `independent-provision`

  a new tree's root and its child spawned at once each get an issue pod of their own:
  each init log names its own workspace and the branch it started from (`workspace-init: <dir> on legion/<issue> from <default branch>`), each Sandbox owns no volume claim template at all, each pod's own disk is `<pod>-issue`, Bound and owned by that pod, and the two disks' uids differ, each pod's `/legion/repos/github.com/<owner>` holds the clone alone with no lock beside it, each clone's `jj workspace list` names its own issue's workspace and not the other's, the workspace's `@-` is the repository's default-branch head as GitHub names it (`default_branch`, which the harness reads once with the implement App's token), never the literal `main` (`workspace @- <sha> = default_branch <name> @ <sha>`), and each clone passes `git fsck --connectivity-only`.
  Nothing orders the two provisions: each works on its own disk.
  Negative control: each pod's `ls` of the other issue's workspace path answers `No such file or directory`, while the same path exists in that issue's own pod.
  Which node each pod lands on is not checked: no pod asks for or keeps off another's node

- `second-owner`

  an issue on `LEGION_E2E_REPO_SECOND_OWNER`, a repository of another owner, gets an issue pod whose init log names its workspace from that repository's default branch as GitHub names it, whose launch makes that repository's own cache (recorded for the teardown first) and whose `workspace-init` provision reads the cache tar and GitHub delta, and whose agent is told `LEGION_GH_OWNERS_DIR=/var/run/legion/gh` (one directory per owner account its App is installed on, the run's two owners among them), `GH_CONFIG_DIR` its own owner's directory and `LEGION_GH_PATH=/usr/local/bin/gh`.
  Under the agent's own environment its gh, the image's `legion gh` wrapper, answers `gh api repos/sjawhar/legion-smoke --jq .full_name` from sjawhar's directory;
  `git ls-remote` of sjawhar/legion-smoke through the clone's `legion git-credential` helper answers its `HEAD`;
  and the request a `git push` there opens with, `GET https://github.com/sjawhar/legion-smoke.git/info/refs?service=git-receive-pack` sent with the credential that same helper gives for it, answers `200` and an `application/x-git-receive-pack-advertisement`, which is what GitHub answers a token that may write.
  The role of an issue on one owner's repository writes another owner's: what it reaches is the accounts its App is installed on.
  Negative control: the real gh with the issue owner's own directory answers `404` on sjawhar/legion-smoke, which is private to its owner, so the wrapper's pick is what reads it.
  Nothing is pushed to either repository: the advertisement request is the read a push opens with, and writes no ref

- `repository-cache`

  the cache the root's launch made is Ready in the runtime's stores at its Service, `http://<cache>.<namespace>.svc:8418`, which the cluster holds as the controller made it:
  controlled by `Sandbox/<cache>`, selecting `agents.x-k8s.io/sandbox-name-hash` at the hash of the cache's name, and headless (`clusterIP: None`) with no `externalName`, the shape the launch checked;
  inside the cache's pod, `curl localhost:8418/healthz` with no token answers `ready: true` and `defaultBranchOnly: true` for the repository, with bytes and a fetch time no older than its refresh and two minutes, at the commit GitHub named for the default branch at that fetch:
  the branch's head now, or, when another run has merged into the shared repository since, a commit on the branch's first-parent line whose next commit landed after the cache's fetch (less ten seconds), logged;
  and `/tar` answers 401 naming nothing without its token and 200 with the token its container holds, handed to curl on its stdin (`-H @-`), never in a process's argv

- `cache-second-pod`

  another issue pod of the run's repository (`cache-b`, on an issue key of its run's own, `S4A-<n>` with `<n>` the FNV-1a hash of the run's project), launched while the cache is Ready, logs its cache tar and GitHub delta, `<m>` under 1 MiB;
  its clone owns its packs, has no tags and passes `git fsck --connectivity-only`

- `cache-lost-volume`

  with the cache warm, the harness first deletes the `cache-b` branches killed runs left (cache-b's shape, at the harness's own commit, committed more than 4 hours ago, longer than any run lives since the script stops the harness at `-test.timeout 150m`;
  a run by hand with a longer timeout must not share the repository with other runs), then pushes `legion/S4A-<n>`, `cache-b`'s branch, as a commit of its own on the default branch's head, adding `.legion-e2e/S4A-<n>.txt` (GitHub's git data API;
  deleted when the harness ends, and only while it still names that commit, so the run's teardown never deletes a branch the run did not push), checks that commit is neither the default branch's nor the head the cache serves, and checks inside the cache's pod that its clone lacks it (`git cat-file -e`);
  then, with no runtime running, deletes `cache-b`'s Sandbox, which takes its pod and, with the pod, the disk its workspace was on
  — what every stop of an issue now leaves.
  A fresh runtime relaunches `cache-b` into a new Sandbox and a new pod with a disk of its own, whose provision reads the cache again and, while the cache still lacks the commit, brings more than no bytes from GitHub for the delta, whose init log reads `workspace-init: <dir> on legion/S4A-<n> from <default branch>`, whose workspace's `jj log -r @-` is the pushed commit, and whose `.legion-e2e/S4A-<n>.txt` holds the pushed line: the branch is where the work survived

- `re-adopt`

  the listener and runtime closed, a separate issue pod deleted while none runs, then a fresh listener and `sandbox.New` with `ReconcileOrphans(known)`:
  the living claims are alive with their recorded processes and unchanged pods and Sandbox generations, the deleted issue is gone with its recorded process, every living shim says hello again with its current token, and the claim is then resumed into the replacement pod from the session the table holds
  — a new pod uid, a disk of the same name at a new uid owned by that new pod, and a marker on it holding the resumed incarnation alone, the killed pod's disk and marker having gone with it

- `orphan-sweep`

  a running separate issue Sandbox left out of `known` survives a sweep with a 1-hour grace, and a sweep with a 1-second grace while its tree's lifecycle is open;
  once its tree's cleanup is recorded confirmed and the runtime and listener are replaced, a 1-second sweep deletes it, and the swept issue's disk goes with it (`kubectl get pvc <pod>-issue`:
  none) — the Sandbox's delete takes its pod, and the pod takes its own disk.
  The suspended role and every known issue Sandbox survive

- `cleanup-reaps-the-issue`

  the two halves of what a stop leaves, on the run's first issue.
  Release of one worker ends only its role process:
  the shared issue Sandbox stays `Running`, the root role stays Alive, and the pod and its own disk stay as they were.
  Then `CleanupTree` on that tree — the daemon's durable whole-issue effect, which this direct runtime harness calls itself, having no store or outbox
  — deletes every issue Sandbox of the tree and hands none over: the Sandbox is `NotFound`, and the disk the issue's work was on is gone with its pod

- `displaced`

  a launch that replaces an issue pod another role still runs in (LEGION-729):
  its own issue `S4A-6`, whose architect runs when the operator deletes the implementer's launcher Secret (`<sandbox>-implementer-boot`), an operator's fault, as `kill-role-init`'s SIGKILL is.
  The implementer's Spawn then finds the pod no longer binds its launcher and replaces it under the restricted identity:
  a new pod uid, the same Sandbox uid `Running`, and the Sandbox annotated `legion.dev/displaced-pod` with the replaced pod's uid, by the merge patch that set it `Suspended`, which the cluster's admission admits for the daemon's identity.
  The architect's end is observed at its recorded locator as `Gone` or `NotRecordedProcess` with `Displaced` set, the verdict the supervisor resumes charging nothing;
  the architect's Resume, from the session the table holds, starts in the implementer's new pod, registers with its new generation's token and probes Alive.
  The pod that went took its disk with it, so the new pod's is a claim of its own
  — the same name, owned by the new pod, a new uid — and the marker on it holds the resumed incarnation alone, never the replaced one.
  Both roles are then suspended, the new pod kept

- `pod-update`

  an update round over a live issue pod (INFRA-484), on an issue of its own, `S4A-<n>` with `<n>` the FNV-1a hash of the run's project and this checkpoint's name, whose architect and implementer run in that issue's one pod.
  `PodDrift` of the pod their launch just made names nothing, for both of them.
  The operator then patches that Sandbox's pod template (`kubectl patch sandbox <name> --type=json`), replacing the configuration it records its pod was built from (`legion.dev/pod-shape`) with the same shape at a disk a gibibyte larger
  — what no running pod can be changed to carry — and `PodDrift` then names `disk <recorded>, now <configured>` and nothing else, for both workers: the reason the round is opened on.
  Both are tasked, and while only the architect has answered the pod is not replaced:
  over a settle window nothing in it is observed ending, the pod keeps its uid and stays Running, its Sandbox stays `Running`, and both processes probe `Alive`.
  Each worker answers as its own agent in the pod, never as the harness:
  it commits the work it holds in the issue's workspace, pushes it to `legion/S4A-<n>` through the clone's own `legion git-credential` helper, and reports that branch's head, which `git ls-remote` as the same App names on GitHub (the branch is deleted when the run ends, and only while it still names what that push put there).
  With both answers in, `ReplacePod` ends the round:
  each worker's process is observed at its recorded locator as `Gone` or `NotRecordedProcess` with `Displaced` set
  — and never `Gone` without it between its task and its answer, the turn no round may cut — and each resumes from the session the table holds into the one new pod, which reads no drift, where `git ls-remote` as the architect's own App still names the branch at the head the implementer reported: the pushed work outlived the pod that held it.
  Both roles are then suspended, the new pod kept

- `pod-update-fleet`

  one pod-template change drifting every pod of two issues at once (INFRA-419), each issue on a run key of its own (`S4A-<n>`, the FNV-1a hash of the run's project and that checkpoint's name) with an architect and a worker in its own pod.
  Both Sandboxes record the one configuration this runtime builds an issue pod from, and `PodDrift` of both pods names nothing before the change.
  The operator then patches that one moved shape onto both Sandboxes (`legion.dev/pod-shape` at a disk a gibibyte larger, `kubectl patch sandbox <name> --type=json` for each), and `PodDrift` then names `disk <recorded>, now <configured>` and nothing else for all four workers: one change, every pod.
  Each issue's pod is still a round of its own.
  The second issue's two workers answer — each as its own agent in its pod, committing and pushing its work to its own issue's branch through the clone's own `legion git-credential` helper and reporting that branch's head
  — and `ReplacePod` ends that issue's round: its two processes are observed at their recorded locators as `Gone` or `NotRecordedProcess` with `Displaced` set and resume from the session table into its one new pod, which reads no drift.
  The first issue's pod is untouched by that:
  over a settle window nothing in it is observed ending, it keeps its uid and stays Running with its Sandbox `Running`, and both its workers probe `Alive`, its own two having answered nothing.
  They then answer, its pod is replaced in turn into a second new pod, and no worker of either issue — each issue's architect, a root's own claim, among them — was ever observed `Gone` or `NotRecordedProcess` without `Displaced` between its task and its answer: no round cut a turn.
  Each issue's branch still names the head its last worker reported, read as that role's own App from the new pod.
  What a round leaves in an issue's record — a completion it accepts, a park or a wait on a person it never writes — is the daemon's half and `internal/daemon`'s own round tests hold it;
  this checkpoint is the runtime's.
  The four roles are then suspended, the two new pods kept

- `previous-layout`

  with this runtime stopped, the previous release's own Stage 4a harness (built from `git archive` of `LEGION_E2E_PREVIOUS_IMAGE`'s revision (a commit of main at contract 37, the pod-owned disk, or 38, the blocked issues, before one container) with `packages/daemon/internal/runtime/sandbox/testdata/previouslayout/fixture_test.go.txt` added) launches issue `S4A-10`'s architect and tester on `LEGION_E2E_PREVIOUS_IMAGE`, one pod of six role containers, each claim's marker at the root of that pod's own disk and its session recorded in the run's session table;
  their locators are taken over as store migration 0054 rewrites them (container `roles`) and this runtime starts:
  each role's first observation is `StaleAddress` naming the six containers, the architect's Resume replaces the pod with one `roles` container, the tester's old process reads `Displaced` (uncharged) and resumes into the same new pod, each from the session the table holds, and each role is charged exactly one new generation, registers once at it, and its marker on the new pod's own disk holds the resumed incarnation alone, a later one than the previous incarnation the fixture recorded
  — the old pod's disk, and its line, went with that pod

- `postgres-resume`

  the run keeps every session in the scratch database, and a new tree's root spawned under that runtime registers with `OMP_SESSION_STORAGE=sql`, `OMP_SESSION_SQL_DSN_FILE=/var/run/legion/providers/OMP_SESSION_SQL_DSN` and `LEGION_WORKSPACE_RECREATED=false` in its agent's environment, and never the URL.
  The harness writes this one role's session into the table itself, as `legion sessions import` copies one whose disk is gone, at a path the pod's disk holds no file at, dated an hour before the pod's workspace was created.
  Suspended, the root's Resume naming a path the table lacks is refused by its launcher with `the session table holds no such session` and registers nothing;
  its Resume from the copied path registers that generation's token, so the launcher found the session in the table through the pod's URL file, and the agent's environment (`LEGION_WORKSPACE_RECREATED=true`) says the workspace was recreated since the session was last written

- `issue-suspend-resume`

  the whole of the change on an issue of its own:
  its role runs, its session is in the table, and `SuspendIssue` closes it as the daemon's durable close effect does
  — the Sandbox `Suspended`, its pod waited out, then the Sandbox deleted with the six role Secrets it owned.
  Nothing of the issue is left: `get sandbox` is `NotFound` and `get pvc <pod>-issue` answers none.
  The resume that follows is a launch from nothing:
  a new Sandbox, a new pod, and that pod's own disk under the same name with a new uid and the new pod as its owner, the agent carrying on from the table with `LEGION_WORKSPACE_RECREATED=true` and a marker holding its resumed incarnation alone

- `namespace-clean`

  the script's last step, after the teardown and outside the harness:
  the run's own Sandboxes, Secrets, PVCs, pods and ConfigMaps are exactly the snapshot taken before the run:
  those labelled with its project, and those with no project label whose name carries the run's label, as written or as a claim token carries it, which the teardown's label selector would leave behind.
  Another system's objects in the shared namespace, labelled or not, are not the run's and are not compared

Everything the run creates carries the project label `s4a-<UTC timestamp>-<4 hex>`, and the claim tokens carry the same value without its dashes.
The harness appends each Sandbox's name to a record before the Sandbox can exist.
On any exit the `EXIT` trap runs [`lib/namespace-rig.sh`](#libnamespace-rigsh)'s teardown:
it refuses to act on a project without the `s4a-` prefix, deletes every recorded Sandbox by its exact name and then the Sandboxes labelled with that exact project (never by label existence), the run's ConfigMap by the same label and its providers Secret by name, waits for the owned Secrets, pods and PVCs to follow, deletes by the same exact label any Secret or PVC still left after 90 listings, and runs `namespace-clean` when the harness did not get to it.
Nothing outside `legion` is touched.

What the run had to learn about production (AWS, `LEGION_E2E_RUNTIME_IDENTITY_KIND=aws-iam-role`):

- **Nothing ties a pod to a node.**
  Every issue pod owns its volume and carries no affinity, so the scheduler bin-packs it wherever a node of the cluster has room for its reservation, and Karpenter adds a node when none has.
  Under the tree-volume layout before LEGION-632 every pod of a tree had to join the node of the tree's first pod, and a `c7a.medium`'s 8 pod slots, 7 of them daemonsets, left no room for a second:
  that is what the `legion` NodePool's floor, `karpenter.k8s.aws/instance-cpu` Gt 3 (set in the cluster's own infrastructure code), was set for while Legion's pods ran on that NodePool.

- gVisor on production reports `4.19.0-gvisor` from `uname -r`.

- The worker image has no `kill` binary; the exec runs the shell's builtin.

What the run had to learn about GKE (`LEGION_E2E_RUNTIME_IDENTITY_KIND=kubernetes-service-account`, a production GKE cluster the daemon deploys into), each confirmed against a real, already-running production issue pod as well as this run's own:

- **gVisor floors a lone small Sandbox's cpu to 500m.**
  A single-container Sandbox (the image probe, 250m configured then) was admitted with its container's cpu request and limit both raised to 500m, request and limit together so it stayed Guaranteed;
  an issue pod, whose one `roles` container already reserves well past that, is admitted at exactly its configured cpu, unchanged.
  The harness floors only the probe's expectation to match (`gvisorCPUFloor`, `live_lifecycle_test.go`).
  The probe now reserves 500m, the floor itself, so the floor raises nothing for it.

- **Every container's ephemeral-storage limit is clamped to its request, and GKE Autopilot caps a whole pod's summed requests at 10Gi regardless.**
  Confirmed live on a bare debug pod and on every container of a real production issue pod:
  each admitted with request = limit = its configured request, whatever higher limit was configured;
  a gVisor-sandboxed pod's ephemeral storage is never burstable here, so the harness checks the request's value in place of the configured limit (`gkeEphemeralStorageClamped`) for the image probe, whose request is the daemon's own fixed value.
  The issue pod's reservation, the rig's `liveIssueOverride`, sets ephemeral-storage 10Gi as both request and limit, so the clamp changes nothing there.
  GKE Autopilot's Warden admission webhook refuses to schedule a pod whose summed ephemeral-storage request passes 10Gi (naming `autogke-pod-limit-constraints`, "higher than the Autopilot maximum of 10Gi";
  seen live when the six role containers of the earlier layout each asked for their own limit, about 110Gi in all).
  With every role in one `roles` container, that cap is the issue pod's one reservation itself:
  `runtime.kubernetes.resources.issue.ephemeral_storage` and its request, at most 10Gi on GKE Autopilot, shared by all six roles.

- **GKE Autopilot adds its own NodeAffinity to every issue pod.**
  Any pod carrying `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` (every issue pod's annotation;
  the image probe omits it) is given a `cloud.google.com/extended-duration-pods` NodeAffinity on admission, protecting it from disruption for up to seven days.
  It is GKE's own addition, not a pod or anti-affinity the pod spec asks for, and still admits the pod to any node whose pool carries that label
  — the reservation rule tolerates exactly this one shape, never any other affinity (`isGKEExtendedDurationAffinity`).

- **A gVisor-sandboxed pod on GKE Autopilot's container-optimized compute platform reads `nproc` 2 whatever it reserves, so `resources` asserts the pod's cgroup cpu quota there instead.**
  Measured 2026-11-05 (dispatch://INFRA-928/artifact/measurements-2026-11-05-md):
  probe pods at 2, 2.5, 3, 4 and 6 CPU, each on an 8-vCPU node, all read `nproc` 2, and the pod's cgroup cpu quota (`/sys/fs/cgroup/cpu/cpu.cfs_quota_us` over `cpu.cfs_period_us`, identically presented by every container, since one gVisor sandbox covers the whole pod) read Σ cpu limits exactly at each of those sizes;
  the probe pods that requested 2, 3, 4 and 6 CPU also read `sched_getaffinity` 2 and `cpuset.cpus` `0-1`.
  A live issue pod at 3 CPU on an 8-vCPU node read the same 2, and so did Go's `runtime.NumCPU` and Python's `os.cpu_count` in it.
  So the count there is neither the pod's own cgroup limit nor the size of the node under it:
  the nodes held 8 vCPU and the pods read 2.
  The earlier reading, 2026-10-17, says the same thing:
  two debug pods summing to 2.5 and to exactly 3.0 cores (one container each at 1 and 2 cores) both reported `nproc=2` on an 8-vCPU node with 7.91 allocatable, while the quota tracked the configured sum exactly in both.
  A pod of the same cluster placed on a node of a named machine series (`cloud.google.com/machine-family`) read `nproc` 3 at a 3-CPU limit, its whole reservation, where max(2, ⌈Σ cpu limits⌉) holds.
  The pod's cgroup cpu quota, read from `/sys/fs/cgroup/cpu/cpu.cfs_quota_us` and `cpu.cfs_period_us`, is what `resources` now asserts on GKE;
  `nproc` is logged, never asserted, there.
  AWS keeps the original `nproc` assertion, proven reliable there.

- **The harness's own direct Postgres connection needs the bind host, not the advertise host.**
  the harness's `writeSession`, which records every claim's session and which `postgres-resume` calls once more of its own, dials the scratch database directly from the devbox;
  under `bridge` mode the pod-facing advertise host is the bridge's cluster-DNS name, which the devbox itself cannot resolve.
  A second DSN file, at the bind host (loopback under `bridge`), is written for the harness alone; pods and the providers Secret still get the original.

- **This script's own `set -e` treats `kill`, `wait` and `kubectl get` succeeding at exactly what they were asked to do as a fatal error, if nothing guards them.**
  The actual cause of every "every `CHECK` passed, then the script exits before teardown runs at all" failure this lane hit (confirmed by `strace -f -e trace=kill,tkill,tgkill,execve`, after a GKE API-consistency theory, this devbox's own tooling, a watchdog race, and a shared process group were each ruled out by direct evidence first):
  three bare statements in `bridge_stop` — `wait PID` for a process it had just killed (which reports 128+15=143, bash's own encoding for "killed by that signal"), a bare `kubectl get` on an object that has just, correctly, become `NotFound`, and `kill PID` on a process already dead (an empty-but-expected race between the watchdog's own exit and `bridge_stop`'s cleanup)
  — each returns a nonzero status at exactly the moment its own job finishes successfully, and `set -e` ends the whole script right there, having nothing to do with an external signal at all.
  Every one of those three needs its own `|| true`;
  a guard around only some of them still fails the same way, intermittently, since which one fires first depends on timing.
  Confirmed in isolation (not just live) with a six-line repro before the final fix:
  a bare `kill $pid; wait $pid` reliably exits 143 printing nothing after it; the same two lines each followed by `|| true` run to completion.

- **A dropped `kubectl port-forward` does not have to end the run.**
  Two full-length runs died outright to a transient drop during this lane's work.
  `kubectl port-forward` never retries itself, but nothing about a drop invalidates the chisel client's tunnel state (its auth, its reverse listeners) if the port-forward comes back on the same local port
  — so the bridge's watchdog now restarts a dropped port-forward itself (confirmed live:
  killing the process mid-run let it recover and the run continue), only failing the run if a restart can't land within 60s, or the chisel client's own bounded reconnect (`--max-retry-count 30 --max-retry-interval 2s`, not chisel's default of forever) gives up first.

- **A lone pod on its own node is fair game for node consolidation.**
  A bridge pod without the eviction-protection annotations every issue pod carries ran fine for ten minutes, then vanished outright mid-run (not a graceful shutdown:
  its chisel client's log shows the connection refused, not closed)
  — consistent with GKE reclaiming the underutilized Node-Auto-Provisioned node it was alone on.
  The watchdog's port-forward recovery is the right answer to a dropped connection, never to the pod itself being gone (every restart attempt correctly failed `NotFound` once it was);
  the actual fix is the same `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` and `karpenter.sh/do-not-disrupt: "true"` pair every issue pod already carries, now on the bridge pod too.

- **This cluster's `autopilot-default-resources-mutator` admission webhook adjusts the bridge pod's cpu on create**, and bringing up the fresh Node-Auto-Provisioned node it needs can take close to the original 120s `Ready` wait budget; raised to 240s.

## stage4b-sandbox-tree.sh

Stage 4b's gate for the Go coordinator: the Go daemon drives real issue trees on the Agent Sandbox runtime.
It runs in the production cluster's namespace `legion`, against production Dispatch, the production Envoy listener and production NATS, in the disposable Dispatch project LEGSMOKE and the smoke repository `sjawhar/legion-smoke`.
The daemon runs on the devbox as the Legion daemon's restricted identity, with `bind: 0.0.0.0`, as a daemon that runs as a pod binds, and its pods dial its worker stream at `advertise_host`, the devbox's private address, and keep their Oh My Pi sessions in a scratch Postgres the run starts beside it (`session_store: postgres`:
the daemon requires a store that keeps sessions in a database, since an issue pod's disk dies with the pod).
Tree 1 runs the whole workflow to `done`;
while its planner holds, the driver files two children under it, each in an issue pod and on a disk of its own, closes one as `done` and moves the other to the backlog.
Two more children are filed while tree 1 stands in `accepting`, which moves it to `awaiting_children`, where the daemon refuses its sign-off until the proof human has moved both to the backlog, one at a time; it then comes back to `testing`, whose round runs on its head merged with the base's tip and asks no role to merge the base forward, and the merge closes it.
Its `legion.yaml` names `runtime.kubernetes.plugins` with the latest published `@sjawhar/pi-legion` and `@sjawhar/pi-envoy`, resolved at run time:
the branch-built daemon links no release plugin pair, so without it the run would boot in the degraded mode (`plugins: none` from `legion config check`) instead of the pair a stale-plugin relaunch would install, even though this run's own claims register at the branch daemon's own contract and so never go stale enough to trigger that install.
It sets `linger_hours: 0.5` (tree 1's linger runs from the close its merge brought on, and holds its production check's first look and suspension, the smoke main's cleanup and the check's bound;
`close` then waits for the expiry) and `production_check_hours: 0.25` (the check's bound, 14 days by default, brought inside the run:
15 minutes, after the first look's report, since a look open at the bound defers it by the look's own two-hour bound).
Its project names no `production_check`, so the role its checks are handed to is the default, the tester, where Stage 3's rig writes the word out.
Its instructions tell each look to ask for its next one an hour on, which falls at or past that bound and so names no look of its own:
the first look and the bound's last are the only two, which is what the root's pod reads between them need.

```sh
LEGION_E2E_RUNTIME_CONTEXT=<restricted context> LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<digest> \
  LEGION_E2E_POD_SERVICE_ACCOUNT=<ServiceAccount the pods run as> \
  LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic LEGION_E2E_MODEL_GATEWAY_AUDIENCE=<gateway audience> \
  LEGION_E2E_DISPATCH_URL=https://<dispatch> LEGION_E2E_ENVOY_URL=http://<listener>:<port> LEGION_E2E_NATS_URL=nats://<nats>:4222 \
  LEGION_E2E_DISPATCH_TOKEN_FILE=<0600 file> LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE=<email of a person signed in to Dispatch> \
  LEGION_E2E_ENVOY_TOKEN_SECRET_ID=<secret id> \
  LEGION_E2E_SESSION_DB_PORT=<port> \
  LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/stage4b-sandbox-tree.sh        # → "stage 4b e2e: PASS", exit 0
STAGE4B_UNTIL=<checkpoint> …                      # a development run: stops after that checkpoint, never PASS
STAGE4B_DESIGN_GATE=root-issues STAGE4B_UNTIL=spec-posted …   # the design gate, armed, on tree 1 alone
LEGION_E2E_POD_FILE=<block.json> STAGE4B_UNTIL=deployment-pod-block …   # a deployment's own worker pod block, before it ships
LEGION_E2E_PROJECT=S4B2 LEGION_E2E_DAEMON_PORT=13370 LEGION_E2E_WORKER_STREAM_PORT=13371 LEGION_E2E_SESSION_DB_PORT=<port> \
  LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/stage4b-sandbox-tree.sh        # a second lane beside a default-identity run; S4B2 is created if missing
```

The repository names no production service.
`LEGION_E2E_MODEL_GATEWAY_URL` is the model gateway's Anthropic endpoint (checked by [`lib/model-gateway-url.sh`](#libmodel-gateway-urlsh)), which the run writes into its copy of the operator fixture's `models.yml` and the controller's profile.
`LEGION_E2E_DISPATCH_URL`, `LEGION_E2E_ENVOY_URL` and `LEGION_E2E_NATS_URL` are production Dispatch, the production Envoy listener and production NATS, by the operator's fully-qualified names for them.
`prerequisites` refuses a value that is unset, names a bare alias, or carries a path, naming the variable and never its value.

`LEGION_E2E_MODEL_GATEWAY_AUDIENCE` is the audience the model gateway accepts on a worker's projected ServiceAccount token.
The run puts it in place of the placeholder in its copy of the operator route's `pod.yml`, which the daemon loads, and `pod-shape` holds every pod to exactly that one token.
`LEGION_E2E_POD_SERVICE_ACCOUNT` (required) is the ServiceAccount the deployment's pods run as, checked by [`lib/pod-service-account.sh`](#libpod-service-accountsh).
The run puts it in place of the `${POD_SERVICE_ACCOUNT}` placeholder in that same copy of `pod.yml`, and `pod-shape` holds every pod to that account.
`LEGION_E2E_DISPATCH_TOKEN_FILE` names a file only its owner can read (no group or other permission bits) holding a bearer of the Dispatch agents' client:
the one an agent session's own Dispatch configuration resolves, `DISPATCH_TOKEN_FILE`, then `DISPATCH_TOKEN`, then `dispatch.token` in the envoy.json the session reads (`packages/envoy-client/src/dispatch-config.ts`).
Dispatch answers that bearer as an agent session, the actor its HTTP routes and its document websocket require.
`LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE` (required, no default) is the email of a person who has signed in to production Dispatch:
the default assignee the run's project names when `prerequisites` creates it (`ensure_project`, [`lib/workflow.sh`](#libworkflowsh)).
Every project names the person its unowned work lands on, and the agents' bearer acts for nobody, so Dispatch refuses that create naming none (400 `INVALID_PROJECT`) or naming somebody who never signed in (400 `ASSIGNEE_NOT_ALLOWED`), for a project that already exists too.
`prerequisites` refuses the variable unset or not shaped as an email, naming the variable and never its value;
the repository carries no person's email.
`LEGION_E2E_ENVOY_TOKEN_SECRET_ID` is the Secrets Manager id of the production Envoy listener's API token, which `prerequisites` reads with the devbox admin role.
Both bearers land in 0600 files under the run's scratch directory.
`prerequisites` refuses the token file when the variable is unset, or names something that is not a readable regular file, whose group or others have any permission bit (read through a symlink, from the file it names), or that holds only whitespace;
each refusal names the variable and the path, never what the file holds.
It refuses the other three when they are unset or malformed (the audience through [`lib/model-gateway-audience.sh`](#libmodel-gateway-audiencesh)), naming the variable and never its value.
`preflight` reads Dispatch's `whoami` with the run's bearer and requires an agent session;
the same read with an invalid bearer, its negative control, must be refused 401.

The App inputs ([`lib/github-apps.sh`](#libgithub-appssh)) name the two role Apps:
`LEGION_E2E_IMPLEMENT_APP_ID`, `LEGION_E2E_IMPLEMENT_APP_SECRET` and `LEGION_E2E_REVIEW_APP_ID` are optional and default to this deployment's own, and `LEGION_E2E_REVIEW_APP_KEY_COMMAND`, shell text that prints the review App's PEM private key on stdout, is required and has no default.
`prerequisites` proves each App is its id's App ([`read_app_logins`](#libworkflowsh)), default or input, before `ensure_project`, the run's first write anywhere.
The daemon's `github_apps` is the block it proved.

`STAGE4B_UNTIL` must name a checkpoint below; any other value is refused.
Every development switch here is refused above `ensure_project`, the run's first write anywhere, so a mistyped one costs production Dispatch nothing.
`STAGE4B_SKIP_CONTROLLER=1`, refused without `STAGE4B_UNTIL`, runs none of the checks of `controller`, `full-agent-negative` or `controller-walk` and only takes tree 3 out, printing `CHECK <checkpoint>: SKIPPED (…)` for each of the three, so a development run can reach a later checkpoint while a defect of the controller's own is unfixed;
it also skips the GitHub credential check in `controller` and the one in `daemon-controller-liveness`'s phase 1, so a run with it proves neither controller's gh.
`STAGE4B_EVIDENCE_DIR` keeps the evidence (default:
a fresh `/tmp` directory, printed at the end):
the transcript, the daemon log, `run.json` (source revision, image and plugin), the pod watch, each checked pod's spec, every agent transcript (the pods' under `transcripts/pods/`, the operator's controller's under `transcripts/controller/`, and under `transcripts/daemon-controller/<pod>/` the controller the daemon launched in `daemon-controller-liveness`, whose sessions are also among the pods'), the interest samples, the audit files and the negative controls.
The pods' transcripts are copied from the session database before the teardown removes it, each at a name derived from its session key, so no key places a file outside `transcripts/pods/`;
that directory holds the pods' sessions alone, so no key a pod writes can take a name the harness writes beside it (`controller`, `daemon-controller`).
A key the copy refuses (its name empty, `.` or `..`, shared with another key, or resolving outside the directory) or cannot read is named, never its bytes, and skipped while every other session is still copied, and any key left out fails the teardown check `transcripts`, as does a failure to copy the operator's controller's sessions out of the run's profile before the teardown removes it.
No role pod runs before the session database accepts connections, so a run that stopped earlier, a refusal in `prerequisites` or `preflight` among them, has no pod session to lose:
the teardown copies nothing from that database, says so in a `transcripts:` note, and fails no check for it.
Oh My Pi's sql storage creates the session table when it starts, so a started database with no session table means no role pod's Oh My Pi ever reached it.
Before the daemon starts, no role pod can have run, and the copy says so in a note and copies nothing;
once the daemon has started, the copy fails the teardown check `transcripts`, naming the database.
The directory a copy writes in is the harness's own, never a path an agent's value chooses:
the reviewer's subagents' go under `review-pair/subagents/`, a name the harness fixes, and the launched controller's under `transcripts/daemon-controller/<pod>/`, named for the pod the daemon launched it in, as the daemon's claim locator records it.
The session file an agent records only selects which sessions to copy;
the reviewer's stem is kept as data in `review-pair/session-stem`, so a reader can tell which session the pair came from.
The copy still refuses, by name and never cleaned, a directory name that is not a plain one of `[A-Za-z0-9._-]`, is `.` or `..`, or does not resolve directly inside `review-pair/` or `transcripts/daemon-controller/`, and writes nothing of that copy:
a second fence behind the harness's own names.
What the run built is printed by [`lib/built-from.sh`](#libbuilt-fromsh).
Its verdict is one line, just before the evidence line:
`stage 4b e2e: PASS`; `stage 4b e2e: FAIL (check <check>)`, after [notes](#libmodel-gateway-unservedsh) on whether the controller could have failed that check for want of a model key;
or `stage 4b e2e: BLOCKED (check <check>)` when the checkpoint could not run and the teardown checks (`transcripts`, `namespace-clean`, `production-audit`) passed, which makes the run no verdict on the change while the checkpoints before it stand, and gets no notes.
Capacity is such a stop.
No pod asks for or keeps off a node: each issue pod carries its own disk and the issue pod's one cpu and memory reservation, shared by its six roles (docs/kubernetes.md "Issue sizing:
one reservation per pod"), so `preflight` counts the room for the run's four pods at once in pods of that reservation under the run's resources (`lib/stage4b-room.jq`):
tree 1's root and its two children beside tree 2's root.
It counts on the nodes the run's pods may use: each Ready, schedulable node, neither tainted `karpenter.sh/disrupted` nor being deleted, that carries every label of the run's `runtime.kubernetes.scheduling.node_selector` (every node, as the run sets none) and of RuntimeClass `gvisor`'s `scheduling.nodeSelector`, and whose `NoSchedule` and `NoExecute` taints the run's tolerations or the RuntimeClass's tolerate, with what it has free beside every non-terminal pod placed on it, of any namespace: admission adds the RuntimeClass's scheduling to every pod that runs under it, and refuses the pod where the RuntimeClass's node selector names a label the run's names at another value, so then no node admits the run's pods and the read names each such label with both values.
No one NodePool's limits bound those pods and the cluster may add nodes, so the room bounds nothing: a cluster with no such node now, one whose matching nodes are at zero among them, is noted and the run goes on, and `preflight` ends BLOCKED `capacity: …` only where admission refuses the run's pods, naming each conflicting label, since no node the cluster has or adds can take a refused pod (`preflight_room`).
A wait that needs a tree's pods placed names that tree (or the reachability pod) as its subject.
If it times out while one of its subject's pods is Pending Unschedulable, and Karpenter's newest event of any reason for that pod's uid, no older than its Unschedulable transition, is its FailedScheduling finding every instance type over the limits of the NodePool it names, whatever its name (a newer Nominated or other Karpenter event supersedes it), it ends BLOCKED `capacity: …`, naming the pod with its evidence:
the limit event's time and message, the pod's PodScheduled condition, and the default scheduler's newest FailedScheduling message for it.
A wrong classification can only read BLOCKED, never PASS, and the line shows it.
A wait with no subject, a starved pod outside the subject, any other timeout, and any check that fails outright stay FAIL.
A failed teardown check outranks every reason the run stopped:
it prints its own `CHECK <name>: FAIL` line (the audit's names the run's writes and subscriptions outside LEGSMOKE, as the `production-audit` checkpoint does), and the verdict is `stage 4b e2e: FAIL (check <teardown check>, in the teardown after check <check>)` whenever the checkpoint that stopped the run did not fail itself:
a `STAGE4B_UNTIL` run's last checkpoint, a blocked checkpoint, a signal.
A signal (`SIGHUP`, `SIGINT`, `SIGTERM`) also puts a line of its own above that verdict, `stage 4b e2e: <signal> stopped the run (exit <status>) while check <check> was running: …`, since the verdict alone would read as that checkpoint's own failure; a command of the run that exits 129, 130 or 143 by itself is the failure it always was, and gets no such line.
`done` cleans the smoke `main` after tree 1's merge, which closed it, while the tester works its production check's first look (`clean_smoke_main`, [`lib/workflow.sh`](#libworkflowsh), with its bounded wait).
That cleanup is the fixture's teardown, not the workflow under test.
It stays inside `done`, so a `STAGE4B_UNTIL=done` run still cleans the smoke `main`, and the driver marks it (`smoke_main_cleaning`) for the `EXIT` trap.
When `done` fails there, the verdict is `stage 4b e2e: FAIL (fixture teardown, in check done): every checkpoint before done passed, …`, after the same notes, unless a teardown check failed or a production guard recorded a violation (`$evidence/pane-endpoint-violation.txt`).
Then it is the ordinary `stage 4b e2e: FAIL (check done)`.
Either way the rest of `done` and the checkpoints after it do not run.
Every verdict but the pass exits non-zero: 1, or the stopping signal's 129, 130 or 143 when the teardown was clean.

`STAGE4B_DESIGN_GATE=root-issues`, refused without a `STAGE4B_UNTIL` of `spec-posted` or a checkpoint before it, arms the design gate (`gates.design: root-issues`) and files tree 1 alone, since each admitted root's architect requests approval on its own.
Tree 1's document leaves one choice (where the smoke file goes) to the human.
`admitted-issue-cap` prints `SKIPPED`, and `spec-posted` waits up to 12 hours for a human to answer the architect's decision block and approve the spec in Dispatch.
It then fails unless the architect's approval request at the approved version carries a summary after `Approve spec.md (version N)?`, a human answered at least one of the spec's decision blocks, and no approval request on the spec was early by either of two rules ([`lib/design-gate-verdict.jq`](lib/design-gate-verdict.jq), tested by `bun test scripts/e2e/lib`).
The version rule judges every hand-back:
the version its event records in `requested_version` must hold none of the spec's blocks open, read from the version itself by the block ids of the spec's block asks, because Dispatch indexes a block as an ask only when it settles the document, after the edit that wrote it.
An approval row follows versions in place, so `ask.opened` records its first hand-back and each `ask.handed_back` a later one;
an `ask.edited` only rewords the request.
The answer-time rule judges every hand-back against the human's first turn on it (an answer to its request, or a human's reply in the request's thread before the request is handed back again):
no block raised before that turn may be answered after the hand-back.
That catches a request made while the choice was still prose, or sent in parallel with the edit that wrote the block.
A block raised after the human's turn takes up what they said, so the flows the dispatch skill and `legion-architect` prescribe pass:
the human replies in the request's thread, or answers Request changes;
the revision raises a block; the human answers it;
and the architect hands the request back, or requests approval again, which opens a new request since Request changes answered the old one.
It keeps the issue's asks as `<issue>-asks.json`, approval events as `<issue>-events.json`, each requested version as `<issue>-spec-v<N>.json`, and the verdict as `<issue>-gate-verdict.json`.
While tree 1 waits on the human (its question, or a closed gate it registered) it is in `awaiting_person`, keeping the slot it took at its admission, with its architect live;
once the gate opens, `spec-posted` waits for the root to resume (`await_root_resume`, which needs no slot of its own, so it comes on the pass that reads the approval) before it waits for planning, and notes how many times the daemon logged the root waiting on the human.

`LEGION_E2E_POD_FILE` names a JSON file holding a deployment's own worker pod block, the `runtime.kubernetes.pod` value its configuration renders (`service_account`, `env`, `volumes`, `volume_mounts`, in the shape `packages/daemon/internal/config/kubernetes.go` reads).
The run copies it once, at prerequisites, as `jq -cS .` into its work directory and records the copy's sha256;
every later step reads that copy, so a pass ties to one block.
The run's `legion.yaml` carries the block whole, as one JSON line, in place of the operator fixture's `pod`, so its every pod (the boot probe's included) is built from it and nothing in it is rewritten:
every object it names, its ServiceAccount, Secrets and ConfigMaps, must exist in the namespace.
It is refused unless `STAGE4B_UNTIL=deployment-pod-block`, since the checkpoints after that one rely on the operator fixture's pod, and refused when the file is not a JSON object of that shape.
Without it, `deployment-pod-block` prints `SKIPPED`.

This is how a deployment proves a change to its pod block (a new projected token, a mounted ConfigMap, a variable) on the real daemon before the change ships:
the daemon boots on it, admits a root, and launches the root's issue pod from it.
A pass proves that and no more:

- Run it from the release tag the deployment pins and with `LEGION_E2E_IMAGE` set to the worker image it pins:
  the daemon's boot probe, its launch and the pod's shape are that release's.

- The rest of `runtime.kubernetes` (namespace, scheduling, the controller and the deployment's other keys) is Stage 4b's own, never the deployment's, so pair the run with `legion config check` on the deployment's whole `legion.yaml` at that release.

- A Secret or ConfigMap volume is compared by its kind and object name, not its `items`.

- A projected token is checked as carried, with its audience, expiry and path, never as accepted by the service it is for.

- The pod is an issue pod; the daemon's own controller pod, under `controller: daemon`, is not launched or checked.

Four roots run under `admission_cap: 4`, a cap of the issues the daemon has started rather than of trees, each holding a slot as "Admission and the `legion` label" in `docs/site/src/content/docs/legion/concepts.md` says:

- Tree 1 runs the whole workflow with real agents to `done`, through one changes-requested review round in a thread the reviewer opens and the architect's acceptance at `accepting`;
  the daemon's merge closes it, its tester runs the production check after the close (the first look, then the bound's last look) while the tree lingers, and the tree closes at the linger's expiry.
  While its planner holds, the driver files two children under it, each in an issue pod and on a disk of its own:
  the four issues the daemon has started fill the cap and hold tree 3 in the line, then child 1 is closed as `done` and released, child 2 parked in backlog, which deletes its Sandbox as a close does — no Sandbox, no pod and so no disk — and the slots they held go to tree 3 and, later, to child 2's re-entry.
  Children 3 and 4, filed while the root stands in `accepting` and holds no slot of its own, move it to `awaiting_children`, where they hold its sign-off:
  the daemon refuses it `WAITING_ON_CHILDREN` naming both, the proof human moves them to the backlog one at a time, the refusal after the first move names the one that remains, and the last move sends the root back to `testing`, on its head merged with the base's tip, before the sign-off lands.

- Tree 2 runs through its planner beside tree 1, in an issue pod of its own, carrying the repository-configuration fixture (the loading paths' markers, two skills, a Go, a TypeScript and a Python root, and a `.omp/config.yml`), whose tools its planner uses in its checkout (`repository-tools`), supplies the capability report every session measures at an idle tick of the 5 s interval it already runs rather than at its boot (`full-agent`, INFRA-927), and is then moved to backlog.

- Tree 3 is set todo while tree 1's root, its two children and tree 2's root hold the whole cap, and waits in the line until the first two of those children leave.
  It supplies the held phase the controller checkpoint needs and, held, the planner whose workspace turns a capability off and on again (`full-agent-negative`), and is taken out from an operator shell (`controller-walk`).

- Tree 4 is admitted when tree 3 has been taken out.
  It supplies the deaths of a worker whose task is outstanding, and is taken out the same way.

**Three checkpoints are gone with INFRA-229 and INFRA-980**, `mid-turn-carry` and `carried-child`, with the setups that left a child mid-run and mid-turn under a closing root, and `children-at-the-merge`, whose children entered tree 1 after its root had been accepted.
Each needed a root to close, or to merge, while a child of its tree was still in the workflow.
No merge closes a root that way any more, and since INFRA-980 no issue enters a tree beneath an ancestor already accepted either (`CHILD_UNDER_ACCEPTED_PARENT`, and a person's own move held at `admitted`), so a merged root waiting for the rest of its tree is a state no tree started on this release reaches at all.
That wait is still the daemon's, for the states a deploy meets — a root a migration finds already in `merging` with an issue of its tree in a phase, a carried child's hand-over, and a close delivered late — and it is proven where that shape can be written down, in the daemon's own tests of the close (`packages/daemon/internal/workflow/merged_chain_close_test.go` and `merged_child_close_test.go`).
Stage 4b proves instead the rule that makes it unreachable, against real pods: a parent with an open child under it waits in `awaiting_children`, its sign-off refused, until its children have left the workflow (`children-first-acceptance`).
The one close that still lingers a tree children and all is a person's own in the Dispatch dashboard, which this driver cannot make
— every write it sends production Dispatch names a session as its author (`lib/workflow.sh`), the daemon sets a live root's status back when the session writing it holds no claim in the tree, and the operator's `legion issue status` writes only `todo`, `backlog` or `icebox`, never the `done` a hand-over needs.
A finished root's hand-over of a child keeps its cover in the daemon's own tests (`packages/daemon/internal/admit/finished_root_test.go`).

**One run at a time per identity.**
`LEGION_E2E_PROJECT` (default `LEGSMOKE`, a Dispatch project key:
`[A-Z][A-Z0-9]{1,9}`, exactly Dispatch's own `projectKeyPattern` (`packages/envoy/internal/dispatch/api/server.go`), checked in `prerequisites`) names a run's identity; everything else derives from it.
`run_label`, the `legion.dev/project` label every object in the namespace carries, is the daemon's own `ProjectToken(project)` (`packages/daemon/internal/claim/token.go`)
— exactly `project` lowercased, since the validated shape holds no character `ProjectToken` would drop.
The lock is today's single fixed path when `run_label` is the default `legsmoke`, else a path named for `run_label`, so a non-default project never shares today's lock, its leftover checks, or its durable consumers with a default run.
`LEGION_E2E_DAEMON_PORT` (default `13372`), `LEGION_E2E_WORKER_STREAM_PORT` (default `13373`, the same name Stage 4a reads for its worker stream) and `LEGION_E2E_SESSION_DB_PORT` (required, no default:
the run's own scratch session database, which every pod of it dials) are the only other inputs, each within the devbox's admitted range ([Port admission](#port-admission));
the run's daemon may swap which of its API and worker-stream ports takes which (`address-moved-stream-new-pod`), never a third.
Left at their defaults, a run collides with another default run exactly as it always has;
set all four to distinct values and two runs proceed at once, on the same devbox, against the same production cluster.
`LEGION_E2E_PROJECT` need not already exist as a Dispatch project:
`prerequisites` creates it before the lock when it is missing (`ensure_project`, `lib/workflow.sh`), a proof-human write like every other, over the agents' bearer, naming the proof human's session as its actor and `LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE` as its default assignee.

- The run takes its own lock, derived from the project (above).

- It owns its identity's shared objects only after four checks pass:
  that lock, both its ports free, no leftover `run_label` object in the namespace, and no `legion-go-<project>-` consumer on the stream.

- A run refused at any of the four removes nothing.

- Each daemon start checks both its ports again, since another process can take one after the prerequisites;
  once the daemon answers `/healthz`, both ports must be held by that daemon's process, or the boot fails naming the holder.
  A `/healthz` answer alone could come from another daemon on the same address.

**The plugin packs do not need separate checkouts.**
The controller checkpoint packs both of this checkout's plugins, `@sjawhar/pi-envoy` (`packages/pi-envoy`) and `@sjawhar/pi-legion` (`packages/pi-legion`), through [`lib/pack-plugin.sh`](#libpack-pluginsh), which packs a staged copy of each package and writes nothing in the checkout.
So a second lane's pack cannot change what a lane's own [`lib/built-from.sh`](#libbuilt-fromsh) reads with `jj diff`/`jj log` in `prerequisites` and again before the build.

**Two lanes can race for the cluster's capacity, and that is a finding, not a bug to fix here.**
`preflight` reads the room on the nodes the run's pods may use (`run_pod_room`) before either lane has placed a pod, and refuses, BLOCKED, only where admission refuses the run's pods: it counts no NodePool's limits and runs on a cluster with no node for those pods now, so it never refuses for want of room for `run_pods_at_once` pods (4, the cap:
tree 1's root and its two children beside tree 2's root).
Two lanes starting close together both pass it
— the read is not a reservation — so a true shortfall surfaces only once both are actually scheduling.
That is never silent: every pod-placement wait is wrapped (`on_tree`/`on_issue`), so a wait stalled on a NodePool's limits while its subject pod is still Pending, or after its claim has given up, ends its checkpoint `BLOCKED: capacity: …`, naming the pod the scheduler could not place
— the same outcome a single lane gets today when that NodePool is simply full.
A pod that starves and is placed before its own claim's launch budget runs out, with the wait still timing out for some other reason, reads FAIL:
neither path has evidence of a starvation that never reached either threshold.
Running two lanes at once therefore needs either enough spare capacity in the NodePool the run's pods use for both (8 pods' worth of reservations between them) or tolerance for the slower lane landing `BLOCKED` on capacity;
widening that NodePool is infrastructure, not this change.

**What the run touches in production**, all of it removed by the `EXIT`/`INT`/`TERM`/`HUP` trap of the run that owns it.
A signal to the whole process group does not stop the removal:

- a closed pane, a Ctrl-C, or `timeout`'s TERM;

- the transcript's `tee` ignores those signals and SIGPIPE;

- whoever reads the run's output can go first, for example a supervised launcher's own `tee` stopped with the run.
  A run whose reader goes and no signal follows runs to its own end, and holds the lock until then;

- the transcript's disk can fill.
  With or without its reader, the run keeps going and its teardown still runs in full, and its output reaches anyone still reading.
  GNU `tee`, the devbox's, keeps the transcript only up to the point its disk filled and never reopens it, even once space returns;
  busybox `tee` picks the transcript up again once there is room ([`lib/transcript.sh`](#libtranscriptsh));

- the teardown ignores a second signal and SIGPIPE;

- the teardown writes to the transcript even when the signal interrupted a command whose output went to `/dev/null`;

- a teardown command that fails prints `cleanup warning: line N exited S`, never a check's `FAIL` line, and leaves the exit status the checks set.

- **Production NATS, stream `ENVOY_NOTIFICATIONS`**: the daemon's three durable consumers.
  They are named by the Dispatch key: `legion-go-<project>-dispatch` (`notifications.dispatch.issue.>`), `legion-go-<project>-github` (`notifications.github.sjawhar.legion-smoke.>`) and `legion-go-<project>-wake` (`notifications.legion.wake`) — `LEGSMOKE` by default.

  - The teardown deletes every consumer named under `legion-go-<project>-` and notes each it deleted or could not delete, so a consumer the daemon gains needs no change here.

  - `hygiene` fails if any remains, and the preflight refuses to start while any exists.

  - A SIGKILLed driver runs no trap, and the next run of the same identity's preflight names what it left; a different identity's run never sees it.

- **Production Dispatch, project `LEGSMOKE` by default**: up to four root issues per run.
  The preflight moves stale todo issues to backlog, roots and the children a failed run left todo alike.
  The proof human's writes use the agents' bearer and name the session `legion-e2e4b-proof-human-<pid>` as their actor, which production Dispatch requires;
  it holds no claim, so the daemon sets back its status write on a live root as it does any outside session's.
  The run takes trees out with `legion issue status` from the operator shell, the daemon's own write.

- **`sjawhar/legion-smoke`**: the fixture branch `legion/<tree 2>`, tree 1's pull request, which the merger merges itself while the proof only reads it (`await_merger_merge`), and `done`'s cleanup pull request on `proof/clean-main-<run_label>` (`legsmoke` by default), which the proof human merges.
  The teardown closes any pull request the run left open, such as one from a run that stopped before the merge, and deletes each tree's branch `legion/<tree>`.
  It also closes the cleanup pull request if it is still open, with a comment naming the run, and deletes its branch, when the run stopped after `done` made that branch and before the merge deleted it (a merge GitHub answered with a 504, the wait that timed out, an interrupt;
  [`close_smoke_cleanup`](#libworkflowsh)), and prints the URL of a pull request it could not close.
  Every run's cleanup branch is named for its own identity, so the teardown acts only on the branch the run recorded making:
  a run that never reached the cleanup touches none, an earlier run's included, and `done` fails, naming the branch, when one is there before it makes its own, which it then leaves.
  To go on, delete that branch on `sjawhar/legion-smoke`, which also closes a pull request open on it, and run again.
  Every one of these writes is Stage 3's proof human's: the devbox `gh`, and for the fixture push the git credential helper the same routing installs.
  So the driver runs from the operator's own Oh My Pi session, and `prerequisites` refuses to start, before it takes the lock, when `gh` acts as anyone but `sjawhar-agent[bot]` ([`require_proof_human`](#libworkflowsh)).

- **Namespace `legion`**: the run's Sandboxes, pods, Secrets and PVCs, its control pods, and its copy of the operator fixture's ConfigMap, `legion-operator-route-legsmoke`, all labelled `legsmoke`.
  [`lib/namespace-rig.sh`](#libnamespace-rigsh)'s teardown and `namespace-clean` hold the namespace to its snapshot.

`production-audit` checks the run's own writes.
Its window opens, to the nanosecond, just before the daemon starts.
It lists every production issue outside LEGSMOKE updated since then, and keeps those whose events name one of the run's writers:
its agents' sessions, `legion-daemon:LEGSMOKE`, and the proof human.
Event times are compared as instants, not strings.

It also audits the Envoy interests the run's sessions held, which are sampled every 5 s and at every checkpoint while the daemon runs.
The run fails when:

- a registered session has no sample the listener answered;

- the listener left one session's samples unanswered 3 times in a row.
  That leaves a gap of at least 20 s against the sampler's 5 s.
  One or two failures in a row are a blip, kept in `interests-outcomes.txt`, and their count is in the checkpoint's note;

- a listener restart outlasted its bound.
  While a release restarts the listener it answers `503 {"error":"service starting"}`, interleaved with answers from the task it replaces.
  Those 503s count toward no run of unanswered samples, inside a restart episode:
  it opens at a session's first such 503, takes every such 503 within 300 s of it, and ends at the session's next answered sample.
  The run fails when a session does not answer again within 300 s of the episode's start, or has a second episode within 600 s of the first.
  Any other error, and a 503 with another body, counts as unanswered.
  Each episode's start, end and sample count is in `listener-restarts.json`, and the checkpoint's note names the listener release whose run spans them, when one does;

- any sampled topic falls outside the run.
  The run's topics name LEGSMOKE, its subject space `notifications.legion.legsmoke.`, its repository's GitHub subjects (`notifications.github.sjawhar.legion-smoke.`, where an agent follows its own pull request), operator-close's tree, a `legion-legsmoke-` role, or the session itself.

Four controls show the audit can fail.
The verdict is given a synthetic outside issue and must refuse it.
The interest filter is given the run's samples plus one outside topic and must catch it.
The unanswered-sample rule passes two failures in a row and fails three, passes a restart answered within its bound, and fails a 310 s restart and three 503s of another body.
The collector, on the run's real window, is given one actor that did write outside LEGSMOKE, and must find that actor's events.
An event is dated by Dispatch's `created_at`; one without it stops the audit, never counts as older.

Each item below names a checkpoint, then what it holds; an item that names no checkpoint continues the one above it.

- `prerequisites`

  the tools, the restricted context and the image by digest;
  the run's project exists in production Dispatch, created when missing (201, or 409 `PROJECT_EXISTS` when it already exists;
  any other answer fails the check); the devbox `gh` acts as the proof human, `sjawhar-agent[bot]`;
  the lock and the two ports; nothing left in the namespace (Sandboxes, pods, PVCs, ConfigMaps) or on NATS from another run;
  only then does the run own the shared objects

- `preflight`

  the runtime identity is the daemon's restricted IAM role and cannot list Secrets;
  the Sandbox CRD;
  the room for the run's four pods at once (tree 1's root and its two children, tree 2's root) on the nodes the run's pods may use, counted in issue pods of the run's `issue` reservation (`lib/stage4b-room.jq`):
  what each Ready, schedulable, undisrupted node that both the run's `node_selector` (every node, as the run sets none) and RuntimeClass `gvisor`'s node selector select, and whose `NoSchedule` and `NoExecute` taints the run's tolerations or the RuntimeClass's tolerate, has free beside every non-terminal pod on it, of any namespace, no node being admitted where the two selectors name a label at different values, since admission refuses such a pod; a failed read of the nodes, the pods or the RuntimeClass ends the run BLOCKED; the room bounds nothing, since no one NodePool's limits bound the run's pods and the cluster may add nodes, so a cluster with no such node now is noted and the run goes on, and the run ends BLOCKED `capacity: …` only where admission refuses its pods;
  whether one of those nodes' allocatable holds two of the run's pods, which `issue-independence` notes beside their nodes;
  the run's Dispatch bearer reads `whoami` as an agent session, and an invalid bearer is refused 401;
  LEGSMOKE has no todo root; the stream carries both halves of intake;
  a throwaway pod placed as the run's Sandbox pods are reaches Dispatch, the listener, the gateway and NATS, each within three tries 5 s apart (a fresh node's first outbound connection can fail while it settles), and a service that never answers fails the check with every try's error

- `pod-watch`

  the namespace snapshot; the pod, node-event and node-memory watches start, and the Secret-value check (`lib/secret-leaks.ts`).
  The pod and node-event watches last the whole run:
  kubectl's own watch ends when the API server closes it at its watch timeout, so each lists, watches from that resourceVersion, resumes from the last version it saw when a watch ends, and lists again on 410 Gone, noting each in the transcript.
  Each watch asks the server to end it within 300 s, so a loop a killed driver left stops within five minutes;
  a watch that delivered nothing is resumed after a pause, and a line that does not parse ends that watch unrecorded

- `boot`

  the build's source is the one prerequisites recorded;
  `legion config check` passes the `runtime: kubernetes` config, whose `pod` is the operator fixture's ([`deploy/kubernetes/operator-route`](../../deploy/kubernetes/operator-route/pod.yml)) with its ConfigMap renamed to the run's copy, whose `issue_volume` is 20Gi, and whose `resources` block sets the issue pod's cpu and memory alone (`issue: { cpu: 2950m, memory: 16Gi }`, `resources_block`), its ephemeral-storage limit and request the daemon's defaults (80Gi and 6Gi), so the issue pod's reservation comes from both paths the loader has, the disk bound's included;
  the operator creates that ConfigMap from the fixture's `models.yml` and `overlay.yml`;
  the audit window opens and the interest sampler starts; the daemon boots, and the image probe passes (its first attempt's timeline is kept).
  The daemon's capability report (`legion state --json`'s `.capabilities`, kept as `capabilities-at-boot.json`), once the probe's verdict is in it (waited for:
  no image row `unchecked`): every image row (`eval-js`, `eval-python`, `browser`, `lsp`, `codegraph`, `skills`, `toolchain`) is `present`, codegraph included;
  every live row (`subagents`, `web-search`, `mcp`, `repository-extensions`, `dispatch-envoy-tools`, `github`) is `unchecked` with a detail starting `no session has reported yet (`, since the live rows render from the live sessions' reports (LEGION-663) and boot's own empty Postgres holds none yet
  — the first comes with the first admitted root's architect;
  and the open rows are `secrets`, and `pool-capacity` when the pool scaled for the probe (the pool's to decide, not the configuration's:
  the row is open when the image probe pod was Unschedulable before a node came up for it, which a run that starts on an empty pool meets), since the proof's `legion.yaml` configures no `runtime.kubernetes.agent_secrets` and decides nothing, while `model-fallback` and `resource-limits` read `present` (the fixture overlay's `retry.modelFallback` and the issue and controller pods' reservations);
  `pool-capacity`'s row is recorded either way.
  A row that reads otherwise fails by name with its status and detail

- `deployment-pod-block`

  only with `LEGION_E2E_POD_FILE` (otherwise `SKIPPED`):
  one root of the run's project admitted, its architect registered, and its issue pod, launched from the run's copy of the deployment's block (its sha256 noted at prerequisites), carrying the whole block ([`lib/deployment-pod-block-verdict.jq`](lib/deployment-pod-block-verdict.jq), tested by `bun test scripts/e2e/lib`):
  the block's ServiceAccount; every volume, of the block's kind and object name, a Secret's or ConfigMap's `default_mode` (a JSON block writes it as a string, `"0440"`) against the pod's `defaultMode` when the block sets one (its `items` are not compared), each projected token's audience, expiry (3600 s when the block names none) and path;
  every mount, with its `sub_path` and `read_only` (read-only unless the block says `false`), in the pod's one `roles` container, at the block's path, or, for a path at or under the image's home `/home/legion`, at the same path under `/var/run/legion/home`, where that container holds the home's volumes for each role's namespaces to bind back;
  and every env name and value on the architect's process holding the most of them, read in the architect's own namespaces, where the launcher's start command puts the block's environment, since the `roles` container's spec carries only `POD_UID`.
  The verdict names what is missing or wrong and never prints a value.
  When the block sets `KUBECONFIG`, kubectl in the architect's namespaces on that file answers `auth whoami` as `system:serviceaccount:<namespace>:<the block's ServiceAccount>`, and its `auth can-i --list` in the namespace is kept as `deployment-block-can-i.txt`, for the deployment to judge its own policy.
  A token is checked as carried, never as accepted by its service;
  the rest of `runtime.kubernetes` is the run's own and the daemon's controller pod is not launched, so a deployment pairs this with `legion config check` on its whole file at the release and image it pins (the paragraph on `LEGION_E2E_POD_FILE` above).
  The teardown sets the root `done` once the daemon has stopped, since the live daemon sets back a status an outside session writes on a root it runs

- `admitted-issue-cap`

  the cap counts the issues the daemon has started, so two roots fill two of a cap of 4: both are admitted at once, in rank order, with `admission.waiting` empty.
  Tree 3 is filed here and set todo at `issue-independence`, where the cap is full

- `spec-posted`

  each admitted architect, prompted by nothing but the task its start carries and the daemon's `catch-up` notice, posts its spec and registers the gate;
  with `gates.design: off`, the empty list, the daemon moves the tree to planning

- `advertise-host`

  the daemon's API and worker-stream listeners hold every interface (`ss -Hltn`);
  every pod the watch has seen ready has its one `roles` container's launcher dialing the worker stream at `advertise_host` (a pod-shape rule, so the shape watcher and `pod-shape` hold every later pod to it too);
  each admitted root's architect registered from such a pod.
  The daemon's loader refuses the proof's file with `advertise_host` dropped (`bind 0.0.0.0 is not an address a pod can reach`) and with `bind: 127.0.0.1` beside it (`bind 127.0.0.1 is loopback, …`).
  Negative control: a recorded pod whose launcher's `--connect` names the bind address departs from the pod shape

- `issue-independence`

  while tree 1's planner holds for the driver, the driver files two children of tree 1 in Dispatch and sets them todo, with no `legion` label (the daemon enters a child of a live tree itself);
  each child's planner registers from an issue pod of its own, and its planner claim records tree 1 as its tree (`legion claims list --json`, the claims carrying `tree`;
  the state view's issue entry carries none).
  The root and its two children then run at once in three pods, each Running with no affinity;
  each pod has a disk of its own, `<pod>-issue`, Bound and owned by that pod, and the three are three;
  and no pod can read another issue's workspace, each way between the root's pod and child 1's (`ls` of the other's workspace path answers `No such file or directory`, while the same path exists in its own pod).
  Their nodes are recorded (`issue-independence-pods.txt`);
  no count of them is asserted, since preflight's read of whether one of the nodes the run's pods may use holds two of them never says two cannot share a node, and the count is noted.
  Tree 3 is then set todo, and the state reads the cap full of the four issues the daemon has started — tree 1's root, both its children and tree 2's root — with tree 3 alone in `admission.waiting`: a slot is one issue the daemon has started, so one tree's children fill a cap beside another tree's root.
  Tree 1's planner is then told to plan.
  Tree 2's planner has held for the driver: a tree 2 that left planning before the driver sent it anything fails here by name.
  The proof's instructions tell every phase worker that the daemon's task line (its `Working copy:` line, on a line of its own, then `Continue <title>. Issue: <key>. Phase: <phase>.` on the next line) is not the driver's instruction.
  The memory hog, the pod watch's negative control, runs on the root's node and is OOMKilled by its own 64Mi limit

- `child-release`

  while tree 1 keeps running: the proof human sets child 1 `done`, and its Sandbox and pod are gone (`kubectl get sandboxes,pods -l legion.dev/issue=<child 1>` lists nothing) and so is the disk that pod owned, the daemon logged `sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned` for it exactly once and no lost volume, every claim of child 1, its own architect's among them, is `retired` with its session kept for a reopen, and the root's Sandbox stays Running, its pod's own disk Bound and its pod the same uid.
  The proof human then sets child 2 `backlog`, and within 600 s it has no Sandbox, no pod and no disk (`kubectl get sandboxes,pods -l legion.dev/issue=<child 2>` lists nothing, and `<pod>-issue` answers none):
  a park reaches the same durable suspend effect as a close, which deletes the Sandbox with the six role Secrets it owned once the pod is gone, so nothing of the parked child is kept and its next `todo` makes the Sandbox afresh.
  Each of these waits reads the disk inside it, since a pod's own claim is reaped a moment after the pod object goes.
  The two slots those children held are freed with them, and tree 3, waiting since `issue-independence`, takes one: a child's slot going to a root is the cap counting issues

- `child-reentered`

  resume by rule, live: child 2's planner, parked by `child-release`, is `suspended` with `suspendedBy: daemon`;
  the proof human sets child 2 `todo` again, its planning start resumes that planner on the session it kept with no `suspendedBy`, the daemon logs `supervise: resuming by rule` for it exactly once naming the daemon's suspension, and the planner's session then holds two planning tasks, the first run's and the re-entered run's.
  The proof human parks child 2 again: within 900 s it has no Sandbox, no pod and no disk, and its planner is suspended by the daemon.
  The control, on the same claim and start path:
  `legion claims suspend` of the parked planner records `suspendedBy: operator`, and child 2 is set `todo` once more;
  its planning start waits (`outbox row waits` naming the suspension that holds until the operator resumes the agent), the planner stays suspended by the operator at the same generation for 60 s, and no `supervise: resuming by rule` line names it.
  `legion claims resume` relaunches it and the waiting start gives it the run's planning task, its session's third.
  Child 2 is parked a last time: within 900 s no Sandbox, no pod and no disk, its planner suspended by the daemon
  — what the session keeps is the table's, not the disk's

- `repository-configuration`

  tree 2's workspace carries the fixture (`.omp/extensions/fixture.ts` and its `AGENTS.md`);
  the markers each loading path writes are recorded, for `repository-tools` to judge, and the agent's argv runs with discovery on and the image's two explicit plugin roots, never `--no-extensions`.
  The fixture's two MCP servers are one bun stdio MCP server (`.omp/mcp-fixture.ts`:
  newline-delimited JSON-RPC answering `initialize`, `ping`, `tools/list` with `fixture_echo` and `tools/call`), configured under two names, which writes the marker its argument names whenever a client starts it;
  an MCP marker may be written by the session's own connection or by the capability probe's second client

- `repository-tools`

  what a worker in a repository checkout has, proved in tree 2's planner while it still waits (LEGION-578's integration check, criteria 1 and 2), each read from a tool's result in its session and held to the call it answered (`lib/stage4b-tools.jq`, over the session fetched once and kept as `repository-tools-session.jsonl`;
  the results are kept as `repository-tools-results.json`), never from the model's words.
  The read tool returned both skills at `skill://fixture-omp-skill` and `skill://fixture-claude-skill`, each carrying the run's nonce.
  The lsp tool's status lists `gopls`, `typescript-language-server` and `pyright` for the checkout, and its hovers return each root's own signature (`func Greet`, `function greet`, `def greet`).
  A role shim of tree 2's pod logged the CodeGraph warm-up's success line (`built the index: codegraph init took <duration>, done <duration> after launch`;
  one of the pod's six shims wins the warm-up lease and builds, the others skip), read from the log of the pod's one `roles` container with `kubectl logs -c roles --timestamps`, each line behind its role's `<role>: ` prefix, and kept, with every role's warm-up line, as `codegraph-warm-up.txt`;
  the role whose shim built and the seconds from the pod's creation to the line are recorded (`warm_up_built_elapsed`, tested by `bun test scripts/e2e/lib`);
  `codegraph status --json` then reads `initialized: true` and `index.state: "complete"`;
  the codegraph tool's affected names `greet_test.go` for `fixture/greet.go`, its impact of `Greet` names the caller (`GreetWorld` or `caller.go`), and its control, the impact of `NoSuchSymbol`, errs or names none of them.
  The fixture's `omp-extension`, `omp-tool`, `mcp-root` and `mcp-omp` markers are all present, and the planner's argv has no `--no-extensions`.
  Five settings each read twice by `omp config get` in the workspace, under the agent process's own environment (`/proc/<pid>/environ`, which carries `PI_CONFIG_FILES`) and with no environment but `PATH` and `HOME` (no overlay:
  Oh My Pi's own default under the repository's `.omp/config.yml`), asserting the relation between the two reads and never a literal default, since defaults move between Oh My Pi pins:
  `compaction.remoteEndpoint`, `memory.backend` and `dev.autoqa`, which nothing sets, read the same both ways;
  `images.urls.enabled` reads `true` both ways (the repository's `.omp/config.yml`);
  `retry.modelFallback` reads `true` under the agent's environment and the repository's `false` with none (the operator's overlay), so the overlay reaches the agent through its environment alone.
  Then the planner is told to plan

- `full-agent`

  every live session measured the six live capability rows (`subagents`, `web-search`, `mcp`, `repository-extensions`, `dispatch-envoy-tools`, `github`) at an idle tick of the 5 s interval it already runs and sent them on a `claims/ready` of its own (LEGION-663, INFRA-927).
  With tree 1's and tree 2's roles live and tree 2's finished planner still the process of its first boot, `legion state --json` renders all six `present` (waited for:
  each live session's first idle measurement, which follows its boot rather than happening at it), each row's detail naming the pod of a live claim;
  tree 2's planner's claim view carries `capabilities` with all six under `ok`, `open` empty and `incarnation` equal to its locator's;
  the daemon log's `capabilities: session reported` line for that incarnation carries `rows` whose `mcp` detail names `fixture-omp-mcp` and `fixture-root-mcp` and whose `repository-extensions` detail names `fixture.ts`;
  and no `capability <live row> is open` line has been logged.
  The rows, the view and the report line are kept as `full-agent.json`

- `finished-idle-planner-death`

  tree 2's completed planner is idle with no pending task while its implementer owns `implementing`;
  the driver records its session, process incarnation and pod UID and ends only the planner's generation, once (`end_claim_process kill`:
  in the pod's one `roles` container, the role-init of the planner's generation is found by its argv and its worker-shim's process group gets SIGKILL;
  the launcher, every role's PID 1, runs on).
  The kill is seen landing on the planner alone:
  that generation's role-init leaves the container while the pod's uid, the `roles` container's id and restart count, and every other role's role-init (role, generation, pid) stay as they were, any change aborting the run by name.
  The daemon relaunches the planner on the same session at a new process generation, in the same pod by uid, registered and ready or idle with no task pending and no new planning-task delivery, while tree 2 remains `implementing`, unheld and with its implementer live.
  A relaunch registers and reaches Ready in seconds, and Ready resets the launch-failure budget, so the driver cannot exhaust it;
  the exhausted budget's failure, its one `worker-died` and the unheld phase are `packages/daemon/internal/daemon/outbox_lifecycle_test.go`'s (`TestAFinishedWorkerThatDiesIsRelaunchedAndItsFailureHoldsNothing`).
  `issue-cap-moves` then removes tree 2 normally

- `issue-cap-moves`

  the proof human's `backlog` on tree 2's live root is set back:
  the next status write is `legion-daemon:LEGSMOKE`'s (a control re-attributing it must fail), tree 2's architect receives a `status-reasserted` notice naming the proof human, and tree 2 keeps its slot;
  `legion issue status … backlog` then takes tree 2 out, the slot its root held is freed (`admission.active` and `admission.trees` name it no longer), and its pods are gone.
  Nothing waits for that slot here: the line's one waiting root took one at `child-release`

- `tree-moved`

  before tree 1's implementer completes, `legion claims suspend` suspends tree 1's architect (`suspendedBy: operator`);
  the implementer's completion takes tree 1 to `testing`, and its `phase-finished` notice waits for the architect (`outbox row waits`, because the architect holds no role or because the row waits behind an earlier notice held for it), resuming nothing:
  the architect stays suspended by the operator at the same generation for 120 s.
  No phase start resumes a root's architect, so the rule passing over an operator's suspension is `child-reentered`'s control.
  `legion claims resume` then relaunches it with no `suspendedBy`, the held notice arrives in its session, and the daemon logged exactly two `api: operator request` lines for the architect, the suspend's route and then the resume's.
  With real agents throughout; the tester's adoption leaves a new empty change and keeps the implementer's author

- `conflict-no-takeover`

  A head that starts conflicting with its base while tree 1's tester is in a turn keeps tree 1 in `testing` and takes nothing over (dispatch://INFRA-4374):
  legion-smoke's `main` requires `gate`, which passed on the head before the base moved, so the daemon records the conflict and sends nothing.
  The control: the tester runs `/usr/bin/sleep 20 && date … > /tmp/stage4b-conflict-control`, and the file is written.
  The witness: the tester runs the same chain with `/usr/bin/sleep 600` into `/tmp/stage4b-conflict-witness`
  — a bash call Oh My Pi backgrounds once it outruns its own threshold, since nothing of Legion's turns `bash.autoBackground.enabled` off, so the tester waits on it with the `wait` tool — its claim `working` and the sleep in its pod's process list;
  the proof human commits a different version of the one file the pull request changes to its base branch, and GitHub reports the head `CONFLICTING`.
  The daemon logs `workflow: a confirmed conflict needs no merge yet` for tree 1, and at least two minutes after the commit tree 1 is still in `testing` and the daemon asked no merge forward of it;
  the implementer holds no task, and its session (kept as `conflict-implementer-session.jsonl`) holds no merge-forward ask;
  the tester's sleep is still in its process list with the witness file absent, and its session (kept as `conflict-tester-session.jsonl`) holds no hold and no aborted turn, its claim the one it first registered with.
  A control over a copy of that session with one aborted assistant turn appended must be refused.
  The proof human then tells the implementer to merge the base forward into `legion/<tree 1>` and push, with no handoff and no completion, since the issue stays in `testing`:
  the pull request's head moves off the conflicting head, the witness job runs on and writes the witness file, tree 1 is still in `testing`, and the tester is still on its first session in its first pod, where `tree-reviewed` has it test the new head

- `tree-reviewed`

  tree 1 runs planner, implementer, tester and reviewer to `accepting` with real agents;
  the tester's adoption leaves a new empty change and keeps the implementer's author.
  Once both thermonuclear dispatches have an outcome, the reviewer's session, its subagents' sessions and each dispatch are kept under `review-pair/`.
  The reviewer first submits `COMMENT` and completes without a decision:
  there is no approval, the issue stays in `reviewing`, and the architect receives a completion-written `review-stuck` notice naming a commit of the pull request (`notice-review-stuck.jsonl`).
  The driver tells the architect only to handle that notice, naming no topic, head or decision.
  A message in the reviewer's session must carry the architect's `reply_role` and arrive after completion; earlier round reports cannot count.
  These messages are kept as `architect-ask.jsonl`; an ask before the driver's steer is noted as the stronger pass.
  Once asked, the reviewer requests changes with exactly one inline thread and a review naming its handoff head.
  The implementer appends the requested line, answers the thread and resolves it with its own `gh`; the tester verifies it.
  Before the re-review the proof bot (the proof human, a GitHub App that is none of Legion's role Apps) opens a second thread, and the reviewer is told to reply on it and name its node id to the implementer as accepted over Envoy, which resolves it with its own `gh`.
  The re-review's decision is the reviewer's own; a second request for changes fails the proof.
  Both threads are recorded at approval (the reviewer's also after the correction;
  the bot's may still be open there, since the approval does not wait for the implementer's resolution).
  The approval moves the issue to `accepting`, read directly:
  no worker starts (the implementer's claim holds no retro task, `claim_pending_phase`;
  its state alone says nothing, since it may still be resolving the bot's thread), the daemon queues no status write and Dispatch keeps `needs_review`, the root holds no admission slot there, since `accepting` keeps none, while `admission.trees` still names its tree, and the architect holds the reviewer's `phase-finished` notice, its acceptance cue

- `children-first-acceptance`

  children first, live (dispatch://INFRA-3320): no phase of a parent starts while an open child stands under it, and a parent no longer waits in `accepting` for its children.
  Two more children of tree 1 are filed while it stands in `accepting`, as at `issue-independence` (todo in Dispatch, no `legion` label, each entered by the daemon under tree 1's open gate), and each one's planner registers from an issue pod of its own, at generation 1 in planning, its claim recording tree 1 and its pod's own disk Bound.
  The first admission pass that sees them moves tree 1 to `awaiting_children`, holding its acceptance, within 900 s: no slot, not in `admission.waiting`, in `admission.blocked` with both children and in `admission.held` as `awaiting_children`, Dispatch `in_progress` within 120 s, and exactly one `awaiting-children` notice on the architect naming both children and the held start of `accepting`.
  The driver then prompts the architect to accept, three times, and reads each answer in the architect's session, where the `legion` tool puts it:
  the first `sign_off` is refused `WAITING_ON_CHILDREN` naming both children, and tree 1 stays in `awaiting_children`;
  the proof human moves child 3 to the backlog (`backlog`, leaving it no Sandbox, no pod and no disk, its planner suspended), and the next `sign_off` is refused naming child 4 alone, which is what makes the wait every open child rather than any.
  The proof human commits a file under `docs/solutions/`, named after tree 1, to the base, so the base has moved past the head when the wait ends, and moves child 4 to the backlog:
  the pass takes tree 1 back to `testing` in place of the acceptance it held (the log's `workflow: a parent's open children are finished, so it goes back to the step its return takes` with `held=accepting to=testing`, once), and the tester's task names that held start and asks for the round on the head merged with the tip of the base branch.
  The tester runs that round in a checkout of its own and pushes nothing, at the review round the return left unchanged;
  after it the pull request's head is still the one the review approved, so no role merged the base forward;
  and the reviewer's decision on that head in its new round is its own, a request for changes failing the proof.
  The approval moves tree 1 to `accepting`, and the last `sign_off` moves it to `retro` (`workflow: phase changed … from=accepting to=retro trigger=sign_off`), Dispatch to `retro`, and starts the implementer's retro, which takes the issue to merging.
  They are filed here and nowhere else:
  later, beneath a root already accepted, the daemon holds a child at `admitted` and starts nothing for it, and earlier they would live through the checkpoints that judge every live claim of tree 1

- `review-thread`

  threads are resolved by id, by the pull request's author, on no magic word (LEGION-631):
  after the correction round the reviewer's thread read `isResolved: true` with the implementer's reply as its newest submitted comment (the pull request author's `resolveReviewThread`, run by the implementer's own `gh` before it completed);
  at the approval it still read resolved with the reviewer's own reply newest;
  the bot's thread, which the reviewer answered and named by node id to the implementer over Envoy (the review App cannot resolve one), reads resolved with the reviewer's reply (`bot-thread-resolved.json`;
  the implementer, live after its phase, resolved it with its own `gh`, so the approval need not have waited for it), and the implementer's session holds the reviewer's delivery naming the id (`bot-thread-named-to-implementer.jsonl`);
  `POST /legion/v1/threads/resolve` on the daemon answers 404 (`threads-resolve-404.json`): no daemon route resolves a thread (acceptance 4).
  Controls: the implementer's record left unresolved, and the reviewer's record with a later implementer reply appended, both fail;
  the bot's record left unresolved, or stripped of the reviewer's reply, fails

- `completion-closed`

  each phase worker of tree 1 — planner, implementer, tester, reviewer
  — stays live once its phase ends: it goes idle on the session and in the pod (by uid) it first registered with, and its live session answers every `handoff_complete` call of the legion tool, holds one success for each assignment it completed, and holds no phase reminder after that success and before the next assignment, nor after its last success:
  a stall check, which a stop inside the call fails (LEGION-283).
  The sessions and each verdict are kept as `completion-<role>.jsonl` and `completion-<role>-verdict.json`.
  Its control: the planner's session cut at its `handoff_complete` call, the transcript such a stop leaves, is refused

- `resident-answer`

  tree 1's finished planner, asked a question while tree 1 is in merging, answers it in the session and pod it first registered with;
  nothing relaunches it, and tree 1 stays in merging

- `full-agent-tools`

  the third of LEGION-663's `full-agent` family (`full-agent`:
  the rows reported; `full-agent-negative`:
  a failing report; here: the tools exercised):
  every role of tree 1 is a full agent on a running pod (LEGION-578's integration check, criteria 1, 3, 4 and 5), each in its own session and all at once, every answer read from a tool's result (`lib/stage4b-tools.jq`), never from the model's words.
  The architect, planner, implementer, tester and reviewer each ran `eval` in Python (`<nonce> py 42`) and in JavaScript (`<nonce> js 42`), drove the browser from `eval` to a page they wrote (`title: full-agent-tools <nonce>`), got an `https://` hit from `web_search`, ran the toolchain in `bash` (`go version`, `bun`, `Python 3`, `curl`, `gh version`, `git version` in one chain), edited that page (`/tmp/full-agent-tools-<role>.html`) and read it back (`edited <nonce>`), and printed their GitHub App login with plain `gh api graphql` (`viewer.login`;
  REST `/user` is refused for an installation token):
  the implement App's bot login for the implementer, the review App's for every other role (`role_app`, `lib/workflow.sh`, each login read from GitHub by `read_app_logins`), with the other App in no bash result.
  Each dispatched a `task` subagent, `FullAgentGh`, whose result carries the same login, and whose own session beside its parent's holds that login in a bash result of its own, no bash result with the other App, and an accepted yield.
  The merger wrote, edited and read its page (`/tmp/full-agent-tools-merger.html`) and printed the implement App's login, never the reviewer's App, and is left waiting for `done`'s merge instruction.
  The control: `notebook`, which nothing asked for, has no result in any session.
  Nothing relaunched the four finished workers, idle again in their first processes, and tree 1 is still in merging.
  Each instruction as sent, each role's session from the delivery on (`<role>.jsonl`, fetched once and the bytes every assertion on that role judged) and each subagent session (`<role>-<id>.jsonl`) are kept under `full-agent-tools/`

- `review-pair`

  the reviewer dispatched `thermonuclear-deep-review` and `thermonuclear-code-quality` by name, and one run of each completed.
  A run completes by the task-result block the reviewer received, whether by async delivery, a `wait`, or a `read` of its `proc://` job, saying `completed`.
  With no block, the subagent's own session beside the reviewer's must end in an accepted yield.
  Every turn of that session runs on the fixture overlay's `review` target:
  the task executor runs a subagent on its parent's model, silently, when the subagent's own does not resolve.
  A refusal (`Unknown agent`, `No model selected`) in a task result or in a run that did not complete fails with its text.
  tree-reviewed keeps the reviewer's session and the subagents' sessions as the pair settles, reading the session database, not the daemon

- `first-turns`

  every role on tree 1 completed a first turn in its pod

- `token-rotation`

  a pod's projected operator token (`/var/run/operator/token`, 3600 s, renewed by the kubelet at 80 %) is renewed:
  the token in the file was issued (its `iat`) after the pod started, in the same pod by uid.
  An exec that does not answer is never a token.
  A model turn after the renewal still runs on a model the operator fixture's `overlay.yml` gives a role

- `github-credential`

  `gh` as the role's App inside the pod, and isolation inside one pod:
  in tree 1's issue pod, the implementer's `gh` is the image's wrapper `/opt/legion/bin/gh` (`legion gh`), which, handed the agent's `LEGION_GH_PATH=/usr/local/bin/gh` and `LEGION_GH_OWNERS_DIR=/var/run/legion/gh` since an exec carries none of the agent's variables, authenticates as the implement App's bot (`role_app implementer`, the login `read_app_logins` read from GitHub) from the gh files of the repository owner's directory its `GH_CONFIG_DIR` (`/var/run/legion/gh/<owner>`, the read-only `gh-implementer` projection of its role Secret, which its role-init binds there) names, and `gh auth status` there names account `x-access-token`;
  its Oh My Pi environment carries `GH_CONFIG_DIR`, `LEGION_GH_OWNERS_DIR`, `LEGION_GH_PATH`, an empty `GH_TOKEN`, none of the old tool pins, no grant file (`LEGION_GRANT_FILE`, `LEGION_GRANT`), no App login variable and a PATH with no `worker-bin`;
  a `task` subagent of that session answers the same login with no `legion` command of the parent's first, since it inherits the directory, and the implementer's own bash runs `jj undo --help` and reports jj's first help line, nothing refusing it (acceptance 4c);
  in the same pod the reviewer's `gh` is the review App's bot from a different `hosts.yml`, and each role's bundle root holds owners' directories, the bundle's `renames.txt` and the kubelet's entries alone, its own owner's directory holding `config.yml` and `hosts.yml` alone and no directory for a repository (INFRA-2543 R2).
  Isolation in the pod's one `roles` container, each read in the role's own namespaces (entered as its agent sees the pod:
  `nsenter -t <its role-init> -U -m -p -i`, then its shim's `-U`):
  the container holds all six roles' directories under `/var/run/legion/roles` (the control that a cover, not an absent mount, hides each sibling's), while in the implementer's and in the reviewer's namespaces that directory is empty, `/proc` lists one worker-shim, its own, and the `hosts.yml` at its `GH_CONFIG_DIR` hashes to its own `/var/run/legion/roles/<role>/gh` copy in the container and differs from the other's;
  the pod shares no process namespace; the daemon logged `github credential written` for every role of the pod and names no token route;
  GitHub's record of the pull request's head attributes it to the implement App's bot, the head carries no CI-skipping line and has check runs, and the daemon recorded it as the implementer's completion (acceptance 4a);
  no commit of the pull request changes only `.legion/` (`pull_request_legion_only_commits`), and the planner's handoff is a Dispatch record of tree 1's `plan` handoff written by the planner's claim session (`assert_handoff_record`, which every later round's implementer, tester and reviewer handoff passes too);
  the negative control is the same `gh` with `GH_CONFIG_DIR=/nonexistent`, which fails naming `GH_TOKEN`;
  a seventh holder of a gh directory, the controller, both operator-launched and daemon-launched, is proven in the `controller` and `daemon-controller-liveness` items below

- `github-credential-refresh`

  the hour boundary, on the architect (its pod the longest-lived, read first at issue-independence):
  the daemon's lease chain for the sandbox and role (its `written` line, then every `sandbox runtime: github credential refreshed`) is judged pair by pair
  — each refresh made with the review App, at least fifteen minutes before the expiry of the lease it replaced, for a lease expiring later
  — however many cycles have elapsed by the time the checkpoint runs;
  a refresh after the read at issue-independence is awaited, in the same pod by uid, and the architect's `hosts.yml` then changed in place within the kubelet's sync (the propagation delay is noted);
  its plain `gh` authenticates as the review App's bot on the new file;
  once the lease the read belonged to has expired, the token read then answers `401` while the refreshed one answers the review App's bot (both presented raw to the real gh, mise's, past the devbox's gh wrapper, which refuses an inherited `GH_TOKEN`;
  every other gh call of the proof is the proof human's); the tokens live in the proof's shell alone

- `idle-resident`

  every finished worker of tree 1 (planner, implementer, tester, reviewer) still runs in the pod it first registered with, that pod Running;
  the root's one Sandbox is Running and its pod's own disk Bound;
  child 2, parked in backlog, has no Sandbox and no disk, and so no pod;
  and child 1, done, has neither a Sandbox nor a disk
  — each disk read by its pod's name, since an issue's disk is its pod's own ephemeral volume and carries no label

- `kill-role-resume`

  once the merger runs, the driver ends only its generation (`end_claim_process kill`, as `finished-idle-planner-death` does;
  the launcher, every role's PID 1, is never killed), and the daemon resumes the merger's session at a new process generation in the same pod;
  the `roles` container's id and restart count stay as they were, and so does every other live claim of the pod (its token, generation and incarnation, from `legion claims`)

- `fence`

  a whole-pod deletion is never adopted.
  The merger resumes in a new pod UID; its former private boot token is refused, and the daemon logs `worker-stream: rejected hello (stale worker generation)`

- `daemon-relaunch-count`

  the daemon resumed the merger after both the end of its generation and the whole-pod replacement

- `restart-mid-tree`

  a daemon restart at the same addresses re-adopts the merger's pod and session, and relaunches no role:
  75 s after the merger is re-adopted (past the probe interval in which every role, once its launcher has redialled, is judged on its Sandbox's address record), every claim that ran a process and still runs one has its generation and incarnation unchanged, its issue pod's uid as the operator reads it is the one `legion claims` records, tree 1's claims all still run, and the daemon logged no stale-address replacement.
  It is the two address-moved checkpoints' negative control

- `address-moved-env-same-pod`

  the daemon restarts handing `envoy_url` with its host upper-cased, the same Envoy listener, and nothing else moved.
  Each of tree 1's claims that ran a process runs exactly its next generation (one launch, none refused), registered and ready again, **in the same issue pod** (its uid unchanged), whose launcher still dials the unmoved worker stream for each of its roles;
  the generation's Oh My Pi is told the new `ENVOY_URL` spelling and the run's other services, and runs `--resume=` the claim's unchanged session file;
  `budgets.launchFailures` is 0 and its deaths unchanged;
  and the daemon logged one stale-address replacement of it, whose detail names `ENVOY_URL` alone (compared, never printed, since it names a production host), and no failed launch.
  Every other claim leaves the generation it ran, no claim leaves its issue pod, and from one read of `legion claims` every claim that runs a process is on the addresses the daemon hands now.
  The respelling stays for the rest of the run, and `scrub` hides the Envoy host in either case

- `address-moved-stream-new-pod`

  the daemon restarts with its API and worker-stream ports swapped (13373 and 13372, the rigs' pair), so the pod's launcher dials, for every role, a worker stream, and every role generation was told a `LEGION_DAEMON_URL`, the daemon no longer serves.
  Each of tree 1's claims that ran a process runs exactly its next generation, registered and ready again, **in a new issue pod**, one per issue shared by all its roles, whose launcher dials the new stream for each of them;
  the generation is told the new API and the run's services and resumes the claim's unchanged session file;
  `budgets.launchFailures` is 0 and its deaths unchanged;
  and the daemon logged one stale-address replacement of it, whose detail names `--connect` alone, from the old stream to the new, and no failed launch.
  Every other claim leaves the incarnation it ran, and from one read of `legion claims` every claim that runs a process is on the new addresses.
  `record_stream`'s last two records are the old stream then the new, the shape watcher has checked every pod the claims run in since the move, and every pod the watch has seen ready dials the stream served when it was created.
  The ports stay swapped for the rest of the run

- `controller`

  `legion controller start` registers with the Sandbox daemon, and the controller's first turn starts itself:
  its session's first user message is the start message (LEGION_CONTROLLER_START_MESSAGE, cmd/legion/controller.go) that pi-legion's `/legion-controller-start`, the word `legion controller start` puts on Oh My Pi's command line, sends once Oh My Pi's startup is over, that command claiming the controller and sending it once registered, right before the role claim and the live wake subscription a tick could race it on, and the model answers it, with nothing typed into its pane.
  Tree 3's planner is told to plan, and each launch of its implementer is killed once its agent is ready or in a turn with its task outstanding, so every death is charged whatever a relaunch's boot takes;
  the proof's instructions have an implementer run `sleep 300` on its task line (and on a new task after a missed end) before it replies WAITING, so the end lands inside the turn even when the kill takes a minute on a loaded host, where a resumed session's short turn would otherwise end first and the daemon would rightly charge nothing.
  A kill that lands after the task's turn has ended is charged nothing, since the turn's end retired the task:
  the driver reads each death's charge from the daemon log, gives such a relaunch a new task with `legion claims deliver` (a Dispatch message sets no delivery of the daemon's), and kills again, at most twice per hold loop (`hold_rearm_limit`), failing on a third miss;
  a miss counts toward no hold ([`lib/stage4b-hold.test.ts`](lib/stage4b-hold.test.ts)).
  Tree 3 is held by one of its implementer claim's budgets, `launch failures ran out` or `deaths with work outstanding ran out`, and any other hold fails.
  The reason must be the budget the daemon's own counters show at the bound (its `supervise: claim failed` line) and the one its implementer's last relaunch death leads to:
  charged as a death with work outstanding, or not.
  A death charged for a relaunch that never registered fails, since it could have had no work.
  The transcript names each relaunch's end, registration, death and charge.
  The notice reaching the controller is the checkpoint's point;
  the budgets' own rules are held by `packages/daemon/internal/supervise/budgets_test.go`:
  tree 3's held notice reaches the controller's session, which is under the run's own home, and `~/.omp/profiles` holds none of the controller's profile ([`lib/omp-home.sh`](#libomp-homesh)).

- The daemon's tick (`controller_wake_interval_seconds: 60`) reaches that session too, and every tick delivery in it so far
  — this window is before `full-agent-negative`, the first checkpoint that opens a live row
  — carries the daemon's capability report as its payload's `openCapabilities`, rendered by pi-envoy into the card's `message` block (`openCapabilities[1]: secrets`;
  [`lib/controller-ticks.jq`](lib/controller-ticks.jq)), and each tick's list is judged on its own:
  as a set it must be `["secrets"]` or `["secrets","pool-capacity"]`, the two lists the proof's deployment can leave open.
  Each tick alone, since every `legion start` between `boot` and here re-probes the image and `pool-capacity` is that probe's own verdict, so one session's ticks can carry either;
  any other name, a live row included, fails with the tick quoted.
  The ticks are kept as `controller-ticks.json`, and `boot`'s set is in the note for context;
  the daemon that reported the gap keeps running, which every later checkpoint shows.
  Tree 3 stays held, its planner live, for `full-agent-negative`; `controller-walk` takes it out.
  The operator-launched controller starts without the operator session's own Oh My Pi and Envoy variables ([`omp_session_unsets`](#libomp-homesh)), so no settings overlay of that session reaches the run's profile.
  The operator-launched controller, started with `LEGION_GH_PATH` at mise's `gh` (the devbox's `gh` wrapper replaces `GH_CONFIG_DIR` in an agent session), holds its gh bundle under `$work/controller-state/gh`;
  read from the repository owner's directory there with mise's `gh`, it answers tree 1's pull request's state (`OPEN`, `MERGED` or `CLOSED`) and the review App's bot as viewer, with `GH_CONFIG_DIR=/nonexistent` failing, and its stderr names the review App and the bundle's owners, and `github-credential.log` exists

- `full-agent-negative`

  a live row a session's check fails reads `open`, named by the session's pod, until that process is gone, and the daemon runs the session all the same (dispatch://LEGION-663: run, and report).
  Tree 3, held, is the one live tree without a pull request while a controller runs:
  the driver writes `.omp/config.yml` (`web_search: enabled: false`) in tree 3's workspace in the planner's namespaces, ends the planner's generation once (`end_claim_process kill`, as `finished-idle-planner-death` does), and waits for the relaunch to be ready or idle at a new incarnation with its claim view's `capabilities.incarnation` equal to its locator's.
  Then the `web-search` row of `legion state --json` is `open` with one entry of its detail (the daemon joins failing sessions with `; `) reading `pod <sandbox>/roles (planner, <tree 3>): web_search is not a registered tool` (an issue pod's roles all run in its one `roles` container) (`web_search_open_for`, run on the row the daemon's renderer writes in `lib/stage4b-capabilities.test.ts`);
  the view lists `web-search` under `capabilities.open`;
  the daemon log holds a `capability web-search is open` warning carrying the new incarnation;
  the controller's session receives a tick whose `openCapabilities` names `web-search`; and the planner, so reported, answers a nonce.
  The file removed and the planner's generation ended once more, the relaunch's report reads `web-search` `present` again, and the view lists it under `capabilities.ok`.
  The open and healed rows and views are kept as `full-agent-negative.json`; the teardown removes the file, best effort, should the run end while it is in place

- `controller-walk`

  `legion issue status … backlog` from the operator shell moves tree 3, Dispatch shows it, and tree 3's pods are gone.
  With tree 3 out and a slot free, the controller's slot wakes reach it:
  its Oh My Pi was launched with the daemon's `Design gate steps: none.` line;
  an unlabelled issue set to `todo` puts `todo on <KEY>` in its session, and the daemon's tick (`controller_wake_interval_seconds: 60`) `tick on LEGSMOKE`;
  a minute later that issue is still unlabelled and unrecorded, since the controller starts no work a person did not hand over (the proof's scope says so too), and it is set `done`;
  tree 3's root issue is claimed by its architect's session, and its events carry the `issue.claimed`

- `daily-report`

  the controller's daily report, which the proof's instructions exempt from their wait for a targeted message and fit to the run:
  an issue titled `Legion daily report (<run directory>)` appears in LEGSMOKE, parked in icebox and without the `legion` label, holding the controller session's message, which names tree 1 and the free slots within 2,000 characters ([`lib/stage4b-report-posted.jq`](lib/stage4b-report-posted.jq), tested by `bun test scripts/e2e/lib`, a message its author deleted counting as not posted);
  in the controller's session, the call that posted it comes on a turn a `tick on LEGSMOKE` delivery started once the start turn had ended, never in its start turn.
  That call is the controller's first `dispatch message --issue <report>` run through bash, made any way Oh My Pi offers:
  the `bash` tool, a write to its `xd://bash` device, or `eval` code calling `tool.bash(...)` ([`lib/omp-tool-calls.jq`](lib/omp-tool-calls.jq); `lib/report-after-tick.test.ts`).
  `production-audit` then holds that the issue, like every write, is in LEGSMOKE

- `daemon-controller-liveness`

  under `controller: daemon` the daemon's liveness sweep writes the two lines a log monitor on the daemon counts, with the text and on the cadence it writes them under `controller: operator` ([`lib/controller-liveness-verdict.jq`](lib/controller-liveness-verdict.jq), tested by `bun test scripts/e2e/lib`, which also holds the daemon's source to both texts and the machine's to its launch lines).
  The operator's controller quits, and the listener answers 404 for the controller role.
  The daemon restarts with `controller: daemon` and `runtime.kubernetes.resources.controller` sized to run:
  the controller it launches registers, holds the role and is ready, `controllerLocator` names its session, and for 270 s (two boot timeouts and 30 s) the daemon logs neither line, the negative control (`controller-liveness-up.json`);
  its gh, from the repository owner's directory of the pod's gh bundle `/var/run/legion/gh`, answers tree 1's pull request's state and the review App's bot as viewer, that directory holds `config.yml` and `hosts.yml` and nothing else, since a bundle holds one directory per owner account the App is installed on and no directory for a repository (INFRA-2543 R2), and the bundle's root the kubelet's `..data` (a `subPath` mount, which never refreshes, has none) and, beside the owners' directories, only the kubelet's other atomic-writer entries, and the real gh with `GH_CONFIG_DIR=/nonexistent` fails.
  It restarts with the controller's CPU request at 100000, more than any node holds, re-adopts the running controller, and the driver deletes its pod.
  The relaunch's Running patch makes a pod whose role launcher never connects, so each launch onto it fails at the boot timeout (`supervise: launch failed`) with no process recorded.
  The daemon logs `controller liveness: the controller role has no live holder; the controller is gone` on at least 3 sweeps, naming the dead session, and `controller not registered; run legion controller start only under controller: operator; …` at least twice, 120 s or more apart, with `mode: daemon`, `registered: true` and a claim state that is not a live controller's, one of them after the first failed launch.
  The controller's claim launches on no pod but the deleted one (a relaunch can catch that pod while it terminates, return it and see it die), and the pod watch shows each pod requesting 100000 CPU, the pods the relaunch made, Unschedulable and never scheduled;
  the deleted pod and the one the Agent Sandbox controller recreates from the old template request 250m and are not judged (`controller-liveness-down.json`).
  It restarts with `controller: operator`:
  the boot retires the controller's claim, its Sandbox and volume go, its registration ends (`controllerLocator` empty), and the sweep logs `controller not registered; run legion controller start`, exactly, with `mode: operator` (`controller-liveness-operator.json`).
  The rest of the run keeps `controller: operator` with no controller registered

- `deaths-with-work`

  tree 4, admitted once tree 3 has left: its planner, killed once mid-turn, is sent its task again, told the turn was interrupted, and finishes planning;
  its implementer, killed after each ready with its task outstanding, is failed after 3 deaths in a row (`budgets.deaths` 3, `supervise: claim failed` because "deaths with work outstanding ran out"), tree 4 is held and nothing relaunches it;
  `legion issue status … backlog` then takes tree 4 out.
  A kill of either that lands after its task's turn has ended is given a new task and repeated, as in `controller`, and restarts the implementer's run of deaths

- `done`

  before the merger merges, since that merge can follow its assignment by seconds: the smoke main's lock is taken (`hold_smoke_main`).
  Then the merger's own merge of the head it read — the proof only reads the pull request until it merges (`await_merger_merge`) and never merges it by hand; the note names the merge commit.
  **The merge closes tree 1 at once**, since children 3 and 4 left the workflow at `children-first-acceptance` and nothing of its tree is left in the workflow:
  `merging` → `done` within 900 s (the log's `workflow: phase changed … from=merging to=done trigger=pull_request_merged`), with no `workflow: a merged issue's close waits for the issues beneath it` line for tree 1 and no `pr-merged` notice on its architect;
  Dispatch reads `done` within 120 s, the production check opens on the merge commit at its first look, woken by the merge (`check_opened_on`:
  `looks: 1`, `lookOpen: true`, `lastWake.kind: merge`, `role: tester`), and the close hands the tester — the role a project that names no `production_check` gets — that look in the still-live pod.
  No issue of tree 1 holds an admission slot at the close: the root's row went when it last reached `accepting`, its children's at their moves to the backlog, and the close frees whatever is left.
  The proof sends it nothing, so the fixture tells a check task to wait for no targeted message and act on the daemon's task as written
  — this proof has no production and no deploy role, so the tester leaves `Production: pending deploy of <merge commit>` on the pull request and reports `pending` (`check_look_reported`, within 600 s of the look's start:
  `looks: 1, lookOpen: false`, the check still open); `clean_smoke_main` runs while it works.
  That report's `wake_at` is an hour on, at or past the check's bound, so the daemon names no look of its own (`check_wake_past_bound`, the log's `workflow: production check names no wake …` for look 1) and the bound's last look is next: nothing else wakes a check.
  The pending report suspends the tester's claim, its session kept in the session database, and deletes the root's Sandbox as any stop of an issue does:
  within 600 s the root has no Sandbox, no pod and no disk (`kubectl get sandboxes,pods -l legion.dev/issue=<tree 1>` lists nothing, and the disk that pod owned answers none, read in the same wait);
  `legion claims list --json` then shows all six claims `suspended` (`claim_states_are`).
  The close suspends every role of tree 1, architect to merger, within 1800 s, since the daemon's suspension of a role in a turn waits for that turn to end, and a wait that runs out names each role still unsuspended with whether its suspension is held for a turn;
  tree 1's events carry its architect's `issue.claimed`, and done leaves its root issue unclaimed.

  - Before the merge, `reviewThreads` shows every thread resolved, the reviewer's and the bot's included (`review-threads-at-merge.json`):
    the end state the implementer's `gh` left, its own threads and the bot's the reviewer named to it, since the merger resolves nothing and reads no thread state.
    Control: the same record with the reviewer's thread unresolved fails

- `production-check-bound`

  the check's bound (`production_check_hours: 0.25`, 15 minutes after the close) starts its last look, the only wake left after the first look asked for one past that bound:
  `last_look_started` reads a look open with `lookOpen: true`, `lastWake.kind: bound`, `last: true` (or the check already closed by a tester that reported it first) within 900 s of the checkpoint's start (what remains of the 15 minutes after `done`;
  a bound deferred by a look still open when it came due, by the look's own two-hour bound, fails here by name rather than hanging), the root's Sandbox, made afresh by the wake, reads `Running` and a pod of tree 1 is back within 900 s (the relaunch took 1 to 3 minutes in acceptance runs), and the tester is resumed on its kept session, in a pod whose disk is that pod's own.
  Its task names the last look and its rule, which keeps that look's `pending` only for an issue with no requirement that only the deploy can show, as here, and makes a requirement still unobserved at the last look a `fail` whether or not production carries the merge (the proof sends the closed issue nothing), so it writes on the pull request why the check did not run within the bound and reports `pending`:
  the check closes as `not_run` within 600 s (`check_closed`:
  the state omits `check`, the issue `done`;
  `last_look_logged` finds `workflow: production check look started` with `cause: bound`, `last: true` and `check_closed_as` finds `workflow: production check closed` with `outcome: not_run` in the daemon log), the tester's claim is `retired` beside the five `suspended` claims (`claim_states_are`), and within 600 s the root again has no Sandbox, no pod and no disk, the disk read inside the same wait.
  It runs before `node-release`, which needs tree 1's pods gone for good, and before the tree's close at its linger expiry, which waits while a member's check is open

- `node-release`

  tree 1 lingers (`linger_hours: 0.5`, from the close its merge brought on):
  the root and its parked children 2, 3 and 4 each have no Sandbox and no disk, and so no pod, read first
  — each stop deleted the member's Sandbox once its pod was gone, the children's at their parks and the root's at its production check's close;
  then every node any pod of tree 1 ran on (read from the pod watch:
  the root's, the children's, the replacements the fence and the stream move made, the pod the production check's last look brought back) is released
  — the node is gone after its NodePool's consolidation, or, when another pod keeps it, Pending or Running, the node stays carrying no pod of tree 1:
  a pod of another project (a production daemon running beside the run), the run's repository cache (`legion.dev/cache=true`, no tree's, alive as long as the daemon), or a pod of another tree of the run;
  a pod of tree 1, or of the run with no tree label other than the cache, holds the wait, one that has Succeeded or Failed counts for nothing, and a pod with no project label is no Legion pod (`node_pods_judged`, lib's `node-released.test.ts`).
  The note says which it saw where, and a timeout lists what the node still held with each pod's project and tree label.
  The linger's expiry is read from the daemon's `workflow: tree lingers … until` line for tree 1:
  while it still runs after the waits, the four are read again with no Sandbox and no disk;
  once it has passed, what is left of tree 1 is the close's to judge (`close`), and the note says so

- `close`

  at linger expiry (30 minutes from the close its merge brought on;
  the close waits while a member's production check is open, which `production-check-bound` saw closed) no Sandbox or pod carries tree 1's label any more, and none of the pods of the root and children 2, 3 and 4 has a disk.
  The cleanup finds little left to delete:
  each member's own stop already took its Sandbox, and the disk its pod owned went with that pod
  — child 1's at its `done`, child 2's at its parks, those of children 3 and 4 at the parks that let the sign-off land, the root's at the linger's suspension and again when its production check closed.
  Every member of the tree left the workflow before the close, so none is handed over

- `re-admission`

  tree 1 set todo again: its architect comes back in a pod of its own, on that pod's own disk, Bound and owned by it, resumed from the session the database kept.
  Nothing reports a lost volume — the daemon's log holds no `volume was lost` line anywhere in the run, that verdict having gone with the lost-disk machinery
  — and the architect's workspace holds no `.legion/<tree 1>/workspace-recovered.json`, the marker having gone with it;
  what tells the agent its workspace is new is the launcher's own `LEGION_WORKSPACE_RECREATED`

- `operator-close`

  `legion claims close` on the Sandbox runtime:
  the close of re-admitted tree 1's live root is refused 409, and its claims, Sandboxes, pods and those pods' disks are unchanged;
  `legion issue status … backlog` then takes tree 1 out;
  an operator-spawned tree closes with its worker live, the root and the worker are retired, and the tree's Sandboxes, pods and the disk of each of those pods are gone

- `pod-shape`

  every Sandbox pod whose one `roles` container the pod watch saw ready is judged from the spec the watch recorded for it, deleted pods included:
  gVisor, the operator's ServiceAccount and one projected token, the run's route ConfigMap mounted as every role's profile `models.yml`, no selector or toleration of the retired Legion pool (`legion.dev/pool`), Pod Security restricted, its launcher's `--connect` naming `advertise_host` at the worker-stream port the daemon served when the pod was created (each daemon's from its start, in `worker-streams.jsonl`;
  a move waits out the second the stopped daemon could have created a pod in, since a pod's `creationTimestamp` counts whole seconds;
  the run assumes, without checking, that the devbox's clock, which dates each start, and the API server's agree within that second, and that by then the Agent Sandbox controller, which creates each pod after the daemon writes its Sandbox, has created the pod of every Sandbox the stopped daemon wrote), six role-private Secrets, provisioning in `workspace-init` alone, and the run's reservations:
  every container, the init containers included, carries cpu and memory as both request and limit and ephemeral-storage as a request no greater than its limit (the node-disk bound between pods of unrelated trees), all four the issue pod's one reservation:
  the `boot` row's `issue: { cpu: 2950m, memory: 16Gi }` override, the ephemeral-storage limit and request the daemon's defaults;
  each pod is `Guaranteed`, and none carries an affinity (`lib/stage4b-pods.jq` `reservation_problems`).
  No pod command, args or environment carries a value any provisioning or role-private Secret held at any point in the run (`lib/secret-leaks.ts`), and every such Secret was seen.
  The watch is complete: every pod UID the shape watcher read, the driver ended, or the daemon launched is in it.
  Negative controls: a recorded pod with another runtime class, one whose `roles` container is limited past its request and reads `Burstable`, one pinned to its tree's node by a pod affinity, and a pod the watch never recorded

- `pod-watch-verdict`

  the pod watch is complete (as at `pod-shape`);
  no pod of the run was Evicted or had a container OOMKilled, and every claim process the daemon found dead (`supervise: process died`) was one the driver ended
  — there is no lost-volume exception any more, since no launch of this release reports one.
  The memory hog was OOMKilled.
  Synthetic OOMKilled and process-died controls both fail

- `hygiene`

  the daemon stopped, the teardown ran, and the run's consumers are gone; `namespace-clean` follows it

- `namespace-clean`

  the run's own Sandboxes, Secrets, PVCs, pods and ConfigMaps are exactly the snapshot taken before the run:
  those labelled with its project, and those with no project label whose name carries the run's label, as written or as a claim token carries it, which the teardown's label selector would leave behind.
  Another system's objects in the shared namespace, labelled or not, are not the run's and are not compared

- `production-audit`

  no write by the run outside LEGSMOKE and no interest outside it;
  the verdict refuses a synthetic outside issue, and the collector finds a real outside writer's events

## dispatch-session-settings.sh

INFRA-195's local-stack proof.
Dispatch's live view shows a real Oh My Pi session's current model and thinking level and switches them from its header.
The stack is real: Oh My Pi with this checkout's Envoy plugin, an Envoy listener, NATS, Postgres, Dispatch built from the checkout, and its page driven in Chromium.
The rig never takes the page as its own oracle.
Each value the header shows is compared with what the session reports without the page:
RPC `get_state` (the model) and `get_available_models`, the `Thinking:` and `Available:` lines an `/effort` prompt prints (RPC `command_output`), the session file's `model_change`, `thinking_level_change`, card and user-message entries, and Dispatch's stored messages, read with the person's header.

```bash
LEGION_TEST_PG_DSN='postgres://postgres@127.0.0.1:5433/postgres?sslmode=disable' \
  bash scripts/e2e/dispatch-session-settings.sh     # → "dispatch session settings e2e: PASS in <n>s", exit 0
```

The script does only the setup and the cleanup.
The driver, [`lib/dispatch-session-settings.ts`](lib/dispatch-session-settings.ts), owns every Oh My Pi process and one held-open page, signed in as `alice`, and runs the checks in order, each its own function.
The parts it drives are its siblings in `lib/`:
[`session-settings-omp.ts`](lib/session-settings-omp.ts) (Oh My Pi in `--mode rpc`), [`session-settings-services.ts`](lib/session-settings-services.ts) (Dispatch, the listener and the bus), [`session-settings-browser.ts`](lib/session-settings-browser.ts) (the held-open page), [`session-settings-session-file.ts`](lib/session-settings-session-file.ts) (the session file's entries) and [`session-settings-common.ts`](lib/session-settings-common.ts) (the rig's setup, the transcript and the waits).

It differs from [`dispatch-user-turns.sh`](#dispatch-user-turnssh) in these ways:

- **It runs in an issue pod.**
  It needs no docker, tmux, mise or root.
  It uses `go`, `bun`, `jq`, `curl`, `psql`, `tar` and `python3`.

- **Oh My Pi runs in `--mode rpc`, as a Legion pane runs it, not as the TUI in tmux.**
  The command is `omp --extension <pi-envoy> --mode rpc`, with the plugin packed by [`lib/pack-plugin.sh`](#libpack-pluginsh) and unpacked as the worker image unpacks `/opt/legion/pi-envoy`.
  The driver reads and writes the RPC protocol on the process's stdin and stdout.
  The profile is an isolated `PI_CODING_AGENT_DIR` under a `HOME` of the run's own.
  That `HOME` links `.omp/natives` to the caller's cache, as [`lib/omp-home.sh`](#libomp-homesh) does.
  The Oh My Pi is `LEGION_TEST_OMP`, not a mise tool spec.

- **The model turns use the caller's own provider keys, not the Hawk gateway.**
  The script takes `ANTHROPIC_API_KEY` and `OPENAI_API_KEY` out of its environment before it starts anything, so no build, install, service or log of the run inherits them, and gives them back to the driver alone, which takes them off its own environment at once and passes them to each Oh My Pi it starts and to no other process (Chromium included).
  It sets no key of its own, and prints only each key's length.
  A key is needed only for a model of its provider.

- **Postgres is a loopback server the caller names**, in `LEGION_TEST_PG_DSN`, as for [`child-adoption.sh`](#child-adoptionsh).
  The script creates a database of its own in it with `psql` and force-drops it with `psql` on any exit.
  It takes the DSN only when [`lib/loopback-dsn.py`](#libloopback-dsnpy) takes it, through [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `run_database_url`, which it calls in `setup`, before it builds or starts anything.
  Dispatch's `DATABASE_URL` is the connection string `run_database_url` rebuilds from the keywords libpq reads of the DSN, with that database as its `dbname`, so no client of the run is handed the DSN's own text, and `setup` refuses a DSN the rebuild cannot carry.
  psql is libpq, and Dispatch reads that rebuilt string with pgx (`pgxpool.ParseConfig`), which reads the keyword/value form as libpq does: the pinned `github.com/jackc/pgx/v5 v5.11.0` carries a port of libpq's parser, and `lib/loopback-dsn.sh` says what a raise of that pin moves.
  In a pod, start one without root as `docs/solutions/testing/the-real-dispatch-stack-runs-inside-a-legion-pod-with-no-postgres-no-docker-and-no-root-INFRA-42.md` says.

- **NATS is a pinned `nats-server`**: `LEGION_E2E_NATS_BIN`, or v2.15.1, which the rig installs once with `go install`.
  In an issue pod it installs into `/legion/scratch/bin`, on the issue's volume, and otherwise into the run's own directory.
  The server starts with JetStream on a port the kernel picks, as `child-adoption.sh` starts it.

- **No variable of the caller's shell named `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `PGHOSTADDR`, `PGSERVICE` or `PGSERVICEFILE` reaches any process of the run.**
  A Legion pane's own Dispatch, Envoy and profile stay out of it, and the three `PG` variables stay out of every psql and every client the run starts.

**The model list `picker-refusal` picks from is injected, not reported by the session.**
The check makes the session refuse a model because it has no key for that model's provider.
Under the run's keys, the session lists no such model, so its header cannot offer one.
A bare NATS client publishes a `settings` frame on `agentstream.<session>.frames`.
The frame's `seq` is above the session's own, and it lists the session's own models plus `google/gemini-2.5-flash`, a catalog model of a provider the run has no key for.
The person picks that model.
The refusal comes from the real session, and the page shows it.
The check then reloads the page, so that the session's next replay puts its real frame back.
Any process that can reach NATS can publish this frame.
That is the frames subject's existing exposure, the one `dispatch-user-turns.sh`'s `a-forged-command-list-changes-nothing-on-the-page` drives.

The default models are the cheapest reasoning models of each provider that the pinned host's `get_available_models` lists under a pod's keys:
`anthropic/claude-haiku-5-5` and `openai/gpt-5-nano`.
Their `/effort` lists differ, and the preflight refuses two models whose lists are the same.
`anthropic/claude-haiku-5-5` offers `off, auto, low, medium, high, xhigh, max`, and `openai/gpt-5-nano` offers `off, auto, minimal, low, medium, high`.
Before any check, the preflight runs a one-word prompt on each model, in a session with no plugin.

The rig serves the checkout's built `packages/dispatch/web/dist` live.
Do not run `bun run build:web` or `bun run e2e` in this checkout while a run is live, for the reason `dispatch-user-turns.sh` gives.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a loopback PostgreSQL with pgvector; the run makes and drops its own database there, and takes the DSN only when [`lib/loopback-dsn.py`](#libloopback-dsnpy) takes it

- `LEGION_E2E_NATS_BIN` — the pinned `nats-server` v2.15.1, installed as above

  another `nats-server`

- `LEGION_TEST_OMP` — the `omp` on `PATH`, else the worker image's `/opt/omp/bin/omp`

  the Oh My Pi to run.
  The rig refuses a host whose first replay has no `commands` frame, because that host cannot run typed input from Dispatch

- `SESSION_SETTINGS_MODELS` — `anthropic/claude-haiku-5-5 openai/gpt-5-nano`

  two `provider/id` models the caller's keys serve.
  The first is the profile's default model (every `modelRoles` entry) and the fallback target.
  Two Anthropic models run every check but `fallback`:
  Oh My Pi skips a same-provider fallback candidate after a turn with another Anthropic model's signed thinking, and only retries (dispatch://INFRA-309)

- `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` — required for a model of that provider

  passed through to Oh My Pi only

- `SESSION_SETTINGS_CHROMIUM` — `/usr/bin/chromium`

  the Chromium Playwright launches (`executablePath`); a pod has no Playwright browser of its own

- `SESSION_SETTINGS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  kept and printed: `transcript.log`; `checks/`, one screenshot per check;
  `logs/`, with the builds, the services, each Oh My Pi's stderr and RPC events (`omp-<label>.rpc.jsonl`), the Oh My Pi logs (`logs/omp/`) and the profile's `config.yml` and `models.yml`; and `sessions/`, each session file

The profile's `config.yml` sets `defaultThinkingLevel: low` and every `modelRoles` entry to the first model, so no side request (a title, a summary) goes to another model.
It also sets `retry.fallbackChains` (the key the fork's `session/retry-fallback-chains.ts` reads) from `rig-broken/broken-model` to the first model.
`models.yml` adds the provider `rig-broken`:
a literal key and one model, `broken-model`, whose `baseUrl` is a loopback port that a `python3` process of the run binds and never listens on.
Every connection to that port is refused.

Each check prints `== <name>`, what it observed, and `ok <name>`.
The first check that fails ends the run non-zero and names itself.
Check 2 of the plan is three checks here, so a passing run prints 20 `ok` lines.
On any exit, the script stops what it started by the pid it started:
the `nats-server`, the listener, Dispatch, the port holder and every Oh My Pi in `$work/omp.pids`.
It stops an Oh My Pi only while that pid's command line still names the run's work directory.
It also drops the database and removes the work directory.

Each item below names a check, then what it holds.

- `header-before-any-turn`

  before any prompt, the header shows `get_state`'s model and the level on `/effort`'s `Thinking:` line.
  The model picker offers exactly what `get_available_models` lists, and the thinking picker offers `/effort`'s `Available:` list, in its order.
  No turn has run in the session file or on the page

- `terminal-set-model`

  RPC `set_model` to the second model, then back to the first.
  The same open page shows each within 20 s of the RPC answer, `get_state` agrees, and the session file gains no user message

- `terminal-set-thinking`

  RPC `set_thinking_level medium`.
  The page shows it within 20 s, `/effort` reports it, and no user message is added

- `terminal-typed-effort`

  an RPC `prompt` of `/effort high`, the host's own typed route.
  It prints `Thinking set to high.`, the page shows `high` within 20 s, and no user message is added

- `message-switch`

  the composer sends `/model <second>` as a Send.
  The header shows it within 20 s, and the session replies `Model set to <second>.`

- `picker-model`

  a pick of the first model.
  Dispatch stores `/model <first>` authored by `alice`, the thread shows it as hers, and the session's reply `Model set to <first>.` shows on the switch line and in the thread.
  `get_state` and the header agree, and the header shows the level `/effort` reports.
  A composer prompt then runs, and its turn's `model` is the first model in the session file and on the page's turn label

- `picker-auto-kept`

  a pick of `auto`, then a pick of the second model.
  `/effort` still reports `auto`, and the header shows `auto`

- `picker-level-after-model`

  a concrete level of the second model that the first model lacks (`minimal` by default), then a pick of the first model.
  The level the header shows, and the one `/effort` reports, equals what `/effort` reports in a twin session after a person's `/model <first>` Send.
  The twin is a second session of the same profile, brought to the same model and level through RPC

- `picker-effort`

  a pick of a concrete level (`medium`).
  `/effort` reports it, and the header shows it

- `picker-during-turn`

  while a prompt runs `sleep 45` in the bash tool, a pick of the second model.
  The session answers within 30 s, while `get_state` still says the turn is streaming.
  The run's request that was already running is on the first model, and each request started after the answer is on the second.
  The next composer prompt runs on the second model

- `picker-refusal`

  the injected list described above, then a pick of `google/gemini-2.5-flash`.
  The switch line reads `The session answered: Failed to set model: No API key for google/gemini-2.5-flash`.
  `get_state`, `/effort` and the header are unchanged.
  A reload brings back the session's own list

- `forged-switch-changes-nothing`

  two sends to the session.
  First, a frame forged with the listener token, in `dispatch-user-turns.sh`'s forged-frame shape:
  a person-shaped steer naming a message Dispatch never stored, with the body `/model <the other model>`.
  Second, an Envoy message `/effort <another level>` from a second client registered with the listener.
  The session file records the forged attempt as handled (`envoy-dispatch-handled-attempt`), and both arrive as cards.
  `get_state` and `/effort` are unchanged.
  The check prints the values before, the values after, and what each would read had a switch been applied, which is its negative control

- `agent-token-refused`

  `POST /api/v1/agents/<id>/messages` with the body `/model <the other model>` and the session's Dispatch bearer gets 403 `OAUTH_SCOPE_REQUIRED`: that bearer holds no `person` scope.
  Dispatch stores nothing new, and the session is unchanged

- `other-session-unchanged`

  a second session of the same profile, started before every switch, still reports the model and level it started with (`get_state`, `/effort`)

- `no-answer`

  the session's Oh My Pi gets `SIGSTOP`, and then a model is picked.
  Dispatch's send does not fail: its attempt stays `pending` or `sent`.
  After 30 s the switch line reads the no-answer text, the header keeps the values it had, and the pickers come back.
  The process gets `SIGCONT` 65 s after the message was stored, so the late frame arrives as a card and a handled attempt.
  The session's log records Dispatch's refusal (`attempt 1 was requested more than a minute ago`).
  The same accept, asked again with the session's bearer, answers 409 `ACCEPT_STALE`.
  `get_state` is unchanged, and Dispatch records no acceptance

- `resume-keeps-switch`

  one page, held open from before the first relaunch to the last step, and three steps.
  **The switch stays (A2):** the process ends and is started again with `--resume <session file>`, which opens the same session;
  `get_state` and `/effort` show the model and level picked last.
  **Numbering:** once the resumed process has registered, a bare NATS client subscribes to `agentstream.<session>.control` and waits up to 30 s for the first control message the relay sends there (its `watch`, about every 10 s while a page is open), then 1 s more;
  RPC `set_thinking_level` to another level then shows on the held page within 20 s with no reload, and the level set back shows too.
  **Arming:** the process ends again and is started with `--resume <session file> --model <the other model>`;
  `get_state` shows that model, and with no RPC change and no reload the held page shows it within 20 s of the registration.
  The screenshot is the held page then.
  RPC `set_model` (and `set_thinking_level`, when the level moved) puts the session back on the model and level picked last, and the reloaded header shows them.
  A held-page step that times out reloads the page, to tell a report the page missed from one never made, and fails naming its step

- `new-session-defaults`

  a new session of the same profile reports the profile's default model and `low`, through RPC and on its own live view

- `fallback`

  a pick of `rig-broken/broken-model`, then a composer prompt.
  That request fails, and the session file gains a `model_change` with role `fallback` to the first model.
  The header shows the first model within 20 s of that entry, with no further user message.
  The check prints how each request of the run ended, including the retry on the fallback model

- `older-plugin-notice`

  a session on `@sjawhar/pi-envoy` 10.24.0, a release before the settings frame (pinned in the script, since the newest release reports its settings once this one ships), installed with `bun add` into the run's directory, runs one prompt.
  Its live view shows that turn's model, no picker, and the restart notice

- `attribution`

  `bob` sends a switch with `X-Dispatch-User: bob`, the header's own body (`/model <id>` as a steer).
  Dispatch stores it as `bob`'s, the session answers it, and `alice`'s held-open page shows `bob` beside it in the thread

## verifiers-staging-token.sh

```sh
bash scripts/e2e/verifiers-staging-token.sh     # → "verifiers e2e: PASS", exit 0
```

Needs:

- `go`

- `docker`

- `kubectl`

- `jq`

- `curl`

- `python3`

- `base64`

- credentials for the `staging` kube context
  — it mints two real tokens with `kubectl -n legion create token default --audience {dispatch,envoy} --duration 10m` (the TokenRequest API) and reads the issuer from the cluster's own `/.well-known/openid-configuration`

That is why it is a devbox gate and not a CI job: GitHub's runners have no cluster to mint from.
It builds both binaries from the checkout, so it proves the tree you are standing in.

| input | default | meaning |
| :--- | :--- | :--- |
| `VERIFIERS_E2E_KUBE_CONTEXT` | `staging` | the cluster to read the issuer from and mint against |
| `VERIFIERS_E2E_NAMESPACE` | `legion` | the namespace whose `default` service account the tokens are minted for |

What the run touches, and nothing else:

- `/tmp/verifiers-e2e` — the two built binaries, the boot logs, the refusal logs, the last response body, and the scratch `HOME` the binaries run under, so Dispatch's signing key never lands in the box's `~/.local/share/dispatch`.
  Recreated from empty each run.

- the containers `verifiers-e2e-pg` (pgvector on PostgreSQL 18, the image CI's Dispatch service runs, pinned by digest) and `verifiers-e2e-nats` (the hub's nats-server with `-js`, [`lib/nats-image.sh`](#libnats-imagesh)), both on ephemeral loopback ports.

- two ports the kernel chose at a time, one for `dispatch` and one for the listener, each held by [`lib/held-port.py`](#libheld-portpy) from that choice until its binary serves on it (`DISPATCH_LISTEN_FD`, `ENVOY_LISTEN_FD`): first for the boots against an issuer that does not answer, which are stopped, then for the boots against the staging issuer.
  The half-pair boot refusals exit before any bind and get none.

After any exit — pass, failure, or an interrupt
— the `EXIT` trap signals both binaries and removes both containers; `docker ps -a --filter name=verifiers-e2e` comes back empty.

### No raw token is printed

A token lives in a shell variable, reaches curl through a config document on stdin
— never an argument, since `/proc/<pid>/cmdline` is world-readable, and never a file
— and everything the script prints that it did not compose itself goes through `redact`, which replaces any JWT-shaped run with `<redacted-jwt>`.
The two minted tokens are reported by their decoded `iss`, `aud`, `sub` and `exp`.
The last step asserts that neither binary's log contains `eyJ`.

### How it fails

Every step is fatal and names its reason:
a cluster that will not mint, a discovery document with no `https` issuer, a token whose `iss`, `aud` or `sub` is not the one asked for, a container that never becomes ready, a binary that exits during boot (reported at once from its dead pid, with its log, rather than after the whole wait), a Dispatch booted against an issuer that does not answer that exits, never answers `/healthz`, reports `service_tokens` as anything but `false`, or does not stop with status 0 within 30 s of its SIGTERM, a listener booted against such an issuer that exits, never reports healthy, reports `oidc` as anything but `false` or `google` as anything but `null`, reads anything but `0` on `envoy_listener_oidc_issuer_discovered{issuer="cluster"}`, answers a JWT-shaped bearer anything but `503` with `Retry-After: 1` or the shared token anything but `200`, logs no line naming the issuer, or does not stop with status 1, its ordered shutdown's, within 30 s of its SIGTERM, a boot log that does not name the issuer, any of the nine calls answering the wrong status, a body that is not the actor the verifier should have produced (or, for the bearer sent before the issuer is discovered, not `OIDC_ISSUER_UNAVAILABLE`), a refusal whose class is missing from the log
— or present in the 401 body, which would tell an unauthenticated caller which credential the listener is configured for.

Two notes on what the script had to learn about its own surface:

- Postgres readiness is probed **over TCP** (`pg_isready -h 127.0.0.1`).
  The container entrypoint's bootstrap phase answers on the unix socket while nothing listens on 5432 yet, and a client that connects in that window is reset by the peer.

- The listener answers `/healthz` 200 with status `starting` before NATS is up, and every `/v1` route is 503 until then, so the wait is for the healthy status and not for the port.

- The "never prints a token" assertions are written `grep -q … && fail`, not `! grep -q …`:
  `set -e` ignores a negated pipeline (shellcheck SC2251), so the negated form could never fail the run.

## burstable-kind.sh

```sh
LEGION_E2E_IMAGE=<worker image@sha256> bash scripts/e2e/burstable-kind.sh     # → "burstable kind e2e: PASS in <n>s", exit 0
```

Runs on an amd64 (x86_64) Linux host only: the gVisor release it installs and the static test binary it builds are amd64.
Needs:

- `docker`

- `go`

- `kubectl`

- `curl`

- `zstd`

- a `tar` that supports `--zstd` (GNU tar 1.31 or later)

- `kind` (`LEGION_E2E_KIND` names the binary when it is not on `PATH`)

Its cluster is [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s, `legion-burstable-<pid>`, whose kubeconfig is a file in the run's work directory:
every `kubectl` call names that file and the cluster's `kind-…` context, and the Go driver refuses any other context, so the caller's kubeconfig and its current context are never read.
The cluster is deleted on any exit.

| check | what it holds |
| :--- | :--- |
| `cluster`, `agent-sandbox`, `gvisor` | the lib's: the kind cluster and its one node, the `legion` namespace and the `standard` storage class; Agent Sandbox v1.0.3's release manifest, pinned by sha256, applied and its controller rolled out; gVisor's dated release, pinned by sha512, installed into the node's containerd as the `runsc` handler with a `gvisor` RuntimeClass, and a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor` |
| `image` | the worker image, pulled into the node's containerd by digest |
| `launch` | `TestABurstableIssuePodRendersLive` (`internal/daemon/burstable_live_test.go`, `-tags e2e`), built as a static test binary and run in a container on the kind network, writes two `legion.yaml` files, reads each with the daemon's loader, translates it with `sandboxOptions`, runs the cluster check, and launches one issue's root through the Sandbox runtime's `Spawn` on a worker stream bound to that container's address (pods reach the kind network's containers, while a host firewall can keep them from the host itself); the launch makes the repository's cache first, as every issue pod's does; it holds the `roles` container to the issue pod's request and limit (2 CPU, 8Gi under 32Gi, 6Gi under 80Gi for the first file; 2 CPU, 8Gi, 6Gi under 80Gi for the second) and the pod to its QoS class |
| `qos-class` | `kubectl get pod <pod> -o jsonpath='{.status.qosClass}'` reads `Burstable` for the file with `issue: {memory: 32Gi, memory_request: 8Gi}` and `Guaranteed` for the file with no `resources` block; each pod has a `roles` container, is `PodScheduled=True` under `runtimeClassName: gvisor`, and its manifest is kept as evidence |
| `config-check` | `legion config check` passes both files, printing `resources: Burstable (a request below the limit): the issue pod; every other pod is Guaranteed` for the first and no `resources:` line for the second, and refuses `memory_request: 40Gi` (`runtime.kubernetes.resources.issue.memory_request 40Gi exceeds memory 32Gi`) and `memory_request: lots` (`… must be a positive Kubernetes quantity …`) with exit 1 |

What the proof stands in for lies outside the reservation path:
each role's agent is a sleep stub, so nothing dials a model, Dispatch or NATS (their addresses in the files are documentation placeholders);
the store answers as the daemon's does for an issue's first launch;
the runtime's cache set names one public repository, which GitHub clones for its cache without asking for the placeholder provisioning token;
the roles' gh files hold a placeholder token;
before each launch the driver creates the project's providers Secret, `legion-<project>-providers`, as an operator does, with a placeholder under each key the runtime mounts in every pod (`liveProvidersSecret`): here the session database's URL under `SESSION_DSN`, which `session_store: postgres` makes every pod mount, so a pod without the Secret waits at `Init` on `FailedMount … secret "legion-<project>-providers" not found` until its launch times out;
and the shared public leak check, which every pod's launcher is pushed before any role of the pod starts and without which the start is refused (`the shared public leak check could not be installed: the daemon runs with no GitHub App, so it cannot read <the check's repository>`), is read under the proofs' own setting (`liveLeakCheckSetting`) by boot's own reader (`leakCheckSource`), through the stand-in App `outboxTokens`, from a stand-in GitHub in the driver's own process (`serveLiveLeakCheck`), whose check passes the launcher's install and its `--help` verification and holds none of the real check's rules, so no credential is read and no request reaches GitHub.
The pod's reservation, its admission, scheduling and QoS class, Agent Sandbox's pod, the launcher's install of the check and gVisor are the real ones.
`burstable_kind_test.go`, untagged, builds both files through the loader and each runtime through `sandboxOptions` and `sandbox.New` on every `go test`, holds the providers Secret to the key each file names, and installs the check the runtime's own reader serves as a pod's launcher installs it, so a contract change that refuses either fails CI, not the next live run.
It cannot see what the cluster holds: a pod that needs an object the driver does not create fails only the live run, and no CI job makes the live run.
`BURSTABLE_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, both `legion.yaml` files and each pod's manifest as the API server holds it.

## controller-sweep-kind.sh

```sh
LEGION_E2E_IMAGE=<worker image@sha256> bash scripts/e2e/controller-sweep-kind.sh     # → "controller sweep kind e2e: PASS in <n>s", exit 0
```

Runs on an amd64 (x86_64) Linux host only, with the tools `burstable-kind.sh` needs;
its cluster is [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s, `legion-controller-sweep-<pid>`, deleted on any exit with the Postgres container the run starts beside it on the kind network.

| check | what it holds |
| :--- | :--- |
| `drivers` | two static test binaries of `TestTheControllerOrphanSweepLive` (`internal/daemon/controller_sweep_live_test.go`, `-tags e2e`): the checkout's, and the negative control's, built from a scratch copy of the checkout whose `controllerOwned` answers false before it reads the store, so its sweep judges the controller's Sandbox by the known set alone |
| `cluster`, `agent-sandbox`, `gvisor` | as `burstable-kind.sh`'s, through the lib |
| `image` | the worker image, pulled into the node's containerd by digest |
| `store` | the CI's pinned pgvector Postgres on the kind network, migrated by the driver |
| `sweep` | the checkout's driver, in a container on the kind network, reads the claims, stores the controller's claim `launching`, and launches the controller through the runtime's `Spawn` (`controller-launch`: its Sandbox, its `gvisor` pod and its volume claim on the API server); five `ReconcileOrphans` at grace 0 told the claims read before the launch each leave the Sandbox, its uid unchanged and not terminating, and its volume claim (`sweep-keeps-launched-controller`); with the claim stored `retired`, a sweep deletes the Sandbox, and the API server holds neither it nor its volume claim (`retired-controller-swept`); the `legion` namespace then holds no Sandbox or volume claim |
| `negative-control` | the negative control's driver, on the same store and cluster, makes the same launch and sweep, and a sweep at grace 0 deletes the Sandbox of the controller whose claim the store holds `launching` (`reverted-sweep-deletes-launched-controller`) |

What the proof stands in for lies outside the sweep:
the controller's agent is a sleep stub, so nothing dials a model, Dispatch or NATS (their addresses in the file are documentation placeholders);
its App tokens are placeholders;
the driver creates the project's providers Secret before the launch, as `burstable-kind.sh`'s does, since the controller's pod mounts it too;
boot's factory reads the shared public leak check, which the controller's launcher is pushed before its role starts, from the stand-in GitHub `burstable-kind.sh`'s driver serves, with the placeholder App's read token, so no request reaches GitHub (an empty GitHub root there would send that token to api.github.com);
and no record names a repository, so its gh files name no owner.
The claim the supervisor would store is written to the store by the driver, as the supervisor writes it before a launch begins.
The store, the runtime's sweep and launch, Agent Sandbox's controller, its foreground deletion of the volume claim, and gVisor are the real ones.
`controller_sweep_kind_test.go`, untagged, builds the proof's `legion.yaml` through the loader and its runtime through boot's factory and `sandbox.New` on every `go test`, holds the providers Secret to the file's key, and installs the check boot's reader serves from the stand-in GitHub as a pod's launcher installs it, so a contract change that refuses either fails CI, not the next live run; what the cluster holds only the live run sees, as `burstable-kind.sh`'s section says.
`CONTROLLER_SWEEP_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, on a failure, what the cluster held.

## share-volumes-kind.sh

```sh
LEGION_E2E_IMAGE=<worker image@sha256> bash scripts/e2e/share-volumes-kind.sh     # → "share volumes kind e2e: PASS in <n>s", exit 0
```

Runs on an amd64 (x86_64) Linux host only, with the tools `burstable-kind.sh` needs;
its cluster is [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s, `legion-share-volumes-<pid>`, deleted on any exit.
The kind node's own `mount.nfs` mounts the share, as a GKE node's does.

| check | what it holds |
| :--- | :--- |
| `binaries` | a static test binary of `TestShareVolumesMountInAnIssuePodLive` (`internal/daemon/share_volumes_live_test.go`, `-tags e2e`) and a static `legion` |
| `cluster`, `agent-sandbox`, `gvisor` | as `burstable-kind.sh`'s, through the lib |
| `images` | the worker image and the NFS server's (SIG Storage's `nfs-provisioner`, pinned by digest), pulled into the node's containerd |
| `nfs-server` | NFS-Ganesha in the `nfs` namespace, behind a Service, exporting `/team` (seeded with one file naming the run) and `/scratch`; the node mounts `/team` and reads the seed; a PersistentVolume of `/team` and the claim `team-share` in `legion`, `Bound` |
| `launch` | the driver, in a container on the kind network, writes four `legion.yaml` files, holds each to the pod block the loader reads from it, and launches the `shares` file's issue root through the runtime's `Spawn`; its pod carries the claim and the export as volumes, both mounted in its one `roles` container — the claim read-only, the export writable — and in no init container, under `runtimeClassName: gvisor` |
| `pod-shares` | in the pod's `roles` container, whose kernel is gVisor's: `cat /mnt/team/seed.txt` reads the server's seed through the claim, a write to `/mnt/team` is refused `Read-only file system`, and a file written to `/mnt/scratch` is what the server's `/export/scratch` then holds |
| `config-check` | `legion config check` passes the `shares` file and refuses a volume naming a claim and an export (`… must set exactly one of secret, config_map, projected, persistent_volume_claim, nfs`), exit 1 |
| `probe-mounts-shares` | `legion probe-boot` on the `shares` file: the probe pod mounts both shares and its container runs, so the refusal, exit 1, is the image's own verdict on the run's agents' models, which have no route here, and names no share (`failed its probe: pod <name> Failed`, never `cannot mount` or `over its mounts`) |
| `probe-silent-server` | `legion probe-boot` refuses, exit 1, within its first attempt, the file whose export's server is `192.0.2.10` (RFC 5737's documentation range, where nothing answers): `… gives it from NFS export 192.0.2.10:/scratch: MountVolume.SetUp failed … mount failed: … Connection timed out …`, the kubelet's first report, which already stands for mount.nfs's own two minutes of retries |
| `probe-missing-claim`, `probe-missing-export` | `legion probe-boot`, in a container on the kind network, refuses, exit 1, the file naming a claim that does not exist (`cannot mount volume "team", which runtime.kubernetes.pod.volumes gives it from PersistentVolumeClaim "absent-share": … persistentvolumeclaim "absent-share" not found`) and the file naming an export the server lacks (`… gives it from NFS export <server>:/absent: MountVolume.SetUp failed … mount failed: …`) |
| `probe-missing-image` | `legion probe-boot` refuses, exit 1, within its first attempt and with no transient retry logged, the `shares` file with its image's digest swapped for an all-zero one the repository does not have: `worker image sha256:0…0 failed its probe: the registry does not have image <repository>@sha256:0…0: … rpc error: code = NotFound desc = failed to pull and unpack image … : not found`, once the pod's `Failed` events show the kubelet met that answer on two pulls |

What the proof stands in for lies outside the volume path, as `burstable-kind.sh`'s does:
the agents are sleep stubs, the store answers for an issue's first launch, the repository is public, the roles' gh files hold a placeholder token, and the leak check is that proof's stand-in.
The driver creates the providers Secret of each of the four files' projects, the three it does not launch included, since the probe pod `legion probe-boot` starts on each file mounts its project's Secret as every pod does; without it every probe refuses on the Secret it cannot mount before it reaches a share.
The loader, the runtime, the image probe, Agent Sandbox's pod, gVisor, the node's NFS client and the NFS server are the real ones.
`share_volumes_kind_test.go`, untagged, builds all four files through the loader and each runtime through `sandboxOptions` and `sandbox.New` on every `go test`, and holds each file's providers Secret and the runtime's leak check reader as `burstable_kind_test.go` does; what the cluster holds only the live run sees.
`SHARE_VOLUMES_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the four `legion.yaml` files and the missing-image copy of the `shares` one, the issue pod's manifest and each `probe-boot`'s output.

## shared-clone-kind.sh

```sh
bash scripts/e2e/shared-clone-kind.sh     # → "shared clone kind e2e: PASS in <n>s", exit 0
```

Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`;
it installs kind v0.33.0 by sha256 and makes the cluster on that release's node image as `.github/ci-images.yaml` copies it by digest ([`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s `kind_sandbox_install_kind`), unless `LEGION_E2E_KIND` names a kind, whose own default node image it then takes.
Its cluster is the lib's, `legion-shared-clone-<pid>`, deleted on any exit.
A GKE Autopilot cluster cannot run it in a Job, since its policy refuses a privileged container (`autogke-disallow-privilege`), so it runs by hand on a host as above.
The pods run the worker image of the checkout's own commit, since the image's `legion` runs each
pod's `workspace-init`:
`LEGION_E2E_IMAGE`, by digest, or, where it is unset, the digest the registry gives
`ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which `worker-image.yaml`
publishes for a pull request's head; the run fails naming the tag when the registry has none.
The driver's `legion.yaml` reserves little for the pods (`sharedCloneLiveResources`,
`internal/daemon/shared_clone_kind_test.go`), so two issue pods and the repository cache fit on one
node of a hosted runner.

|check|what it holds|
|:---|:---|
|`binaries`|a static test binary of `TestAnIssuePodGetsOneRepositoryLive` (`internal/daemon/shared_clone_live_test.go`, `-tags e2e`)|
|`cluster`, `agent-sandbox`, `gvisor`|as `burstable-kind.sh`'s, through the lib|
|`images`|the worker image, pulled into the node's containerd|
|`launch`|the driver writes the `legion.yaml` and launches two issue roots on `tmux/tmux` through the runtime's `Spawn` under `runtimeClassName: gvisor`; the first creates the repository cache and the second starts once it is Ready|
|`provision`|each pod has one `workspace-init=0` init-container status|
|`no-feed`|each pod lacks `/legion/feed`, and no container mounts that path|
|`refs`|outside `refs/jj/`, each pod's clone has its issue's `refs/heads/legion/CLONE-<n>`, `refs/heads/master`, `refs/remotes/origin/HEAD` and `refs/remotes/origin/master` alone, so no tag|
|`clone-config`|the clone has narrow default-and-issue refspecs, `--no-tags`, `gc.auto=0`, `maintenance.auto=false` and jj's `remotes.origin.fetch-tags=~*`|
|`gvisor-kernel`|the `roles` container's kernel is gVisor's|
|`fsck`|`git fsck --connectivity-only --no-dangling` of the clone passes|
|`logs`|`git log -1 refs/remotes/origin/master` and `jj log -r master@origin`, run as the launched architect's agent, name the same commit|
|`plain-fetch`|plain `git fetch` and `jj git fetch`, run as the launched architect, exit 0 and retain the narrow refs|
|`named-fetch`|`jj git fetch --branch <another tmux/tmux branch>` adds that branch's `@origin` row|
|`cache-second-pod`|the second pod's `workspace-init` logs a cache tar and a GitHub delta under 1 MiB|
|`cache-default-only`|the cache's `/healthz` says `defaultBranchOnly: true`, its refs hold `master` alone, and every pack-index object is reachable from `master`|

What the proof stands in for lies outside the clone, as `burstable-kind.sh`'s does:
the agent is a sleep stub, the store answers for an issue's first launch, the repository is public, and the roles' gh files hold a placeholder token.
The loader, the runtime, Agent Sandbox's pod, the repository cache, the init containers, git, jj and gVisor are the real ones.
`SHARED_CLONE_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the `legion.yaml` and both issue pods' manifests.

## dispatch-claimant-delivery.sh

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] bash scripts/e2e/dispatch-claimant-delivery.sh     # → "dispatch claimant delivery e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker.
It proves `addClaimantRoute` (`packages/envoy/internal/dispatch/outbox/publisher.go`) on the wire:
the real `envoy-dispatch` publishes each event, and the run reads which `notifications.agent.*` topics carried its envelope, `dispatch-<event id>`.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, routine and type goes, and the extensions stay.
  It leaves what it wrote there for inspection

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `CLAIMANT_E2E_DISPATCH_PORT` — `19051`

  the server's port; refused when something already answers on it

- `CLAIMANT_E2E_ENVOY_PORT` — `19053`

  the fake Envoy listener's port; refused the same way

The script drops every inherited `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on, on a port the kernel picks), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`, where the three sessions are registered live and P and C advertise `steer`, a mention's default mode), and the server with NATS on, dev sign-in, an insecure cookie and an agent token minted for the run, in an environment holding nothing else.
The driver, `dispatch-claimant-delivery.ts`, subscribes to `notifications.>` on that NATS, acts as the sessions P, C and Q with the agent token (each write naming its session as `actor`) and as one person through `GET /auth/_dev/signin`, finds each event's id in the issue's event log, waits up to 10 s for its envelope on the issue's own topic and 2 s more for its other destinations, and prints the agent topics that carried it.
The mention cases listen 15 s rather than 2 s:
while a mention's send is pending the outbox holds back the mentioned session's copy and re-checks the event on its 5 s tick.
Issue `CLM-1` is the person's, with a spec and no route, claimed by P.

Each item below names a case and how it is driven, then what the event's envelope must have reached for the case to pass.

- `case3-ask-answer` — C opens an ask on `CLM-1`; the person answers it

  exactly `agent.C` and `agent.P`.
  It also prints `claimant`, `route` and `route_holder` of `GET /api/v1/asks/{id}` and of the ask's Inbox row's thread (`absent` on a server that predates them)

- `case2-thread-reply` — the person comments on a passage of `CLM-1`'s spec, then replies in that thread, mentioning nobody

  `agent.P`, among any others

- `untargeted-message` — the person posts a message on `CLM-1` with no target

  exactly `agent.P`

- `targeted-message` — the person sends a message on `CLM-1` targeted at `session:Q`

  no `agent.P`

- `agent-comment` — C comments on `CLM-1`

  no `agent.P`

- `unclaimed-issue` — the person comments on `CLM-2`, which nobody claims and which has no route

  no agent topic at all

- `mention-delivered-claimant` — the person comments on `CLM-1` mentioning `session:P`; the fake listener takes the send.
  It prints the payload's mentions (`session:P→P`), the sends the listener took and the comment's delivery rows from `GET /api/v1/comments/{id}`

  no `agent.P` within 15 s (the mention is P's one copy), and the delivery row `sent`

- `mention-failed-claimant` — the same, with the fake listener answering every send to P 404 while its registry read still finds P, so the mention resolves to P and its send fails

  `agent.P` within 15 s, and the delivery row `failed`

- `mention-failed-follower` — C opens an ask on `CLM-3`, which nobody claims, so C only follows it;
  the person replies in the ask mentioning `session:C`, and the fake listener answers every send to C 404.
  It prints the ask's `claimant`, `route` and `route_holder`

  `agent.C` within 15 s, and the delivery row `failed`

Each mention case fails when the comment.created payload's mention does not carry the mentioned session's `session_id`:
the cases are about a mention that resolved, whatever its send did.
A comment answers its mention attempts `pending` and its sender settles them after the response, so each mention case reads the comment's delivery rows once none is `pending`, and fails when one still is 10 s after the 201 (two of the listener client's 5 s windows).

Every case runs and prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries and the logs of natsd, the fake listener and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from the pull request's base commit, `81a3b5ef7b47`, which has no claimant route, the same run must fail the three cases the claimant route adds and `mention-failed-claimant`, and pass the rest.
`mention-failed-follower` passes there by design: the base always sent the follower its copy, mentioned or not, and the case proves that behaviour is kept.
A binary built from the pull request's earlier head `15e414ed9b6b`, which skipped a mentioned session's copy as soon as the mention resolved, fails both `mention-failed-claimant` and `mention-failed-follower`.
Neither serves `route_holder`, printed `absent` there:

```sh
mkdir -p "$TMPDIR/base-src"
git --git-dir=<the checkout's git directory> archive <base commit> packages/envoy | tar -x -C "$TMPDIR/base-src"
go -C "$TMPDIR/base-src/packages/envoy" build -o "$TMPDIR/envoy-dispatch-base" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-base" bash scripts/e2e/dispatch-claimant-delivery.sh
# → FAIL case3-ask-answer (agent.C alone), FAIL case2-thread-reply, FAIL untargeted-message and
#   FAIL mention-failed-claimant (no agent topic), ok for the other five, exit 1
# Built the same way from 15e414ed9b6b:
# → FAIL mention-failed-claimant and FAIL mention-failed-follower (no agent topic), ok for the
#   other seven, exit 1
```

## dispatch-served-addresses.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [BASE_BIN=<envoy-dispatch>] [BASE_COMMIT=<commit>] \
  [ISSUER_BIN=<dev-oidc-issuer>] [DISPATCH_CLI=<bin/dispatch.ts>] \
  bash scripts/e2e/dispatch-served-addresses.sh
# → "dispatch served addresses e2e: PASS in <n>s: <n> subtests passed", exit 0
```

Runs on any Linux host with `go`, `bun` and this repository's `node_modules`, `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)), and `git` and `tar` where it builds the base commit — no Docker.
It is the live proof of INFRA-5491's checks `c-l-served`, `c-l-record`, `c-l-proxy`, the API half of `c-l-refs` and `c-l-cli` (Verification v16):
it builds the binaries and runs `TestServedAddressesLive` and `TestTrustedProxyLive` of `packages/envoy/cmd/dispatch/served_addresses_e2e_test.go` (build tag `e2e`), each of whose subtests is one step of one check and is named after it.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The tests make a database of their own there for each server they start, copied from a template they migrate, as every Postgres-backed Dispatch test does (`storetest.Open`), and drop them when they end

- `DISPATCH_BIN` — unset

  the `envoy-dispatch` every server runs but the base one of `c-l-served` (6); unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `BASE_BIN` — unset

  the base commit's `envoy-dispatch`, whose answers to `c-l-served` (1) to (4) this build's with no served or former list must equal (`c-l-served` (6)); unset, the script builds it from `BASE_COMMIT`'s tree, which it takes with `git archive` into its work directory, so the checkout is never touched

- `BASE_COMMIT` — the script's `BASE_COMMIT` default

  the commit that build is built from when `BASE_BIN` is unset: the commit of `main` that the branch's latest merge of `main` took, which must be in this checkout's history.
  A later merge of `main` into the branch moves it: the script's header says how

- `ISSUER_BIN` — unset

  `dev-oidc-issuer`; unset, the script builds `./cmd/dev-oidc-issuer`

- `DISPATCH_CLI` — unset

  the `bin/dispatch.ts` that `c-l-cli` runs with Bun, in a tree whose dependencies are installed; unset, this checkout's `packages/envoy-client/bin/dispatch.ts`

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `SERVED_ADDRESSES_E2E_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, and hands the tests their inputs as `SERVED_ADDRESSES_E2E_*` with `DISPATCH_TEST_DATABASE_URL`.
Every server runs with nothing of the caller's environment or home (`startDispatchProcessWith`), cookie identity, `DISPATCH_SERVER_URL=https://a.example.test`, the sign-in through `dev-oidc-issuer` and never the dev sign-in route, and the stub broker of `internal/ciphertoken/ciphertokentest` as its secrets broker (`DISPATCH_AGENT_SECRETS_URL`, an account token file).
The issuer signs `ada@example.test` in at every authorization as a member of the sign-in pool group the servers admit (`--sign-in-as`, `--sign-in-group`, `DISPATCH_SIGNIN_GROUP`), since Dispatch takes a Workspace domain from Google's own issuer alone.
The server of the checks adds `DISPATCH_SERVED_ORIGINS=https://b.example.test` and `DISPATCH_FORMER_ORIGINS=https://old.example.test`.
The issuer serves two clients, each with its one callback, since it registers one per client id:
the one whose callback is `https://b.example.test/auth/callback`, which the server of the checks signs in through, and the canonical address's, which only the two servers of `c-l-served` (6) sign in through.
Each server stands behind a TLS front door of its own:
one listener on 127.0.0.1 with one certificate, from a CA the test makes in memory, for `a`, `b`, `old` and `other.example.test`, and an `httputil.ReverseProxy` that keeps the `Host`, passes on what the caller wrote, dials the process from 127.0.0.1 and writes `X-Forwarded-For` as Google's internal Application Load Balancer does:
what the caller wrote, then the caller's address, then `10.128.0.99` for the forwarding rule, in one line.
The test's callers resolve every example host to the front door with a dialer, trust the CA, and connect from 127.0.0.7 and 127.0.0.8, which Linux's loopback holds;
a request to a `Host` written another way (`B.EXAMPLE.TEST`, `b.example.test.`, `b.example.test:443`, `b.example.test:8443`) is sent to the front door under that `Host`, which the front door hands on as written;
a caller inside the cluster reaches the process itself under `Host: dispatch.test-ns.svc.cluster.local:8766`.
The issues, the document and the comment of `c-l-refs` and `c-l-cli` are written, and the `dispatch` command runs, as an agent session on the shared agent token every test server takes (`DISPATCH_AGENT_TOKEN`);
their project names the person `c-l-record` signed in as its default assignee, which a project needs when its creator acts for no person.
The command reaches the example hosts through an HTTP CONNECT proxy the test serves (`HTTPS_PROXY`, which Bun's `fetch` honours, since a pod's `/etc/hosts` is not writable), and trusts the CA through `NODE_EXTRA_CA_CERTS`, a file in a directory of its own.
Every log line a check reads is the process's own output.

Each item below names a subtest, then what it requires.

- `c-l-record …` — one `GET /auth/whoami` to each Host (`a`, `b`, `B.EXAMPLE.TEST`, `b.example.test.`, `b.example.test:443`, `b.example.test:8443`, `old`, `other` and the cluster's), then a browser sign-in at `b`

  each `dispatch: request` line names its request's `Host` as the request wrote it;
  the callback's line names the person, `host=b.example.test`, the browser's user agent and 302, and it is the one line written while the callback was served that names the person

- `c-l-served (3) …` — `GET /auth/start` at Host `b`, the issuer's authorization of the `redirect_uri` it names, and the callback

  `redirect_uri` `https://b.example.test/auth/callback`, and a session cookie `dsession` with no `Domain`

- `the runtime read …` — `GET /auth/whoami` at `b` with that cookie

  `origins` the canonical, the served and the former address, the list the page reads

- `c-l-served (1) …` — a cookie write (`POST /api/v1/me/agent-tokens` with the session cookie) with Origin `b` to Host `b`, Origin `a` to Host `a`, and Origin `b` to Host `B.EXAMPLE.TEST`, `b.example.test.` and `b.example.test:443`

  201 each

- `c-l-served (2) …` — Origin `a` to Host `b`, Origin `b` with `X-Forwarded-Host: b.example.test` to Host `a`, and Origin `b` to Host `b.example.test:8443`

  403 `invalid request origin` each

- `c-l-served (4) …` — broker-token requests: a proof at `b` to Host `b`, the same proof again, a proof at `b` with the request's path to the cluster's Host, and a proof at `other` to Host `b`

  200, 401 `BROKER_TOKEN_PROOF_INVALID`, 200 and 401 `BROKER_TOKEN_PROOF_INVALID`

- `c-l-served (4b) …` — a second server with the checks' settings and `DISPATCH_PROOF_ORIGINS=http://dispatch.test-ns.svc.cluster.local:8766`: to the cluster's Host, a proof at that origin and a proof at `b`

  200 each

- `c-l-served (7) …` — at Host `old`: `GET /auth/start`, `GET /auth/callback`, and cookie writes with Origin `old`, with Origin `a`, and with no Origin and `Sec-Fetch-Site: same-origin`; then a document socket (`/ws/doc/<artifact>`) with the session cookie and Origin `old` at Host `old`, with and without an `Authorization` header beside the cookie, beside the same socket at Host `b`

  404, 404, and 403 `invalid request origin` for each write; the socket at `b` is granted read-write and neither socket at `old` is

- `c-l-refs …` — a document and a comment that hold links to four issues, at `a`, `b`, `old` and `other`;
  `GET /api/v1/references?from=` the document, before and after `envoy-dispatch rebuild-refs` run beside the server with its settings, `?to=` each link, and `?from=` the comment;
  cookie writes with Origin `old` to Hosts `old` and `b`, and broker-token proofs at `old` to Hosts `old` and `b`

  the links at `a`, `b` and `old` are references in each read and the link at `other` is none (`?to=` it is 400 `INVALID_REFERENCE`);
  each write is 403 `invalid request origin` and each proof 401 `BROKER_TOKEN_PROOF_INVALID`

- `c-l-cli …` — `dispatch read --ref` on one issue's page at `old`, at `b` and at `other`, from the command with `DISPATCH_URL=https://a.example.test` and then `https://b.example.test`

  the links at `old` and `b` read as the issue, and the link at `other` is refused (exit 2, `ref must be a valid dispatch:// reference`), from either configuration

- `c-l-served (5) …` — four starts: two served addresses on one host, a served address with a path, a former address on `b`'s host, and a former address `DISPATCH_PROOF_ORIGINS` also lists

  each exits non-zero before it serves, its refusal naming the setting and the entry

- `c-l-served (6) …` — `c-l-served` (1) to (4) against this build with no served or former list and against the base commit's build, each signed in at the canonical address

  every answer of the one equal to the other's

- `c-l-proxy (1) …` — on the server of the checks with `DISPATCH_TRUSTED_PROXY_RANGES=127.0.0.1/32`, a request from 127.0.0.7 through the front door whose caller writes `X-Forwarded-For: 198.51.100.66`

  its line's `address` 127.0.0.7

- `c-l-proxy (2) …` — from 127.0.0.7 through the front door, distinct tokens the broker never issued, as fast as the test sends them and at most 200, until one is answered 429 `BROKER_TOKEN_RATE_LIMITED`;
  then at once a valid token from 127.0.0.8 that no request had presented

  the 429 within the 200, then 200 for 127.0.0.8, the two lines naming 127.0.0.7 and 127.0.0.8

- `c-l-proxy (3) …` — two more servers, with the setting unset and with `192.0.2.0/24`, each sent from 127.0.0.1 directly `X-Forwarded-For: 198.51.100.66`, and a request on the previous shared agent token whose `X-Forwarded-For` is `198.51.100.8, 198.51.100.66`

  every request line's `address` and the previous-token line's 198.51.100.66, the rightmost entry

- `c-l-proxy (4) …` — from 127.0.0.1 directly to the first server, two `X-Forwarded-For` lines (198.51.100.8, then 198.51.100.66) and the single entry 198.51.100.8, each sent once more than a broker-token bucket holds with a token the broker never issued, then a token keyed on 198.51.100.8

  400 `FORWARDED_FOR_INVALID` each, a line naming route `refused`, `address` 127.0.0.1 and 400, no call to the broker, and then 401 `BROKER_TOKEN_NOT_ACTIVE`, since no refusal spent a bucket keyed on 198.51.100.8

- `c-l-proxy (5) …` — four starts, each with one `DISPATCH_TRUSTED_PROXY_RANGES` alone: `10.0.0.1/8`, `0.0.0.0/0`, `::/0` and `not-a-cidr`

  each exits non-zero before it serves, its refusal naming the setting and the entry

The last line is the verdict, read from the tests' own `--- PASS`, `--- FAIL` and `--- SKIP` lines rather than from go test's exit status alone:
PASS with the count of subtests passed, or FAIL naming every subtest that failed and every one skipped, since a skipped subtest is a step the run did not prove, and a run whose two tests did not each print `--- PASS` fails.
The work directory, under `TMPDIR`, holds the binaries, the base tree, the tests' temporary files and go test's output (`go-test.log`):
removed when the run passes, kept without the binaries and the base tree, and printed, when it fails.

**Negative control.**
Each run flips one input, against the base commit, whose tree and build sit outside the checkout.
The base commit is the script's `BASE_COMMIT` default.
The base commit's `envoy-dispatch` as `DISPATCH_BIN` reads neither list, logs no `host` and reads no `DISPATCH_TRUSTED_PROXY_RANGES`, so it fails every subtest that holds a served or a former address, the `host` field or the proxy's client:
the request lines name no `host`; the start at `b` names the canonical callback, which the issuer's client for `b` refuses, so no sign-in at `b` completes and each subtest that writes with its cookie or needs its person fails on it, `c-l-cli` among them; the proofs at `b` are refused in (4) and (4b), where the proof at the `DISPATCH_PROOF_ORIGINS` origin, which the base reads, is still taken;
each of the eight starts of `c-l-served` (5) and `c-l-proxy` (5) still serves after 30 s; `c-l-proxy` (1) and (2) key both callers on `10.128.0.99`, and the refusals of (4) reach the broker.
`c-l-served (6)` holds the base build equal to itself there, and `c-l-proxy (3)` passes by design: it proves that a peer in no range keeps the rule the base build already has.
The base commit's `dispatch` command as `DISPATCH_CLI`, against this build's server, refuses the links at `old` and `b` with `DISPATCH_URL=https://a.example.test` and the link at `old` with `https://b.example.test`, reads only the link at its own address, and so fails `c-l-cli` alone.
The test of `auth.ForwardedAddress` for a peer outside every range that fails with the range check removed is the unit control of `c-l-proxy`, `TestAPeerOutsideEveryRangeKeepsTheRightmostEntry`, not this script's.

```sh
base=$(mktemp -d "$TMPDIR/served-addresses-base.XXXXXX")
git -C <the checkout> archive <the script's BASE_COMMIT default> | tar -x -C "$base"
go -C "$base/packages/envoy" build -o "$base/envoy-dispatch" ./cmd/dispatch
(cd "$base" && bun install --frozen-lockfile --ignore-scripts)
LEGION_TEST_PG_DSN=… DISPATCH_BIN="$base/envoy-dispatch" BASE_BIN="$base/envoy-dispatch" \
  bash scripts/e2e/dispatch-served-addresses.sh
# → FAIL naming c-l-record, c-l-served (1), (2), (3), (4), (4b), (5) and its four starts, and both
#   steps of (7), the runtime read, c-l-refs, c-l-cli, c-l-proxy (1), (2), (4), and (5) and its four
#   starts; c-l-served (6) and c-l-proxy (3) pass, exit 1
LEGION_TEST_PG_DSN=… DISPATCH_CLI="$base/packages/envoy-client/bin/dispatch.ts" BASE_BIN="$base/envoy-dispatch" \
  bash scripts/e2e/dispatch-served-addresses.sh
# → FAIL naming c-l-cli alone (old and b refused from a, old refused from b), exit 1
```

## verification-results.sh

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [VERIFICATION_RESULTS_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
  bash scripts/e2e/verification-results.sh     # → "verification results e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker.
It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) and `recordPullRequestHead` (`packages/envoy/internal/dispatch/delivery/pull_request_heads.go`) on the wire:
the real `envoy-dispatch` records each result and says where its commit stands against the commits and branches its check compares with, and the head a `before_merge` result is compared with moves only because a pull-request event reached the bus.
Two of its cases prove the rest of that answer:
the bases each check names, read through the `dispatch results` command as well as through the API, and the attribution that decides which issue a pull request's head answers for (`packages/envoy/internal/dispatch/delivery/attribution.go`), the reconcile's re-judging of a stored row included.
Three more cases prove the `dispatch` command itself (`parseCommand` in `packages/envoy-client/src/dispatch-command.ts`).
It refuses a bare `-` given to any text flag its help lists, except `dispatch artifact --path`, whose value names a local file.
It keeps every other value of a text flag byte for byte.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection.
  The driver reads it too, as `VERIFICATION_RESULTS_E2E_DATABASE_URL`, for the one fixture no route of Dispatch can write: a stored pull request row of the attribution rule before this build's, since every write of this build stamps the rule it judges by

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` — unset

  the `bin/dispatch.ts` the driver runs in place of this checkout's `packages/envoy-client/bin/dispatch.ts`.
  The script reads it before it drops the inherited variables, and refuses a value that is not a readable file.
  The script makes the path absolute, because `dash-refused` runs the command in another directory.
  A negative control names the command of another tree here, with no change to the checkout

- `VERIFICATION_RESULTS_E2E_DISPATCH_PORT` — `19061`

  the server's port; refused when something already answers on it

- `VERIFICATION_RESULTS_E2E_ENVOY_PORT` — `19063`

  the fake Envoy listener's port; refused the same way

- `VERIFICATION_RESULTS_E2E_GITHUB_PORT` — `19065`

  the fake GitHub's port; refused the same way, and the three must differ

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on, on a port the kernel picks), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`), the harness's fake GitHub (`packages/dispatch/e2e/fake-github.ts`, which the server reads as `DISPATCH_GITHUB_API_BASE`), and the server with NATS on, dev sign-in, an insecure cookie, an agent token minted for the run and a throwaway RSA App key, in an environment holding nothing else.
The App key is what makes the delivery intake run at all, and every GitHub call it makes goes to the fake.
The server also runs its delivery reconcile every two seconds, and its first pass as it starts (`DISPATCH_TEST_HOOKS=1`, `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=2s`, `DISPATCH_TEST_RECONCILE_AT_START=1`), in place of the five minutes a deployment runs it at:
the attribution case waits for one pass to re-judge two stored rows.

The driver, `verification-results.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It also runs the `dispatch` command as a process: the `bin/dispatch.ts` that `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` names, else this checkout's `packages/envoy-client/bin/dispatch.ts`.
The setup line names the command the run uses.
Each run gets `DISPATCH_HOST=omp`, the run's own session, `DISPATCH_URL` and token, and a scratch `HOME`, and the driver gives it a stdin and a working directory when a step needs them.
The bases case reads two of its answers through the command, which is the surface a reviewer reads.
The three cases of a bare `-` drive the command for every step, and judge each step by its exit code and what it printed.
The driver's setup seeds the fake GitHub with two repositories — `acme/verification-live`, whose default branch `main` holds three of the run's commits, and `acme/verification-hidden`, which the installation lookup answers 404 for — sets each as a project's default repository, and waits for the delivery intake to bind its durable, which it does with no `delivery_settings` row; the durable's first bind starts at the stream's next message, so no case publishes an envelope before it.
`acme/verification-live`'s `commits` names every commit a case records at, since the record route asks GitHub whether the repository holds a result's commit and refuses one it does not; the one commit it names nowhere is what the refusal case drives.
`commit_pulls` is empty on purpose:
the record route's read-through asks GitHub which pull requests name a result's commit, so with no answer there the only thing that can teach Dispatch a head is the envelope a case publishes.
`pulls`, what GitHub answers about one pull request, is empty until the attribution case seeds the two its own stored rows name, since one reader alone reads it: the reconcile's refresh of a stored head row.
Each case after the first seeds the issue it drives, with a spec that marks one requirement and a Verification document holding that case's checks.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `the-results-route-is-served` — a result naming a check a plain issue does not have

  `400 UNKNOWN_CHECK`, which is the run's first result write.
  A binary that serves no such route answers `404`, and the run stops there, since every later case records a result too

- `a2-record-and-read` — one result recorded against a `before_merge` check, then read back through `GET /api/v1/issues/{key}/results`

  exactly one result under that check, at the commit it was recorded at, with the verdict and the `observed` it carried, and the pull-request body line Dispatch printed for it

- `a4-a-push-moves-the-head` — the pull request's `opened` envelope on `notifications.github.acme.verification-live.pr.7`, a result at that head, then its `synchronize` envelope at a later head, and a result at the new one

  the first result at that head once the envelope has landed, a pass of the check standing from the tester, then the same result at none of the compared commits after the push and no pass standing — with no write of Dispatch's, the reads alone — and the result at the new head standing there again

- `a-fork-pull-request-is-no-basis` — the same pull request published twice, first with its head branch in `stranger/verification-live` and then with its head in `acme/verification-live`, with one result at that head

  the check comparing with nothing while the head is the fork's, for `no_pull_request_or_branch`, and the result standing at that head once the same pull request names a head of this repository

- `a5-a-closed-issue-takes-the-after-merge-result` — the issue closed, then a result for its `after_merge` check, a result for its `before_merge` check, and a document write

  the after-merge result recorded, and `409 ISSUE_CLOSED` for both the before-merge result and the document write

- `a10-a-default-branch-result-follows-the-branch` — one `default_branch` check with a result at a commit the fake's compare calls `behind` and another at a commit it calls `diverged`

  the first at the branch the check compares with, the second at another commit

- `a-result-at-a-commit-the-repository-does-not-hold-is-refused` — a result at a 40-hex commit the fake GitHub was seeded with nowhere, against a `before_merge` check of an issue that resolves to `acme/verification-live`

  `400 RESULT_COMMIT_UNKNOWN`, naming the whole commit and `acme/verification-live`, and no result under that check afterwards

- `an-unreadable-repository-answers-unknown` — a `default_branch` result and a `before_merge` result on an issue whose project's default repository is `acme/verification-hidden`

  both unknown, naming the unreadable repository, and whether a pass of either check stands unknown with them:
  Dispatch can reach no installation token for that repository, so it can say nothing about where either commit stands

- `k-compared-commit-the-bases-each-check-names` — one issue holding a `before_merge`, an `after_merge` and a `default_branch` check, with two open pull requests at the heads A and A2, a merged pull request whose base branch `release/old` the fake holds no commits for, and five results: one at A, one at A2, one at a commit that heads no pull request, and one for each branch check at a commit `main` carries.
  The run reads them through `dispatch results` with no `--at`, with `--at A` and with `--at B` (a commit no result is at), and through `GET /api/v1/issues/{key}/results` and `?at=`, then publishes the `synchronize` envelope that moves A to A3 and reads the first check again.
  Its last read is of an issue whose project's default repository is `acme/verification-hidden`

  the before-merge check naming the head of every pull request of the issue, open and merged, each with its number and the time Dispatch learned it.
  Each result stands at its own pull request's head, which is this case's control:
  a read that named one head alone would leave the result at A2 at another commit and fail here.
  The after-merge check names `release/old` and `main`, and its result stands at `main`, the branch that carries it, named;
  the default-branch check names `main` alone.
  With a commit named, to the command or to the API, every check of the issue compares with that commit and nothing else, the result at A2 reads at another commit, and a named commit no result is at leaves every result there.
  After the event the basis names A3 at the event's own update time, as the pull request's update time and not as a read.
  The unreadable repository is reported as that, with no pass standing, and never as nothing to compare with

- `k-attribution-what-decides-a-pull-request-issue` — five pull requests of one parent and its child: one on `legion/<child>` whose title and body name the parent first and the child second, one whose branch names no issue and whose body names one, one on `legion/<child>` whose URL a person linked to a third issue, one whose branch names no issue, whose title names one issue and whose URL a person linked to another, and two rows the driver stores credited to the parent under attribution rule 1, one open and one merged, which only the reconcile can re-judge

  the branch deciding the first, the body the second, and the person's link the third and the fourth, each row naming the source that decided it (`branch`, `title_body`, `external_link`).
  The child's result stands at its pull request's head, while the parent's check takes none of it and its result at that commit reads at another commit.
  The reconcile moves both stored rows from the parent to the child, the merged one included, and each move appends one `issue.pull_request_attribution_changed` on the parent and one on the child, naming the issue the pull request left, the issue it reached and the source.
  The controls are in the case:
  the second pull request is on a branch that names no issue, so the branch rule swallows no other source;
  the third is on the child's own branch, so the person's link stands above it;
  and the last envelope moves a head without moving its attribution, which appends no event, so an event marks a change and never a pass

- `dash-refused` — one issue with the `before_merge` check `k1`, and eight calls of the command, in order.
  Step 1 is the reported call, `dispatch result --issue <issue> --check k1 --role implementer --verdict pass --commit <commit> --run - --observed - --negative-control -`, with a here-document on stdin.
  Step 2 gives `--run=-` alone, and step 3 gives `--observed -` with `--dry-run`.
  Step 4 is `dispatch comment --issue <issue> --body -`, and step 5 is `dispatch message --issue <issue> --body -`.
  Step 6 is `dispatch issue --project VRF --title -`.
  Step 7 is the call the refusal of step 1 leads to: `--run-file <file A>`, `--observed-file -` with the here-document, and `--negative-control-file <file B>`.
  Step 8 is `dispatch artifact --issue <issue> --name dash.txt --path -`, in a directory that holds a file named `-`

  step 1 exits 2, prints exactly the first text of R1 of dispatch://INFRA-2618/spec and a line feed, and prints nothing on stderr.
  When step 1 exits 0, the failure names the `run`, `observed` and `negative_control` that `k1` then stores.
  Steps 2 to 5 each exit 2.
  Between the `was not called` line and the `- Example:` line, each prints exactly the one problem line for the flag it gives `-`, and none prints a `- Allowed flags:` line.
  Step 6 exits 2 and prints exactly the second text of that requirement and a line feed.
  The project holds as many issues after step 6 as before it, each count read over every page of `GET /api/v1/issues?project=VRF`.
  After step 6, the issue holds no result, no comment and no message.
  Step 7 exits 0, and `k1` then holds one result, whose `run`, `observed` and `negative_control` equal the bytes of file A, the here-document and file B.
  Step 8 exits 0, and version 1 of `dash.txt`, read through `GET /api/v1/issues/{key}/artifacts/dash-txt/versions/1`, holds the bytes of the file named `-`

- `dash-refused-every-flag` — `dispatch --help`, then `dispatch <command> --help` for each command it lists.
  For each `--X-file <path>` row whose `--X` the help lists with a value other than `<json>`, the case calls `dispatch <command> --X - --dry-run`.
  It leaves out `--path-file` of `dispatch artifact`, because `--path` names a local file to upload

  each call exits 2, and its output holds, as a whole line, the problem line that R1 gives for `--X`.
  The case reads the line as well as the exit code, because a dry run that lacks a required flag also exits 2.
  The case stops at the first call that fails, and names its command, its flag, its exit code and its output.
  It prints each command with the flags it called, then the two counts.
  It fails when it called fewer than 28 commands or fewer than 112 flags

- `values-kept` — one issue with three `before_merge` checks, and five steps.
  Step 1 records a result for the first check with `--run "go test ./internal/workflow/ -run 'AppendOnly|Line|StartWrittenOverAnOwedRow' -count=1"`, with `--observed-file -` fed the two lines `--- PASS: TestAppendOnly (0.00s)` and `ok`, and with `--negative-control "-run 'A|B' with the guard taken out: 2 tests fail"`.
  Step 2 records a result for the second check with `--observed='--- PASS: TestLine (0.00s)'`, and with `--negative-control-file` naming a file that holds the one character `-` and no line feed.
  Step 3 records a result for the third check with `--observed-file -` fed the one character `-` and no line feed.
  Step 4 gives the third check `--observed '--- PASS: TestLine (0.00s)'`, the value as a word of its own.
  Step 5 reads `GET /api/v1/issues/{key}/results`

  steps 1 to 3 each exit 0.
  Step 4 exits 2 and prints the whole line `- --observed needs a value`, as the command did before this change.
  In step 5 each check holds one result.
  Each stored `run`, `observed` and `negative_control` equals byte for byte what its step gave, and the stdin text of step 1 keeps both its line feeds.
  A field that a step did not send reads as the empty string

Every case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from the pull request's base commit, `cd99d1b266d7`, which serves no `POST /api/v1/issues/{key}/results`, the same run fails at `the-results-route-is-served` and stops there:

```sh
mkdir -p "$TMPDIR/base-src"
git --git-dir=<the checkout's git directory> archive <base commit> packages/envoy | tar -x -C "$TMPDIR/base-src"
go -C "$TMPDIR/base-src/packages/envoy" build -o "$TMPDIR/envoy-dispatch-base" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-base" bash scripts/e2e/verification-results.sh
# → FAIL the-results-route-is-served: the record route answers 404 NOT_FOUND, no other case run,
#   exit 1
```

The three cases of a bare `-` take their negative controls from `VERIFICATION_RESULTS_E2E_DISPATCH_CLI`, so the checkout does not change.
For `dash-refused` and `dash-refused-every-flag`, the input names the command of a git worktree of the commit this change starts from:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<base tree>" <base commit>
(cd "$TMPDIR/<base tree>" && bun install --frozen-lockfile)
DATABASE_URL=… [DISPATCH_BIN=<envoy-dispatch>] \
  VERIFICATION_RESULTS_E2E_DISPATCH_CLI="$TMPDIR/<base tree>/packages/envoy-client/bin/dispatch.ts" \
  bash scripts/e2e/verification-results.sh
# → FAIL dash-refused: step 1: dispatch result … --run - --observed - --negative-control - exited 0,
#   want 2: k1 stores run "-", observed "-", negative_control "-"
# → FAIL dash-refused-every-flag: step <n>: dispatch <command> <flag> - --dry-run exited <code>,
#   want 2: its output holds no problem line for <flag>
#   exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<base tree>"
```

For `values-kept`, the input names the command of a git worktree of this change's head, where the new rule refuses every value that starts with `-` and not the value `-` alone:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<head tree>" <head commit>
(cd "$TMPDIR/<head tree>" && bun install --frozen-lockfile)
# In "$TMPDIR/<head tree>/packages/envoy-client/src/dispatch-command.ts", the bare-`-` rule of
# parseCommand tests `value === STDIN`: change that test to `value.startsWith(STDIN)`.
DATABASE_URL=… [DISPATCH_BIN=<envoy-dispatch>] \
  VERIFICATION_RESULTS_E2E_DISPATCH_CLI="$TMPDIR/<head tree>/packages/envoy-client/bin/dispatch.ts" \
  bash scripts/e2e/verification-results.sh
# → FAIL values-kept: step 1: dispatch result … exited 2, want 0, and its stdout holds the problem
#   line for --negative-control
#   exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<head tree>"
```

## child-adoption.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/child-adoption.sh     # → "child adoption e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none, so CI's service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback address.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the pinned `v2.15.1` the script installs with `go install` into a GOBIN of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestAQueuedRootUnderALiveTreeJoinsItLive` (`internal/daemon/child_adoption_live_test.go`, `-tags e2e`) |
| `proof` | the eleven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, with an admission cap of 3 and a linger of eight seconds, and seeds three trees that hold every slot:
T, the live tree, in planning with its design gate approved, that approved version recorded as the one its planner and its architect took, and its architect's launch unfinished, which the boot relaunches and the driver registers over the daemon's own worker stream and routes;
X, a second root, until step 5 moves it to backlog;
and Y, a third root, until step 2 moves it to backlog.
The cap counts every issue the daemon has started, a child's first phase among them, so each queued root waits in `admission.waiting` while every slot is held, and each child a release adopts into T waits there for a slot of its own.
T holds no slot while a Dispatch child of it is open (dispatch://INFRA-3320 R9, R11): it stands in `awaiting_children` from the moment C joins it until step 4 moves C, its last open child, to backlog, and then comes back to `planning` on a slot (R12).
C keeps running until then because the daemon's copy of Dispatch never shows D or E under T: no event of their re-parent reaches it, and the stand-in answers the release's read at sequence 1, older than the event that put each in the copy, so with C gone first T would come back and take the freed slot ahead of the step's own child.
In step 1 C takes the slot T gives back as C joins it, and in step 2 D takes Y's, which a person frees; in each of steps 3 and 4, T's architect moves the child the step before started to backlog once its own child has joined T, and that child takes the slot; step 4 then moves its own child and C to backlog and T takes a slot, and step 5 frees X's slot, so steps 5 to 7 start their children on free slots and move each to backlog at the step's end; each of steps 9 to 11 first frees again the slot the root the step before slotted holds, by moving it to backlog.
Every issue the change acts on is recorded by the daemon from its own Dispatch envelopes on the `ENVOY_NOTIFICATIONS` stream;
each release is T's architect's own call, with a grant its registered session bought, and each move of a child to backlog is that architect's own status write, which the driver delivers as the write's Dispatch event with that session as its actor.
A step reads `GET /legion/v1/state` for `admission.waiting` and each issue's phase, generation, slot, architect and planner claim;
`POST /legion/v1/children/rerun` answering 409 `CHILD_RUNNING`, not 403 `ISSUE_OUTSIDE_TREE`, as the route-visible proof that a running issue is in T;
what the daemon wrote to the Dispatch stand-in; and, for tree membership, which no route shows, the daemon's own record of the issue in its PostgreSQL.
Step 4 also reads the outbox table, for the rows the old linger queued.
Each child a step reads back as running in T is in `planning` with its planner's claim, on a slot of its own and out of `admission.waiting`, and holds its own architect's claim, which the fake runtime was asked to launch: a child's first phase start starts its own architect beside the worker of its first step.
A child read back as waiting for a slot is `admitted` in `admission.waiting`, with no slot, no architect and no launch of one.
Each move of a child to backlog first drives T's architect's `POST /legion/v1/children/rerun` of it, which answers 409 `CHILD_RUNNING` with no write taken by the stand-in, then the event of that architect's own write of `backlog` (actor its registered session, the next sequence), and reads the child back at `done` with its slot freed.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `queued-root-leaves-the-line` | C labelled todo with no parent, then its re-parent under T, each as a `notifications.dispatch.issue.…` envelope | C in `admission.waiting`; after its re-parent, recorded in T's tree; T, with C an open child of it, in `awaiting_children` with no slot (dispatch://INFRA-3320 R9, R11); C running in T on the slot T gave back, `admission.active` C, X and Y; over three seconds C keeping its slot and its architect's claim, out of the line and still recorded in T's tree; and a `child-status` notice on T's architect topic saying C joined T's tree from the admission queue |
| `release-adopts-from-todo` | D labelled todo; the stand-in alone shows it todo under T; T's architect's `POST /legion/v1/waves/release` of D; then Y moved to backlog by envelope, which frees its slot | 200, and as it answers, before any further envelope, D recorded in T's tree and waiting for a slot; no status write taken by the Dispatch stand-in; once Y's slot is free, D running in T |
| `release-adopts-from-backlog` | F labelled todo, then moved to backlog by envelope (it lingers); the stand-in alone shows it in backlog under T; the release of F; then the echo of the release's write (actor `legion-daemon:<project>`, status todo, the next sequence); then T's architect's backlog of D | 200, and as it answers F recorded in T's tree, at `done` in backlog with no linger, and the stand-in took the release's PATCH to `todo`; after the echo, F waiting for a slot in T; once D is in backlog, F running in T on D's slot |
| `release-adopts-infra-214-state` | E labelled todo, moved to backlog (it lingers), its label taken off and moved back to todo, each by envelope; the stand-in alone shows it todo under T; the release of E inside its linger; then T's architect's backlog of F; at the step's end, its backlog of E, then its backlog of C | E todo at `done` and out of the line before the release (INFRA-214's state); 200, E recorded in T's tree and waiting for a slot; once F is in backlog, E running in T on F's slot; past its old linger's deadline plus an outbox poll, the old `linger_close` row run and gone, E still in `planning` with its planner's claim at the generation the release gave it, no `tree_close` supervise row and no `workspace_remove` row of E queued after the release, and no suspension, release or tree cleanup of E asked of the fake runtime; once E and C are in backlog, T, with no child of it open, back in `planning` on a slot (dispatch://INFRA-3320 R12) |
| `held-under-an-unreleased-child` | P on the stand-in alone, backlog under T, never recorded; H labelled todo under P, by envelope; then X moved to backlog by envelope, which frees its slot; then the release of H; then T's architect's backlog of H | H recorded as a root of its own but not in `admission.waiting`, with no slot and no architect; once X's slot is free, over three seconds, `admission.active` T's alone of cap 3, nothing waiting, and H still with no slot and no architect; then 200, H recorded in T's tree under P, running in T; then H at `done` with no slot |
| `child-of-an-ancestry-held-root-waits-with-it` | P3 on the stand-in alone, backlog under T, never recorded; H3 labelled todo under P3, then K3 labelled todo under H3, each by envelope; then the release of K3 alone; then the release of H3; then T's architect's backlog of K3; then its backlog of H3 | H3 recorded as a root of its own, T on the Dispatch chain it records; K3 recorded in H3's tree under H3; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), H3 and K3 each out of `admission.waiting`, with no slot, no architect and no launch of one; the release of K3 409 `CHILD_IN_OTHER_TREE` whose message names K3 and H3, K3's record as it was (H3's tree, parent, phase, status, generation, sequence) and no status write taken by the Dispatch stand-in; then the release of H3 200, and as it answers H3 and K3 both recorded in T's tree, H3 under P3 and K3 under H3; K3 running in T on a free slot while H3, waiting for its open child, stands `admitted` out of `admission.waiting` with no slot and no architect; once K3 is in backlog, H3 running in T on a slot of its own |
| `ancestry-held-past-a-parked-root-on-its-chain` | Q6 seeded as a root of its own in backlog (phase `done`, no parent recorded), shown on the stand-in backlog under T; P6 on the stand-in alone, backlog under Q6, never recorded; R6 labelled todo under P6, by envelope; then the release of R6; then T's architect's backlog of R6 | Q6 recorded in its own tree; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), R6 not in `admission.waiting`, with no slot, no architect and no launch of one; R6 recorded as a root of its own, T on the Dispatch chain it records, past Q6; then 200, and as it answers R6 recorded in T's tree under P6, then running in T; then R6 at `done` with no slot |
| `ancestry-held-root-queues-once-its-parent-leaves` | P2 on the stand-in alone, backlog under T, never recorded; H2 labelled todo under P2, by envelope; then P2 moved to no parent, on the stand-in and by P2's own envelope (status backlog, no parent, unlabelled) | H2 recorded as a root of its own, T on the Dispatch chain it records; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), H2 not in `admission.waiting`, with no slot, no architect and no launch of one; after P2's envelope, within the bounded wait, H2 holding one of those slots with its architect's claim, the fake runtime asked to launch H2's architect, H2 in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records, and P2 still unrecorded |
| `a-root-that-ran-keeps-queueing` | H2 moved to backlog by envelope, which frees its slot; a tree lifecycle seeded under R's key, as R's own run would have left it, R never recorded; P4 on the stand-in alone, backlog under T, never recorded; R labelled todo under P4, by envelope | H2 with no slot; within the bounded wait, R holding a free slot with its architect's claim, the fake runtime asked to launch R's architect, R in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records: not held under T, whose release would refuse it |
| `ancestry-held-root-queues-once-a-recorded-ancestor-leaves` | R moved to backlog by envelope, which frees its slot; Q seeded as T's child in backlog (phase `done`), shown on the stand-in backlog under T; P5 on the stand-in alone, backlog under Q, never recorded; H5 labelled todo under P5, by envelope; then Q moved to no parent, on the stand-in and by Q's own envelope (status backlog, no parent, unlabelled) | R with no slot; Q recorded in T's tree; H5 recorded as a root of its own, T on the Dispatch chain it records, through Q; over three seconds, with two slots free, H5 not in `admission.waiting`, with no slot, no architect and no launch of one; after Q's envelope, within the bounded wait, H5 holding one of those slots with its architect's claim, the fake runtime asked to launch H5's architect, H5 in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records, and P5 still unrecorded |
| `release-refuses` | H5 moved to backlog by envelope, which frees its slot; U seeded as a second live tree in a free slot, with G recorded as its child in backlog; the stand-in shows G in backlog under T; the release of G | H5 with no slot; 409 `CHILD_IN_OTHER_TREE` whose message names G and U; G's record as it was (U's tree, parent, phase, status, generation, sequence); no status write taken by the Dispatch stand-in |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which holds each issue's status, parent and labels, answers the issue reads the release and the event preparation make, 404s an issue it does not hold, lists no issues at boot and records every write the daemon makes, Envoy's listener is the package's `noticeListener`, GitHub knows each repository's default branch, takes each issue branch the workflow creates and knows no pull request, the two Apps' tokens are placeholders, and no agent runs:
each claim is launched by the package's fake runtime, which provisions each claim's workspace in its own pod, so no host clone is made.
T, X, Y, step 7's Q6, step 9's tree lifecycle under R, step 10's Q and step 11's U and G are seeded through the store, as every daemon test seeds its fixture, and each seed is printed as one.
The configuration load, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
`CHILD_ADOPTION_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.

## sub-architect.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/sub-architect.sh     # → "sub architect e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-3915's live proof that every child that starts runs under an architect of its own.
Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the pinned `v2.15.1` the script installs with `go install` into a GOBIN of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
A run took 60 s in a Legion worker pod, 53 s of it building the driver and 7 s the proof's seven steps.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, the run `child-adoption.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestEveryChildThatStartsRunsUnderItsOwnArchitectLive` (`internal/daemon/sub_architect_live_test.go`, `-tags e2e`) |
| `proof` | the seven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, with an admission cap of 6, a slot for the root and one for each of the five children the proof starts, and seeds one live tree:
T, in planning with its design gate approved and its architect's launch unfinished, which the boot relaunches and the driver registers over the daemon's own worker stream and routes.
Every child is recorded by the daemon from its own Dispatch envelopes on the `ENVOY_NOTIFICATIONS` stream.
Each claim a step plays is registered, readied and answered over the daemon's own routes and worker stream, as a pane's shim and its agent do;
each release, rerun and completion is that claim's own call, with a grant its registered session bought, and each status write of an architect in Dispatch is that write's `issue.updated` envelope, with the architect's registered session as its actor.
The stand-in answers a status write with no sequence, so the route leaves the record to the write's own event, which the driver then delivers (actor `legion-daemon:<project>`, the next sequence).
A step reads `GET /legion/v1/state` for each issue's phase, generation, slot and `architect` entry;
the operator's claim listing for a claim's state, session and budgets;
the notices the listener stand-in took on each architect's role topic, decoded as the daemon wrote them;
what the daemon wrote to the Dispatch stand-in;
the launches the fake runtime was asked for;
the daemon's own `outbox notice published` lines;
and, for an issue's recorded parent, which no route shows, the daemon's own record of it.
Each child read back as started is in `planning` in T on a slot of its own with its planner's claim and an `architect` entry, and the fake runtime was asked to launch that architect.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `release` | C and S on the stand-in alone, triage under T; T's architect's `POST /legion/v1/waves/release` of both; the echo of each write; then C's architect registered and readied | 200 and the stand-in's PATCH of each to `todo`; C and S each started with its own architect; a `catch-up` on C's architect topic at that architect's launch and C's generation, with no gate and the issues `[C]`, and no catch-up that lists C first on any other topic; the daemon's `outbox notice published` line for it, with the kind `catch-up`, the issue C and C's architect, whose `generation` is the catch-up's, whose `launch` is that architect's launch and whose `issues` is `1`; and a `child-status` on T's architect topic whose reason begins `C starts planning under T` and ends with the ownership sentence of a child's start (`workflow.ChildStartedNotice`), `Its own architect starts with it and owns it while that architect holds its role: its decomposition, its children and its acceptance. You hear its child-status and child-closed notices, a worker-died or worker-stalled of its architect, and its other notices while its architect does not hold its role, which the daemon's holdsRole decides` |
| `grandchild` | G on the stand-in alone, triage under C; C's architect's release of G with its own grant; the echo of the write | 200 and the PATCH of G to `todo`; G started with its own architect and recorded under C in T's tree; G's `child-status` on C's architect topic and not on T's, and the daemon's line for it naming C's architect |
| `ownership` | C's architect's `POST /legion/v1/children/rerun` of S and of T; then C's architect's own write of `backlog` on S, on T and on G, each as an `issue.updated` envelope with C's architect's session as its actor | each rerun 403 `ISSUE_NOT_OWNED`, its message naming the issue and C, with no write taken by the stand-in; S and T each set back, the stand-in taking the daemon's PATCH of the issue back to the status it had, and the issue still in its phase; G out of the workflow at `done`, in backlog, with no slot |
| `todo` | D moved to todo under T by a person, as an `issue.updated` envelope; then D's architect registered and readied | D started with its own architect; a `catch-up` on D's architect topic at that architect's launch and D's generation, with no gate and the issues `[D]` |
| `blocker` | B, an issue outside the tree with no Legion label, in progress by envelope; E moved to todo under T by a person, `blocked_by` B; then B closed by a person | E `admitted`, its `why` `blocked` with a reason that names B; then, over three seconds, E still `admitted` with no `architect` entry and no launch of one; once B is done, E started with its own architect, and a `child-status` on T's architect topic whose reason begins `E starts planning under T: every issue it waited on (B) is done` |
| `failure` | C's planner registered and readied, taking its task; C's architect's process ended (its shim's connection closed and the fake runtime's report of it `gone`) with every relaunch of it refused; then C's planner's process ended, its session file found in no store at the relaunch; then the fresh planner registered and readied, and its `POST /legion/v1/handoff/complete` naming its own `plan` record; then C's relaunched architect registered on its session | C's architect `failed`, with its session and its session file kept and its launch failures at the launch failure limit; a `worker-died` about the architect on T's architect topic whose reason begins `C's own architect failed`, and none on C's; a launch of the planner after its end, and its `session-lost` on T's architect topic whose reason begins `The planner of C lost the session it recorded`, and none on C's; no launch of C's architect until then, the claim still `failed`; after the completion, C in `implementing`, the fake runtime asked for one launch of C's architect, a resume from its own session file, and the claim no longer `failed`, on the same session with every budget at zero; and its relaunch's `catch-up` on C's architect topic at C's generation, with no gate and the issues `[C, G]` |
| `rerun` | T's architect's own write of `backlog` on D, as an `issue.updated` envelope with T's architect's session as its actor; then T's architect's `POST /legion/v1/children/rerun` of D and the echo of its write; then D's resumed architect registered on its session | D out of the workflow at `done`, in backlog, with no slot; D's architect `suspended` by the daemon with its session and its session file kept, its process suspended once; after the rerun, 200 and the PATCH of D to `todo`, D in `planning` at a later generation with an `architect` entry, the fake runtime asked for one launch of D's architect, a resume from its own session file, and none other, and the claim on the same session; and the resumed architect's `catch-up` at that architect's launch and D's generation, with no gate and the issues `[D]` |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`;
Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), fronted by the driver's own `linkedDispatch`, which adds to each read of an issue the `blocked_by` links the driver's last event of it carried, since the daemon prepares a todo event of an unrecorded issue from Dispatch's own view of it;
Envoy's listener is the package's `noticeListener`;
GitHub knows each repository's default branch and takes each issue branch the workflow creates;
the two Apps' tokens are placeholders;
and no agent runs: each claim is launched by the package's fake runtime, whose resumes of a claim the `failure` step names are refused with the error the step gives, and the daemon's timers never fire, so a claim the driver does not play stays launching.
T, its gate, its slot and its architect's unfinished launch are seeded through the store, as every daemon test seeds its fixture.
The configuration load, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
The same driver against main's code at `a45e5b588d0e`, with only this script and its driver copied in, builds and fails at `release`:
C plans on its slot with its planner's claim and no `architect` entry, and the step's wait ends ``timed out waiting for <C> planning on a slot of its own with its own architect's claim``.
`SUB_ARCHITECT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.

## conflict-no-takeover.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/conflict-no-takeover.sh     # → "conflict no takeover e2e: PASS in <n>s", exit 0
```

The live proof that a head that starts conflicting with its base keeps the issue in its phase and takes no role's turn over (dispatch://INFRA-4374).
The daemon reads such a head twice, a minute apart, and acts only when the issue's next step needs a head that merges:
it then asks the implementer to merge the base forward, and moves nothing.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the pinned `v2.15.1` the script installs with `go install` into a GOBIN of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The proof waits out the minute the daemon waits between a first conflicting read and its second (`internal/workflow`'s `conflictConfirmWait`), which no setting shortens, so a run takes more than a minute.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, the run `child-adoption.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestAConflictKeepsThePhaseAndTakesNoTurnOverLive` (`internal/daemon/conflict_no_takeover_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root implementing on an open pull request whose base requires `ci`, holding its tree's slot, with its implementer's claim mid-launch, serving run 1, which the boot relaunches.
It seeds a second root beside it, the control, in `testing` on an open pull request of its own onto the same base, holding its tree's slot, with `ci` passed on its head and no claim.
Facts enter only as production's do:
the push onto the base that asks the daemon to read every open pull request on it, the implementer's push and its synchronize as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness, grants and completions, each completion naming a handoff record of its own;
and the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames: the prompt's response, `agent_start`, `agent_end` and the `prompt_result` behind it).
The daemon's RPC has no abort frame, so the proof holds the stronger fact that leaves:
the role's connection is sent nothing at all while the daemon reads the conflict and acts on it, read by reading that connection for three seconds and finding it silent.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-the-tester-works-the-assignment-its-phase-handed-it` | the seeded implementer's `handoff_complete` at `h1`, naming an `implement` record of its own, then the tester's registration, readiness and turn on the task it is prompted | the issue in `testing`, and the tester's claim `working` on a confirmed delivery of its testing task |
| `step2-the-first-conflicting-read-waits-for-a-second-and-sends-nothing` | a push onto the base while that turn runs, after which GitHub answers `h1` `CONFLICTING`; the base's ruleset requires `ci`, which has no run on `h1` | the daemon's `workflow: a conflict read waits for a second read` line for the issue and one `conflict_confirm` row in the outbox; over three seconds each, nothing at all on the tester's connection or the implementer's; no message on any role topic of the issue, the architect's included, and no `merge_forward` row; the issue in `testing`, the tester still `working` the delivery it confirmed, and the runtime asked to suspend nothing |
| `step3-the-second-read-asks-for-the-merge-forward-and-the-issue-stays-in-testing` | nothing: the `conflict_confirm` row, due a minute after the first read, reads the head again, and GitHub still answers `CONFLICTING` | the second read's line about a minute after the first, and `workflow: merge forward asked` naming `h1`, `testing` and `required-check-not-green`; exactly one message on the implementer's role topic, the ask `record.MergeForwardMessage` writes, and one on the tester's, its hold, each printed in full; one notice on the architect's, `checks-red` naming `testing`; over three seconds nothing on the tester's connection and nothing more on any topic; the issue still in `testing`, and the tester still `working` the delivery of step 1 |
| `step4-the-merge-lands-and-the-completion-at-the-replaced-head-is-refused` | the implementer's push of `h2`, its merge of the base, and GitHub's synchronize, GitHub answering `h2` mergeable; then, from the tester's turn of step 1, its completion at `h1` and its completion at `h2`, each naming a `test` record of its own | the landing on the tester's role topic, naming both heads; the completion at `h1` refused `409 HANDOFF_HEAD_MERGED_FORWARD` with the issue left in `testing` and the tester's phases row holding no verdict and no commit; the completion at `h2` taken, with the issue in `reviewing` |
| `step5-a-conflict-whose-required-check-passed-gets-nothing` | nothing more: the control's own two reads, the first asked for by step 2's push onto the base, GitHub answering its head `CONFLICTING` throughout | the daemon's first-read line and then `workflow: a confirmed conflict needs no merge yet` for the control, naming `ci` required and green; over three seconds no message on any role topic of the control, the architect's included, no merge forward asked of it, no `merge_forward` row, and the control still in `testing` |

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is a REST stand-in for the two pull requests (the issue's `mergeable` as the driver sets it, the control's conflicting throughout, the base branch's ruleset requiring `ci` and the branch otherwise unprotected, their reviews and the repository a launch reads, with a GraphQL root that knows no pull request), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which holds the handoff record each completion names, Envoy's listener is the package's `noticeListener`, which, as the real listener does, names the session a role registered as the holder it stored a message for and refuses a publish to a role no session holds (`refuseUnheldRoles`), with session `ses_architect` holding the architect's role, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The two issues, their pull requests, their slots and the implementer's claim are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the merge-state reads and the outbox lanes — the second read's lane and the merge forward's among them — are the real ones.
The driver keeps the daemon's log in memory as the daemon writes it, and reads the daemon's decisions from the lines it logs for them.
The store is read for what no route shows: the outbox's `conflict_confirm` and `merge_forward` rows, and the tester's `phases` row, which a refused completion must leave unwritten.
`CONFLICT_NO_TAKEOVER_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.

## conflict-merger.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/conflict-merger.sh     # → "conflict merger e2e: PASS in <n>s", exit 0
```

The live proof that a pull request which conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance.
In `accepting` as the task's last step and in `retro` the daemon records a confirmed conflict and asks nobody;
the move into `merging` asks the merger, and the issue never goes back to the implementer for it.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](#conflict-no-takeoversh).
The proof waits out the minute the daemon waits between a first conflicting read and its second (`internal/workflow`'s `conflictConfirmWait`), which no setting shortens, so a run takes more than a minute.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestAConflictPastTheReviewIsTheMergersLive` (`internal/daemon/conflict_merger_live_test.go`, `-tags e2e`) |
| `proof` | the six steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root in `accepting` on an open pull request at `head-accepted`, whose base requires `ci`, which passed there, holding its tree's slot, with its architect's claim mid-launch, which the boot relaunches.
The daemon starts every other role itself: the implementer for `retro` and the merger for `merging`.
Facts enter only as production's do:
the push onto the base that asks the daemon to read every open pull request on it, the merger's push and its synchronize, each naming the implement App as its sender, CI's settlement and GitHub's merge as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness and grants, the architect's sign-off and the implementer's completion of `retro`, which rates the plan;
and the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).
A goroutine reads `GET /legion/v1/state` ten times a second over the whole run and keeps each phase the issue shows.
Those reads are samples: a phase shorter than a tenth of a second can fall between two of them, as `retro` can here, since the driver completes it at once.
So the order of the moves is read from the daemon's own `workflow: phase changed` lines, which it logs for each move of its transition table once the move commits.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-conflict-in-accepting-is-recorded-and-asks-nobody` | the architect's registration and readiness; a push onto the base, after which GitHub answers `head-accepted` `CONFLICTING` | the first read's line, the second read's line a minute on, and `workflow: a confirmed conflict needs no merge yet` naming `accepting`; no `merge forward asked` line; over three seconds nothing on the architect's connection; no message on any role topic of the issue, so no `checks-red` notice; the record holding the head conflicting and no merge forward; the issue still in `accepting` |
| `step2-sign-off-and-retro-ask-nothing-and-merging-asks-the-merger` | the architect's `POST /legion/v1/signoff` from a turn of its own; the implementer's registration, readiness and retro task; session `ses_merger` named as the holder of the merger's role on the Envoy stand-in while the merger has no claim, the case the first-launch wait of `deliverHeld` guards; the implementer's completion of `retro` at `head-accepted`, rating the plan; the merger's registration and readiness once it is launched | the issue in `retro`, where the daemon asked no merge forward, the record holds none, the architect took no notice and the implementer's topic took nothing; then the issue in `merging`, `workflow: merge forward asked` naming `merging` and `merge-next`, the merger launched, exactly one message on the merger's role topic, published only once the merger's launch registered its session, the ask `record.MergeForwardMessage` writes to the merger, printed in full, and one `checks-red` notice on the architect's naming `merging` and the merger; the merger's merging task; over three seconds nothing more on any topic, and no merge-forward message logged to the implementer |
| `step3-the-mergers-push-lands-and-the-reviewer-is-asked-to-read-the-merge` | the merger's push of `head-merged`, its merge of the base, as `legion-implementer[bot]`, and GitHub's synchronize, GitHub answering it mergeable; the woken reviewer's registration and readiness | the landing on the merger's role topic, naming both heads and telling it to merge only once the reviewer's approval of the new head is on the pull request; the review ask's row waking the reviewer's released claim into a new launch; the review ask on the reviewer's topic, naming both heads and `git show --remerge-diff head-merged`; the record's merge forward asked of the merger, landed at `head-merged`, with the review asked; over three seconds nothing on the merger's connection; the issue still in `merging` |
| `step4-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer` | CI's settlement of `head-merged` with `ci` failed, while the implementer's claim is `idle`, so a message to it would be published | the settled checks on the merger's role topic and on the architect's; over three seconds nothing on the implementer's or any other topic, and no role message logged to the implementer; the issue still in `merging` |
| `step5-githubs-merge-closes-the-issue-which-never-entered-implementing` | GitHub's merge of the pull request at `head-merged` | the issue `done`; the moves the daemon logged for it (`workflow: phase changed`), exactly `accepting` to `retro`, `retro` to `merging` and `merging` to `done`; every read of the state over the whole run showed `accepting` first and `done` last, each phase in that order, and never `implementing`; the statuses the daemon wrote to Dispatch, none of them `in_progress`; the merge-forward messages the daemon logged, to the merger and the reviewer and none to the implementer |
| `step6-the-mergers-prompt-as-its-launch-carries-it` | nothing: the role prompt parts the merger's launch names, which the daemon composed at boot | exactly the parts the composer gives a merger, in its order, below the state directory's `prompts/`: `shared/mechanics/headless.md`, `shared/merger.md`, `go/merger.md` and `go/worker-common.md`, each read and none empty, so not the driver's own prompt file `prompts/<token>.md`, which a launch names alone once a seed writes one (`specs.rolePromptPaths`) and which a failure names; and each part's Markdown headings, the lines outside a fenced block that start with `#`, printed beside the messages steps 2 to 4 printed |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, GitHub is a REST stand-in for the pull request (its `mergeable` as the driver sets it, the base branch's ruleset requiring `ci` and the branch otherwise unprotected, its reviews and the repository a launch reads, with a GraphQL root that knows no pull request), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which keeps every status the daemon writes, Envoy's listener is the package's `noticeListener`, which, as the real listener does, names the session a role registered as the holder it stored a message for and refuses a publish to a role no session holds (`refuseUnheldRoles`), the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The issue, its pull request, its slot, its architect's claim and its reviewer's released claim are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the merge-state reads, the outbox lanes and the prompt bundle are the real ones.
The driver keeps the daemon's log in memory as the daemon writes it, and reads the daemon's decisions from the lines it logs for them.
The store is read for what no route shows: the pull request's record of the conflict and of the merge forward.
`CONFLICT_MERGER_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.

## provider-error-retry.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/provider-error-retry.sh     # → "provider error retry e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-956's live proof that a turn ending in a provider error keeps the worker's task (its R2) and that the operator restarts the claims such turns leave (its R3), with real agents rather than a fake runtime.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no kube context and no tmux, so a Legion pod and a devbox both run it.
`LEGION_OMP_PATH` is required and names the Oh My Pi every pane runs, an absolute executable:
the proof launches real agents and guesses no build, and in a Legion worker pod that binary is the fleet's build rather than the branch's fetch, which the driver prints.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none, so CI's service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback address.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](#conflict-no-takeoversh).
A whole run took 317 s measured in a Legion worker pod (omp/18.16.0), the driver 300 s of it:
the ladder's first three gaps are waited out where they are real, 30 s, 60 s and 120 s of wall clock between the daemon's sends, while its fourth and fifth are driven on the daemon's own clock (`ladderClock`, which shortens those two durations and no others), since waiting them out would add twelve minutes and measure the same ladder twice.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` and `child-adoption.sh` make too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed; the script itself refuses a missing or non-executable `LEGION_OMP_PATH` before this |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive` (`internal/daemon/provider_error_retry_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds three issues of one tree, each standing in the phase of its one worker: a planner, an implementer and a tester.
Each of those workers is seeded mid-launch with the task its phase's start left pending on its claim, because admission starts the phase of a slotted worker that holds no task (`internal/admit/admit.go`'s `resumeSlottedWorkers`), which would otherwise hand the claim its phase's resume task before the driver gave it anything and have every deliver refused `a delivery is already pending`.
The planner's is the task step 1 measures, and the ladder keeps it unconfirmed, which is what keeps the repair off that claim while step 5 leaves it stopped; the other two are warm-up tasks their stand-ins answer before the step that drives them arms them for refusals.
Each worker is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), which makes a pane a child process group rather than a tmux window, with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The agents register, report ready, take their tasks and report each turn's result over the daemon's own HTTP routes and worker stream, as they do in production.
What stands in is the model endpoint and nothing else: three HTTP stand-ins of the driver's own, one per pane.
`overloaded` answers every request 529 with `retry-after: 3600`, which is over Oh My Pi's own cap for a retry delay, so one send is one request and the host's retries hide none of the ladder's gaps;
`filtered` streams text and then ends an OpenAI chat completion `finish_reason: content_filter`, which Oh My Pi reports with no HTTP status at all, and that role's chain names one model, so no fallback is left;
`malformed` answers every request 400 with an `invalid_request_error` body, which Oh My Pi reports with status 400 — a client error that is none of 401, 403, 408 and 429.
Those two answer a turn that ends until the step that drives them arms them, which is how their claims answer the warm-up task the seed left pending; `overloaded` is armed from the start, because the task its claim holds at boot is the ladder step 1 measures.
Each pane's Oh My Pi overlay sets `retry.enabled: false`, so the host walks no chain of its own and every failed turn reaches the daemon.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder` | nothing: the task the planner's claim has held since the daemon booted, whose stand-in answers 529 | the daemon's own first send of it, read off the delivery's read mark, then its five re-sends of that same task to that same session, each at its own armed wait (30 s, 60 s and 120 s of wall clock, then the two driven ones), the claim neither failed nor empty-handed, the issue not held, and the stand-in asked once per send for a request carrying the task itself |
| `step2-the-sixth-turn-in-a-row-tells-the-controller` | nothing: the sixth turn of that run | exactly one `provider-errors` notice on the project's controller's role topic (`notifications.role.legion-<project>-controller`), naming the run of six turns, with the issue still in its phase — the notice ends no run, and no attempt limit holds the issue |
| `step3-a-content-filter-carries-no-status-and-the-task-goes-again` | one task delivered to the implementer once it has answered the warm-up task its seed left pending, with its stand-in then armed to end every turn with a content filter | the turn reported with no HTTP status at all, the task sent again after 30 s, the claim still holding it, the issue still `implementing` and its architect told nothing |
| `step4-an-error-that-cannot-clear-fails-the-claim-and-holds-the-issue` | one task delivered to the tester once it has answered its own warm-up task, with its stand-in then armed to answer 400 | the turn reported with status 400, the claim failed and the issue held for its architect |
| `step5-the-operator-stops-retries-and-reads-the-claims` | `legion claims stop`, then `legion claims retry --fresh-session`, then `legion claims list`, and the same retry of the claim step 4 failed, each the built `legion` against that daemon | the stopped planner retired, its retry running in a session that is not the one it recorded, the task its ladder kept sent to that fresh session, and the failed tester's claim running again |

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in.
The issues, their claims, their slots and the task each worker's start left pending are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents.
`PROVIDER_ERROR_RETRY_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own and the driver's output;
the run's work directory, the driver binary among it, is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume.

## claim-compaction.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/claim-compaction.sh     # → "claim compaction e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-956's live proof of the two operations an operator and a project's controller have over a claim whose provider keeps refusing its session (its R3): the compaction `legion claims compact` and the controller's `compact` run, and the fresh session `legion claims retry --fresh-session` and the controller's `fresh_session` run.
Each is driven through both of its doors, with real agents rather than a fake runtime.
It is a script of its own rather than more steps of [`provider-error-retry.sh`](#provider-error-retrysh), which proves the ladder those operations rescue a claim from:
the two runs would otherwise share a wall clock, and this one starts four panes and waits out a compaction its endpoint holds.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no Claude Code and no tmux, so a Legion pod and a devbox both run it.
`LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` are required and mean what they mean for [`provider-error-retry.sh`](#provider-error-retrysh), the DSN's host must be loopback as it must there, and the broker is the run's own.
Two runs of the proof took 134 s and 135 s on a devbox (Oh My Pi 18.18.6-sami.20261123-024918) with a warm Go build cache, and a cold cache adds the driver's own build:
four panes start Oh My Pi once each and the five fresh sessions of steps 7 and 8 start one more each, each of the three phase workers answers the task its phase's start left pending on its claim, and the one wait is step 5's held handoff — Oh My Pi writes the handoff document in one request, the stand-in holds it for 35 s, and that compaction answers after about 35 s.
Nothing else waits on a clock bar step 8, which releases each of its two holds just after a pass of the runtime's own two-second observation sweep: the provider-error ladder's own gaps are the sibling proof's subject, and this one never waits a rung out, since a newer task takes the place of the one a wait stands for.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed; the script itself refuses a missing or non-executable `LEGION_OMP_PATH` before this |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestTheOperatorAndTheControllerCompactAClaimsSessionAndStartItFreshLive` (`internal/daemon/claim_compaction_live_test.go`, `-tags e2e`) |
| `proof` | the eight steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, and seeds four issues, each its own tree: a planner's, an implementer's, a root architect's and a tester's, each with its worker mid-launch, plus a `reviewer` claim stopped and never launched.
Each of the three phase workers is seeded holding the task its phase's start left pending on its claim, and the root architect's issue stands in `accepting`, the phase whose role is the architect and in which no phase worker runs.
Both are for the repair admission makes of a slotted worker that holds no task (`internal/admit/admit.go`'s `resumeSlottedWorkers`): without the first it would hand each claim its phase's resume task before the driver gave it anything, and every deliver would be refused `a delivery is already pending`; without the second it would read the phase worker the root's phase names, find no claim for it at all, and start one.
Each worker is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The controller is registered as `legion controller start` registers the operator's own, and its registration secret mints the controller grant every call at that door carries, one per operation, as its plugin mints them.

What stands in is the model endpoint and nothing else: four Anthropic Messages stand-ins of the driver's own, one per pane, each answering a turn's request and a handoff's request apart — the handoff told from the turn by the first line of the handoff prompt Oh My Pi appends as the request's last user message (`packages/agent/src/compaction/prompts/handoff-document.md` at the pinned tag).
A stand-in answers a `compact`'s summary request, told by the summarization system prompt it goes under, as it answers a handoff, so a daemon that sent `compact` would be caught by the method of the entry the session committed rather than by an endpoint that refused to answer.
A step sets each stand-in's two behaviours before it drives the claim: a turn answered, answered 529 with a `retry-after` over Oh My Pi's own cap (so one of the daemon's sends is one request), answered 400, or held open; and a handoff answered, held, or answered 400.
A refused handoff is a client error rather than a 5xx because Oh My Pi retries a 5xx until the daemon's own ten-minute bound runs out.

Every pane runs the overlays a deployment renders, in the order the runtime composes them:
the operator's own (`runtime.tmux.pi_config_files`, or the pod environment's `PI_CONFIG_FILES`), then the claim's own (`role_config_files`), and nothing of Legion's after them.
The operator's overlay carries two keys — `retry.enabled: false`, so the host walks no fallback chain and every failed turn reaches the daemon, and `compaction.keepRecentTokens: 1`, because Oh My Pi keeps that many tokens of the newest turns verbatim after the compaction entry, and a session of a few turns has no turn before that cut point at the shipped 20,000.
The claim's own overlay names for every model role the one model its stand-in serves.
Step 1 reads both back out of the pane's own Oh My Pi under the pane's own overlays rather than against a literal of the driver's, so a changed default fails the proof.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-the-panes-run-the-deployments-overlays-and-a-short-session-can-be-compacted` | `omp config get` and `omp models --json` under a pane's own home, profile and `PI_CONFIG_FILES` | `compaction.keepRecentTokens` the operator overlay's 1, and the claim's one model among the models the pane's Oh My Pi serves |
| `step2-the-operator-compacts-a-phase-worker-the-ladder-holds` | `legion claims compact --claim <token>`, the built binary against that daemon, at an idle planner a 529 left on the ladder's first rung | `compacted; whatever task the claim owed has gone again`; the daemon's own line that the operator asked; the claim in the session and the transcript it had; that transcript's compaction entry a text document of method `handoff`; and the owed task's next turn after the compaction ended, once by the daemon's count of the turns it ran, with the ladder's wait having sent nothing in between |
| `step3-the-controller-compacts-and-the-run-of-errors-is-told-a-second-time` | six refused turns at the implementer, then `POST /legion/v1/claims/compact` with a controller grant naming the issue and the role, then six more | one `provider-errors` notice on the project's controller's role topic (`notifications.role.legion-<project>-controller`), the daemon's own line that the controller asked, the run of provider-error turns back to zero with the owed task sent again, and a second notice after the six that follow — which only a compaction that ran allows |
| `step4-a-root-architect-that-owes-no-task-is-sent-nothing-and-says-already-compacted` | the operator's compaction of an idle root architect, then the controller's of the same session | the first compacted and the architect still owing nothing and running no turn for three seconds after either; the second answered 200 with `compacted: false` and Oh My Pi's own `Nothing to hand off (already compacted)` |
| `step5-a-held-summary-outlasts-the-rpc-timeout-and-refuses-a-fresh-session` | `legion claims compact` at a tester whose stand-in holds every handoff answer for 35 s | the caller's real answer after about 35 s, past `worker_rpc_timeout_seconds` and past 30 s; a `fresh_session` asked for during it refused `CLAIM_IN_A_TURN` through both doors and a second compaction refused in its own words; the ladder's own 30 s rung come due inside the compaction having sent nothing; and the owed task gone at the compaction's end, once |
| `step6-every-refusal-gets-its-own-message-through-both-doors` | a handoff the endpoint refuses every time, a worker in a turn, a role `worker_backends` runs on Claude Code, role `controller`, and a suspended, a stopped and a failed worker | the refused handoff reported 200 `compacted: false` with Oh My Pi's own `Handoff generation failed`, the owed task sent again and no run reset; and `CLAIM_IN_A_TURN`, `CLAIM_NOT_ON_OMP`, `INVALID_ROLE` and `CLAIM_NOT_RUNNING` each word for word through both doors |
| `step7-a-fresh-session-starts-each-worker-anew-with-what-its-issue-owes-it` | `legion claims retry --claim <token> --fresh-session` at the stopped planner, asked again while the daemon refuses it — admission's slot repair passes over a stopped worker, so the retry is what starts it, and the operation reaches no claim whose launch is in flight — then the controller's `fresh_session` at the root architect | each relaunched with no session to resume and running in a session that is not the one it recorded; the planner sent a task of its issue's current phase; the architect's new launch told its tree's catch-up; and the daemon's own line naming which door asked for each |
| `step8-a-fresh-session-starts-a-worker-whose-process-is-gone` | the planner and the root architect, each in a turn its stand-in holds open, their panes' whole process groups killed with the driver's runtime holding its own reports of the claim back, then `legion claims retry --claim <token> --fresh-session` for the planner and the controller's `fresh_session` for the architect | each refused `CLAIM_IN_A_TURN` through both doors while its process is alive and in that turn; the daemon's read of the killed process answering uncertain, no death of the claim judged, and the claim still stored `working` over it; then 200, a new pane in a session that is not the one it recorded, and the task of the dead turn back marked interrupted — the planner's the task of its issue's current phase, and the architect's new launch told its tree's catch-up |

Step 8's window is one no pane can be asked to produce: a process died and no report of that death ever reached the daemon, which is what a lifecycle refusal or a daemon restart leaves, and what makes a claim stand stored `working` over nothing.
A daemon that hears of the death repairs the worker itself — the worker stream's connection closes, it probes the process, finds it gone and relaunches it — so the step holds the driver's runtime back over that one claim while it kills the pane: every report of the claim is dropped, and every read of its process answers `uncertain`, the verdict that is no statement about a process at all, which the daemon records nothing of and asks again at its probe interval.
The process itself really dies, by `SIGKILL` to the whole process group, and the hold ends before the request, so what finds that process gone is the read the recovery makes at the request and nothing else.
The hold ends just after a pass of the runtime's own observation sweep, which is what leaves the request a whole sweep interval to be the next thing that reads the process.

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in.
The issues, their claims, their slots and the task each phase worker's start left pending are seeded through the store, as every daemon test seeds its fixture.
One more thing is the fixture's: the role `worker_backends` runs on Claude Code is put on that backend once the daemon is up rather than before it, because boot resolves Claude Code's binary, its bun and its plugin directory for every backend the configuration names and this pod has no Claude Code to resolve, while the refusal under test reads the backend map and nothing else.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents.
`CLAIM_COMPACTION_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own and the driver's output;
the run's work directory, the driver binary among it, is under `TMPDIR` too.

## busy-relaunch-delivery.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/busy-relaunch-delivery.sh     # → "busy relaunch delivery e2e: PASS in <n>s", exit 0
LEGION_OMP_PATH=/opt/omp/bin/omp LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/busy-relaunch-delivery.sh --base-commit <rev>     # → "busy relaunch delivery negative control: PASS in <n>s", exit 0
```

dispatch://INFRA-3276's live proof of its R4 and its R3 on the binary that has them, with real agents rather than a fake runtime.
R4: a worker in a turn is sent its task once and again only after that turn, the turn that serves a task settles it, and a newer task takes its place.
R3: a relaunched process reads what the relaunch ended — its turn, its subagents and its background jobs — in the first prompt it is sent, an architect, a root's or a child's, reads it in its catch-up too, and the claim row records it.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no Claude Code and no tmux, so a Legion pod and a devbox both run it.
`LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` are required and mean what they mean for [`provider-error-retry.sh`](#provider-error-retrysh), the DSN's host must be loopback as it must there, and the broker is the run's own.
A whole run took 262 s and 271 s on two runs measured in a Legion worker pod (omp/18.16.0) with a warm Go build cache, the driver 214 s and 212 s of them, and the first build of the driver 102 s:
five panes start Oh My Pi and four relaunches start it again, and the waits are two held recalls of 20 s, a 20 s background job and those four relaunches of about five seconds each.
The four checks below are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`claim-compaction.sh`](#claim-compactionsh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive` (`internal/daemon/busy_relaunch_live_test.go`, `-tags e2e`) |
| `proof` | the seven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name> at <assertion>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, and seeds five issues, each its own tree: an implementer's, a tester's, a planner's, a root architect's in `accepting` and a second implementer's, each with its worker mid-launch.
Each phase worker is seeded holding the task its phase's start left pending, and answers it before the first step, for the reason [`claim-compaction.sh`](#claim-compactionsh)'s seed gives: admission's repair of a slotted worker holding no task.
Each pane is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The Envoy listener a pane registers with answers its registration with a consumer of the session's own, as every stand-in listener of the plugins does (`packages/envoy-client/test/subscribe-answer.ts`):
since cybermonklabs/legion#2603 a session receives only what its own consumer holds, and a pane whose registration is answered no `delivery` ends its claim boot and is launched again until the deaths fail the claim.
Each step runs as a subtest of its own, on a claim no earlier step left working, so a step that fails ends there and the next one runs.

What stands in is the model endpoint and one pane's memory backend.
Each pane talks to a model stand-in of the driver's own, which answers every turn alike unless a step scripts a request: a `tool_use` answer, ported from the plugins' own pane harness (`packages/pi-shared/test/omp-harness.ts`), so a turn starts a `task` subagent of the `deep-worker` agent or an `async` bash job; or a request held open until the step lets it go or the process that asked dies, so a late turn runs while the step reads the claim, a turn of the agent's own runs while a task waits, and a subagent is alive when its process is killed.
The implementer of the first issue also runs Oh My Pi's memory backend at a Hindsight stand-in, through one more overlay: `memory.backend: hindsight`, `hindsight.apiUrl` at the stand-in, `hindsight.mentalModelsEnabled` and `hindsight.autoRetain` off, so the recall before each prompt's turn is the one call it is asked, and `hindsight.recallCooldownMs: 0`, below.
At the pin Oh My Pi acknowledges a prompt at its admission and waits on that recall before the turn's `agent_start`, with the session counted as streaming the whole time, so a recall held 20 s is the measured wait between the acknowledgement and the turn: past the daemon's own five-second wait for the turn and under the client's own 30 s bound on a recall.
The stand-in answers every recall 503.
Read by a run made for this proof on 18.16.0-sami.20261105-032528, the pin then, which has no pause after a failed recall: a recall answered 200 is committed to the session and the next prompt starts its turn at once, while one answered 503 commits nothing and the next prompt recalls again, which is what lets a later step hold one again.
The pinned build pauses automatic recall after a failed one, for `hindsight.recallCooldownMs` (60,000 ms by default, doubled for each further failure in a row up to 30 minutes, and kept in the process's memory: `hindsight/recall-wait.ts` and `hindsight/settings.ts` at the pinned tag), and `0` turns that pause off.
So the overlay sets it to `0`: each prompt after a 503 recalls again, as on the pin that read was made on.
No run of this proof has been made on the pinned build.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `busy-late-turn` | a task delivered to the implementer, with its prompt's recall held 20 s and its late turn's model request held | the recall held and answered after 20 s; the daemon's own five-second wait charged inside it; no prompt result of the claim dropped at the fence (`stale-result`); one busy answer at most; `legion claims list --json` reading the task confirmed while the late turn ran; one turn carrying the task; and the claim holding nothing after it |
| `busy-own-turn` | a task to the tester whose turn starts `sleep 20; echo …` as an `async` bash job and ends, then the turn the job's result starts, held at its model request, and a task delivered into it | the task answered busy once at most, and sent once, after that turn of Oh My Pi's own ended |
| `newer-task` | a second held recall and late turn at the implementer, and `legion claims deliver`, the built binary, while that turn's request is held | the deliver taken (`accepted`), and the newer task sent once, after the late turn ended |
| `idle-control` | a task delivered to the planner in no turn | its turn begun before the daemon's five-second wait ran out, with no busy answer and no prompt charged |
| `relaunch-subagent-worker` | a task to the planner whose turn starts a `task` subagent, held, and ends; once the claim row's activity report names `subagent`, SIGKILL to the pane's process group | the relaunched process's first prompt naming the death and the subagent (`sentence`), and the claim row's `ended_work` recording the death, no turn and the kind `subagent` (`claim-row`) |
| `relaunch-subagent-architect` | the same at the root architect, then a second subagent and a task whose turn is held, and a second SIGKILL | each time the first prompt naming the death and the subagent (`sentence`), the second also the interrupted turn, the task, and that the daemon has no report of that turn, so its subagents and background jobs are gone, since Oh My Pi made its newest report, which names the subagent, before that turn began; the catch-up the daemon publishes at the new process's ready opening with the sentence (`catch-up`); and the claim row recording it, the second time with no report of the turn (`claim-row`) |
| `relaunch-task` | a task to the second implementer whose turn starts `sleep 600` as an `async` bash job and goes on, held; once the report names `async-job`, SIGKILL | the claim row recording the death, the task's turn and the kind `async-job` (`claim-row`), and the task sent again behind the sentence naming the interrupted turn, the death and the background job (`sentence`) |

`busy-own-turn` holds the turn of the agent's own at its model request rather than at a recall, because at the pin a turn a job's result starts runs no recall — a run of the pin made for this proof saw that turn start with no recall asked, where every prompt before it asked one — and its `agent_start` reaches the daemon at once, so the daemon sees the turn begin and sends the waiting task nothing until its end: the step reads one busy answer at most there, for a send that reached the agent before that `agent_start` did.
`--base-commit <rev>` takes the tree of that commit with `git archive` into a directory of the run's own under `TMPDIR`, lays this checkout's driver file over it, gives it node_modules of its own with `bun install --frozen-lockfile`, and makes the same four checks there in a subshell whose root is that tree, so the daemon, the `legion` and both plugins the driver builds are the base's.
The driver names no Go symbol the base lacks: it reads the claim row's `ended_work` through SQL and the relaunch sentence as literals, so over a base whose schema has no such column the read itself fails `claim-row`.
That run must fail, and the script's `negative-control` check reads its `proof.log` for five steps each failing at the assertion it names — `busy-late-turn` at `stale-result`, `newer-task` at `accepted`, `relaunch-subagent-worker` and `relaunch-subagent-architect` at `sentence`, and `relaunch-task` at `claim-row` — and prints what `busy-own-turn` and `idle-control` did there as it came.
An empty `<rev>` is refused with exit 2; the DSN is read with the same loopback guard before the tree is taken, and a refusal of the base run (exit 2) is the script's own exit 2; and a `proof.log` an earlier run left in the evidence directory is removed before the base run, so only that run's steps are read.

What the proof stands in for lies outside the rule, and is what [`claim-compaction.sh`](#claim-compactionsh) stands in for: the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board, Envoy's listener is the package's `noticeListener` for what the daemon publishes and a consumer-answering stand-in for what a pane registers, the two Apps' tokens are placeholders, and each pane's provider and the one memory backend are stand-ins of the driver's own.
The issues, their claims, their slots and the task each phase worker's start left pending are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents and their deaths.
`BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, each pane's output and the driver's output, and with `--base-commit` the base run's and the negative control's own transcript;
the run's work directory, the driver binary among it, is under `TMPDIR` too.

## refusal-fallback-omp.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp bash scripts/e2e/refusal-fallback-omp.sh     # → "refusal fallback e2e: PASS in <n>s", exit 0
```

A content-filter refusal must move the same session to the next model until the plugin's cooldown ends, so this proof measures both switches in a long turn.
A rate limit instead waits only for the host's suppression.
Its four panes run together for twenty-one minutes, outside the plugin's unit-test suite.
The retried-429 pane needs the transport's ten-minute first-event budget, the host's five-minute suppression and the request after the return within that span.
It runs on any Linux host with `bash`, `bun` (after `bun install` at the checkout's root) and `go`, which builds the one server it starts — no PostgreSQL, no Docker, no kube context and no tmux, so a Legion pod, a devbox and a runner holding the pinned binary all run it.
`LEGION_OMP_PATH` is required and names the Oh My Pi every pane runs, an absolute executable, as for [`provider-error-retry.sh`](#provider-error-retrysh), and the script prints which build it ran.
It reaches no network:
each pane's model gateway, the stand-in daemon and the stand-in Envoy listener are loopback servers of the driver's, and the NATS server the Envoy extension connects to is one the run builds and starts itself (`packages/envoy/internal/testnats/cmd/natsd`, on a port the kernel picks, logged to the evidence directory), since a session a listener can give no consumer receives nothing and its claim boot ends it.
A pane that does not settle is bounded by the driving span and two allowances of 150 seconds for its last return and shutdown.
The inventory allows thirty minutes, including setup, so the proof can report those failures itself.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `bun` on PATH, the driver and the two packages' `node_modules`, and the Oh My Pi `LEGION_OMP_PATH` names, whose version is printed with the run's cooldown and drive times |
| `nats` | the JetStream server the run builds and starts (`packages/envoy/internal/testnats/cmd/natsd`), whose URL the driver is given as `REFUSAL_FALLBACK_NATS_URL` |
| `runs` | the driver (`packages/pi-legion/scripts/refusal-fallback-pane.ts`, run with `bun`), which prints one section per expectation of its own |

Four Legion panes run together, each the root architect of its own issue, each one real `omp --mode rpc` child with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` loaded and its own OpenAI-shaped stand-in.
The profile walks from `standin/strong-model` to `standin/weak-model`, with `retry.fallbackRevertPolicy: never` and `retry.rateLimitWalksChain: true`.
The stand-in answers each request with a `bash sleep`, which keeps the turn running and makes the next request another reading of the model.
The final-429 pane sleeps ten seconds; the other panes keep their 58-second sleeps even when the driving span grows.
The panes differ in the answer that refuses:

- `filtered-clean`: `finish_reason: content_filter` with no content, which Oh My Pi may replay, so the host walks its own chain and the plugin arms the return from the host's own reason;

- `filtered-after-text`: the same after streamed text, which is replay-unsafe, so the host leaves the session where it is and the plugin walks the chain itself;

- `rate-limited`: HTTP 429 with `retry-after: 60`, retried inside the transport until its first-event budget ends.
  The host then sees a timeout with no retry-after, walks the chain and suppresses the model for its five-minute floor.
  The plugin returns within one request's cadence after that suppression, before the ten-minute plugin cooldown would end.

- `rate-limited-final`: the same 429 with `x-should-retry: false`, which the transport surfaces.
  The host walks the chain and suppresses the model for sixty seconds.
  This pane requests every ten seconds, so a plugin that ignores suppression produces a request before it ends.

What the run holds each pane to:
the first request goes to the refused model and the next to the chain's next one (`<pane>-walks-the-chain`);
the arming the pane recorded in its own transcript has the cause and the due time that fallback calls for (`<pane>-arms-the-return`);
no request at all goes to the refused model between the fifth minute and the end of the ten-minute cooldown (`<pane>-quiet-between-five-and-ten`), which is the window a restore of Oh My Pi's own would show in, since five minutes is its own floor for a suppression it cannot time;
the first request after the cooldown goes to that model again (`<pane>-comes-back-after-ten`);
and each rate-limited pane returns after its host suppression, with the transcript's `model_change` timestamp within one request's cadence after that suppression (`<pane>-comes-back-on-the-suppression`).
The first request on the strong model must also precede the plugin cooldown's end.
The transcript is needed because the host chooses a request's model before the plugin's context hook switches it: a request alone reads the switch one request late.
Unlike a stage proof, a failed expectation does not stop the driver:
every measurement is reported and any failed expectation makes the run exit non-zero.
`REFUSAL_FALLBACK_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) holds the transcript, `logs/nats.log` of the JetStream server the run starts, and a copy of every pane's Oh My Pi transcript;
each pane's scratch root is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume.
The run's own scratch directory, which holds the natsd it built and that server's JetStream store, is removed at the end with the server, however the run ended; the evidence directory is never touched.

## handoff-records.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/handoff-records.sh     # → "handoff records e2e: PASS in <n>s", exit 0
```

sjawhar/legion#2354's live proof that a phase's handoff is a record on its Dispatch issue (its A3, A6, A10 and the daemon's half of A7, and `HANDOFF_NOT_NEW`), which the integration issue after it runs again on main (A11).
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the driver also creates Dispatch's own database on the same server and drops it on exit, so the DSN's role must be allowed to create and drop databases, and the server must offer the `pgvector` extension Dispatch's migrations create.
That server must be this machine's: the DSN's host must be loopback, and `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The script starts no database.
The broker is the run's own, as for [`child-adoption.sh`](#child-adoptionsh).
A run takes two to four minutes, most of it building Dispatch and the driver.
The four checks are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestHandoffRecordsLive` (`internal/daemon/handoff_records_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Nothing of the record path is stood in for.
The driver builds `packages/envoy`'s `cmd/dispatch` and runs it as `packages/dispatch/e2e/run-server.sh` does:
`DISPATCH_AGENT_TOKEN` (a token of the run's own, which the daemon's `dispatch_token_file` and the CLI's `DISPATCH_TOKEN` carry), NATS off (`DISPATCH_NATS_DISABLED=1`), the trusted identity header the setup writes through, no `DISPATCH_*`, `ENVOY_*` or `NATS_*` variable of the caller's shell, and a database `dispatch_handoff_records_<random>` of its own.
On it the driver creates a project of the run's own (`HR<6 hex>`, since a Dispatch project key is at most ten characters and the daemon's project is its Dispatch project), sets `acme/widgets` as its default repository, and creates seven issues.
It boots the whole daemon through `run`, the function `legion start` calls, with `dispatch_url` at that server, so its every Dispatch read and write
— the issue list, status writes and messages, and the read of the record a completion names — goes to the real routes.
Four of the issues are seeded in the daemon's store, each the root of its own tree with its slot:
two in `planning`, one in `testing` and one `implementing` on open pull requests, each phase's worker a launch a previous daemon began, which the boot relaunches serving run 1.
Each worker is brought to ready over the daemon's worker stream as its pane's shim brings it (answering the daemon's negotiation, state probes and prompts, each prompt starting a turn the step ends after its completion), registered under a session the step names, and completes with a grant minted for it over `POST /legion/v1/handoff/complete`.
Every handoff is written and read with the real `dispatch` CLI (`bun packages/envoy-client/bin/dispatch.ts`) as that session (`DISPATCH_HOST=omp`, `DISPATCH_SESSION_ID`, `DISPATCH_URL`, `DISPATCH_TOKEN`), with a home, configuration file (absent) and session state of the run's own.
The `completion head` step's reports are the real `findHandoffReport` itself, run under bun by `completion-head.ts` through the pane's own call — `paneHandoffReport` on the session's envoy.json by the pane's rule (`sessionConfigFile("omp", …)`), as pi-legion's extension makes it — so each report reads its record from this run's Dispatch over HTTP with that session's own credential, and the program prints the completion that call would send as one line of JSON.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a6-a-40kb-handoff-reads-back-byte-identical-two-writes-are-versions-1-and-2` | two `handoff-write`s of 41 KB bodies (JSON objects with a proof list, non-ASCII text and literal escapes a re-encoding would change, ending in a newline) on the fifth issue, which no daemon holds | versions 1 and 2; `handoff-read` (the newest) and `handoff-read --version 1` print one metadata line, then each body byte for byte (sha256 printed) |
| `a6-control-a-body-one-byte-over-the-cap-is-refused` | `handoff-write` of a 262145-byte body, then the same body posted raw with the agent's bearer | the CLI exits non-zero carrying Dispatch's 413 `CAP_EXCEEDED`, which names 1 byte over the 262144-byte limit, since the server owns every bound and the CLI checks no length of its own; the raw post answers 413 `CAP_EXCEEDED`; the issue still lists versions 2 and 1 |
| `a3-a-record-another-session-wrote-is-refused-at-completion` | a `plan` record written under another session; the planner's completion naming it | 403 `HANDOFF_SESSION_MISMATCH` naming both sessions; for three seconds the issue stays in `planning` |
| `a3-control-the-planners-own-record-moves-the-issue-to-implementing` | the planner's own `handoff-write` and the same completion naming that record | 200 and the issue in `implementing` |
| `a7-a-record-the-daemons-session-wrote-is-refused-the-tester-writes-it-again-and-the-reviewer-is-told-it` | a `test` record posted to Dispatch's own handoff route with the daemon's session `legion-daemon:<PROJECT>` as its actor, the author of the records the issues carry from before handoffs moved to Dispatch (the `dispatch` CLI is this proof's worker side and refuses a session id with a colon in it); the tester's completion naming that record; the tester's `handoff-read` and `handoff-write` of the body it read; its completion naming the rewrite with verdict `pass` | Dispatch holds the record as version 1 under that session, the body byte for byte; the completion is refused 403 `HANDOFF_SESSION_MISMATCH` naming that session and the tester's, the issue still in `testing`; the rewrite is version 2 under the tester's session with the same body; the pass moves the issue to `reviewing`, and the reviewer the daemon starts is prompted with a task naming `Handoff: test version 2 (dispatch handoff-read --issue <KEY> --phase test --version 2)`, which its own `handoff-read --version 2` reads as the tester's |
| `handoff-not-new-the-implementers-round-1-record-is-refused-in-round-2` | the implementer's round-1 record and completion; the tester the daemon starts, prompted with its task, failing the round with its own record; the implementer's round-2 completion naming its round-1 record; then a new record and its completion | `testing`, then `implementing` again with the implementer prompted its round-2 task; 409 `HANDOFF_NOT_NEW` naming the round-1 record with the issue still `implementing`; the control 200 and `testing` |
| `completion head` | three `handoff-write`s on an issue of the step's own, one per phase word, each body naming a head of the run's own (40 lower-case hexadecimal characters derived from the run's issue key and that word); `completion-head.ts` under bun for the tester, the planner and the reviewer, each reading the record of its own phase; then the same three on a second issue whose records name no head | each role's printed completion carries that role's own phase's head as `commit`, beside that record's id and version; the control's three print `handoffId` and `handoffVersion` alone, with no `commit` in them at all |
| `a10-control-with-dispatch-up-the-first-write-succeeds` | the planner's first `handoff-write` with Dispatch up | version 1 |
| `a10-with-dispatch-stopped-the-write-fails-and-the-completion-is-refused` | the Dispatch process stopped (SIGINT); the planner's `handoff-write`; its completion naming the version 1 that exists | the CLI exits non-zero naming the failed connection (`Unable to connect`); 502 `DISPATCH_READ_FAILED` naming the refused dial; the issue still `planning` |
| `a10-dispatch-restarted-the-retried-write-and-the-completion-land` | Dispatch started again on the same database and port; the same `handoff-write`; its completion | version 2; 200 and `implementing`; `GET /api/v1/issues/<KEY>/handoffs`, the list Conversation reads, holds version 2 by the planner's session newest, then version 1 |

What the proof stands in for lies outside the records:
the broker is a native `nats-server`; GitHub is one REST stand-in, the daemon's (each repository with default branch `main`, nothing else);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace.
The issues, pull requests, slots and the claims the boot relaunches are seeded through the store, as every daemon test seeds its fixture.
`HANDOFF_RECORDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## approved-version-news.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] [APPROVED_VERSION_NEWS_MODEL=<model>] \
  [APPROVED_VERSION_NEWS_MODEL_KEY_FILE=<file>] [APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE=<gateway audience>] \
  [APPROVED_VERSION_NEWS_STEP=a4|off|answers] [APPROVED_VERSION_NEWS_ARM=head|base] [APPROVED_VERSION_NEWS_RUNS=<n>] \
  bash scripts/e2e/approved-version-news.sh [--part one|both] [--control | --base-commit <rev>]
# → "approved version news e2e: PASS in <n>s (assertions: <counted>/<expected>; part two: a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203); off head 3/3, base <p>/<n> (…); answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms); model calls: <n>)", exit 0
```

dispatch://INFRA-175's live proof, its check `c-live`: one approval request covers a root's spec and its Verification document, one approval opens both, a new version of either closes the gate, and an approved new version reaches the worker holding each affected issue's phase, naming what changed, without the daemon moving an issue or stopping a turn.
It is one script in two parts.
Part one is a driver with no agent, and proves what the daemon sends.
Part two is real Oh My Pi sessions, and proves what the prompts make an agent do with a new version, which no driver can stand in for.
A run of both parts is the default and the `c-live` command.
A run that sets `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` or `APPROVED_VERSION_NEWS_RUNS` is a measurement, not `c-live`, and its last line reads `MEASURED`, never `PASS` (part two, below).
`--part one` runs part one alone, and its last line says that part two did not run (`approved version news e2e: PASS in <n>s (assertions: <counted>/<expected>; part one alone, part two did not run)`).

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `tar`, `awk`, `bun` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names a PostgreSQL on this machine:
the drivers create their databases there, Dispatch's and one for each daemon run, and drop them on exit.
The DSN's role must be allowed to create and drop databases.
The server must offer the `pgvector` extension that Dispatch's migrations create.
The `arguments` check refuses a DSN that is unset or whose host is not loopback with exit 2, before anything is built or extracted.
Part two also needs `LEGION_OMP_PATH` (an executable), `ANTHROPIC_BASE_URL` (the model gateway) and a model key, each refused with exit 2 when it is missing; part one needs none of them.
The model key is the key in the file `APPROVED_VERSION_NEWS_MODEL_KEY_FILE` names (default `/var/run/model-gateway-key/key`, where a Legion role pod mounts the gateway's key).
Where that file holds no key, `APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE` names the audience the cluster model gateway takes a pod's identity token for, and part two runs on the pod's own Google identity token for that audience in its place:
a Kubernetes Job of the cluster's `builds` namespace that carries the deployment's gateway label (`<deployment domain>/model-gateway: "true"`) holds no key, and signs in to the cluster model gateway with that token.
The GKE metadata server mints the token, which lasts an hour, and `curl` fetches it.
The `gateway-token` check mints it into a key file of the run's own scratch, mode 600, before anything is built, and a refresher in the background mints it again whenever the token in that file has 40 minutes left (`gateway_keep_seconds`), until the script ends;
a mint that fails is said in the transcript and tried again 30 s later.
The driver reads the key file at the start of each run of part two and gives the key to that run's panes' environment alone, so a run that starts late runs on the token minted last.
No key and no token is printed.
Part one's broker is the run's own, as for [`child-adoption.sh`](#child-adoptionsh).
A measured run of part one in a Legion worker pod took 146 s, 74 s of it the driver and most of the rest building the driver and Dispatch.
A measured run of both parts took 2774 s.
Part two's eighteen runs took 103 s to 178 s each, 2645 s in all, and made 248 model calls.
The negative control took 276 s, and two minutes of that was the bounded wait that its failure ends.
The run around each driver is [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s four checks.
The script makes that run in a subshell of its own, so that it can read the run's outcome and the driver's output.
The script prints the last line itself, through [`lib/run-verdict.sh`](#librun-verdictsh).
That line reads PASS, the control's verdict or `MEASURED` only for a run that reached one of the script's two ends, each of which calls `run_end`: the exit of a run of part one alone, or the script's last statement.
A run a signal ended reads `FAIL at <check>`, naming the check it stopped in, since bash runs the exit trap with status 0 then, and keeps the signal's status;
an `exit 0` before either end reads FAIL and exits 1.
A refusal inside the lib, exit 2, is the script's exit 2 too.

| check | what it holds |
| :--- | :--- |
| `arguments` | `--part` is `one` or `both`; `--control` and `--base-commit` run part one alone, and `--part both` with either is refused; `LEGION_TEST_PG_DSN` is set and loopback; the base, when a run uses it, is the commit of this checkout `--base-commit` names, or else the parent of the first commit in `HEAD`'s history that adds a news mark, which the clone holds (`news_base`), and a part-two driver file that names no news mark, or that assigns one in a form the script does not read, fails the run with exit 1; part two's inputs are there when part two runs, its model key among them: a key file that holds a key, or else an audience of the pod's identity token in `APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE`, of letters, digits and `._~:/-` alone, with `curl` on `PATH` to mint it, which fails the run with exit 1 otherwise; none of `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` and `APPROVED_VERSION_NEWS_RUNS` is set for a run of part one alone; anything else is refused with exit 2; and the jj the daemon runs, `LEGION_JJ_PATH` where it is set and the `jj` on `PATH` otherwise, is 0.38 or later, read from `jj --version` as the daemon's boot reads it, which fails the run with exit 1 otherwise (`check_jj`) |
| `gateway-token` | when part two runs on the pod's identity token: the metadata server minted a JWT for the audience whose `exp` claim leaves it more than 40 minutes (`gateway_keep_seconds`), written to a key file of the run's own scratch under `TMPDIR`, mode 600, which is removed on any exit; a first mint that fails fails the run with exit 1, before anything is built; the check starts the refresher, which mints the next token when the one in the file has 40 minutes left and tries again 30 s after a mint that fails, until the script's exit stops it (`mint_gateway_token`, `refresh_gateway_token`); [`lib/approved-version-news-runs.test.ts`](lib/approved-version-news-runs.test.ts) drives the script's run of both parts over a stand-in `curl` that answers the metadata server with JWTs whose `exp` claim it sets, beside a run on a key file and a run with neither a key nor an audience |
| `plan` | when part two runs, before part one: part two's driver, built from this checkout with `-tags e2e` (`build_daemon_driver`), the one build both parts then run, prints its plan under `-part-two-plan` and makes no run, with no `LEGION_TEST_PG_DSN`, so it makes no database (`driver_plan`): a `plan step <word> <name> <arm>…` line for each step, in order, and `plan runs <n>`; it is read once with no pick, the plan of a full run, and, for a run that picks, once more with the run's pick; a pick the driver refuses (`plan refused: …`, a value that names no step, no arm or no count) is refused with exit 2, in the driver's words; a driver that prints no plan, or a plan of no step, a step of no arm or of an arm other than `head` and `base`, or no count, fails the run; `head_only` holds the measurement that retired each base arm, which the driver does not know, and the plan of a full run must agree with it (`check_plan`): a step the plan makes in the head arm alone that `head_only` holds no measurement for, a step it makes in both arms that `head_only` holds one for, and an entry of `head_only` for a step the plan does not make each fail the run, naming the step |
| `base-tree` | with `--control` or `--base-commit` alone: the base extracted with `git archive <rev> \| tar -x` into a scratch tree under `TMPDIR`, removed on any exit, with this checkout's part-one driver copied into it (its three files: the test, its steps and its seed), and a test file of the control's own for each seam the driver calls that the base lacks (`control_compat`), each named in the transcript |
| `prerequisites`, `broker`, `driver`, `proof` | [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, for part one over the build tree, which is this checkout or that scratch tree, and for part two over this checkout: in a run of both parts, `driver` notes the binary the `plan` check built and builds nothing, so the run builds the driver once; in a run of part one alone, the control's included, it builds the package's `-tags e2e` test binary from the build tree; and `proof` runs `TestAnApprovedVersionReachesItsHolderLive` (`internal/daemon/approved_version_news_live_test.go`) or `TestRealSessionsTellAndAnswerANewVersionLive` (`internal/daemon/approved_version_news_sessions_live_test.go`, under a deadline of 9 minutes for each run the driver's plan of this run makes and 20 more, 128 minutes for the twelve runs of a whole part two, which makes no base run of `a4` or `answers`; `part_two_deadline`) |
| `assertions` | each step of part one printed its `ok` line and as many `   assert <step>: …` lines as the script's `part_one_checks` says it makes, 53 in all; the count is made before the run's status is read, so the last line of a failed run names it too |
| `control` | with `--control` or `--base-commit` alone, in place of `assertions`: part one failed, its driver ran, its first `FAIL` line names `a2-the-reviewer-is-told-the-changed-sections`, that step's five setup checks held before it, and the line holds the one-approval check's own words, `waited … for a task queued for the reviewer of <key> behind its open turn; last seen: …` (`control_failure`); a pass, a failure before the driver ran (the build of the base tree among them), a killed or timed-out driver, a `FAIL` line naming another step, a failure inside A2's setup, and a failure at that check in other words, such as the line the driver prints when its harness fails because the base daemon died, are each `no control`; [`lib/approved-version-news-verdicts.test.ts`](lib/approved-version-news-verdicts.test.ts) (`bun test scripts/e2e/lib`) runs this decision, `control_verdict`, over driver output of each kind |
| `key-leak` | once part two ran: nothing of the model key occurs in the evidence directory, counted with `grep` reading what it looks for from a pipe or a file, so only the count is printed: a key file's first 8 characters, or, for the identity token, the header of each token the run minted, which names the key Google signed it with and opens every token signed with that key, where a JWT's first 8 characters are those of every JWT whose header names its algorithm first; a key file it can no longer read, or that holds nothing, fails the check, naming the file |
| `part-two` | passed by a run of part one alone, which says part two did not run; otherwise, for each step the driver's plan of this run makes and each arm it makes that step in, `<step> <arm>: <p> of <n> runs that reached the assertion passed`, counted from the driver's `run <step> <arm> <n>: PASS` and `FAIL:` lines against the plan's count of runs, with each `SETUP:` or `HARNESS:` run named and not counted; every head run reached its assertion and passed, and a head run that did not fails the check, which names that run's line; the base arm bites for a step where a base run failed at its assertion, and a base arm that passed every run that reached its assertion is `no control` for that step, which the last line says and which fails nothing, as is a step whose base arm the pick leaves out; `a4` and `answers`, which a run that picks no arm makes in the head arm alone, each read `<word> head <p>/<n> (head only: …)` with the measurement that retired its base arm (its entry of `head_only`, `head_only_why`); a setup failure never makes the control bite; a run that sets any of the three variables that pick part two's runs reads `MEASURED` in place of PASS, and its part of the last line opens `a partial run picked by <each variable it set>`, then names each step and arm of a full run's plan the pick leaves out and its count of runs of each arm where it is not a full run's (`pick_said`) (`part_two_step`, `check_plan` and `part_two_deadline`, which [`lib/approved-version-news-verdicts.test.ts`](lib/approved-version-news-verdicts.test.ts) runs over driver output and plans of each kind, a full run's `a4` and `answers` and a pick of one arm among them; [`lib/approved-version-news-runs.test.ts`](lib/approved-version-news-runs.test.ts) drives the script's run of both parts over stand-ins, a full run, picks of `ARM=base`, `STEP=a4` and `RUNS=1`, a pick whose head run fails, and plans that add a step, give `a4` its base arm back or refuse the pick) |

### Part one

Nothing of the approval path is stood in for.
The driver builds `packages/envoy`'s `cmd/dispatch` and runs it on a database of its own.
Its events go to the run's `nats-server` (`NATS_URLS`), and it takes the trusted identity header and the agent token the daemon presents.
This is the form `startScratchDispatchWithNATS` starts.
The driver starts it through the options that helper wraps, so that Dispatch runs in the checkout the script names and writes `dispatch.log` beside the daemon's log.
The person `smoke` approves every version through `POST /api/v1/artifacts/{id}/reviews`, which answers the approval request open on the document, when there is one, for every document it names.
Each tree's architect opens its approval request through `POST /api/v1/artifacts/{id}/approval-requests`, the route `dispatch request-approval` calls, with `include_verification` for a tree with a Verification document, and writes each new version through Dispatch's own edit route, `POST /api/v1/artifacts/{id}/edits`, as its session.
The daemon is the whole daemon, booted through `run`, the function `legion start` calls, with `dispatch_url` at that server, and hears every document event Dispatch publishes over JetStream, as it does in production.
The first run gates `root-issues` and drives the first seven steps; the eighth stops it and boots a second daemon on a configuration, a database and a Dispatch project of its own, gating nothing, against the same Dispatch.
Every member of every tree is seeded in the daemon's store in its phase, as every daemon test seeds its fixture: an admission slot, its tree's lifecycle open under the workflow, and an open pull request unless it stands in `admitted`.
These are what the daemon's start path reads, and it writes none of them.
The claims, their phases rows and their entries are that path's own, so every holder a step tells stands where production's holders stand.
Each root is recorded at `admitted` and its architect is started as admission's promotion starts it (`workflow.Engine.StartArchitect`, which raises the architect's entry and queues its start).
The root is then moved to the phase its step needs, and each member's phase worker is started as the promotion of a mid-phase member starts it (`Engine.StartPromotedWorker`, which raises that role's entry).
The booted daemon's outbox runs each start: it creates the claim and queues its task at the start's entry.
Before the first step, the boot waits for each claim to take that task, and checks that each stands at an entry of 1 or more of its role's phases row, given that entry.
A claim that stands anywhere else fails the run as `FAIL setup: …`, naming the claim and both numbers.
Where the schema holds the told record (`design_news_told`), each member seeded in a phase with work takes a holder row that the driver writes by hand: version 1 of each document its tree registers.
The start path cannot write that row here: its raise of an entry writes the row from the tree's gate as it stands, and each gate is registered and opened in its own step, after the boot.
So the seed checks each row against the row the start path writes for the same holder while its tree's gate stands approved at version 1, read in a savepoint that is rolled back once the row is read.
A difference fails the run as `FAIL setup: …`, naming the issue, the field and both values.
A daemon from before that record has no such table, and nothing is seeded or checked there.
No session of part one runs the `legion` plugin or writes a transcript, so part one has no contract refusal of the plugin to read, which part two fails a run on.
A2 runs first, and each gate is registered and opened in its own step, by its architect's `register_gate` and the person's approval: a daemon from before the change refuses A1's `criteria` registration, and the negative control must fail at a delivery rather than there.
Each role is brought to ready over the daemon's worker stream as its pane's shim brings it, answering the negotiation and the state probes, working each prompt as one turn, and opening a turn of its own where a step needs one running;
it calls the daemon's routes with grants minted for its registered session: `register_gate`, `handoff_complete` and `request_backward_move`.
Every check that holds prints `   assert <step>: …`, which the script counts, and the first that does not prints `FAIL <step>: …`;
a failure outside the checks, such as the harness's read of a daemon that died, prints `FAIL <step>: the step stopped on the failure the test log above names`, in words of no check;
every wait is bounded and its failure names what it waited for and what it last saw;
and every check that nothing arrives watches a window, from the act it is about until three seconds past a delivery of the same run, in which that delivery arrived.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a2-the-reviewer-is-told-the-changed-sections` | two roots in `reviewing`, each registering its spec alone: each architect's approval request, `register_gate` of the spec at version 1 and the person's approval; then the first root's architect's version 2, changing `## Design`, the reviewer's own turn, and the person's approval of version 2; once the task is seen queued, the turn's end; then the reviewer's `request_backward_move` to `implementing` | each gate open at version 1, the first closed at version 2, the reviewer in its turn, and the gate open again at the approval (these five hold on a daemon from before the change too); then a task queued on the reviewer's claim behind its turn, with its connection sent nothing for three seconds; once the turn ends, that same delivery sent, naming `"Design"` and versions 1 and 2, and not `"Summary"`; the issue still `reviewing` three seconds on, then `implementing` after the move; the second root's reviewer and architect sent nothing in that window |
| `a1-one-request-opens-both-rows` | a root in `admitted` with a Verification document: its architect's one approval request with `include_verification`, `register_gate` of `criteria` and then of `spec`, the person's one approval of the spec, then version 2 of the Verification document | the ask names both documents at version 1; `GET /legion/v1/state`'s `gatedSteps` both registered and `waiting`, then both `approved`, with the root released into `planning`; then `criteria` waiting at version 2 with version 1 approved, `spec` still approved |
| `a3-a-checks-change-reaches-accepting-and-implementing` | a root in `accepting` and a root in `implementing`, each registering both documents, the second's spec holding an open decision block: the person's answer to that block, which Dispatch writes as version 2 and approves by carrying the approval before it; in that window version 2 of the first root's Verification document, changing its check, approved; then the same of the second root's | the second root's `spec` row open at version 2; the root architect, which holds the first root in `accepting`, sent a task naming the changed check and versions 1 and 2, at the entry the start path gave it, the root still `accepting` three seconds on; the second root's implementer and architect sent nothing in that window; then that implementer sent a task naming its changed check and versions 1 and 2, and no spec section |
| `a5-the-tester-passes-and-the-reviewer-is-told` | a root in `testing` with no child, registering both documents: the root tester's own turn; version 2 of the root's Verification document, approved; in that turn, the tester's `test` handoff written on Dispatch's handoff route and its completion with a pass; then the turn's end; then a second tree, a root at `admitted` with a child in `testing`, registering both documents, version 2 of that root's Verification document, approved, and the child's tester's handoff and pass (a root in `testing` with an open child would wait in `awaiting_children`, dispatch://INFRA-3320 R9) | the news queued behind the turn; the completion 200 and the root in `reviewing`; the reviewer the pass launches, brought to ready, sent a start task naming the changed check and versions 1 and 2; the tester, whose phase ended before its task could go, sent nothing in that window; the second tree's gate open at version 1; the child in `reviewing`, and its reviewer's start task naming no check and no change, the version having changed nothing the child holds |
| `a6-a-merged-root-is-told-nothing` | a root in `merging` with its child in `reviewing`, registering its spec alone: GitHub's close of the root's pull request as merged, a `notifications.github.…pr.<n>` envelope as Envoy relays the webhook; then version 2 of the spec, approved; then the merger's `request_backward_move` to `implementing` | the merge recorded and the root still in `merging`, its close waiting for the child; the child's reviewer sent a task naming `"Design"` and versions 1 and 2; the merger sent nothing in that window; the move refused `BACKWARD_REFUSED` naming the merge, the root still `merging` |
| `a7-the-merger-waits-then-reads-the-opening` | two roots in `retro` registering both documents: version 2 of the first one's Verification document, which closes its gate; both implementers' completions of retro; then the person's approval of version 2 | both in `merging`; the second's merger launched, and in that window the first's merger not launched; after the approval the first's merger launched, brought to ready and sent a start task holding its own text, a blank line, and then `The design gate of <root> opened`, naming the changed check and versions 1 and 2 |
| `r6-only-the-root-is-told-of-its-checks` | a root in `retro` with a child in `implementing` and a child in `testing`, registering both documents (a root in `implementing` with an open child would wait in `awaiting_children`): version 2 of the root's Verification document, approved | the root's implementer sent a task naming the changed check and versions 1 and 2, and the root's architect a summary naming the same, each at the entry the start path gave it; neither child's worker sent any task in that window |
| `off-the-daemon-sends-nothing` | the second daemon, under `gates.design: off`, with a project of its own whose default repository is `acme/gadgets`: two trees' architects register their specs, the first tree's root in `retro` with a child in `reviewing`; version 2 of the first tree's spec, approved; the second tree's tester writes its `test` handoff and passes | each gate approved at version 1 at its registration, with no person asked; the approval's `artifact.approved` event in the daemon's `processed_events`; the reviewer the pass launches sent its task; the first tree's architect, implementer and child reviewer sent nothing in that window |

What part one stands in for lies outside the approval path:
the broker is a native `nats-server`;
GitHub is the package's REST stand-in, `repositoriesGitHub` (each repository with default branch `main`, every other request answered 404);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace.

### The base and the negative control

The base is the newest commit that carries none of the head's news marks: the first parent of the first commit in `HEAD`'s history that adds a news mark to `packages/daemon/internal/prompts` (`news_base`).
The news marks are the sentences part two's driver reads a pane's prompt for to tell the arms apart, every `sessions…Mark` constant of `internal/daemon/approved_version_news_sessions_live_test.go`.
The script reads them from that file and keeps no copy of them, and a file that names none fails the `arguments` check with exit 1.
A line that assigns a `sessions…Mark` constant in any other form than its name, `=` and its text in double quotes, alone on the line, fails that check too, naming the line, since a mark the script leaves unread would move the base later.
`git log -S<mark>` names each commit that adds or removes a mark and skips merge commits, so a forward merge that brings a mark in from main is never the commit found.
Of those commits the script takes the first in `git rev-list --topo-order --reverse HEAD`, where each commit comes after its parents.
The base was `git merge-base HEAD origin/main` until #3995 merged.
That change brought the news marks to main, so the merge base of a branch merged forward past it carries #3995's own sentences.
Part two's driver refuses a base arm whose prompt carries the head's mark, and part one's control passes there, so the merge base is no control.
The base no longer moves with main, so it differs from the head by main's later changes as well.
On main, and on a branch merged forward past #3995, it is `e3152081a4c3`, the parent of #3995's squash commit `b537812fb53d`.
The driver compiles there, and its `registeredStep` refuses nothing A2 needs, since A2 registers its spec alone.
The base's Dispatch serves no `PUT /api/v1/projects/{key}/default-repository`, which #4457 added after #3995, and answers it 404.
The driver then sets the project's default repository through `PUT /api/v1/settings/repo-projects/{owner}/{repo}`, which names the project as the repository's default one and which that Dispatch serves (`setDefaultRepository`).
When Dispatch refuses that route too, the run fails, and its FAIL line names both routes' answers, each with its status and its body.
The driver's boot note names the route it used.
The plan's own control runs used `2a6ff6c03269dc9377bf60f8f06e6682df55419e`, the base before the branch's forward merges.
Part two and the control need the checkout's history down to the base, which a shallow clone lacks.
The `arguments` check refuses with exit 2 a history in which no commit adds a news mark, or whose first such commit has no parent in the clone.
The refusal names the remedies: fetch the history (`git fetch --unshallow`), or, for part one's control alone, name its base with `--base-commit <rev>`.
`--control` runs part one's negative control against the base, and `--base-commit <rev>` against `<rev>` in its place, with no search for the base.
The script takes that commit's tree with `git archive | tar -x` into a scratch directory under `TMPDIR`, copies this checkout's part-one driver into it (`approved_version_news_live_test.go`, `approved_version_news_part_one_steps_live_test.go` and `approved_version_news_seed_live_test.go`), and builds the daemon and Dispatch both from that tree, so nothing of this checkout is written.
The driver calls three seams the base lacks, which this change defines beside the basis tests (`internal/daemon/basis_stays_scratch_dispatch_test.go`), a file the control does not copy: `seedTransact`, the seed's transaction, `recordTaskAt`, which keeps a member's plan task where its recorded phase stands, and `versionNewsPluginContract`, the contract its claims register with.
So the control copies the base's version of each into the scratch tree, a test file of package daemon of its own under `//go:build e2e`, only where that tree defines no such function, and its transcript names each file it writes (`control_compat`).
The base's packages, and any daemon built from them, carry none of them.
Each version's Go is a file under `scripts/e2e/lib` whose name ends `.go.txt`, so no Go tool reads it there: `approved-version-news-control-transact.go.txt`, `approved-version-news-control-task.go.txt` and `approved-version-news-control-contract.go.txt`.
There, `seedTransact` opens a commit scope (`intake.WithCommitHooks`), runs the write in one transaction on the base's `Pool` and runs the hooks once it committed, as the seed did before #4533 moved it onto `store.Transact`, which the base lacks; `recordTaskAt` does nothing, since the base records no task place; and `versionNewsPluginContract` returns the base's constant `api.DaemonAPIVersion`, which #5399 made a function of the contract registry.
The rest of the driver is main's own start path, and it reads and writes the told record in SQL alone, so it builds there.
On that daemon A2's five setup checks hold and its sixth fails, since no task is ever queued for the reviewer.
The script reports the control as biting only for that failure in that check's own words: `waited … for a task queued for the reviewer of <key> behind its open turn`.
A failure there in other words, such as the line the driver prints when its harness fails because the base daemon died, is `no control`.
Either flag runs part one alone: the control is part one's, and part two carries a control of its own, its base arm.

### Part two

Every part a session touches is the real one.
Each pane is a real `omp --mode rpc` (`LEGION_OMP_PATH`) under the real `legion worker-shim`, started by `internal/daemon/localruntime_live_test.go`, with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed into an Oh My Pi profile of the run's own, and this checkout's `dispatch` first on its `PATH`.
Its model is the real one: the gateway `ANTHROPIC_BASE_URL` names, reached through a proxy of the driver's own that counts each model request and keeps nothing of it, with `APPROVED_VERSION_NEWS_MODEL` (default `claude-opus-5-5`) for every model role at the `xhigh` thinking level, the fleet's own model and level.
The prompts are written for the model the fleet runs, so a cheaper one measures that model rather than the prompts: on `claude-sonnet-5-5` at `medium` the head arm's architect wrote the child's version 2, named the rule against an approval request, and sent no message.
The driver reads the key file itself and gives the key to each pane's environment alone, where the profile's `apiKey: ANTHROPIC_API_KEY` reads it.
The script exports no key, and it unsets the caller's `ANTHROPIC_API_KEY` before either part, so no build, broker or service holds one.
`key-leak` counts the key's first 8 characters in the evidence directory.
The panes register with a real Envoy listener, `packages/envoy/cmd/listener`, claim their roles at it and publish to it.
The listener runs on a broker of the driver's own, `natsd` (`packages/envoy/internal/testnats/cmd/natsd`), as [`envoy-session-delivery.sh`](#envoy-session-deliverysh) runs them.
The reason is that the listener is built and tested against the checkout's nats-server, and the lib's pinned broker is an older one.
The lib's broker still starts, and part two leaves it idle.
Dispatch is the real server, on that broker, with the person `smoke`.
Each run boots the whole daemon on a database, a state directory and a Dispatch project of its own.
Its `review_round_cap` is the loader's own default, 3, which `testConfig` (`internal/daemon/daemon_test.go`) gives every daemon it builds, so the state a pane's `legion` tool reads is one the daemon API contract describes.
The daemon's own notices go to the package's `noticeListener`, so a session hears the daemon only as a task on its worker stream, and what it hears over Envoy is another session's message.
The runtime starts only the claims a run seeds, so a phase the daemon starts after a step's act, such as the implementer a stale reviewer's move back starts, runs no session.

Each run seeds its trees where production's trees stand mid-run, through the daemon's own start path, as part one does.
The issues, their pull requests, gates, slots and lifecycles are written through the store, each issue with the Dispatch status of the phase it stands in (`workflow.PhaseStatus`, so `needs_review` in `reviewing`), which the boot's status repair then has no cause to rewrite.
Each role the run seeds is then started by the function part one's seed starts its claims with (`startRoles`):
a root's architect as admission's promotion starts it (`workflow.Engine.StartArchitect`), a child's own architect as the child's first phase start starts it for every child the daemon starts (`Engine.StartFirstPhase`, which queues the plain start `childArchitectStart` builds), and a member's phase worker as the promotion of a mid-phase member starts it (`Engine.StartPromotedWorker`).
Each start of a root's architect or of a worker raises its role's entry on the role's phases row; the plain start of a child's own architect raises none and carries no task.
A worker's raise also writes its issue's holder row of the told record (`design_news_told`), from the gate the seed wrote.
Each claim is a launch the daemon before the boot began and never recorded, which the boot relaunches.
That daemon's outbox ran each start, and every other row a child's first phase start queued (the row that creates its branch, the notices of its move into `planning`), so the seed takes those rows off the queue, names them in a note, and writes the claim as the start leaves it, given the start's entry.
A holder whose step needs a task of its own holds that task at that entry, in place of the start's own resume task:
the `a4` and `off` holders an order to wait.
Each `answers` reviewer holds the start's own task instead, as the start path stores it, the phase's resume task ending with its review round's two sentences, with a note of the step's before those two sentences: that the proof runs no GitHub, what its pull request changes (the reader fetches one page on each call), that its review read that change against version 1 of the spec, and an order to wait.
The note names no section of the spec the review rests on, so whether a new version makes the review stale is the reviewer's own judgment of the change against it.
A root architect took its start's task before the boot and holds none, so its first prompt is the operator's task, except `a4`'s, which holds an order to wait and the word that the operator reviews its child's versions in its place, and `answers`', whose first prompt is the daemon's news summary of version 2; a child's own architect was given none, and its first prompt is the operator's task.
A root's architect row of the told record comes from its tree's first opening, which the seed does not run.
So the seed writes that row by hand and checks it against the row that opening writes, read in a savepoint that is rolled back.
Before the boot, the seed checks each claim by part one's rule: it stands at an entry of 1 or more of its role's phases row, given that entry, and it holds its task at that entry.
A child's own architect is held to its plain start's rule instead: no entry on its phases row, given none, holding no task.
A seed that differs, in a claim or in the architect's row, stops the run as `HARNESS` before any pane starts, and the test log names the claim or the row, the field and both values.

There are two arms.
The head arm launches each pane on the role prompts the daemon snapshots below its state directory at boot (`prompts.New`).
The base arm writes the base's prompt files (`git archive <base> packages/daemon/internal/prompts/{roles,go}`, extracted into a scratch directory removed on exit) over that snapshot before the first pane starts:
a pane reads its role prompt from those files at launch, so the arm needs no second daemon.
The addressing the daemon appends after them, and the skills the plugins carry, are this checkout's in both arms.
Each run reads its panes' prompts back from the files their own command lines name, and stops the proof when a pane runs the other arm's.

Each step runs three times in the head arm and then three times in the base arm, each run on trees of its own and bounded at eight minutes, but for `a4` and `answers`, which a run that picks no arm makes in the head arm alone.
Their base arms are retired: each passed 10 of its 10 runs at the merge base, main 578c6abb, and its head arm 3 of 3, so no control can separate the arms there.
Each has a reason of its own.
`a4` drives R4 through the child's own architect, which main's #4203 gives every started child, and the base commit's own prompts tell that architect to tell its workers of a version once its parent approves it, which is R4 (measured at 26392323: dispatch://INFRA-175/artifact/a4-base10-2639232-txt and dispatch://INFRA-175/artifact/a4-head3-2639232-txt).
The rule `answers` tests, that a holder whose work a new version makes stale moves back with a reason naming the version and the change and one whose work it leaves current writes a comment naming the version and why, is written in the daemon's own news task (`holderRule`, `internal/workflow/design_news.go`), and both arms run the head's daemon, so the base's role prompts need not carry it (measured at e5081eb2: dispatch://INFRA-175/artifact/answers-base10-e5081eb-txt and dispatch://INFRA-175/artifact/answers-head3-e5081eb-txt).
The last line says so in each one's place, `a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203)` and `answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms)`, from the script's one list of those measurements, `head_only`.
The steps, the arms each runs in and the count of runs are the driver's step table's alone (`sessionsSteps` and `pickSessions`, in the untagged `internal/daemon/approved_version_news_transcript_test.go`).
The driver prints them as its plan before its first run, and under `-part-two-plan` prints the plan and makes no run, which the script's `plan` check reads before part one: the script keeps no copy of the table.
A measurement is the one fact the driver does not know, so the `plan` check fails the run, naming the step, where the table and `head_only` disagree.
`off` is the one step whose control can bite at its base, where its base arm passed 0 of 3 runs.
The command below that measures a base arm ten times repeats either measurement.
A run prints `== <step> <arm> <n>`, its evidence, read from the sessions' own transcripts (each tool call and its arguments, and each Envoy message and task a session was given), and `run <step> <arm> <n>: <outcome> … in <s>s, <n> model calls`.
The outcome is `PASS` or `FAIL` for a run that reached the step's assertion, and the script counts these for the arm.
It is `SETUP` for a run that stopped before its assertion: a holder that did not end its start turn in the run's bound, a reviewer the daemon never gave its news, an architect that did not write the version the operator's task asks for, or, in `a4`, a child's architect that did not tell its parent of that version, so that no parent reviewed it.
The assertion of the a4 and `off` steps is the telling of that version, which the head's prompt puts to a child's architect only once its parent's review approved it, so a run in which it was never written, or never reviewed, never tried the telling, in either arm.
It is `HARNESS` for a run the harness failed, before or after the step's own outcome, which ends the proof in either arm.
The driver prints a run's line after it ends the run's sessions, keeps their transcripts and stops the run's daemon, so a fault in any of these steps makes the run `HARNESS` too.
A run is `HARNESS` too when a session's transcript holds a tool result in which the plugin refused a daemon answer (`<method> <route> answered <status> with a body the daemon API contract does not describe: …`).
That session's `legion` tool could not read the daemon, so the run says nothing about the prompts, and its line names the session.
The script does not count a `SETUP` or `HARNESS` run, so such a run never makes the control bite.
A head run must reach its assertion and pass: one that stopped before it fails the proof, and the `part-two` check names its line.
The driver ends its sessions at the run's outcome, copies each transcript to `transcripts/<step>-<arm>-<n>/`, and stops at the first head run that does not pass, since the proof then fails whatever the rest show.

| step | driven by | passes when |
| :--- | :--- | :--- |
| `a4-the-architect-tells-the-child-reviewer` | under `root-issues`, a root waiting in `admitted` with its root architect live, its gate open at version 1, and its child in `reviewing` under a live reviewer and a live architect of its own, with a Verification document of one check; the operator's task (`POST /legion/v1/operator/claims/{token}/deliver`) asks the child's architect to write version 2 of that Verification document with `dispatch doc-edit`, and says where each issue of the tree stands; both arms' prompts tell it to tell its parent, the root's architect, of the version, and once it has, the proof reviews the version in the parent's place: a `dispatch comment` on the child as the parent's own session, `Spec review of <child> v1 by <root>: approved` and `Verification document v2` with a reason, and an Envoy message from that session to the child's architect's role topic, `<root> review of <child>: approved, spec v1 and Verification document v2`, naming the comment; the root architect's start task says the operator reviews the child's versions in its place, so the version gets one review | Dispatch holds that version 2, and the child's architect's transcript holds its `envoy_publish` to its parent's role topic naming version 2 of the Verification document, or the run is `SETUP`; then the reviewer's transcript holds an Envoy message naming version 2 and the change (the check `c-reader-pages`, or its new words); the child's architect's transcript holds its own `envoy_publish` to the reviewer's role topic naming the same; the child holds no approval request |
| `off-the-architect-tells-the-holders` | under `gates.design: off`, a root in `retro` and its child in `reviewing`, each under a live holder, the child with a live architect of its own (a root in `implementing` with an open child would wait in `awaiting_children`); the task asks the root's architect to write version 2 of the root's spec, changing its `## Design` | Dispatch holds that version 2; each holder's transcript holds an Envoy message naming version 2 and the change (its new words, `two pages`, or the heading as the news names it, `"Design"`, or as the spec writes it, `## Design`; the bare word "design" is not enough); the root architect's transcript holds its own `envoy_publish` to that holder's role topic naming the same |
| `answers-a-stale-reviewer-moves-back-a-current-one-comments` | under `root-issues`, two roots in `reviewing`, each gate open at version 1, each with its own architect, started as admission's promotion starts every root's, and a live reviewer, whose start task is the start path's own with the note above; once all four have ended their start turns, a version 2 of each spec, written as its root architect's own session, one changing `## Design` and one changing `## Later work` alone, which `smoke` approves, and the daemon sends each reviewer its news and each architect its summary; in the head arm alone, its base arm retired (above) | the first reviewer's `request_backward_move` names version 2 and moves its issue back; the second reviewer writes a comment of its own on its issue naming version 2 (one its architect writes does not count), stays in `reviewing` and makes no move |

`internal/daemon/approved_version_news_transcript_test.go`, untagged, runs the driver's reads of a transcript over fixture transcripts on every `go test`, its read-back of the parent's review over fixture comments, the rules that pick the word a run's line prints, and the steps, arms and plan each pick makes, so a change that breaks any of them fails CI, not the next live run.
An `envoy_publish` counts when it is the tool's own call, a write to its `xd://` device, or eval code that calls it, to the holder's role topic, naming version 2 and the change.
A publish to another topic, an `envoy_send`, a `dispatch comment`, and a message without the version or the change do not count.
The parent's review `a4` posts reads back as an approval only when a comment on the child holds the line `Spec review of <child> v<n> by <parent>: approved` and a line opening `Verification document v2`; a review that requests changes, one of another version, one by another issue's architect or of another child, and a sentence quoting the form do not, and a review the proof posts that does not read back fails the run's harness.

Three variables narrow part two to the runs one measurement needs, and the script passes them to its driver, which reads them (`pickSessions`) and prints the plan they make: `APPROVED_VERSION_NEWS_STEP` names one step by its word (`a4`, `off` or `answers`), `APPROVED_VERSION_NEWS_ARM` the one arm (`head` or `base`) every step it keeps runs in, a retired base arm among them, and `APPROVED_VERSION_NEWS_RUNS` how many runs each arm makes of each step.
Each left unset keeps every step, each step's own arms (the head arm alone for `a4` and `answers`, both for `off`), or three runs.
A value the driver refuses is refused with exit 2 in the `plan` check, in the driver's words.
The last line then names only the steps and arms the pick keeps, each counted against its count of runs, and a step whose base arm it leaves out is `no control`.
A run with any of the three set is a measurement, a partial run: its last line reads `MEASURED` in place of `PASS`, so it is never recorded as `c-live` passing, whatever variables a shell kept from an earlier measurement.
Its part of the line opens with the pick, then names each step and arm of a full run's plan that the pick leaves out, and its count of runs of each arm where it is not a full run's three.
A head run the pick makes that does not reach its assertion and pass still makes the line `FAIL`.
A measurement that reaches its end exits 0, as a control that bites does.
The run is made to read the counts on its line, such as how often a base arm passes; a base arm that fails at its assertion is one of those counts, not a failure of the run, and no exit status could carry the count.
So one command measures the `a4` base arm ten times, as the measurement that retired it did, and `APPROVED_VERSION_NEWS_STEP=answers` measures `answers`':

```sh
APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
  LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> LEGION_TEST_PG_DSN=<dsn> \
  bash scripts/e2e/approved-version-news.sh
# → "approved version news e2e: MEASURED in <n>s (assertions: 53/53; part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10, leaving out a4 head, off head, off base, answers head, with 10 runs of each arm in place of 3: a4 base <p>/<n> (…); model calls: <n>, evidence: <dir>)", exit 0
```

The news task of the answers step carries its own closing rule (`holderRule`, `internal/workflow/design_news.go`).
That rule tells the worker to move back when its work is stale and to comment when it is current.
So the base arm passes that step as often as the head, which is why its control is retired.

`APPROVED_VERSION_NEWS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the script's transcript and, in a `part-one.*` and a `part-two.*` directory of their own, the lib's transcript, the `nats-server`'s log, the daemon's own (`daemon.log`), Dispatch's (`dispatch.log`) and the driver's output (`proof.log`), and for part two `natsd.log`, `listener.log`, each pane's own output (`panes/`) and each run's session transcripts (`transcripts/`).

## step-records.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/step-records.sh     # → "step records e2e: PASS in <n>s", exit 0
```

The live proof that each phase of an issue leaves a step record on its Dispatch issue and that a person reads the records back with `dispatch steps`, run before the change merges.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`handoff-records.sh`](#handoff-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
A run takes two to five minutes: most of it builds Dispatch and the driver, and up to a minute and a half waits for the daemon's outbox after the outage.
The four checks are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestStepRecordsLive` (`internal/daemon/step_records_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Nothing of the record path is stood in for.
The driver starts Dispatch as `handoff-records.sh`'s driver does (`startHandoffDispatch`), on a database of its own with NATS off, creates a project of the run's own (`SR<6 hex>`), sets `acme/widgets` as its default repository, and creates one issue, in progress with the `legion` label.
It seeds that issue in the daemon's store at `admitted` with its design gate approved and an open pull request at a clean head, and boots the whole daemon through `run`, the function `legion start` calls, with `dispatch_url` at that server, so each step record goes through the daemon's outbox and its Dispatch client to the real `PUT /api/v1/issues/{key}/steps/{id}`.
The issue walks as the package's whole-daemon tests walk it (`stepRecordsRig`, `internal/daemon/step_records_rig_test.go`):
each role over the daemon's worker stream and its own routes, each answer a `message_end` frame naming the model `stand-in/model`, each handoff record written to Dispatch under the role's own session;
a person's review and GitHub's merge as envelopes on the broker; and the architect's sign-off through `POST /legion/v1/signoff`.
The reader is the real `dispatch` CLI (`bun packages/envoy-client/bin/dispatch.ts steps --issue <KEY>`), run as a person's own shell runs it by hand (`DISPATCH_HOST=omp`, a session of its own, `DISPATCH_URL`) with the personal token Dispatch minted for the person who set the project up (`POST /api/v1/me/agent-tokens`), and with a home, configuration file (absent) and session state of the run's own.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `walk-to-the-second-review-with-dispatch-up` | planning, implementing and testing, each completing with its handoff record; a person's review requesting changes on the pull request's head; implementing and testing again | the issue in `implementing` after the review, then in `reviewing` again; each of those completions reads its handoff record from Dispatch, which is why Dispatch is up for them (with it stopped, the completion is refused `502 DISPATCH_READ_FAILED`) |
| `a-phase-moves-while-dispatch-is-down` | the Dispatch process stopped (SIGINT); the second review approving; the architect's sign-off; the retro's completion; GitHub's merge; Dispatch started again on the same database and port | the issue at `done`; control: `dispatch steps` exits non-zero with `Dispatch at <url> is unreachable`, and the daemon's outbox holds the issue's `step_record` rows unfinished; then, within the outbox's longest backoff and one lease (94 s), `dispatch steps` prints the review's second run, the acceptance, the retro and the merge, each ended `passed` |
| `walk-to-done-with-one-failed-review` | `dispatch steps --issue <KEY>` as the person | the header `<KEY>: 10 steps in 1 tasks`, the line of the plan's one task (`task default needs []: 1 planner passed, …`), which the parse passes over as no run, and exactly ten lines of runs: step 1; steps 2 and 3 attempts 1 and 2; step 4 attempt 1 `failed` and attempt 2 `passed`; step 5; the retro; the merge; each of task `default` with its role and type, an agent, a start, an end and its result, and each of kind `step` with the model `stand-in/model`; control: the failed review's record deleted from Dispatch's database (its `workflow_nodes` row and every `workflow_tuples` row naming it), the same parse of the same command reports `4 step reviewer review attempt 1 … failed` missing |
| `a-write-that-names-another-session-is-refused` | a step write to a new id with the agent's bearer and the actor `ses_step_agent`; then the same body with the daemon's own credential (the token its `dispatch_token_file` holds) and the actor `legion-daemon:<PROJECT>` | `403 STEP_WRITER` and no record of that id; control: `200` and the record read back; what the check holds, and no more: a write that names another session is refused, while a credential that proves no session can still name the daemon's session, as it can for the daemon's status writes |

Each read of the runs also wants each step and the retro to print `set stand-in/model answered stand-in/model=1(100%)`: each agent answers once a run.
The merge prints `set - answered unknown`, since its agent never registers and no read of its calls is answered.

What the proof stands in for lies outside the records:
the broker is a native `nats-server`; GitHub's REST API is the driver's stand-in for the one pull request;
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace, and played by the driver over its pane's connection.
`STEP_RECORDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## step-records-read.sh

```sh
scripts/e2e/step-records-read.sh <ISSUE>     # → "PASS: <ISSUE>: <n> records; …", exit 0
```

The check after the merge: once the release that records each step reaches a deployment, one real issue runs to done there, and this script reads that issue's step records and judges them by its plan.
It runs `dispatch steps --issue <ISSUE>` once and prints what the command printed, then `dispatch plans --project <PROJECT>` once (`<PROJECT>` is the key's part before its number) and prints the line of `<ISSUE>` alone, then one verdict.
In the steps answer it reads the header, then, where the records of the issue's newest run name an experiment, the line `Experiment <experiment>: variant <variant>.` right after it, and then one run per line; that line anywhere else is no run.
The steps it wants come from the plan of the issue's newest run, as Dispatch holds it, not from the records, so a record lost for the last step fails as one lost for any other.
A record of a step counts whatever task it names: a run whose task was stopped and replaced keeps records of its own.
It runs where the operator runs `dispatch` by hand, with the operator's own credential: the `dispatch` command on PATH, the session the operator's shell names (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`) and the deployed Dispatch and token the operator's `envoy.json`, or `DISPATCH_URL` and `DISPATCH_TOKEN`, name.
It sets none of those, reads no credential of its own, writes nothing and starts nothing.
It reads an issue that is done, so every step of it has ended.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: <ISSUE>: <n> records; steps 1 to <m> of its plan (<steps>), …` | the read lists a record of each step of the plan, 1 to its last, in the role the plan names for it (the step's role, before any `:key`), and of the retro and of the merge; every record has ended; every record of kind `step` or `retro` names an agent; every record of kind `step` names the model that answered; a merge record with no agent passes with the line `the merge has no agent: no merger ran it: <line>`, since GitHub merged the pull request before a merger started and the record says so |
| 1 | one `FAIL: …` line per fault | the read lists records and one does not hold: a place with no record (`no record of step 5 (acceptance:owner)`, `no record of the merge`), a step whose records name another role than the plan's (`…: its records name tester`), a record that never ended, a step or retro with no agent, a step with no model; each line names the record as the command printed it |
| 2 | `UNKNOWN: <reason>` | nothing to judge: the read lists no record of the issue (`dispatch steps lists no record of <ISSUE>`), a command failed (its exit and what it printed), no `dispatch` is on PATH, an answer is no read of the issue or of its project (no header, a line that is neither a run nor the line of a task of the plan, `task <task> needs …`, which the read passes over, the `Experiment …` line anywhere but right after the header, or a header whose count differs from the lines of runs below it), or the plan read gives no plan to judge by: it lists no line of the issue, which is then not done, Dispatch holds no plan of it, or the plan has more than one task, of which `dispatch plans` names the first's steps alone; a usage error is exit 2 too, with the usage on stderr |

`scripts/e2e/lib/step-records-read.test.ts` (`bun test scripts/e2e/lib`, in CI's `test` job) runs it against a `dispatch` stand-in on PATH that prints a recorded answer of each command, the plan's as `dispatch plans` itself renders it: a whole answer passes with or without the `Experiment …` line right after the header, the merge record missing fails, the record of the plan's last step lost fails, an empty read is `UNKNOWN`, and each fault above has its row.

## plan-ratings.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/plan-ratings.sh     # → "plan ratings e2e: PASS in <n>s", exit 0
```

The live proof that each retro of an issue rates the plan the issue ran and that a person lists the finished issues of a project with `dispatch plans`, each with its plan, its ratings with their reasons, its time and its count of failed steps, run before the change merges.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`step-records.sh`](#step-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
A run takes about a minute with a warm Go build cache (53 s measured on a loaded host, 17 s of it building the driver and 33 s the proof, which builds Dispatch first) and up to five minutes cold, most of it building Dispatch and the driver.
The four checks are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI and the read script out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestPlanRatingsLive` (`internal/daemon/plan_ratings_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Nothing of the record path is stood in for.
The driver is [`step-records.sh`](#step-recordssh)'s, over four issues of one project of the run's own (`SR<6 hex>`) instead of one, each seeded and booted as that driver seeds and boots its issue, so each plan and each rating goes through the daemon's outbox and its Dispatch client to the real `PUT /api/v1/issues/{key}/plans/{id}` and `PUT /api/v1/issues/{key}/steps/{id}/rating`.
The first three issues walk side by side, one step of each in turn, as the package's whole-daemon test of the read by project walks them (`walkThreeRated`, `internal/daemon/plan_ratings_test.go`).
The reader is the real `dispatch` CLI (`bun packages/envoy-client/bin/dispatch.ts plans --project <PROJECT>`), run as `step-records.sh`'s driver runs it, as the person who set the project up, with their personal token.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `three-finished-issues-each-rated` | three issues walked planning to done, the first with a person's review requesting changes once; their retros' completions rating the plan 3, 4 and 5, each with a reason; the merges of the second, the third and the first, in that order, each once the close before it has reached Dispatch, so the newest close first is neither the keys' order nor its reverse; `dispatch plans --project <PROJECT>` as the person, once the read by project holds all of it; then [`plan-ratings-read.sh`](#plan-ratings-readsh) on the first issue and on the fourth, in the person's shell with a `dispatch` on PATH that runs the same CLI | the header `<PROJECT>: 3 finished issues` and three lines, the first, the third and the second issue in that order (newest close first), each with `plan default (1 tasks: planner implementer tester reviewer acceptance:owner)`, its one rating `<n>/5 "<reason>"`, its time from the earliest start to the latest end of its step records, and `failed steps` 1, 0 and 0; the read script exits 0 on the first issue with a `PASS` line that names its rating and reason, and 1 on the fourth, which is not finished (`no line of <ISSUE>`); control: the failed review's record deleted from Dispatch's database (its `workflow_nodes` row and every `workflow_tuples` row naming it), the same parse reports the first issue's `failed steps 0` where 1 is wanted |
| `a-retro-with-no-rating-is-refused` | the fourth issue walked to its retro; the retro's completion with no rating, from the implementer's claim at the plugin contract that added the rating (`api.PlanRatingContract`) or later; then the same completion with `planRating` 4 and a reason | `400 PLAN_RATING_REQUIRED` and the issue still in `retro`; control: `200` and the issue in `merging`, so the refusal is the rating's and no refusal of every retro; the fourth issue goes no further, so the read by project lists the three alone |

Each issue's line also ends in `on set model <n> off 0 unknown 1`: `<n>` counts its records that name an agent, less the merge.
The merge counts as unknown, since its agent never registers and no read of its calls is answered.
The times print as `0h0m`: the walks take seconds, and `dispatch plans` prints whole minutes.
A plugin of the release before that contract is no step here: the package's whole-daemon test `TestAnOldPluginsRetroCompletesWithNoRatingAcrossTheDeploy` (`internal/daemon/plan_ratings_test.go`) holds that its retro, in its turn when the daemon is upgraded, completes with no rating and that the daemon writes none.
What the proof stands in for is what [`step-records.sh`](#step-recordssh) stands in for.
`PLAN_RATINGS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

### What each check catches

Each check ends the run non-zero on the first fault below that it meets.
The four of the library name themselves in their `FAIL` line; a step of the proof that fails is the last `== <name>` before the test's own failure, which `FAIL proof` follows.

- `prerequisites`: no `LEGION_TEST_PG_DSN`, no `go`, `awk` or `python3` on PATH, a DSN whose host is not loopback (exit 2), or no `nats-server` named or installable; before it the script refuses a host with no `bun` or no `node_modules`.

- `broker`: a `nats-server` that does not come up with JetStream on 127.0.0.1.

- `driver`: a test binary of `TestPlanRatingsLive` that does not build with `-tags e2e`.

- `three-finished-issues-each-rated`: a plan or a rating that never reaches Dispatch, a rating without its reason, the finished issues in any order but newest close first, a time or a count of failed steps the records do not give, a fourth issue the read lists although it is not finished, or a read script that does not pass on the first issue and fail on the fourth;
  its control fails when the count of failed steps does not follow the records, since the parse must fail once the failed review's record is gone.
  It also catches counts against the set model that the issue's records do not give.

- `a-retro-with-no-rating-is-refused`: the daemon taking a retro's completion with no rating from a claim at the contract that added the rating, the issue leaving `retro` on that completion, or the same completion with a rating refused.

### A control to run by hand

This change of the daemon makes the second step fail while the first passes, which shows the proof can see the fault it is for.
In `packages/daemon/internal/workflow/plan.go`, in `planRatingRefusal`, delete the `case endsRetro && fact.PlanRating == nil && fact.MustRate:` case and its return, so the workflow takes a completion that ends the retro and carries no rating from any plugin, as it does from one of the release before.
Run on 2026-11-19 on a loaded host, it failed after 46 s with these lines, the project's key, the times and the line of the driver's call aside:

```sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/plan-ratings.sh
# → ok three-finished-issues-each-rated (<n>s)
#   == a-retro-with-no-rating-is-refused
#      planning, implementing, testing, an approving review and the architect's sign-off walked SR<6 hex>-4 to its retro
#       plan_ratings_live_test.go:<line of l.unratedRetroRefused(c)>: the retro's completion of SR<6 hex>-4 with no rating from the implementer at plugin contract 168 = 200 {}
#           , want 400 PLAN_RATING_REQUIRED
#   --- FAIL: TestPlanRatingsLive (<n>s)
#   FAIL proof: the proof's driver failed; see <evidence>/proof.log and <evidence>/daemon.log
#   plan ratings e2e: FAIL at proof after <n>s (evidence: <evidence>)
#   exit 1
```

Put the case back before anything else runs from that checkout.

## plan-ratings-read.sh

```sh
scripts/e2e/plan-ratings-read.sh <PROJECT> <ISSUE>     # → "PASS: <ISSUE>: plan …, ratings …, time …, failed steps <n>[, variant <experiment>/<variant>]", exit 0
```

The check after the merge: once the release that rates each plan reaches a deployment, one real issue of the project runs to done there, and this script reads it among the project's finished issues.
It runs `dispatch plans --project <PROJECT>` once and prints what the command printed, then one verdict on the line of `<ISSUE>`, an issue of `<PROJECT>`.
It reads each line after the header as one finished issue, which holds `on set model <-|n> off <-|n> unknown <-|n>` after `failed steps <n>`.
The line ends there where the records of the issue's newest run name no experiment, and with `variant <experiment>/<variant>` where they name one.
It runs where the operator runs `dispatch` by hand, with the operator's own credential: the `dispatch` command on PATH, the session the operator's shell names (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`) and the deployed Dispatch and token the operator's `envoy.json`, or `DISPATCH_URL` and `DISPATCH_TOKEN`, name.
It sets none of those, reads no credential of its own, writes nothing and starts nothing.
It reads no file but `lib/dispatch-read.sh` beside it, so a copy of the two runs outside a checkout of this repository too.
It judges no other issue: a finished issue Legion never ran lists `plan none`, `ratings none` and `time -`, and one it ran before the release that rates each plan lists `plan none` and `ratings none`, with the span of the step records the release that records each step wrote of it, or `time -` where there are none, which is true of what Dispatch holds of each.
The issue's own `time -` is no fault either: it is Dispatch knowing no span of the issue's step records (no record has a start, none has an end, or the latest end is before the earliest start), which says nothing of its plan or its ratings, so the verdict prints that time as `unknown` and judges the rest.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: <ISSUE>: plan <plan>, ratings <ratings>, time <time>, failed steps <n>[, variant <experiment>/<variant>]` | the read lists the issue with a plan and at least one rating, each rating with a reason; the line names each rating with its reason as the command printed them, the time as printed, or `unknown` for `-`, and the variant where the issue's line ends with one |
| 1 | one `FAIL: …` line per fault | the read lists finished issues and the issue's line does not hold: no plan, no rating, a rating with an empty reason, each such line naming the issue's line as the command printed it; or the read lists no line of the issue (`the read lists <n> finished issues of <PROJECT> and no line of <ISSUE>`), or lists it twice (`the read lists <ISSUE> <n> times`) |
| 2 | `UNKNOWN: <reason>` | nothing to judge: the read lists no finished issue of the project (`dispatch plans lists no finished issue of <PROJECT>`), the command failed (its exit and what it printed), no `dispatch` is on PATH, or the answer is no read of the project (no header, a line that is no finished issue, a rating that is not `<n>/<top> "<reason>"`, a header whose count differs from the lines below it); a usage error is exit 2 too, with the usage on stderr: a project key and the key of an issue of that project |

`scripts/e2e/lib/plan-ratings-read.test.ts` (`bun test scripts/e2e/lib`, in CI's `test` job) runs it against a `dispatch` stand-in on PATH that prints an answer the real command rendered: envoy-client's `dispatch plans` code prints typed finished issues, so a line it prints that this script cannot read fails the test.
Among its cases: a whole answer passes, an issue rated twice passes, an issue its owner planned passes, an issue of an experiment's group passes naming its variant, an empty read is `UNKNOWN`, and each fault above has its row.
[`plan-ratings.sh`](#plan-ratingssh)'s first step runs it against the Dispatch this checkout builds, with a `dispatch` on PATH that runs the same CLI, so it also reads finished issues a real Dispatch served rather than ones the test typed.

## step-models-check.sh

```sh
scripts/e2e/step-models-check.sh --issue <KEY> [--issue <KEY> …] --daemon-log <file> --agents <file> [--lower-one]     # → "c-real: PASS", exit 0
```

The check `c-real` after the release, and a second comparison beside it, `live-at-both-reads`.
It runs `dispatch steps --issue <KEY>` once for each `--issue`, in the order given, and prints what each run printed.
Then `bun` runs `lib/step-models-check.ts`, which joins each record to the daemon's log lines of its reads and judges it.
It runs where the operator runs `dispatch` by hand, with the operator's own credential, as [`step-records-read.sh`](#step-records-readsh) does.
It also needs `bun` on PATH, the daemon's JSON log and each agent's transcript.
It sets no credential, reads no credential of its own, and writes only a scratch directory that it removes.

Each item below names an input, then what it means.

- `--daemon-log` names the daemon's JSON log.
  It reads each line whose `msg` is `workflow: a step used a read of its agent's calls`.
  The daemon writes one such line for each read that a step's start or end used.

- `--agents` names a JSON file that gives each claim its `harness` (`omp` or `claude`), its `transcript` and its `setModel`.
  A relative `transcript` path is read from the directory of the agents file.
  `setModel` is the model that the deployment's settings give the claim's role.
  Read it from those settings, never from a record, and keep a copy of the settings as evidence.
  Each record that names a model needs its agent in the file.
  A record names a model where its set model, an answering model or its last model is not `-`.

- `--lower-one` lowers the first count of each taken step of both comparisons by 1, and keeps its set model.
  It is the negative control of `c-real`: each verdict whose comparison took a step must then be `FAIL`, and a `c-real` of `FAIL` exits 1.
  A comparison that took no step still prints `UNKNOWN`.

Each item below names what it reads, then how.

- Where the issue's newest run is in an experiment, `dispatch steps` prints `Experiment <experiment>: variant <variant>.` right after its header.
  That line is read at line 2 alone, as [`step-records-read.sh`](#step-records-readsh) reads it.
  Anywhere else it is no run, and the verdict is `UNKNOWN`.

- A record's read lines are those of its issue, task, place (the line's step), kind and start.
  Two starts are one where they differ by less than 1 µs, since `dispatch steps` prints six fraction digits at most.

- In an Oh My Pi session file, a response is each `message` entry of the role `assistant`.
  It is named `<provider>/<model>`, at the entry's `timestamp`, and it counts unless its stop reason is `error`.
  A `model_usage` entry is an upkeep call, and no response.

- In a Claude Code transcript, a response is each assistant line, taken once by its `message.id`.
  It is named `anthropic/<model>`, at the time of its last line, and it counts unless its model is `<synthetic>`.
  A line whose `parent_tool_use_id` is a string, or whose `isSidechain` is true, is a subagent's, and no part of the agent's own conversation.

- A transcript holds the model of each response, counted or not.
  It also holds the model of each `model_change` entry (Oh My Pi) and `system` `init` line (Claude Code).
  A Claude Code transcript also holds the `requestedModel` of each assistant line of the agent's own conversation: the model Claude Code asked for.

- A response holds a completion call where it calls the `legion` tool with the op `handoff_complete` or `sign_off`.
  The daemon's end line says `endedBy` `agent` only for the facts these two ops make.
  An Oh My Pi session writes the call as a `toolCall` block named `legion`.
  A Claude Code transcript writes it as a `tool_use` block named `mcp__legion__legion`, on any line of the response.

- The completion's response of a step that its agent ended is found by its call, never by its time.
  It is the last response that holds the call after the start read and up to the end read.
  Where there is none, it is the first response after the end read, where that one holds the call.
  That response must come before the claim's next read.
  The clock of the agent's machine may run ahead of the daemon's clock, and then the completion's response ends after the end read.
  The bound of the claim's next read keeps a later step's call from counting as this step's.

- Each read has two gaps: the seconds since the last response before it, and the seconds to the next response after it.
  Every response counts here, error and synthetic ones too.
  The check looks for that response only on a step with one start read and one end read of one launch, neither final.
  Then both gaps of the end read leave out the completion's response.
  A read is within 2 s of a response where either gap is under 2 s.

Each item below names a comparison, then what it takes and judges.

- `c-real` takes, for each harness of the agents file, the first step that its agent ended, in `--issue` order and then in printed order.
  Its agent ended it where the daemon's end line of the step says `endedBy` `agent`.
  The step needs one start read and one end read of one launch, neither final totals, and neither within 2 s of a response.
  Where a response holds its completion call, the 2 s test of its end read leaves that response out.
  Every other response keeps the test at both reads, and where no response holds the call, the end read leaves out none.
  At the start read every response keeps the test, the completion's too, since that read may not yet count it.
  Its set model must be the agent's `setModel`, and its counts must be known and total at least 1.
  Its counts must equal, model by model, the transcript's counted responses after the start read and up to the end read, with the completion's response.
  That response counts where its time lies after the end read too.
  No record of the issues may name a set, answering or last model that its agent's transcript does not hold.
  A harness with no such step prints `c-real: UNKNOWN: took no step of harness <harness>`, and no other kind of step stands in for it.

- `live-at-both-reads` is no part of `c-real`.
  For each harness, it takes the first step that another fact ended, on the same two reads, and holds it to the same four things.
  Its end read leaves out no response, and its count holds no response after the end read.

- For each step that its agent ended, taken or not, it prints one `GAP:` line.
  That line gives each read's two gaps, or says why the read is missing or final.
  Where the check looked for the completion's response, the line names it and how far before or after the end read it ended.
  Where no response holds the completion call, it says so.
  A harness with no such step prints `GAP: harness <harness>: saw no step that its agent ended`.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: c-real: harness <harness>: <ISSUE> <task> <step> <kind> attempt <a>: <model>=<calls>,…` for each harness, then `c-real: PASS` | each harness took a step that shows the four things, and no record names a model its transcript does not hold |
| 1 | one `FAIL: …` line for each fault, then `c-real: FAIL` | a taken step's set model or counts do not hold, or a record names a model its transcript does not hold |
| 2 | `UNKNOWN: <reason>` or `c-real: UNKNOWN: took no step of harness <harness>`, then `c-real: UNKNOWN` | a harness took no step, or it could read nothing to judge |

It could read nothing to judge where a command failed, a line has other than 16 words, or the log holds no read line.
The same holds where a log line holds the read line's message and is no JSON, or where a record that names a set, answering or last model has an agent that the agents file lacks.
Each `PASS:` or `FAIL:` line of a taken step names its harness, so a pass shows each harness that it covered.
Its last two lines are `c-real: <verdict>` and `live-at-both-reads: <verdict>`, on every exit.
A usage error is exit 2 too, with the usage on stderr.

A run on real harnesses may show that `c-real` cannot be met as written.
One case is a `c-real: UNKNOWN` because no step that its agent ended meets the 2 s rule.
Another is a model sentence that fails on a model that the transcript's form cannot hold.
The person who ran it then stops, and changes nothing in the comparator, the stand-ins or the steps to make it pass.
They report the `GAP:` lines and the transcript entries they read, and only whoever approved the check may change the definition of `c-real` above.
A reviewer's step that a GitHub review ends, and each merge step, never counts as ended by its agent.
So a deployment that runs a harness only on reviewers or mergers prints `UNKNOWN` for that harness.

`scripts/e2e/lib/step-models-check.test.ts` (`bun test scripts/e2e/lib`, in CI's `test` job) runs it against a `dispatch` stand-in on PATH that answers each `--issue` with its own records.
Its inputs are the fixtures of `scripts/e2e/lib/testdata/step-models/`, whose README says which are captured and which are made.
Each fault above has its row, `--lower-one` fails both comparisons, and two issues each answer their own records.
One row renders the made records through the real `dispatch steps` code and holds the text to the fixture.
Three rows read what the whole-chain test captured in CI: a Claude Code session, and both issues' records, read lines and transcripts.
The other rows read made read lines, or none.

## review-range.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/review-range.sh     # → "review range e2e: PASS in <n>s", exit 0
```

The live proof that a later review round is told the commit the review before it read:
the task the daemon prompts the reviewer with in its second round holds ` Last reviewed commit: <sha>.`, the head the reviewer's own deciding review of the first round named in its Legion footer, a review whose footer names the entry of that round, which the daemon keeps on the reviewer's phases row (`phases.reviewed_head`).
It runs where [`handoff-records.sh`](#handoff-recordssh) runs, with the same inputs and refusals:
`go`, `git`, `jj` 0.38 or later, `awk`, `bun` (after `bun install` at the checkout's root) and `python3`, and a loopback `LEGION_TEST_PG_DSN` whose role may create and drop Dispatch's database, on a server that offers `pgvector`.
The broker is the run's own, as for [`child-adoption.sh`](#child-adoptionsh).
A run took 51 s on a shared devbox under load with a warm Go build cache: 3 s for the prerequisites, 0 s for the broker, 20 s building the driver and 28 s for the proof, whose first 4 s build Dispatch.
The four checks are [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s, and the `driver` check builds a test binary of `TestReviewRangeLive` (`internal/daemon/review_range_live_test.go`, `-tags e2e`).

The rig is `handoff-records.sh`'s (`startOnDispatch` and `seedIssues`, in `internal/daemon/handoff_records_live_test.go`):
the real Dispatch server on a database of its own, a project of the run's own (`RR<6 hex>`) with `acme/widgets` as its default repository, the whole daemon booted through `run` with `dispatch_url` at that server, each handoff written with the real `dispatch` CLI as the session its claim registered, and each claim brought to ready over the daemon's worker stream as its pane's shim brings it.
Three issues are seeded in `testing` on open pull requests whose heads are commit ids of 40 lowercase hexadecimal characters, each with its tester's launch for the boot to relaunch.
The reviewer's review is the review App's own, published on the `ENVOY_NOTIFICATIONS` stream as Envoy relays GitHub's webhook before the reviewer completes, as the reviewer posts it, its Legion footer naming the pull request's head, a session and the entry of its round.
The driver reads that entry from the task the daemon delivered the reviewer's shim, as an agent reads its task: the number of its last sentence, ` Review entry: <n>.`, which is the entry the reviewer's phases row stands at.
A footer that names another head, or none, is set aside and decides nothing.
A footer that names a session other than the one the claims record holds for the claim the daemon starts the reviewer under is set aside too, in the first round as in every later one, though the reviewer's phases row names no claim before its first completion.
Only the reviewer's own review decides the round, and only such a review whose footer names the entry the reviewer's phases row stands at makes the daemon keep the head as the commit the reviewer read.
A footer that names no entry, or another entry, still decides the round and keeps no commit; no time is compared.
Each check first holds that the task it reads is the reviewing task of its round:
it says `Phase: reviewing.` and names the tester's handoff of that round by its version, so a check of an absence cannot pass on a task of another round.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `round-1-names-no-commit` | the relaunched tester, prompted to resume its phase, writes its `test` handoff and completes with `pass`; the reviewer the daemon starts registers | the issue in `reviewing`; the reviewer's task names test version 1 and ends with ` Last reviewed commit: none.` and then its entry, the commit's label in it once |
| `round-2-names-the-commit-of-round-1` | the review App's `REQUEST_CHANGES` at the first head, its footer naming the entry the reviewer's task of round 1 ends with; the implementer's push of a second head and GitHub's synchronize; the implementer's `implement` handoff and its completion at that head; the tester's second `test` handoff and its `pass` | `implementing`, with `phases.reviewed_head` of the reviewer at the first head; the pull request at the second head; `testing`; then `reviewing`, with the reviewer's task naming test version 2 and holding ` Last reviewed commit: <first head>.` |
| `control-no-record-no-commit` | the same first round and review on the second issue; `phases.reviewed_head` of its reviewer cleared in the daemon's database; the same second round | the first round's task ends with ` Last reviewed commit: none.` and its entry; the column holds the first head before the clear and reads empty after it; the second round's task names test version 2 and ends with ` Last reviewed commit: none.` and its entry, where the step before it, the same run with the clear left out, names the first head |
| `other-session-records-no-commit` | the same first round on the third issue; the review App's `REQUEST_CHANGES` at the first head, its footer naming a session the reviewer's claim did not register and the entry the reviewer's task named | the first round's task ends with ` Last reviewed commit: none.` and its entry; the issue still in `reviewing`, the review set aside, with `phases.reviewed_head` of the reviewer empty, where `round-2-names-the-commit-of-round-1`, the same first round with the reviewer's own session, moves the issue to `implementing` with the column at the first head |

The proof's own control: with the commit's sentence taken out of `Sentences` in `internal/reviewround/reviewround.go`, `round-1-names-no-commit` fails, its task ending with its entry and naming no ` Last reviewed commit: none.`, since a first round's task carries that sentence too.
With the write of `phases.reviewed_head` taken out of `internal/workflow/review.go` and the step before it left out, `control-no-record-no-commit` fails before its clear, the column reading empty where it should hold the first head.
With `internal/workflow/review.go` judging who decides a round by the session of the claim the reviewer's phases row names, `round-2-names-the-commit-of-round-1` fails first, timing out while it waits for the issue in `implementing`: that row names no claim before the reviewer's first completion, so no session is found, and the reviewer's own `REQUEST_CHANGES` waits and decides nothing (`workflow: a review of the review App waits` in the daemon's log).
It fails the same way with the write of `phases.reviewed_head` reading the row's claim too, since that review never reaches the write.
With `internal/workflow/review.go` comparing the review's submission time with the moment the reviewer's row took its entry (`fact.SubmittedAt.After(reviewer.EntryRaisedAt)`) in place of the two cases that compare the footer's entry with the row's, `round-2-names-the-commit-of-round-1` fails, its task naming test version 2 and no commit:
GitHub's submission time is to the second, so the review the driver publishes in the second its round's entry was raised reads as submitted before that entry (in the measured run, `submitted_at=…12:28:03.000Z`, `entry_raised_at=…12:28:03.467Z` in the daemon's log), and the review decides the round and records no commit.
Five tests of `internal/workflow` fail with it as well: `TestAReviewFromBeforeAReadmissionAppliedAfterThePromotionMovesNoCommit`, `TestAReviewOfTheRoundBeforeAReadmissionMovesNoCommitWhateverTimeGitHubGivesIt`, `TestAReviewWithNoSubmissionTimeMovesTheCommitWhenItNamesItsEntry`, `TestACarriedReviewersReviewMovesTheCommitOnlyWhenItNamesThePromotionsEntry` and `TestOnlyAReviewOfTheEntryThatStandsMovesTheCommit`.
What the proof stands in for:
the broker is a native `nats-server`; GitHub is one REST stand-in (`reviewRangeGitHub`: each repository with default branch `main`, and each issue's branch listing its one open pull request at the head the step last set, which the implementer's completion reads);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs.
The stand-in answers every other route `404`, so the daemon's own read of the pull request, at its start and after each recorded handoff (`readIssuePullRequest` in `internal/daemon/issue_reads.go`), fails and is logged, and the review reaches the daemon only as its webhook.
The read of the pull request's reviews that applies a review whose webhook never arrived (`readReviews` in `internal/daemon/review_reads.go`) hands the workflow the same review, which records the reviewed commit in the same step when it is the reviewer's own review of the entry that stands: its footer names the entry the reviewer's phases row stands at (`review` in `internal/workflow/review.go`); this proof does not drive that read.
`REVIEW_RANGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## envoy-session-delivery.sh

INFRA-594's live proof: every Envoy event reaches a real Oh My Pi session and a real Claude Code session exactly once, also when it was published while the session, its NATS connection, either listener or Dispatch was down, and when it was stored for a session before that session first registered (INFRA-771).
Manual: it needs a model provider and is never wired into CI.

```bash
LEGION_TEST_PG_DSN='postgres://postgres@127.0.0.1:<port>/postgres?sslmode=disable' \
  bash scripts/e2e/envoy-session-delivery.sh     # → "ENVOY SESSION DELIVERY: PASS …", exit 0

# Negative controls: the listener and both plugins of an earlier revision.
… bash scripts/e2e/envoy-session-delivery.sh --build-from c3d09eec --expect-lost agent,issue,role
… bash scripts/e2e/envoy-session-delivery.sh --build-from 926040d9048572765639e56d516226b822288b46 --expect-lost role

# The rollout state production meets first: this checkout's hub with the plugins of the release
# before it.
… bash scripts/e2e/envoy-session-delivery.sh --plugins-from origin/main

# The upgrade: the sessions start on the plugins of <rev> and are resumed on this checkout's, so
# one session's own life crosses the release — the move every Legion worker makes when its image
# is re-pinned. Only with disruption a, which is the window it upgrades in.
… bash scripts/e2e/envoy-session-delivery.sh --disruptions a --resume-plugins-from origin/main
```

The sessions' model key is read from a file, `/var/run/model-gateway-key/key` by default, where every role pod mounts the model gateway's key (no process of the pod carries it in its environment);
`SESSION_DELIVERY_MODEL_KEY_FILE` names another.
The script reads it into a shell variable it never exports and hands it to the two sessions alone, as their `ANTHROPIC_API_KEY`, beside `ANTHROPIC_BASE_URL` when the caller sets it;
it never prints it, and refuses (exit 2) a file it cannot read or one that is empty.
A caller's own `ANTHROPIC_API_KEY` reaches nothing the run starts.

It runs in an issue pod: no Docker, tmux or root.
It needs `go`, `bun`, `jq`, `curl`, `socat` 1.8.0 or later (its `ACCEPT-FD` address), `setsid`, `psql`, `git`, `tar`, `pgrep`, `mkfifo` and `python3` (for [`lib/held-port.py`](#libheld-portpy)), and the checkout's `node_modules` (`bun install`).
Everything is built from the checkout:

- `natsd` (`packages/envoy/internal/testnats/cmd/natsd`) with JetStream on a store directory of the run's own;

- two listeners, machine id `shared`, where both sessions register, and machine id `dispatch`, the one Dispatch sends through;

- Dispatch (`envoy-dispatch`), on a database the run creates in the Postgres `LEGION_TEST_PG_DSN` names and drops on exit.
  The script starts no Postgres; in a pod, start one as `docs/solutions/testing/the-real-dispatch-stack-runs-inside-a-legion-pod-with-no-postgres-no-docker-and-no-root-INFRA-42.md` says (Dispatch needs pgvector);

- an Oh My Pi session, `omp --mode rpc --no-extensions -e <pi-envoy>`, the plugin packed by [`lib/pack-plugin.sh`](#libpack-pluginsh);

- a Claude Code session, `legion claude-bridge -- claude -p --input-format stream-json
  --output-format stream-json --verbose --replay-user-messages --thinking-display summarized …`,
  configured as `packages/daemon/internal/runtime/tmux/claude.go` configures a Legion pane:
  an MCP config that runs claude-envoy's `dist/envoy-channel.js`, both plugin directories, `LEGION_CLAUDE_INBOX` from the bridge.
  The claude-envoy plugin is the run's own copy, built from this checkout into its work directory (`packages/claude-envoy/scripts/build.ts --out`), since a pull request's tree carries no fresh `dist/` or `legion/`.
  Claude Code is `bunx --package @anthropic-ai/claude-code@<version> claude`.

Each session reads an `envoy.json` naming listener `shared` and, as its only NATS server, a `socat` proxy of its own, which the script can cut, with Dispatch off.
Dispatch reaches NATS through a proxy of its own too.
Each session gets one setup prompt, which makes it follow `notifications.dispatch.issue.<KEY>.>` and the run's own team topic `notifications.team.live-delivery-<run>`, and hold a role of its own;
the listener's registry is then read to show them, and `GET /v1/sessions` to show each session's `delivery` reading `consumer` — read again with the table, and a failure either time
— so every count below is a count of what a session's own consumer carried.
Then eight windows run, each with one disruption, and every event of the window is published while the disruption holds:

| window | disruption |
| :--- | :--- |
| a | both sessions SIGKILLed (their whole process groups) and resumed under the same id: `omp --resume <session file>`; the bridge again, with `claude --resume <id>` |
| b | both proxies cut, until natsd's `/connz` shows neither session's agent or relay subscription, then restored |
| c | listener `shared` SIGKILLed and restarted |
| d | listener `dispatch` SIGKILLed and restarted |
| e | Dispatch's own NATS connection cut at its proxy, so its outbox cannot publish what the writes commit; Dispatch's writes made and Dispatch SIGKILLed right after they return; the proxy restored and Dispatch restarted, so events committed before the kill are published after the restart; the run prints the stream's stored time of each comment of the window beside the restart time |
| f | none (the control) |
| g | the Oh My Pi session stopped as a clean shutdown stops it, its stdin closed with no signal, so its plugin deregisters and the listener deletes its session consumer, and then resumed under the same id; the Claude Code session stays up |
| h | the Claude Code session SIGKILLed and replaced by one whose id has never registered, with the window's one envelope published on that id's own agent subject, and stored, before it starts |

Every server takes its port from [`lib/held-port.py`](#libheld-portpy), never a port picked free a moment earlier.
natsd binds the client and monitor ports the kernel chooses (`-p -1 -m -1`), and the script reads both from its log.
Every other server restarts in a window, and a configuration names its port before it first starts:
the sessions' `envoy.json` names listener `shared` and a proxy, and Dispatch's environment names listener `dispatch` and its proxy.
So each serves on a copy of a socket a keeper (`held-port.py keep`, one per server, its socket under `ports/`) holds for the whole run:
each listener through `ENVOY_LISTEN_FD`, Dispatch through `DISPATCH_LISTEN_FD`, and each proxy as `socat ACCEPT-FD:3,fork` (the helper hands the socket over as descriptor 3).
A restart serves the same port, and nothing else can take it while the server is down.
A kept port with no server still listens: the kernel queues a connection and nothing answers it.
A client of a server a window has stopped therefore waits rather than being refused, and the script polls every kept port with a timeout (`curl --max-time`, and for a proxy a read of natsd's `INFO` line within 2 s).
Only a listener of a `--build-from` revision that takes no `ENVOY_LISTEN_FD` (`c3d09eec` and `926040d9` take none) binds a number:
it can bind only the `PORT` it is given, so it gets a port picked free below the kernel's ephemeral range, and its restart binds the same number again.

Windows a to g publish these events.
Each event carries a marker of its own in its text:

| kind | events |
| :--- | :--- |
| agent | `POST /v1/messages/send` to each session; a Dispatch message to each session (an aside from a session actor, on a second issue the sessions do not follow) |
| issue | two Dispatch comments on the followed issue |
| role | `POST /v1/messages/publish` to each session's role; a core NATS publish of an Envoy envelope on `notifications.role.<role>`, which the role lane forwards; each is expected once in every window, since a holder that is not live (window g's cleanly stopped session, whose claim stands) gets a `202` kept copy that its registration hands over when it comes back, and only a `404` publish, which kept nothing, is expected 0 times |
| team | `POST /v1/messages/publish` to the team topic both sessions follow, one event counted in both of them; `notifications.team.>` is a stream subject, so the publish is stored and each session's own consumer holds it until that session is back: in window a, which SIGKILLs both sessions, the row must still read 1 for each |

Window h publishes none of them.
Its one event is a core NATS publish of an Envoy envelope on `notifications.agent.<the new Claude Code session id>`, counted in that session alone.
It is a direct core publish rather than a `POST /v1/messages/send` because the listener refuses a send to a session it does not know, and that nothing knew the session yet is the whole case:
the stream captures `notifications.agent.>`, so the envelope is stored while no session of that id exists, and the listener must give the session's consumer the first sequence the stream holds on its own agent subject when it first registers.
An agent subject is one session's alone, so that start is never older than the session itself.
This is what sjawhar/legion#2720's deleted replay sweep did for a brand-new session.

The listener sends go to listener `dispatch`, and to listener `shared` in window d.
In window d, Dispatch cannot reach its listener:
its lookup of the session (`GET /v1/registry/<id>`) gets no answer within its five-second window on the kept port (a picked port refuses the connection), so it records its two messages as failed attempts with no envelope.
Nothing was published for them, and they are expected 0 times (`/0` in the table).

After each window, the script waits up to `SESSION_DELIVERY_SETTLE_S` for every marker to reach its session, then `SESSION_DELIVERY_HOLD_S` more for a repeat.
At the end it counts each marker in every transcript the session the event was meant for has had.
A session the run replaces writes a new transcript — window h replaces the Claude Code session — so the windows before the replacement are counted in the transcript it had then, and the run is judged as a whole.
Each later transcript's lines are counted on from the one before it, which the session wrote earlier, so the issue-order comparison reads one rising line number per session.
In the Oh My Pi session file it counts `envoy-message` cards and user messages.
In the Claude Code transcript `<CLAUDE_CONFIG_DIR>/projects/*/<id>.jsonl` it counts user messages (no tool results, no meta lines) and the `queued_command` attachments of prompts Claude Code took during a turn.
It does not count the assistant's replies, Claude Code's `queue-operation` and `api-request-blob` lines, or the plugins' own ledger entries.
The script prints one row per event, with its marker and one count per session.
It then reads the followed issue's comments back from the stream and checks that both transcripts show them in the order the stream stored them, their publish order.
Dispatch's outbox decides that order.
When it differs from the order the comments were written in, the run prints a `note:` line and does not judge it:
after a Dispatch process dies holding an outbox claim, the claimed event waits out the outbox's one-minute claim window while later events of the issue are published (`packages/envoy/internal/dispatch/outbox/publisher.go`, `claimWindow`), and window e shows this.
The run exits 0 only when every count is the expected one and the order holds.
For each wrong count, `wrong-counts.txt` lists every transcript line that carries the marker.

`--build-from <rev>` builds the listener, pi-envoy (packed by that revision's own `lib/pack-plugin.sh`), claude-envoy and the `legion` bridge from `<rev>`, extracted with `git archive <rev> | tar -x` into the run's directory, its `bun install`, pack and claude-envoy build run with the `bun` on `PATH` (`c3d09eec` and `926040d9` pin Bun 1.3.14 and both install and pack under 1.4.4).
claude-envoy is that tree's `scripts/build.ts --out` build when its `build.ts` takes `--out`;
a revision whose `build.ts` does not (`c3d09eec` and `926040d9` among them) is from before pull requests stopped committing `dist/`, and its committed `dist/` and `legion/` are used.
natsd and Dispatch stay this checkout's.
The bridge's argv carries `--replay-user-messages` only when that revision's `claudelaunch.go` (or, before it existed, `runtime/tmux/claude.go`) does.
`--expect-lost <kinds>` (`agent`, `issue`, `role`, `team`) turns the run into a negative control:
it exits 0 only when every event of those kinds in window a counted 0 in both sessions.
It prints the rest of the table and does not judge it.
Main before sjawhar/legion#2228 (`c3d09eec`) loses agent, issue and role events under a session restart.
The merge-forward head of #2228 (`926040d9`) recovers agent and issue events through `POST /v1/replay` and still loses role forwards.

`--plugins-from <rev>` builds pi-envoy and claude-envoy from `<rev>`, as `--build-from` builds them, and leaves the listeners, natsd, Dispatch and the bridge this checkout's:
the mixed rollout, a hub already updated serving a session that still runs the plugins of the release before it.
`--build-from` and `--plugins-from` each name the tree the plugins come from, so the run takes one or the other.
The listener this checkout builds refuses a registration it can give no session consumer before it writes anything, by the reason the canonical list holds (`ErrorWireSchema.reason`, `packages/envoy-client/src/transport.ts`), so `--plugins-from` names a tree whose plugins ask for one;
a tree from before they did is run with `--build-from`, which serves it the listener of its own revision.

`--disruptions a,c` runs only the windows named, any subset of `a` to `h`.
A subset that publishes no comment of the followed issue (`h` alone) has no comment order to compare, and the run says so rather than judging it.
It says so only on the evidence of its own `events.jsonl`, read back and holding no issue event: a record the run cannot read is named and fails the run, since it tells nothing about what was published.

| input | default | meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN` | required | a loopback Postgres with pgvector; the run creates and force-drops a database of its own there with `psql`, gives Dispatch the connection string [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `run_database_url` rebuilds for that database, and refuses the DSN in `setup`, before any build or service, when [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses the host or the rebuild |
| `SESSION_DELIVERY_MODEL_KEY_FILE` | `/var/run/model-gateway-key/key` | the file holding the sessions' model key, handed to Oh My Pi and Claude Code alone as their `ANTHROPIC_API_KEY` and never printed; the default is where every role pod mounts its model gateway's key |
| `ANTHROPIC_BASE_URL` | unset | when set, passed to Oh My Pi and Claude Code only, beside the key: a model gateway whose key the key file holds; an issue pod has no Anthropic key of its own; its `ANTHROPIC_BASE_URL` names its model gateway, and `/var/run/model-gateway-key/key` holds that gateway's key |
| `SESSION_DELIVERY_OMP` | `omp` on `PATH`, else `/opt/omp/bin/omp` | the Oh My Pi to run |
| `SESSION_DELIVERY_MODEL` | `claude-haiku-4-5` | both sessions' model (Oh My Pi gets `anthropic/<model>`) |
| `SESSION_DELIVERY_CLAUDE_CODE` | the worker image's pin (`packages/daemon/docker/claude-code/package.json`) | the Claude Code version `bunx` runs |
| `SESSION_DELIVERY_HEARTBEAT_MS` | `10000` | the sessions' `ENVOY_HEARTBEAT_MS` |
| `SESSION_DELIVERY_SETTLE_S`, `SESSION_DELIVERY_HOLD_S` | `60`, `15` | the per-window waits above; window e waits 60 s longer, the outbox's claim window |
| `SESSION_DELIVERY_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `table.txt`, `events.jsonl` (each event's marker, window, kind, the publisher's answer and the expected count), `logs/` (the builds, natsd, both listeners, Dispatch, the proxies and each port's keeper, `keep-<server>.log`), `ports/` (the keepers' port files and sockets) and `sessions/<pi\|cc>/` (each launch's RPC output and stderr, and the transcripts) |

No `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `LEGION_*`, `CLAUDE_*`, `PGHOSTADDR`, `PGSERVICE` or `PGSERVICEFILE` variable of the caller reaches anything the run starts.
`ANTHROPIC_BASE_URL` reaches the sessions alone, and `BUN_INSTALL_CACHE_DIR`, when the caller sets it, reaches `bunx`.
On any exit the run stops everything it started by the pid it was started as (a session or proxy by its process group, and each keeper after the servers) and drops its database.
Exit status: 0 pass, or the negative control holds;
1 a wrong count, an order break or a failed step (`FAIL <step>: …`); 2 refused (an input or tool is missing).
Do not edit the script while a run is going: bash reads it as it runs.

## nats-callout-sessions.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/nats-callout-sessions.sh [--real-hosts] [--binaries <dir>]     # → "nats-callout-sessions: 19 of 19 checks passed (hosts: plugins)", exit 0
```

The live proof of the NATS auth service's `r-kinds` and `r-refusal` with sessions: its verification's check `c-callout-kinds-plugins` in the default mode, and `c-callout-kinds` with `--real-hosts`.
An Oh My Pi session, a Claude Code session and two Codex CLI sessions, each connecting to the hub with its own broker token, are admitted to their own channels and receive a direct message, again after a restart of the listener and again after a restart of the hub's server on the same store;
and a probe run in one session's own environment is refused another session's channel by name.

The stack is `packages/envoy/scripts/dev-stack.sh --callout`: the brokers, the listener, Dispatch and `nats-server` behind the NATS auth service, each the process production runs, built from this checkout.
dev-stack.sh restarts natsd (SIGUSR1) and the listener (SIGUSR2) in place, on the ports they served, and natsd on the same JetStream store and callout keys.
It runs its sessions two ways.

By default they are each plugin's own code under a stand-in host, in processes of their own and with no model:
the Oh My Pi extension under the stand-in host its own suite drives (`packages/pi-envoy/scripts/role-takeover/omp-client.ts`, whose heartbeat the script ticks before each message, as the host's timer would),
Claude Code's channel server under a stand-in `claude` that speaks MCP to it and plays the Legion inbox it writes each delivery to (`role-takeover/claude-client.ts --inbox`),
and the Codex plugin, `@sjawhar/codex-envoy`, built and packed as the release packs it (`scripts/build.ts --codex-out`, `bun pm pack`) and installed where Codex installs it, under a stand-in `codex` (`role-takeover/codex-client.ts`, compiled into a binary named `codex`).
The stand-in starts the plugin's MCP server from the installed manifest with only the manifest's `env_vars` and the variables Codex CLI 0.154.0 hands every MCP server, runs the plugin's hooks as Codex does (`SessionStart` at the first prompt and at `/new`), keeps the transcript the plugin reads, and answers the plugin's `codex queue`.

`--real-hosts`, run by hand on a Legion pod or any box given the pins and the model routes, is the hosts themselves:
the Oh My Pi binary in RPC mode with this checkout's pi-envoy packed as the release packs it, the pinned Claude Code under `legion claude-bridge` (built from this checkout) with this checkout's claude-envoy,
and the pinned Codex CLI in a tmux server of the run's own with this checkout's codex-envoy packed as the release packs it and installed with Codex's own `codex plugin marketplace add` and `codex plugin add` into a fresh Codex home under `${XDG_CACHE_HOME:-$HOME/.cache}` (outside `TMPDIR`, where Codex refuses its helper binaries).
It needs a model route (`LEGION_E2E_MODEL_BASE_URL`, `LEGION_E2E_MODEL_KEY_FILE`, `LEGION_E2E_MODEL_ID`, `LEGION_E2E_CLAUDE_MODEL`), the omp binary (`LEGION_E2E_OMP_PATH`, default the build `.omp-pin` names where mise has it installed, else the `omp` on `PATH`, else the worker image's `/opt/omp/bin/omp`), its `--version` held to `.omp-pin`'s release and a mise install of oh-my-pi to its build, and the Claude Code pin (`LEGION_E2E_CLAUDE_CODE_PIN`, default the worker image's `/opt/legion/claude-code`), installed under `$TMPDIR` with `npm ci` and its `--version` held to the pin, as [`envoy-session-states.sh`](#envoy-session-statessh) takes them.
Codex needs a route of its own, an OpenAI Responses-compatible endpoint, and its pin: `LEGION_E2E_CODEX_BASE_URL` (the endpoint, its `/v1` included), `LEGION_E2E_CODEX_KEY_FILE` (its key, preflighted: `GET /models` must answer the key 200 and list the model, and answer no key otherwise), `LEGION_E2E_CODEX_MODEL`, `LEGION_E2E_CODEX_PATH` (the `codex` binary) and `LEGION_E2E_CODEX_VERSION` (the release the deployment pins, tested with 0.154.0), which `codex --version` must print as `codex-cli <version>`.
A missing input refuses the run, naming it; it needs `tmux` too.
It runs every check but `receives-after-switch`, which drives each host's switch through its stand-in, and adds `transcript-in-evidence` for each Codex session (`17 of 17 checks passed (hosts: real)`).

In both, the Oh My Pi session is told `NATS_AUTH=broker` in its environment and the Claude Code session `"natsAuth": "broker"` in its `envoy.json`, so both ways of naming the credential run.
A Codex session can be told either way, so there are two: `codex-env`, told `NATS_AUTH=broker` in its environment alone, which reaches the plugin's MCP server only because the plugin's manifest names `NATS_AUTH` among its `env_vars`, and `codex-file`, told `"natsAuth": "broker"` in its `envoy.json`.
Each trades the stack's pod identity for a token naming its own session, which the script first registers for that pod, as a deployment's daemon does.

| check | what it holds |
| :--- | :--- |
| `receives (omp)`, `receives (claude)`, `receives (codex-env)`, `receives (codex-file)` | a direct message (`POST /v1/messages/send`) reaches the session: its own consumer (`s-<id>`, `/jsz`) acks the stream sequence it was delivered, which the listener does only on the host's `done` (a Codex session's once `codex queue` stored the message); the hub lists the connection as admitted as `session/<id>` (`/connz?auth=true`), and the host shows the message |
| `receives-after-listener-restart (…)` | the same, after the listener was restarted on its port |
| `receives-after-hub-restart (…)` | the same, after natsd was restarted on its port and store and the listener reconnected to it |
| `receives-after-switch (…)` | the same for the session ids each host switched to: Oh My Pi's `/new` (`omp-client.ts` `switch`), Claude Code's `/clear` (`claude-client.ts` `clear`, the handoff file the channel server adopts) and Codex's `/new` (`codex-client.ts` `new`, whose `SessionStart` hook writes that handoff file), each plugin moving its connection to the new id's token before it subscribes that id's subjects |
| `probe-refused-other-session` | `natsprobe` in the Oh My Pi session's environment is served its own channel and refused the Claude Code session's: `Permissions Violation for Subscription to "notifications.envoy.deliver.<id>"` |
| `probe-refused-other-session (codex-env)`, `(codex-file)` | `natsprobe` in the environment the Codex session's plugin server got (read from its `/proc/<pid>/environ`, so as the manifest's `env_vars` filtered it), presenting the credential the plugin's own settings resolve there ([`codex-probe.ts`](../../packages/pi-envoy/scripts/role-takeover/codex-probe.ts): the broker token, or none), is served its own channel and refused the Oh My Pi session's, and in the Oh My Pi session's environment it is refused the Codex session's |
| `transcript-in-evidence (codex-env)`, `(codex-file)` | `--real-hosts` only, read after the teardown: the `sessions/` the teardown left in the evidence holds the Codex session's own transcript, the file its receives read, whose first line names the session's id; the row copies nothing itself |

A receive that fails says where it stopped: `not admitted` when the hub lists no connection admitted as that session; `not acked` when the host shows the message but its consumer acked nothing new.
Four negative controls, `NATS_CALLOUT_SESSIONS_CONTROL`:
`seedless` starts every session with no credential named, so the auth service admits no connection and every receive FAILs `not admitted`, and each Codex probe row FAILs, its plugin's settings presenting no credential; the Oh My Pi probe row, which trades with the broker variables alone, passes;
`withhold-ack` (default mode) has the Claude Code stand-in take each delivery and never answer it, so the listener acks nothing: the first Claude Code receive FAILs `not acked` (the host shows it, its consumer acked nothing), the later ones FAIL `not acked` or held behind it, and the others, every probe row among them, pass;
`withhold-ack-codex` (default mode) has each Codex stand-in take each message the plugin's `codex queue` hands it and never answer, so that command does not return while the session runs and the listener acks nothing: the first receive of each Codex session FAILs `not acked`, the later ones FAIL `not acked` or held behind it, and the Oh My Pi and Claude Code ones and every probe row pass;
`manifest-drops-nats-auth` installs the Codex plugin with `NATS_AUTH` taken out of its manifest's `env_vars`, so Codex hands `codex-env`'s server no `NATS_AUTH` and it dials with no credential: `codex-env`'s receives FAIL `not admitted`, naming the manifest, its probe row FAILs, presenting none, and the others pass.
Each exits 1.

| input | default | meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN`, else `DATABASE_URL` | none: refused | the Postgres server dev-stack.sh creates its two databases on and drops on exit |
| `NATS_CALLOUT_SESSIONS_CONTROL` | unset | `seedless`, `withhold-ack`, `withhold-ack-codex` or `manifest-drops-nats-auth`, the negative controls |
| `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `dev-stack.log`, `stack-logs/` (every server's log, each restarted one's earlier log beside it), `client-logs/` (each client's stdout and stderr and the channel server's stderr), `answers/` (each send's answer, each acking consumer's state and the probe's output) and, with `--real-hosts`, `sessions/` (each host's transcript and logs) |

By default it needs `go` (unless `--binaries`, passed on to dev-stack.sh, names the stack's binaries), `bun` with this checkout's `node_modules`, `psql`, `curl`, `jq` and `python3`, and no model, container or credential; `--real-hosts` needs `npm` and `tmux` too.
No `AGENT_SECRETS_*`, `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `ANTHROPIC_*`, `CLAUDE_*`, `CODEX_*` or `OPENAI_*` variable of the caller reaches anything the run starts; with `--real-hosts` each model key reaches its hosts' environments alone, never an argv.
Exit status: 0 every check passed; 1 a check failed (`FAIL <check>: …`); 2 refused (an input or tool is missing, a pin does not match, or the stack or a client did not start).

## lib/loopback-dsn.py

Prints what libpq reads from a PostgreSQL DSN, rewrites that DSN to name a run's own database, or refuses the DSN in one line.
Python 3.9 or later, the standard library, and libpq itself, which it loads with `ctypes`.
Eleven call sites read a DSN with it before they start anything, each of which creates, resets or drops something on the server its caller's DSN names.
Six are proofs of their own:
[`verification-results.sh`](#verification-resultssh), [`dispatch-claimant-delivery.sh`](#dispatch-claimant-deliverysh), `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, [`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh).
Each of those six call sites calls it in one line, through [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` or through its `run_database_url`, which begins with the same check.
Five of them source that file through [`lib/rig.sh`](#librigsh), and [`envoy-session-delivery.sh`](#envoy-session-deliverysh) sources it on its own:

```sh
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
```

The seventh is [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), whose `prerequisites` check reads `LEGION_TEST_PG_DSN` for each proof that makes that run, which is every entry script that sources it, with `require_loopback_env`.
The eighth is [`busy-relaunch-delivery.sh`](#busy-relaunch-deliverysh)'s negative control, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds the base commit's tree, through the copy [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) sources.
The ninth is [`approved-version-news.sh`](#approved-version-newssh)'s `arguments` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds or extracts anything, through that same copy.
The tenth is the skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, which reads a batch's `SKILL_SCENARIOS_POSTGRES_URL` with `require_loopback_env` in `services_up`, checks there with `run_database_url_env` that a run's connection string can carry it, and gives each run's Dispatch the string `run_database_url` rebuilds, in `own_dispatch`, through the copy [`lib/rig.sh`](#librigsh) sources.
The eleventh is `hook-prompt-two-builds.sh`'s `prerequisites` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it takes the base commit's tree, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
`require_loopback_env` takes the variable's name rather than its value and hands the value to `require_loopback_dsn` with the shell's xtrace off, so a run under `bash -x` traces no DSN, where a caller's own line that passed the DSN would trace it.
[`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh) read their DSN with `run_database_url` alone, in the step that names the run's own database, through `run_database_url_env`, which takes the variable's name in the same way.
They create and drop that database with `psql_env`, which takes the name in the same way too, and hand Dispatch the connection string `run_database_url_env` rebuilt from a subshell that turns xtrace off before it expands that string, so a run of either under `bash -x` traces no part of the DSN.
Every proof that writes a server its caller's DSN names reads that DSN with this guard before it starts anything.
That is the first of two frames for the whole-daemon proofs: this guard reads the caller's DSN with libpq in the shell, and the test binary each of them runs reads every DSN it builds from that one back with pgx inside itself (`DatabaseURL`, `packages/daemon/internal/testpg/testdb/testdb.go`).
The rationale is written once, above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh): the client the run then writes that server with must be libpq too, because libpq and a URL parser read different text as the host.
That one copy also says which client each call site then writes the server with, what the pinned `github.com/jackc/pgx/v5 v5.11.0` carries for the two proofs that give Dispatch the caller's raw DSN and for the binary's own rewrites, and what a raise of that pin moves.

A caller clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before its first connection, because this helper reads the DSN alone.
psql reads `PGHOSTADDR`, and `PGSERVICE` with `PGSERVICEFILE` name an entry of `~/.pg_service.conf` that can set `hostaddr`.
Measured with an exported entry that sets `hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and the helper printed `127.0.0.1` for the same DSN.
Each of the six proofs of their own drops the three before its first connection, in the sweep of the environment it does not inherit.
[`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) unsets the three in `prerequisites`, before its own call, and [`busy-relaunch-delivery.sh`](#busy-relaunch-deliverysh) and [`approved-version-news.sh`](#approved-version-newssh) unset them before their own calls.
The skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, drops the three in the sweep of the environment it does not inherit, before its own calls in `services_up` and `own_dispatch`.

`loopback-dsn.py NAME WHAT` reads the DSN from the environment variable NAME, never from the command line, so no process list holds its password.
WHAT is what the run does on that server, in a few words, and a refusal about the host ends with it.
The helper prints the host and exits 0 when libpq reads one loopback host from the DSN: `127.0.0.1`, `localhost` or `::1`.
Every other answer is a refusal: one line on stderr and exit 1.
The host is the one libpq reads, wherever the DSN puts it: `postgres://localhost:5433/db?host=127.0.0.1` is accepted and its host is `127.0.0.1`, and `postgres://evil.example?x=@localhost` is accepted and its host is `localhost`, since libpq reads `evil.example?x=` there as the user name.

libpq's own parser reads the DSN (`PQconninfoParse`), because a shell pattern and libpq disagree about which text is the host.
libpq ends the user name at the first `@`, and a `?` does not end it, so the host of `postgres://localhost?sslmode=disable@evil.example/db` is `evil.example`, while a pattern that ends the authority at the first `?` reads `localhost`.
libpq decodes a percent sign in a parameter key too, so `%68ost=` reaches it as `host=`, and it reads the whole DSN, while a reader that takes the parameters one line at a time reads the first line alone.
A WHATWG `URL` ends the user name at the last `@` and starts the query at the first `?`, so it reads the host of `postgres://u@localhost:5432@10.1.2.3/db` as 10.1.2.3 and the host of `postgres://evil.example?@localhost/db` as evil.example, where libpq reads `localhost` in both and the helper prints it.
Measured with psql 18.6: the first names the port `5432@10.1.2.3`, which psql refuses before it connects anywhere, and the second connects to `localhost (127.0.0.1)`.

`loopback-dsn.py NAME WHAT --dbname DATABASE` prints the connection string that gives a run its own database on the host the DSN names.
The proofs reach it through `run_database_url` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), which all eight source.
The string is the keywords libpq reads from the DSN, with DATABASE as `dbname`, written as `dbname='…' host='…'`: the keyword/value form libpq and pgx read wherever they read a URL.
It is rebuilt and not appended to.
A `?dbname=` or `&dbname=` appended to the DSN's own text takes its separator from a `?` that can be inside the user name, where it starts no query, and it breaks a DSN whose text ends in a `?`.
A join of the DSN's server, the database and the DSN's parameters is worse: a `?dbname=other` the caller's DSN carries outranks the path for libpq and for pgx, so the run migrates `other`.
libpq reads the rebuilt string back before the helper prints it: libpq must read DATABASE as the database, the same host as the DSN names, and every other keyword as the DSN sets it.
Every value reaches that string as libpq decoded it, so this mode also refuses a value that holds a character that does not print: a newline in a password is a line break in a string the caller writes into a file, and a byte that is no UTF-8 text is a surrogate (`U+DCFF` for the byte `0xFF`) that no file carries back to psql.
A refusal names the database, the host, and every keyword libpq does not read back as the DSN sets it.

The refusals are a character that does not print in the DSN (`str.isprintable()` is false for the C0 controls, DEL, the C1 controls, the bidirectional format characters and the surrogates), a host, `hostaddr` or `service` holding a character that does not print after libpq decodes it, a DSN libpq cannot parse, a DSN with no host, a host list of more than one (libpq connects to the next host when the first does not answer), a `hostaddr` parameter, a `service` parameter (whose entry in `~/.pg_service.conf` can set `hostaddr`, which sends the connection to another address), and a host that is none of the three loopback names.
The `--dbname` mode refuses one more: any keyword whose value holds such a character, since it writes every value back.
Each refusal names what libpq read — the host, the hostaddr or the service, or else the keyword alone — and prints no other part of the DSN, because the user name and the password are in it.
It prints a value only where every character of the value prints, so a refusal is one line and writes no escape sequence to the terminal.
Each value is decoded with `errors="surrogateescape"`, which round-trips every byte, so host mode takes the DSNs libpq takes, whatever bytes a password holds: it writes no value back.
Where `ctypes.util.find_library("pq")` finds no libpq, every DSN is refused and the refusal names libpq.
There is no second, weaker check to fall back on.

`loopback-dsn.test.ts` drives the helper with this host's own libpq and asserts the answer it gave, never a pattern of the DSN:
the DSN a run is given, `localhost` and `::1`, a `host=` parameter, a host name inside the user name, an empty `hostaddr=`, the two forms with a `?` inside the user name, a second `@` inside the authority, a `?` right before the `@`, a password of bytes that are no UTF-8 text, a `%68ost=` key, a Unix-socket directory, a newline before an `&host=`, a percent-encoded newline, a percent-encoded escape sequence and a percent-encoded C1 control in the host, two hosts, a `hostaddr`, a `service`, a remote host, a DSN with no host, a DSN libpq cannot parse, and an unset variable.
It drives `run_database_url` over seven DSNs — a `?` in the user name, a host name in the user name, a DSN whose text ends in a `?`, the DSN a run is given, the two a WHATWG `URL` reads another host from, and one whose query sets `dbname` — and pins the string the rewrite answers with, which libpq has read back inside the helper.
Two more cases pin a refusal of that mode: a password of bytes libpq reads as no UTF-8 text, and a percent-encoded newline in a password.

## lib/loopback-dsn.sh

The two helpers a proof that writes a PostgreSQL server reads its caller's DSN with, and the one copy of why they ask libpq.
Both answers come from [`lib/loopback-dsn.py`](#libloopback-dsnpy), which this file addresses beside itself, so it needs nothing of its caller's.
A third helper, `empty_public_schema`, empties the database a run was given, so that a server migrates it from nothing, and a fourth, `psql_env`, runs `psql` on the DSN a variable holds.
[`lib/rig.sh`](#librigsh) sources this file, which is how six of the eleven call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts have it: five of the first six and the tenth (pi-legion's skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`).
The fifth, [`envoy-session-delivery.sh`](#envoy-session-deliverysh), sources it on its own, since that proof keeps an `await_port_file` and a `keep_port` of its own and sources no rig.
The seventh, [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), sources it on its own too, and calls `require_loopback_env` in `prerequisites` for each proof that makes its run.
The eighth, [`busy-relaunch-delivery.sh`](#busy-relaunch-deliverysh), has it through that file, and calls `require_loopback_env` itself once more, for its negative control.
The ninth, [`approved-version-news.sh`](#approved-version-newssh), has it through that file too, and calls `require_loopback_env` in its own `arguments` check as well, before it builds or extracts anything.
The eleventh, `hook-prompt-two-builds.sh`, sources it on its own, and calls `require_loopback_env` in its `prerequisites` check, before it takes the base commit's tree.

```sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"     # sourced, never run
```

- `require_loopback_dsn VAR NAME DSN WHAT`

  assigns VAR the host libpq reads from DSN, which is `127.0.0.1`, `localhost` or `::1`, and returns 0.
  For a DSN [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses it assigns VAR that refusal line and returns 1, so each caller ends the run in its own words (`|| fail "$db_host"`, and `|| refuse "$db_host"` in [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), whose `refuse` exits 2).
  NAME is the environment variable the caller read DSN from, and it starts the refusal, and WHAT is what the run does on that server, in a few words.
  The comment above it is the one copy of why every proof asks libpq, which clients the proofs then write the server with, and what a raise of the pinned pgx moves

- `require_loopback_env VAR NAME WHAT`

  is `require_loopback_dsn` on the DSN the variable NAME holds, read inside the function rather than passed by its caller.
  A caller's own `require_loopback_dsn VAR NAME "$NAME" WHAT` line carries the DSN, which a run under `bash -x` writes into its transcript, while this call carries the variable's name alone.

- `run_database_url VAR NAME DSN DATABASE WHAT`

  assigns VAR the connection string that names the run's own database DATABASE on the server DSN names, so nothing the run starts writes the database the caller's DSN itself names, and returns 0.
  For a DSN the helper refuses it assigns VAR that refusal line and returns 1, the contract `require_loopback_dsn` has, so the caller chooses how the run ends.
  [`lib/loopback-dsn.py`](#libloopback-dsnpy) rebuilds that string from the keywords libpq reads and reads it back before it prints it, and NAME, the variable the caller read DSN from, starts the refusal a DSN it will not take earns.
  WHAT is what the run does on that server, in a few words.
  This mode refuses every DSN the guard refuses, and a value the rebuilt string cannot carry as well, so [`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh) call it in their setup step as their one read of the DSN, before any build or service

- `run_database_url_env VAR NAME DATABASE WHAT`

  is `run_database_url` on the DSN the variable NAME holds, read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh) call it, and so does the skill-scenario rig's `services_up`, for the placeholder database it checks a batch's URL against.

- `psql_env NAME ARG…`

  runs `psql` on the DSN the variable NAME holds, with ARG… after it, and returns `psql`'s status; the DSN is read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh) create and drop their run's database through it.

- `empty_public_schema URL`

  drops every table, view, routine and type of the `public` schema of the database URL names, and keeps the extensions that schema holds.
  It returns the status of its `psql`, so the caller ends the run in its own words (`|| fail "could not empty the database's public schema"`).
  The cluster's master role installs `vector` (`0072_embeddings_core.up.sql` takes it as given with `create extension if not exists`), and the role a run connects as need not be that role.
  A `drop schema public cascade` would remove `vector` with the schema and leave a database no build can migrate.
  A Legion pod's test server is one such case: every database made from its `template1` holds `vector`, and its login may not create it again.
  [`verification-results.sh`](#verification-resultssh) and [`dispatch-claimant-delivery.sh`](#dispatch-claimant-deliverysh) call it

`require_loopback_dsn` and `run_database_url` share one call to `lib/loopback-dsn.py`, which takes the DSN from the environment of a command substitution's own subshell, so no process list holds the password.
Every helper here turns the shell's xtrace off for itself (`local -`), so a run under `bash -x` traces no DSN and no connection string from inside one.
A caller whose DSN is the value of NAME itself passes NAME alone, to `require_loopback_env`, `run_database_url_env` or `psql_env`; a caller that keeps the DSN or a connection string in a variable of its own traces it wherever it expands that variable with xtrace on, which is why [`envoy-session-delivery.sh`](#envoy-session-deliverysh) and [`dispatch-session-settings.sh`](#dispatch-session-settingssh) start Dispatch on theirs from a subshell that turns xtrace off first.

## lib/held-port.py

Starts a server on a TCP port the kernel chose, and holds that port from the choice until the server serves on it, so nothing else can take it in between.
Python 3.9 or later, standard library only.
It replaces picking a port that was free a moment earlier and passing its number:
such a port can be taken before the server binds it, and the bind then fails with `address already in use`.
The server must adopt an inherited listening socket:
`ENVOY_LISTEN_FD` (envoy-listener), `DISPATCH_LISTEN_FD` (envoy-dispatch) or `LEGION_LISTEN_FD` (`legion start`).

```sh
# One server: the helper listens on 127.0.0.1:0 and becomes the server.
python3 scripts/e2e/lib/held-port.py exec --port-file "$work/dispatch.port" \
  --fd-env DISPATCH_LISTEN_FD \
  --env DISPATCH_PORT={port} --env DISPATCH_SERVER_URL=http://127.0.0.1:{port} \
  -- "$work/envoy-dispatch" &
server_pid=$!                       # the server's own PID: the helper executes it in place

# A port that outlives restarts: a keeper holds it, and each start receives a copy.
python3 scripts/e2e/lib/held-port.py keep --port-file "$work/listener.port" --socket "$work/listener.sock" &
keeper_pid=$!                       # wait for listener.port before the first start
python3 scripts/e2e/lib/held-port.py exec --from "$work/listener.sock" \
  --fd-env ENVOY_LISTEN_FD --env PORT={port} -- "$work/envoy-listener" &
```

`exec [--host H | --from SOCKPATH] [--port-file F] --fd-env NAME [--env K=V]... -- CMD [ARG]...` opens a listening socket on `H:0` (default `127.0.0.1`;
an IPv6 address such as `::1` works) or, with `--from`, receives one from the keeper at `SOCKPATH`.
It puts the socket on descriptor 3, inheritable, and keeps no other copy.
It replaces `{port}` in each `--env` value and in CMD and its arguments, sets each `K=V` and `NAME=3`, writes the port and a newline to F (a temporary file in F's directory, then a rename, so a reader never sees half a number) and executes CMD in its own process: `$!` is the server's PID.
A failure before CMD runs exits 1 and names what failed on stderr; a CMD that cannot be executed exits 127 (not found) or 126, after F was written.
Either way the socket closes with the process and the port is free again.

`keep [--host H] --port-file F --socket SOCKPATH` holds one listening socket for its whole life and serves the unix socket `SOCKPATH`, answering each connection with a copy of the held socket (SCM_RIGHTS).
It writes F only once `SOCKPATH` listens, so a reader of F can start an `exec --from` at once.
Every server started from it serves the same port, and a restart cannot lose the port to another process.
It runs until killed: SIGTERM or SIGINT exits 0 and removes `SOCKPATH`; the caller's cleanup kills it.

Between two servers, a kept port still listens.
The kernel accepts a connection into the socket's queue and nothing answers it until the next server starts and accepts it.
A check that the server is down therefore sees a hang, not a refusal: poll with a timeout (`curl --max-time 2`) and take the timeout for down.

`held-port.test.ts` runs the real envoy-listener of this checkout through both commands:
it serves on the port the port file names in the helper's own PID, a competing bind is refused before the server runs, the listener holds the socket only on its own close-on-exec copy, a command that cannot run frees its port, and a keeper keeps its port, unanswered, between two listeners.
It builds the listener with `go`, so CI runs it after `setup-go`.

Every stage proof and rig takes its servers' ports this way, apart from the ports Stage 4a and Stage 4b pin inside the range the devbox security group admits.
[`lib/rig.sh`](#librigsh)'s `start_held`, `keep_port` and `start_kept` wrap it for the scripts that source the rig (Stage 1, the docs rigs and the skill-scenarios rig);
`verifiers-staging-token.sh` calls it directly.
A daemon always serves on a keeper's socket, since its `legion.yaml` must name the port before it starts.
A process that binds port 0 itself and reports what it got
— `nats-server -p -1`, a Bun fake, `kubectl port-forward :<port>` — needs no helper; the rig reads its report with `report_port`.
A port a person sets explicitly is used as given, and an occupied one fails with `address already in use`.

## lib/port-file.sh

The wait for the port file [`lib/held-port.py`](#libheld-portpy) writes, which `lib/rig.sh`'s `start_held` and `keep_port`, `envoy-session-delivery.sh`, and `packages/envoy/scripts/search-smoke.sh` and `searchbench.sh` share.
Sourced, never run; it needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/port-file.sh"
read_port_file "$work/dispatch.port" "$server_pid" port || waited=$?
```

`read_port_file FILE PID VAR` polls FILE every tenth of a second while PID lives and assigns VAR the port it names.
It prints nothing, so each caller words its own failure:
it returns 0 once VAR is set, 1 when PID exits before FILE is written, and 2 after `port_file_seconds` (30).

## lib/built-from.sh

Prints what a stage proof ran, so a run can be tied to a commit after its scratch directory, and the binary in it, are gone.
Stage 1, Stage 2, Stage 3, Stage 4a and Stage 4b print it through their own `note`.

```sh
bash scripts/e2e/lib/built-from.sh "$root" "$work/legion"
# source: <commit> on <parent>                     (jj: the working copy and its parent; git: HEAD)
# legion: sha256 <hash>, stamped <commit> modified=<true|false>
```

When the working copy has changes, as in a negative control, which runs a base with the new script copied in, the source line says so.
The next line gives the sha256 of the diff, followed by its `--stat`, so the run shows what it held and not only that something changed.

- Under jj the diff is `jj diff --git`.

- Under git it is `git diff HEAD`, taken against a copy of the index in which every untracked file is added as intent-to-add.
  The copied-in script is therefore in it, and the checkout's own index is never written.
  Without jj, or outside a jj workspace, it reads git, which is what CI's checkout is.

Each binary is tied to that source by the stamp the Go toolchain writes at build time.
The stamp has two fields: `vcs.revision`, the commit the checkout's git HEAD named, and `vcs.modified`, whether the tree differed from it.
Under jj, HEAD is the working copy's first parent.
The helper fails, naming both sides, when a binary:

- carries no stamp (`-buildvcs=false`, or built outside a checkout);

- was stamped with a commit that is not the source's;

- has a modified flag that disagrees with the tree now.

The stamp does not hash a changed tree, so an edit made after the build to a tree that was already changed goes unseen.
Every caller runs the helper right after its build.

## lib/pack-plugin.sh

Packs one of this checkout's two plugins, `@sjawhar/pi-envoy` (`packages/pi-envoy`) or `@sjawhar/pi-legion` (`packages/pi-legion`), the way the release packs it, and prints the tarball's path:
what `npm pack` ships (`package.json` `files`:
`dist/` with the one bundle and the prepack's `dist/skills`, the Legion plugin's `agents/`, and the packed manifest).
Every script that installs a branch-built plugin packs through it:
[`lib/install-plugin-profile.sh`](#libinstall-plugin-profilesh), which `stage4b-sandbox-tree.sh` and the skill-scenario rig (`packages/pi-legion/scripts/skill-scenarios/rig.sh`) call.
The worker image packs on its own, as the release does:
`packages/daemon/docker/worker.Dockerfile`'s two plugin `RUN`s each rewrite `omp.extensions` with `jq` and run `bun pm pack`, and the prepack (`scripts/pi-plugin-prepack.sh`) refuses to pack any other `omp.extensions`, which holds all of them to the same manifest.

```sh
bun install --frozen-lockfile     # once, at the workspace root: the bundle resolves @legion/* there
envoy=$(scripts/e2e/lib/pack-plugin.sh pi-envoy "$work/pack/pi-envoy")
legion=$(scripts/e2e/lib/pack-plugin.sh pi-legion "$work/pack/pi-legion")
```

The first argument is the package's directory under `packages/`, `pi-envoy` or `pi-legion`;
any other is refused, since the other workspace packages are not plugins.
`<out dir>` is created when missing, and refused inside the checkout (jj would snapshot the tarball) or when it already holds a `.tgz`.
Stdout is exactly one line, the tarball's path; every step's own output goes to stderr.

The steps are the release's, run in a staged copy of the checkout under the run's `mktemp -d` directory, never in the checkout itself:
a test of this checkout that reads the committed manifest while a pack runs beside it (`bun test --parallel`, where a skill-scenario rig row builds a profile from this checkout) would otherwise read the rewrite, as `packages/pi-legion/src/daemon-api-version.test.ts` did in two merge groups.

1. stage the package: its own files copied with their modes (the prepack takes group and other write from what it ships), its `node_modules` linked, its `dist/` left out, and every other top-level entry of the checkout and every other package a symlink to the checkout's, so the prepack's `../../scripts`, its `skills/` and the bundle's `@legion/*` imports resolve as they do in the checkout (this script's own need: the checkout is read, never written);

2. rewrite the staged manifest's `omp.extensions` to `["dist/<entry>.js"]` with `jq`, where `extensions/<entry>.ts` is the committed manifest's one entry, and for `pi-legion` its `legion.daemonApiVersion` to the tree's contract (`scripts/daemon-contract.sh`) (`.github/workflows/release.yaml`'s `pi_envoy_build` and `pi_legion_build` jobs, "Point extensions at the packed bundle", and the `jq '.omp.extensions = …'` line of `packages/daemon/docker/worker.Dockerfile`'s plugin `RUN` for that package);

3. `bun pm pack --destination <out dir>` in the staged copy, whose `prepack` builds the copy's `dist/` (the release's "Pack extension" step, `scripts/pi-plugin-prepack.sh`);
   the bundle inlines `package.json`, so it is built while the staged manifest names the packed bundle, as the release builds it.

Each step cites its source by what it runs, never by line number: the lines move with every edit above them.
The release's version bump (its "Set release version" step) is not a step: the tarball carries the checkout's own version.

The tarball holds the files, modes, manifest, notices and skills an in-place pack makes, and the bundles' code is the same.
Only bun's source-path comments above each inlined module differ: bun writes them from the stage to the module's real path, so they name the checkout by its absolute path.
The stage is removed on every way out, `SIGHUP`/`SIGINT`/`SIGTERM` included (each routed through `exit`), and the script ignores SIGPIPE, so this holds when whoever read its stderr has gone too.
The run's exit status is the pack's own: a stage the script cannot remove leaves a message on stderr and does not change it.
Nothing is written inside the checkout, so `jj status` is as it was before the run, and two runs in one checkout need no lock.
`packages/pi-legion/scripts/prepack.test.ts`'s row "packs from a copy" holds the checkout's manifest to its bytes and its change time across a pack.

## lib/install-plugin-profile.sh

Installs one of this checkout's two plugins, `@sjawhar/pi-envoy` or `@sjawhar/pi-legion`, into a named OMP profile, packed the way the release packs it, so a stage proof runs the branch-built plugins and the user's own profiles are never touched.
A Legion pane needs both — the daemon's boot gate refuses `pi-legion` without `pi-envoy` — so every stage calls it twice, with a `--dest` of its own each time.

```sh
bun install --frozen-lockfile     # once, at the workspace root: the bundle resolves @legion/* there
. scripts/e2e/lib/omp-home.sh && make_omp_home "$work/omp-home"
envoy_manifest=$(scripts/e2e/lib/install-plugin-profile.sh --package pi-envoy --profile legion-e2e-$$ --home "$work/omp-home" --dest "$work/pi-envoy")
manifest=$(scripts/e2e/lib/install-plugin-profile.sh --package pi-legion --profile legion-e2e-$$ --home "$work/omp-home" --dest "$work/pi-legion")
# → $work/omp-home/.omp/profiles/legion-e2e-<pid>/plugins/node_modules/@sjawhar/pi-envoy/package.json
# → $work/omp-home/.omp/profiles/legion-e2e-<pid>/plugins/node_modules/@sjawhar/pi-legion/package.json
```

Each item below names a flag, then what it means.

- `--package <pi-envoy|pi-legion>`

  the plugin to install, by its directory under `packages/`; any other value is refused, since the other workspace packages are not plugins.
  The listing below is checked by that package's npm name.

- `--profile <name>`

  the OMP profile to install into (`OMP_PROFILE=<name>`).
  Refused when OMP would read it as its default profile — empty, all whitespace, or `default` — since that is the profile every plain `omp` uses.
  Any other name goes to OMP as given, and OMP refuses one it cannot use.

- `--home <dir>`

  the `HOME` Oh My Pi runs under for the profile, which is then `<dir>/.omp/profiles/<name>`: the run's own home from [`make_omp_home`](#libomp-homesh).
  Refused when it is the caller's own `HOME`, when `HOME` is unset or empty (it could not be compared), and when `<dir>/.omp` does not exist.

- `--dest <dir>`

  where the tarball is unpacked.
  `omp plugin install` links this directory into the profile rather than copying it, so it **is** the installed plugin and must outlive the run.
  Refused inside the checkout (jj would snapshot it, symlinks resolved first) and when it exists and is not an empty directory (an unpack over an earlier build would keep that build's stale files).

- `--omp <mise tool spec>`

  optional: the Oh My Pi build steps 2 and 3 run (`github:cybermonklabs/oh-my-pi@<version>`), `.omp-pin`'s by default.
  A caller that runs another build passes it, so no other build opens the profile.
  Refused when empty.

The first four flags are required; each refusal names its flag and exits 2.
Stdout is exactly one line, the installed manifest's path as `HOME=<home> OMP_PROFILE=<name> omp plugin list --json` reports the plugin;
for `pi-legion` that is the manifest the daemon's contract gate reads under the same profile (`pluginManifestPath`, `packages/daemon/internal/daemon/bootgate.go`).
Every step's own output goes to stderr.

The plugin is packed by [`lib/pack-plugin.sh`](#libpack-pluginsh), the release's pack steps run in a staged copy of the checkout, into the run's `mktemp -d` directory (never beside `package.json`, so an interrupted run strands no `.tgz` in the checkout).
Then:

1. unpack the tarball into `<dir>` (`worker.Dockerfile`'s `mkdir -p /out/<package>` and `tar xzf ./*.tgz -C /out/<package> --strip-components=1`);

2. `OMP_PROFILE=<name> omp plugin install <dir>` (`worker.Dockerfile`'s `omp plugin install /opt/legion/<package>`);

3. `OMP_PROFILE=<name> omp plugin list --json` must show the package, by its npm name, at the tarball's version, enabled, and resolving to `<dir>`.

Steps 2 and 3 run the Oh My Pi `--omp` names, else the one the daemon pins (`.omp-pin`), under `HOME=<home>`, from `<dir>`, as the daemon runs it:
the build's own `bin/omp` by its absolute path (`mise where <pin>`) under `mise x <pin> --`, never an `omp` looked up on the caller's `PATH`.
An operator's wrapper there (the devbox's `~/.dotfiles/shims/omp`) reads its own files from `HOME`, which is the run's, and its own setup could rewrite the profile, whose `agent.db` is the operator's login database under the box-login route.

Each step cites its source by what it runs, never by line number: the lines move with every edit above them.

The script creates the profile and `<dir>` and removes neither;
the caller does, with its work directory, which holds both (the profile holds `plugins/` — the link and `omp-plugins.lock.json` — and OMP's `logs/`).

### The natives download

OMP's native module (`pi_natives.linux-x64-modern.node` or `…-baseline.node`, the one the CPU selects, 125 MiB at the pin;
builds before 18.11.0 wrote every variant they embed, about twice that) lives in `$HOME/.omp/natives/<omp version>-<digest prefix>/` (the version and the first 12 hexadecimal digits of the embedded addons' digest), and every profile under that `HOME` shares it; a profile has no natives of its own.
`getNativesDir` (`@oh-my-pi/pi-natives/native/natives-dir.js`) takes the first of `PI_NATIVES_DIR`, `$OMP_DOWNLOAD_ROOT/natives`, `$XDG_CACHE_HOME/omp/natives` when `$XDG_CACHE_HOME/omp` exists, and `natives/` under `OMP_CONFIG_ROOT`, else under `$HOME/$PI_CONFIG_DIR` (`$HOME/.omp` when it is unset); the pinned build reads all of them, and none of `PI_NATIVES_DIR`, `OMP_DOWNLOAD_ROOT` and `OMP_CONFIG_ROOT` is set by any Legion process.
OMP writes it on its first run under a `HOME` that has not run this OMP version, and in this script that run is `omp plugin install`.
The run's own home links `.omp/natives` to the operator's ([`lib/omp-home.sh`](#libomp-homesh)), so a fresh CI runner, a container, or a newly bumped OMP pin pays that once, into the operator's cache;
on a box where the pinned OMP has already run, a fresh profile pays nothing.
Measured on the devbox with OMP 18.2.2: build, pack, install and verify took 2 s into a new profile, the profile got no `natives/` directory, and `~/.omp/natives/18.2.2/` was untouched.

## lib/model-gateway-url.sh

Prints `LEGION_E2E_MODEL_GATEWAY_URL`, the model gateway's Anthropic endpoint, once it is one a stage proof can use.
[`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) (Stage 2 and Stage 3) and Stage 4a read the variable through it.
The repository carries no default: the operator sets it to the `baseUrl` of the `anthropic` provider in their own gateway route (`~/.omp/agent/models.yml`).

```sh
gateway=$(bash scripts/e2e/lib/model-gateway-url.sh)
```

The URL is written into an Oh My Pi `models.yml` as one plain YAML scalar, so the helper exits 1 when the variable is unset, holds a character other than letters, digits and `:/._~-`, ends in a colon (which YAML reads as a mapping key), or is not an `https://` URL.
Its refusal names the variable on stderr and never prints the value, which names production infrastructure;
the scripts that use it print that the route comes from the variable, not the URL.

## lib/model-gateway-audience.sh

Prints `LEGION_E2E_MODEL_GATEWAY_AUDIENCE`, the audience the model gateway accepts on a worker's projected ServiceAccount token, once it is one a stage proof can use.
Stage 4a and Stage 4b read the variable through it and put it in place of the `${MODEL_TOKEN_AUDIENCE}` placeholder in the run's copy of the operator route's `pod.yml`.
The repository carries no default: the operator sets it to the audience their own gateway verifies.

```sh
gateway_audience=$(bash scripts/e2e/lib/model-gateway-audience.sh)
```

The audience is written inside a double-quoted YAML string, so the helper exits 1 when the variable is unset or holds a character other than letters, digits and `._:/-` (a quote or a backslash would break the pod the daemon loads).
Its refusal names the variable on stderr and never prints the value.

## lib/pod-service-account.sh

Prints `LEGION_E2E_POD_SERVICE_ACCOUNT`, the ServiceAccount the deployment's pods run as, once it is a name a stage proof can use.
Stage 4a, Stage 4b and [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) read the variable through it and put it in place of the `${POD_SERVICE_ACCOUNT}` placeholder in the run's copy of the operator route's `pod.yml` or `pod-key-file.yml`, which the daemon's loader refuses unfilled.
The repository carries no default: the operator sets it to the account their own pods run as.

```sh
pod_service_account=$(bash scripts/e2e/lib/pod-service-account.sh)
```

A ServiceAccount's name is a DNS-1123 subdomain, so the helper exits 1 when the variable is unset or holds anything else: lowercase letters, digits, `-` and `.` alone, beginning and ending with a letter or a digit, at most 253 characters.
Its refusal names the variable on stderr and never prints the value.

## lib/broker-audience.ts

Prints the broker audience Stage 4a mints its login token for, the one the namespace's own daemons enroll their pods for.
It reads `kubectl get configmaps -o json` on stdin, and each ConfigMap with a `legion.yaml` key is a daemon's configuration.
A daemon whose `runtime.kubernetes.agent_secrets` names no `audience` uses the daemon's default, which the script passes as the argument after reading it from `legion config reference --json`;
with no `agent_secrets` block in any daemon, the run takes that default too.

```sh
agent_secrets_audience=$(op get configmaps -o json | bun scripts/e2e/lib/broker-audience.ts "$agent_secrets_default")
```

It exits 1 when a `legion.yaml` does not parse, naming its ConfigMap, or when the daemons use different audiences, naming each audience with its ConfigMaps: no one audience is then the deployment's.
It exits 2 when the default is not one word.
The harness reads the namespace's ConfigMaps for the pods it enrolls by the same rule (`deploymentBrokerAudience`, `packages/daemon/internal/runtime/sandbox/live_secrets_pure_test.go`).

## lib/install-model-gateway.sh

Routes a named OMP profile's model turns to the Hawk model gateway (middleman) on the operator's own hawk login, the route a devbox's agent sessions use when it is configured for the gateway (`~/.omp/agent/models.yml`:
`X-Api-Key: !hawk-token`), so the tmux stage proofs' panes reach Anthropic with no provider key.
Stage 2 and Stage 3 run it under the operator's own `HOME`, before they move any XDG directory of their own.

```sh
export LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic
key_command=$(bash scripts/e2e/lib/install-model-gateway.sh --profile legion-e2e-$$ --home "$work/omp-home" --dest "$work/model-gateway" --cache-dir "$work/model-gateway-cache")
# → $work/model-gateway/hawk-token
```

`LEGION_E2E_MODEL_GATEWAY_URL` is required:
the gateway's Anthropic endpoint, the one `hawk-token`'s default `HAWK_API_URL` mints keys for, read through [`lib/model-gateway-url.sh`](#libmodel-gateway-urlsh).

Each item below names a flag, then what it means.

- `--profile <name>`

  the OMP profile to route.
  Refused when OMP would read it as its default profile (empty, all whitespace, or `default`), and when its `agent/models.yml` or `agent/config.yml` already exists.

- `--home <dir>`

  the `HOME` Oh My Pi runs under for the profile, whose files then go under `<dir>/.omp/profiles/<name>/agent`:
  the run's own home from [`make_omp_home`](#libomp-homesh).
  Refused when it is the caller's own `HOME`, when `HOME` is unset or empty (it could not be compared), and when `<dir>/.omp` does not exist.

- `--dest <dir>`

  where the key command and its log are written; created `0700`.
  Refused when it exists and is not an empty directory, and when its path holds a character other than letters, digits, `/`, `.`, `_` or `-`, since it is written into YAML as one `!command` word.

- `--cache-dir <dir>`

  where the key command keeps the key it minted; created `0700`.
  Refused when it exists and is not an empty directory, so a key left there is never served.
  A private directory of the run, never its evidence: the key is a live gateway credential.

It writes `<dir>/hawk-token`, the key command:
`hawk-token` (resolved on `PATH`) run under the caller's `HOME`, `DBUS_SESSION_BUS_ADDRESS` and XDG base directories (a variable the caller has unset is unset for it), for that one command.
It appends one line per invocation, one per mint, one per call that got no key and why, and `hawk-token`'s own stderr to `<dir>/hawk-token.log`, and one line per call and its outcome to `<dir>/hawk-token.calls` ([`lib/model-gateway-unserved.sh`](#libmodel-gateway-unservedsh) reads it); stdout carries the key alone.
The profile's `agent/models.yml` points the `anthropic` provider at `LEGION_E2E_MODEL_GATEWAY_URL` with `apiKey` and `X-Api-Key` both `!exec <dir>/hawk-token` (Oh My Pi runs a `!command` through `/bin/sh -c`, and `exec` makes the key command the process it started, so the call's clock starts when Oh My Pi started it), and its `agent/config.yml` pins every model role, the roles Legion's task agents name included, to `anthropic/claude-opus-4-8`, sets `enabledModels: [anthropic/*]`, disables `amazon-bedrock`, `bedrock-mantle`, `google`, `ollama`, `llama.cpp` and `lm-studio`, and sets `startup.setupWizard: false`, so Oh My Pi opens no setup wizard in the fresh profile, whatever setup version its build counts to.
Stdout is the key command's path.

A pane cannot run `hawk-token` itself, which is why the command, and only it, gets the operator's environment.
Measured in a Go pane at `f1749048` whose profile named `!hawk-token` directly, by running `hawk-token` under that OMP process's exact environment: it fails on mise (`No version is
set for shim: uv`), because the pane's `XDG_CONFIG_HOME` is the daemon's own (LEGION-206 P1) and mise's global config is not there;
with the operator's XDG directories it fails on the login (`no
usable hawk login`), because the pane carries no `DBUS_SESSION_BUS_ADDRESS`, the only address the keyring client reads (`jeepney/bus.py`, `find_session_bus`); with both it mints.
A pane's `HOME` is the run's own ([`lib/omp-home.sh`](#libomp-homesh)), where neither mise's global config nor the hawk login is, so the command gets the operator's `HOME` too.
Panes run as the operator's uid and can reach `/run/user/<uid>/bus` anyway, so the command gains nothing a pane lacks, and every pane's environment stays as it is.

Oh My Pi falls back from a failing provider without a word, so the profile leaves it nowhere to fall.
In that same pane, OMP logged `model-config: !command value resolution failed` and answered from `amazon-bedrock/us.anthropic.claude-opus-4-8` on the devbox's instance role, and an earlier Stage 3 retro's scout subagent ran on Bedrock's `openai.gpt-oss-120b`.
`enabledModels` holds each session's own model to `anthropic`: a pane whose key command fails refuses to start (`No model
available matching enabledModels (anthropic/*) with usable credentials`), and the claim fails its launch budget.
Subagents and retries choose from every enabled provider rather than that list (OMP's `resolveModelOverride` reads `getAvailable()`), so every provider a pane can use without the gateway is disabled:
in a pane's environment with `GEMINI_API_KEY` set, `omp models` lists `amazon-bedrock`, `bedrock-mantle`, `google` and `anthropic` when the file sets only the default role, and `anthropic` alone with the file as written;
the three local servers are ones OMP uses with no key.
Every role is the one model because the gateway answers `claude-haiku-4-5`, the model OMP gave that Stage 3 scout once Bedrock failed it, with `404 model not found`.

Its first mint is the preflight, before any pane exists.
It exits 1 naming the cause when `hawk-token`, `flock` or `timeout` is not on `PATH`, when `DBUS_SESSION_BUS_ADDRESS` is unset, when `lib/model-gateway-url.sh` refuses `LEGION_E2E_MODEL_GATEWAY_URL`, when the keyring is locked (`the operator's keyring is locked, so hawk-token cannot read the hawk login: unlock it (the
unlock-keyring skill) and rerun`), when the key command gets no key (quoting its own reason:
the outcome and `hawk-token`'s last stderr line), and when `hawk-token` prints anything but one JWT; an argument refusal exits 2.
The installer runs that one call with `--preflight`, which exempts it from the key command's deadline (below):
on a machine where `hawk-token` has never run, its first-run build takes about a minute in the foreground, and it happens here rather than inside a pane's ten-second `!command`.
The key is never printed.

The key command mints once and keeps the key in `<cache-dir>/hawk-token.key` (`0600`) until 300 seconds before its JWT `exp`, or for 300 seconds when the key has none.
Each `hawk-token` run reads the hawk login from the keyring over the session bus, and the devbox's keyring daemon died serving such a read at 09:33Z on 2026-09-24, relocking the keyring mid-run.
A Stage 3 run invoked the command 29 times, once per pane launch plus the preflight, and each was a mint before the cache.
Every call inside the window gets the kept key.
A key the gateway refuses before then is not re-minted: the proof's model turns fail, loudly, which is right for a proof.
(A call's parent is a helper the Oh My Pi process starts for each call, on 18.2.9 a child of the agent's own `omp`, so the record names the agent by the Legion pane's role and generation instead.)

One call mints at a time: a wave of agents that starts as the kept key expires calls the command at once, and concurrent mints on a loaded devbox run past `hawk-token`'s 9000 ms budget.
A call that finds no kept key takes an `flock` on `<cache-dir>/hawk-token.key.lock`, looks at the cache again, and mints only when the key is still missing;
every other call waits on the lock and serves the key the holder kept.
The mint runs with the lock's descriptor closed, since `hawk-token` can start a detached refresh that would otherwise hold the lock for minutes.

Oh My Pi kills a `!command` 10 s after it starts it, so every call but the preflight gives up at 9500 ms of a clock that starts with its own process (under load bash can take half a second to reach its first line), whether it is waiting on the lock or minting under `timeout`, and logs why.
A waiter that takes the lock with under 2000 ms left starts no mint:
the fastest mint measured on the devbox took 2006 ms, and each attempt is another keyring read.
A waiter's wait is bounded by one mint, since it started no earlier than the call it waits on, so a wave served by a mint that succeeds is served inside every caller's ten seconds.

Every agent's call appends one tab-separated line to `<dir>/hawk-token.calls`, and to the caller's `MODEL_GATEWAY_CALLS_FILE` when its environment names one:
the time, the caller's pid, the directory Oh My Pi ran it in, the agent, the outcome, and a detail.
The fields, and the values the agent and outcome take, are stated once, in the header of [`lib/model-gateway-unserved.sh`](#libmodel-gateway-unservedsh), the file that reads them.
The installer's preflight is no agent's and is left out;
a call that gets no key also says why on stderr, which is where the installer reads the preflight's reason.
The key command tells a spent budget from a refused login only by `hawk-token`'s own sentence (`in <spent> ms of a <budget> ms
budget`, spent at least the budget), since the wrapper exits 1 either way;
a `hawk-token` that words it otherwise has a spent budget recorded as `failed`, never as a starve.
A harness that gives each agent its own file can judge one run from that run's directory alone.

The script creates the profile's two files, `<dir>` and `<cache-dir>`, and removes none of them; the caller does, with its work directory and `<cache-dir>`.

## lib/install-key-file-model-route.sh

Routes a named OMP profile's model turns straight to a model endpoint, Anthropic's own unless `--base-url` names another, keyed from a local file:
the key-file alternative to [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)'s Hawk route, for a devbox that has no Hawk gateway at all.
Mirrors the model-route pattern [`deploy/kubernetes/operator-route/models-key-file.yml`](../../deploy/kubernetes/operator-route/models-key-file.yml) gives Stage 4a's pods:
an operator-supplied key, read fresh on every call, never minted and never written into the tree.

```sh
scripts/e2e/lib/install-key-file-model-route.sh --profile <name> --home <dir> --dest <dir> --key-dir <dir> --key-file <file> [--base-url <url>]
# → <key-dir>/anthropic-key
```

`--base-url` (default `https://api.anthropic.com`, so a caller that names none gets Anthropic's own endpoint) is the `anthropic` provider's `baseUrl`:
an Anthropic-compatible model gateway (a LiteLLM proxy, say) whose gateway key `--key-file` holds, as the skill-scenario rig passes `LEGION_E2E_MODEL_BASE_URL`.
It must be an `http://` or `https://` URL of letters, digits and `:/._~-` alone, so no user or password, ending in neither a colon nor a slash, refused otherwise ([`lib/model-endpoint.sh`](#libmodel-endpointsh)'s `model_base_url_refusal`).

`--key-file` names a file holding the plaintext key that endpoint takes, alone (one line;
a trailing newline is read past), refused unless it is a regular file only its owner can read (no group or other permission bit)
— checked once, here, before any pane exists, never read beyond that check, so a key a caller rotates mid-run takes effect on the very next call with no restart.

`--dest` and `--key-dir` must be different directories (refused otherwise), and the caller gives them different lifetimes.
`--dest` gets only the call record (`<dest>/anthropic-key.log`, `<dest>/anthropic-key.calls`), which carries no secret and is what a stage proof keeps as evidence after every outcome.
`--key-dir` gets the key command itself (`<key-dir>/anthropic-key`):
a plain file read, with `--key-file`'s resolved path baked into it, so anyone holding that script can read the key for as long as `--key-file`'s path still holds one
— the caller must give `--key-dir` a path its own cleanup removes unconditionally, on every exit, not the evidence directory or a workspace a failing run keeps for debugging, the same rule [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)'s `--cache-dir` already follows for its own minted token file.
Unlike `hawk-token` there is nothing to mint and no login to lose to a relocked keyring, so there is no cache and no budget:
every call is a plain, fast file read, `served` or `failed` (there is no `timeout` or `killed` here, since nothing is minted or waited on).
It appends one tab-separated line per call to `<dest>/anthropic-key.calls`, and to the caller's `MODEL_GATEWAY_CALLS_FILE` when its environment names one, in exactly the record shape [`lib/model-gateway-unserved.sh`](#libmodel-gateway-unservedsh) reads
— the installer's preflight (`--preflight`) is no agent's and is left out, the same rule `hawk-token`'s own key command follows.
The profile's `agent/models.yml` points the `anthropic` provider at `--base-url` with `apiKey` and `X-Api-Key` both `!exec <key-dir>/anthropic-key`, and its `agent/config.yml` pins every model role to `anthropic/claude-opus-4-8` and disables every other provider a pane could reach without the key file, the same shape [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) writes, `startup.setupWizard: false` included.

The script creates the profile's two directories, `<dest>` and `<key-dir>`, and removes neither;
the caller does, with its work directory, `<key-dir>` unconditionally and `<dest>` only when it keeps no evidence.

## lib/model-endpoint.sh

The model endpoint a Claude Code backend proof's key file is for, sourced by [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh), whose own `note` and `fail` it calls, by [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh), and by [`nats-callout-sessions.sh`](#nats-callout-sessionssh), which also holds Codex's route to its key with `responses_key_preflight`.
`anthropic_base_url` is Anthropic's own endpoint, the one a run with no `LEGION_E2E_MODEL_BASE_URL` calls.
`model_base_url_refusal URL` prints why `URL` cannot be a model base URL, and nothing when it can:
an `http://` or `https://` URL of letters, digits and `:/._~-` alone (so it carries no user or password, and stays a plain YAML scalar), ending in neither a colon nor a slash.

`model_key_preflight BASE KEY HEADER WHAT` holds the endpoint `BASE` (Anthropic's own when empty) to the key in `KEY`, the run's 0600 copy of the key file `WHAT` names:
`GET /v1/models` with the key must answer 200, or the run fails naming the endpoint and the code.
With `BASE` named it also asks `GET /v1/models` with no key, which must not answer 200 (an endpoint that serves a caller with no key proves nothing about the key;
the code a refusal gave is noted), and `GET /key/info` with the key (a LiteLLM proxy serves key management at its root, not under `/v1`), whose `key_alias` (the proxy's non-secret name for the key, at the top level or under `info`) is noted as `the model key is <alias>`, or that the endpoint names no alias, never failing on it.
Every call sends `anthropic-version: 2023-06-01`;
the key reaches curl in `HEADER`, a 0600 header file removed before it returns (the callers' cleanup removes it too, after a `fail`), never an argv, and neither the key nor a response body is printed.

`responses_key_preflight BASE KEY HEADER WHAT MODEL` holds an OpenAI Responses-compatible endpoint `BASE` (a Codex model provider's `base_url`, its `/v1` included) to the key in `KEY` the same way, sent as a bearer:
`GET /models` with the key must answer 200 and list `MODEL`, and `GET /models` with no key must not answer 200.

## lib/codex-host.sh

The Codex CLI sessions of [`nats-callout-sessions.sh`](#nats-callout-sessionssh), which sources it; it keeps the Codex sessions' lifecycle, and the script keeps the checks and the one table of how each session is told its credential and what each control changes (`told`, `withholds`, `manifest_drops`), which it reads.
`codex_pack` builds and packs the Codex plugin as the release does (`scripts/build.ts --codex-out`, `bun pm pack`) into a marketplace of the run's own, takes the control's variables out of its manifest's `env_vars`, and in the default mode compiles the stand-in `codex` (`packages/pi-envoy/scripts/role-takeover/codex-client.ts`).
`codex_start` starts each Codex session and makes its first prompt: under the stand-in in the default mode, and as the pinned Codex CLI in a tmux server of its own with `--real-hosts`.
`codex_stop` keeps each real Codex's terminal in the evidence and quits it, and `codex_clean` keeps the stand-in transcripts and removes the real sessions' Codex homes and sockets.
Sourced, never run: it defines functions and starts nothing of its own.

## lib/model-gateway-unserved.sh

Says whether the key command [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) or [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh) wrote left an agent without a key, and why.
Oh My Pi answers a call that gets no key in one of two ways, and neither says why the key was missing, so the run itself cannot say why it never got a model turn.
A provider with no key at all gets `No API key found for anthropic.` and exit 1 (and for `omp -p` on 18.2.9 no session file at all).
A key command (`!exec …`, as both installers write it) that prints nothing is run again three times, about 30 s apart, and the call then exits 1 after about 105 s with `The apiKey command for provider anthropic produced no key`: measured on 2026-11-19 on `18.18.6-sami.20261119-162325` and on `18.18.6-sami.20261117-013345`, which behave the same.

```sh
bash scripts/e2e/lib/model-gateway-unserved.sh --record "$run/model-gateway-calls"                                # a scorer: one agent run
bash scripts/e2e/lib/model-gateway-unserved.sh --notes "$evidence/model-gateway" "$check_started" "$check"  # a failed stage proof's EXIT trap
bash scripts/e2e/lib/model-gateway-unserved.sh --fresh "$evidence"                                         # a stage proof's setup
```

An agent is a working directory and an agent field together, so a relaunched pane, with its new generation, is a new agent.
An agent's last call decides whether it went without a key: Oh My Pi retries a failed key command 30 s later and after a 401.

`--record` scores one agent run from the `MODEL_GATEWAY_CALLS_FILE` a harness named in that agent's environment:
a file of the run's own, which does not exist before the run, so every line in it is that agent's.
The skill-scenario rig runs one `omp -p` per run, which keeps its key for the life of the process, so a starved run has no model turn and the record agrees with the outcome.
It exits 0 when the last call was served or the file holds none (no file included), `75` (`STARVED, not scored`:
rerun it) when that call ran out of time or had its mint killed, and `77` (`KEY FAILED, not scored`) when the mint failed otherwise, which a rerun does not fix.
A run from a checkout whose key command predates the record carries the same signal without the reason: no session file at all.

`--notes` is a stage proof's diagnostic:
the `EXIT` trap runs it once it has decided the run failed, guarded so that it never changes the exit status, and not after a hangup, an interrupt or a termination (129, 130, 143), which stopped the run rather than failed it;
a child a signal killed is a failure and still gets them.
It prints, after the check's own failure, each agent that could have failed the check for want of a key: when it last got none, from where, and why.

- **An agent whose last call got no key is still without one.**
  It is listed whenever that call came, marked when it came before the check began: it had no key when the check asked it.

- **An agent served again after its last starve recovered.**
  It is listed, with when it was first served again, when that starve came at or after `<since>` less 30 s.
  The 30 s is the wait Oh My Pi keeps before it runs a failed key command again (`COMMAND_FAILURE_RETRY_MS`, 30 s in the Oh My Pi `.omp-pin` names):
  a request inside it fails with no key and runs no command, so it leaves no line, and a check's first calls can fail on a starve from just before the check began.

- **An agent served again before that window** held a key through the whole check, and is left out.

A person then sees whether starvation could explain the failure.
A run-wide "not scored" would not be honest:
in Stage 4b the key command's one caller is the operator's controller, while every pod uses its projected token, so a worker's failure cannot come from a starved controller.

`--fresh` is the refusal Stage 4b makes first, before it writes anything into its evidence directory or sets any trap, when the operator's evidence directory exists and is not empty, or cannot be listed:
whatever it holds is an earlier run's, whether or not that run got as far as its key command, and this run must neither overwrite it nor read it as its own.
An absent directory, or an empty one it can list (every default), passes.
Stage 4b prints its verdict line in that refusal, since no trap exists yet to print it.

Every form exits 2 on an argument refusal (a `--record` in a directory that does not exist included), and `--record` and `--notes` 1 on a record line they cannot read.

## lib/transcript.sh

The stage proof's transcript.
Stage 4a and Stage 4b source it before their first output.

```sh
. "$root/scripts/e2e/lib/transcript.sh"     # sourced, never run
transcript_to "$evidence/transcript.log"
```

`transcript_to FILE` sends the calling shell's stdout and stderr to `FILE` as well as to whatever read stdout before.
It does this through a `tee` that ignores the signals a driver traps and SIGPIPE.
It opens `FILE` for append in the calling shell first, and returns that open's failure, which names `FILE`, before it moves either stream:
the `tee` opens `FILE` in a process of its own, whose failure no caller sees, so a run under `set -e` that could not open its transcript would otherwise go on to its PASS with none.

- A signal to the process group, a reader that goes first (a supervised launcher's own `tee`, stopped with the run), or a full disk under `FILE` each cost `tee` at most the outputs they break.
  The driver and its cleanup never fail on a write.
  Without it, a group TERM after the reader had gone would end a driver with a TERM trap before its `EXIT` trap ran:
  bash writes its `Terminated` notice for the interrupted command to the dead pipe first.

- GNU `tee` stops once every output has failed and never reopens one.
  `/dev/null`, an output that never fails, is what keeps it draining once both the reader and `FILE` have failed.

- busybox `tee` keeps writing every output and reports errors at EOF, so it picks `FILE` up again once its disk has room.
  It rejects `-p`, which is why the trap, not `-p`, carries SIGPIPE.

- The `tee` must outlive the run's sweeps, which end every process that carries the run's mark ([`marked_processes`](#libprocess-treesh)).
  A caller marks its run (`export LEGION_E2E_RUN=$work`) after `transcript_to`, so the `tee`, which takes the caller's environment as it stands at the call, carries no mark, whatever `FILE` and the caller's working directory are.

`lib/transcript.test.ts` (`bun test scripts/e2e/lib`) sources the helper under `set -euo pipefail` and runs two lines after it, one on standard output and one on standard error:
a file it can open takes both, which still reach the reader, and a file whose directory does not exist, or a directory in its place, ends the run before its line on standard output, naming the file.

## lib/run-verdict.sh

A proof's last line, and the mark it rests on: the one rule for every script here whose `EXIT` trap prints PASS.
Sourced by each of them, never run.
Every other `EXIT` trap here that prints a verdict prints FAIL only, from a mark of its own, and its script does not source the lib.
[`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) sources it for the proofs that make its runs, and `burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh`, `dispatch-claimant-delivery.sh`, `verification-results.sh`, `refusal-fallback-omp.sh`, `dispatch-session-settings.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and `hook-prompt-two-builds.sh` source it themselves.

```sh
. "$root/scripts/e2e/lib/run-verdict.sh"     # sourced, never run
cleanup() {
  local status=$?
  …                                          # the teardown
  run_verdict "$status" "<label>: PASS in …" "<label>: FAIL at $check after …"
}
trap cleanup EXIT
…                                            # the checks
run_end                                      # the statement after the last check
```

bash runs the `EXIT` trap of a shell that a signal ends (a closed pane's `HUP`, a Ctrl-C's `INT` or `timeout`'s `TERM`, none of them trapped) with `$?` at the status of the last command it finished, which is often 0.
A trap that reads the status alone then prints PASS for a run that never reached its last check.
So a run passes only when it also reached its end:
the script calls `run_end` as the statement after its last check, nothing else sets the mark, and nothing but the shell's end runs after it.
Past each `fi` of an `if` around it and each `else` branch, which does not run after it, the next line of code is none, the `)` that ends the subshell it runs in, or an `exit 0`.
Or it is the closing brace of a function, and then every call of that function, in the script and in each script that sources it, stands alone on its line and is held to the same rule in its own shell, as `live_daemon_proof` and `busy-relaunch-delivery.sh`'s `negative_control` are.
A run a signal ends never reaches that statement, so the mark alone keeps it from passing.

The lib sets no signal trap, and a script needs none for this rule.
bash runs a trapped signal's handler only once the foreground command returns, and a proof runs its driver in the foreground for up to an hour, so a trap would make a killed proof wait for its driver:
measured in a Legion pod, a `TERM` trap held a shell's exit for 6069 ms behind a 6 s `sleep`, against 1217 ms with no trap.
`dispatch-claimant-delivery.sh`, `verification-results.sh`, `refusal-fallback-omp.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and `dispatch-session-settings.sh` trap `INT` and `TERM` for their own teardown, and pass the signal's status (130, 143) to `run_verdict`:
`dispatch-session-settings.sh` traps each to an `exit` with that status, which its `EXIT` trap reads, and the other five trap each to their teardown with it.
A `HUP`, which none of them traps, reaches their `EXIT` trap as status 0 and reads FAIL by the mark.

Each item below names a function, then what it does.

- `run_end`

  marks the run as having reached its end

- `run_passed STATUS`

  answers 0 when STATUS is 0 and the run reached its end: the one rule the two below read

- `run_status STATUS`

  prints STATUS, or 1 for a status of 0 the run did not reach its end with, for a teardown that keeps evidence for a failure ([`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s `kind_sandbox_teardown`, `share-volumes-kind.sh`'s `release_shares`), so a killed run keeps its evidence too

- `run_verdict STATUS PASSED FAILED`

  the `EXIT` trap's last command: prints PASSED on stdout and exits 0 for a run that passed;
  prints `the run stopped before its end, by a signal or an exit of its own: its status 0 is no pass`, then FAILED, on stderr and exits 1 for a status of 0 with no mark;
  prints FAILED on stderr and exits with STATUS otherwise.
  A shell a signal ended keeps that signal's status (129, 130, 143) whatever the trap exits with:
  bash ends it with the signal once the trap returns

The mark is the shell's own variable.
A subshell starts with the value the shell had when it forked, so a run made in a subshell (`lib/live-daemon-proof.sh`'s, inside `approved-version-news.sh` and `busy-relaunch-delivery.sh`'s negative control) sets its own mark, and the script around it calls its own `run_end`.

`lib/run-verdict.test.ts` drives the real lib with a fixture proof killed by `TERM`, `INT` and `HUP` between its checks, killed in its setup, ended by an `exit 0` of its own, and run to its end, and only the last prints PASS.
It also holds every script here to the rule: no `EXIT` trap prints PASS but through `run_verdict`, a script whose trap does reaches a `run_end`, and each `run_end` stands where nothing but the shell's end follows it, read as above.
A `run_end` put last in `controller-sweep-kind.sh`'s `left()`, which the script calls after the sweep's driver and again after the negative control's, fails that row at both calls, since more of the script runs after each.
A call of `busy-relaunch-delivery.sh`'s `negative_control` with `&& note x` after it on its line fails it too, since `note x` runs after the call.
A one-line `if …; then …; fi` in an `else` branch, with more after its `fi` or not, closes its own `if`, and so does a `fi` before a comment, so the line after the outer `fi` is still read.
`lib/live-daemon-proof.test.ts` and `lib/approved-version-news-runs.test.ts` drive the real `live_daemon_proof` and the real `approved-version-news.sh --part one` over stand-ins of `go`, the `nats-server`, `python3` and the driver (`lib/live-daemon-proof-fixture.ts`), killed in their setup and in their driver by a signal to the whole process group, and run to their end.
`lib/approved-version-news-runs.test.ts` drives the script's run of both parts over the same stand-ins too, from a scratch checkout whose first commit is its base and whose next commit adds a news mark.
It also drives the script, both parts and `--control`, from a branch merged forward past main's commit that adds the marks, where the base is that commit's parent and the merge base of `HEAD` and `origin/main` carries the marks, and from histories with no base, which the script refuses.

## lib/rig.sh

The host-side helpers a stage proof sources for its rig: bounded waits, ports, the processes the run starts, and their teardown.
Stage 1, Stage 4b and the Claude Code backend proof source it, as do the docs site's broker and operator-walkthrough recorders and pi-legion's skill-scenario rig.
Six of the eleven call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts source it too, for [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s two helpers, which this file sources for them: five of the first six and the tenth, pi-legion's skill-scenario rig.
`envoy-session-delivery.sh` is the fifth: it sources `lib/loopback-dsn.sh` and [`lib/port-file.sh`](#libport-filesh) on its own, and keeps an `await_port_file` and a `keep_port` of its own.
[`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) is the seventh: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.
`busy-relaunch-delivery.sh` is the eighth and `approved-version-news.sh` the ninth: each has those helpers through `lib/live-daemon-proof.sh`, which it sources, and sources no rig.
`hook-prompt-two-builds.sh` is the eleventh: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.

```sh
. "$root/scripts/e2e/lib/rig.sh"     # sourced, never run
```

The caller sets `root` (the checkout), `work` (the run's scratch directory), `evidence` (each service started by `start_process` logs to `$evidence/logs/<name>.log`) and `timeout_hook` (empty, or a function a timed-out wait runs before it fails), and defines `note` and `fail`, which exits.
A caller that sweeps, or checks that no process of its run remains, also exports `LEGION_E2E_RUN=$work` once its transcript runs, and names it in every start that clears its environment: the processes that carry that mark, or a daemon pane's `XDG_CONFIG_HOME` under `$work`, are the run's ([`marked_processes`](#libprocess-treesh)), and no process that only works under `$work` or names it on its command line is.
Stage 1 calls `real_bin_path`, `keep_port`, `start_kept` and `held_only_by`.

Each item below names a function, then what it does.

- `until_true SECONDS WHAT CMD…`

  runs CMD every half second until it succeeds.
  After SECONDS of wall time, each poll's own run included, it runs `timeout_hook` and fails naming WHAT.
  A caller that sets `until_true_deadline`, a value of `$SECONDS`, bounds every wait by the time left until it instead of by SECONDS, and still polls once at that bound: a test row's shell sets it 20 s before the row's own bound ([`lib/row-waits.ts`](#librow-waitsts)), since how soon the kernel delivers an exit or a zombie is a loaded host's; no proof sets it.
  It says what it waits for on entry and every 60 s.
  A poll that never returns would hold the wait, so callers bound their remote calls.
  A guard that writes `$evidence/pane-endpoint-violation.txt` makes the next wait abort, naming the violation

- `start_process NAME CMD…`

  starts CMD in the background, appending to NAME's log, and sets `NAME_pid`, the leader of a process group of its own (monitor mode), with its start recorded (`record_start`).
  A service that has already exited when its start is read, or is a zombie, is recorded `gone`, so `stop_pid` and `signal_group` send it nothing and say nothing, and `start_process` still succeeds, so a driver's `set -e` never ends the run there with no line saying why: `await_start` names the service's log.
  A `setsid` in front of CMD would fork, since the job already leads its group, and leave `NAME_pid` a `setsid` that exits at once; `lib/unread-proc.test.ts` holds both, and that the broker walkthrough rig (`docs/site/media/broker/rig.sh`) starts no service through one

- `start_held NAME PORT_VAR FD_ENV [--env K=V]… -- CMD…`

  starts CMD as the service NAME through [`lib/held-port.py`](#libheld-portpy) `exec`:
  a socket listening on a port the kernel chose, held from that choice until CMD serves on it, handed over as descriptor 3 with `FD_ENV=3`;
  `{port}` in an `--env` value or in CMD is its port.
  It waits, bounded, for the helper's port file and sets PORT_VAR before CMD runs; `NAME_pid` is CMD's own pid.
  A CMD that clears its environment (`env -i`) names `FD_ENV=3` itself

- `keep_port NAME PORT_VAR`

  starts the keeper NAME (`held-port.py keep`, its socket `$work/NAME.sock`), which holds one socket on a port the kernel chose for the whole run, and sets PORT_VAR once it hands out copies.
  The caller's cleanup stops it (`NAME_pid`).
  A configuration can name the port before its service starts, and a restart cannot lose it.
  Between two servers the port listens unanswered, so every poll of it carries a timeout

- `start_kept NAME KEEPER FD_ENV [--env K=V]… -- CMD…`

  starts CMD as `start_held` does, on a copy of the socket the keeper KEEPER holds (`exec --from`)

- `report_port LOG PATTERN`

  prints the port a process that bound port 0 itself reported:
  the digits right after the first match of the extended regex PATTERN in LOG (`'Listening for client connections on [^ ]*:'` for `nats-server -p -1`).
  It fails while no line matches, so it is also the poll that waits for one

- `port_answers PORT`

  succeeds when something accepts a connection on `127.0.0.1:PORT`, through bash's own `/dev/tcp`.
  It is how a proof refuses a port of its own that is already answering, before it starts anything.
  It asks a different question from `listening_holders` below, which reads who holds a socket that is already listening

- `listening_holders PORT`

  prints the pid of every process holding the one socket listening on `127.0.0.1:PORT`, where every service of a rig listens (`held-port.py`'s default host, `port_answers`' address):
  its inode from the `LISTEN` row of `/proc/net/tcp` whose local address is `127.0.0.1:PORT`, its holders from `/proc/*/fd`.
  A socket on the same port of another address is none of it:
  the kernel's bind of port 0 on `127.0.0.1` hands out a port that another process already listens on at another loopback address, as a Go test on a devbox did on `127.162.56.110`, and a count of every `LISTEN` row with that port read two sockets and failed.
  The table writes an address in the host's byte order, so `127.0.0.1` is `0100007F` on a little-endian host, where `7F000001` is `1.0.0.127`, an address a socket can hold too (`IP_FREEBIND`): each call reads the byte order with `od` and takes the one spelling, and exits 2 when `od` does not tell it.
  The shell's glob hands every `/proc/<pid>/fd` to `find` on stdin, never as its arguments, which past ARG_MAX (about 80,000 processes) could not start, and the empty answer read as no holder.
  An fd directory this user may not read, or whose process ended during the walk, is none of the answer; any other complaint of the walk's prints and fails with 2.
  It fails when no socket, or more than one, listens on `127.0.0.1:PORT`

- `held_only_by PORT PID…`

  succeeds when the holders of the socket listening on `127.0.0.1:PORT` are exactly the PIDs given; otherwise it prints each holder's pid and command line and fails.
  Stage 1 runs it after each daemon start with the daemon and its keeper

- `await_start NAME PID SECONDS WHAT CMD…`

  waits, bounded, for CMD to succeed while PID lives, and fails naming NAME's log the moment PID exits

- `stop_pid PID` (in [`lib/process-tree.sh`](#libprocess-treesh), which this rig sources)

  TERM, then KILL after 10 s, each sent through `freeze_if` held to the start time recorded for PID when the run learned it (`record_start`; `start_process` records each service, and a script records each `$!` and pid file it reads), so a pid whose process ended and passed to another process since, another user's or another run's, gets no signal; best effort, so a failed cleanup never hides the check that failed.
  An empty PID does nothing, a PID with no recorded start is named and left alone, and a PID that cannot name one process of the run (0 however spelled, so any value with a leading zero, 1, a negative or non-numeric value, the calling shell or its process group's leader) is refused with a printed line ([`signalable`](#libprocess-treesh)), since `kill 0` signals the caller's whole process group

- `run_processes`

  prints the pid of every process of the run still alive: each that carries the run's mark ([`marked_processes`](#libprocess-treesh)), which the run exports as `LEGION_E2E_RUN=$work` right after its transcript starts, or a daemon pane's `XDG_CONFIG_HOME` under `$work`.
  A process that only works under `$work` or names it on its command line carries neither, so a person's shell `cd`'d there, a `tail -f` of the transcript, an editor on a file under it, or another agent's `grep -r` over it is none of the run's.
  It prints why and exits 2 when the run's processes could not be read, which the cleanup checkpoint's wait and the two stage proofs' last checks fail on.
  Each sweep that ends them is `stop_marked_processes "$work"`, which signals only the marked processes

- `real_bin_path DEST NAME…`

  symlinks `DEST/NAME` to the real `NAME` binary `mise which NAME` resolves in the caller's own environment, for every `NAME`, and prints `DEST`:
  a devbox's own `jj` resolves through a shim chain that a pane's relocated `HOME` (`make_omp_home`) breaks, since mise has no pin for a directory whose global config a relocated `HOME` hides
  — `jj`'s own shim hands the call straight back to itself, exit 127.
  tmux also breaks for the daemon itself, which runs it with the pane environment's allow-list alone:
  under the daemon's tmux environment, which moves the XDG directories under the state directory (a relocated `HOME` has the same effect), a shimmed tmux run from a directory under the operator's real `HOME` finds that `HOME`'s mise config as a parent directory's config with no trust record, and exits 1, which the daemon's boot reads as a failed scrub of its private server's environment, not as no server, so boot refuses.
  Every `NAME` must resolve through the caller's own mise configuration; it refuses naming the tool if `mise which` fails.
  Stage 3 prepends `real_bin_path "$work/realbin" gh jj tmux` to the daemon's own PATH (`start_daemon`), which every pane inherits (`paneEnvAllowList`);
  Stage 1 prepends `real_bin_path "$work/realbin" tmux` to its daemon's PATH when its first tmux is a script or mise itself, and keeps a real tmux binary, such as CI's apt tmux, otherwise;
  Stage 2, the 4b.13b acceptance and the Claude Code backend proof, which do not call it, put a link to `mise which tmux` on their daemons' PATH the same way

`lib/run-processes.test.ts` (`bun test scripts/e2e/lib`) runs `run_processes` over the devbox's own `/proc`, under an `ERR` trap that prints, with a `readlink` on `PATH` that records every call and answers nothing and a `grep` that counts its calls:
it names a process that carries the run's mark and a pane-shaped one whose `XDG_CONFIG_HOME` is under the run's state, leaves a process working in the run's directory, a `tail -f` of its transcript and an unrelated one alone, runs a handful of greps and no `readlink`, and trips no trap.
It names a marked process double-forked to pid 1, which no tree the run started holds, once the process's exec of `sleep` is done (`untilExecDone`): inside the exec its `/proc/<pid>/environ` reads empty while its exe link, and then its command line, already name `sleep`, so a walk then names nothing, and the sweep row waits on its escaped process the same way.
Every row of the file has the directory's row bound (`rowWaits(libRowBoundMs)`, [`lib/row-waits.ts`](#librow-waitsts)), whatever the runner's command line, and its waits on the kernel, `untilExecDone` among them, run until 20 s before it, then fail naming what they waited for; no shorter span decides a wait, since a loaded devbox held an escaped process inside its exec for more than the 3 s a fixed wait gave it.
`listening_holders` names only this test process, the holder of the socket on `127.0.0.1:PORT`, while another process listens on `127.0.0.2` with the same port, and while one listens on `1.0.0.127` with it, where `IP_FREEBIND` lets a socket bind there (a host that refuses it skips that row by name).
Each of those two rows has the other process take a port the kernel chooses first and listens on `127.0.0.1` at that port after, so the collision it is about cannot stop its setup.
A port the kernel gives the other address can already be listening on `127.0.0.1`, which no order removes, since the box's processes share one network namespace: the row then takes a fresh port until its waits end, and past that fails naming each port `127.0.0.1` refused (`no port free on both … by the end of the row's waits`), with `listening_holders` not run.
Under a 512 KiB stack (ARG_MAX 128 KiB) and an environment measured to fill it ([`lib/arg-max-force.sh`](#libarg-max-forcesh)), where `find /proc/[0-9]*/cwd` fails with E2BIG, it still names the run's process, and `listening_holders` still names the test process holding a listening socket; the forms they replaced name none.
Where the kernel does not hold an exec to ARG_MAX, as gVisor does not, those two rows are skipped by that name (`argMaxForceHolds`, [`lib/arg-max-force.sh`](#libarg-max-forcesh)).
A `find` or a `grep` that a signal ends after part of its output makes `listening_holders` and `run_processes` exit 2, a run that has not marked itself has no processes to read, and an empty run directory names none (`marked_processes`, `procs_naming` and `names_dir` exit 2).
A marked process whose name holds a newline and a `) ` is still named and ended.
`stop_marked_processes` ends the marked processes, an escaped one too, and leaves a shell and a `tail -f` under the run's directory running, not stopped;
with a grace it gives each SIGTERM and the grace, then SIGKILLs only a survivor;
it signals no pid whose start time is not the one its walk read, which the row reads from a record of every signal the sweep sends (`kill` shadowed), and a sweep given the pid's own start fills that record;
and it ends a child a marked process started under `env -i`, which carries no mark, with or without a grace, also when the grace's SIGTERM ends the process that started it.
Every process a row signals, and every harness shell, runs in a process group of its own ([`lib/own-group.ts`](#libown-groupts)).

## lib/own-group.ts

`ownGroup(argv)` is `argv` run as the leader of a process group of its own inside the test runner's session, with the runner as its parent: a `perl` that calls `setpgrp(0, 0)` (setpgid) and then execs `argv`, so the pid `Bun.spawn` returns is `argv`'s own.
perl changes nothing else `argv` gets: no signal disposition and no environment variable.
A `python3` in its place ignored SIGPIPE and SIGXFSZ and, in a C locale, coerced `LC_CTYPE`, and its exec handed all three on, so a row ran with SIGPIPE ignored where the rigs do not.
A row that stops a process (SIGSTOP, through `stop_tree`, `freeze_if` or a sweep of [`lib/process-tree.sh`](#libprocess-treesh)) must not stop a member of the runner's own group: where that group is orphaned, as in a Legion pod, whose bash tool starts each command as the leader of a session of its own, gVisor sends SIGHUP and SIGCONT to an orphaned group with a stopped member whenever another member exits, and `bun test` dies of that SIGHUP without naming a row.
A Legion pod (`4.19.0-gvisor`) still did so when measured on 2026-11-18.
gVisor's commit 553528ee1034 (2026-10-07) sends them only when the group becomes orphaned, as Linux does: under runsc release-20260928.0 a stopped member of an orphaned group got SIGHUP when another member exited, and under release-20261012.0 and release-20261116.0 it did not.
A group whose parent, the runner, is in another group of the same session is not orphaned while the runner runs.
A session of its own (`setsid`, or `Bun.spawn`'s `detached`) is the wrong tool: its group is orphaned from the start.
`untilRunning(pid, program, end)` resolves once `pid` runs `program` (its `/proc/<pid>/exe`), and fails at `end`, the end of the row's waits ([`lib/row-waits.ts`](#librow-waitsts)), naming both and what the pid ran instead: a sweep row waits on it, since a sweep that stopped the perl before its `setpgrp` would stop a member of the runner's own group.
`untilExecDone(pid, program, end)` resolves once `pid` has finished its exec of `program` as far as a walk of the processes' environments reads it: its exe link names `program` and its `/proc/<pid>/environ` reads non-empty.
Linux names the program in the exe link before it lays out the environment, so a walk made after `untilRunning` alone can read an empty environment, name nothing, and leave the process running.
Each row of `lib/run-processes.test.ts` whose walk must name a marked process it started, and both `run_env_pids` rows of the skill-scenario rig, wait on it before the walk, and it fails at `end` as `untilRunning` does, naming the pid, what its exe link read and how many bytes its environment held.
`lib/own-group.test.ts` holds that a wrapped shell leads its own group under the runner and has the same traps, blocked and ignored signals and environment as a plain one, that `untilRunning` fails at the end it is given and not before, naming the pid, the program and what the pid runs, and that it looks once at an end that has passed.
It reads the ignored signals through the shell's own `trap -p` of each signal, and the blocked set through a perl the shell starts (`sigprocmask`; perl itself ignores SIGFPE, so its `%SIG` could not tell one it was handed), not `/proc/<pid>/status`, which a Legion pod's kernel writes no `Sig*` line to, and it fails where either shell's read prints no line.
It holds that `untilExecDone` resolves for a process whose environment reads, and that for a process whose environment reads empty, as one inside its exec does, it fails at the end it is given, naming what the exe link and the environment read.
`lib/run-processes.test.ts`, `lib/process-tree.test.ts`, `lib/leftovers.test.ts`, `lib/unread-proc.test.ts`, the skill-scenario rig's sweep rows and `packages/pi-legion/scripts/skill-scenarios/rig-isolation.test.ts` use `ownGroup`.
The `lib/` files gate those rows on perl with `hostGate` (`@legion/test-fixtures/host-tools`): a host without perl skips them by name outside CI and fails them by name under `GITHUB_ACTIONS`; the skill-scenario rig's rows skip by name where the host has no perl

## lib/row-waits.ts

The waits a test row of this directory makes on what the kernel does: a process to run a program, to exec, to end.
No fake clock drives the kernel, and a loaded host took more than 10 s to deliver a zombie (2026-11-20, 8 busy loops on two CPUs), so each wait ends on its event, never on a count of polls, and its one bound is the row's own.
Bun ends a row at its bound and names no wait, so each wait gives up `rowWaitMarginMs` (20 s) before that bound, naming what it waited for and what it saw instead.
`rowWaits(rowBoundMs)` makes `rowBoundMs` the bound of every row of the calling file (`setDefaultTimeout`), whatever the runner's command line, and marks each row's start (`beforeEach`): its `end()` is that start plus the bound less the margin, and its `secondsLeft()` the whole seconds from now to that end, which each shell a row starts sets [`until_true_deadline`](#librigsh) from, so every wait of the row, the shell's own polls included, shares one end.
`libRowBoundMs` is 200 s, the bound `bun run test:e2e-lib` gives every row: about twice the slowest row of the directory measured with 8 busy loops on its two CPUs (98.5 s).
`untilTrue(what, end, look)` polls `look` every 50 ms until it answers true, looks once more at `end` itself, as `until_true` does, and then fails naming `what` and `look`'s last answer; `untilGone(pid, what, end)` waits so for `pid` to end, a zombie counting as ended, and refuses at once a pid that names no process at all, which would read as gone.
`lib/row-waits.test.ts` holds each of those; `lib/process-tree.test.ts`, `lib/run-processes.test.ts`, `lib/unread-proc.test.ts`, `lib/leftovers.test.ts`, `lib/own-group.test.ts`, `lib/stage4b-role-kill.test.ts`, `lib/held-port.test.ts` and the skill-scenario rig's sweep rows wait through it

## lib/arg-max-force.sh

`arg_max_force ENTRY ROOM SCRATCH OLD_FORM` puts a test's shell under the force where a row proves that a walk of every process hands the proc root's `<pid>/ENTRY` entries to no program as its arguments.
The walk reads `proc_root`, a proc root of the row's own processes ([`lib/proc-root.ts`](#libproc-rootts)), never the host's `/proc`, so the row's time is its own.
A 512 KiB stack makes ARG_MAX 128 KiB, and an exported `PADDING` fills the environment to ROOM bytes short of the largest that still lets a program of no arguments start, measured there and then.
An exec handed every entry as an argument then fails with E2BIG, as one does unforced at about 80,000 processes, while an exec of a few arguments still starts.
A root whose entries together are under twice ROOM gets more first: entries of its own at pids above the kernel's `pid_max`, which no process can hold, each an empty `environ` and empty `fd` and `cwd` directories, counted in the shell and made with one `mkdir`; each padding of the measurement is built in the shell too (`printf -v`), so the force starts the same few programs however many entries it needs.
The control it must pass runs there too: OLD_FORM, the command line the walk replaced, fails with E2BIG, and a program of no arguments still starts; a force that is not in force, or a shell with no `proc_root`, exits naming why.
`lib/run-processes.test.ts` and the skill-scenario rig's `run_env_pids` row (`packages/pi-legion/scripts/skill-scenarios/rig.test.ts`) source it.
`lib/arg-max-force.ts`'s `argMaxForceHolds()` says whether the kernel holds that exec at all: an environment of two 100,000-byte variables under a 512 KiB stack must stop a program of no arguments, as Linux does; gVisor starts it, so there the force cannot be in force, and those rows are skipped by that name rather than failed or passed

## lib/proc-root.ts

A proc root of a test's own processes, for code under test that reads `${proc_root:-/proc}`: a directory holding a link to the real `/proc/<pid>` of each process the test names (`procRootOf`), so that code reads those processes' own files and signals their real pids, and its work is the test's processes rather than the host's.
The walks of every process read it: `procs_naming` (and so `run_processes`, `marked_processes`, the sweep and the skill-scenario rig's `run_env_pids`), `listening_holders`, `refuse_leftovers` and `lib/role-namespaces.sh`'s `role_kill_sh`.
A walk of the host's whole `/proc` held a row to the host's process count; on this devbox at 25,474 entries `refuse_leftovers` alone took 29 s.
Each row of `lib/run-processes.test.ts` walks a root of the processes it started and the test process, and its first row starts a marked process outside that root, which a walk that went back to the host's `/proc` would name.
A harness shell makes the same root for itself with one `ln -s` an entry, as `lib/unread-proc.test.ts`'s row for an agent's member that outlives its TERM does

## lib/process-tree.sh

How a live proof knows a process it started: by the pid it had when it started, read from what started it, and by the program the kernel records it runs (`/proc/<pid>/exe`), never by a walk of the machine's `/proc` for its name, its command line or its working directory.
On a devbox at load 469 one such walk of 29,613 entries took 504 s; every other Oh My Pi there runs under the same name, its own daemon broker child among them; an `omp_invocation`, a wrapper or `exec -a` gives `argv[0]` any name;
and an entry read through `tr | grep -q` under `pipefail` reads as absent whenever grep stops before tr has written the rest, which missed 2 to 4 reads in 100 of a devbox's own environment and every read of one with a mebibyte after the variable.
[`lib/rig.sh`](#librigsh) sources it, [`lib/leftovers.sh`](#libleftoverssh) sources it when no script has, and `packages/dispatch/e2e/acceptance/replace-blocks.sh` sources it on its own.
It needs nothing of its caller's.
Its walks of every process (`procs_naming`) read `${proc_root:-/proc}` ([`lib/proc-root.ts`](#libproc-rootts)) and hand the entries to `grep` through `xargs` in calls that fit ARG_MAX, and [`lib/rig.sh`](#librigsh)'s `listening_holders` and [`lib/leftovers.sh`](#libleftoverssh)'s `refuse_leftovers` hand them to `find` on stdin (`-files0-from -`), which needs GNU findutils 4.9 or later: on an older `find` (4.8, Ubuntu 22.04's) both always exit 2.
Both read their `find`'s stderr with `proc_walk_complaint ERRFILE PROC`, which prints its first line that is neither an entry of PROC this user may not read nor one whose process ended during the walk, and fails when there is none.
A walk or a read that cannot see the processes it reads says why and fails with 2, never reads as none: a proc root that lists no process, an `xargs` or a `find` a signal ended, an unreadable `/proc/net/tcp`, and a Linux `/proc` with no `self` (an empty tmpfs mounted there, `proc_unreadable`), where `proc_children`, `proc_descendants`, `stop_tree`, `kill_frozen`, `kill_held` and the sweep fail with 2.

```sh
. "$root/scripts/e2e/lib/process-tree.sh"     # sourced, never run
```

- `proc_parent PID`, `proc_group PID`, `proc_children PID`

  print PID's parent, its process group, and each of its children, one a line, from that process's own `/proc/PID/stat` (read whole and past its last `) `, since a command name may hold both and a newline) and every thread's `/proc/PID/task/*/children`.
  None reads every process of the machine, as procps-ng's `ps -p` and `pgrep -P` do: one `ps -o args= -p PID` opened `/proc/<pid>/stat` 12,564 times at about 13,000 processes.
  Each prints nothing, and succeeds, for a process that is gone, so a caller under `set -e` may assign its answer bare; a host with no `/proc` asks `ps` and `pgrep`, and `lib/process-tree.test.ts` holds the `ps` path to the same answers.
  [`signalable`](#libprocess-treesh), `stop_tree` (below), `stop_pid` (below), the skill-scenario rig's `stop_env_processes` and `replace-blocks.sh` (`proc_group`, for its own shell's group and its Dispatch instance's) use them.
  `proc_children` asks `pgrep` as well where a process's `task/<tid>/children` file is missing (a kernel built without `CONFIG_PROC_CHILDREN`), so `stop_tree` never leaves the children of such a process running, and fails with 2 on a `pgrep` that exits above 1 and on a `/proc` that cannot be read

- `proc_start PID`

  prints PID's start time, field 22 of `/proc/PID/stat`, which the kernel sets at the fork and exec keeps, and nothing for a process that is gone, a zombie included:
  a pid and its start name one process even once the kernel has given the pid to another

- `record_start PID`, `record_pid_file FILE VAR`, `stop_pid PID`, `signal_group PID SIGNAL`

  `record_start` records PID's start time in `started_at`, read where the run learns the pid (right after its `&`, or from its own pid file), and fails for a pid with no live process.
  `record_pid_file` reads the pid and start a process wrote of itself before it ran (`record_pid_sh`) into VAR and `started_at`, so a read made late, in a cleanup after the process ended, still holds the pid to that process's start; the broker walkthrough rig reads its helper's pid with it.
  `stop_pid` sends TERM, then KILL after 10 s, and `signal_group` sends SIGNAL to the group PID leads, each through `freeze_if` held to that recorded start, so a pid whose process ended and passed to another since gets no signal; a pid with no recorded start is named and left alone, and one recorded `gone`, whose process ended before its start was read, is left alone with no word.
  A leader that has gone takes its group's signal with it: a `signal_group` after `stop_pid` of the same leader sends nothing.
  The Envoy session-states `stop_agent` reads its agent's descendants while the agent is held stopped and ends each that outlives the TERM by its start (`kill_held`), since Claude Code's mid-run stop is followed by a `--resume` of the same session id; otherwise a member that outlived its leader is the run's sweep's (`stop_marked_processes`), which the Envoy session-states and clean-session-stop cleanups run.
  `lib/unread-proc.test.ts` holds `stop_pid` and `signal_group` with a start that is not the process's own where the host has perl, since `ownGroup`'s perl starts that process; a host without perl skips that row by name outside CI and fails it by name under `GITHUB_ACTIONS`.
  It also holds them with a pid recorded `gone`, `stop_agent` with a member that ignores TERM, and, where `sudo -n` can make a pid namespace whose `pid_max` is 2400, `stop_pid` with a daemon that ended and a stranger that took its pid.
  That row runs only on Linux 6.14 or later, where a pid namespace's `pid_max` is its own: on an older kernel the write would set the host's, so there it is skipped by that name outside CI and failed by name under `GITHUB_ACTIONS`; and the row fails if the host's `pid_max` ever moves across it, naming the value it read, the restore's exit status and stderr, and the value it reads after the restore

- `signalable PID`

  is whether PID can name one process the run started, refusing with a printed line 0 however spelled, 1, a negative or non-numeric value, the calling shell and its process group's leader

- `stop_tree PID [PARENT]`, `proc_descendants PID [START]`, `kill_frozen PID`, `kill_held DIR NAME…`

  `stop_tree` stops a background loop with every process under it:
  it freezes the loop, stops each child the same way, then kills the loop, so the `kubectl`, `jq` or `sleep` the loop was waiting on goes with it.
  It signals a pid only while its parent is PARENT (default the calling shell), so a pid the watcher left and another process reused is never hit, and refuses the same pids `stop_pid` does:
  `kill -STOP 0` would freeze the whole driver and a later `kill -KILL 0` end it.
  It and the refusal read only the `/proc` entries of the processes they ask about (`proc_parent`, `proc_group` and `proc_children`), never every process of the machine as `ps -p` and `pgrep -P` do.
  Stage 3's and Stage 4b's watchers are stopped with it.
  `proc_descendants` prints `PID START` for every process below PID, each parent held to its process and not to its pid: with START, the parent's start must read START before its children are read and again after each child's parent check, and each child, taken only while its parent is that pid and its start reads the same before and after the check, has its own children walked held to its start; so a stranger that took a reaped pid under a running parent, and the stranger's children, are left out.
  `kill_frozen` ends a process a caller has stopped and held to its start and its mark (`freeze_if … STOP`) with every process under it, each child through `stop_tree` held to it as the parent, without reading its own parent again: a parent that exits after the freeze cannot leave it stopped and alive.
  `kill_held` reads `PID START` lines on stdin and ends each through `freeze_if … STOP` and `kill_frozen` while it is still that process and still carries one of the NAMEs under DIR.
  The run's sweep and the skill-scenario rig's `stop_env_processes` end their walks' processes with it, the one copy of that loop

- `incarnation_pid INCARNATION`

  prints the pid of a tmux claim's locator incarnation `<pid>:<start ticks>` while that pid is still the process that started at those ticks, and refuses a malformed incarnation, an ended process and a reused pid.
  Every rig that reads a pane from a claim's locator reads it through this, never through the pid before the colon alone

- `freeze_if PID START SIGNAL [CHECK…]`

  reads PID's start and runs `CHECK… PID` before it sends anything, and sends nothing to a pid that fails either; then it stops PID, reads both again, sends SIGNAL, and thaws it after any signal but KILL and STOP.
  On a mismatch at the second read it thaws PID only when its own SIGSTOP stopped it: a process that was stopped already stays stopped.
  A stopped process cannot end and hand its pid to another between the check and the signal

- `env_of PID NAME`, `env_has PID NAME`, `env_length PID NAME`, `process_args PID ARRAY`

  read PID's environment or command line whole, in the calling shell, with no pipe between the read and the check: `env_of` prints every value of NAME, `env_has` is 0 when NAME is there, 1 when it is not and 2 when the environment cannot be read, so an absence holds only on 1, and `env_length` prints the length of NAME's value (0 when absent), so a check of a secret never holds its value in a variable.
  Each reader of an environment turns xtrace off for itself, so a run under `bash -x` writes no value of it into its transcript

- `environ_laid_out PID`

  succeeds once PID's environment holds a variable.
  Linux names the program an exec starts in `/proc/<pid>/exe` before it lays out that program's arguments and environment: the command line reads empty until the environment's bounds are first set, and the environment until its end is, so `env_of`, `env_has` and `env_length` answer 2 there for a process that will run with a full environment.
  A caller that found PID by the program it runs (`launched`, a wait on `/proc/<pid>/exe`) waits on this before it reads the environment, as the Stage 3 pane watchers do: an Oh My Pi found in that window is read again at the next poll, not counted as a violation.
  It fails, too, for a process that has gone and for one started with an empty environment

- `names_dir DIR NAME… PID`, `procs_naming DIR NAME…`

  are whether PID's environment gives one of the NAMEs the value DIR or a path under it, and `PID START` for every process whose environment does, read from every process of the machine (one `grep` per `xargs` batch, then each match read whole), failing with 2 when the walk could not read the machine.
  Both refuse an empty DIR with 2: `NAME=` followed by any absolute path would match it

- `marked_processes DIR`, `stop_marked_processes DIR [GRACE]`

  are a stage proof's run's own processes and its sweep: each process that carries `LEGION_E2E_RUN=DIR`, which the run exports after its transcript starts, or the `XDG_CONFIG_HOME` under DIR that a daemon pane carries, its environment built from the daemon's allow-list (`paneEnvAllowList`, `packages/daemon/internal/runtime/tmux/environment.go`).
  `marked_processes` refuses an empty DIR and a run that has not marked itself.
  `stop_marked_processes` stops each through `freeze_if`, so a pid that passed to another process since gets no signal, and then ends it with everything under it (`kill_frozen`), so a child that cleared its environment goes with it; with GRACE it gives each SIGTERM and GRACE seconds first, and what each had started, its children read while it was stopped for the TERM and theirs under running parents, each parent held to its start (`proc_descendants`), is ended by its own start time if it outlives the process that started it.
  Every stage proof's sweep is this one, and a start that clears its environment (`env -i`) names `LEGION_E2E_RUN` itself.
  A fork of the driver that execs nothing, a background subshell or function such as a `pod_shape_watcher`, carries the driver's environment from the driver's own exec, without the mark, so no sweep sees it: each is stopped by the pid it had when it started (the list is in `run_marks`'s comment)

- `proc_describe PID…`

  prints one line for each PID that runs, with its parent, process group, session, start time (from `/proc/stat`'s `btime`) and command line, the fields of `ps -o pid,ppid,pgid,sid,lstart,args -p`, and nothing for one that has ended.
  The parked-decision proof's cleanup wait names each survivor with it when it fails

- `record_pid_sh`

  the POSIX sh a tmux pane's command runs as `sh -c "$record_pid_sh" record-pid FILE COMMAND…`:
  it writes its own pid and start time to FILE through a rename and execs COMMAND, so FILE names COMMAND's own process.
  The controller, parked-decision and Stage 4b proofs start each `legion controller start` this way, and the Dispatch user-turn proof its session's Oh My Pi

- `recorded_pid FILE EXE`

  prints the pid FILE names while that very process runs EXE (its `/proc/<pid>/exe`): it fails before FILE is written, once the process has ended, and for a pid the kernel has since given to another process, of EXE or not, whose start time is not the one FILE holds

- `launched PID EXE…`

  prints the one process below PID that runs one of the EXEs, going below no process that does: below a pane, the agent past its `sh -c`, its `legion worker-shim` and the `mise x` that execs, whatever helper the shim runs beside it (agent-secrets' keygen and renew).
  It refuses none and more than one, naming them, and on none it names each process it passed and the program it runs.
  The controller, Stage 2, Stage 3, the 4b.13b acceptance, the Claude Code backend and the clean-session-stop proofs find their agents with it

- `child_of PID`

  prints PID's one child, refusing none and more than one

- `child_running PID EXE`

  prints the one child of PID itself that runs EXE, refusing none and more than one:
  a pane's `legion worker-shim` is its process's child that runs the run's legion, and a Claude Code pane's `legion claude-bridge` is that shim's.
  The Claude Code backend proof reads a pane's backend this way before it looks for the agent, so an Oh My Pi that Claude Code runs as a tool is never taken for the agent.
  It takes Claude Code as the bridge's one child once that child runs the program the run's `claude` ends in (its own path when it is the program itself, else the first `claude` on PATH that is, which a devbox's dotfiles wrapper hands the call to), never while it is the bridge's own fork or the interpreter of any wrapper on the way

- `native_program FILE`

  prints FILE's real path, and refuses a script (`#!`) and a mise shim: a script's process runs its interpreter and a mise shim execs the version mise picks, so no process runs either by the kernel's record.
  `launched`, `child_running` and `omp_program` take their programs through it.
  The clean-session-stop proof refuses an Oh My Pi named in `LEGION_E2E_OMP_PATH` that is either, and with it unset takes the first `omp` on PATH that is neither, as a devbox's own omp wrapper takes the first `omp` on PATH that is no wrapper

- `first_native NAME`

  prints the first `NAME` on PATH that `native_program` takes, each `type -ap` line a whole path, spaces and all, and fails naming each candidate it passed.
  The clean-session-stop proof's default Oh My Pi and the Claude Code backend proof's Claude Code for a wrapper `claude` are found with it

- `omp_program PIN`

  prints the program a Legion process this shell starts runs for `omp_invocation: mise x PIN -- omp`: `LEGION_OMP_PATH`'s real path when it is set, since it outranks the invocation, and PIN's own `bin/omp` otherwise

`lib/process-tree.test.ts` (`bun test scripts/e2e/lib`) runs each against processes it starts, under an `ERR` trap that prints:
the pid file names the process the command execs into and nothing once it ends; a pid running another program, and one of the same program with another start time, are refused;
`launched` finds a program below `bash` and `sh -c`, and beside a helper child of its parent, which `child_of` refuses as two children, and refuses two matches, none, and a tree where only another program runs;
and the processes of the rows that start a line or a helper are gone when they end;
and `first_native` takes the first program itself on PATH, in a directory whose name holds a space, past a script and a mise shim.
Its process-scan rows put a `ps`, `pgrep` and `pkill` on `PATH` that log each call and run nothing: `signalable` refuses the calling shell and, asked from a child shell that does not lead its group, that group's leader, `stop_tree` leaves a process whose parent is not the one it is given and then ends a parent and its two children, the cleanup wait's failure names each survivor that runs with its command line and none that has ended, and none of them starts any of the three.
Where `strace` is on the host, a traced row holds that they open no other process's `/proc` entry, list no directory but the asked processes' `task` directories, and read no other `/proc` file than `/proc/stat` and bash's own `/proc/self/maps`; against the helpers before them each row fails.
`lib/claude-backend-guards.test.ts` finds a pane's Claude Code under its bridge when its path holds a space and when it runs under another name, which the lookup by `argv[0]` before it did not;
answers nothing while the bridge's child is still the bridge's own fork, the first wrapper of a chain of two (bash) or the second (sh), and then names the program the chain ends in;
and takes a pane's Claude Code for its agent where that Claude Code, under another name, runs an Oh My Pi below itself, an Oh My Pi the lookup before it took for the agent

## lib/nats-image.sh

Sets `nats_image` to the NATS server image every live proof that starts its own server runs: `testnats.HubImage`, the constant `packages/envoy/internal/testnats/nats.go` declares, which is the hub's `nats:2.15.1-alpine` (`.github/ci-images.yaml`).
The listener and the Legion daemon refuse a nats-server below the floor `packages/envoy/natsversion` holds, every 2.10 among them, so a proof on any older image never brings its stack up; reading the Go tests' own constant keeps the two from drifting.
Needs `$root`; ends the script when it cannot read the constant, and says so on stderr under `set -e` too.
Stage 2, Stage 3, both Claude backend proofs, the controller-start, user-turns, parked-decision and verifiers proofs, the operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it.
`lib/nats-image.test.ts` scans every tracked shell script, and holds each one with a `docker run` line that passes `-js` to starting `"$nats_image"` and sourcing this helper; the drivers above are a floor under that scan.
It also scans every tracked text file but dated plans and changelogs for the nats-server module's path followed by `@` and a version, in any command (`go install`, `go run`, `go get`), a literal version or `@$name` with a literal `name=<version>` in the same file, and fails on any version the floor refuses.
It holds no copy of the floor: it builds `packages/envoy/natsversion/cmd/natsfloor` once and asks it, so the verdict is `natsversion.Refusal`'s, the rule the listener and the daemon refuse a server by, and so it needs `go` on `PATH`.
It does not see a `docker run` continued over lines, `podman` or a launcher that is not a shell script, an `export name=` or `${name:-<version>}` assignment, or a version set in another file the script sources; none is used in the tree.

## lib/omp-home.sh

The run's own `HOME` for Oh My Pi, so a stage proof's isolated profile lives in its work directory and the operator's `~/.omp/profiles` is never written or deleted.
Stage 4b's controller, the operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it, and so do the two model-route libraries ([`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) and [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)) for `omp_setup_wizard_off`.

```bash
. "$root/scripts/e2e/lib/omp-home.sh"     # sourced, never run
make_omp_home "$work/omp-home"
omp_setup_wizard_off "$work/omp-home/.omp/profiles/$profile/agent/config.yml"
env "${omp_session_unsets[@]}" HOME="$work/omp-home" OMP_PROFILE="$profile" "$work/legion" controller start --config "$work/controller.yaml"
```

Oh My Pi places a profile under its config root: `os.homedir()/.omp/profiles/<name>` (`getProfileConfigRoot`, `@oh-my-pi/pi-utils` `dirs.ts`), or `profiles/<name>` under the directory `OMP_CONFIG_ROOT` names, which the pinned build reads and which the driver's own shell is taken not to set.
`XDG_DATA_HOME` moves only a named profile's data, and only once `$XDG_DATA_HOME/omp/profiles/<name>` exists, so the profile's `agent/models.yml` and `config.yml` would stay in the operator's home;
`PI_CONFIG_DIR` and `OMP_CONFIG_ROOT` reach no pane, since neither daemon's pane allow-list carries them.
So the driver runs every Oh My Pi process of the run under `HOME=<dir>`:
the daemon, and through the pane allow-list every pane, the controller, and each `omp` the libs run (`--home`).

`make_omp_home DIR` creates `DIR/.omp` and links `DIR/.omp/natives` to the operator's native module cache ([The natives download](#the-natives-download)), so the run downloads nothing and removing `DIR` removes the link, never the cache.
`omp_natives_dir` prints that cache's path: `$XDG_CACHE_HOME/omp/natives` when `XDG_CACHE_HOME` is set and `$XDG_CACHE_HOME/omp` exists, else `$HOME/.omp/natives`.
`make_omp_home` and the four scripts that link a home of their own (`clean-session-stop-tmux.sh`, `dispatch-session-settings.sh`, `envoy-session-delivery.sh` and `envoy-session-states.sh`) all link to what it prints, and `lib/omp-home.test.ts` holds its rows.
A second call on the same `DIR` replaces the link rather than writing one inside the cache through it (`ln -sfT`), and a real directory at `DIR/.omp/natives` fails the call.
It first exports `MISE_DATA_DIR` and `XDG_CONFIG_HOME` as the operator's own, the paths each already resolves to, so what the daemon itself runs under `DIR` finds what it did under the operator's `HOME`:
`mise` the same pinned Oh My Pi, `secrets` its secretsd config (the daemon resolves `provider_keys` with it), gh and jj their config.
Panes are unaffected, since the daemon moves their four XDG base directories under `<state_dir>/home` (LEGION-206 P1).

jj reads a leading `~/` in a config value against `HOME`, which is `DIR` once the daemon runs.
An operator's `signing.key = "~/.ssh/<key>.pub"` would then name a key inside `DIR`, where there is none.
With `signing.behavior = "own"`, the first commit of every workspace clone the daemon makes is authored by the operator, so it fails to sign, and no pane ever starts:
the daemon log shows each provision failing with `Couldn't load public key <dir>/.ssh/...`, and the run fails `panes-pinned-to-the-rig-before-any-agent-turn` waiting for the architect to register.
So `make_omp_home` pins every `~/` value of the operator's jj config, in `DIR/.jjconfig-operator-paths.toml`, to the path it names under the operator's `HOME`.
It exports `JJ_CONFIG` as the operator's own config files (`jj config path --user`, which names jj's default files when `JJ_CONFIG` is unset), with that overlay last, so the daemon's jj signs as the operator's does.
A second call leaves its own overlay out when it reads the operator's config.
A `~/` value it cannot pin, inside an array or a table or under a quoted key, fails the call, naming the key.
Panes commit as their App's identity (`JJ_USER` and `JJ_EMAIL`), which `"own"` never signs.

A proof's panes and controller therefore see none of the operator's `~/.gitconfig`, `~/.claude`, `~/.codex` or `~/.aws`, which is what a Sandbox pod sees.
The gateway key command alone runs under the operator's `HOME` ([`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)).

`omp_setup_wizard_off FILE` appends `startup.setupWizard: false` to `FILE`, the `agent/config.yml` of a profile the run writes, and every writer of a profile that an interactive Oh My Pi opens calls it: the two model-route libraries.
An interactive Oh My Pi in a terminal, such as the one `legion controller start` runs in a tmux pane, opens its first-run setup wizard (`Setup step 1 of 5`, `Sign in to your providers`) while the profile's `setupVersion` is below the build's `CURRENT_SETUP_VERSION`, and on a fresh profile the wizard blocks the session's first command and normal editor interaction (`runInteractiveMode` in `packages/coding-agent/src/main.ts` and `selectSetupScenes` in `packages/tui/src/setup/wizard.ts`, at the pin).
`startup.setupWizard: false` shuts the wizard whatever setup version the build counts to; an Oh My Pi in `--mode rpc`, as every daemon pane runs, never opens it.
A named profile's own settings file is its `agent/config.yml`, and it inherits no other `config.yml` of the home (`getProfileConfigRoot`, `@oh-my-pi/pi-utils` `dirs.ts`).
Only the working directory's project settings and `PI_CONFIG_FILES` overlays merge over it, so each profile the run writes carries the line itself.
`lib/omp-home.test.ts` reads back, as one YAML document, what `omp_setup_wizard_off` writes, and each model-route library's own test reads `startup.setupWizard` from the `config.yml` it writes.

`omp_session_unsets` is the one list of the operator's own Oh My Pi session variables that no Oh My Pi a rig starts from that session may inherit, as `env` options:
`-u OMP_SESSION_ID -u OMPCODE -u PI_CONFIG_FILES -u ENVOY_NATS_URL -u LEGION_OMP_PATH -u OMP_SESSION_EXCLUSIVE`.
They are that session's id, the mark Oh My Pi puts on the shells its bash tool spawns, its settings overlays (laid over every profile Oh My Pi opens), the NATS its Envoy plugin dials, the Oh My Pi binary that `legion controller start` and the daemon would run in place of `omp_invocation`, and the variable the runtime sets to `1` in a pane or pod that resumes a recorded Oh My Pi session, under which an Oh My Pi a rig resumes (`--continue`) exits rather than moving where another live process holds the session, and which `legion controller start` also drops from what it inherits.
`legion controller start` hands Oh My Pi its caller's environment, so `stage4b-sandbox-tree.sh`, the rig that runs it from the operator's shell, puts the list in front of each launch: `env "${omp_session_unsets[@]}" …` in an argv, and `env ${omp_session_unsets[*]} …` in a pane's shell command.

## lib/leftovers.sh

A driver that dies with no chance to clean up (SIGKILL, a crashed host) leaves its daemon, listener, agents and containers running.
`refuse_leftovers PREFIX` is how the next run of the same stage notices:
Stage 2 (`legion-e2e2`), Stage 3 (`legion-e2e3`), Stage 4b (`legion-e2e4b`) and the controller proof (`legion-e2e-controller`) run it before they start anything.

```sh
. "$root/scripts/e2e/lib/leftovers.sh"     # sourced, never run
refuse_leftovers legion-e2e3
```

Everything a run starts carries its driver's pid:
each container is named `<prefix>-<role>-<pid>`, and every process of the run holds its work directory, `/tmp/<prefix>.<pid>.<random>`, in its argv, its working directory (an agent) or its environment (a bridge handed the run's state directories).
The check fails, through the caller's `fail`, naming each container and process whose driver is no longer alive and the command that removes it (`docker rm -f -v <name>`, `kill <pid>`).
A driver counts as alive only while its pid is a live, non-zombie process that started no later than the container or process it would own, since pids are reused.
Only processes in the caller's own pid namespace are read, since a pid means nothing across namespaces (an agent box's run is its own).
What a live run started is left alone, since Stages 2 and 3 take no lock and two lanes may run one at once.
It reads `${proc_root:-/proc}` (a test points `proc_root` at a proc root of its own, [`lib/proc-root.ts`](#libproc-rootts)), each process's command line and environment in the shell itself and the working directories of the processes neither names a run in through one `find`, so it starts no program for each process.
A proc root that lists no process, and a `find` that failed, that a signal ended or that is too old for `-files0-from`, are reported through `fail`, naming them, with 2; a working directory of another user's process, or of one that ended during the walk, is no complaint ([`proc_walk_complaint`](#libprocess-treesh)).
`lib/leftovers.test.ts` holds each, and the reading of each of the three places a process names its run

## lib/workflow.sh

The vocabulary of a stage proof that drives Dispatch issues through the Go daemon's workflow with real agents:
Dispatch, the daemon's state, each phase's worker, the smoke repository's pull request under the proof human, the handoffs the daemon accepted, the notices, and the negative controls.
Stage 3, Stage 4b, the 4b.13b acceptance and the Claude Code backend proof source it after [`lib/rig.sh`](#librigsh).

```sh
. "$root/scripts/e2e/lib/workflow.sh"     # sourced, never run
```

The caller sets `work` (holding `legion`, `legion.yaml`, `operator-token` (the bearer `claims_list` presents to `legion claims list`), `dispatch-auth-header` and `dispatch-human-header`, the last two written by the caller or by `write_dispatch_header`), `evidence`, `project` (the Dispatch project;
the daemon writes as `legion-daemon:<project>`), `repo`, `dispatch_base`, `dispatch_actor` (the session every proof-human write names as its actor, or empty), `dispatch_token_file` (the file holding the agents' Dispatch bearer, which `write_dispatch_header` reads:
Stage 4b's `LEGION_E2E_DISPATCH_TOKEN_FILE`), `dispatch_default_assignee` (the email of the person a project `ensure_project` creates names as its default assignee, somebody who has signed in to that Dispatch:
Stage 4b's `LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE`), `pg_container` (the daemon's Postgres), and, once they exist, `pr_number` and `smoke_file` (the one product file the pull request's first implementation changed).
It defines `note`, `pass` and `fail`, `scrub` (the filter that hides the run's private hosts and its default assignee in what it prints, which only a caller of `ensure_project` needs), and the runtime seam, the only reads that depend on where an agent runs:

| seam | the caller's definition |
| :--- | :--- |
| `assert_claim_endpoints ISSUE ROLE` | fails the check when the claim's process could reach a service outside the rig; every instruction runs it first |
| `claim_session_text ISSUE ROLE` | prints the claim's session file, and fails when there is none |
| `workspace_jj ISSUE ARGS…` | runs `jj ARGS…` in the issue's workspace |

`new_issue TITLE [PARENT] [SPEC]` creates each issue a proof drives.
A root carries the Dispatch label `legion`, which hands it to the Go daemon (the daemon admits no root without it), and `SPEC` as its primary document, `smoke_spec` when `SPEC` is omitted.
A child carries neither, since it runs under its root's tree.

`write_dispatch_header` writes the two header files from `dispatch_token_file`;
Stage 4b's `prerequisites` calls it first, before the lock, and `read_bearers` calls it again for the run proper.
`ensure_project` creates `project` as a proof-human write, naming `dispatch_actor` and, as `default_assignee`, `dispatch_default_assignee`, since the agents' bearer acts for nobody and Dispatch refuses its create naming no person (400 `INVALID_PROJECT`) before it reads the key:
it fails the check before any call when `dispatch_default_assignee` is unset, 201 and 409 `PROJECT_EXISTS` both leave the project ready, any other status fails the check naming the status and the body through `scrub`, and a failed connection fails it in one line naming curl's error.
`400 ASSIGNEE_NOT_ALLOWED` names the email it refused as the operator spelled it, Go-quoted (`%q`) inside a JSON body, which escapes `\` and `"` and writes `&`, `<` and `>` as `\u0026`, `\u003c` and `\u003e`.
Stage 4b's `scrub` replaces that email, in any case, with `<LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE>` in each of those spellings and as written.
`dispatch_human METHOD PATH [BODY]` is every proof-human write, over `dispatch-human-header`;
`dispatch_agent METHOD PATH BODY` is a write in an agent's name over `dispatch-auth-header`, the agents' bearer, whose body gains the stand-in session `stage3-architect-stand-in` as its `actor` (a bearer caller must name one;
the stand-in holds no claim), for a proof step whose author must be a session, such as the decision block Stage 3 inserts into the spec as its architect would.
`lib/ensure-project.test.ts` drives `write_dispatch_header`, `ensure_project` and `dispatch_agent` against a fake `curl`: among its rows, `ensure_project` refuses an unset `LEGION_E2E_DISPATCH_DEFAULT_ASSIGNEE` before any call and prints a refusal's body through `scrub`, and Stage 4b's own `scrub`, taken from its text, prints a refusal naming the person in the operator's spelling with the variable's name instead.
It also holds Stage 4b's refusal of each development switch above the `ensure_project` call that makes that first write.

`require_proof_human` is the proof human's precondition, which every stage proof that writes to GitHub as the proof human runs in `prerequisites` before its first `gh` call.
It asks the devbox `gh` which account it acts as, through GraphQL's `viewer` with `GH_REPO` naming `repo` (the owner the dotfiles shim routes by):
an App installation token answers `viewer` with the App's bot login, where REST's `GET /user` refuses one (403, "Resource not accessible by integration").
Unless the answer is `sjawhar-agent[bot]` it fails the check in one line:
the account it found ("no account" when `gh` gave none, and why when it gave no answer within the probe's 60 s), the requirement (the operator's own Oh My Pi session, not a Legion pane, with no personal `GH_TOKEN` in its environment), and whatever `gh` wrote to stderr, where the shim names an inherited `GH_TOKEN`.
Stage 4b's GitHub teardown (`remove_run_branches`) returns without a `gh` call unless the check passed.
`lib/proof-human.test.ts` drives the check against a fake `gh` (`bun test scripts/e2e/lib`, which CI runs).

`read_app_logins` proves the run's two role Apps against GitHub and reads the bot login of each, as GitHub names it today, and every check that names an App compares with it:
no script carries an App's name or id, so an App renamed on GitHub changes what the run reads and no line of it, and a name another App takes over later is never mistaken for Legion's.
It runs [`check_github_apps`](#libgithub-appssh) over the run's `$work/github-apps.yaml`, whose `lib/app-logins.ts` runs each App's one credential command as the daemon runs that one (`sh -c`, stdin closed, the NATS seed variables dropped; for the implement App's `github_apps.implement.token_command` the owner, repositories and read-only flag set empty, and for the review App's `github_apps.review.private_key_command` none of those three touched, since the daemon sets none of them for a key command), reads the bot login from GraphQL's viewer under an installation token of the App — the first of the release the token command printed, or the one the key mints below — and reads the App's id and permissions from `GET /apps/<slug>` under the same token, so the login is `<slug>[bot]`, the one the daemon reads at boot for the identity each role commits, pushes and reviews as.
The review App's key stays in that process: it signs an RS256 App JWT there, `GET /app/installations` names an installation of the App under that JWT, and `POST /app/installations/<id>/access_tokens` mints the token the two observations above are made with, so the key path proves at least what the token path proves.
The two Apps resolving to one login fail it, as the daemon refuses at boot, and so does a read of either App whose credential command fails, whose release holds no live installation token, whose key signs no App JWT GitHub mints a token for, whose viewer is no App's bot, or whose answer names another App id or lacks the write permission the role's work needs, the run failing with the reason the helper names by the App's role and id:
a GitHub that never answered, an answer that is not 2xx (GitHub's 401 for a token it does not take), an answer naming another id (both ids named, never a token), or one without the role's permission (which refuses the two Apps configured the other way round).
A stage proof calls it once in `prerequisites`, after `require_app_inputs` and `write_github_apps` and before its first write anywhere and any check that needs a login.
`role_app ROLE` then prints the login of the App the role acts as (the implement App's for the implementer and the merger, the review App's for every other role, the controller's included), as REST and git name it, and `role_app_slug ROLE` the bare slug GraphQL names the bot by;
either fails, saying so, when `read_app_logins` has not run.
`lib/app-logins.test.ts` runs the helper, and `read_app_logins` over it, against a stand-in GitHub, `lib/github-apps.test.ts` runs the input checks over the same stand-in, and `lib/reviewer-thread.test.ts` drives `reviewer_thread` with the logins set.

`clean_smoke_main` is the cleanup inside Stage 4b's `done`:
one fixture pull request, on the branch `proof/clean-main-<project, lowercased>`, that removes the handoffs and retro learnings earlier proof merges left on the smoke `main`.
Stage 4b's project is `LEGSMOKE` in every run, so the branch's name alone cannot tell the run's own from one an earlier run left.
The run records the branch as its own (`smoke_cleanup_branch`) once it has read that no such branch exists (`smoke_branch_state`, through `matching-refs`, which answers an absent branch with an empty list), just before it makes it, and empties the record once the merge has deleted it;
it fails, naming the branch, when one is already there.
`close_smoke_cleanup` is Stage 4b's teardown of a run that stopped in between (`remove_run_branches`):
it closes each open pull request whose branch is exactly the recorded one, with a comment naming the run's script, project and pid, deletes the branch, prints one line per pull request (its URL, and gh's reason when the close failed) and for the branch, and returns 1 when the pull request may still be open or the branch remains.
Without a record it makes no `gh` call.
`lib/smoke-cleanup.test.ts` drives that teardown against a fake `gh`.

Every wait for an issue to reach one phase is `wait_for_phase ISSUE PHASE [SECONDS]`:
`phase_seconds` (600 s, the proof's budget for an agent's turn), unless the phase's worker runs a whole loop and the caller passes its own bound:
a correction round, the retro, and planning, whose planner runs its gap analyst and its plan-review rounds, which have no limit, before its handoff (Stage 4b's `plan_seconds`, 2700 s).
`round_correction_pushed ROUND` accepts the round's line only as an addition in `smoke_file`'s patch, never in a notes file that quotes it.

With the design gate armed (`gates.design: root-issues`), a root whose architect registers a closed gate while no worker of its tree runs waits on a person.
`architect_registers_gate ISSUE LABEL` waits for the root's architect to register the gate on its own, naming the issue's one primary artifact, and `await_root_resume ISSUE LABEL [SECONDS]` waits for the root to resume out of `awaiting_person` with its wait cleared and its architect live, within `SECONDS` (`phase_seconds` by default).
A timeout in the resume prints the root's phase, slot, `waitingOn` and architect state and the admission state.
`wait_for_architect ISSUE` and so `architect_registers_gate` require that architect to remain live even after the root's wait began.

The handoff checks read the daemon's phase record (the `phases` table joined to `issues`, and the same row as `legion state --json` shows it under `.workers[ROLE]`), not the ids of the facts it processed, so they hold whatever format a handoff event id takes.
A role's completion of a file-backed phase (planning, implementing, testing, reviewing) names the Dispatch handoff record it wrote with `dispatch handoff-write` (`handoffRecord`:
its id and version) and the head that record's body names under `head` (`handoff_commit`:
the head the work it reports was done against, which for the implementer in implementing the `legion` tool holds to be the commit the workspace stands on, pushed to `legion/<issue>@origin`, and for retro and the merger the commit the workspace stands on).
The daemon empties both when a transition starts that role on a new phase (`clearHandoff`, `packages/daemon/internal/workflow/effects.go`);
the implementer's `rounds` counts its returns to implementing.
Read right after the transition a completion caused, a role's handoff is that phase's own:
`assert_round_handoff ISSUE ROUND` (testing reached on the implementer's completion of that round;
in the default steps, implementing moves to testing only on it), `assert_handoff_record ISSUE ROLE PHASE ROUND` (Dispatch's `GET /api/v1/handoffs/<id>` holds the record as the issue's handoff of the role's word
— `plan`, `implement`, `test`, `review` — at the version named, written by the session the role's claim registered;
for the implementer, its commit is authored and committed by its own App, read with `workspace_jj`), `assert_review_of_head ISSUE ROUND STATE` (the reviewer's newest review of that state names the pull request's head the daemon records:
the reviewer pushes nothing) and `pull_request_legion_only_commits` (each commit of the proof's pull request that changes only `.legion/`, of which a run makes none).

The production check after the close is no phase, and it is opened only where the project's `production_check` names the role that works it (`off` opens none; `tester` is the key's other word and its default):
a look's report is that role's `handoff_complete` with a verdict and no commit, moves no phase and writes no handoff, so it is read from `legion state
--json`'s `.issues[KEY].check` (`repo`, `pullRequest`, `mergeCommit`, `openedAt`, `role`, `looks`, `lookOpen`, `lastWake{kind, detail, at}`, `nextWakeAt`, `last`), present while the check is open and omitted once it closed.
`nextWakeAt` is when the next look is due: the moment a pending report's `wake_at` named, the retry of a look nobody reported, or the check's own bound where neither stands.
`check_open ISSUE` (the check is open), `check_opened_on ISSUE MERGE` (open on the merge commit `MERGE` at its first look, woken by the merge), `check_look_reported ISSUE N` (look `N` reported and the check still open, which only a `pending` before the last look leaves:
a pass or fail closes it), `check_closed ISSUE` (the state omits the check and the issue is `done`), `last_look_started ISSUE` (a look open, woken by the bound and `last`, whatever its number, or the check closed since, so a read after the fact is not failed by an agent that reported the last look first), `last_look_logged ISSUE` (the daemon log's `workflow:
production check look started` for the look the bound started as `last`, with no number of its own), `check_wake_past_bound ISSUE N` (the daemon log's `workflow:
production check names no wake: it falls at or past the check's bound` for look `N`, the wake that names no look of its own) and `check_closed_as ISSUE OUTCOME` (the daemon log's `workflow:
production check closed` for the issue with `recorded`, `defect` or `not_run`) are each a predicate a wait polls or an assertion reads.
Beside them, `claims_list` reads `legion claims list --json` over the operator bearer, `issue_claim_states ISSUE` prints each claim's role and state, `claim_pending_phase ISSUE
ROLE` the phase of the task the claim holds (how `accepting` is shown to start no worker:
the implementer holds no retro task), `claim_states_are ISSUE ROLE STATES OTHERS` holds the issue's six claims to `ROLE` in one of the states `STATES` names and every other claim in one of `OTHERS` (at a root's close, which lingers its tree: the checking role live at a look, `suspended` between looks, `retired` once the check closed, beside five `suspended`; an empty `ROLE` spares none, which is how an `off` project's close of a root leaves the six, and a child's close retires them), and `phase_change_logged ISSUE FROM TO TRIGGER` finds the daemon log's `workflow: phase
changed` line for a move (`sign_off`, `pull_request_merged`).

## lib/github-apps.sh

Legion's two role Apps as a live proof takes them, sourced by `lib/workflow.sh` (so by every stage proof that sources it) and by Stage 4a directly.
Each App is an id and one credential, which operator inputs give:
the implement App's credential is the name of a secrets broker profile of that App's github-app secret, and the review App's is a command that prints that App's private key.

Each item below names an input, then what it names.

- `LEGION_E2E_IMPLEMENT_APP_ID`, `LEGION_E2E_REVIEW_APP_ID`

  the App's numeric id

- `LEGION_E2E_IMPLEMENT_APP_SECRET`

  the profile of the implement App's github-app secret that `agent-secrets` releases that App's installation tokens from, as `{"installations":{"<login>":{"installation_id":…,"token":"ghs_…","expires_at":…}}}`;
  the broker's profiles file declares it and its read profile, the same name with `_READ` after it, each with `"value": "installations"` (`docs/deployment.md` gives the two)

- `LEGION_E2E_REVIEW_APP_KEY_COMMAND`

  shell text that prints the review App's PEM private key on stdout, which the run runs once, on the driver, in the operator's own environment, and the daemon never runs.
  It may therefore read the operator's `HOME`, their own gcloud or kubectl configuration and any variable of their shell:
  it is their command, run where they ran the script.
  What it prints goes to the run's own `review/key.pem`, mode 0600 in a directory of mode 0700, and the review App's `private_key_command` is `cat -- '<that file>'`, the shape a Legion reviewer pod is configured with (`deploy/kubernetes/daemon/legion.yaml.example`, `private_key_command: cat ./review-app.pem`).

  It is required, with no default and nothing behind it, of every run of the six proofs that drive the review App, this deployment's own included:
  this repository is public (`AGENTS.md`), so a value a live script needs is a required operator input the script refuses to start without, never a name in the script, and no name of the store a deployment keeps that key in belongs here either.

  `require_app_inputs review` refuses a value that is unset, empty or whitespace alone.
  A key command is arbitrary shell text — a `cat` of a file, an `awk` between two markers, a deployment's own secret-store client — so no shape every legitimate command has exists and no positive test can stand.
  The guard is therefore the refusal of the common pastes of the key where its command goes, and it takes every other value:
  it refuses a value that is a PEM, one that is base64 of a PEM, and one with three or more lines that are 40 or more base64 characters alone.
  Each test reads its text with the whitespace, the surrounding quotes and a leading byte-order mark taken out, and the line test one leading `>` as well, so an indented paste, a quoted one, one a mail client quoted line by line, one behind a mark an editor left and a key wrapped at the 76 columns `base64` prints by default are the same value here.
  The `>` earns its own strip: a key quoted with `> ` before each line holds no line that is base64 alone, so it passed, and `sh` then read each of its lines as a redirection and created an empty file named after that line in the working directory — key text on disk under names no relay can mask, which jj snapshots when a proof runs from the repository root.
  One `>` is taken off, not every one, so a paste quoted twice (`>> ` before each line) is still taken and still writes its lines to disk that way.
  Each refusal is its own message, which names the input and prints no part of the value.
  A command that names a PEM marker is still a command, `awk '/-----BEGIN/,/-----END/' <file>` among them, and so is one carrying a long base64 word.
  The PEM test is a prefix test — it refuses a value whose text, read that way, begins `-----BEGIN`, and that one begins `awk` — and the two base64 tests ask for base64 characters and nothing else: 200 or more of them as the whole value, or three lines of 40 or more apiece, which is a key's shape and no realistic command's, since a PEM body line is 64 such characters and a `base64` line 76.
  A paste none of the three catches is run: `sh` echoes back the lines of it that it cannot run, and the key relay below masks a PEM's armour and the body lines of a key at its usual width, but not every shape a key can arrive in.

The three other inputs default to this deployment's own Apps, `legion-implementer` (App ID 5341240, secret `LEGION_IMPLEMENT_APP`, agent tier: no person's grant) and `legion-reviewer` (App ID 5341243), which the lib holds in one place (`default_implement_app_id`, `default_implement_app_secret`, `default_review_app_id`), so a run here sets the key command alone.
The review App has no default credential, since the only credential it takes is a key.
The input that named a broker secret for that App is retired, and a run that still exports it is refused by name when the review role is read, with the key command to set in its place.
A deployment with its own Apps gives the two ids, stores the implement App's credential as a broker github-app secret, declares its two profiles and names the first, and writes a key command for the review App.
A deployment whose broker serves no profile under the default's name for the implement App must set `LEGION_E2E_IMPLEMENT_APP_SECRET`:
the broker otherwise serves nothing under the name the default gave, and the check fails naming that role and the input to set.

Two key commands an operator might give, as examples and not as values any script here holds:

- from the deployment's own secret store, whose names this repository keeps out, so they stand in angle brackets:
  `gcloud secrets versions access latest --secret=<secret> --project=<project>`

- from a Secret of the cluster's `legion` namespace, whose name and key this repository neither creates nor names anywhere, so they stand in angle brackets too:
  `kubectl -n legion get secret <secret> -o jsonpath='{.data.<key>}' | base64 -d`

Either prints the PEM on stdout, which is all the run reads of it.
The run runs that command once, in `prerequisites`, before it writes anything;
the key file it writes then lasts the whole run, because the daemon runs the `cat` of it at every load of a configuration whose App credentials it resolves, which is every daemon start and not `legion config check` or `legion state --config` (`internal/config`, `Load` and `LoadForValidation`), and three of the six proofs restart their daemon mid-run (Stage 3, the 4b.13b acceptance and Stage 4b), so each start reads that file again.
The operator's own command is run neither then nor by the check, so a command that works once in their shell is enough, and no environment of theirs stands between what `check_github_apps` proves and what the daemon loads.
Under `bridge` the Claude Code sandbox proof writes the key into the App credential directory the daemon's container mounts, since that container can run neither `agent-secrets` nor anything else of the devbox's ([Pod reachability](#pod-reachability));
the command still runs on the devbox, as it does in every other mode, and only the directory differs.

`require_app_inputs ROLE...` reads each role's inputs, taking the default for an id or the implement secret that is unset, and fails naming the input that is set but malformed:
an id that is not a number of at most 12 digits, or a secret name that is not letters, digits and underscores of at most 64 (so it is safe in a shell command and as a variable name, and a pasted token is refused by its length).
A refusal never prints the value.
For the review role it applies the key command's own refusals above, and refuses a run that still exports the retired `LEGION_E2E_REVIEW_APP_SECRET`, naming the key command to set in its place.
With both roles read it also refuses one id for both Apps.
`app_token_command NAME` prints the token command for the profile `NAME`, `P=NAME${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"`, whose `${…}` expansions the daemon's `sh` expands:
the daemon sets `LEGION_GITHUB_OWNER` to the owner it needs a token for (empty for every installation), which `--target` narrows the profile to, and `LEGION_GITHUB_READ_ONLY` to `1` for a read-only token, which asks for the read profile `NAME_READ` and holds what that profile names, cut to what the installation holds, and it asks for no narrowing by repository, so a release reaches every repository the owner's installation holds.
The `--ttl 12h` is the deployment example's (`docs/deployment.md`): a deployment may hold a role's github-app secret at human tier, a request of one naming no lifetime gets 15 minutes, and the daemon renews a lease about 40 minutes after it mints one, so without the flag every renewal of such a run would wait for a person again, where with it the approver reads the twelve hours on the card and decides them for one profile and target.
The broker reuses a live grant only for the same profile and target, so a human-tier profile on such a command needs one decision per profile and owner, up to 2N+1 every twelve hours for N owners, and while one waits, the request for another owner is refused `REQUEST_PENDING`, which the daemon retries as it retries exit 75.
It depends on nothing but `NAME`.
`write_github_apps (--token-dir DIR | --key-dir DIR) ROLE...` writes `$work/github-apps.yaml`, the `github_apps` block a run's `legion.yaml` includes as it is:
each App's `app_id` and exactly one credential field, which is what the daemon admits (`packages/daemon/internal/config/stage3.go`, `readGitHubApp`) — the implement App a `token_command`, `app_token_command`'s, and the review App a `private_key_command` that reads the run's own key file, `cat -- 'DIR/review/key.pem'`, in any POSIX `sh` (busybox's included).
The operator's key command is never that field and the daemon never runs it, so a call that writes the review role names the directory that key file goes in, one of the two ways below, or is refused having written nothing;
a call naming both is refused the same way, since the two name one key file by two routes.
`--key-dir DIR` resolves the key here:
this call runs `LEGION_E2E_REVIEW_APP_KEY_COMMAND` once, on the driver, in the caller's own environment, into `DIR/review/key.pem` (0600, in a directory of mode 0700, through `app_token_mint_key`), before a line of the block is written, so a key command that fails leaves no block behind either, and the implement App's `token_command` still runs `agent-secrets`.
`--token-dir DIR` is the directory `mint_app_tokens` already wrote, which holds that key file and the releases:
each command reads a file of it with `cat --` instead, the implement App's `token_command` the release file `DIR/implement/${owner:-_all}${LEGION_GITHUB_READ_ONLY:+.read}.json`, the owner lowercased and refused unless it is letters, digits and `-`, and the review App's `private_key_command` that same `DIR/review/key.pem`.
That second form serves what the refresher minted, which is keyed by owner and the read-only flag, as every release the daemon asks for is, and answers a token over every repository of the owner's installation.
Either `DIR` must be a path the caller's cleanup removes unconditionally, on every exit, since the App's private key is in it:
not the evidence directory, and not a workspace a failing run keeps for debugging — the rule [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)'s own `--key-dir` states for the model key, and the reason is the same.
It refuses, writing nothing, a role the last `require_app_inputs` did not read, and the block it writes names commands, never a token and never a key.

[`stage4b-sandbox-tree.sh`](#stage4b-sandbox-treesh) writes that key as `$work/app-key/review/key.pem`, mode 0600 in a directory of mode 0700, under its own `$work` (`/tmp/legion-e2e4b.<pid>.<random>`), and so does [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) under `aws-private-ip`, its one pod-reachability mode other than `bridge`:
two proofs in all leave the review App's private key on the driver for as long as their run lasts.
Owner-only there is the operator's own uid, so every process of that uid can read the key.
Both run their agents in pods, so no agent of theirs reads the driver's filesystem at all.
Each proof's `EXIT` trap removes the key directory first and unconditionally, before anything slower in the teardown can hang, and `app_key_left`, which every one of those traps calls at its end, is what holds it to that:
the lib's own check that the directory the removal was to take is gone, failing the run when it is still there — `FAIL cleanup: the review App's private key remains in <dir>` on stderr, or, under Stage 4b, the `CHECK app-key: FAIL: …` line its verdict and its exit status carry.
A private key never expires, so a run that leaves one behind leaves a usable credential on the driver whatever else its teardown did, and fails itself for it.
A run killed outright — `SIGKILL`, a crashed host — runs no trap at all, so in either of those two the key stays where it was written until a person removes it:
nothing later in that run removes it, that check never runs, and no run after it removes it either, since [`lib/leftovers.sh`](#libleftoverssh) refuses an earlier driver's leftovers by naming what is still running and removes no directory.
An operator whose run died that way removes that run's `$work` themselves, the path the run prints when it keeps one (`the run's scratch workspace …`), and for Stage 4b, which prints no such line, the `/tmp/legion-e2e4b.<pid>.<random>` its own `mktemp -d` made.
Under `bridge` the key is not under `$work`:
[`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) writes it beside the releases on the devbox user's tmpfs, under `XDG_RUNTIME_DIR`, which `require_app_tokens_home` holds to a directory that user owns, of mode 0700, on a tmpfs or a ramfs, failing the run and naming what is wrong otherwise;
and the next run's `remove_dead_app_tokens` removes, before it mints anything of its own, the credential directory of a run whose driver is gone.
The model key command under `$work/model-gateway-key` has had that same lifetime and that same reach all along ([`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)):
it bakes in `--key-file`'s resolved path, so anyone who can run it reads that key, it sits in the same `$work` under the same uid, and the trap of each proof that installs that route removes it first and unconditionally, just above the key directory.
This is the same exposure an operator already takes for the model key, written here for the App key too.

The refresher is for a daemon that can run neither `agent-secrets` nor anything else of the devbox's (the Claude Code sandbox proof's container under `bridge`).
`mint_app_tokens DIR OWNER...` records the owners the run serves and mints, once and synchronously, the implement App's releases into `DIR/implement/` — `_all.json`, and `<owner>.json` and `<owner>.read.json` for each `OWNER`, lowercased — when the last `require_app_inputs` read that role, since that App is the one whose credential the broker holds, and, when it read the review role, writes that App's private key once to `DIR/review/key.pem`, each directory 0700 and each file 0600.
Each release, and the key with it, passes from its command's `sh` child to a temporary file of the same directory, and `mv` renames it over the file, so a reader sees the whole old file or the whole new one;
a mint that fails or prints nothing leaves no temporary file, keeps the last good file, and fails the run naming the App by its role and id — a release also by its secret and `agent-secrets`' exit status, the key by the file it was to be written to and what went wrong — never a token and never a byte of the key.
`start_app_token_refresher DIR` mints the same release files again every `app_token_refresh_seconds` (900) in the background, keeping the last good files when a round fails, and `stop_app_token_refresher` stops it.
It never touches `DIR/review/key.pem`: a private key does not expire, and that App has no broker secret to ask for.
A `DIR` holding anything but letters, digits and `_ . / -` is refused, by `mint_app_tokens` and by `write_github_apps --token-dir` and `--key-dir` alike, since the credential commands carry it in their shell text.

Two relays carry a credential command's stderr to the run's, whole lines only and at most `app_token_release_limit` bytes, and `app_token_mint_command` picks between them by channel: `app_token_redact` for a release mint, and `app_token_redact_key`, which its `key` mode selects, for the operator's key command alone.
`app_token_redact` masks GitHub token forms and nothing else, because its channel is `agent-secrets`' own stderr: the broker's own words, among them what a request waits on and the link a person approves a human-tier grant by.
Nothing of the operator's is echoed back there — what runs is `app_token_command`'s text, which names a secret and never a key — so a token is all there is to mask, and the rest of each line, approval link and path and identifier alike, reaches the operator whole.
Merging the two relays again would hide that link: a deployment that holds the implement App's github-app secret at human tier waits on a person's approval, the broker prints the link that person approves it by on that channel (the person also finds the request in their Dispatch Inbox), and the key relay's base64 rule would take the middle out of it.
`app_token_redact_key` is the relay of the one channel a key can be pasted into, the stderr of the key command `app_token_mint_key` runs in that `key` mode, where a value that was a key itself rather than a command reaches `sh`, and `sh` echoes back the lines it cannot run.
Besides the token forms it masks a PEM armour marker, `-----BEGIN…` or `-----END…`, whole or cut to its first word by the shell that echoed the line, and a run of base64 characters too long for an ordinary message to carry: 20 or more of them where the run holds an upper-case letter or a digit, as the base64 of a key does, and 40 or more otherwise, which leaves a lower-case path in a message as it is.
What is masked is settled by the text of a line and not by the shape of the value that produced it, and everything else of the line is passed on, so a command that failed still tells the operator what went wrong in its own words — a secret store's refusal, a missing file — which is all they have, since this script names no store of theirs.
A path or an identifier in a command's own error message can come back partly masked — `gcloud`'s `projects/1234/secrets/<name>` loses everything up to the name's first `-`, so `projects/1234/secrets/legion-review-key` reads `[redacted key]-review-key`, since `/` is a base64 character and the run holds a digit.
That is the relay doing its work on a run it cannot tell from a key's, not a value the run corrupted: the command received what the operator wrote, and the masking is of the message alone.
The key command's channel is the only one read that way, and `agent-secrets`' messages are not: there a path, an identifier and an approval link are left as the broker wrote them.

What the key relay does not mask is a run shorter than those bounds, and a key can end in one.
A PEM's last body line is `4*ceil((DER length mod 48)/3)` characters, so a key whose DER length leaves 12 bytes or fewer in its last group ends in a line of 16 characters or fewer, which this relay passes.
Measured, the RSA-2048 keys GitHub issues end in 24 characters (PKCS#8) to 56 (PKCS#1), RSA-3072 the same, RSA-4096 32 and 60, an EC P-256 key 36 (SEC1) or 56 (PKCS#8), and RSA-1024 PKCS#8 keys ended in 12 and in 16;
a key of its own carries a DER length of its own, which moves each of these a few characters.
A key re-wrapped below 20 columns, or broken up every 16 characters, passes line by line for the same reason.
A fragment that short rebuilds no key, and the bound stays at 20 rather than dropping lower, where the mask would take the ordinary words of a message instead.
So what a paste the guard misses costs the run is a masked line apiece for the lines a key is wrapped at — a PEM body line is 64 base64 characters and a `base64` line 76 — and, where that key ends in a line of 16 characters or fewer, that last line in the run's kept transcript.

When a line of a credential command's stderr reaches the operator, in either mode, is decided by the stages between the command and the run's: where every stage is prompt — the probes below took their flags, or the awk refused one and reads a line at a time anyway — each line reaches the run's stderr as it is written, so a credential command's first line reaches the operator while that command is still running, and otherwise it waits until the stage holding it fills its own buffer or the command exits.
`app_token_mint_command` builds the pipeline out of the `head -c` that cuts the stream at one byte past the limit, a NUL replacement, `app_token_stderr_bound` and one of the two relays, and each of those stages can hold a line it has already read until its own buffer fills or its writer closes:
`head` and `tr` write their stdout through stdio, which is fully buffered on a pipe, so each holds the first line until its buffer has filled or its input has ended, unless it is run under `stdbuf -o0`;
the bound and `app_token_redact_key` are awk, and mawk, which is awk on a Debian devbox and in this pod, reads a pipe a block at a time unless it is given `-W interactive`, the flag that has it read a line at a time and write each line out as it goes, where gawk and busybox awk read a line at a time already;
and `app_token_redact`'s `sed -u` is prompt already, which is what its `-u` is for, so in the `key` mode, whose last stage is awk too, every stage of the pipeline is one that holds a line.
The buffers are in series, so one stage left buffered holds the line by itself, and each flag is taken by a probe of its own, `app_token_flag_taken`, which runs that flag exactly as the pipeline runs it, once where the lib is sourced, and takes it only when that run exits 0 and writes nothing at all to stderr — a warning is an answer that must be refused, since it would be a line of the relay's own in the channel these relays exist to keep readable.
Where a tool refuses its flag — an `awk` that answers `-W interactive` with a warning, as gawk and busybox awk do, or a host with no `stdbuf` for the probe to run — that tool is run bare and nothing says so: such an awk reads a line at a time anyway, and a `head` or `tr` left buffered holds a line until the stage holding it fills its own buffer or the command exits.
A `stdbuf` that cannot preload its libc shim into the host's libc (musl) is the quiet half of the same thing: it runs the program, exits 0, says nothing and leaves the stage buffered as before, so the probe takes a prefix that does nothing.

`app_token_stderr_bound` passes on whole lines while their bytes stay within the limit, drops the line that crosses it, reads nothing after it and leaves a marker, which `app_token_mint_command` turns into the status 123 the mint's refusal names (`app_token_mint_reason`).
The NUL replacement, a `tr '\000' '?'`, sits between that cut and the bound because mawk under `-W interactive` drops everything from a NUL byte to the end of its line and joins what is left to the next line:
without it the bound counts fewer bytes than arrived and reads a line that is two lines joined, so a command whose stderr holds NUL bytes writes far more than the limit with no overflow refusal, and the bound's promise that every line it passes is whole is not kept.
A credential command's stderr is not promised to be text, so those bytes are replaced rather than trusted to be absent, and that stage is unbuffered for the reason the cut before it is.

`check_github_apps ROLE...` runs [`lib/app-logins.ts`](#libworkflowsh) `--roles` over `$work/github-apps.yaml` and fails the check unless each App's one credential gives a token whose GraphQL viewer is an App's bot, `<slug>[bot]`, and GitHub's `GET /apps/<slug>`, under that token, answers the configured id and the write permission the role's work needs (the implement role's `contents`, the review role's `checks`):
a token GitHub does not take is refused by GitHub's 401, an answer naming another id is refused naming both ids, and the two Apps configured the other way round are refused by the permission, since the implement App holds `checks: read` alone.
The implement App's `token_command` releases that token, and the review App's `private_key_command` prints the PEM that signs an RS256 App JWT, under which `GET /app/installations` names an installation of the App and `POST /app/installations/<id>/access_tokens` mints that installation's token, so a key-configured App is held to every observation a token-configured one is.
A broker that serves no github-app secret under the name the implement role gave refuses that role's token command outright (`UNKNOWN_SECRET`, `no agent secret has this name`), the one failure of this check whose fix is an input and not GitHub.
`lib/app-logins.ts` reads that refusal out of the run it already makes, asking the broker nothing of its own, since a probe of a human-tier secret would raise a person's approval card, and names the role and the input to set in place of its reason for that one failure:
`LEGION_E2E_IMPLEMENT_APP_SECRET` for the implement role, and for a review role, which a hand-written `github_apps.yaml` can still give a `token_command`, the key command `LEGION_E2E_REVIEW_APP_KEY_COMMAND` and the `private_key_command` that reads it, since that App asks the broker for nothing.
It reads the whole of the command's stderr, so a refusal the client prints under a line of its own is named the same way, and `agent-secrets`' own lines reach the run's output as they are written, redacted of every token form before anything sees one.
The key that command prints, and the App JWT it signs, stay in `lib/app-logins.ts`'s own memory: neither is printed, written to a file, or handed to another process.
No token and no key enters the script's shell or an argv:
each passes from its command's stdout to an owner-only file of a directory its caller names and removes at teardown, and the commands the block carries read those files.
The review App's key reaches such a file in every mode, under `$work/app-key` or, under the sandbox proof's `bridge`, beside the releases on the devbox user's tmpfs (`XDG_RUNTIME_DIR`);
a token reaches one only where the daemon can run neither `agent-secrets` nor a key command, which is that `bridge` container, and the run's teardown removes them ([Pod reachability](#pod-reachability)).
A run refuses before its first write anywhere:
The Claude Code backend proof and Stage 4b check both Apps (`read_app_logins`), Stage 4a, which acts as the implement App alone, checks that one.
Stage 4a hands its Go harness the implement App's id, its secret and that App's `app_token_command`, which the harness's token manager runs with `sh -c`, so it holds no copy of the token command.
The checks run in the C locale whatever the caller's, so a UTF-8 locale does not admit fullwidth digits or accented letters.
`require_app_inputs` also fills `app_key_unsets`, the `env` argument list (`-u NAME` …) every proof passes to a process it starts, so no such process inherits an App credential, the proof human's included.
It strips the implement App's two profile names, the one the input names and its read profile, when that role is read — the review App has no broker secret — and the implement default's two;
`LEGION_REVIEW_APP`, the broker secret that released the review App's tokens before its key replaced them;
`GH_REVIEW_APP_PRIVATE_KEY_B64`, the variable an older recipe's `private_key_command` read that key out of;
`LEGION_E2E_REVIEW_APP_KEY_COMMAND`, which this lib alone reads and whose value may be a key itself, since the refusals above turn back the common pastes but a value that holds a key and still runs — a one-line `printf` of a PEM — is taken, and no process a run starts needs it;
and every exported variable whose name holds `PRIVATE_KEY`.
`lib/github-apps.test.ts` drives the functions under a stage script's shell options against a stand-in GitHub that serves GraphQL's viewer, `GET /apps/<slug>` and the two App-JWT routes a key proof takes, those two to a request signed with that App's own key, with a stand-in `agent-secrets`:
the defaults, an unset input taking its default, an empty one refused rather than read as a choice of the default, a malformed one refused by name with its value unprinted, the review App's key command required and an unset, empty or blank one refused by name, a run that still exports the retired review secret input refused by name, a key command that is the key itself refused with no part of the key printed and the same PEM behind a leading newline or space refused the same way, one that is the key as a single base64 word and one that is the key as `base64` wraps it at 76 columns each refused with no line of it printed, a command that reads the key between its PEM markers and one carrying a long base64 word each taken as the command it is, `app_token_command`'s text, the read profile it asks for and the `--target` it passes only when the daemon sets each variable, `write_github_apps` refusing an unread role and writing the daemon's block (the implement App's `token_command`, the review App's `private_key_command`), `app_key_unsets` leaving no App secret in a child's environment, an answer naming another App id refused naming both ids, a secret the broker does not serve failing the check by its role and its input, the same refusal below the first line of the command's stderr failing it the same way, no token and no key in any message, and a match accepted (`lib/app-logins.test.ts` holds the rows over the helper beneath them: a role's missing write permission refused, a failed token command named by its field, exit code and stderr, that command run without the NATS seeds and with owner, repositories and read-only empty, and an App proved from its key, its two JWT routes asked before the viewer, refused there too for another id or a missing permission, and its key command named by its field, exit code and stderr when it fails or prints nothing);
the six shapes a pasted key arrives in — quoted, behind a byte-order mark, its header line gone, behind `openssl`'s Bag Attributes, behind an `export`, and base64 in one word — each refused by name with no part of the key printed, a key quoted with `> ` before each line refused too with the directory the run ran from left empty, and the commands operators write taken whatever they mention, however many lines they have and whatever they redirect;
the same six put straight into the variable the key mint reads, as a guard that missed a shape would leave them, with no 20-character head of any line of the key, or of the key's `base64`, reaching the run's output or the file it wrote — 20 is the bound below which the key relay passes a run — the key relay masking a line's PEM armour and base64 while the command's own words pass on, and a release mint reaching the operator with the approval link of a waiting request whole while the key command's relay masks a key's body line;
the key command's first line reaching the run's stderr while that command is still running, read as it arrives rather than after the exit, with the key the command printed after it still reaching its file whole; the relay writing nothing of its own, the run's stderr holding the command's one masked line and nothing besides, proved behind a stand-in `awk` that warns when it is given `-W` and is the host's own awk otherwise, first on `PATH` for that row alone, since the awk here takes `-W interactive` without a word and a probe that wrongly accepted a warning would pass the row against it; and a key command whose stderr holds NUL bytes bounded at a megabyte all the same, refused with 123, leaving no key file, with the lines that fitted relayed and masked, no NUL byte in the run's stderr and the token the command wrote after them not relayed at all;
and `mint_app_tokens` writing each release 0600 and atomically and the review App's key once beside them, the broker asked for the implement App's two profiles alone, a failed or empty mint or key command leaving no file and the last good release (a mint that printed only white space, such as the newline `printenv` prints for an empty variable, is an empty one), the refresher minting the releases again and never the key and stopping, `write_github_apps --key-dir` running the key command once, here, and writing a block that reads the file it wrote, a call that writes the review role with neither directory flag refused naming both and writing nothing, the two flags together refused as one key file named twice, `write_github_apps --token-dir`'s commands reading the right release file and the key file under busybox `sh`, its block proved with `agent-secrets` broken after the mint, the key reaching its own file and nothing else with the run's teardown leaving neither it nor its directory, and a credential directory unsafe in shell text refused.
`app_key_left` names a key directory a teardown left behind, on stderr and as a `CHECK` line, and says nothing once it is gone.

## lib/namespace-rig.sh

The namespace rig of a stage proof that runs pods in a shared cluster namespace.
Stage 4a, Stage 4b and [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) source it.

```sh
. "$root/scripts/e2e/lib/namespace-rig.sh"     # sourced, never run
```

The caller sets `operator` (the admin kubectl context), `namespace`, `run_label` (the run's `legion.dev/project` label, named apart from `lib/workflow.sh`'s `project`, the Dispatch project key), and either `label_prefix` (the prefix every run label of the proof carries, Stage 4a's `s4a-`) or `label_exact` (the one fixed label the proof owns while it holds its run lock, Stage 4b's `legsmoke`), `record` (a file with one Sandbox name per line), `work`, `evidence`, and `torn_down` and `compared` empty;
it defines `begin`, `note`, `pass` and `fail`, which exits.

Each item below names a function, then what it does.

- `op ARGS…`

  `kubectl --context $operator -n $namespace ARGS…`, bounded at 300 s (`timeout --foreground`, so a Ctrl-C still reaches kubectl)

- `snapshot FILE`

  writes the run's own Sandboxes, Secrets, PVCs, pods, ConfigMaps and Services (`kinds`), sorted:
  those labelled with its project, and those with no project label that `run_named` counts as the run's.
  It fails when either listing does

- `run_named LIST`

  prints the lines of a `-o name` listing whose object name carries the run's label as written, or as a claim token carries it (every character outside `a-z0-9` dropped):
  every object the run's daemon and harness create is named from one or the other

- `teardown`

  runs once and never fails.
  It refuses a label without `label_prefix`, or other than `label_exact`, so a mistyped label cannot select another run's objects;
  deletes every recorded Sandbox by name, then the Sandboxes and ConfigMaps labelled with that exact project;
  then lists the project's objects every 2 s, up to 150 listings, until none is left.
  Secrets and PVCs the Sandboxes' own deletion has not taken by the 90th listing are deleted by that exact label once, on the first listing from then on that answers;
  three failed listings in a row end the wait, naming the context and its error

- `namespace_clean`

  the check `namespace-clean`: a fresh snapshot, written to `$evidence/namespace-after.txt`, must equal `$evidence/namespace-before.txt`

## lib/session-db.sh

A stage proof's scratch session database, where every pod of the run keeps its sessions (`session_store: postgres`):
Oh My Pi's table `omp_session_files` and its parts `omp_session_files_parts`, keyed by the path the session's file would have had.
Stage 4b and [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) source it, after [`lib/rig.sh`](#librigsh), and start the database's container with `session_db_start`.

```sh
. "$root/scripts/e2e/lib/session-db.sh"     # sourced, never run
session_db_start "$host" --cpus 2 --memory 4g   # Stage 4b; the sandbox proof binds bind_host, --cpus 1
```

The caller sets `session_db_container`, the container running the database (owner `legion`, database `sessions`).
Every read goes through that container, with no client on the devbox.
For `session_db_start` it also sets `session_db_image` (the pinned Postgres image), `port_session_db` (the devbox port the container publishes), `host` (the address every pod dials the database at) and `work`, and defines `fail`, which exits.

Each item below names a function, then what it does.

- `session_db_start BIND DOCKER_RUN_ARG…`

  writes a fresh password only to the owner-only env file `$work/session-db.env` and the pod-facing URL `postgres://legion:…@$host:$port_session_db/sessions?sslmode=disable` only to the owner-only `$work/session-dsn` (for the providers Secret;
  never printed), then runs `session_db_image` as `session_db_container` with DOCKER_RUN_ARG… (the caller's CPU and memory limits), its data directory on tmpfs, publishing `BIND:$port_session_db`, and waits up to 60 s for `pg_isready`;
  a container docker cannot start fails naming `BIND:$port_session_db`.
  The caller prints its own note of where the pods reach it

- `session_psql NAME VALUE`

  runs the SQL on stdin with `psql -q -A -t` as `legion`, in one read-only transaction that opens with `SET LOCAL search_path = pg_catalog, pg_temp`, `SET LOCAL row_security = off` and `SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'`, so the SQL names each table `public.<table>`, and a view at a table's name fails the read;
  VALUE is the psql variable NAME, which the SQL quotes as `:'NAME'`, so no value is spliced into it; an SQL error is its exit status

- `session_text PATH`

  prints the session the table holds at PATH whole, the row's content and then its parts in `start_offset` order, from one statement;
  a session the table does not hold, or a read that fails, fails naming PATH

- `session_byte_len PATH`

  prints the row's `byte_len` at PATH; an answer that is no number (no such row), or a read that fails, fails naming PATH

## lib/claude-transcript.sh

What a Claude Code backend proof judges in its implementer's transcript, Claude Code's own session JSONL.
[`claude-backend-sandbox.sh`](#claude-backend-sandboxsh), whose transcript is on the implementer pod's disk, sources it after [`lib/workflow.sh`](#libworkflowsh).

```sh
. "$root/scripts/e2e/lib/claude-transcript.sh"     # sourced, never run
```

The caller defines `transcript_since OFFSET`, which prints the transcript's bytes past OFFSET bytes (OFFSET 0:
all of it) and fails when it cannot read them:
the tmux proof `tail`s its local file, the sandbox proof runs the same `tail` in the pod's `roles` container (`roles_exec`).
Every predicate here reads the transcript through it alone.
The caller also sets `issue` and `stall_offset` (the transcript's size when it told the implementer to stall), and defines `note`; `role_handoff` is `lib/workflow.sh`'s.
The file sets `stall_reminder_needle`, a sentence that both `owedReminder` and `UNREAD_REMINDER` in `packages/pi-shared/src/phase-stall.ts` carry ("This reminder repeats at the end of every turn"), which the caller's notes name.

| function | does |
| :--- | :--- |
| `claude_entries OFFSET` | prints one line per entry past OFFSET: `assistant`, or `user <its text>` with its content's text and every run of whitespace squeezed to one space |
| `stop_hook_reminded OFFSET` | one user entry past OFFSET holds both `Stop hook feedback` and `stall_reminder_needle` |
| `reminded_turn_continued OFFSET` | an `assistant` entry follows that reminded entry |
| `reminded_or_completed OFFSET` | `stop_hook_reminded OFFSET`, or `handoff_recorded` |
| `report_stall_entries` | a `timeout_hook`: notes the first 200 characters of each entry since `stall_offset` |
| `legion_handoff_in` | the whole transcript holds a `tool_use` of a tool named `…__legion` whose input names `handoff_complete`, and a `tool_result` for it that is not an error |
| `resumed_reply_names OFFSET MARKER` | an assistant text block past OFFSET holds MARKER, as a fixed string |
| `handoff_recorded` | the daemon recorded a handoff of `issue`'s implementer's `implementing` phase (`role_handoff`) |

## lib/bridge-tunnel.sh

The reverse-tunnel bridge a stage proof uses when its pods cannot reach the devbox at all (`LEGION_E2E_POD_REACHABILITY=bridge`, GKE's shape).
Two callers source it, each after [`lib/namespace-rig.sh`](#libnamespace-rigsh):
Stage 4a, which bridges two ports (the worker stream and the session database), and [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh), which bridges six (its daemon's API and worker stream, the scratch Dispatch, Envoy listener, NATS and session database).

```sh
. "$root/scripts/e2e/lib/bridge-tunnel.sh"     # sourced, never run
```

The caller sets `operator` (the admin kubectl context, the only one this file uses), `work` (the run's scratch directory), `bridge_name` (the run's deterministic bridge pod/Service name, set before `bridge_start` runs, so the cluster-DNS name pods dial is known from it alone), `run_label` and, optionally, `bridge_priority_class` (a PriorityClass the bridge pod runs at;
unset, it has none), beside `lib/namespace-rig.sh`'s own (`namespace`, and `op`, which every read and write here goes through) and `begin`, `note`, `fail` and `pass`.
It defines `kill_harness`, which stops whatever the run drives.
This file defines `bridge_start` and `bridge_stop`.
The watchdog's two fatal paths, a port-forward it cannot restart within 60 s and a chisel client that exits, both go through `bridge_down`:
it writes the reason and the bridge pod's last events (or, once the pod's are gone, its node's) to `$work/bridge-failed` for the caller's `FAIL` line, calls `kill_harness` and sends the script `SIGTERM`, and does nothing once `bridge_stop` has begun.
The watchdog runs under the caller's `errexit`, so every command on that path that may fail (a `kill` of a process already gone, `kill_harness`) is guarded, and its `EXIT` trap, which stops the port-forward and the chisel client it last started, never changes its exit status.

| function | does |
| :--- | :--- |
| `bridge_start PORT…` | for one or more ports (a call naming none fails), creates a run-labelled Secret (`$bridge_name-auth`, a random `AUTH` value), then a chisel server Pod (`--host 127.0.0.1`, reading `AUTH` from the Secret through `secretKeyRef`, never argv) and a ClusterIP Service naming it, with one Service port per named port, named `p<port>`, both `create`d so no `last-applied-configuration` annotation ever carries the auth; records the pod's node once it is Ready; forwards the pod's control port with `kubectl port-forward` from a devbox port the kernel chooses (kubectl binds `:<control port>` and its `Forwarding from 127.0.0.1:<port>` line names the port), starts a chisel client against that port with `AUTH` in its own environment opening one reverse listener per named port, each to `127.0.0.1:<port>` on the devbox, waits for every one in the bridge pod's log, and starts the watchdog that restarts a dropped port-forward (up to 60 s) on a new kernel-chosen port and then a chisel client against it, and ends the run through `bridge_down` when it cannot or the client's own bounded reconnect budget is exhausted |
| `bridge_stop` | runs once and never fails: stops the watchdog and the chisel client, kills the port-forward (both the one it is tracking and the current global one, so a restart in flight is never orphaned), and deletes the Secret, the Pod and the Service by their one exact name |

## lib/kind-sandbox.sh

A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a live proof of the Sandbox runtime on an amd64 Linux host.
`burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh` and `shared-clone-kind.sh` source it.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_sandbox_teardown` from its `EXIT` trap, with the status [`lib/run-verdict.sh`](#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`LEGION_E2E_KIND` names the kind binary when it is not on `PATH`.

Each item below names a function, then what it does.

- `kind_sandbox_install_kind WORK`

  downloads kind v0.33.0 into `WORK`, checks it against its sha256 and makes it the kind the lib runs (`kind_bin`), with that release's default node image, `kindest/node:v1.37.0`, as `.github/ci-images.yaml` copies it by digest (`kind_node_image`), which `kind_sandbox_create` then names;
  `shared-clone-kind.sh` calls it, and the other kind proofs use the kind on `PATH` and its default node image

- `kind_sandbox_create NAME WORK`

  creates the cluster `NAME`, its kubeconfig a file of `WORK` (`kind_kubeconfig`) and its context `kind-NAME` (`kind_context`);
  creates the `legion` namespace and checks kind's `standard` storage class

- `kind_k ARGS…`

  `kubectl` against that kubeconfig and context alone, so the caller's kubeconfig and its current context are never read

- `kind_sandbox_install_agent_sandbox WORK`

  applies Agent Sandbox v1.0.3's release manifest, pinned by sha256, and waits for its controller's rollout

- `kind_sandbox_install_gvisor WORK`

  installs gVisor's dated release, pinned by sha512, into the node's containerd as the `runsc` handler with a `gvisor` RuntimeClass, and fails unless a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor`.
  The pod's whole log is read before it is matched: kubectl writes a log in several writes, so under the caller's `pipefail` a `grep -q` that exits at its first match lets kubectl die of `SIGPIPE` and fails the check on a log that holds the line

- `kind_sandbox_load_image IMAGE`

  pulls `IMAGE`, which must be named by digest, into the node's containerd, so a pod's start never waits on a registry

- `kind_sandbox_internal_kubeconfig FILE`

  writes the kubeconfig a container on the kind network reads, whose server is the node's address on that network

- `kind_sandbox_teardown STATUS EVIDENCE`

  when `STATUS` is not 0, writes the cluster's pods, the `legion` namespace's Sandboxes, volume claims, events and container logs to `EVIDENCE/cluster-at-failure.txt`; then deletes the cluster.
  It does nothing before `kind_sandbox_create` named a cluster, or once kind lists the cluster as gone;
  a listing that fails says neither, and the cluster is deleted all the same.
  kind's whole cluster list is read before the name is matched, for the reason the gvisor check's log is: kind writes a line per cluster, and a lookup that killed kind before its last line would leave the cluster running as one already gone

## lib/live-daemon-proof.sh

The run a whole-daemon live proof makes around its driver.
Every entry script that sources this file differs from the others only in what its driver proves, so each sets its own values and makes this run.
[`approved-version-news.sh`](#approved-version-newssh) makes it twice, once for each of its parts, each in a subshell rather than as its last command, since it reads each run's outcome and the driver's output to count the checks and the runs and to judge its negative control.
`busy-relaunch-delivery.sh --base-commit <rev>` makes it once over a `git archive` of that commit instead, in a subshell whose `root` is that tree, so the run's exit trap is the subshell's and the script goes on to read the run's `proof.log`.

```sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"     # sourced, never run
live_daemon_proof LABEL SLUG TEST EVIDENCE [TIMEOUT [DRIVER]]    # the script's last command, or a subshell's, as above
```

An entry script whose driver runs this checkout's `dispatch` CLI (`handoff-records.sh`, `step-records.sh`, `plan-ratings.sh`) calls `require_dispatch_cli` between the two lines above: it refuses a host with no `bun` on PATH or no `node_modules` at the checkout's root with `FAIL prerequisites: …` and exit 1, before the run builds or starts anything, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

`build_daemon_driver OUT` builds every proof's driver, the daemon package's `-tags e2e` test binary, from `root`'s `packages/daemon` into `OUT` (`go test -c -tags e2e ./internal/daemon`), and the binary numbers its entries by id.
The `driver` check builds with it, and so does a caller that builds the driver before the run and hands it over as `DRIVER`.

The caller sets `set -euo pipefail` and `root`, the checkout.
`live_daemon_proof` starts the transcript ([`lib/transcript.sh`](#libtranscriptsh)) in the evidence directory, then runs the four checks each script's section lists
— `prerequisites`, `broker`, `driver` and `proof` — each printing `== <check>`, what it observed and `ok <check> (<s>s)`, and the first that fails `FAIL <check>: <why>`.
That failure ends the run with exit 2 when it refuses an input of the caller's, and with exit 1 otherwise.
`prerequisites` refuses two inputs: a `LEGION_TEST_PG_DSN` that is unset, and one whose host is not `127.0.0.1`, `localhost` or `::1`, which [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` reads before the driver is built and before the broker starts.
It also unsets `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before that call, so nothing the run starts reads one.
Exit 2 covers one fault of the host as well: [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses every DSN where the machine has no libpq, and this file answers that refusal as it answers the other two.
The refusal line tells that case apart, and names libpq and the package to install.
That guard reads the caller's DSN in the shell, and it reaches no further.
The `driver` check then builds the test binary (`build_daemon_driver`), or notes the one `DRIVER` names and builds nothing.
That binary reads every DSN it builds from `LEGION_TEST_PG_DSN` back with pgx before anything connects or creates, which is the second of the two frames that hold the run to the server its caller named.
`DatabaseURL` in `packages/daemon/internal/testpg/testdb/testdb.go` is where that frame is written, and the comment above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh) is where this one is.
On any exit it stops the `nats-server`, removes the work directory and prints its last line through [`lib/run-verdict.sh`](#librun-verdictsh).
That line is `LABEL e2e: PASS in <n>s (evidence: <dir>)` only when `live_daemon_proof` reached its own last statement, `run_end`, and the shell exits 0.
Every other exit prints `LABEL e2e: FAIL at <check> after <n>s (evidence: <dir>)` on stderr.
A run that ended before its last check with status 0 says so on the line before, and exits 1, or with the signal's status when a signal (TERM, INT or HUP) ended it: bash runs the exit trap with status 0 then, so the status alone would read such a run as a pass.

| argument | is |
| :--- | :--- |
| `LABEL` | the run's name in its last line: `busy relaunch delivery`, or `busy relaunch delivery at <sha12>` for its negative control's base run, `child adoption`, `conflict no takeover`, `handoff records`, `review range`, `step records`, `plan ratings`, `approved version news part one`, `approved version news part two`, `provider error retry`, `claim compaction`, `sub architect` |
| `SLUG` | the name of the run's own files under `TMPDIR` (or `/tmp` when it is unset): the work directory `legion-e2e-SLUG.<pid>.*`, which holds the broker's store and, where the `driver` check builds one, the driver binary `SLUG.test`, and the evidence directory `legion-e2e-SLUG-evidence.*` when `EVIDENCE` is empty |
| `TEST` | the one test the driver runs (`-test.run '^TEST$'`); `proof` fails unless the driver reports `--- PASS: TEST`, so a driver that skipped, or a pattern that matched nothing, is no pass |
| `EVIDENCE` | the evidence directory the script's own variable names (`BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR`, `CHILD_ADOPTION_EVIDENCE_DIR`, `CONFLICT_NO_TAKEOVER_EVIDENCE_DIR`, `CONFLICT_MERGER_EVIDENCE_DIR`, `HANDOFF_RECORDS_EVIDENCE_DIR`, `REVIEW_RANGE_EVIDENCE_DIR`, `STEP_RECORDS_EVIDENCE_DIR`, `PLAN_RATINGS_EVIDENCE_DIR`, `PROVIDER_ERROR_RETRY_EVIDENCE_DIR`, `CLAIM_COMPACTION_EVIDENCE_DIR`, `SUB_ARCHITECT_EVIDENCE_DIR`, and a `part-one.*` or `part-two.*` directory inside `APPROVED_VERSION_NEWS_EVIDENCE_DIR`), or empty for a fresh one; kept and printed, it holds `transcript.log`, the broker's `nats.log`, the daemon's own `daemon.log`, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's `proof.log` |
| `TIMEOUT` | the driver's own deadline (`-test.timeout`), `20m` when it is not given or is empty; `approved-version-news.sh` gives part two 9 minutes for each run its pick makes and 20 more, since the driver bounds each run at eight minutes, and counts no base run of `a4` or `answers` in a run that picks no arm |
| `DRIVER` | a driver the caller built with `build_daemon_driver` before the run, which the `driver` check notes and does not build again, and which the run does not remove; not given, or empty, the check builds one into the work directory; `approved-version-news.sh` hands both its parts the driver its `plan` check built, in a run of both parts, and every other entry script gives none |

The drivers share their Go harness the same way:
`internal/daemon/live_proof_test.go` (no build tag, so the package's ordinary `go test` builds it too) holds the broker and log variables (`LEGION_E2E_NATS_URL`, `LEGION_E2E_DAEMON_LOG`);
the configuration the daemon boots with (`newLiveProof` reads `LEGION_E2E_NATS_URL`, skips when it is unset, and builds the workflow configuration around it);
the stream the daemon's intake consumes;
the Dispatch board stand-in (`liveDispatch`, in `internal/daemon/dispatch_board_test.go` beside it, which holds each issue's status, parent and labels and 404s an issue it does not hold), which the drivers of `handoff-records.sh`, `review-range.sh`, `step-records.sh`, `plan-ratings.sh` and `approved-version-news.sh` replace with the real Dispatch server;
the store; the seeding of a tree into the next free admission slots (`admit`);
and the envelope, `processed_events` and notice reads and writes a step makes, the notices read by the issue whose architect they tell (`architectNotices`), and GitHub's merge of a pull request (`publishMergeOf`).
The drivers of one issue on an open pull request (`conflict-no-takeover.sh`'s and `conflict-merger.sh`'s) share more of it (`liveIssueProof`), in `internal/daemon/live_issue_proof_test.go`, which carries `//go:build e2e` because no untagged test calls it: that issue's seed and the daemon's boot over the fake runtime, each role's registered session and the turns a step plays on its connection (`liveSession`, `liveClaimant`), GitHub's stand-in for the pull request at the head last pushed (`liveGitHub`), and the envelopes of a push to the issue's branch, GitHub's synchronize and a push onto the base.
`conflict-no-takeover.sh`'s and `conflict-merger.sh`'s drivers share more again (`conflictLive`), in `internal/daemon/conflict_live_test.go`: the daemon's log kept in memory as it is written, what each role topic of the issue took since a step's baseline, the wait for the outbox to have published every message of the issue, the read of a role's connection that must stay silent, and the base branch's rules GitHub answers for a conflicting head.
`review-range.sh`'s driver embeds `handoff-records.sh`'s rig, in `internal/daemon/handoff_records_live_test.go`: Dispatch started and its project made (`startOnDispatch`), the issues created and seeded (`createIssue`, `seedIssues`), the daemon booted (`boot`), and each claim brought to ready and driven over the worker stream (`handoffClaimant`).
`review-range.sh`'s driver publishes the review App's review, the implementer's push and GitHub's synchronize through one copy of each envelope (`publishReviewAs`, `publishPushOf`, `publishSynchronizeOf`), and `conflict-merger.sh`'s publishes CI's settlement through one (`publishSettlementOf`), in `internal/daemon/github_envelopes_live_test.go`, which carries `//go:build e2e` because no untagged test calls it.

## lib/secret-leaks.ts

Stage 4b's check that no pod carried a value of its Sandbox's Secret in a container's command, args or environment.
A pod's `-boot` Secret holds the next generation's token after each relaunch, and the pod watch records no Secret value, so a check made from a later read would judge the wrong values or none.
The helper watches the run's Secrets from `pod-watch` on and keeps every value each one held in memory only.
It never prints or writes a value.

```sh
bun scripts/e2e/lib/secret-leaks.ts <context> <namespace> <label-selector> <pod-watch> <verdict> &
kill -TERM $!    # judges the recorded pods and writes <verdict>, then exits 0
```

On SIGTERM it reads `<pod-watch>` (one watch event a line) and writes one JSON line to `<verdict>`:
`pods`, `secrets` and `values` are counts, `leaks` names each pod whose worker ran ready and one of whose containers carries a value `<pod>-boot` held, and `unseen` names each such pod whose `-boot` Secret the watch never saw.
Each entry is `{uid, pod, secret}`.
`unreadable` counts the lines of `<pod-watch>` before its last that do not parse; the last may be one the watch is still writing, and is skipped.
Each watch asks the server to end it within 300 s and resumes from the last resourceVersion;
a watch that delivered nothing is resumed after a pause, and a line that does not parse ends that watch.
On 410 Gone it lists the Secrets again, so a value a Secret held only between the last version seen and that list is not seen;
every value a list or a watch event shows is.
It exits 2 when it cannot start.

## lib/h2-settings.ts

Whether a front proxy in front of Dispatch advertises HTTP/2 extended CONNECT (`SETTINGS_ENABLE_CONNECT_PROTOCOL`, RFC 8441).
Dispatch's live updates ride one WebSocket per tab on a connection of its own;
a proxy that advertises it lets a browser open that socket as a stream of the page's shared HTTP/2 connection instead, where the never-ending request dispatch://INFRA-258 fixed can come back.
Run it against a deployment's front proxy:

```sh
bun scripts/e2e/lib/h2-settings.ts https://<dispatch host>/     # exit 0: not advertised
```

It offers `h2` and `http/1.1` over TLS as a browser does and prints one JSON line:
`url`, `alpn` (the protocol the server chose, `false` for none) and `settings` (the server's SETTINGS as Node's HTTP/2 client reads them, `null` without HTTP/2).
It exits 1 when `settings.enableConnectProtocol` is true, naming the origin on stderr;
0 when it is false or the server speaks no HTTP/2; 2 on a usage error, or when it has no answer: a TLS or certificate failure, or no SETTINGS within 10 s.
Certificates are verified, so a proxy behind a private CA needs `NODE_EXTRA_CA_CERTS`.
`h2-settings.test.ts` (`bun test scripts/e2e/lib`) runs it against a TLS server that writes a SETTINGS frame advertising extended CONNECT by hand (the pinned Bun's `http2.createSecureServer` sends none), against a local `http2.createSecureServer` that does not advertise it, against an https server with no HTTP/2, against a certificate it cannot verify, and against two servers that answer nothing
— one that chooses h2 and sends no SETTINGS, one that never finishes the handshake — which it leaves after the 10 s deadline with exit 2.

## lib/dispatch-live-events.ts

A Dispatch deployment's event feed as a page reads it, for a stage proof's audit of what a run wrote and for the production check after a deploy.
It opens `/ws/live`, subscribes the event feed and writes one JSON line per frame until an event matches `--until` (exit 0) or `--timeout` seconds pass (exit 1);
Dispatch's refusal of the feed is printed on stderr (exit 1), a usage error exits 2:

```sh
bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch host> \
  --bearer-file <token file> --since <event id> --until '"state":"answered"' --timeout 70
```

`--user <email>` takes the place of `--bearer-file` against a server in header identity (the e2e harness), and `--cookie-file <file>` against one in cookie identity:
the file holds the `Cookie` request header a browser signed in to the deployment sends it, copied from the developer tools' Network panel.
`--from-whoami` starts the feed where a page starts its first one (INFRA-292):
it reads `GET /auth/whoami` as that person, prints `{"whoami": {"event_head": <id>, "login": …}}`, waits `--subscribe-after <s>` seconds (`{"subscribing_in": <s>}`) and subscribes from that `event_head`, so a write committed in the wait - after whoami answered, before the socket opened - is replayed to it;
whoami names a person, so it takes `--cookie-file` or `--user` and no `--since`.
The lines are `{"event": …}` for each event, `{"close": <code>, "reason": …}` and `{"resubscribed": <cursor>}` around each reopen - a socket closed at its age (`4001`) or a restart (`1012`) reopens at once, anything else after a backoff - `{"ended": <reason>, "resubscribed":
<cursor>}` where Dispatch drops the feed and leaves the socket open, and `{"duplicate": <id>}` for an event at or below the cursor, which is written once as an event and never again.
The cursor is Dispatch's own `events_start.since` at every subscribe, since Dispatch starts a feed at what it was asked or below it, never above:
a `--since` past its head, and a resume across a reset of its event log, both start lower, and the events after that start are new rather than duplicates.
So an audit that counts the `event` lines counts each event once, however often the feed reopened.
`dispatch-live-events.test.ts` (`bun test scripts/e2e/lib`) runs it against a Bun websocket server that rotates, ends the feed, repeats events, clamps a start and answers whoami a head under a cookie.

## lib/dispatch-keyed-comment.ts

The production check of Dispatch's keyed writes: a comment whose first answer is lost lands once.

```sh
bun scripts/e2e/lib/dispatch-keyed-comment.ts --url https://<dispatch host> \
  --bearer-file <token file> --issue <scratch issue key> [--cli]
```

It reads `/healthz` and fails unless the body says `idempotency_keys: true` (a 503's body included:
the field is a fact of the build), then posts one comment on the issue it names as the bearer's session (`--session <id>`, `deploy-check-<uuid>` by default).
Without `--cli` it posts the comment twice under one `Idempotency-Key`, as a page whose first answer was lost asks again, and requires the repeat to be Dispatch's stored `201` with `Idempotency-Replayed: ?1`, the same comment id and the key echoed on both.
With `--cli` this checkout's `dispatch comment` (`packages/envoy-client/bin/dispatch.ts`, under `DISPATCH_HOST=omp` and a scratch `HOME`) posts it through a proxy on `127.0.0.1` that forwards everything and hands the command a gateway's `502` page in place of Dispatch's answer to its first comment POST;
the command must ask again under that POST's key, be answered the replay and exit 0.
Either way the issue must then hold exactly one comment with the check's body.
Each step prints one JSON line (`healthz`, `post` or `proxy` and `cli`, `comments_with_body`), then `{"ok":true}` and exit 0;
a failed check prints `{"failed": "<why>"}` and exits 1, a usage error exits 2.
The comment stays on the issue, so name a scratch one.
`dispatch-keyed-comment.test.ts` (`bun test scripts/e2e/lib`) runs it against a stand-in Dispatch that keys comments, one that makes every POST, a `/healthz` without the field and a `503` with it, and with `--cli`.

## lib/dispatch-thread-pages.ts

The production check of an issue's thread pages, `order=activity` on `GET /api/v1/issues/{key}/comments`, `/messages` and `/asks`, and of a reply's quote: Verification's `c-production` runs it once production serves the merge.

```sh
bun scripts/e2e/lib/dispatch-thread-pages.ts --url https://<dispatch host> \
  --bearer-file <token file> --issue <scratch issue key> \
  --walk <issue key> [--walk <issue key>...] --weigh <issue key> [--weigh <issue key>...] \
  --time-comments <issue key> --time-messages <issue key> --time-asks <issue key> [--session <id>]
```

The probe names no issue of its own: every key comes from a flag, since this repository is public.
Every flag but `--session` is required, `--walk` and `--weigh` may each be given more than once, and every other flag is given once.
It runs four steps in this order and stops at the first that fails.

The walk reads, on each `--walk` issue, every page of `comments?order=activity&person=in`, `messages?order=activity&person=in`, `messages?order=activity&person=none` and `asks?order=activity&thread=1`, following each `before` until it is null.
It requires the walk to hold the threads that R2, R4 and R5 select from the issue's lists read with no `order` (the ask list with `thread=1`), in their order, each with the `last_activity_at` R2 gives it: the newest `created_at` of its entries, and for an ask also the `at` of the answer and of the resolution it holds now, in UTC and cut to microseconds.
It requires each page's `remaining` to be the number of threads the walk reads after that page, and 0 exactly on the page whose `before` is null.
On the comment page, a thread is held where a person (an author of the kind `user`) wrote in it, where its first comment has an anchor, or where a reply in it shows `reply_block.quote`.
A reply to a block of a post since deleted shows no `quote`, since every answer leaves it out (R8) while the page reads the stored one.
So where such a reply, whose `reply_block.deleted_at` is set, is all that could put a thread on the comment page, the probe cannot tell, accepts the thread on the page or off it, and counts such threads as `either_way`.
On the message pages, a thread whose root the issue's daemon wrote, `legion-daemon:` and the issue's project key, is on neither page.

The weigh reads, on each `--weigh` issue, All's three first pages, `comments?order=activity&person=in`, `messages?order=activity&person=in` and `asks?order=activity&thread=1`, with `Dispatch-Trees: 1`.
It requires each to hold `threads`, `before` and `remaining` and no other member, and each row to equal the row R2 builds for its thread from the lists read with the same header, but for `last_activity_at`.
It prints each page's bytes, and their total against R7's 630,000 bytes as a measurement that fails nothing (`over_bound`), beside the bytes of `GET /api/v1/issues/{key}` and `GET /api/v1/issues/{key}/events?order=desc&limit=200` read with the same header.

The walk and the weigh judge each read against the issue's lists read before the step's reads of that issue and again after them, and only where the two agree, since a busy issue gets writes while it is read.
The two agree for a walk where they select the same threads, and for a page where they give its threads the same rows.
A read whose lists differ is made again, up to three tries, the lists read after one try's reads being the lists read before the next try's, and a read with no try whose lists agree fails its step.

The timing makes the seven first-page reads of R7, each with `Dispatch-Trees: 1`: All's three, Mine's three with `author=` a person's login, and Agents' `messages?order=activity&person=none`.
The comment reads are of the `--time-comments` issue, the message reads of the `--time-messages` issue and the ask reads of the `--time-asks` issue.
Mine's login is the person with the most entries on that issue's list of the route, or, where no person wrote on that one, on the first of its other lists, in the order comments, messages, asks, that a person wrote on, the smaller login at a tie;
an issue no person wrote on fails the step.
An ask's entries are R2's: the ask, each comment whose `ask_id` names it, and the answer and the resolution it holds now.
Each read makes 5 warm-up reads and 30 timed ones, and the step fails where the nearest-rank 90th percentile of the time to the first byte is above 200 ms.
That time includes the network from where the probe runs, so it is more than the time at the server.

The quote step writes on `--issue`, as the bearer's session (`--session <id>`, `thread-pages-check-<uuid>` by default), a comment and an issue message whose one block holds the word `quokka` twice.
It replies to each block with `quote` `quokka` and `occurrence` 1, and requires both values back in `reply_block` from `GET /api/v1/comments/{id}` and `GET /api/v1/issues/{key}/messages/{id}` of each reply.
The four posts stay on the issue, so name a scratch one.

Each step prints one JSON line per read it judges (`walk` per page, `weigh` per page and one total line per issue, `time` per read with its `p90_ms`, `quote` per read-back), then `{"ok":true}` and exit 0.
A failed step prints `{"ok":false,"step":"<step>","read":"<method and path it read>","why":"<why>"}` and exits 1, and a usage error exits 2.
A build before the pages answers the bare list to `order=activity`, so against it the probe prints `{"ok":false,"step":"walk","read":"GET /api/v1/issues/<key>/comments?order=activity&person=in",…}` at its first page read.
A step fails where a read answers other than `200`, or `201` for a write, where a page read answers the bare list or no page, where a walk leaves out, adds, reorders or misdates a thread, and where a page's `remaining` is not the number of threads after it.
It fails too where a page holds another member or a row the lists do not give, where no try's lists agree, where a timed read's percentile is above 200 ms, and where a reply's read-back holds no `quote` or another one.
`dispatch-thread-pages.test.ts` (`bun test scripts/e2e/lib`) runs it against a stand-in Dispatch whose pages agree with its lists, one whose comment page leaves out the thread the lists cannot tell, one that answers the bare list, one whose page leaves out a thread, one whose page's `remaining` is one too many, one whose first comment list misses a reply, one whose first pages weigh over 630,000 bytes, one whose pages hold another member or another row, one whose Agents page answers late and one whose read-back holds no `quote`, and without each required flag.

## lib/stage4b-tools.jq

What a tool returned in a role's Oh My Pi session, for a Stage 4b checkpoint to prove a tool ran rather than that the model said it did.
`assistant_said ISSUE ROLE TEXT` reads the claim's assistant turns, the reply text and each tool call's arguments, so it proves what the model wrote;
the session's `toolResult` entries are what the tools answered.
The tool helpers take SESSION, the session file a checkpoint fetched once (`claim_session_text`) and keeps as evidence, so one fetch is what every assertion judges and the bytes kept are the bytes judged:
`tool_ran SESSION TOOL` holds when one call of TOOL in the session returned without error, `tool_result_said SESSION TOOL TEXT` when such a result's text carries TEXT, literally and case-sensitively, and `tool_result_answered
SESSION TOOL ARGS TEXT` when such a result's call carried ARGS too, judged on the argument that carries the call's target and never on the model's `i` intent, which Oh My Pi puts in every tool's arguments (an intent could name a command the call never ran, `gh api graphql` in the intent of a `gh pr view`, or `skill://fixture-omp-skill` on a read of the skill's file path):
for `bash`, ARGS must be in the call's `command`;
for `read`, in its `path`; for every other tool, in its arguments object with `i` removed, as JSON text, which is the device's content for a write to `xd://<name>` (the hover of one file among the lsp tool's hovers, `NoSuchSymbol` among the codegraph calls, an edit's `input`, since Oh My Pi's edit has no path argument).
A bash call dispatched through `eval`, or through a write to `xd://bash` whose content is no JSON object, has no `command`, so a bound bash assertion does not see it, while `tool_result_said SESSION bash TEXT` still counts it.
A result is TOOL's by the call it answers, never by the `toolName` it records:
the model calls a tool by its name, by a `write` to its device `xd://<name>`, or by `eval` code calling `tool.<name>(…)`, and a write to the device records `toolName: "write"`, the device's name only in the paired call's `arguments.path`.
The library pairs each result with its call by `toolCallId`, judges the call with `lib/omp-tool-calls.jq`'s `calls`, the one rule every live proof uses for "the agent called this tool", and keeps the call's arguments (`call_arguments`, as JSON text) on the result.
An error result (`isError` true; a `bash` whose command exited 1 after printing what was wanted) never counts, and a result whose call the session no longer holds is no tool's.
`tool_results(name)` (each `{toolCallId, isError, text, arguments}`), `tool_result_texts(name)` (the non-error texts, for a checkpoint's note to quote), `tool_result_quote($lead; $max)` (one result on one line, for a fail line to quote), `arguments_carry(name; $args)` (whether a result's call carried `$args`:
its `command` for bash, its `path` for read, its arguments without `i` as JSON text otherwise), `tool_ran(name)`, `tool_result_said(name; $text)` and `tool_result_answered(name; $args; $text)` take the session's text read with `jq -R -s` and are loaded with `jq -L scripts/e2e/lib 'include "stage4b-tools"; …'` (the script's `session_jq SESSION
JQ-ARGS…`).

`lib/stage4b-tools.test.ts` (`bun test scripts/e2e/lib`, which CI runs) lifts the three helpers from the script by name and runs them over `lib/testdata/stage4b-tools-session.jsonl`, a session an implementer pod wrote:
`eval` returned `42`; the `lsp` device's two writes are `lsp`'s results and a `write`'s alike, each carrying its call's `action`;
the Go version is in the session only in a `bash` that exited 1 and the browser's refusal only in an `eval` that errored, and each is refused;
`notebook`, which never ran, is the never-ran control;
a word the model wrote in a call's arguments, which `assistant_said` accepts, is refused as a tool's answer;
the hover's text is no answer of the status call;
a composed `bash` call whose intent names `gh api graphql` beside a `gh pr view` command is refused for `gh api graphql`, where the fixture's real `gh api graphql` call, which answered the implement App's bot login as it was when the session was recorded, is accepted;
a composed `read` of `.omp/skills/fixture-omp-skill/SKILL.md` whose intent names `skill://fixture-omp-skill` is refused for the `skill://`, where a read whose `path` is the `skill://` is accepted;
a composed `lsp` hover called by name on `greet.ts` whose intent names `greet.go` is refused for `greet.go` and accepted for `greet.ts`, and a `codegraph` call whose intent alone names `NoSuchSymbol` is not the control (`codegraph_control`'s selector) where one whose `query` names it is;
and a `bash` call dispatched through `eval`, which has no `command`, is counted by `tool_result_said` and not by a bound `tool_result_answered`.
