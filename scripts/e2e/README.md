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

The whole-daemon tests that drive no agent and carry no build tag are not scripts:
they are Go tests of `packages/daemon/internal/daemon` that the `daemon-live` job of `ci.yaml` runs by name, and each test's own header says what it proves and what it needs.
The whole-daemon tests that drive real Oh My Pi panes are not scripts either:
`TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive`, `TestTheOperatorAndTheControllerCompactAClaimsSessionAndStartItFreshLive` and `TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive` are Go tests of that package, which run the pinned Oh My Pi against model stand-ins of their own and which the `agent-harness` job of `ci.yaml` runs by name.

Each item below names a script, then what it proves.

- `stage1-skeleton.sh`

  `legion start` boots against a local Postgres, serves `/healthz` and `GET /legion/v1/state`, answers `GET /readyz` 200 once it serves, read after `/healthz` at the first boot and again after the restart, since the readiness latch is one-way and the booting process's own, so a daemon that answers `/healthz` while it never latches is what each of the two reads catches;
  answers `legion state` with the 22-row capability report on it (`resource-limits` open under tmux, carrying the `capabilities.decided` line to write;
  `pool-capacity` present, since tmux runs no probe pod; `repository-cache-room` present with `source` `caches`, since tmux runs no repository cache), registers itself in the Go daemon's own legions registry, survives a restart against the same store with its first boot time intact, refuses a wrong Postgres password at once by the host and never by the password, and, as a second daemon behind a proxy that resets its first two connections to that Postgres, opens its store by trying again 1 s and then 2 s later, and serves;
  a second `legion start` of the project, while its daemon serves, waits on the project's hold and does not serve, and boots once the first daemon has stopped, which frees the hold

- `stage4a-sandbox-runtime.sh`

  the Agent Sandbox runtime (`internal/runtime/sandbox`) on the production cluster, driven through the Legion daemon's restricted identity and nothing more, every check of the run keeping its sessions in a scratch Postgres of the run's own (`session_store: postgres`;
  the daemon requires a store that keeps sessions in a database):
  the Agent Sandbox install check accepts and refuses by name;
  the image probe Sandbox passes; a root provisions its workspace, registers, runs under gVisor and adopts its working copy's author;
  every container of its pod reserves the issue pod's one cpu and memory reservation with request equal to limit (the rig's overrides and the daemon's defaults both), the pod is `Guaranteed` with no affinity, and the checkpoint reads that one reservation, which all its roles share, back inside the pod:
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

  the daemon's clean stop of a dead role's Envoy session, measured (INFRA-392), against a listener and a NATS built from this checkout and an Anthropic Messages stand-in the panes call, over a real `legion start` daemon under `runtime: tmux` with a private tmux server of its own:
  an architect on Oh My Pi registers, and its `omp` under `legion worker-shim`, `SIGKILL`ed in its pane, is read `gone` by `GET /v1/registry/<session>?include=unresponsive` within ten seconds, the latency measured and printed, with the daemon's own log line naming the session it stopped.
  The listener's gone horizon is 90 seconds, so the ten seconds measure the clean stop and not the horizon;
  the run carries its own negative control's first half: an Oh My Pi the script starts on the same listener, launched by no daemon and under no shim, `SIGKILL`ed at the same mark, does not read `gone` at the ten seconds by which the architect's session must, and a `gone` there fails the check;
  its second half, that such a session reaches `gone` only past the horizon, is `packages/envoy-client/test/session-stall.ts`'s.
  `CLEAN_SESSION_STOP_HEARTBEAT_MS` (default 5000) is how often every session of the run heartbeats its registration: the heartbeat decides how often a kill lands just after a registration, which is the window a clean stop dated before the moment its probe judged refused a stop that was owed in (dispatch://INFRA-2064), so a small value makes a kill inside that window likely (3 of 4 runs at main with 500) and the defect's reproduction a command rather than an edit.
  The `tmux-scripts` leg of the `agent-harness` job runs it, with `LEGION_TEST_OMP` and `LEGION_TEST_PG_DSN` from the job and no model key

- `claude-backend-tmux.sh`

  a tool, not a proof: the Claude Code test deployment a person runs by hand, from a devbox or a Legion issue pod, for the production check `c-real`, and no CI job runs it.
  `worker_backends` on tmux: an implementer the daemon runs on Claude Code (`legion claude-bridge -- claude -p`) registers its Claude Code transcript as its session, takes its phase, is reminded by Claude Code's own `Stop` hook when a turn of its ends with that phase still open, completes it through the `legion` MCP tool's `handoff_complete` naming the Dispatch handoff record it wrote under that session beside its pushed commit, which changes nothing under `.legion/`, and, its pane killed, relaunches with `claude --resume` into the same session id, its earlier turns unchanged on disk and in its context.
  Its Oh My Pi tester then sends the issue back from testing once with the verdict `fail`, naming one correction, for a second implementer step, whose start the daemon reads with the Claude Code implementer live, and which the implementer ends by pushing that correction to the same pull request and completing again.
  With no `docker` on `PATH` it runs Postgres on the host's `legion-testpg` and NATS with `go run` of the nats-server `packages/envoy/go.mod` pins, and with no `claude` it installs the Claude Code `/opt/legion/claude-code` pins with `npm ci` and runs that.
  Run inside a Legion role's process, as in an issue pod, it first drops the role's own environment, and `LEGION_E2E_PROOF_HUMAN_SECRET` names a broker proxy profile of the proof human's App, which the driver's own `gh` alone runs through.
  With no `LEGION_E2E_REVIEW_APP_KEY_COMMAND` it takes the proxy route, where both roles act as the implement App and every GitHub call made with a role's credential goes through the secrets broker's airlock proxy.
  Before its teardown it reads its own Claude Code step's record with `step-models-check.sh`, which judges that second step and whose `--lower-one` control must fail it.
  Devbox, from the operator's own session, or Legion issue pod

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

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run by hand
  at a branch's head alone, two issue pods Legion's own loader, `sandboxOptions` and Sandbox runtime
  build hold one clone of `tmux/tmux`, with no legacy repository directory or mount, narrow refs,
  no tags and a default-branch-only repository cache

- `issue-pod-start-kind.sh`

  on two throwaway kind clusters with Agent Sandbox v1.0.3 and gVisor, made one after the other on one host, run by hand at a branch's head alone, the second of two issue pods of `rust-lang/crates.io-index` that Legion's own loader, `sandboxOptions` and Sandbox runtime build runs its `workspace-init` in at most half the time at the head that it takes at the base, the head's merge base with `main`, each arm on its own commit's worker image;
  at the head that pod's log gives each step's duration, and the durations add up to the run within 10 s, and in both arms its workspace holds the whole tree of a tip of the default branch with no change

- `issue-pod-start-small-kind.sh`

  `issue-pod-start-kind.sh` on `tmux/tmux`, where the head's `workspace-init` runs at most 10 s longer than the base's: a pod of a small repository starts no slower

- `tar-pin.sh`

  run on a GitHub-hosted runner by `tar-pin.yaml`, each day on `main` and at a branch's head on a dispatch, the GNU tar pin of `worker.Dockerfile` is the newest tar of Ubuntu 26.04's `resolute-security main`, read through apt from the archive's signed Sources index, whose stanza gives the pin's two SHA-256s, else the run prints the three `ARG` lines of the newer version to paste;
  and the stock tars of Debian 13 and Ubuntu 26.04 still fail the image's tar checks, with `openat2` answering and under `openat2-enosys`, each in the one shape that makes the custom tar needed, while a stock tar that passes them fails the run, saying that the custom tar can go for its family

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
  Run against a base binary (`DISPATCH_BIN`) or the command of the commit before INFRA-5491 (`DISPATCH_CLI`), it is the change's negative control

- `hook-prompt-two-builds.sh`

  Runs `TestIdleReleaseAndWake/TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce` with a real daemon, listener, JetStream and loopback PostgreSQL.
  Without `--legacy-case`, use `legion-v23.21.0` as `--base-commit`.
  The base daemon delivers both prompts with the base listener but loses them at this checkout's default 404 refusal.
  This checkout's daemon waits and delivers each prompt once with this checkout's listener.

  For `--legacy-case`, use `--base-commit 2326c5d65772d3fbd040d91e70b8c8c314f32a88`.
  The script patches only the archived tests and builds the listener from this checkout.

  - `keep` enables `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`.
    Both publishes get 202 before the next holder receives both prompts.

  - `keep-with-stopped-agent` also verifies a matching stopped agent and an answering project before either publish.

  - `refuse` turns the setting off.
    The script reports `EXPECTED REFUSAL` only if both replies are 404 and the subtest fails on the delivery timeout.

  Run from a full checkout with `go`, `git`, `tar` and `jj`.
  Set `LEGION_TEST_PG_DSN` to dedicated loopback PostgreSQL where the test can create and drop databases.
  Never use a sessions database.
  Leave both NATS URLs unset to use Docker, or start your own loopback JetStream server:

  ```bash
  nats_store=$(mktemp -d "${TMPDIR:-/tmp}/hook-prompt-nats.XXXXXXXX")
  go run github.com/nats-io/nats-server/v2@v2.15.1 -a 127.0.0.1 -js -p 4222 -m 8222 -sd "$nats_store"
  ```

  The test empties that server's streams.
  Never use a shared server or a local port forward to one.
  Both URLs must use `127.0.0.1` or `[::1]` with explicit ports and no credentials, paths, queries or fragments.

  ```bash
  LEGION_TEST_PG_DSN='postgres://test@127.0.0.1:5432/legion_test?sslmode=disable' \
    LEGION_TEST_NATS_URL=nats://127.0.0.1:4222 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:8222 \
    bash scripts/e2e/hook-prompt-two-builds.sh --base-commit 2326c5d65772d3fbd040d91e70b8c8c314f32a88 --legacy-case keep
  ```

  Stop NATS and remove `$nats_store` when the proof ends.
  The legacy log prints the Go verdict and HTTP replies.
  A build failure, skip or missing verdict cannot pass.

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

- `live-rig-smoke.sh`

  the rig the daemon's live proofs run on ([`packages/daemon/internal/daemon/RIG.md`](../../packages/daemon/internal/daemon/RIG.md)) boots, and its parts work together, one step each, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names, with the Envoy listener release production pins, built from its own commit and run with production's 5-minute session age, a `nats-server` of the run's own with the grants production renders, two real `legion worker-shim` processes around real Oh My Pi sessions with this checkout's two plugins, an implementer and the project's controller, and a scratch Dispatch that publishes its events on the rig's NATS:
  the listener is the pinned build, and the implementer's session registers with it and holds its role;
  each process reaches NATS as its own user, and a client that presents no credential is refused a publish to a role's subject;
  the daemon reads the claim ready through the real shim, its task answered by the model the run took;
  a role message reaches the session's transcript once;
  the scratch Dispatch's event is stored on the rig's stream;
  the daemon restarts on its own port and the shim binds to it again;
  the front refuses a session's registration and then lets it through;
  the controller runs in its own window and holds its role, and a tick reaches its transcript once;
  and the run's teardown read names the rig's processes, of which a killed process group leaves none.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git`, `jj` 0.38 or later and `bun`; no cluster, no container and no tmux, so a Legion pod runs it, on the model gateway or on the stand-in, and the `live-rig-smoke` leg of ci.yaml's `agent-harness` job runs it on the stand-in



- `approved-version-news.sh`

  a tool, not a proof: real Oh My Pi sessions on a real model, on this checkout's role prompts and on the base commit's, answer an approved new version of a design, for the person who decides on the prompts, and no CI job runs it.
  It runs once the benchmark `BenchmarkRealSessionsTellAndAnswerANewVersion` (`packages/daemon/internal/daemon`), which is part two of dispatch://INFRA-175's check `c-live`: three runs of each of three steps in each arm it runs in, `a4` and `answers` in the head arm alone since each one's base arm passed every run of the measurement that retired it, so `off` is the one step whose control can bite at its base:
  an architect that writes a new version tells the holders with its own Envoy message, a child's own architect once its parent's review approved the version, and a reviewer told of an approved version moves its issue back when its review is stale and comments when it is current.
  The steps, their arms and the count of runs are the driver's step table's, which the benchmark prints as its plan and the script reads.
  `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` and `APPROVED_VERSION_NEWS_RUNS` narrow the run to one step, one arm and a count of runs, so one command measures one arm.
  Such a run is a measurement, and its last line reads `MEASURED`, never `PASS`.
  A model and a loopback PostgreSQL; no GitHub, no cluster

- `dispatch-broker.sh`

  a tool, not a proof: the reading a person takes before a deployment first sets `dispatchTokenBroker`, which no CI job runs.
  Every Dispatch client a Legion deployment runs writes with a token the secrets broker issued (dispatch://INFRA-4425's K2 and K4), and a tool's reads go through `dispatch proxy` with one trade for each renewal of the role's token (dispatch://INFRA-4799's C2), driven against the broker's own test rig on a PostgreSQL the caller names, the real Dispatch server this checkout builds on a database of its own behind a recording proxy, and the real clients — the daemon's own Dispatch client, the `dispatch` command, and a process holding the client the pi-envoy plugin builds; each check is a Go benchmark of `packages/daemon/internal/daemon/dispatch_broker_live_test.go`, or for the controller check of `dispatch_broker_controller_live_test.go` beside it, that the script runs once:
  the daemon's client writes on an issue of its project and on an issue of another, an issue message on each and on the other a status and its step, rating, plan and role holder records, each accepted under `DPoP`;
  a write of it whose proof names an origin outside `DISPATCH_PROOF_ORIGINS` is refused 401 `BROKER_TOKEN_PROOF_INVALID`;
  `dispatch whoami`, in a role's environment read from the launch golden `pod-with-dispatch-broker.json`, acts for the role's person and names the project its token names, and without the setting both messages carry `Bearer` and whoami runs under the shared token;
  with a role's token of its project every kind of write a role makes, through the command and through the plugin's client, three writes of the command on another project's issue, and with the daemon's token every method of the daemon's client, is answered 2xx, while with a token of another project each write on the first project's objects is accepted too, but for the daemon script's step record, its rating and its plan, refused 403 `STEP_WRITER`, and its role holders, refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token's session is no daemon's, and an upload into another session's conversation is refused 403 `SESSION_SCOPE`;
  under `dispatch_token_broker` the daemon publishes its project's controller with its broker token through the real workflow boot, registration store and outbox, each mint, registration and boot queuing a publication the outbox sends, so that only the current controller's role, proved with its own broker token, sets P0, while under `dispatch_token_file` the daemon publishes nothing, and with `LEGION_E2E_CONTROLLER=1` the script runs that check, `BenchmarkBrokerDaemonPublishesProjectController`, alone, in place of every other and over `LEGION_E2E_PROXY=1` too;
  and with `LEGION_E2E_PROXY=1`, alone, in place of those, `BenchmarkTheProxyServesAToolRunWithOneTradeForEachRenewal` runs `dispatch proxy` in a role's environment with a Python standard-library client over its unix socket for 480 s, longer than two renewal periods, 420 s, of a 420 s token: a file's version reads back with the bytes uploaded, one comment POST sent twice under one `Idempotency-Key` is answered 201 both times and replayed the second, the client makes at least 2,000 requests and each read is answered 200, and the trades, counted as distinct tokens at the recording proxy, are exactly 3, the second and the third each traded at the half life of the one before, at most 1 + T / (L - 300) and the count the proxy's exit line names, while the same proxy without `DISPATCH_TOKEN_BROKER` exits 2 and runs no command, which takes about nine minutes past the rig's start.
  K2, K4 and C2 each write their tables to `TMPDIR` and log their path; the controller check writes none.
  Each check the mode selects must print its own `--- PASS` line, which [`lib/go-tests-passed.sh`](#libgo-tests-passedsh) reads, and a run whose go test exits 0 fails naming each check that printed none, since a `-bench` that matches no benchmark exits 0 too.
  go test's output is kept in a file under `TMPDIR`, whose path the run prints before go test starts.
  The Envoy listener and GitHub are stand-ins that know no session and no installation; no cluster

- `step-records-read.sh`

  the read, after the merge, of the step records of one issue a deployed Legion ran to done, judged by its plan: `dispatch steps --issue <ISSUE>` and `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z`, each run once in the operator's own shell with the operator's own credential.
  It passes only when each step of the issue's plan, from 1 to its last, has a record in the role the plan names, the retro and the merge each have a record, every record has ended, every record of kind `step` or `retro` names an agent and every record of kind `step` a model;
  a read that lists no record, or that fails, or a plan read that gives no plan of the issue, is `UNKNOWN` and never a pass.
  A deployed Dispatch and the operator's credential; it starts nothing

- `forward-count.sh`

  reads retro and merge returns for a date window from deployed Dispatch, GitHub and the transcript store.
  With readings, it writes a verdict for each project and for the whole window.

- `plan-ratings-read.sh`

  the read, after the merge, of the plan and the ratings of one issue a deployed Legion ran to done: `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z` run once in the operator's own shell with the operator's own credential, and the line of `<ISSUE>` judged.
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

- `envoy-session-delivery.sh`

  every Envoy event reaches a real Oh My Pi session and a real Claude Code session under `legion claude-bridge` exactly once
  — agent sends and Dispatch messages, comments on a followed Dispatch issue (in their publish order), role publishes through the listener, core role publishes through the role lane, and a publish to the team topic both sessions follow
  — also when it was published while the session was killed and resumed, its NATS connection was cut, either of two listeners was killed, or Dispatch was SIGKILLed right after its writes, all built from the checkout, against a model stand-in;
  and a message stored on a session's own agent subject before that session first registers reaches it once;
  with `--build-from` an earlier revision's listener and plugins show the losses under a session restart.
  The `session-scripts` leg of the `agent-harness` job runs it, and its `--plugins-from` and `--resume-plugins-from` forms against the base of the change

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
  — the built binary, the four `legion.yaml`s (the daemon's, the wrong password's, the proxied daemon's and the project's second daemon's), the operator token file and the OMP stub, the daemons' `home` with the plugin manifest, the three state documents, the refusal log, and in `logs/` each daemon's, keeper's and the proxy's log.
  Removed when the run passes; **kept when it fails**, and its path printed, because those documents are the evidence.

- `XDG_STATE_HOME=<work>/xdg` — so the legions registry the run writes is its own, never the box's `~/.local/state/legion/legions.json`.
  The second daemon of the project, which starts while the first serves, runs under `<work>/second-xdg`, a registry of its own: in the first daemon's, the registry would refuse it as already running before its store opened, and it would never reach the project's hold.

- a per-run project key (`E2E` and the sum of the pid and the epoch, modulo 1,000,000), and that key with `R` after it for the daemon behind the proxy, each a Dispatch project key of at most ten characters, which is the one shape the loader takes
  — boots are counted per project, so a fresh key is what makes `boots == 1` true on a store that has served other runs, and the proxied daemon's boot is not counted in it.

- a daemon port the kernel chose, held for the whole run by a keeper ([`lib/rig.sh`](#librigsh)'s `keep_port`, [`lib/held-port.py`](#libheld-portpy)):
  `legion.yaml` names it, and each start serves on a copy of the keeper's socket (`LEGION_LISTEN_FD`, `start_kept`), so the restart serves the same port and nothing else can take it in between;
  the proxied daemon and the second daemon of the project each have a port and a keeper of their own, and the proxy a port the kernel chose;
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
It then runs `legion project set-p0-bound --bound 0 --reason …` and requires exit 1 with the daemon's `400 Bad Request (INVALID_P0_BOUND)` named on stderr, the code the CLI prints beside a coded refusal's status.
Stage 1's daemon has no `dispatch_url`, so it runs no workflow and refuses every valid live change `P0_BOUND_UNAVAILABLE`, and an invalid bound `INVALID_P0_BOUND` first;
this step proves the configured bound and the floor of 1 on the real binary, so it reads neither the counts the `P0:` line gives before the bound nor the words of the refusal.

After any exit — pass, failure, or an interrupt
— the `EXIT` trap removes the container and signals the daemons, the proxy and the keepers;
`docker ps -a --filter name=legion-e2e-pg` comes back empty and nothing is left holding the run's ports.
A failed run prints each log of `<work>/logs` that holds anything: the three daemons' (`daemon.log`, `retry_daemon.log`, `second_daemon.log`), the proxy's and the keepers'.

### How it fails

Every step is fatal and names its reason:
a keeper that never held a port, a wrong password the daemon does not refuse, a refusal that does not name its host or that prints the password, a proxy that exits or holds no port, a first tmux that is a script or mise itself while neither `mise which tmux` nor `PATH` names a real tmux (`real_bin_path` refuses), a daemon that exits before it answers `/healthz` (the run stops at once and names the daemon's exit status; a daemon behind the proxy that exits at the first reset, as one that opens its store once does, stops it there), a `/healthz` that never answers (each poll times out after 2 s:
the kept port queues a request no daemon accepts), a `/readyz` that answers anything but 200 at either boot, behind the proxy or from the second daemon of the project (the failure names the status it got and the body with it, which says whether the daemon called itself starting or stopping), a daemon behind the proxy whose log does not hold exactly its two waits to open the store, attempt `1/10` with `retryIn` `1s` and `2/10` with `2s`, a socket held by any process but the daemon and its keeper, a state document that is not boot 1 with cap 4 and no issues, a `P0:` line that does not report 3 in force and in `legion.yaml` with none set while the daemon runs, a `legion project set-p0-bound --bound 0` that does not exit 1 with the daemon's `400 Bad Request (INVALID_P0_BOUND)` named on stderr, a registry without exactly one entry for this run, a `firstBootAt` that moved across the restart,
a second daemon of the project whose log holds no wait of the boot probe `project lock` naming the first daemon's pid within 30 s, that exits or answers `/healthz` while the first serves, or whose log holds no line that it took the project's hold within 30 s of the first daemon's stop, a state document of the second daemon that is not the project's third boot, a daemon that ignored a stop (SIGKILLed on the way out) or exited non-zero on one.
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

## claude-backend-tmux.sh

```sh
LEGION_E2E_MODEL_ROUTE=gateway LEGION_E2E_CLAUDE_KEY_FILE=<file holding an Anthropic API key> LEGION_E2E_MODEL_GATEWAY_URL=<gateway>/anthropic \
LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/claude-backend-tmux.sh     # → "claude backend e2e: PASS", exit 0
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file> \
LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/claude-backend-tmux.sh     # the same, for a devbox with no Hawk gateway: one key file for both halves
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> LEGION_E2E_MODEL_BASE_URL=<gateway base URL> \
LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
  bash scripts/e2e/claude-backend-tmux.sh     # the same through an Anthropic-compatible model gateway: no Anthropic key
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file> \
  bash scripts/e2e/claude-backend-tmux.sh     # the same on the proxy route: no review App key command, both roles the implement App
LEGION_E2E_PROOF_HUMAN_SECRET=GITHUB_APP_SJAWHAR_AGENT \
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> LEGION_E2E_MODEL_BASE_URL=<the in-cluster model gateway's base URL> \
  bash scripts/e2e/claude-backend-tmux.sh     # the same from a Legion issue pod, on the proxy route, whose gh is not the proof human
```

The key file may come from a secret store whose client puts the key in one command's environment (the form `agent-secrets <NAME> -- <command>` takes).
Name the gateway key your deployment issues for proof runs, never a vendor key:
a run on a vendor key exercises no gateway, and the preflight's alias note shows which key the endpoint saw.
The key is written 0600, never printed and never in an argv, and the subshell's `EXIT` trap removes the file however the run ends (a failure, Ctrl-C, or a deadline that kills the shell), where a plain `rm` at the end would leave it behind:

```sh
(
  key=$(mktemp)   # 0600 already
  trap 'rm -f "$key"' EXIT
  <runner> <GATEWAY_KEY_NAME> -- sh -c 'umask 077; printf %s "$<GATEWAY_KEY_NAME>" >"$1"' sh "$key" &&
    LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_MODEL_BASE_URL=<gateway base URL> \
      LEGION_E2E_CLAUDE_KEY_FILE=$key LEGION_E2E_ANTHROPIC_KEY_FILE=$key \
      LEGION_E2E_REVIEW_APP_KEY_COMMAND='<command that prints the review App PEM private key>' \
      bash scripts/e2e/claude-backend-tmux.sh
)
```

**A tool, not a proof: a person runs it by hand, and no CI job runs it.**
[`lib/claude-backend-choices.test.ts`](lib/claude-backend-choices.test.ts) runs in the `test` job, with the rest of `scripts/e2e/lib` (`bun run test:e2e-lib`): it runs the script's own functions against stand-ins for the choices the script makes on the host it runs on — its rig's Postgres and NATS, its Claude Code and Oh My Pi, the real `gh`, `jj`, `tmux` and `bun` its daemon's `PATH` starts with, a Legion role's own environment, the proof human's `gh`, its route to GitHub, and the agents file and the reading of its own step records.
It runs in two places.
On a devbox it runs from the operator's own Oh My Pi session, on either route to GitHub below, and that session's `gh` is the proof human.
In a Legion issue pod it runs on the proxy route, with `LEGION_E2E_MODEL_ROUTE=key-file`, the model gateway's key file as `LEGION_E2E_ANTHROPIC_KEY_FILE`, `LEGION_E2E_MODEL_BASE_URL` the in-cluster model gateway, `LEGION_E2E_PROOF_HUMAN_SECRET=GITHUB_APP_SJAWHAR_AGENT` and no `LEGION_E2E_REVIEW_APP_KEY_COMMAND`.
It drives `worker_backends` on the tmux runtime: a real Go daemon whose `legion.yaml` puts the implementer on Claude Code (`worker_backends:
{implementer: claude}`) drives one scratch Dispatch issue, a real Oh My Pi architect and planner take it to implementing, the implementer runs as `legion claude-bridge -- claude -p …` in its pane, and its completion moves the issue to testing, where the daemon starts an Oh My Pi tester.
That tester's verdict `fail` sends the issue back from testing once, for a second step of the same Claude Code implementer, live in its relaunched pane, which is the step the run's reading of its own step records judges.
The checks:

- `claude-implementer-registers`: the implementer's claim registers its Claude Code transcript, `<state>/claude/<claim token>/projects/<cwd>/<session id>.jsonl`, as its session file and the session id as its session;
  its `claude` runs as a child of the run's `legion claude-bridge`, started with `--session-id <that id>`.
  The parent counts as the bridge only when its executable (`/proc/<pid>/exe`) is the run's `legion` and its arguments, read whole from the NUL-delimited `/proc/<pid>/cmdline` in the shell, are `claude-bridge`, `--` and the run's `claude`, in that order, after the executable's name:
  no other word of the command line counts, the pane's system prompt (past 64 KB, with newlines) included, and no pipe can end early on it.
  A failure prints the claude's ancestry.

- `stop-hook-reminds-the-open-phase`: told to answer in one line of prose and call nothing, the implementer ends a turn with `implementing` still open, so the pane's `legion` MCP server answers Claude Code's `Stop` hook with `{"decision":"block","reason":…}` (`legion_phase_hook`, the hook entries of `packages/claude-envoy/legion/hooks/hooks.json`, the endpoint `packages/claude-envoy/src/legion-phase-hook.ts`).
  The transcript holds that reason as one `Stop
  hook feedback` user turn carrying the reminder's own wording
  — "This reminder repeats at the end of every turn", a sentence of `owedReminder` in `packages/pi-shared/src/phase-stall.ts`, the only reminder text, so a later rewording of the rest of it does not break the proof silently
  — and an assistant turn follows that feedback, so the block carried the turn on in the same session rather than ending it.
  The run moves no `LEGION_STALL_*` number:
  this first reminder of a run is the hook's own answer as the turn settles, not a timer's, and the instruction before it resets the run of reminders, so no wait here rides on those four delays.

- `claude-implementer-handoff`: told through Dispatch to make the spec's one-file change, push it, write its handoff with `dispatch handoff-write`, open a pull request from the issue branch and call the `legion` tool's `handoff_complete`, it does:
  the daemon records the completion's Dispatch handoff record, which Dispatch holds as the issue's `implement` handoff written by the implementer's claim session (its Claude Code session, `assert_handoff_record`), and its commit, which the implement App authored and committed, which is on `sjawhar/legion-smoke` and which changes nothing under `.legion/`, and the transcript holds the `mcp__legion__legion` call with a result that is not an error.
  Exactly one pull request is open on `legion/<issue>` at the completion, and the teardown closes it.
  The daemon refuses a completion of implementing with none open, unless GitHub cannot be read or a merged one is recorded (`HANDOFF_NO_PULL_REQUEST`).

- `claude-background-tasks`: the implementer's Claude Code carries no `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS` and keeps `CLAUDE_CODE_DISABLE_CRON=1`, read once from `/proc/<pid>/environ` (the runtime never sets the first,
  so an operator who wants background tasks off sets it itself).
  Told to start a background `Bash` job (`run_in_background`) and a background `Task` subagent, each sleeping 90 s behind a marker of the run's own, and to end its turn at once, it does:
  the two calls are read from the transcript's tool calls rather than from its prose, the claim goes idle with the job's file still unwritten, and the daemon then has the claim working on no delivery of its own
  — the turn Claude Code starts when a background result lands, which the bridge reports as `agent_start`…`agent_end`.
  Each result is read in the turn it starts:
  the reply naming it is written past the offset the first turn ended at, so neither line can be that turn's own prose, and the bash job's file carries its marker.
  The implementer's phase is complete by here, so these turns are its own and no `Stop` hook reminder rides on them.

- `kill-resumes-the-same-claude-session`:
  its pane killed, the claim relaunches one generation on, registers the same session id and transcript path, runs `claude --resume <that id>`, and the transcript's bytes from before the kill are unchanged.
  The resumed session, asked to quote the marker its earlier instruction carried, quotes it, so the earlier turns are in its context and not only on disk.

- `claude-implementer-second-step`: the run sends the issue back from testing once, for a second implementer step, which `step-models-c-real` judges.
  The check first waits for the Oh My Pi tester the daemon started at the implementer's handoff to register, and reads the one file the pull request changes.
  Told through Dispatch to fail the change, the tester records its test handoff with the verdict `fail`, naming one correction the spec permits (a line of the run's own appended to the end of that file), and calls `handoff_complete` with that verdict and no `return_to`, changing no file itself.
  The issue returns to implementing at review round 0, since a tester's fail is no review round, the daemon records the tester's verdict `fail`, and Dispatch holds the tester's record ([`assert_handoff_record`](#libworkflowsh)).
  The new step starts with the Claude Code implementer live, so the daemon reads its calls at that start:
  the check waits up to 120 s for the daemon log's `workflow: a step used a read of its agent's calls` line with `side` `start`, `kind` `step` and the implementer's claim token, and a run whose start read never comes fails here by name rather than at the reading.
  Once the step's task has reached the implementer's session and the turn that answers it has ended, with the claim idle and holding no task, the implementer is told to make that correction, commit it on the issue branch, push it to the same pull request, write its handoff with `dispatch handoff-write` and call `handoff_complete` again.
  It then ends its turn with a closing reply of about 800 words: the comparator refuses a step with a response ending within 2 s of either read, past the one that holds the completion call, and in an issue pod a one-line closing reply ended 1.310 s after the end read and one of about 200 words 1.989 s after it.
  The issue returns to testing at review round 0 on the completion's new Dispatch record and a new commit, which the implement App authored and committed, which is the tip of `legion/<issue>` on `sjawhar/legion-smoke`, and whose copy of the file ends with the correction's line.

- `every-launch-endpoint-checked`: every pane the daemon launched, Oh My Pi or Claude Code, was checked by the watcher before it registered.
  The watcher reads an agent's environment once, NUL-delimited;
  an environment it cannot read is not checked, never clean, and is recorded with why in the evidence's `pane-endpoints-unchecked.txt`, which this check's failure names.

- `step-models-c-real`: before the teardown the run reads its own Claude Code step's record, as an operator reads one with [`step-models-check.sh`](#step-models-checksh).
  The step it judges is the implementer's second, from `claude-implementer-second-step`: the comparator takes a step only on one read of its agent's calls at its start and one at its end, the daemon reads at a step's start only an agent whose launch is live then (`keepStartTotals`, `packages/daemon/internal/workflow/step_models.go`), and the implementer's first step started before its claim launched.
  It writes the agents file `step-models/agents.json` in the evidence directory from `legion claims list`: each claim with a session file, by claim token, with its transcript copied beside the file and named by that copy, its harness `claude` for the implementer and `omp` for every other role, and its `setModel` read from the run's own settings, never from a record.
  The Claude Code claim's is `anthropic/` and the `model` of its claim directory's `settings.json`, and an Oh My Pi claim's is the `modelRoles` default of the run's Oh My Pi profile's `config.yml`; a copy of each settings file is kept beside the agents file.
  It then runs `step-models-check.sh --issue <issue> --daemon-log <evidence>/logs/daemon.log --agents <that file>` against the run's own Dispatch, as the daemon's Go live proofs run it: a `dispatch` first on its `PATH` runs this checkout's CLI under `bun`, `DISPATCH_URL` is the scratch Dispatch and `DISPATCH_TOKEN_FILE` the run's agent token, and nothing else of the caller's environment reaches it but `PATH` and the run's mark, so no Dispatch, token or session of an operator's shell is read.
  The first output must hold the comparator's line `PASS: c-real: harness claude: …`, and the same reading with `--lower-one`, its negative control, its line `FAIL: c-real: harness claude: …`: that reading's `c-real: FAIL`, its last line but one, is the verdict over every harness, which an Oh My Pi step's fault alone would make.
  Both outputs are in the run's notes and in the evidence's `step-models-check.txt` and `step-models-check-lower-one.txt`.
  The first reading's own `c-real` verdict covers every harness of the agents file: it is noted whatever it is and fails nothing, since this run exists for `c-real`'s Claude Code half.

Inputs.
The App inputs ([`lib/github-apps.sh`](#libgithub-appssh)) name the role Apps and pick the route to GitHub:
`LEGION_E2E_REVIEW_APP_KEY_COMMAND`, shell text that prints the review App's PEM private key on stdout, takes the key route where it is given, set even to an empty value, which that route refuses by name, and the proxy route where it is unset (below).
`LEGION_E2E_IMPLEMENT_APP_ID` is optional on either route, and `LEGION_E2E_IMPLEMENT_APP_SECRET` and `LEGION_E2E_REVIEW_APP_ID` are optional on the key route; a run here sets none of them and takes this deployment's own.
The proxy route reads neither of those two, so it refuses a run that sets either, or the retired `LEGION_E2E_REVIEW_APP_SECRET`, by name and without printing the value.
`LEGION_E2E_MODEL_ROUTE` (required; the run takes no default for it) picks the Oh My Pi agents' route, every pane on the run's Oh My Pi profile — the architect's, the planner's and, once the implementer's completion moves the issue to testing, the tester's:

- `gateway`: the Hawk model gateway, with `LEGION_E2E_MODEL_GATEWAY_URL` (required in this mode) and `hawk-token` on `PATH` ([`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)).

- `key-file`: `LEGION_E2E_ANTHROPIC_KEY_FILE` (required in this mode unless `LEGION_E2E_CLAUDE_KEY_FILE` names the file), a 0600 file holding a plaintext key for the model endpoint, for a devbox with no Hawk gateway at all ([`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)).
  `hawk-token` is not required here.

`prerequisites` refuses any other value, naming it, before it writes anything.

`LEGION_E2E_CLAUDE_KEY_FILE` names a file holding the key the Claude Code implementer reaches its model with.
It is required under `gateway`; under `key-file`, left unset, it falls back to `LEGION_E2E_ANTHROPIC_KEY_FILE`, so one key file serves both halves of the run, and naming both puts the Claude Code pane on `LEGION_E2E_CLAUDE_KEY_FILE` and the Oh My Pi agents on `LEGION_E2E_ANTHROPIC_KEY_FILE`, with both paths in the run's notes.
`LEGION_E2E_MODEL_BASE_URL` (optional; an `http://` or `https://` URL with no credentials, refused by name otherwise) is the endpoint those keys are for, Anthropic's own when unset:
an Anthropic-compatible model gateway (a LiteLLM proxy, say) whose gateway key the key file holds, so the run needs no Anthropic key.
The Claude Code pane calls it under either route, as `ANTHROPIC_BASE_URL` in the run's `legion.yaml` (`runtime.tmux.pane_env`, a plain value every pane carries;
an Oh My Pi pane calls its own profile's `baseUrl`, which outranks it), and under `key-file` the Oh My Pi agents' profile names it as the `anthropic` provider's `baseUrl` (`--base-url`).
`prerequisites` refuses a run with neither key file, naming the variables, before it writes anything, and refuses a key the endpoint's `GET /v1/models` does not accept (the key goes by a 0600 header file, never an argv).
With `LEGION_E2E_MODEL_BASE_URL` named it holds that endpoint to more ([`lib/model-endpoint.sh`](#libmodel-endpointsh)):
`GET /v1/models` with no key must not answer 200, or the endpoint checks no key;
the alias its `GET /key/info` names for the key is noted (or that it names none); and the agents' key file, when it is another file, is held to the same.
The run copies the pane's key once into its work directory, 0600, and writes the implementer's claim directory (`<state>/claude/<claim token>`, which the daemon creates only when missing) before the claim exists:
a `settings.json` whose `apiKeyHelper` is a command that prints that copy, and whose `model` is `claude-sonnet-5`.
So no pane's environment carries `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_OAUTH_TOKEN`, `ANTHROPIC_FOUNDRY_API_KEY` or `CLAUDE_CODE_OAUTH_TOKEN`, which the watcher checks for every agent process, and the key is in no argv and no transcript.
`CLAUDE_E2E_EVIDENCE_DIR` names the evidence directory; by default it is a fresh one under `/tmp`.
`LEGION_E2E_PROOF_HUMAN_SECRET` (optional, no default) gives the run its proof human where the caller's `gh` is not it, as in a Legion issue pod (the proof human, below).

The rig is a scratch Legion deployment of the run's own, with no GitHub ingress bridge:
scratch Postgres, NATS, Envoy listener and native Dispatch from [`lib/rig.sh`](#librigsh), the workflow's vocabulary from [`lib/workflow.sh`](#libworkflowsh), the transcript checks from [`lib/claude-transcript.sh`](#libclaude-transcriptsh) over the transcript's file on the devbox, `admission_cap: 1`, and the design gate off, so the architect's gate registration starts planning with no approval.
Postgres and NATS are docker containers where `docker` is on `PATH`.
Where it is not, as in a Legion issue pod, Postgres is a private cluster of the host's `legion-testpg` (with `psql`, which creates its `dispatch` database and reads the daemon's database there, where with `docker` the run reads it with `docker exec … psql`), its data directory in the run's work directory (`LEGION_TESTPG_DIR`) and its log the evidence's `logs/postgres.log`, on a loopback port the kernel picked for user `legion_e2ecc` with no password;
and NATS is `go run github.com/nats-io/nats-server/v2@<version>`, the version `go list -m` reads from `packages/envoy/go.mod`, waited for up to 300 s, since `go run` builds it first.
`prerequisites` refuses a host with neither `docker` nor `legion-testpg`, naming both.
Both DSNs the run writes (`legion.yaml`'s `postgres_dsn` and Dispatch's `DATABASE_URL`) name whichever server started, and the run's notes say which it was.
The daemon is started with the real `gh`, `jj`, `tmux` and `bun` first on its `PATH`, which every pane inherits ([`real_bin_path`](#librigsh):
the run's own `HOME` hides mise's global config from the box's shims, where a pane's `jj` shim hands the call back to itself, exit 127): each is the one `mise which` names, and where mise pins none, as in a Legion issue pod, the first on `PATH` that is the program itself, past the pod's wrapper scripts, so each must be pinned in mise or have its real binary on `PATH`.
Every Oh My Pi pane runs the build `.omp-pin` names (`omp_invocation: mise x <pin> -- omp`), which the run first installs with `mise install` when mise has none, unless `LEGION_OMP_PATH` is set, as a Legion issue pod sets it to its own Oh My Pi:
that binary outranks the invocation, so the run installs nothing, both plugin installs run that binary too ([`lib/install-plugin-profile.sh`](#libinstall-plugin-profilesh) `--omp-path`), and its notes name `LEGION_OMP_PATH` and the first line of its `--version`.
`LEGION_CLAUDE_PATH` is set to the `claude` on the operator's `PATH`, `LEGION_BUN_PATH` to that real `bun`, and `LEGION_CLAUDE_PLUGIN_DIR` to the run's own copy of the claude-envoy plugin, which it builds from this checkout into its work directory (`packages/claude-envoy/scripts/build.ts --out`), with `dist/envoy-channel.js` and `legion/` fresh.
That build refuses any Bun but the release the repository's `.bun-version` pins, so the `bun` first on the run's `PATH` must be that release:
`prerequisites` compares `bun --version` with the pin and refuses another by name.
On a devbox whose version manager defaults to another release, put the pinned release's own `bin` directory first on `PATH` for the run.
With no `claude` on `PATH` (and `npm` there instead), `prerequisites`, once the proof human and the smoke repository have passed it, installs the Claude Code `/opt/legion/claude-code` pins as an issue pod's own Claude launch does (`claudeCodeBlock`, `packages/daemon/internal/runtime/sandbox/plugins.go`):
it copies that directory's `package.json` and `package-lock.json` into `$work/claude-code`, runs `npm ci --ignore-scripts --omit=dev` there with a cache in the work directory, which it deletes once `npm ci` has succeeded, and its output in the evidence's `logs/claude-code-install.log`, refuses a binary whose `--version` does not name the release `package.json` pins, naming both, and runs the platform package's own `claude` (`linux-x64` on x86_64, `linux-arm64` on aarch64), which `LEGION_CLAUDE_PATH` then names.
Legion's role Apps reach GitHub by one of two routes (`read_role_apps`, `write_role_apps`).
The key route is the one where `LEGION_E2E_REVIEW_APP_KEY_COMMAND` is given:
the daemon runs the implement App's `token_command`, `agent-secrets <implement App secret> … -- …` (`agent-secrets`, which `prerequisites` requires on `PATH`;
the secret name `LEGION_E2E_IMPLEMENT_APP_SECRET` gives), so that App's installation tokens come from the secrets broker's github-app secret, while the review App's key is resolved before the daemon starts:
`prerequisites` runs `LEGION_E2E_REVIEW_APP_KEY_COMMAND` once, here on the driver, in the operator's own environment, into `$work/app-key/review/key.pem` (0600, in a directory of mode 0700 that cleanup removes on every exit), and the daemon reads it through that App's `private_key_command`, a `cat` of that file, and mints and renews that App's tokens from the key itself.
The proxy route, where no key command is given, is a Legion issue pod's, whose secrets broker serves no review App:
both roles act as the implement App `legion-implementer`, and `legion.yaml`'s `github_apps` names that App's id for both roles with `one_app_for_both_roles: true`, the daemon's setting that takes one App for both roles.
Every GitHub call the run makes with a role's credential goes through the secrets broker's airlock proxy, so no process of the run holds a GitHub token or an App key, only placeholders that the proxy alone replaces.
Each role's `token_command` ([`write_github_apps --proxy`](#libgithub-appssh)) runs a nested `agent-secrets GITHUB_WRITE` run, or `GITHUB_READ` for a read-only request, narrowed with `--target sjawhar/legion-smoke`, and prints a release for `sjawhar` whose token is that run's placeholder, or no installation for any other account.
The driver's proof of the App runs inside an `agent-secrets GITHUB_WRITE --target sjawhar/legion-smoke` run of its own, and the daemon starts inside one such run of six hours (`start_daemon`), whose proxy address, `NO_PROXY` and trust variables the daemon and every process it starts inherit, its panes' `gh` among them.
Right before `legion start`, inside that run, the run's certificate bundle is copied to `airlock-bundle.pem` in the work directory, and `legion.yaml`'s `runtime.tmux.pane_env` names that copy as `GIT_SSL_CAINFO`, in the one block that also holds `ANTHROPIC_BASE_URL` where a model base URL is named, so each pane's `git` trusts the proxy:
the daemon hands a pane no `GIT_SSL_CAINFO` of its own environment.
The listener and Dispatch run outside any proxy run.
On either route `prerequisites` proves each App from a token of its own ([`read_app_logins`](#libworkflowsh)) before the run's first write, and the run's notes name in one line each role's App, by its login and id, and its broker profile, and the proof human's App and profile (`note_github_route`).
The proof human is the devbox's ordinary `gh` acting as `sjawhar-agent[bot]` ([`require_proof_human`](#libworkflowsh)), so the run starts from the operator's own Oh My Pi session.
A Legion issue pod has no such session, and its `gh` acts as the pod's own role App, so there `LEGION_E2E_PROOF_HUMAN_SECRET` names a broker proxy profile of the proof human's App, in the form `agent-secrets <NAME> --target <owner>/<repo> -- <command>` takes:
`agent-secrets` puts a placeholder, never a token, in the variable `<NAME>` and points its command's `HTTPS_PROXY` and CA variables at the broker's proxy, which puts the App's token in place of the placeholder on the smoke repository's calls alone.
The run writes a `gh` of its own into a 0700 directory of its work directory, which runs the real `gh` (the first on `PATH` that is the program itself, past the pod's `/opt/legion/bin/gh`, a wrapper that refuses `GH_TOKEN`) under `agent-secrets <NAME> --target sjawhar/legion-smoke --ttl 2h`, with `GH_TOKEN` the placeholder and a 0700 `GH_CONFIG_DIR` of its own, and puts that directory first on the driver's `PATH`:
every `gh` call of the driver and its libraries, under `timeout` too, then acts as the proof human, which `require_proof_human` holds to `sjawhar-agent[bot]` as on a devbox.
The run's notes name the profile and the real `gh`.
The daemon, the listener and Dispatch are given the `PATH` from before, so none of them, and no pane, finds that `gh`: each keeps its own credentials.
A value that is not letters, digits and underscores, at most 64 and not beginning with a digit, is refused without being printed.
Run inside a Legion role's process (`LEGION_ROLE` set), as in an issue pod, the script first drops that role's own environment, which every process the run starts would otherwise inherit:
its Oh My Pi session and profile (`PI_*`, `OMP_*`, `OMPCODE`), among them the deployment's live session store, which holds every agent's conversation, and the role's own agent directory;
its GitHub routing (`GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST`, and `GIT_CONFIG_COUNT` with its `GIT_CONFIG_KEY_<n>` and `GIT_CONFIG_VALUE_<n>`), whose credential helper hands out the role's own App tokens;
its production Envoy and Dispatch (`ENVOY_*`, `DISPATCH_*`);
and its Legion role (`LEGION_*`), all but the run's own `LEGION_E2E_*` inputs and `LEGION_OMP_PATH`.
Everything else stays, `HOME`, `PATH`, `TMPDIR` and the broker's own `AGENT_SECRETS_*` among it, and the run's notes name each variable it dropped, never a value.
With `LEGION_ROLE` unset, as in an operator's own session, it drops nothing.
The `EXIT` trap stops every process and container, `legion-testpg`'s cluster with `legion-testpg stop` and the `go run` of nats-server with its tree before the sweep of the run's processes, copies every Oh My Pi session and Claude Code transcript into the evidence directory's `transcripts/`, closes any pull request of the run's project, and deletes the issue's branch on the smoke repository.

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
The implementer's completion moves the issue to testing, where the daemon starts an Oh My Pi tester in the same pod.
Every pod of the run keeps its sessions in a scratch session database of the run's own (`session_store: postgres`):
the Oh My Pi sessions of the architect, the planner and the tester are only there, and the implementer's launcher saves its transcript there as a row keyed by the file's absolute path and restores it from there in a replacement pod (`docs/kubernetes.md`, "Where a Claude Code session lives across pods").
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
  The transcript holds the block's reason as one `Stop hook feedback` user turn carrying the reminder's own wording, "This reminder repeats at the end of every turn" (a sentence of `owedReminder` in `packages/pi-shared/src/phase-stall.ts`, the only reminder text, so a later rewording of the rest of it does not break the proof silently), and an assistant turn follows that feedback, so the block carried the turn on in the same session.
  The run moves no `LEGION_STALL_*` number.

- `claude-implementer-handoff`: told through Dispatch to make the spec's one-file change, push it, write its handoff with `dispatch handoff-write`, open a pull request from the issue branch and call the `legion` tool's `handoff_complete`, it does:
  the daemon records the completion's Dispatch handoff record, which Dispatch holds as the issue's `implement` handoff written by the implementer's claim session (its Claude Code session, `assert_handoff_record`), and its commit, which the implement App authored and committed (read with `jj` in the pod's own workspace), which is on `sjawhar/legion-smoke` and which changes nothing under `.legion/`, and the transcript holds the `mcp__legion__legion` call with a result that is not an error.
  Exactly one pull request is open on `legion/<issue>` at the completion, and the teardown closes it.
  The daemon refuses a completion of implementing with none open, unless GitHub cannot be read or a merged one is recorded (`HANDOFF_NO_PULL_REQUEST`).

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
  The tester the daemon started when the issue reached testing ran in that pod too; the check reads neither its claim nor its relaunch.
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
The rig is a scratch Postgres, NATS, Envoy listener and native Dispatch from [`lib/rig.sh`](#librigsh), the workflow's vocabulary from [`lib/workflow.sh`](#libworkflowsh), `admission_cap: 1`, the design gate off, and the smoke repository `sjawhar/legion-smoke`, where the implementer pushes a branch and opens a pull request from it, which the teardown closes
— plus the scratch session database, a second Postgres (the pinned image CI tests against, on tmpfs, `--cpus 1`), whose password reaches docker through an owner-only env file and whose pod-facing URL, `postgres://legion:<password>@<host>:<port>/sessions`, is written only to an owner-only file the providers Secret's `SESSION_DSN` key is made from (`session_dsn_secret: SESSION_DSN`), neither printed.
Its services are dialled from inside a pod, so every one of them binds the address [Pod reachability](#pod-reachability) picks:
the devbox's private address under `aws-private-ip`, on a port the devbox's security group admits from the Legion nodes ([Port admission](#port-admission)), or its loopback under `bridge`, on a port that need only be free on the devbox.
The daemon's and Dispatch's own Postgres is theirs alone and stays on loopback.
Legion's role Apps resolve through the implement App's `token_command` and the review App's `private_key_command`, and in neither mode does the daemon run the operator's key command:
that command runs here, once, in this shell's own environment, and the review App's `private_key_command` is a `cat` of the 0600 file it wrote, under `aws-private-ip` in `$work/app-key` ([`write_github_apps --key-dir`](#libgithub-appssh)) and under `bridge` in the App credential directory below ([Pod reachability](#pod-reachability));
no token and no key passes through this shell either way, and the proof human is the devbox's ordinary `gh` acting as `sjawhar-agent[bot]` ([`require_proof_human`](#libworkflowsh)), so the run starts from the operator's own Oh My Pi session.

Everything the run creates in namespace `legion` carries its own `legion.dev/project` label
— the run's Dispatch project lowercased, which is the daemon's own project token for it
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
   — non-root, read-only root filesystem, every capability dropped, and carrying the same eviction-protection annotation pair a `Guaranteed` Legion issue pod does (`cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, `karpenter.sh/do-not-disrupt: "true"`;
   an issue pod carries the first only while its cpu and memory requests each equal their limit, as the rig's own issue reservation does)
   — without them the bridge pod, alone on its own node, is fair game for GKE's node consolidation mid-run.
   Only the chisel server's *data* ports, the ones the caller names, are on the Service, each a Service port named `p<port>` (here the worker stream's and the session database's);
   its control port is never exposed by the Service or the cluster network, reachable only through `kubectl port-forward` under the operator context.

2. The devbox holds a `kubectl port-forward` to the bridge pod's control port, and a `chisel` client
   — built from pinned source (`go install github.com/jpillora/chisel@v1.11.8`) into the run's scratch directory, never installed system-wide
   — asks the server, over that port-forward, to open one reverse listener per named port, each proxying back to 127.0.0.1 on the devbox, where the caller's services already bind (here the worker stream listener and the scratch Postgres).
   The harness waits for every listener's `tun: proxy#R:<port>=>` line in the bridge pod's log before any pod under test is started.

3. **A dropped `kubectl port-forward` is recovered, not fatal**:
   the watchdog that polls both processes every 5s restarts a dead port-forward itself, on a new local port the kernel chooses.
   It then replaces the chisel client with one that dials that port and asks for the same reverse listeners.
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
  `transcript.log` (the whole run), `harness.log` (the harness's own output, which the `harness` check reads for the test's `--- PASS` line), `runtime.log` (the runtime's and the listener's JSON log lines), and the two namespace snapshots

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

The run passes only when the harness exits 0 and prints `TestStage4aSandboxRuntimeLive`'s own `--- PASS` line, which [`lib/go-tests-passed.sh`](#libgo-tests-passedsh) reads from `harness.log`.
A harness that skipped, or whose `-test.run` matched no test, exits 0 too, so such a run fails at `harness`, naming the test.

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
  bytes from GitHub for the delta (<k> refs)`, with `<m>` under 1 MiB, among the provision's step
  lines (`workspace-init: step <name> took <seconds>s`, which `docs/kubernetes.md` lists), which
  the check reads past.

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
  The harness then patches that Sandbox's pod template (`kubectl patch sandbox <name> --type=json`), recording a daemon below the floor as its pod's maker (`legion.dev/daemon-api-version: "1"`)
  — drift of a kind that breaks the pod, which no running pod can be changed to carry, where a move of the operator's configuration (the disk, the image, a volume) drains and opens no round — and `PodDrift` then names `contract 1, below the floor <floor>` and nothing else, for both workers: the reason the round is opened on.
  Both are tasked, and while only the architect has answered the pod is not replaced:
  over a settle window nothing in it is observed ending, the pod keeps its uid and stays Running, its Sandbox stays `Running`, and both processes probe `Alive`.
  Each worker answers as its own agent in the pod, never as the harness:
  it commits the work it holds in the issue's workspace, pushes it to `legion/S4A-<n>` through the clone's own `legion git-credential` helper, and reports that branch's head, which `git ls-remote` as the same App names on GitHub (the branch is deleted when the run ends, and only while it still names what that push put there).
  With both answers in, `ReplacePod` ends the round:
  each worker's process is observed at its recorded locator as `Gone` or `NotRecordedProcess` with `Displaced` set
  — and never `Gone` without it between its task and its answer, the turn no round may cut — and each resumes from the session the table holds into the one new pod, which reads no drift, where `git ls-remote` as the architect's own App still names the branch at the head the implementer reported: the pushed work outlived the pod that held it.
  Both roles are then suspended, the new pod kept

- `pod-update-fleet`

  one floor reaching every pod made below it, two issues at once (INFRA-419), each issue on a run key of its own (`S4A-<n>`, the FNV-1a hash of the run's project and that checkpoint's name) with an architect and a worker in its own pod.
  `PodDrift` of both pods names nothing before the change.
  The harness then records a daemon below the floor as the maker of both pods (`legion.dev/daemon-api-version: "1"`, `kubectl patch sandbox <name> --type=json` for each), and `PodDrift` then names `contract 1, below the floor <floor>` and nothing else for all four workers: one floor, every pod.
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
  — the Sandbox `Suspended`, its pod waited out, then the Sandbox deleted with the role Secrets it owned.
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
  `runtime.kubernetes.resources.issue.ephemeral_storage` and its request, at most 10Gi on GKE Autopilot, shared by all its roles.

- **GKE Autopilot adds its own NodeAffinity to every `Guaranteed` issue pod.**
  Any pod carrying `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` (an issue pod's annotation while its reservation is `Guaranteed`, as the rig's `liveIssueOverride` is;
  a `Burstable` issue pod omits it, and so does the image probe) is given a `cloud.google.com/extended-duration-pods` NodeAffinity on admission, protecting it from disruption for up to seven days.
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
  `kubectl port-forward` never retries itself, but a drop leaves the bridge pod, its server and its auth as they were.
  So the bridge's watchdog now restarts a dropped port-forward itself, on a new local port, with a new chisel client that dials it.
  Killing the process mid-run, live, let it recover and the run continue.
  The run fails only if a restart can't land within 60s, or the chisel client's own bounded reconnect (`--max-retry-count 30 --max-retry-interval 2s`, not chisel's default of forever) gives up first.

- **A lone pod on its own node is fair game for node consolidation.**
  A bridge pod without the eviction-protection annotations a `Guaranteed` issue pod carries ran fine for ten minutes, then vanished outright mid-run (not a graceful shutdown:
  its chisel client's log shows the connection refused, not closed)
  — consistent with GKE reclaiming the underutilized Node-Auto-Provisioned node it was alone on.
  The watchdog's port-forward recovery is the right answer to a dropped connection, never to the pod itself being gone (every restart attempt correctly failed `NotFound` once it was);
  the actual fix is the same `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` and `karpenter.sh/do-not-disrupt: "true"` pair a `Guaranteed` issue pod already carries, now on the bridge pod too.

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
Its project names no `production_check`, so the role its checks are handed to is the default, the tester.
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
No pod asks for or keeps off a node: each issue pod carries its own disk and the issue pod's one cpu and memory reservation, shared by its roles (docs/kubernetes.md "Issue sizing:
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
  The run takes trees out with `legion issue status --sequence <last_seq>` from the operator shell, the daemon's own write (`operator_backlog`, through [`operator_status`](#libworkflowsh)).

- **`sjawhar/legion-smoke`**: the fixture branch `legion/<tree 2>`, tree 1's pull request, which the merger merges itself while the proof only reads it (`await_merger_merge`), and `done`'s cleanup pull request on `proof/clean-main-<run_label>` (`legsmoke` by default), which the proof human merges.
  The teardown closes any pull request the run left open, such as one from a run that stopped before the merge, and deletes each tree's branch `legion/<tree>`.
  It also closes the cleanup pull request if it is still open, with a comment naming the run, and deletes its branch, when the run stopped after `done` made that branch and before the merge deleted it (a merge GitHub answered with a 504, the wait that timed out, an interrupt;
  [`close_smoke_cleanup`](#libworkflowsh)), and prints the URL of a pull request it could not close.
  Every run's cleanup branch is named for its own identity, so the teardown acts only on the branch the run recorded making:
  a run that never reached the cleanup touches none, an earlier run's included, and `done` fails, naming the branch, when one is there before it makes its own, which it then leaves.
  To go on, delete that branch on `sjawhar/legion-smoke`, which also closes a pull request open on it, and run again.
  Every one of these writes is the proof human's: the devbox `gh`, and for the fixture push the git credential helper the same routing installs.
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
  a park reaches the same durable suspend effect as a close, which deletes the Sandbox with the role Secrets it owned once the pod is gone, so nothing of the parked child is kept and its next `todo` makes the Sandbox afresh.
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
  one of the pod's role shims wins the warm-up lease and builds, the others skip), read from the log of the pod's one `roles` container with `kubectl logs -c roles --timestamps`, each line behind its role's `<role>: ` prefix, and kept, with every role's warm-up line, as `codegraph-warm-up.txt`;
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
  in the pod's one `roles` container, the role-init of the planner's generation is found by its argv and its worker-shim alone gets SIGKILL, after which role-init sends SIGTERM to the role's other processes, waits up to 2 s for them to go and kills what is left;
  the container's launcher, PID 1 of the `roles` container, and every other role's role-init, PID 1 of its own role's PID namespace in this gVisor pod, run on).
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
  the container holds every role's directory under `/var/run/legion/roles` (the control that a cover, not an absent mount, hides each sibling's), while in the implementer's and in the reviewer's namespaces that directory is empty, `/proc` lists one worker-shim, its own, and the `hosts.yml` at its `GH_CONFIG_DIR` hashes to its own `/var/run/legion/roles/<role>/gh` copy in the container and differs from the other's;
  the pod shares no process namespace; the daemon logged `github credential written` for every role of the pod and names no token route;
  GitHub's record of the pull request's head attributes it to the implement App's bot, the head carries no CI-skipping line and has check runs, and the daemon recorded it as the implementer's completion (acceptance 4a);
  no commit of the pull request changes only `.legion/` (`pull_request_legion_only_commits`), and the planner's handoff is a Dispatch record of tree 1's `plan` handoff written by the planner's claim session (`assert_handoff_record`, which every later round's implementer, tester and reviewer handoff passes too);
  the negative control is the same `gh` with `GH_CONFIG_DIR=/nonexistent`, which fails naming `GH_TOKEN`;
  a seventh holder of a gh directory, the controller, both operator-launched and daemon-launched, is proven in the `controller` and `daemon-controller-liveness` items below

- `github-credential-refresh`

  the hour boundary, on the architect (its pod the longest-lived, read first at issue-independence):
  the daemon's lease chain for the sandbox and role (its `written` line, then every `sandbox runtime: github credential refreshed` and every `sandbox runtime: a launch wrote its slot's github credential` of a launch into the kept pod) is judged pair by pair
  — each refresh and each launch write made with the review App, for a lease expiring later than the one it replaced, and each refresh at least fifteen minutes before that lease's expiry; a second `written` line fails
  — however many cycles have elapsed by the time the checkpoint runs;
  a refresh after the read at issue-independence is awaited (a launch write does not count for it), in the same pod by uid, and the architect's `hosts.yml` then changed in place within the kubelet's sync (the propagation delay is noted);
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
  the run assumes, without checking, that the devbox's clock, which dates each start, and the API server's agree within that second, and that by then the Agent Sandbox controller, which creates each pod after the daemon writes its Sandbox, has created the pod of every Sandbox the stopped daemon wrote), a role-private Secret for each role, provisioning in `workspace-init` alone, and the run's reservations:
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
| `sweep` | the checkout's driver, in a container on the kind network, reads the claims, stores the controller's claim `launching`, and launches the controller through the runtime's `Spawn` (`controller-launch`: its Sandbox, its `gvisor` pod and its volume claim on the API server); five `ReconcileOrphans` at grace 0 told the claims read before the launch each leave the Sandbox, its uid unchanged and not terminating, and its volume claim (`sweep-keeps-launched-controller`); with the claim stored `retired`, a sweep deletes the Sandbox, and the API server holds neither it nor its volume claim (`retired-controller-swept`); the driver must exit 0 and print `TestTheControllerOrphanSweepLive`'s own `--- PASS` line ([`lib/go-tests-passed.sh`](#libgo-tests-passedsh)), read from `driver-kept.log` in the run's work directory, which the run removes, while the transcript keeps the driver's output; the `legion` namespace then holds no Sandbox or volume claim |
| `negative-control` | the negative control's driver, on the same store and cluster, makes the same launch and sweep, and a sweep at grace 0 deletes the Sandbox of the controller whose claim the store holds `launching` (`reverted-sweep-deletes-launched-controller`); the driver must exit 0 and print `TestTheControllerOrphanSweepLive`'s own `--- PASS` line ([`lib/go-tests-passed.sh`](#libgo-tests-passedsh)), read from `driver-deleted.log` in the run's work directory, which the run removes, while the transcript keeps the driver's output |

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

## issue-pod-start-kind.sh

```sh
bash scripts/e2e/issue-pod-start-kind.sh     # → "issue pod start kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/issue-pod-start-small-kind.sh     # → "issue pod start small kind e2e: PASS in <n>s", exit 0
```

Where an issue pod of a large repository spends its start, and whether the head halves it.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`, from a checkout whose `HEAD` is pushed to `cybermonklabs/legion`;
it installs kind and takes its node image as `shared-clone-kind.sh` does.
No CI job runs either script: each arm runs the worker image of its own commit, which exists for a pushed branch's head, so a person runs them on such a host at a branch's head, as `shared-clone-kind.sh` is run.

The run has two arms, `base` and then `head`, on the one host, so the ratio compares one machine with itself.
Each arm is a cluster of [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s of its own, `legion-issue-pod-start-<pid>-<arm>`, made and deleted in turn, and deleted on any exit.
`head` is the checkout's commit, and `base` its merge base with `main`, which GitHub's anonymous compare answer names (`https://api.github.com/repos/cybermonklabs/legion/compare/main...<head>`, `.merge_base_commit.sha`), the run's one call to `api.github.com`:
a 403 or a 429 there, the anonymous rate limit, ends the run void, exit 2, naming the answer.
Each arm's pods run `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of its commit>` by digest, and the run fails naming the tag when the registry has none:
`worker-image.yaml` publishes the head's for a pull request's head, and `release.yaml` builds a `main` commit's only for a push whose paths call it, so a base without one needs `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <a branch at the base>`.
Both arms run this checkout's script and driver, which build the same pod for both images, since the pod template, the init container's flags and its environment are the same at both commits.
The driver's `legion.yaml` gives the issue pod a CPU limit of 4 and a memory limit of 12Gi, requesting 500m and 2Gi, and the repository cache 2 CPUs and 4Gi, requesting 500m and 1Gi, the same in both arms (`issuePodStartLiveResources`, `internal/daemon/issue_pod_start_kind_test.go`):
the requests only place the pods on the runner's one node, and the memory limit leaves room for the tree the checkout writes, which gVisor counts as the pod's memory.

The node's local-path volumes, the cache's clone and each issue pod's clone and checkout, go to a host directory with at least 30 GB free, through `kind_sandbox_create`'s `VOLUMES`:
`/mnt/legion-e2e`, made with `sudo`, on a GitHub-hosted runner (`RUNNER_ENVIRONMENT=github-hosted`), and a directory of the run's work directory elsewhere.
Before each arm the run reads that directory's free space, and it ends void, exit 2, naming the bytes it needs and has, below 30 GB.
After each arm's cluster is deleted, the run removes the arm's own subdirectory, which `kind delete cluster` leaves, by its exact path and with a busybox container, since the node and the pods wrote it as their own users.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host, the tools, kind, and the volumes' host directory|
|`arms`|the head is `git rev-parse HEAD`, the base is GitHub's merge base of `main` and the head, and the registry has a worker image of each|
|`binaries`|a static test binary of `TestTwoIssuePodsStartLive` (`internal/daemon/issue_pod_start_live_test.go`, `-tags e2e`), which both arms run|
|`<arm>-disk`|the volumes' host directory has 30 GB free|
|`<arm>-cluster`, `<arm>-agent-sandbox`, `<arm>-gvisor`|as `burstable-kind.sh`'s, through the lib, with the arm's volumes on the host directory|
|`<arm>-images`|the arm's worker image, pulled into the node's containerd|
|`<arm>-launch`|the driver writes the `legion.yaml` and launches the first issue root through the runtime's `Spawn` under `runtimeClassName: gvisor`; once the repository cache that launch made is Ready, it reads the volume the first pod's claim is bound to and ends the first pod through the runtime's `ReleaseIssue`; the script reads GitHub's tip of the default branch with `git ls-remote` (T0), the driver launches the second root, and the script reads the tip again once the driver returns (T1); each launch and the cache have 30 minutes; a container the kernel killed for memory (`OOMKilled`) fails the run, naming it, and so does a second pod whose `workspace-init` the kubelet restarted|
|`<arm>-provision`|the second pod has one `workspace-init=0` init-container status|
|`<arm>-times`|the run of the second pod's `workspace-init`, its `finishedAt` less its `startedAt`, and the time from the pod's creation to its `roles` container's start, which the driver reads from the pod as the API server holds it, in whole seconds|
|`<arm>-log`|`kubectl logs <pod> -c workspace-init` ends with its workspace line; at the head every step line has a duration, and the durations add up to the run within 10 s; at the base, the summary line's two durations, the transfer's and the history check's|
|`<arm>-workspace`|in the workspace, as the launched architect: `jj sparse list --ignore-working-copy` prints `.`, `jj diff --summary`, the one jj command that snapshots the working copy, prints nothing, `jj diff --stat --ignore-working-copy` prints only `0 files changed, 0 insertions(+), 0 deletions(-)`, `git status --porcelain --untracked-files=no` prints nothing, and `git ls-files \| wc -l`, `git ls-tree -r --name-only HEAD \| wc -l` and the count of files and links `find` lists outside `.git` and `.jj` are equal|
|`<arm>-start-commit`|`@-` is the clone's `origin/<default branch>`, and it is T1, or T0 is an ancestor of it and it an ancestor of T1, by `git merge-base --is-ancestor` in a scratch repository of the run's that fetched T1 with `git fetch --filter=tree:0`|
|`<arm>-refs`|outside `refs/jj/`, the second pod's clone holds its issue's bookmark `refs/heads/legion/START-2`, the default branch, `refs/remotes/origin/HEAD` and `refs/remotes/origin/<default branch>` alone|
|`<arm>-volumes`|the two pods' claims are bound to two different volumes|
|`<arm>-teardown`|the arm's cluster is deleted and its volumes' subdirectory removed|
|`verdict`|prints, for each arm, `ARM <base\|head> commit=<sha> image=<image by digest> run=<s>s create-to-roles=<s>s` and the second pod's `workspace-init` log, then the ratio of the two runs; the head's run is at most half of the base's|

What the proof stands in for lies outside the start, as `shared-clone-kind.sh`'s does:
the agent is a sleep stub, the store answers for an issue's first launch, the repository is public, and the roles' gh files hold a placeholder token.
The loader, the runtime, Agent Sandbox's pod, the repository cache, the init containers, git, jj and gVisor are the real ones.
`issue_pod_start_kind_test.go`, untagged, builds the proof's `legion.yaml` through the loader and its runtime through `sandboxOptions` and `sandbox.New` on every `go test`, and holds both pods' reservations, the providers Secret and the runtime's leak check reader as `burstable_kind_test.go` does;
what the cluster holds only the live run sees.
`ISSUE_POD_START_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each arm, the `legion.yaml`, the driver's result, the second pod's manifest and its `workspace-init` log, and on a failure what the cluster held.

A head that adds the step lines alone runs its `workspace-init` in about the base's time, so a run at such a commit fails its `verdict`:
that run is the proof's negative control.

### issue-pod-start-small-kind.sh

It runs `issue-pod-start-kind.sh --small`: the same arms and checks on `tmux/tmux` (`master`), whose verdict is that the head's run is at most the base's plus 10 s, the before-merge reading of a pod of a small repository that starts no slower.
`ISSUE_POD_START_SMALL_EVIDENCE_DIR` is its evidence directory, which keeps what `ISSUE_POD_START_EVIDENCE_DIR` keeps for the large run.

## tar-pin.sh

```sh
bash scripts/e2e/tar-pin.sh     # → "tar pin e2e: PASS in <n>s (evidence: <dir>)", exit 0
gh workflow run tar-pin.yaml --repo cybermonklabs/legion --ref <branch>     # the same, on a GitHub-hosted runner, at the branch's head
```

The report that keeps the worker image's GNU tar on Ubuntu's newest security fix, and says when the custom tar can go.
`packages/daemon/docker/worker.Dockerfile` builds the image's `/usr/bin/tar` from Ubuntu's tar source package at the version its three lines `ARG TAR_VERSION`, `ARG TAR_ORIG_SHA256` and `ARG TAR_DEBIAN_SHA256` pin, and a tar this repository builds takes no security update by itself.
So `.github/workflows/tar-pin.yaml` runs this proof each day on `main`, and a failed run is the report: the archive it reads changes by itself, which no pull request or merge group sees, so it runs on a schedule of its own, and a dispatch runs it at a branch's head.
Each run uploads the evidence directory as the artifact `tar-pin-<run id>-<attempt>`, whether the run passed or failed, and `gh run download <run id> --repo cybermonklabs/legion` fetches it.
It runs on an amd64 (x86_64) Linux host with `docker`, the GitHub-hosted `ubuntu-24.04` runner among them, and needs no Go, no PostgreSQL, no secret and no image of the checkout's own commit.

Its three containers are copies `.github/ci-images.yaml` makes, named by digest, each with `--cpus` and `--memory` inline and `--rm`, and each mounts the checkout read-only:
alpine 3.24.4, the tar stage's base, compiles `packages/daemon/docker/tar/openat2-enosys.c` statically into the run's work directory, the one mount a container may write;
ubuntu 26.04 and debian trixie-slim mount that directory read-only, and run every check but `--imports` as uid 1000 through `setpriv`.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host and `docker`; an evidence directory that holds no file the verdict reads; the pin, the three `ARG TAR_` lines of `worker.Dockerfile`, each once, read by `lib/tar-pin-verdict.sh`'s `tar_pin_parse`|
|`wrapper`|alpine 3.24.4 compiles `openat2-enosys` with `gcc -static`, the ENOSYS profile every check of the image's tar runs under|
|`ubuntu-apt`|ubuntu 26.04 turns `deb-src` on and runs `apt-get update -o Acquire::Retries=3`, which checks each `InRelease` against the image's archive keyring, then prints `apt-get indextargets --format '$(SUITE) $(COMPONENT) $(FILENAME)' 'Identifier: Sources'`|
|`index`|the `Package: tar` stanzas of the `resolute-security main` and `resolute-updates main` Sources files those lines name, printed with `/usr/lib/apt/apt-helper cat-file`, and, for each pocket, the answer of the container's `dpkg --compare-versions`: the newest version, and how it stands to the pin|
|`ubuntu-tar`|ubuntu 26.04 upgrades its stock tar from the archive and installs `binutils`, and prints both versions and `apt-cache policy tar`; then `tar-check.sh --imports /usr/bin/tar` (`ubuntu-imports`), and `tar-check.sh` with `openat2` answering (`ubuntu-kernel`) and under `openat2-enosys` (`ubuntu-enosys`)|
|`debian-tar`|debian trixie-slim upgrades its stock tar from trixie, trixie-updates and trixie-security, and prints `dpkg-query -W tar` and `apt-cache policy tar`; then `tar-check.sh` with `openat2` answering (`debian-kernel`) and under `openat2-enosys` (`debian-enosys`)|
|`verdict`|`lib/tar-pin-verdict.sh`'s `tar_pin_verdict`, on the files the steps above wrote to the evidence directory: the pin against the `resolute-security main` stanzas, and both controls|

A control's exit status fails no step: the verdict reads each run's `tar-check:` lines and status, and judges each by its whole shape, so that a broken harness, such as a lost compressor, a filter that did not apply or an apt failure, fails the run rather than passing it.
Debian's control holds when `debian-kernel` and `debian-enosys` pass every case but `jail-rel` and `jail-abs`, which escape.
Ubuntu's holds when `--imports` refuses Ubuntu's tar, which calls glibc's `openat2`, `ubuntu-kernel` passes every case, and `ubuntu-enosys` makes both archives and fails every other case.
The verdict judges every part, and a run prints each failure it finds:

|the run finds|it prints, and exits|
|:---|:---|
|the pin is the newest tar of `resolute-security main`, whose stanza gives the pin's two SHA-256s, and both controls hold|a `tar pin:` line for each part, and the version `resolute-updates main` holds as a fact, which moves no pin; exit 0|
|a newer tar in `resolute-security main`|the three `ARG` lines of the newest version, with the SHA-256s its stanza gives, to paste; exit 1|
|the pocket's newest tar is older than the pin|that the pocket does not hold the pinned version; exit 1|
|the pin's SHA-256 of a file differs from the stanza's|which file, with both values; exit 1|
|no `resolute-security main` line, no `Package: tar` stanza, or no SHA-256 line for a file|which read failed; exit 1|
|Debian's or Ubuntu's stock tar passes every case on both paths, and, for Ubuntu's, `--imports` too|that the custom tar can go for the Debian or the Ubuntu images; exit 1|
|a control run exited 3, since its probe did not answer as its path needs|that the control proves nothing, with the probe's answer; exit 1|
|any other shape of a control|that the control changed, with each run's lines, and which evidence files to read; exit 1|

Each failure is printed as its message, then as the annotation `::error title=tar pin::<message>`, so the job's failure names its cause in the run's summary.
A step that fails before the verdict, such as an `apt-get update` that fails, prints its own message and annotation the same way.

The pin moves in one commit: paste the three lines a failed run prints over the three `ARG TAR_` lines of `worker.Dockerfile`, and a run of this proof at that branch then passes.
The tar stage's `sha256sum --check --strict` fails a commit that moves one line without the others.
`gh workflow run tar-pin.yaml --repo cybermonklabs/legion --ref main` reads the pocket again at any time.

`lib/tar-pin-verdict.test.ts` holds the verdict to each of those rows, and holds `tar_pin_parse` to the real `worker.Dockerfile` and to the three lines a newer version prints, on fixtures of the script's reads under `lib/testdata/tar-pin/`, each with a header line that says how it was made;
it runs no container and no `dpkg`.
`TAR_PIN_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp`, kept and printed) keeps the transcript, the compile and apt logs, and every file the verdict reads, as the header of `lib/tar-pin-verdict.sh` names them.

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

  403 `ORIGIN_REFUSED` each

- `c-l-served (4) …` — broker-token requests: a proof at `b` to Host `b`, the same proof again, a proof at `b` with the request's path to the cluster's Host, and a proof at `other` to Host `b`

  200, 401 `BROKER_TOKEN_PROOF_INVALID`, 200 and 401 `BROKER_TOKEN_PROOF_INVALID`

- `c-l-served (4b) …` — a second server with the checks' settings and `DISPATCH_PROOF_ORIGINS=http://dispatch.test-ns.svc.cluster.local:8766`: to the cluster's Host, a proof at that origin and a proof at `b`

  200 each

- `c-l-served (7) …` — at Host `old`: `GET /auth/start`, `GET /auth/callback`, and cookie writes with Origin `old`, with Origin `a`, and with no Origin and `Sec-Fetch-Site: same-origin`; then a document socket (`/ws/doc/<artifact>`) with the session cookie and Origin `old` at Host `old`, with and without an `Authorization` header beside the cookie, beside the same socket at Host `b`

  404, 404, and 403 `ORIGIN_REFUSED` for each write; the socket at `b` is granted read-write and neither socket at `old` is

- `c-l-refs …` — a document and a comment that hold links to four issues, at `a`, `b`, `old` and `other`;
  `GET /api/v1/references?from=` the document, before and after `envoy-dispatch rebuild-refs` run beside the server with its settings, `?to=` each link, and `?from=` the comment;
  cookie writes with Origin `old` to Hosts `old` and `b`, and broker-token proofs at `old` to Hosts `old` and `b`

  the links at `a`, `b` and `old` are references in each read and the link at `other` is none (`?to=` it is 400 `INVALID_REFERENCE`);
  each write is 403 `ORIGIN_REFUSED` and each proof 401 `BROKER_TOKEN_PROOF_INVALID`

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
PASS with the count of subtests passed, or FAIL naming every subtest that failed and every one skipped, since a skipped subtest is a step the run did not prove, and a run whose two tests did not each print their own `--- PASS` line, which [`lib/go-tests-passed.sh`](#libgo-tests-passedsh) reads, fails, naming each that printed none.
The work directory, under `TMPDIR`, holds the binaries, the base tree, the tests' temporary files and go test's output (`go-test.log`):
removed when the run passes, kept without the binaries and the base tree, and printed, when it fails.

**Negative control.**
Each run flips one input to a build of `d871b84a1739ae79852f93b22ccc839883846d89`, a commit of main from before Dispatch served a list of addresses, whose tree and build sit outside the checkout.
It is not the script's `BASE_COMMIT` default, which already serves them.
That commit's `envoy-dispatch` as `DISPATCH_BIN` reads neither list, logs no `host` and reads no `DISPATCH_TRUSTED_PROXY_RANGES`, so it fails every subtest that holds a served or a former address, the `host` field or the proxy's client:
the request lines name no `host`; the start at `b` names the canonical callback, which the issuer's client for `b` refuses, so no sign-in at `b` completes and each subtest that writes with its cookie or needs its person fails on it, `c-l-cli` among them; the proofs at `b` are refused in (4) and (4b), where the proof at the `DISPATCH_PROOF_ORIGINS` origin, which the base reads, is still taken;
each of the eight starts of `c-l-served` (5) and `c-l-proxy` (5) still serves after 30 s; `c-l-proxy` (1) and (2) key both callers on `10.128.0.99`, and the refusals of (4) reach the broker.
`c-l-served (6)` holds that build equal to itself there (the command names it as `BASE_BIN` too), and `c-l-proxy (3)` passes by design: it proves that a peer in no range keeps the rule that build already has.
That commit's `dispatch` command as `DISPATCH_CLI`, against this build's server, refuses the links at `old` and `b` with `DISPATCH_URL=https://a.example.test` and the link at `old` with `https://b.example.test`, reads only the link at its own address, and so fails `c-l-cli` alone.
The test of `auth.ForwardedAddress` for a peer outside every range that fails with the range check removed is the unit control of `c-l-proxy`, `TestAPeerOutsideEveryRangeKeepsTheRightmostEntry`, not this script's.

```sh
base=$(mktemp -d "$TMPDIR/served-addresses-base.XXXXXX")
git -C <the checkout> archive d871b84a1739ae79852f93b22ccc839883846d89 | tar -x -C "$base"
go -C "$base/packages/envoy" build -o "$base/envoy-dispatch" ./cmd/dispatch
(cd "$base" && bun install --frozen-lockfile --ignore-scripts)
LEGION_TEST_PG_DSN=… DISPATCH_BIN="$base/envoy-dispatch" BASE_BIN="$base/envoy-dispatch" \
  bash scripts/e2e/dispatch-served-addresses.sh
# → FAIL naming c-l-record, c-l-served (1), (2), (3), (4), (4b), (5) and its four starts, and both
#   steps of (7), the runtime read, c-l-refs, c-l-cli, c-l-proxy (1), (2), (4), and (5) and its four
#   starts; c-l-served (6) and c-l-proxy (3) pass, exit 1
LEGION_TEST_PG_DSN=… DISPATCH_CLI="$base/packages/envoy-client/bin/dispatch.ts" \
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
The seed then gives the run's session the tester role of that issue through `PUT /api/v1/issues/{key}/role-holders`, written as the Legion daemon of the issue's project (`legion-daemon:<PROJECT>`), which the server takes from the agent token because it runs without `DISPATCH_LEGION_STATUS_SCOPE` and its projects record no proven sessions.
Dispatch stores, as a result's role, the role its recording session holds on the issue it is recorded on, so every result the session records there is the tester's, whatever role the call names.
The probe issue of the first case gets no role: its one result is refused, so no role is stored, and a role-holders write in the setup would stop the negative control's run there, before the case it must fail at.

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

## live-rig-smoke.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_MODEL_KEY_FILE=<file>] [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/live-rig-smoke.sh     # → "live rig smoke e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

The live proof of the rig the daemon's live proofs run on ([`RIG.md`](../../packages/daemon/internal/daemon/RIG.md)): that each part the rig says it runs is the part that runs, and that the parts work together, one step each, before any proof reads anything through them.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `python3` and `bun` (after `bun install --frozen-lockfile` at the checkout's root) — no Docker, no cluster, no kube context and no tmux, so a Legion pod and a GitHub-hosted runner both run it.
In an issue pod it runs from a clone of the head under `$TMPDIR`, never from the shared workspace, whose files the issue's other roles change, and against the pod's own test PostgreSQL, never the database the file `OMP_SESSION_SQL_DSN_FILE` names:

```sh
d=$(mktemp -d "$TMPDIR/rig.XXXXXX") && git clone -q "$LEGION_WORKSPACE" "$d/legion" && git -C "$d/legion" checkout -q --detach <head>
cd "$d/legion" && bun install --frozen-lockfile
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" \
  LEGION_E2E_MODEL_KEY_FILE=/var/run/model-gateway-key/key bash scripts/e2e/live-rig-smoke.sh
```

With `LEGION_E2E_MODEL_KEY_FILE` the panes call the model gateway at the pod's own `ANTHROPIC_BASE_URL`, and without it the same command runs every pane on the driver's stand-in.
The `live-rig-smoke` leg of ci.yaml's `agent-harness` job runs it on the stand-in, naming no key, with `LIVE_RIG_TEST_TIMEOUT=10m` inside the leg's 18 minutes ([`.github/ci-notes/ci.md`](../../.github/ci-notes/ci.md#the-agent-harness-job) says why).
In an issue pod, on the stand-in, the driver took 217 s; its first run on a GitHub-hosted runner passed in 414 s, in a job of 8 minutes, with both pinned commits fetched from the public repository.

Its inputs:

- `LEGION_TEST_PG_DSN`, required: the PostgreSQL the daemon migrates and runs on, on a loopback host, refused with exit 2 otherwise; the script starts none and prints none of it.

- `LEGION_OMP_PATH`, required: the Oh My Pi every pane runs, an executable.

- `LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND`, optional: with neither, every pane's turns go to the driver's own scripted stand-in, which needs no key and no base URL.
  With one, a file that holds the key or an Oh My Pi `!command` that prints it, they go to the model gateway at `LEGION_E2E_MODEL_BASE_URL` (an issue pod's `ANTHROPIC_BASE_URL` when it is unset), model `LEGION_E2E_MODEL` (the driver's default when it is unset).
  `model.txt` in the evidence names the model the run took.

- `LEGION_E2E_NATS_BIN`, optional: the nats-server to run; when it is unset, the run installs [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh)'s pin with `go install`.

- `LIVE_RIG_SMOKE_EVIDENCE_DIR`, optional: the evidence directory, kept and printed, by default a fresh one under `TMPDIR` (or `/tmp` when it is unset).

- `LIVE_RIG_TEST_TIMEOUT`, optional: the driver's `-test.timeout`, `90m` when it is unset.

The run fetches the two pinned commits from the checkout's git when it holds them, else from the public repository with no credential, into a git repository of its own, and writes nothing to the checkout's git.
The five checks below are [`lib/live-rig.sh`](#liblive-rigsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` on a loopback host, the tools on PATH, the checkout's `node_modules`, an executable `LEGION_OMP_PATH`, a `nats-server` named or installed, and the model the run takes, `either` for this script: the gateway when a key is named, else the stand-in |
| `pinned-listener` | the listener of `testenvoy.PinnedRevision` built as its image builds it, and the grants of `testenvoy.PinnedGrantsRevision` read into `grants.json` |
| `driver` | a test binary of `TestTheRigBootsAndItsPartsWorkTogetherLive` (`internal/daemon/rig_smoke_live_test.go`, `-tags e2e`) |
| `proof` | the eleven steps below, each printing what it read between its own `== <step>` and `ok <step> (<s>s)`; a step that fails prints `FAIL <step> at <assertion> (<s>s)`, naming the assertion `fails` gave, or `FAIL <step> at none of its named assertions (a wait or a read of its own) (<s>s)` where a read of the rig's, the runtime's, the daemon's or the nats-server's failed it (`step` in `rig_live_test.go` prints that text), and the next step still runs |
| `teardown` | after the driver exits, whatever its status, no process carries the run's mark |

The driver boots the whole daemon through `run`, the function `legion start` calls, on the rig [`RIG.md`](../../packages/daemon/internal/daemon/RIG.md) describes.
It seeds one implementer claim of an issue in `implementing`, mid-launch, with the task `Reply with the one word READY and nothing else. Call no tool.` pending on it, which a model answers in one turn.
It sets `controller: daemon` with a wake every 30 seconds, so the daemon launches the project's controller through the rig's runtime itself and sends it a `tick`.
It starts the scratch Dispatch, and takes either model (`rigModelEither`).

| step | read back as |
| :--- | :--- |
| `the-listener-is-the-pinned-release-with-productions-session-age` | the listener's `/healthz` reads `healthy` with `session_max_age` `5m0s`; the binary's Go build information names `testenvoy.PinnedRevision` with `vcs.modified=false`; and a NATS connection of the listener's user carries `legion@<PinnedRevision>` in its name; the note names the release and both commits |
| `the-session-registers-and-holds-its-role` | within 3 minutes the implementer claim's session has a row of the listener's own session list (`GET /v1/sessions?include=unresponsive`), `live` and seen since the daemon's boot, where a list the listener does not answer counts as no row, and `GET /v1/roles/<token>` names that session the role's live holder; the note quotes the row |
| `each-part-is-on-nats-as-its-own-user` | `/connz` with its users: within 3 minutes each session the daemon holds, the implementer claim's and the controller's, has its own connection (`omp-<session> …`) as `members`, every other pane's connection is `members`, and the listener, the daemon and the scratch Dispatch each its own user; a client that presents no credential is refused a publish to `notifications.role.legion-rig-probe` as a permissions violation; the note names each session's connection and `nats-server --version` |
| `the-daemon-reads-the-claim-ready-through-the-real-shim` | the claim `ready` or `idle` with its session; its launch ran `legion worker-shim`; the relay carried a connection of that launch whose `hello` the daemon answered with a `hello_ack`; on the stand-in, the stand-in answered a turn of the task, and on the gateway no stand-in runs and the transcript's reply names the gateway's provider and model; the note names `omp --version` |
| `a-role-message-reaches-the-transcript-once` | a publish to `notifications.role.<token>` through the front with the daemon's own Envoy token, of `{"kind": "rig-smoke", "claim": <token>, "reason": <marker>}`: exactly one Envoy card of the session's transcript holds the marker, still one 60 s later, and the listener stored it once for the role's holder with that claim and reason (`roleNotices`), which the evidence keeps as `stored-role-message.json` |
| `the-scratch-dispatch-publishes-on-the-rigs-nats` | an event of an issue the scratch Dispatch creates is stored under `notifications.dispatch.issue.<key>.>` within 2 minutes |
| `the-daemon-restarts-on-its-port-and-the-shim-binds-again` | after the daemon stops and boots again on its own API port, a connection of the launch's boot token opened after the stop has a `hello_ack`, the claim is `ready` or `idle`, and the daemon's own connection to the shim answers `GetState` |
| `the-front-blocks-and-lets-through-a-sessions-registrations` | the front refuses a registration of the session within 3 minutes of the block, and once it lets them through the listener's `last_seen` for the session passes that moment within 3 minutes |
| `the-controller-runs-in-its-own-window-and-holds-its-role` | the controller's launch is in window `controller`, from `<state>/controller`; its claim's session holds the controller's role, `live`, and the step holds that one session through its reads: within 3 minutes the daemon records that session for the claim and it has a row of the listener's own session list, `live` and seen since the daemon's latest boot, which the note quotes; the listener stored the first `tick` once for that session (`noticesFor`); and within 10 minutes one Envoy card of that session's transcript names that tick's event id, where a claim that names another session by then fails the step at `tick-delivery` |
| `the-teardown-reader-names-the-rigs-processes` | `marked_processes`, run through bash from the driver, names the listener, the nats-server, and each pane's shim and its Oh My Pi, each found apart from that read |
| `a-killed-process-group-leaves-no-process` | within 10 s of `killGroup` on the implementer's current launch, `marked_processes` names neither its shim nor its Oh My Pi, each held to its pid and start time; it reads nothing of how the daemon answers the death |

Two negative controls each make a run that must fail where the part it leaves out is read.
`--leave-out listener` has the driver start no listener and point the front at a socket it holds and never answers (`LEGION_E2E_RIG_LEAVE_OUT=listener`): the run fails at the first step, printing `FAIL the-listener-is-the-pinned-release-with-productions-session-age at listener-health`, and at the second, printing `FAIL the-session-registers-and-holds-its-role at registration` with the session or the claim it waited for, and every step after them still runs.
`--leave-out grants` has `pinned-listener` remove any `grants.json` an earlier run left in the evidence directory before the build, as every run does, write none, and name its path to the driver all the same: the run fails in `proof` before any step, and the driver's line names the grants file, which cannot be read, and `LEGION_E2E_RIG_GRANTS`.
The grants run's last line is `live rig smoke e2e: FAIL at proof after <n>s (evidence: <dir>)`, and so is the listener run's once the driver ends of itself, after every later step has run, each to its own end: some fail at their bound, some fail or pass at once.
Where `LIVE_RIG_TEST_TIMEOUT` cuts the driver short, the run ends `live rig smoke e2e: FAIL at teardown after <n>s (evidence: <dir>)` when processes the driver left are still running 10 s after it exited (a driver that `-test.timeout` ends runs none of its cleanups), which the teardown names and ends; with none left, it ends `live rig smoke e2e: FAIL at proof after <n>s (evidence: <dir>)`.
Any other argument is refused with exit 2.

What the proof stands in for lies outside the rig:
GitHub is the REST stand-in the whole-daemon drivers share, the daemon's own Dispatch is their board (`liveDispatch`), and the two Apps' tokens are placeholders; on the stand-in, so is each pane's model.
The daemon, its store, the shims, the Oh My Pi sessions with their plugins, the listener, the nats-server with its grants, and the scratch Dispatch are the real ones.
`LIVE_RIG_SMOKE_EVIDENCE_DIR` keeps what [`lib/live-rig.sh`](#liblive-rigsh) lists, with the fifth step's stored message as `stored-role-message.json`;
the run's work directory, the listener and the driver among it, is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume.


## approved-version-news.sh

```sh
LEGION_TEST_OMP=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [APPROVED_VERSION_NEWS_MODEL=<model>] \
  [APPROVED_VERSION_NEWS_MODEL_KEY_FILE=<file>] [APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE=<gateway audience>] \
  [APPROVED_VERSION_NEWS_STEP=a4|off|answers] [APPROVED_VERSION_NEWS_ARM=head|base] [APPROVED_VERSION_NEWS_RUNS=<n>] \
  bash scripts/e2e/approved-version-news.sh
# → "approved version news: PASS in <n>s (a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203); off head 3/3, base <p>/<n> (…); answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms); model calls: <n>, evidence: <dir>)", exit 0
```

A tool, not a proof: its header's `legion: tool - …` line says so, and no CI job runs it.
It runs `BenchmarkRealSessionsTellAndAnswerANewVersion` (`internal/daemon/approved_version_news_sessions_live_test.go`) once, for the person who decides on the role prompts.
The benchmark is part two of dispatch://INFRA-175's check `c-live`: real Oh My Pi sessions, on this checkout's role prompts and on the base commit's, answer an approved new version of a design, and so measure what the prompts make an agent do with that version, which no driver can stand in for.
Part one, a driver with no agent that proved what the daemon sends, is gone: each seam it crossed has a faster test in CI.
The script runs no part one and no control of it, and it takes no argument: it refuses one with exit 2.
A run that sets `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` or `APPROVED_VERSION_NEWS_RUNS` is a measurement, and its last line reads `MEASURED`, never `PASS` ([the sessions](#the-sessions), below).

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `tar`, `bun` and `python3` (for [`lib/loopback-dsn.py`](#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names a PostgreSQL on this machine:
the benchmark creates its databases there, Dispatch's and one for each daemon run, and drops them on exit.
The DSN's role must be allowed to create and drop databases.
The server must offer the `pgvector` extension that Dispatch's migrations create.
The `arguments` check refuses a DSN that is unset or whose host is not loopback with exit 2, before anything is built or extracted.
It also needs `LEGION_TEST_OMP` (an executable, the Oh My Pi every pane runs), `ANTHROPIC_BASE_URL` (the model gateway) and a model key, each refused with exit 2 when it is missing.
The model key is the key in the file `APPROVED_VERSION_NEWS_MODEL_KEY_FILE` names (default `/var/run/model-gateway-key/key`, where a Legion role pod mounts the gateway's key).
Where that file holds no key, `APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE` names the audience the cluster model gateway takes a pod's identity token for, and the sessions run on the pod's own Google identity token for that audience in its place:
a Kubernetes Job of the cluster's `builds` namespace that carries the deployment's gateway label (`<deployment domain>/model-gateway: "true"`) holds no key, and signs in to the cluster model gateway with that token.
The GKE metadata server mints the token, which lasts an hour, and `curl` fetches it.
The `gateway-token` check mints it into a key file of the run's own scratch, mode 600, before anything is built, and a refresher in the background mints it again whenever the token in that file has 40 minutes left (`gateway_keep_seconds`), until the script ends;
a mint that fails is said in the transcript and tried again 30 s later.
The benchmark's counting proxy reads the key file at each model request and adds the key to the request it forwards, so a request made late carries the token minted last.
Each pane holds only a placeholder, so a session that prints its environment shows no key.
No key and no token is printed.
Eighteen runs of the sessions, measured before two base arms were retired, took 103 s to 178 s each, 2645 s in all, and made 248 model calls;
a full run now makes twelve.
The script runs the benchmark itself, in its `sessions` check, and reads the benchmark's output in the checks after it.
The script prints the last line itself, through [`lib/run-verdict.sh`](#librun-verdictsh).
That line reads PASS or `MEASURED` only for a run that reached the script's end, its last statement, which calls `run_end`.
A run a signal ended reads `FAIL at <check>`, naming the check it stopped in, since bash runs the exit trap with status 0 then, and keeps the signal's status;
an `exit 0` before that end reads FAIL and exits 1.

| check | what it holds |
| :--- | :--- |
| `arguments` | the script is given no argument; `go`, `git`, `tar`, `python3` and `bun` are on `PATH`, and the jj the daemon runs, `LEGION_JJ_PATH` where it is set and the `jj` on `PATH` otherwise, is 0.38 or later, read from `jj --version` as the daemon's boot reads it (`check_jj`), each of which fails the run with exit 1 otherwise; `LEGION_TEST_PG_DSN` is set and loopback, read by its name (`require_loopback_env`); `LEGION_TEST_OMP` is an executable and `ANTHROPIC_BASE_URL` is set; the model key is a key file that holds a key, or else an audience of the pod's identity token in `APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE`, of letters, digits and `._~:/-` alone, with `curl` on `PATH` to mint it, which fails the run with exit 1 otherwise; the base is the parent of the first commit in `HEAD`'s history that adds a news mark, which the clone holds (`news_base`), and its tree holds `packages/daemon/internal/prompts/roles`, and a benchmark file that names no news mark, or that assigns one in a form the script does not read, fails the run with exit 1; anything else is refused with exit 2 |
| `gateway-token` | when the run uses the pod's identity token: the metadata server minted a JWT for the audience whose `exp` claim leaves it more than 40 minutes (`gateway_keep_seconds`), written to a key file of the run's own scratch under `TMPDIR`, mode 600, which is removed on any exit; a first mint that fails fails the run with exit 1, before anything is built; the check starts the refresher, which mints the next token when the one in the file has 40 minutes left and tries again 30 s after a mint that fails, until the script's exit stops it (`mint_gateway_token`, `refresh_gateway_token`); [`lib/approved-version-news-runs.test.ts`](lib/approved-version-news-runs.test.ts) drives the script's run over a stand-in `curl` that answers the metadata server with JWTs whose `exp` claim it sets, beside a run on a key file and a run with neither a key nor an audience |
| `plan` | the benchmark, run from this checkout under `-part-two-plan`, prints its plan and makes no run, with no `LEGION_TEST_PG_DSN`, so it makes no database (`driver_plan`): a `plan step <word> <name> <arm>…` line for each step, in order, and `plan runs <n>`; it is read once with no pick, the plan of a full run, and, for a run that picks, once more with the run's pick; a pick the driver refuses (`plan refused: …`, a value that names no step, no arm or no count) is refused with exit 2, in the driver's words; a driver that prints no plan, or a plan of no step, a step of no arm or of an arm other than `head` and `base`, or no count, fails the run; `head_only` holds the measurement that retired each base arm, which the driver does not know, and the plan of a full run must agree with it (`check_plan`): a step the plan makes in the head arm alone that `head_only` holds no measurement for, a step it makes in both arms that `head_only` holds one for, and an entry of `head_only` for a step the plan does not make each fail the run, naming the step |
| `sessions` | the benchmark, run once from this checkout as `go test -count=1 -v -run '^$' -bench '^BenchmarkRealSessionsTellAndAnswerANewVersion$' -benchtime=1x ./internal/daemon`, with the base commit's role prompt files taken with `git archive` into a scratch directory of their own for its base arm, under a deadline of 9 minutes for each run the driver's plan of this run makes and 20 more, 128 minutes for the twelve runs of a full run, which makes no base run of `a4` or `answers` (`part_two_deadline`); its output is `proof.log` in a fresh `part-two.*` directory of the evidence directory, which `LEGION_TEST_DAEMON_LOG_DIR` names for its logs |
| `key-leak` | once the sessions ran: nothing of the model key occurs in the evidence directory, counted with `grep` reading what it looks for from a pipe or a file, so only the count is printed: a key file's first 8 characters, or, for a key file's key that is a JWT, its header, the part before its first dot (`key_leaks`), or, for the identity token, the header of each token the run minted, which names the key Google signed it with and opens every token signed with that key, since a JWT's first 8 characters are those of every JWT whose header names its algorithm first; a key file it can no longer read, or that holds nothing, fails the check, naming the file |
| `counts` | for each step the driver's plan of this run makes and each arm it makes that step in, `<step> <arm>: <p> of <n> runs that reached the assertion passed`, counted from the driver's `run <step> <arm> <n>: PASS` and `FAIL:` lines against the plan's count of runs, with each `SETUP:` or `HARNESS:` run named and not counted; every head run reached its assertion and passed, and a head run that did not fails the check, which names that run's line; the benchmark exited 0, and its body printed `--- PASS: RealSessionsTellAndAnswerANewVersion`, which a body that skipped or ran nothing does not print; the base arm bites for a step where a base run failed at its assertion, and a base arm that passed every run that reached its assertion is `no control` for that step, which the last line says and which fails nothing, as is a step whose base arm the pick leaves out; `a4` and `answers`, which a run that picks no arm makes in the head arm alone, each read `<word> head <p>/<n> (head only: …)` with the measurement that retired its base arm (its entry of `head_only`, `head_only_why`); a setup failure never makes the control bite; a run that sets any of the three variables that pick its runs reads `MEASURED` in place of PASS, and its part of the last line opens `a partial run picked by <each variable it set>`, then names each step and arm of a full run's plan the pick leaves out and its count of runs of each arm where it is not a full run's (`pick_said`) (`part_two_step`, `check_plan` and `part_two_deadline`, which [`lib/approved-version-news-verdicts.test.ts`](lib/approved-version-news-verdicts.test.ts) runs over driver output and plans of each kind, a full run's `a4` and `answers` and a pick of one arm among them; [`lib/approved-version-news-runs.test.ts`](lib/approved-version-news-runs.test.ts) drives the script's run over stand-ins, a full run, picks of `ARM=base`, `STEP=a4` and `RUNS=1`, a pick whose head run fails, a body that skipped, and plans that add a step, give `a4` its base arm back or refuse the pick) |

### The base

The base is the newest commit that carries none of the head's news marks: the first parent of the first commit in `HEAD`'s history that adds a news mark to `packages/daemon/internal/prompts` (`news_base`).
The news marks are the sentences the benchmark reads a pane's prompt for to tell the arms apart, every `sessions…Mark` constant of `internal/daemon/approved_version_news_sessions_live_test.go`.
The script reads them from that file and keeps no copy of them, and a file that names none fails the `arguments` check with exit 1.
A line that assigns a `sessions…Mark` constant in any other form than its name, `=` and its text in double quotes, alone on the line, fails that check too, naming the line, since a mark the script leaves unread would move the base later.
`git log -S<mark>` names each commit that adds or removes a mark and skips merge commits, so a forward merge that brings a mark in from main is never the commit found.
Of those commits the script takes the first in `git rev-list --topo-order --reverse HEAD`, where each commit comes after its parents.
The base was `git merge-base HEAD origin/main` until #3995 merged.
That change brought the news marks to main, so the merge base of a branch merged forward past it carries #3995's own sentences.
The benchmark refuses a base arm whose prompt carries the head's mark, so the merge base is no control.
The base no longer moves with main, so it differs from the head by main's later changes as well.
On main, and on a branch merged forward past #3995, it is `e3152081a4c3`, the parent of #3995's squash commit `b537812fb53d`.
The run needs the checkout's history down to the base, which a shallow clone lacks.
The `arguments` check refuses with exit 2 a history in which no commit adds a news mark, or whose first such commit has no parent in the clone, and the refusal names the remedy: fetch the history (`git fetch --unshallow`).
The base arm is the control of each step it runs, and it takes the base's role prompt files alone (below), so the base's daemon and Dispatch are never built.

### The sessions

Every part a session touches is the real one.
Each pane is a real `omp --mode rpc` (`LEGION_TEST_OMP`) under the real `legion worker-shim`, started by `internal/daemon/localruntime_live_test.go`, with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed into an Oh My Pi profile of the run's own, and this checkout's `dispatch` first on its `PATH`.
Its model is the real one: the gateway `ANTHROPIC_BASE_URL` names, reached through a proxy of the driver's own that counts each model request and keeps nothing of it, with `APPROVED_VERSION_NEWS_MODEL` (default `claude-opus-5-5`) for every model role at the `xhigh` thinking level, the fleet's own model and level.
The prompts are written for the model the fleet runs, so a cheaper one measures that model rather than the prompts: on `claude-sonnet-5-5` at `medium` the head arm's architect wrote the child's version 2, named the rule against an approval request, and sent no message.
The driver's counting proxy reads the key file at each model request and adds the key to the request it forwards.
Each pane's `ANTHROPIC_API_KEY`, which the profile's `apiKey: ANTHROPIC_API_KEY` reads, holds only a placeholder, so a session that prints its environment shows no key.
The script exports no key, and it unsets the caller's `ANTHROPIC_API_KEY` before the run, so no build, broker or service holds one.
`key-leak` counts the key's first 8 characters in the evidence directory, or its header where the key is a JWT.
The panes register with a real Envoy listener, `packages/envoy/cmd/listener`, claim their roles at it and publish to it.
The listener runs on a broker of the driver's own, `natsd` (`packages/envoy/internal/testnats/cmd/natsd`), as [`envoy-session-delivery.sh`](#envoy-session-deliverysh) runs them.
The reason is that the listener is built and tested against the checkout's nats-server.
Dispatch is the real server, on that broker, with the person `smoke`.
Each run boots the whole daemon on a database, a state directory and a Dispatch project of its own.
Its `review_round_cap` is the loader's own default, 3, which `testConfig` (`internal/daemon/daemon_test.go`) gives every daemon it builds, so the state a pane's `legion` tool reads is one the daemon API contract describes.
The daemon's own notices go to the package's `noticeListener`, so a session hears the daemon only as a task on its worker stream, and what it hears over Envoy is another session's message.
The runtime starts only the claims a run seeds, so a phase the daemon starts after a step's act, such as the implementer a stale reviewer's move back starts, runs no session.

Each run seeds its trees where production's trees stand mid-run, through the daemon's own start path.
The issues, their pull requests, gates, slots and lifecycles are written through the store, each issue with the Dispatch status of the phase it stands in (`workflow.PhaseStatus`, so `needs_review` in `reviewing`), which the boot's status repair then has no cause to rewrite.
Each role the run seeds is then started by `startRoles`:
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
Before the boot, the seed checks each claim: it stands at an entry of 1 or more of its role's phases row, given that entry, and it holds its task at that entry.
A child's own architect is held to its plain start's rule instead: no entry on its phases row, given none, holding no task.
A seed that differs, in a claim or in the architect's row, stops the run as `HARNESS` before any pane starts, and the test log names the claim or the row, the field and both values.

There are two arms.
The head arm launches each pane on the role prompts the daemon snapshots below its state directory at boot (`prompts.New`).
The base arm writes the base's prompt files (`git archive <base> packages/daemon/internal/prompts/{roles,go}`, extracted into a scratch directory removed on exit) over that snapshot before the first pane starts:
a pane reads its role prompt from those files at launch, so the arm needs no second daemon.
A file of that snapshot the base commit holds no copy of, such as `prompts/go/sub-owner.md` at a base commit that predates that file, is left out: it is removed from the snapshot and named on a line of the driver's output, so a pane that reads it fails loudly and no pane runs a prompt of neither commit.
The addressing the daemon appends after them, and the skills the plugins carry, are this checkout's in both arms.
Each run reads its panes' prompts back from the files their own command lines name, and stops the proof when a pane runs the other arm's.

Each step runs three times in the head arm and then three times in the base arm, each run on trees of its own and bounded at eight minutes, but for `a4` and `answers`, which a run that picks no arm makes in the head arm alone.
Their base arms are retired: each passed 10 of its 10 runs at the merge base, main 578c6abb, and its head arm 3 of 3, so no control can separate the arms there.
Each has a reason of its own.
`a4` drives R4 through the child's own architect, which main's #4203 gives every started child, and the base commit's own prompts tell that architect to tell its workers of a version once its parent approves it, which is R4 (measured at 26392323: dispatch://INFRA-175/artifact/a4-base10-2639232-txt and dispatch://INFRA-175/artifact/a4-head3-2639232-txt).
The rule `answers` tests, that a holder whose work a new version makes stale moves back with a reason naming the version and the change and one whose work it leaves current writes a comment naming the version and why, is written in the daemon's own news task (`holderRule`, `internal/workflow/design_news.go`), and both arms run the head's daemon, so the base's role prompts need not carry it (measured at e5081eb2: dispatch://INFRA-175/artifact/answers-base10-e5081eb-txt and dispatch://INFRA-175/artifact/answers-head3-e5081eb-txt).
The last line says so in each one's place, `a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203)` and `answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms)`, from the script's one list of those measurements, `head_only`.
The steps, the arms each runs in and the count of runs are the driver's step table's alone (`sessionsSteps` and `pickSessions`, in the untagged `internal/daemon/approved_version_news_transcript_test.go`).
The driver prints them as its plan before its first run, and under `-part-two-plan` prints the plan and makes no run, which the script's `plan` check reads before any session starts: the script keeps no copy of the table.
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

Three variables narrow the run to the runs one measurement needs, and the script passes them to its driver, which reads them (`pickSessions`) and prints the plan they make: `APPROVED_VERSION_NEWS_STEP` names one step by its word (`a4`, `off` or `answers`), `APPROVED_VERSION_NEWS_ARM` the one arm (`head` or `base`) every step it keeps runs in, a retired base arm among them, and `APPROVED_VERSION_NEWS_RUNS` how many runs each arm makes of each step.
Each left unset keeps every step, each step's own arms (the head arm alone for `a4` and `answers`, both for `off`), or three runs.
A value the driver refuses is refused with exit 2 in the `plan` check, in the driver's words.
The last line then names only the steps and arms the pick keeps, each counted against its count of runs, and a step whose base arm it leaves out is `no control`.
A run with any of the three set is a measurement, a partial run: its last line reads `MEASURED` in place of `PASS`, so it is never recorded as `c-live` passing, whatever variables a shell kept from an earlier measurement.
Its part of the line opens with the pick, then names each step and arm of a full run's plan that the pick leaves out, and its count of runs of each arm where it is not a full run's three.
A head run the pick makes that does not reach its assertion and pass still makes the line `FAIL`.
A measurement that reaches its end exits 0.
The run is made to read the counts on its line, such as how often a base arm passes; a base arm that fails at its assertion is one of those counts, not a failure of the run, and no exit status could carry the count.
So one command measures the `a4` base arm ten times, as the measurement that retired it did, and `APPROVED_VERSION_NEWS_STEP=answers` measures `answers`':

```sh
APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
  LEGION_TEST_OMP=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> LEGION_TEST_PG_DSN=<dsn> \
  bash scripts/e2e/approved-version-news.sh
# → "approved version news: MEASURED in <n>s (a partial run picked by APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10, leaving out a4 head, off head, off base, answers head, with 10 runs of each arm in place of 3: a4 base <p>/<n> (…); model calls: <n>, evidence: <dir>)", exit 0
```

The news task of the answers step carries its own closing rule (`holderRule`, `internal/workflow/design_news.go`).
That rule tells the worker to move back when its work is stale and to comment when it is current.
So the base arm passes that step as often as the head, which is why its control is retired.

`APPROVED_VERSION_NEWS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` where `TMPDIR` is unset, kept and printed) keeps the script's transcript and, in a fresh `part-two.*` directory of its own, the benchmark's output (`proof.log`) and, under the benchmark body's name (`RealSessionsTellAndAnswerANewVersion`, the directory `LEGION_TEST_DAEMON_LOG_DIR` gives it), the logs of `natsd`, the listener and Dispatch, each pane's own output (`panes/`) and each run's session transcripts (`transcripts/`).

## step-records-read.sh

```sh
scripts/e2e/step-records-read.sh <ISSUE>     # → "PASS: <ISSUE>: <n> records; …", exit 0
```

The check after the merge: once the release that records each step reaches a deployment, one real issue runs to done there, and this script reads that issue's step records and judges them by its plan.
It runs `dispatch steps --issue <ISSUE>` once and prints what the command printed, then `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z` once (`<PROJECT>` is the key's part before its number) and prints the line of `<ISSUE>` alone, then one verdict.
The explicit window lists every finished issue of the project under the plain header, as [`plan-ratings-read.sh`](#plan-ratings-readsh)'s read does: with no `--since` the command lists only the newest issues that have a plan or a rating, under another header.
In the steps answer it reads the header, then, where the records of the issue's newest run name an experiment, the line `Experiment <experiment>: variant <variant>.` right after it, and then one run per line; that line anywhere else is no run.
A run's line may end, after its 16 words, with its commits (` at <start>..<end>`, each the commit's first 10 hex digits or `-`) and then the check a fix fixes (` fix of <check>`: a plain word, with no space, quotation mark, backslash or control character, or one JSON string), as `dispatch steps` prints them; any other end is no run.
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

`scripts/e2e/lib/step-records-read.test.ts` (`bun test scripts/e2e/lib`, in CI's `test` job) runs it against a `dispatch` stand-in on PATH that prints a recorded answer of each command, the plan's as `dispatch plans` itself renders it: a whole answer passes with or without the `Experiment …` line right after the header, and with a run's line ending in each end `dispatch steps` prints after its 16 words, a run's line with any other end there is `UNKNOWN`, the merge record missing fails, the record of the plan's last step lost fails, an empty read is `UNKNOWN`, and each fault above has its row.


## plan-ratings-read.sh

```sh
scripts/e2e/plan-ratings-read.sh <PROJECT> <ISSUE>     # → "PASS: <ISSUE>: plan …, ratings …, time …, failed steps <n>[, variant <experiment>/<variant>]", exit 0
```

The check after the merge: once the release that rates each plan reaches a deployment, one real issue of the project runs to done there, and this script reads it among the project's finished issues.
It runs `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z` once and prints what the command printed, then one verdict on the line of `<ISSUE>`, an issue of `<PROJECT>`.
The explicit window lists every finished issue of the project, so an issue with no plan and no rating is listed and its faults named; with no `--since` the command lists only the newest issues that have a plan or a rating.
It reads each line after the header as one finished issue, which holds `on set model <-|n> off <-|n> unknown <-|n>` after `failed steps <n>`, and then `fixes <n>`, which a Dispatch older than the count of fixes leaves out.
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
Among its cases: a whole answer passes, an issue rated twice passes, an issue its owner planned passes, an issue of an experiment's group passes naming its variant, a line with no count of fixes passes with or without a variant, an empty read is `UNKNOWN`, and each fault above has its row.
The first step of `TestPlanRatingsLive` (`packages/daemon/internal/daemon/plan_ratings_live_test.go`, which the `daemon-live` job of `ci.yaml` runs by name) runs it against the Dispatch this checkout builds, with a `dispatch` on PATH that runs the same CLI, so it also reads finished issues a real Dispatch served rather than ones the test typed.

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

It could read nothing to judge where a command failed, a line has fewer than 16 words or words after them that are neither the run's commits (` at <start>..<end>`) nor the check a fix fixes (` fix of <check>`), or the log holds no read line.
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

## envoy-session-delivery.sh

The test of session delivery: every Envoy event reaches a real Oh My Pi session and a real Claude Code session exactly once, also when it was published while the session, its NATS connection, either listener or Dispatch was down, and when it was stored for a session before that session first registered.
The `session-scripts` leg of the `agent-harness` job runs it as a step on a hosted runner, with `SESSION_DELIVERY_EVIDENCE_DIR` under `$RUNNER_TEMP/agent-harness-logs/`, which the leg uploads when it fails.
The same leg then runs the two forms below that name `origin/main`, each a step of its own, with the base of the change, which the leg fetches first, as one commit id in place of `origin/main`.

```bash
LEGION_TEST_OMP=<omp> LEGION_TEST_CLAUDE=<claude> LEGION_TEST_PG_DSN='postgres://postgres@127.0.0.1:<port>/postgres?sslmode=disable' \
  bash scripts/e2e/envoy-session-delivery.sh     # → "ENVOY SESSION DELIVERY: PASS …", exit 0

# Negative controls: the listener and both plugins of an earlier revision.
… bash scripts/e2e/envoy-session-delivery.sh --build-from c3d09eec --expect-lost agent,issue,role
… bash scripts/e2e/envoy-session-delivery.sh --build-from 926040d9048572765639e56d516226b822288b46 --expect-lost role

# The rollout state production meets first: this checkout's hub with the plugins of the release
# before it. CI: agent-harness / session-scripts, step "Every Envoy event reaches the base's
# plugins once on this checkout's hub".
… bash scripts/e2e/envoy-session-delivery.sh --plugins-from origin/main

# The upgrade: the sessions start on the plugins of <rev> and are resumed on this checkout's, so
# one session's own life crosses the release — the move every Legion worker makes when its image
# is re-pinned. Only with disruption a, which is the window it upgrades in. CI: agent-harness /
# session-scripts, step "Sessions started on the base's plugins resume on this checkout's".
… bash scripts/e2e/envoy-session-delivery.sh --disruptions a --resume-plugins-from origin/main
```

Both sessions' model is [`lib/session-delivery-model.ts`](lib/session-delivery-model.ts), a stand-in on [`lib/messages-standin.ts`](lib/messages-standin.ts) that answers the setup prompt with its two Envoy tool calls (through Claude Code's ToolSearch where Claude Code defers them) and every other turn `ok`.
The sessions reach it through `ANTHROPIC_BASE_URL`, keyed by a placeholder of the run's own as their `ANTHROPIC_API_KEY`, and it refuses a request without that key.
No caller's `ANTHROPIC_*` variable reaches anything the run starts, and the run needs no model key.

It needs no Docker, tmux or root.
It needs `go`, `bun`, `jq`, `curl`, `socat` 1.8.0 or later (its `ACCEPT-FD` address), `setsid`, `psql`, `git`, `tar`, `pgrep`, `mkfifo` and `python3` (for [`lib/held-port.py`](#libheld-portpy)), and the checkout's `node_modules` (`bun install`).
Everything is built from the checkout:

- `natsd` (`packages/envoy/internal/testnats/cmd/natsd`) with JetStream on a store directory of the run's own;

- two listeners, machine id `shared`, where both sessions register, and machine id `dispatch`, the one Dispatch sends through;

- Dispatch (`envoy-dispatch`), on a database the run creates in the Postgres `LEGION_TEST_PG_DSN` names and drops on exit.
  The script starts no Postgres, and Dispatch needs pgvector;

- an Oh My Pi session, `omp --mode rpc --no-extensions -e <pi-envoy>`, the plugin packed by [`lib/pack-plugin.sh`](#libpack-pluginsh);

- a Claude Code session, `legion claude-bridge -- claude -p --input-format stream-json
  --output-format stream-json --verbose --replay-user-messages --thinking-display summarized …`,
  configured as `packages/daemon/internal/runtime/tmux/claude.go` configures a Legion pane:
  an MCP config that runs claude-envoy's `dist/envoy-channel.js`, both plugin directories, `LEGION_CLAUDE_INBOX` from the bridge.
  The claude-envoy plugin is the run's own copy, built from this checkout into its work directory (`packages/claude-envoy/scripts/build.ts --out`), since a pull request's tree carries no fresh `dist/` or `legion/`.
  Claude Code is the binary `LEGION_TEST_CLAUDE` names.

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
Each step prints `CHECK <step>: PASS` or `CHECK <step>: FAIL: <why>`: prerequisites, build, services, sessions, consumer-delivery, then one line per window from the table (`window-<letter>-<disruption>`), `issue-order` and `sessions-stop`.
A missing input or tool fails the `prerequisites` check, naming it.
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
| `LEGION_TEST_PG_DSN` | required | a loopback Postgres with pgvector; the run creates and force-drops a database of its own there with `psql`, gives Dispatch the connection string [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `run_database_url_env` rebuilds for that database, and refuses the DSN in `prerequisites`, before any build or service, when [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses the host or the rebuild |
| `LEGION_TEST_OMP` | required | the Oh My Pi the pi session runs (`.github/actions/install-omp` installs the build `.omp-pin` pins and exports it) |
| `LEGION_TEST_CLAUDE` | required | the Claude Code the cc session runs, by an absolute path (`.github/actions/install-claude-code` installs the release `.claude-code-pin` pins and exports it) |
| `SESSION_DELIVERY_MODEL` | `claude-haiku-4-5` | both sessions' model name (Oh My Pi gets `anthropic/<model>`), which the stand-in answers whatever it is |
| `SESSION_DELIVERY_HEARTBEAT_MS` | `10000` | the sessions' `ENVOY_HEARTBEAT_MS` |
| `SESSION_DELIVERY_SETTLE_S`, `SESSION_DELIVERY_HOLD_S` | `60`, `15` | the per-window waits above; window e waits 60 s longer, the outbox's claim window |
| `SESSION_DELIVERY_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `table.txt`, `events.jsonl` (each event's marker, window, kind, the publisher's answer and the expected count), `logs/` (the builds, natsd, both listeners, Dispatch, the proxies, the stand-in and its requests, and each port's keeper, `keep-<server>.log`), `ports/` (the keepers' port files and sockets) and `sessions/<pi\|cc>/` (each launch's RPC output and stderr, and the transcripts) |

No `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `LEGION_*` (but the three `LEGION_TEST_*` inputs), `CLAUDE_*`, `ANTHROPIC_*`, `PGHOSTADDR`, `PGSERVICE` or `PGSERVICEFILE` variable of the caller reaches anything the run starts.
On any exit the run stops everything it started by the pid it was started as (a session or proxy by its process group, and each keeper after the servers) and drops its database.
Exit status: 0 pass, or the negative control holds;
1 a check failed, a missing input or tool among them.
Do not edit the script while a run is going: bash reads it as it runs.

## nats-callout-sessions.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  LEGION_TEST_OMP=… LEGION_TEST_CLAUDE=… LEGION_TEST_CODEX=… \
  bash scripts/e2e/nats-callout-sessions.sh [--binaries <dir>]     # → "nats-callout-sessions: 17 of 17 checks passed", exit 0
```

The live proof of the NATS auth service's `r-kinds` and `r-refusal` with sessions: its verification's check `c-callout-kinds`.
An Oh My Pi session, a Claude Code session and two Codex CLI sessions, each the pinned host itself with this checkout's plugin, each connecting to the hub with its own broker token, are admitted to their own channels and receive a direct message, again after a restart of the listener and again after a restart of the hub's server on the same store;
and a probe run in one session's own environment is refused another session's channel by name.
The `nats-callout-sessions` leg of the `agent-harness` job runs it as a step on a hosted runner, with `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR` under `$RUNNER_TEMP/agent-harness-logs/`, which the leg uploads when it fails.

The stack is `packages/envoy/scripts/dev-stack.sh --callout`: the brokers, the listener, Dispatch and `nats-server` behind the NATS auth service, each the process production runs, built from this checkout.
dev-stack.sh restarts natsd (SIGUSR1) and the listener (SIGUSR2) in place, on the ports they served, and natsd on the same JetStream store and callout keys.
Every argument of the script is dev-stack.sh's.

The sessions are the hosts themselves:
the Oh My Pi binary in RPC mode with this checkout's pi-envoy packed as the release packs it, the pinned Claude Code under `legion claude-bridge` (built from this checkout) with this checkout's claude-envoy,
and the pinned Codex CLI in a tmux server of the run's own with this checkout's codex-envoy packed as the release packs it (`scripts/build.ts --codex-out`, `bun pm pack`) and installed with Codex's own `codex plugin marketplace add` and `codex plugin add` into a fresh Codex home under `${XDG_CACHE_HOME:-$HOME/.cache}` (outside `TMPDIR`, where Codex refuses its helper binaries).
Each delivery may start a model turn, and every host calls the run's own model stand-in, [`lib/messages-standin.ts`](lib/messages-standin.ts) on loopback, which answers each turn with one end-turn text and refuses any request without the run's placeholder key; no check needs a model to call a tool, and the run needs no model key.
Oh My Pi and Claude Code call it over Anthropic Messages (`ANTHROPIC_BASE_URL`, the model `claude-haiku-4-5`, which Oh My Pi runs as `anthropic/claude-haiku-4-5`),
and Codex over OpenAI Responses, through a model provider of its `config.toml` whose `base_url` is the stand-in's `/v1` and whose model, `standin-codex`, the stand-in's model listing names.
Before anything else starts, [`lib/model-endpoint.sh`](#libmodel-endpointsh)'s preflights hold the stand-in to the key: `model_key_preflight`'s `GET /v1/models` answers the key 200 and no key 401, and `responses_key_preflight`'s lists `standin-codex` to the key too.
The binaries are the pins the leg's install actions install and export, `LEGION_TEST_OMP`, `LEGION_TEST_CLAUDE` and `LEGION_TEST_CODEX` (the table below), each held to its pin.
A missing input or tool refuses the run, naming it, with exit status 2, before anything starts, on a runner as anywhere: no host is ever skipped.

The Oh My Pi session is told `NATS_AUTH=broker` in its environment and the Claude Code session `"natsAuth": "broker"` in its `envoy.json`, so both ways of naming the credential run.
A Codex session can be told either way, so there are two: `codex-env`, told `NATS_AUTH=broker` in its environment alone, which reaches the plugin's MCP server only because the plugin's manifest names `NATS_AUTH` among its `env_vars`, and `codex-file`, told `"natsAuth": "broker"` in its `envoy.json`.
Each trades the stack's pod identity for a token naming its own session, which the script first registers for that pod, as a deployment's daemon does.

| check | what it holds |
| :--- | :--- |
| `receives (omp)`, `receives (claude)`, `receives (codex-env)`, `receives (codex-file)` | a direct message (`POST /v1/messages/send`) reaches the session: its own consumer (`s-<id>`, `/jsz`) acks the stream sequence it was delivered, which the listener does only on the host's `done` (a Codex session's once `codex queue` stored the message); the hub lists the connection as admitted as `session/<id>` (`/connz?auth=true`), and the host's own record shows the message |
| `receives-after-listener-restart (…)` | the same, after the listener was restarted on its port |
| `receives-after-hub-restart (…)` | the same, after natsd was restarted on its port and store and the listener reconnected to it |
| `probe-refused-other-session` | `natsprobe` in the Oh My Pi session's environment is served its own channel and refused the Claude Code session's: `Permissions Violation for Subscription to "notifications.envoy.deliver.<id>"` |
| `probe-refused-other-session (codex-env)`, `(codex-file)` | `natsprobe` in the environment the Codex session's plugin server got (read from its `/proc/<pid>/environ`, so as the manifest's `env_vars` filtered it), presenting the credential the plugin's own settings resolve there ([`codex-probe.ts`](../../packages/pi-envoy/scripts/role-takeover/codex-probe.ts): the broker token, or none), is served its own channel and refused the Oh My Pi session's, and in the Oh My Pi session's environment it is refused the Codex session's |
| `transcript-in-evidence (codex-env)`, `(codex-file)` | read after the teardown: the `sessions/` the teardown left in the evidence holds the Codex session's own transcript, the file its receives read, whose first line names the session's id; the row copies nothing itself |

A receive that fails says where it stopped: `not admitted` when the hub lists no connection admitted as that session; `not acked` when the host shows the message but its consumer acked nothing new.
Two negative controls, `NATS_CALLOUT_SESSIONS_CONTROL`:
`seedless` starts every session with no credential named, so the auth service admits no connection and every receive FAILs `not admitted`, and each Codex probe row FAILs, its plugin's settings presenting no credential; the Oh My Pi probe row, which trades with the broker variables alone, passes;
`manifest-drops-nats-auth` installs the Codex plugin with `NATS_AUTH` taken out of its manifest's `env_vars`, so Codex hands `codex-env`'s server no `NATS_AUTH` and it dials with no credential: `codex-env`'s receives FAIL `not admitted`, naming the manifest, its probe row FAILs, presenting none, and the others pass.
Each exits 1.

| input | default | meaning |
| :--- | :--- | :--- |
| `LEGION_TEST_PG_DSN`, else `DATABASE_URL` | none: refused | the Postgres server dev-stack.sh creates its two databases on and drops on exit |
| `LEGION_TEST_OMP` | none: refused | the `omp` of the build `.omp-pin` names (`.github/actions/install-omp`), its `--version` held to `.omp-pin`'s release and, for a mise install of oh-my-pi, its install to `.omp-pin`'s build |
| `LEGION_TEST_CLAUDE` | none: refused | the Claude Code of the release `.claude-code-pin` names, by an absolute path (`.github/actions/install-claude-code`), its `--version` held to that release |
| `LEGION_TEST_CODEX` | none: refused | the native `codex` of the release `.codex-pin` names (`.github/actions/install-codex`), which `codex --version` must print as `codex-cli <release>` (tested with 0.154.0) |
| `NATS_CALLOUT_SESSIONS_CONTROL` | unset | `seedless` or `manifest-drops-nats-auth`, the negative controls |
| `NATS_CALLOUT_SESSIONS_EVIDENCE_DIR` | a fresh directory under `TMPDIR` | kept and printed: `dev-stack.log`, `stack-logs/` (every server's log, each restarted one's earlier log beside it), `client-logs/` (each build's and host's own logs), `answers/` (each send's answer, each acking consumer's state, the stand-in's requests and the probe's output) and `sessions/` (each host's transcript and logs, and each Codex terminal) |

It needs `go`, `bun` with this checkout's `node_modules`, `psql`, `curl`, `jq`, `python3`, `tmux`, `setsid` and `mkfifo`, and no container or credential from outside the runner.
No `AGENT_SECRETS_*`, `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `OMP*`, `PI_*`, `ANTHROPIC_*`, `CLAUDE_*`, `CODEX_*` or `OPENAI_*` variable of the caller reaches anything the run starts; the run's placeholder model key reaches its hosts' environments alone, never an argv.
Exit status: 0 every check passed; 1 a check failed (`CHECK <check>: FAIL: …`); 2 refused (an input or tool is missing, a pin does not match, or the stack or a host did not start).

## forward-count.sh

```sh
bash scripts/e2e/forward-count.sh --from 2026-11-10 --to 2026-11-23 [--readings <readings.jsonl>]     # → "forward count: …", exit 0
bash scripts/e2e/forward-count.sh --from <release day> --days 14 --readings <readings.jsonl>
```

The script collects returns from the retro and the merge within a date window, across the projects a Legion daemon runs (checks `c-forward-count-history` and `v-forward-count`).
`collect` reads Dispatch for the returns, GitHub for each pull request's timeline, and the roles' own transcripts in the transcript store through `tq`; with `--readings` it then runs `resolve`, which writes `resolved.jsonl`, `summary.txt` for the window and `summary-<PROJECT>.txt` for each project.
Each collect reads its sources again, even when it reuses an output directory.
Without `--readings` the run stops after `collect`, with `returns.jsonl` for the readers to read.
The readers read each return by `packages/pi-legion/scripts/skill-scenarios/rubrics/forward-count.md`, the planted returns of `planted-for-readers.jsonl` first.
Reader 2 reads only returns that reader 1 does not count against R23.

Run `bun install` in the checkout.
The script needs `bun`, `gh` signed in, `jq`, and `tq` on PATH for the transcript store.
The shared operator Dispatch helper resolves the server URL and bearer as the `dispatch` command does.
It uses the same-server rule for file credentials and defaults to `${XDG_CONFIG_HOME:-$HOME/.config}/legion/envoy.json`.
The run writes that bearer into a file of its own `mktemp -d`, mode 0600, and deletes that directory at its exit.
It holds no GitHub credential at all: the count reads GitHub through `gh api`, which routes each call to the role App of the repository the path names, because a session of this fleet may not read a person's own `gh auth token` (the `gh` shim refuses it: "A call that acts as that login is the owner's own signature on GitHub; no agent process may use it").
The hosted control keeps the other channel, a `--github-token-file` and HTTP requests to `--github-api-url`, because its GitHub is a stand-in of the run's own that no `gh` reaches.
It reads and starts nothing else: no write of any kind reaches Dispatch or GitHub.
No CI job runs it: it is a tool that a person runs, as the `legion: tool` line at the top of the script says.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `forward count: …`, with the window's summary where `--readings` was given | the run read the window and wrote its files |
| 1 | the program's own failure | `collect` or `resolve` failed |
| 2 | `UNKNOWN: <reason>` | nothing could be read: no Dispatch is named, no credential, no `bun`, `gh`, `jq` or `tq` on PATH, or a usage error |

## lib/loopback-dsn.py

Prints what libpq reads from a PostgreSQL DSN, rewrites that DSN to name a run's own database, or refuses the DSN in one line.
Python 3.9 or later, the standard library, and libpq itself, which it loads with `ctypes`.
Eleven call sites read a DSN with it before they start anything, each of which creates, resets or drops something on the server its caller's DSN names.
Five are proofs of their own:
[`verification-results.sh`](#verification-resultssh), [`dispatch-claimant-delivery.sh`](#dispatch-claimant-deliverysh), `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and [`envoy-session-delivery.sh`](#envoy-session-deliverysh).
Each of those five call sites calls it in one line, through [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s `require_loopback_dsn` or through its `run_database_url`, which begins with the same check.
Four of them source that file through [`lib/rig.sh`](#librigsh), and [`envoy-session-delivery.sh`](#envoy-session-deliverysh) sources it on its own:

```sh
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
```

The sixth is [`approved-version-news.sh`](#approved-version-newssh)'s `arguments` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it builds or extracts anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The seventh is the skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`, which reads a batch's `SKILL_SCENARIOS_POSTGRES_URL` with `require_loopback_env` in `services_up`, checks there with `run_database_url_env` that a run's connection string can carry it, and gives each run's Dispatch the string `run_database_url` rebuilds, in `own_dispatch`, through the copy [`lib/rig.sh`](#librigsh) sources.
The eighth is `hook-prompt-two-builds.sh`'s `prerequisites` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before it takes the base commit's tree, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The ninth is `dispatch-broker.sh`, a tool, which reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before anything builds or starts, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The tenth is [`dispatch-served-addresses.sh`](#dispatch-served-addressessh)'s `prerequisites` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_dsn` before it builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The eleventh is `require_test_pg_dsn` in [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), which sources [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself: [`lib/live-rig.sh`](#liblive-rigsh)'s run calls it in its `prerequisites` check, and it reads `LEGION_TEST_PG_DSN` with `require_loopback_env` before the run builds anything.
`require_loopback_env` takes the variable's name rather than its value and hands the value to `require_loopback_dsn` with the shell's xtrace off, so a run under `bash -x` traces no DSN, where a caller's own line that passed the DSN would trace it.
[`envoy-session-delivery.sh`](#envoy-session-deliverysh) reads its DSN with `run_database_url` alone, in the step that names the run's own database, through `run_database_url_env`, which takes the variable's name in the same way.
It creates and drops that database with `psql_env`, which takes the name in the same way too, and hands Dispatch the connection string `run_database_url_env` rebuilt from a subshell that turns xtrace off before it expands that string, so a run of it under `bash -x` traces no part of the DSN.
Every proof that writes a server its caller's DSN names reads that DSN with this guard before it starts anything.
That is the first of two frames for the call sites that run a test binary of `packages/daemon`, the sixth, the eighth, the ninth and the eleventh: this guard reads the caller's DSN with libpq in the shell, and that binary reads every DSN it builds from that one back with pgx inside itself (`DatabaseURL`, `packages/daemon/internal/testpg/testdb/testdb.go`).
The rationale is written once, above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh): the client the run then writes that server with must be libpq too, because libpq and a URL parser read different text as the host.
That one copy also says which client each call site then writes the server with, what the pinned `github.com/jackc/pgx/v5 v5.11.0` carries for the two proofs that give Dispatch the caller's raw DSN and for the binary's own rewrites, and what a raise of that pin moves.

A caller clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before its first connection, because this helper reads the DSN alone.
psql reads `PGHOSTADDR`, and `PGSERVICE` with `PGSERVICEFILE` name an entry of `~/.pg_service.conf` that can set `hostaddr`.
Measured with an exported entry that sets `hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and the helper printed `127.0.0.1` for the same DSN.
Each of the five proofs of their own drops the three before its first connection, in the sweep of the environment it does not inherit, and so does `dispatch-served-addresses.sh`.
[`approved-version-news.sh`](#approved-version-newssh), `hook-prompt-two-builds.sh`, `dispatch-broker.sh` and `require_test_pg_dsn` in [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) unset them before their own calls.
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
The proofs reach it through `run_database_url` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), which all eleven source.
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
[`lib/rig.sh`](#librigsh) sources this file, which is how five of the eleven call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts have it: four of the first five and the seventh (pi-legion's skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`).
The fifth, [`envoy-session-delivery.sh`](#envoy-session-deliverysh), sources it on its own, since that proof keeps an `await_port_file` and a `keep_port` of its own and sources no rig.
The sixth, [`approved-version-news.sh`](#approved-version-newssh), sources it on its own too, and calls `require_loopback_env` in its `arguments` check, before it builds or extracts anything.
The eighth, `hook-prompt-two-builds.sh`, sources it on its own, and calls `require_loopback_env` in its `prerequisites` check, before it takes the base commit's tree.
The ninth, `dispatch-broker.sh`, sources it on its own as well, and calls `require_loopback_env` before anything builds.
The tenth, [`dispatch-served-addresses.sh`](#dispatch-served-addressessh), sources it on its own as well, and calls `require_loopback_dsn` before anything builds.
The eleventh, [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), sources it on its own as well, and its `require_test_pg_dsn` calls `require_loopback_env` in the `prerequisites` check of [`lib/live-rig.sh`](#liblive-rigsh)'s run, before anything builds.

```sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"     # sourced, never run
```

- `require_loopback_dsn VAR NAME DSN WHAT`

  assigns VAR the host libpq reads from DSN, which is `127.0.0.1`, `localhost` or `::1`, and returns 0.
  For a DSN [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses it assigns VAR that refusal line and returns 1, so each caller ends the run in its own words (`|| fail "$db_host"`, and `|| refuse "$db_host"` in [`approved-version-news.sh`](#approved-version-newssh), `hook-prompt-two-builds.sh`, `dispatch-broker.sh` and [`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh), whose `refuse` exits 2).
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
  This mode refuses every DSN the guard refuses, and a value the rebuilt string cannot carry as well, so [`envoy-session-delivery.sh`](#envoy-session-deliverysh) calls it in its setup step as its one read of the DSN, before any build or service

- `run_database_url_env VAR NAME DATABASE WHAT`

  is `run_database_url` on the DSN the variable NAME holds, read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](#envoy-session-deliverysh) calls it, and so does the skill-scenario rig's `services_up`, for the placeholder database it checks a batch's URL against.

- `psql_env NAME ARG…`

  runs `psql` on the DSN the variable NAME holds, with ARG… after it, and returns `psql`'s status; the DSN is read inside the function rather than passed by its caller, as `require_loopback_env` reads it.
  [`envoy-session-delivery.sh`](#envoy-session-deliverysh) creates and drops its run's database through it.

- `empty_public_schema URL`

  drops every table, view, routine and type of the `public` schema of the database URL names, and keeps the extensions that schema holds.
  It returns the status of its `psql`, so the caller ends the run in its own words (`|| fail "could not empty the database's public schema"`).
  The cluster's master role installs `vector` (`0072_embeddings_core.up.sql` takes it as given with `create extension if not exists`), and the role a run connects as need not be that role.
  A `drop schema public cascade` would remove `vector` with the schema and leave a database no build can migrate.
  A Legion pod's test server is one such case: every database made from its `template1` holds `vector`, and its login may not create it again.
  [`verification-results.sh`](#verification-resultssh) and [`dispatch-claimant-delivery.sh`](#dispatch-claimant-deliverysh) call it

`require_loopback_dsn` and `run_database_url` share one call to `lib/loopback-dsn.py`, which takes the DSN from the environment of a command substitution's own subshell, so no process list holds the password.
Every helper here turns the shell's xtrace off for itself (`local -`), so a run under `bash -x` traces no DSN and no connection string from inside one.
A caller whose DSN is the value of NAME itself passes NAME alone, to `require_loopback_env`, `run_database_url_env` or `psql_env`; a caller that keeps the DSN or a connection string in a variable of its own traces it wherever it expands that variable with xtrace on, which is why [`envoy-session-delivery.sh`](#envoy-session-deliverysh) starts Dispatch on its own from a subshell that turns xtrace off first.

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

The wait for the port file [`lib/held-port.py`](#libheld-portpy) writes, which `lib/rig.sh`'s `start_held` and `keep_port`, `envoy-session-delivery.sh`, [`nats-callout-sessions.sh`](#nats-callout-sessionssh) (for its model stand-in's port file), and `packages/envoy/scripts/search-smoke.sh` share.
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
Stage 1 prints it, and Stage 4a, Stage 4b, the Claude Code backend proof and the clean-session-stop proof print it through their own `note`.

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

- `--omp-path <binary>`

  optional: the Oh My Pi binary steps 2 and 3 run in place of a build, an absolute path to an executable file, run by its real path with no `mise` call at all, as the daemon runs `LEGION_OMP_PATH` (`ResolveInvocation`, `packages/daemon/internal/omplaunch`).
  [`claude-backend-tmux.sh`](#claude-backend-tmuxsh) passes `LEGION_OMP_PATH` here where it is set, as a Legion issue pod sets it to its own Oh My Pi: mise has no build of the pin there, and an install would download one for these two steps alone.
  Refused when empty, beside `--omp`, when it is not an absolute path, and when it is not an executable file.

The first four flags are required; each refusal names its flag and exits 2.
Stdout is exactly one line, the installed manifest's path as `HOME=<home> OMP_PROFILE=<name> omp plugin list --json` reports the plugin;
for `pi-legion` that is the manifest the daemon's contract gate reads under the same profile (`pluginManifestPath`, `packages/daemon/internal/daemon/bootgate.go`).
Every step's own output goes to stderr.

The plugin is packed by [`lib/pack-plugin.sh`](#libpack-pluginsh), the release's pack steps run in a staged copy of the checkout, into the run's `mktemp -d` directory (never beside `package.json`, so an interrupted run strands no `.tgz` in the checkout).
Then:

1. unpack the tarball into `<dir>` (`worker.Dockerfile`'s `mkdir -p /out/<package>` and `tar xzf ./*.tgz -C /out/<package> --strip-components=1`);

2. `OMP_PROFILE=<name> omp plugin install <dir>` (`worker.Dockerfile`'s `omp plugin install /opt/legion/<package>`);

3. `OMP_PROFILE=<name> omp plugin list --json` must show the package, by its npm name, at the tarball's version, enabled, and resolving to `<dir>`.

Steps 2 and 3 run the binary `--omp-path` names, else the Oh My Pi `--omp` names, else the one the daemon pins (`.omp-pin`), under `HOME=<home>`, from `<dir>`, as the daemon runs it:
the binary by its real path, or the build's own `bin/omp` by its absolute path (`mise where <pin>`) under `mise x <pin> --`, never an `omp` looked up on the caller's `PATH`.
An operator's wrapper there (the devbox's `~/.dotfiles/shims/omp`) reads its own files from `HOME`, which is the run's, and its own setup could rewrite the profile.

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
Stage 4a, Stage 4b, the Claude Code backend proof and [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) (which Stage 4b and pi-legion's skill-scenario rig run) read the variable through it.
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
`X-Api-Key: !hawk-token`), so an Oh My Pi on that profile reaches Anthropic with no provider key.
Stage 4b runs it for its controller's profile, and pi-legion's skill-scenario rig for each label's profile.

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

The model endpoint a key file's key is for, or a proof's own model stand-in, sourced by [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh), `clean-session-stop-tmux.sh` and `envoy-session-states.sh`, whose own `note` and `fail` it calls, by [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh), and by [`nats-callout-sessions.sh`](#nats-callout-sessionssh), which also holds Codex's route to its key with `responses_key_preflight`.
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

The Codex CLI sessions of [`nats-callout-sessions.sh`](#nats-callout-sessionssh), which sources it; it keeps the Codex sessions' lifecycle, and the script keeps the checks and the one table of how each session is told its credential and what each control changes (`told`, `manifest_drops`), which it reads.
`codex_pack` builds and packs the Codex plugin as the release does (`scripts/build.ts --codex-out`, `bun pm pack`) into a marketplace of the run's own, and takes the control's variables out of its manifest's `env_vars`.
`codex_start` starts each session as the pinned Codex CLI in a tmux server of its own and makes its first prompt.
`codex_stop` keeps each Codex's terminal in the evidence and quits it, and `codex_clean` removes the sessions' Codex homes and sockets.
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
`shared-clone-kind.sh` and `issue-pod-start-kind.sh` also use it for their transcripts.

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
`burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh`, `issue-pod-start-kind.sh`, `dispatch-claimant-delivery.sh`, `dispatch-served-addresses.sh`, `verification-results.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `hook-prompt-two-builds.sh` and [`approved-version-news.sh`](#approved-version-newssh) source it.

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
Or it is the closing brace of a function, and then every call of that function, in the script and in each script that sources it, stands alone on its line and is held to the same rule in its own shell.
A run a signal ends never reaches that statement, so the mark alone keeps it from passing.

The lib sets no signal trap, and a script needs none for this rule.
bash runs a trapped signal's handler only once the foreground command returns, and a proof runs its driver in the foreground for up to an hour, so a trap would make a killed proof wait for its driver:
measured in a Legion pod, a `TERM` trap held a shell's exit for 6069 ms behind a 6 s `sleep`, against 1217 ms with no trap.
`dispatch-claimant-delivery.sh`, `verification-results.sh`, `clean-session-stop-tmux.sh` and `envoy-session-states.sh` trap `INT` and `TERM` for their own teardown, and pass the signal's status (130, 143) to `run_verdict`:
each traps them to its teardown with that status.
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
A subshell starts with the value the shell had when it forked, so a run made in a subshell sets its own mark, and the script around it calls its own `run_end`.

`lib/run-verdict.test.ts` drives the real lib with a fixture proof killed by `TERM`, `INT` and `HUP` between its checks, killed in its setup, ended by an `exit 0` of its own, and run to its end, and only the last prints PASS.
It also holds every script here to the rule: no `EXIT` trap prints PASS but through `run_verdict`, a script whose trap does reaches a `run_end`, and each `run_end` stands where nothing but the shell's end follows it, read as above.
Its rows of the reader read scripts of their own, written in the place of an entry script here.
A `run_end` put last in a `left()` that the script calls after its driver and again after its negative control's fails that row at both calls, since more of the script runs after each.
A call of a `negative_control` that ends in its `run_end`, with `&& note x` after it on its line, fails it too, since `note x` runs after the call.
A one-line `if …; then …; fi` in an `else` branch, with more after its `fi` or not, closes its own `if`, and so does a `fi` before a comment, so the line after the outer `fi` is still read.
`lib/approved-version-news-runs.test.ts` drives the real `approved-version-news.sh` over stand-ins of `go`, `jj`, `python3` and Oh My Pi (`lib/approved-version-news-fixture.ts`), from a scratch checkout whose first commit is its base and whose next commit adds a news mark, killed in its `plan` check and in its sessions' run by a signal to the whole process group (`lib/run-verdict-fixture.ts`), and run to its end.
It also drives the script from a branch merged forward past main's commit that adds the marks, where the base is that commit's parent and the merge base of `HEAD` and `origin/main` carries the marks, and from histories with no base, which the script refuses.

## lib/go-tests-passed.sh

The read a live proof makes of a Go test's own result line.
Sourced, never run: it defines `go_tests_passed`, sets no variable, and needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"     # sourced, never run
missing=$(go_tests_passed "$log" TestA TestB) || fail "no --- PASS line for $missing"
```

A run of `go test`, or of a test binary built with `go test -c`, exits 0 when its `-run` pattern matches no test, and exits 0 when the test it runs calls `t.Skip`.
So a proof that read the exit status alone would pass a renamed test, or one that skipped, having proved nothing.
A proof reads the test's own line instead: `go test -v` (a test binary's `-test.v`) prints `--- PASS: <name> (<seconds>s)` at the start of the line for a top-level test, and four spaces deeper for each level of subtest.

`go_tests_passed LOG NAME...` returns 0, printing nothing, when for each NAME a line of the file LOG starts with `--- PASS: NAME (`.
Otherwise it prints on stdout one line, the NAMEs that have no such line, in the order given and separated by single spaces, and returns 1, so the caller names them in its own FAIL line.
A LOG the shell cannot open counts every NAME as missing, and the shell names the file on stderr.
Called with no NAME, it prints `go_tests_passed: name at least one test` on stderr and returns 2, since an empty list must never pass.
Called with an empty NAME, it prints `go_tests_passed: a test name is empty` on stderr and returns 2 before it reads LOG, since that NAME's line, `--- PASS:  (`, is one no run prints, yet the missing list could not name it, so it would pass any run.

The line must start with that exact text at its first column, and the text is fixed, never a pattern:

- `--- PASS: TestFooBar (` does not satisfy `TestFoo`, since the ` (` after the name is part of the text

- a subtest's line, indented four spaces for each level, satisfies no NAME, so a caller names top-level tests alone

awk's `index` matches the text, which awk reads from the environment of its one command rather than from `-v`, which reads backslash escapes in a value; grep would read a pattern.
LOG reaches awk on stdin, never as an operand: awk reads an operand of `-` as its stdin, and one of the form `name=value` as a variable to set, after which it reads its stdin, so either would read the caller's stdin in place of LOG.

[`controller-sweep-kind.sh`](#controller-sweep-kindsh) (each driver's check), [`stage4a-sandbox-runtime.sh`](#stage4a-sandbox-runtimesh) (the `harness` check), `dispatch-broker.sh` (each check its mode selects) and [`dispatch-served-addresses.sh`](#dispatch-served-addressessh) (its two tests) call it.
[`lib/go-tests-passed.test.ts`](lib/go-tests-passed.test.ts) (`bun test scripts/e2e/lib`) drives the function over the log of a run whose `-run` matched no test, a skip, a longer name's line and a subtest's line, over a LOG whose path awk would read as a `name=value` assignment while stdin holds the test's line and a LOG that does not exist, and over a call that names no test and one that names an empty test, and the code of the first three callers that reads its driver's output over a stand-in driver that exits 0: `drive` and `run_harness`, each taken out of its script, and the whole of `dispatch-broker.sh` over stand-ins of `go`, `psql` and `python3`.

## lib/rig.sh

The host-side helpers a stage proof sources for its rig: bounded waits, ports, the processes the run starts, and their teardown.
Stage 1, Stage 4b and the Claude Code backend proof source it, as do the docs site's broker and operator-walkthrough recorders and pi-legion's skill-scenario rig.
Five of the eleven call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts source it too, for [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s two helpers, which this file sources for them: four of the first five and the seventh, pi-legion's skill-scenario rig.
`envoy-session-delivery.sh` is the fifth: it sources `lib/loopback-dsn.sh` and [`lib/port-file.sh`](#libport-filesh) on its own, and keeps an `await_port_file` and a `keep_port` of its own.
[`approved-version-news.sh`](#approved-version-newssh) is the sixth: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.
`hook-prompt-two-builds.sh` is the eighth: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.
`dispatch-broker.sh` and [`dispatch-served-addresses.sh`](#dispatch-served-addressessh) are the ninth and the tenth: each sources `lib/loopback-dsn.sh` on its own, and sources no rig.
[`lib/live-daemon-proof.sh`](#liblive-daemon-proofsh) is the eleventh: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.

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
  It prints why and exits 2 when the run's processes could not be read, so no caller reads an unread machine as one with nothing left.
  Each sweep that ends them is `stop_marked_processes "$work"`, which signals only the marked processes

- `real_bin_path DEST NAME…`

  symlinks `DEST/NAME` to the real `NAME` binary `mise which NAME` resolves in the caller's own environment, for every `NAME`, and prints `DEST`:
  a devbox's own `jj` resolves through a shim chain that a pane's relocated `HOME` (`make_omp_home`) breaks, since mise has no pin for a directory whose global config a relocated `HOME` hides
  — `jj`'s own shim hands the call straight back to itself, exit 127.
  tmux also breaks for the daemon itself, which runs it with the pane environment's allow-list alone:
  under the daemon's tmux environment, which moves the XDG directories under the state directory (a relocated `HOME` has the same effect), a shimmed tmux run from a directory under the operator's real `HOME` finds that `HOME`'s mise config as a parent directory's config with no trust record, and exits 1, which the daemon's boot reads as a failed scrub of its private server's environment, not as no server, so boot refuses.
  Where mise pins no `NAME`, as on a host whose mise pins none of these tools, such as a Legion issue pod, `DEST/NAME` links to the first `NAME` on `PATH` that is the program itself ([`first_native`](#libprocess-treesh)), past the wrapper scripts such a host puts first (a pod's `/opt/legion/bin/gh` and `jj`), since the daemon's boot refuses a first `gh` that is a script;
  it refuses, naming both reasons, where no `NAME` on `PATH` is the program itself either.
  mise pins no `NAME` where `mise which NAME` fails saying `NAME is not a mise bin` and `mise ls --current --missing` names no pin mise has not installed, since mise says the same words for a pin it has not installed.
  Every other failure of `mise which NAME`, as under a config mise does not trust or cannot read, and a pin not installed each stop the run, naming `NAME` and mise's own words, with no link made, so a host whose mise pins `NAME` never takes another `NAME`; mise's stderr never reaches a link, whose target is what mise prints on stdout.
  Stage 1 prepends `real_bin_path "$work/realbin" tmux` to its daemon's PATH when its first tmux is a script or mise itself, and keeps a real tmux binary, such as CI's apt tmux, otherwise;
  `claude-backend-tmux.sh` prepends `real_bin_path "$work/realbin" gh jj tmux bun` to the daemon's own PATH (`start_daemon`), which every pane inherits (`paneEnvAllowList`)

`lib/run-processes.test.ts` (`bun test scripts/e2e/lib`) runs `run_processes` over the devbox's own `/proc`, under an `ERR` trap that prints, with a `readlink` on `PATH` that records every call and answers nothing and a `grep` that counts its calls:
it names a process that carries the run's mark and a pane-shaped one whose `XDG_CONFIG_HOME` is under the run's state, leaves a process working in the run's directory, a `tail -f` of its transcript and an unrelated one alone, runs a handful of greps and no `readlink`, and trips no trap.
It names a marked process double-forked to pid 1, which no tree the run started holds, once the process's exec of `sleep` is done (`untilExecDone`): inside the exec its `/proc/<pid>/environ` reads empty while its exe link, and then its command line, already name `sleep`, so a walk then names nothing, and the sweep row waits on its escaped process the same way.
Every row of the file has the directory's row bound (`rowWaits(libRowBoundMs)`, [`lib/row-waits.ts`](#librow-waitsts)), whatever the runner's command line, and its waits on the kernel, `untilExecDone` among them, run until 20 s before it, then fail naming what they waited for; no shorter span decides a wait, since a loaded devbox held an escaped process inside its exec for more than the 3 s a fixed wait gave it.
`listening_holders` names only this test process, the holder of the socket on `127.0.0.1:PORT`, while another process listens on `127.0.0.2` with the same port, and while one listens on `1.0.0.127` with it, where `IP_FREEBIND` lets a socket bind there (a host that refuses it skips that row by name).
Each of those two rows has the other process take a port the kernel chooses first and listens on `127.0.0.1` at that port after, so the collision it is about cannot stop its setup.
A port the kernel gives the other address can already be listening on `127.0.0.1`, which no order removes, since the box's processes share one network namespace: the row then takes a fresh port until its waits end, and past that fails naming each port `127.0.0.1` refused (`no port free on both … by the end of the row's waits`), with `listening_holders` not run.
Under a 512 KiB stack (ARG_MAX 128 KiB) and an environment measured to fill it ([`lib/arg-max-force.sh`](#libarg-max-forcesh)), where `find /proc/[0-9]*/cwd` fails with E2BIG, it still names the run's process, and `listening_holders` still names the test process holding a listening socket; the forms they replaced name none.
Where the kernel does not hold an exec to ARG_MAX, as gVisor does not, those two rows are skipped by that name (`argMaxForceHolds`, [`lib/arg-max-force.sh`](#libarg-max-forcesh)).
A `find` or a `grep` that a signal ends after part of its output makes `listening_holders` and `run_processes` exit 2, also in an `EXIT` trap after `exit 0`, a run that has not marked itself has no processes to read, and an empty run directory names none (`marked_processes`, `procs_naming` and `names_dir` exit 2).
A marked process whose name holds a newline and a `) ` is still named and ended.
`stop_marked_processes` ends the marked processes, an escaped one too, and leaves a shell and a `tail -f` under the run's directory running, not stopped;
with a grace it gives each SIGTERM and the grace, then SIGKILLs only a survivor;
it signals no pid whose start time is not the one its walk read, which the row reads from a record of every signal the sweep sends (`kill` shadowed), and a sweep given the pid's own start fills that record;
and it ends a child a marked process started under `env -i`, which carries no mark, with or without a grace, also when the grace's SIGTERM ends the process that started it.
It still ends them from an `EXIT` trap that runs after a command exited 1, over a proc root that also holds an environment `grep` cannot read, as a walk of a machine with another user's processes does.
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
`lib/run-processes.test.ts`, `lib/process-tree.test.ts`, `lib/leftovers.test.ts`, `lib/unread-proc.test.ts`, `lib/claude-backend-guards.test.ts`, the skill-scenario rig's sweep rows and `packages/pi-legion/scripts/skill-scenarios/rig-isolation.test.ts` use `ownGroup`.
The `lib/` files gate those rows on perl with `hostGate` (`@legion/test-fixtures/host-tools`): a host without perl skips them by name outside CI and fails them by name under `GITHUB_ACTIONS`; the skill-scenario rig's rows skip by name where the host has no perl

## lib/row-waits.ts

The waits a test row of this directory makes on what the kernel does: a process to run a program, to exec, to end.
No fake clock drives the kernel, and a loaded host took more than 10 s to deliver a zombie (2026-11-20, 8 busy loops on two CPUs), so each wait ends on its event, never on a count of polls, and its one bound is the row's own.
Bun ends a row at its bound and names no wait, so each wait gives up `rowWaitMarginMs` (20 s) before that bound, naming what it waited for and what it saw instead.
`rowWaits(rowBoundMs)` makes `rowBoundMs` the bound of every row of the calling file (`setDefaultTimeout`), whatever the runner's command line, and marks each row's start (`beforeEach`): its `end()` is that start plus the bound less the margin, and its `secondsLeft()` the whole seconds from now to that end, which each shell a row starts sets [`until_true_deadline`](#librigsh) from, so every wait of the row, the shell's own polls included, shares one end.
`libRowBoundMs` is 200 s, the bound `bun run test:e2e-lib` gives every row: about twice the slowest row of the directory measured with 8 busy loops on its two CPUs (98.5 s).
`untilTrue(what, end, look)` polls `look` every 50 ms until it answers true, looks once more at `end` itself, as `until_true` does, and then fails naming `what` and `look`'s last answer; `untilGone(pid, what, end)` waits so for `pid` to end, a zombie counting as ended, and refuses at once a pid that names no process at all, which would read as gone.
`lib/row-waits.test.ts` holds each of those; `lib/process-tree.test.ts`, `lib/run-processes.test.ts`, `lib/unread-proc.test.ts`, `lib/leftovers.test.ts`, `lib/own-group.test.ts`, `lib/stage4b-role-kill.test.ts`, `lib/held-port.test.ts`, `lib/claude-backend-guards.test.ts` and the skill-scenario rig's sweep rows wait through it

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
[`lib/rig.sh`](#librigsh) and [`lib/live-rig.sh`](#liblive-rigsh) source it, [`lib/leftovers.sh`](#libleftoverssh) sources it when no script has, and `packages/dispatch/e2e/acceptance/replace-blocks.sh` sources it on its own.
It needs nothing of its caller's.
Its walks of every process (`procs_naming`) read `${proc_root:-/proc}` ([`lib/proc-root.ts`](#libproc-rootts)) and hand the entries to `grep` through `xargs` in calls that fit ARG_MAX, and [`lib/rig.sh`](#librigsh)'s `listening_holders` and [`lib/leftovers.sh`](#libleftoverssh)'s `refuse_leftovers` hand them to `find` on stdin (`-files0-from -`), which needs GNU findutils 4.9 or later: on an older `find` (4.8, Ubuntu 22.04's) both always exit 2.
Both read their `find`'s stderr with `proc_walk_complaint ERRFILE PROC`, which prints its first line that is neither an entry of PROC this user may not read nor one whose process ended during the walk, and fails when there is none.
A walk or a read that cannot see the processes it reads says why and fails with 2, never reads as none: a proc root that lists no process, an `xargs` or a `find` a signal ended, an unreadable `/proc/net/tcp`, and a Linux `/proc` with no `self` (an empty tmpfs mounted there, `proc_unreadable`), where `proc_children`, `proc_descendants`, `stop_tree`, `kill_frozen`, `kill_held` and the sweep fail with 2.
Each walk's substitution exits with its reader's own status by name (`|| exit "$?"`): inside an `EXIT` trap a bare `exit` exits with the status from before the trap, so there a bare one gave the run's status for the reader's, and after `exit 1` the sweep stopped no process, while after `exit 0` a reader a signal ended read as a whole walk.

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
  Stage 4b's watchers are stopped with it.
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

- `env_of PID NAME`, `process_args PID ARRAY`

  read PID's environment or command line whole, in the calling shell, with no pipe between the read and the check: `env_of` prints every value of NAME.
  Each reader of an environment turns xtrace off for itself, so a run under `bash -x` writes no value of it into its transcript

- `environ_laid_out PID`

  succeeds once PID's environment holds a variable.
  Linux names the program an exec starts in `/proc/<pid>/exe` before it lays out that program's arguments and environment: the command line reads empty until the environment's bounds are first set, and the environment until its end is, so `env_of` and `names_dir` answer 2 there for a process that will run with a full environment.
  A caller that found PID by the program it runs (`launched`, a wait on `/proc/<pid>/exe`) waits on this before it reads the environment, as the rows of `lib/process-tree.test.ts` do.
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
  [`lib/live-rig.sh`](#liblive-rigsh)'s teardown names each process the run left with it (`live_rig_leftovers`)

- `record_pid_sh`

  the POSIX sh a tmux pane's command runs as `sh -c "$record_pid_sh" record-pid FILE COMMAND…`:
  it writes its own pid and start time to FILE through a rename and execs COMMAND, so FILE names COMMAND's own process.
  Stage 4b starts its `legion controller start` this way, `envoy-session-states.sh` each agent it stalls, and the docs site's broker recorder its agent machine's helper

- `own_session PIDFILE COMMAND…`

  runs COMMAND in a session of its own (`setsid --fork`) and writes its pid and start time to PIDFILE through `record_pid_sh` before it execs COMMAND, so PIDFILE names COMMAND's own process: `setsid --fork` returns at once, and `$!` is the pid of a process that has already gone.
  `clean-session-stop-tmux.sh` starts its control session this way, and `envoy-session-states.sh` each of its agents

- `recorded_pid FILE EXE`

  prints the pid FILE names while that very process runs EXE (its `/proc/<pid>/exe`): it fails before FILE is written, once the process has ended, and for a pid the kernel has since given to another process, of EXE or not, whose start time is not the one FILE holds

- `launched PID EXE…`

  prints the one process below PID that runs one of the EXEs, going below no process that does: below a pane, the agent past its `sh -c`, its `legion worker-shim` and the `mise x` that execs, whatever helper the shim runs beside it (agent-secrets' keygen and renew).
  It refuses none and more than one, naming them, and on none it names each process it passed and the program it runs.
  Stage 4b's controller checkpoint, `claude-backend-tmux.sh` and the clean-session-stop proof find their agents with it

- `child_of PID`

  prints PID's one child, refusing none and more than one

- `child_running PID EXE`

  prints the one child of PID itself that runs EXE, refusing none and more than one:
  a pane's `legion worker-shim` is its process's child that runs the run's legion, and a Claude Code pane's `legion claude-bridge` is that shim's.
  `claude-backend-tmux.sh` reads a pane's backend this way before it looks for the agent, so an Oh My Pi that Claude Code runs as a tool is never taken for the agent.
  It takes Claude Code as the bridge's one child once that child runs the program the run's `claude` ends in (its own path when it is the program itself, else the first `claude` on PATH that is, which a devbox's dotfiles wrapper hands the call to), never while it is the bridge's own fork or the interpreter of any wrapper on the way

- `native_program FILE`

  prints FILE's real path, and refuses a script (`#!`) and a mise shim: a script's process runs its interpreter and a mise shim execs the version mise picks, so no process runs either by the kernel's record.
  `launched`, `child_running` and `omp_program` take their programs through it.
  The clean-session-stop proof refuses an Oh My Pi named in `LEGION_TEST_OMP` that is either a script or a mise shim, since it kills the agent's own process, which it knows by the program the kernel records it runs

- `first_native NAME`

  prints the first `NAME` on PATH that `native_program` takes, each `type -ap` line a whole path, spaces and all, and fails naming each candidate it passed.
  `real_bin_path` ([`lib/rig.sh`](#librigsh)) links a program with it where mise pins none, and `claude-backend-tmux.sh` finds its Claude Code for a wrapper `claude` with it

- `omp_program PIN`

  prints the program a Legion process this shell starts runs for `omp_invocation: mise x PIN -- omp`: `LEGION_OMP_PATH`'s real path when it is set, since it outranks the invocation, and PIN's own `bin/omp` otherwise

`lib/process-tree.test.ts` (`bun test scripts/e2e/lib`) runs each against processes it starts, under an `ERR` trap that prints:
the pid file names the process the command execs into and nothing once it ends; a pid running another program, and one of the same program with another start time, are refused;
`launched` finds a program below `bash` and `sh -c`, and beside a helper child of its parent, which `child_of` refuses as two children, and refuses two matches, none, and a tree where only another program runs;
and the processes of the rows that start a line or a helper are gone when they end;
and `first_native` takes the first program itself on PATH, in a directory whose name holds a space, past a script and a mise shim.
Its process-scan rows put a `ps`, `pgrep` and `pkill` on `PATH` that log each call and run nothing: `signalable` refuses the calling shell and, asked from a child shell that does not lead its group, that group's leader, `stop_tree` leaves a process whose parent is not the one it is given and then ends a parent and its two children, `proc_parent`, `proc_group`, `proc_children` and `proc_describe` print nothing for a pid that runs nothing, and none of them starts any of the three.
Where `strace` is on the host, a traced row holds that they open no other process's `/proc` entry, list no directory but the asked processes' `task` directories, and read no other `/proc` file than `/proc/stat` and bash's own `/proc/self/maps`; against the helpers before them each row fails.
`lib/claude-backend-guards.test.ts` finds a pane's Claude Code under its bridge when its path holds a space and when it runs under another name, which the lookup by `argv[0]` before it did not;
answers nothing while the bridge's child is still the bridge's own fork, the first wrapper of a chain of two (bash) or the second (sh), and then names the program the chain ends in;
and takes a pane's Claude Code for its agent where that Claude Code, under another name, runs an Oh My Pi below itself, an Oh My Pi the lookup before it took for the agent

## lib/nats-image.sh

Sets `nats_image` to the NATS server image every live proof that starts its own server runs: `testnats.HubImage`, the constant `packages/envoy/internal/testnats/nats.go` declares, which is the clustered hub's `nats:2.15.3-alpine` (`.github/ci-images.yaml`).
The listener and the Legion daemon refuse a nats-server below the floor `packages/envoy/natsversion` holds, every 2.10 among them, so a proof on any older image never brings its stack up; reading the Go tests' own constant keeps the two from drifting.
Needs `$root`; ends the script when it cannot read the constant, and says so on stderr under `set -e` too.
The Claude Code backend and verifiers proofs, the operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it.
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
`make_omp_home` and the three scripts that link a home of their own (`clean-session-stop-tmux.sh`, `envoy-session-delivery.sh` and `envoy-session-states.sh`) all link to what it prints, and `lib/omp-home.test.ts` holds its rows.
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
Stage 4b (`legion-e2e4b`) and the Claude Code backend proof (`legion-e2eccs`) run it before they start anything.

```sh
. "$root/scripts/e2e/lib/leftovers.sh"     # sourced, never run
refuse_leftovers legion-e2e4b
```

Everything a run starts carries its driver's pid:
each container is named `<prefix>-<role>-<pid>`, and every process of the run holds its work directory, `/tmp/<prefix>.<pid>.<random>`, in its argv, its working directory (an agent) or its environment (a bridge handed the run's state directories).
The check fails, through the caller's `fail`, naming each container and process whose driver is no longer alive and the command that removes it (`docker rm -f -v <name>`, `kill <pid>`).
It lists containers only where `docker` is on `PATH`: a host with none, such as a Legion issue pod, has no container to leave, and its missing `docker` would otherwise fail inside the listing's process substitution, where a caller's `ERR` trap (`set -E`) prints a `FAIL` line.
A driver counts as alive only while its pid is a live, non-zombie process that started no later than the container or process it would own, since pids are reused.
Only processes in the caller's own pid namespace are read, since a pid means nothing across namespaces (an agent box's run is its own).
What a live run started is left alone, since the Claude Code backend proof takes no lock and two Stage 4b runs on different projects, each under a lock of its own, may run at once.
It reads `${proc_root:-/proc}` (a test points `proc_root` at a proc root of its own, [`lib/proc-root.ts`](#libproc-rootts)), each process's command line and environment in the shell itself and the working directories of the processes neither names a run in through one `find`, so it starts no program for each process.
A proc root that lists no process, and a `find` that failed, that a signal ended or that is too old for `-files0-from`, are reported through `fail`, naming them, with 2, also from an `EXIT` trap after `exit 0`; a working directory of another user's process, or of one that ended during the walk, is no complaint ([`proc_walk_complaint`](#libprocess-treesh)).
`lib/leftovers.test.ts` holds each, and the reading of each of the three places a process names its run

## lib/operator-dispatch.ts

The operator's Dispatch, as a command run from the operator's shell resolves it.
[`forward-count.sh`](#forward-countsh), its one caller, runs it before it reads anything else, with a bearer file in a private directory of its own `mktemp -d`.

```sh
bun scripts/e2e/lib/operator-dispatch.ts <bearer file>     # → {"file","url"}, the bearer in <bearer file>
```

It resolves Dispatch with the checkout's `packages/envoy-client` as every command does, so no script keeps its own copy of the which-file or the same-server rule:
the envoy.json `envoyConfigPath("command")` chooses (`ENVOY_CONFIG_FILE`, which the operator's own session sets, then a named omp profile's `PI_CODING_AGENT_DIR`, and `CLAUDE_CONFIG_DIR` only under `CLAUDE_CODE_CHILD_SESSION=1` (a Claude Code shell), then `${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`), the working directory's `.envoy/envoy.json`, and `dispatchSettings` over the environment as it is at the call (`DISPATCH_URL`, `DISPATCH_TOKEN_FILE`, `DISPATCH_TOKEN`;
a file's `dispatch.token` goes only with the server written beside it, and a `!` token runs).
With Dispatch on it prints one JSON line, `{"file","url"}`, the envoy.json's path and the URL, and writes the bearer to `<bearer file>`, which it creates owner-only (0600) and never over a file already there.
When nothing configures Dispatch or a file turns it off, it prints `{"file","notice"}`, the notice saying why, writes no file and exits 0.
A relative path the rule would use, a file that cannot be read, a URL or token that does not resolve, a credential that is the secrets broker's rather than a bearer, or a bearer file it cannot create makes it print `{"error"}`, naming it and never the token, and exit 1;
without `<bearer file>` it exits 2 with its usage on stderr.
No line it prints carries the bearer, so an agent that runs it puts none in its transcript.
A checkout's `.opencode/envoy.json`, which is not read, is named on stderr with its rename while the working directory has no `.envoy/envoy.json`.
`forward-count.sh` reads the URL from the JSON line, prints the notice or the error as its `UNKNOWN` line, and removes its private directory, bearer file and all, at its exit.
The entry imports the checkout's `packages/envoy-client`, so the checkout's dependencies must be installed (`bun install`).
`lib/operator-dispatch.test.ts` holds it: the which-file and same-server rule, the notice, the broker's refusal, and the bearer file's mode and its refusal to write over a file already there.

## lib/workflow.sh

The vocabulary of a stage proof that drives Dispatch issues through the Go daemon's workflow with real agents:
Dispatch, the daemon's state, each phase's worker, the smoke repository's pull request under the proof human, the handoffs the daemon accepted, the notices, and the negative controls.
Stage 4b and the Claude Code backend proof source it after [`lib/rig.sh`](#librigsh).

```sh
. "$root/scripts/e2e/lib/workflow.sh"     # sourced, never run
```

The caller sets `work` (holding `legion`, `legion.yaml`, `operator-token` (the bearer `claims_list` presents to `legion claims list` and `operator_status` to `legion issue status`), `dispatch-auth-header` and `dispatch-human-header`, the last two written by the caller or by `write_dispatch_header`), `evidence`, `project` (the Dispatch project;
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
the stand-in holds no claim), for a proof step whose author must be a session, such as a decision block an architect would write into its spec.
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
The daemon empties both when a transition starts that role on a new phase (`clearHandoff`, `packages/daemon/internal/workflow/effects.go`).
On an issue with no plan rows, the implementer's `rounds` counts the review rounds that requested changes.
An issue with plan rows counts them on its task (`plan_tasks.rounds`).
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

`operator_status ISSUE STATUS` writes a status from the operator shell, over the operator bearer:
`legion issue status ISSUE STATUS --sequence <last_seq>`, at the `last_seq` it reads from Dispatch right before each attempt.
The command prints a coded refusal's code beside its status (`the daemon answered 409 Conflict (ISSUE_CHANGED): …`), and only `ISSUE_CHANGED` says an event moved `last_seq` between the read and the write, so only an answer holding `409 Conflict (ISSUE_CHANGED):` is read again and written again, up to 5 attempts.
Neither the sentence's words nor a 409 alone sends a retry: `STATUS_APPLY_BACKOFF` is a 409 whose write landed.
Any other answer fails the check at once, naming it, and a fifth `ISSUE_CHANGED` fails it naming the last answer.
Stage 4b's `operator_backlog` is that call with `backlog`.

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

  It is required, with no default and nothing behind it, of every run of the two proofs that drive the review App (Stage 4b and the Claude Code backend proof), this deployment's own included:
  this repository is public (`AGENTS.md`), so a value a live script needs is a required operator input the script refuses to start without, never a name in the script, and no name of the store a deployment keeps that key in belongs here either.
  [`claude-backend-tmux.sh`](#claude-backend-tmuxsh) alone reads its absence as a choice: that of its proxy route, on which no review App runs and the review role acts as the implement App (`write_github_apps --proxy`, below).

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
the key file it writes then lasts the whole run, because the daemon runs the `cat` of it at every load of a configuration whose App credentials it resolves, which is every daemon start and not `legion config check` or `legion state --config` (`internal/config`, `Load` and `LoadForValidation`), and Stage 4b restarts its daemon mid-run, so each start reads that file again.
The operator's own command is run neither then nor by the check, so a command that works once in their shell is enough, and no environment of theirs stands between what `check_github_apps` proves and what the daemon loads.
Under `bridge` the Claude Code sandbox proof writes the key into the App credential directory the daemon's container mounts, since that container can run neither `agent-secrets` nor anything else of the devbox's ([Pod reachability](#pod-reachability));
the command still runs on the devbox, as it does in every other mode, and only the directory differs.

`require_app_inputs ROLE...` reads each role's inputs, taking the default for an id or the implement secret that is unset, and fails naming the input that is set but malformed:
an id that is not a number of at most 12 digits, or a secret name that is not letters, digits and underscores of at most 64 (so it is safe in a shell command and as a variable name, and a pasted token is refused by its length).
A refusal never prints the value.
For the review role it applies the key command's own refusals above, and refuses a run that still exports the retired `LEGION_E2E_REVIEW_APP_SECRET`, naming the key command to set in its place.
With both roles read it also refuses one id for both Apps.
The proxy route's caller reads the implement role alone, since both roles act as that App there, and every other caller's read is unchanged by that route.
`app_token_command NAME` prints the token command for the profile `NAME`, `P=NAME${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" --ttl 12h --reason=legion-live-proof-github-app-token ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"`, whose `${…}` expansions the daemon's `sh` expands:
the daemon sets `LEGION_GITHUB_OWNER` to the owner it needs a token for (empty for every installation), which `--target` narrows the profile to, and `LEGION_GITHUB_READ_ONLY` to `1` for a read-only token, which asks for the read profile `NAME_READ` and holds what that profile names, cut to what the installation holds, and it asks for no narrowing by repository, so a release reaches every repository the owner's installation holds.
The `--ttl 12h` is the deployment example's (`docs/deployment.md`): a deployment may hold a role's github-app secret at human tier, a request of one naming no lifetime gets 15 minutes, and the daemon renews a lease about 40 minutes after it mints one, so without the flag every renewal of such a run would wait for a person again, where with it the approver reads the twelve hours on the card and decides them for one profile and target.
The broker reuses a live grant only for the same profile and target, so a human-tier profile on such a command needs one decision per profile and owner, up to 2N+1 every twelve hours for N owners, and while one waits, the request for another owner is refused `REQUEST_PENDING`, which the daemon retries as it retries exit 75.
It depends on nothing but `NAME`.
`write_github_apps (--token-dir DIR | --key-dir DIR | --proxy OWNER/REPO) ROLE...` writes `$work/github-apps.yaml`, the `github_apps` block a run's `legion.yaml` includes as it is:
each App's `app_id` and exactly one credential field, which is what the daemon admits (`packages/daemon/internal/config/stage3.go`, `readGitHubApp`) — the implement App a `token_command`, `app_token_command`'s, and the review App a `private_key_command` that reads the run's own key file, `cat -- 'DIR/review/key.pem'`, in any POSIX `sh` (busybox's included).
The operator's key command is never that field and the daemon never runs it, so a call that writes the review role names the directory that key file goes in, one of the two ways below, takes the proxy route, which has no key file, or is refused having written nothing;
a call naming both directories is refused the same way, since the two name one key file by two routes, and so is one naming `--proxy` beside either.
`--key-dir DIR` resolves the key here:
this call runs `LEGION_E2E_REVIEW_APP_KEY_COMMAND` once, on the driver, in the caller's own environment, into `DIR/review/key.pem` (0600, in a directory of mode 0700, through `app_token_mint_key`), before a line of the block is written, so a key command that fails leaves no block behind either, and the implement App's `token_command` still runs `agent-secrets`.
`--token-dir DIR` is the directory `mint_app_tokens` already wrote, which holds that key file and the releases:
each command reads a file of it with `cat --` instead, the implement App's `token_command` the release file `DIR/implement/${owner:-_all}${LEGION_GITHUB_READ_ONLY:+.read}.json`, the owner lowercased and refused unless it is letters, digits and `-`, and the review App's `private_key_command` that same `DIR/review/key.pem`.
That second form serves what the refresher minted, which is keyed by owner and the read-only flag, as every release the daemon asks for is, and answers a token over every repository of the owner's installation.
Either `DIR` must be a path the caller's cleanup removes unconditionally, on every exit, since the App's private key is in it:
not the evidence directory, and not a workspace a failing run keeps for debugging — the rule [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)'s own `--key-dir` states for the model key, and the reason is the same.
`--proxy OWNER/REPO` is the proxy route, for a run whose secrets broker serves no review App, as a Legion issue pod's serves none, which [`claude-backend-tmux.sh`](#claude-backend-tmuxsh) takes where no review App key command is given:
every role acts as the implement App, whose inputs alone the last `require_app_inputs` must have read, and with both roles written the block sets `one_app_for_both_roles: true`, the daemon's setting that takes one App for both roles and refuses two ids under it (`stage3.go`, `readGitHubApps`).
Each role's `token_command` is `app_proxy_token_command`'s: for the account `OWNER`, which `LEGION_GITHUB_OWNER` names in any case or leaves empty for every installation, it runs a nested `agent-secrets GITHUB_WRITE --target OWNER/REPO --ttl 1h` run, or `GITHUB_READ` under `LEGION_GITHUB_READ_ONLY`, and prints `{"installations":{"OWNER":{"installation_id":1,"token":<that run's placeholder>,"expires_at":<now + 50 minutes>}}}`, and for any other account `{"installations":{}}`, asking the broker nothing.
The daemon checks no form of a release's token, and in token mode an installation id only counts rate use and finds a stale lease, so the fixed id serves;
the daemon renews a lease once fewer than 20 minutes remain on it, 30 minutes in, while the nested grant still holds.
`jq` prints the release from its own environment, so the placeholder is in no argv, and a run that set none fails naming the profile.
A placeholder works only through the airlock proxy of a run that holds it, its own or one it is nested in, so the caller's daemon runs inside an `agent-secrets GITHUB_WRITE --target OWNER/REPO` run, and `check_github_apps` runs its proof inside one of its own (below).
`OWNER` must be a GitHub login and `REPO` a repository's name, since the command carries both in its shell text, and the call sets `github_apps_proxy` to `OWNER/REPO`.
It refuses, writing nothing, a role the last `require_app_inputs` did not read, and the block it writes names commands, never a token and never a key.

[`claude-backend-tmux.sh`](#claude-backend-tmuxsh), on its key route, writes that key as `$work/app-key/review/key.pem`, mode 0600 in a directory of mode 0700, and its `$work` is a `mktemp -d` under `$TMPDIR`, or under `/tmp` where `TMPDIR` is unset.
[`stage4b-sandbox-tree.sh`](#stage4b-sandbox-treesh) writes that same file under its own `$work` (`/tmp/legion-e2e4b.<pid>.<random>`), and so does [`claude-backend-sandbox.sh`](#claude-backend-sandboxsh) under `aws-private-ip`, its one pod-reachability mode other than `bridge`:
three scripts in all leave the review App's private key on the driver for as long as their run lasts.
Owner-only there is the operator's own uid, so every process of that uid can read the key, `claude-backend-tmux.sh`'s agent panes included:
a pane runs as the operator, and an agent's own bash can `cat` that file.
The other two run their agents in pods, so no agent of theirs reads the driver's filesystem at all.
Each script's `EXIT` trap removes the key directory first and unconditionally, before anything slower in the teardown can hang, and `app_key_left`, which every one of those traps calls at its end, is what holds it to that:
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
a token GitHub does not take is refused by GitHub's 401, an answer naming another id is refused naming both ids, and an App without its role's write permission is refused by it.
Legion's own two Apps each hold `contents` and `checks` at write (GitHub's `GET /apps/<slug>` answered so for `legion-implementer` and `legion-reviewer`), so the configured id is what tells those two apart, and the implement App passes the review role's check where one App runs both roles.
Two roles on one App are refused, as the daemon refuses them at boot, unless the block sets `one_app_for_both_roles: true`.
Where `github_apps_proxy` is set, `lib/app-logins.ts` runs inside an `agent-secrets GITHUB_WRITE --target <that repository> --ttl 1h` run, since the placeholder each `token_command` prints works only through such a run's proxy, which Bun's `fetch` reaches by the run's `HTTPS_PROXY` and trust variables.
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
the defaults, an unset input taking its default, an empty one refused rather than read as a choice of the default, a malformed one refused by name with its value unprinted, the review App's key command required and an unset, empty or blank one refused by name, a run that still exports the retired review secret input refused by name, a key command that is the key itself refused with no part of the key printed and the same PEM behind a leading newline or space refused the same way, one that is the key as a single base64 word and one that is the key as `base64` wraps it at 76 columns each refused with no line of it printed, a command that reads the key between its PEM markers and one carrying a long base64 word each taken as the command it is, `app_token_command`'s text, the read profile it asks for and the `--target` it passes only when the daemon sets each variable, `write_github_apps` refusing an unread role and writing the daemon's block (the implement App's `token_command`, the review App's `private_key_command`), `app_key_unsets` leaving no App secret in a child's environment, an answer naming another App id refused naming both ids, a secret the broker does not serve failing the check by its role and its input, the same refusal below the first line of the command's stderr failing it the same way, no token and no key in any message, and a match accepted (`lib/app-logins.test.ts` holds the rows over the helper beneath them: a role's missing write permission refused, a failed token command named by its field, exit code and stderr, that command run without the NATS seeds and with owner, repositories and read-only empty, an App proved from its key, its two JWT routes asked before the viewer, refused there too for another id or a missing permission, and its key command named by its field, exit code and stderr when it fails or prints nothing, and two roles on one App taken where the block sets `one_app_for_both_roles: true` and refused where it sets it false or not at all; `lib/claude-backend-choices.test.ts` holds the proxy route's rows: its block, its token commands' releases, and its proof run inside a stand-in airlock run);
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
its one caller, the sandbox proof, runs `tail` in the pod's `roles` container (`roles_exec`).
Every predicate here reads the transcript through it alone.
The caller also sets `issue`, `repo` (the smoke repository), `transcript` (the implementer's transcript, which a failure of `legion_handoff_in` names) and `stall_offset` (the transcript's size when it told the implementer to stall), and defines `note` and `fail`;
`wait_for_phase`, `role_handoff`, `assert_round_handoff`, `assert_handoff_record` and `smoke_commit_files` are `lib/workflow.sh`'s.
The file sets `stall_reminder_needle`, a sentence of `owedReminder` in `packages/pi-shared/src/phase-stall.ts`, the only reminder text ("This reminder repeats at the end of every turn"), which the caller's notes name.

| function | does |
| :--- | :--- |
| `claude_entries OFFSET` | prints one line per entry past OFFSET: `assistant`, or `user <its text>` with its content's text and every run of whitespace squeezed to one space |
| `stop_hook_reminded OFFSET` | one user entry past OFFSET holds both `Stop hook feedback` and `stall_reminder_needle` |
| `reminded_turn_continued OFFSET` | an `assistant` entry follows that reminded entry |
| `reminded_or_completed OFFSET` | `stop_hook_reminded OFFSET`, or `handoff_recorded` |
| `report_stall_entries` | a `timeout_hook`: notes the first 200 characters of each entry since `stall_offset` |
| `legion_handoff_in` | the whole transcript holds a `tool_use` of a tool named `…__legion` whose input names `handoff_complete`, and a `tool_result` for it that is not an error |
| `resumed_reply_names OFFSET MARKER` | an assistant text block past OFFSET holds MARKER, as a fixed string |
| `implementer_handoff` | prints the commit of `issue`'s implementer's handoff, with the issue in `implementing` or `testing` (`role_handoff`): the completion of implementing moves the issue to `testing` in the same step |
| `handoff_recorded` | `implementer_handoff` prints a commit |
| `assert_implementer_handoff SECONDS` | the checkpoint after the instruction to open a pull request and complete implementing: waits SECONDS for `testing` with `wait_for_phase`'s own bound, sets `commit` to the implementer's handoff read in `testing`, and holds `assert_round_handoff` and `assert_handoff_record` for round 0, no path under `.legion/` in the commit, exactly one pull request open on `legion/<issue>` (the daemon refuses a completion of implementing with none, `HANDOFF_NO_PULL_REQUEST`) and `legion_handoff_in` |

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
`burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh` and `issue-pod-start-kind.sh` source it.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_sandbox_teardown` from its `EXIT` trap, with the status [`lib/run-verdict.sh`](#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`LEGION_E2E_KIND` names the kind binary when it is not on `PATH`.

Each item below names a function, then what it does.

- `kind_sandbox_install_kind WORK`

  downloads kind v0.33.0 into `WORK`, checks it against its sha256 and makes it the kind the lib runs (`kind_bin`), with that release's default node image, `kindest/node:v1.37.0`, as `.github/ci-images.yaml` copies it by digest (`kind_node_image`), which `kind_sandbox_create` then names;
  `shared-clone-kind.sh` and `issue-pod-start-kind.sh` call it, and the other kind proofs use the kind on `PATH` and its default node image

- `kind_sandbox_create NAME WORK [VOLUMES]`

  creates the cluster `NAME`, its kubeconfig a file of `WORK` (`kind_kubeconfig`) and its context `kind-NAME` (`kind_context`);
  creates the `legion` namespace and checks kind's `standard` storage class.
  `VOLUMES`, where given, is a host directory that holds the node's local-path volumes, the ones that class makes: a kind `extraMounts` entry puts it at `/var/local-path-provisioner`, where kind's provisioner writes each volume, so a proof whose volumes outgrow the disk of docker's own storage puts them on a disk with room (`issue-pod-start-kind.sh`).
  `kind delete cluster` leaves the volumes' files there, for the caller to remove; without `VOLUMES` the cluster is made with no configuration file, and its volumes are on the node's own disk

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

- `kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND…`

  runs `COMMAND`, a static binary of `WORK`, in a busybox container named `<the cluster>-NAME` on the kind network beside the node, with `--cpus 2 --memory 2g`, `WORK` mounted at its own path, the caller's user and each `docker run` `OPTION`:
  the pods reach the kind network's containers, while a host firewall can drop what they send the host at the network's gateway.
  The container is busybox as `.github/ci-images.yaml` copies it by digest (`kind_busybox`), and the caller's `EXIT` trap removes it by its name;
  `shared-clone-kind.sh` and `issue-pod-start-kind.sh` run their launch drivers in it

- `kind_sandbox_worker_image COMMIT`

  prints the worker image of `COMMIT` by digest: the digest the registry gives `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of COMMIT>`, which `worker-image.yaml` publishes, read with an anonymous pull token that reaches `curl` on its standard input, never on an argv.
  It fails where ghcr.io gives no token, and returns 1, printing nothing, where the registry has no such tag, so the caller fails naming the tag and what publishes it:
  `shared-clone-kind.sh` asks it for `HEAD` where `LEGION_E2E_IMAGE` is unset, and `issue-pod-start-kind.sh` for each arm's commit

- `kind_sandbox_teardown STATUS EVIDENCE`

  when `STATUS` is not 0, writes the cluster's pods, the `legion` namespace's Sandboxes, volume claims, events and container logs to `EVIDENCE/cluster-at-failure.txt`; then deletes the cluster.
  It does nothing before `kind_sandbox_create` named a cluster, or once kind lists the cluster as gone;
  a listing that fails says neither, and the cluster is deleted all the same.
  kind's whole cluster list is read before the name is matched, for the reason the gvisor check's log is: kind writes a line per cluster, and a lookup that killed kind before its last line would leave the cluster running as one already gone

## lib/live-daemon-proof.sh

The helpers [`lib/live-rig.sh`](#liblive-rigsh)'s run takes, sourced by it and never run.
It holds the check helpers `begin`, `note`, `pass`, `refuse` and `fail` over the run's state, the nats-server pin `nats_version`, `build_daemon_driver`, `require_test_pg_dsn` and `require_nats_server`, and it sources [`lib/transcript.sh`](#libtranscriptsh), [`lib/run-verdict.sh`](#librun-verdictsh), [`lib/loopback-dsn.sh`](#libloopback-dsnsh) and [`lib/go-tests-passed.sh`](#libgo-tests-passedsh).

```sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"     # sourced, never run
```

`build_daemon_driver OUT` builds a proof's driver, the daemon package's `-tags e2e` test binary, from `root`'s `packages/daemon` into `OUT` (`go test -c -tags e2e ./internal/daemon`).

`require_test_pg_dsn` and `require_nats_server` are the store's and the nats-server's parts of a run's `prerequisites`.
Each caller hands `require_test_pg_dsn` its own list of the tools that must be on PATH, `python3` among them, since the loopback guard runs it.
`require_test_pg_dsn TOOL...` refuses, through `refuse` (exit 2), a `LEGION_TEST_PG_DSN` that is unset, fails, through `fail` (exit 1), for each `TOOL` that is not on PATH, and then, once it has unset `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, refuses one whose host is not loopback (`require_loopback_env`).
`require_nats_server` sets the caller's `nats_bin` to `LEGION_E2E_NATS_BIN`, or, when that names none, to `nats_version` installed with `go install` into the run's own GOBIN, `$work/bin`, by the toolchain's own `go` under its own `GOROOT`, since mise's go shim replaces a caller's `GOBIN` and an activated shell exports mise's Go's `GOROOT`.
It fails, through `fail` (exit 1), when it can install none or `nats_bin` names no executable, and notes the server's `--version`.

## lib/live-rig.sh

The run a live proof on the daemon's rig ([`RIG.md`](../../packages/daemon/internal/daemon/RIG.md)) makes around its driver: the whole daemon and its driver, with the Envoy listener release production pins, built from its own commit, the NATS grants production renders, and the panes' model the proof asks for.
[`live-rig-smoke.sh`](#live-rig-smokesh) makes it.
It sources `lib/live-daemon-proof.sh`, for `begin`, `note`, `pass`, `refuse`, `fail`, `build_daemon_driver`, the two parts of its `prerequisites` (`require_test_pg_dsn` and `require_nats_server`), and `transcript_to`, `run_verdict`, `run_end` and `go_tests_passed`, which that file sources ([`lib/transcript.sh`](#libtranscriptsh), [`lib/run-verdict.sh`](#librun-verdictsh) and [`lib/go-tests-passed.sh`](#libgo-tests-passedsh)), and [`lib/process-tree.sh`](#libprocess-treesh), for `marked_processes`, `stop_marked_processes` and `proc_describe`.

```sh
. "$root/scripts/e2e/lib/live-rig.sh"     # sourced, never run
live_rig_proof LABEL SLUG PATTERN EVIDENCE [EXPECT [MODEL]]    # the script's last command
```

The caller sets `set -euo pipefail` and `root`, the checkout, and calls `live_rig_proof` as its last command ([`lib/run-verdict.sh`](#librun-verdictsh) says why).

| argument | is |
| :--- | :--- |
| `LABEL` | the run's name in its last line: `live rig smoke` |
| `SLUG` | the name of the run's own files under `TMPDIR` (or `/tmp` when it is unset): the work directory `legion-e2e-SLUG.<pid>.*`, which holds the run's own git repository, the two pinned trees, the listener binary, the driver and the driver's own `TMPDIR`, and is removed on any exit, and the evidence directory `legion-e2e-SLUG-evidence.*` when `EVIDENCE` is empty |
| `PATTERN` | the driver's `-test.run`; the top-level test it names is the one `proof` reads |
| `EVIDENCE` | the evidence directory the script's own variable names (`LIVE_RIG_SMOKE_EVIDENCE_DIR`), or empty for a fresh one; kept and printed, it holds `transcript.log`, the driver's `proof.log`, `model.txt`, `listener.txt` (both pins, the image, where each commit was fetched from and the binary's build information), `listener-build.log` (every fetch and build of `pinned-listener`), `grants.json`, and what the driver writes beside `daemon.log`: the daemon's log, the nats-server's `nats.log` and each pane's log under `panes/` |
| `EXPECT` | `pass`, the default, holds that the driver exited 0 and printed the test's own `--- PASS` line; `fail` only that it ran the test |
| `MODEL` | the model the proof's panes take their turns from, `standin`, `gateway` or `either`, the default (`live_rig_model`) |

Each of its five checks prints `== <check>`, what it observed and `ok <check> (<s>s)`, and the first that fails prints `FAIL <check>: <why>` and ends the run, with exit 2 for an input of the caller's and exit 1 otherwise.
`proof` is the one exception: its failure is printed, `teardown` still runs, and the run then exits 1, so a driver that failed is read for the processes it left too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `go`, `git`, `bun`, `awk` and `python3` on PATH; `LEGION_TEST_PG_DSN` set and on a loopback host (`require_test_pg_dsn`, exit 2 otherwise), with `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` unset first; the checkout's `node_modules`, which the driver packs the panes' two plugins through; an executable `LEGION_OMP_PATH` (exit 2 otherwise); `EXPECT` `pass` or `fail` (exit 2 otherwise); the model (`live_rig_model`), which it exports as `LEGION_E2E_RIG_MODEL` and writes to `model.txt`, with a gateway run's key file readable; and the nats-server `LEGION_E2E_NATS_BIN` names, or `nats_version` installed with `go install` into a GOBIN of the run's own (`require_nats_server`); it notes `go version`, `$LEGION_OMP_PATH --version` and `nats-server --version` |
| `pinned-listener` | the five pins of `packages/daemon/internal/testenvoy/pinned.go` (`live_rig_pin`), each revision a full commit; each pinned commit fetched into a git repository of the run's own (`live_rig_fetch`) and checked out detached in a directory of its own; in the listener's tree, `bun install --frozen-lockfile --ignore-scripts --filter './' --filter './packages/contracts'` at its root and `bun run gen:go` in its `packages/contracts`, the image's order, which must leave its tracked files as they were, then `CGO_ENABLED=0 go build` of `./cmd/listener` in `packages/envoy`, stamped with its commit (`testenvoy.PinnedBuild`), each go command of a pinned tree with `GOWORK` unset; `listener.txt`; the binary's build information held to `vcs.revision=<PinnedRevision>` and `vcs.modified=false`, as `testenvoy.CheckPinned` holds the driver's listener, since Go reads `vcs.modified` from the tree's whole status, its untracked files among them; and `lib/live-rig-grants.go` copied into the grants tree's `packages/envoy/infra` and run there for the machine `legion-rig`, into `grants.json` with its `revision` added |
| `driver` | the daemon package's `-tags e2e` test binary (`build_daemon_driver`) |
| `proof` | the driver, with `-test.run PATTERN`, `-test.timeout` `LIVE_RIG_TEST_TIMEOUT` (`90m` when it is unset), and an environment that holds none of the caller's own Envoy, Dispatch, NATS or Oh My Pi session variables, since the run may be inside an agent's session; it fails when the pattern matched no test or the test skipped, and with `EXPECT` `pass` when the driver exited non-zero or printed no `--- PASS` line for the test (`go_tests_passed`) |
| `teardown` | after the driver exits, whatever its status: no process of the run is left (`live_rig_leftovers`); it waits up to 10 s for one the driver's cleanup has just signalled, and one still there then fails the check, each named, and is ended (`stop_marked_processes`), that sweep run with SIGHUP ignored (`live_rig_cleanup`'s comment in [`lib/live-rig.sh`](lib/live-rig.sh) says why) |

Once its transcript runs, the run exports `LEGION_E2E_RUN`, its work directory, so every program it execs after carries the run's mark ([`lib/process-tree.sh`](#libprocess-treesh)'s `run_marks`): the driver and, through it, the listener, the nats-server and every pane.
The EXIT trap (`live_rig_cleanup`) ends every process of the run still alive (`stop_marked_processes`), removes the work directory, and prints the last line through [`lib/run-verdict.sh`](#librun-verdictsh): `LABEL e2e: PASS in <n>s (evidence: <dir>)` only for a run that reached `run_end`, and `LABEL e2e: FAIL at <check> after <n>s (evidence: <dir>)` for every other.
That sweep runs with SIGHUP ignored, for the reason `live_rig_cleanup`'s comment in [`lib/live-rig.sh`](lib/live-rig.sh) gives.

- `live_rig_model MODEL`

  prints the model a run of a proof that asks for MODEL takes, `standin` or `gateway`.
  `either` is the gateway when `LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND` is set, and the stand-in when neither is.
  It refuses with exit 2, the reason on stderr, a gateway run that names no base URL (`LEGION_E2E_MODEL_BASE_URL`, else `ANTHROPIC_BASE_URL`) or no key, a stand-in run that names a key, which nothing would read, and any MODEL but the three.
  `prerequisites` unsets both key variables for a stand-in run.

- `live_rig_fetch_source ROOT SHA`

  prints where the run fetches the commit SHA from: `checkout` when the git of ROOT, the checkout, holds it, else the public repository, `https://github.com/cybermonklabs/legion.git` (`live_rig_repository`).
  A hosted checkout is one commit deep, so there it is the public repository.

- `live_rig_fetch REPO ROOT SHA DIR`

  fetches SHA, one commit deep, into REPO, a git repository of the run's own, from where `live_rig_fetch_source` says, checks it out detached at DIR, a worktree of REPO, and prints that source.
  A fetch from the checkout names its git directory by path, so it only reads it, and asks protocol v2, whose upload-pack hands over a commit that no ref names.
  No credential helper runs and no prompt is shown, and REPO runs no background gc or maintenance, so no process of the run outlives the fetch.

- `live_rig_leftovers DIR`

  prints one `proc_describe` line for each process of the run under DIR still alive (`marked_processes`), nothing when none is, and fails with 2, saying why on stderr, when the machine's processes could not be read, which is never the same as none.

- `live_rig_pin NAME`

  prints the value `pinned.go` gives the constant NAME, read from its line of a const block.

`live_rig_render_grants`, `yes` as this file sets it, is `no` for a caller that sets it after sourcing this file and before `live_rig_proof`, as `live-rig-smoke.sh --leave-out grants` does: `pinned-listener` then writes no `grants.json` and still names its path to the driver, which refuses it.
Either way, `pinned-listener` first removes any `grants.json` an earlier run left in the evidence directory, and fails with `rm`'s reason where it cannot, so the driver reads this run's own or none.

[`lib/live-rig.test.ts`](lib/live-rig.test.ts) (`bun test scripts/e2e/lib`) takes `live_rig_model`, `live_rig_fetch_source`, `live_rig_fetch`, `live_rig_leftovers` and `live_rig_cleanup` out of the library by name and runs each under the entry scripts' `set -euo pipefail`, in an environment of `PATH` and the row's own variables alone:
`live_rig_model` takes the stand-in for `either` with no key, the gateway for `either` with a key file or a key command, and `ANTHROPIC_BASE_URL` where no base URL is named, and refuses with exit 2 the gateway with no base URL or no key, the stand-in with a key, and a model it does not know;
the fetch's source is the checkout for a commit its git holds and the public repository for one it does not, and a fetch from a scratch checkout checks the commit out detached, one commit deep, in the run's own repository, and leaves the checkout's refs, objects and every file under its `.git` as they were;
`live_rig_leftovers` names a process started with the run's mark and none once it has ended;
and `live_rig_cleanup`, the EXIT trap, run with [`lib/process-tree.sh`](#libprocess-treesh) and [`lib/run-verdict.sh`](#librun-verdictsh) sourced, in a shell that leads a session of its own (`setsid --wait`), as an agent's bash tool starts an entry script, ends two processes that carry the run's mark, one in the shell's own process group and one in a session of its own, and prints the run's `FAIL at proof` last line, though the row's own `kill` sends the shell's group SIGHUP and then SIGCONT after the sweep stops the first, as an issue pod's kernel does and Linux does not.
No row reaches the network.

## lib/secret-leaks.ts

Stage 4b's check that no pod carried a value of its Sandbox's Secret in a container's command, args or environment.
The pod's provisioning Secret, `<sandbox>-boot`, and each role's Secret, `<sandbox>-<role>-boot`, can change between generations, and the pod watch records no Secret value, so a check made from a later read would judge the wrong values or none.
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
