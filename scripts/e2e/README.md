# Live proofs

Each script here runs real binaries built from the checkout against real dependencies on this box and fails loudly on the first step that does not hold.
Some are a stage's gate for the Go coordinator
— unit tests do not gate a stage, these do; others prove one capability end to end against the world it will run in.
A later stage's script lands beside these;
`lib/` holds what the stage scripts share:
standalone helpers they run, and the files they source, which `shellcheck` follows from this directory through `scripts/e2e/.shellcheckrc`:

- [`lib/rig.sh`](#librigsh)

- [`lib/process-tree.sh`](#libprocess-treesh)

- [`lib/kind-sandbox.sh`](#libkind-sandboxsh)

- [`lib/role-namespaces.sh`](#librole-namespacessh)

- [`lib/omp-home.sh`](#libomp-homesh)

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
A new script's section, and its item in the index list below, go next to the script it is most like, never after the last script or before the first `lib/` section unless that is where it belongs.
`bun scripts/semantic-line-breaks.ts scripts/e2e/README.md` checks the layout, and `--write` fixes it.

Every `docker run` in these scripts sets a CPU and a memory limit inline, and its container is removed when the run ends (an `EXIT` trap's `docker rm -f -v`, or `--rm`):
the proofs run on a shared devbox, where an unbounded container takes cores and memory from every other run there.
Every scratch Postgres keeps its data directory on `tmpfs`, so no run leaves a volume behind, and tmpfs is charged to the container's memory.
Every scratch Postgres gets `--cpus 2 --memory 2g`.
NATS gets `--cpus 1` (0.5 in `lib/nats-stream.test.ts`) `--memory
512m`, enough for one run's JetStream streams.
The one exception is kind's node container, which `kind create cluster` starts ([`lib/kind-sandbox.sh`](#libkind-sandboxsh)):
it has no limit, because the kubelet inside it reads the host's capacity, not a cgroup cap.

Every `legion.yaml` a proof writes for a Go daemon sets `worker_wakes_per_minute: 0`, which turns the daemon's wake pacing off (INFRA-976).
A proof starts roles and waits on bounded times, and at the default of 8 wakes a minute every wake after the first would spend those waits queueing for its turn.

Every stage proof marks each process it starts with `LEGION_E2E_RUN=$work` once its transcript runs, and its teardown and its checks that no process remains take only the processes that carry the mark ([`lib/process-tree.sh`](#libprocess-treesh)'s `marked_processes`):
a person's shell or `tail -f` working under the run's directory is never signalled or waited on.
A host that runs them needs GNU findutils 4.9 or later (`find -files0-from`, which Ubuntu 24.04 ships and 22.04's 4.8 does not): with an older `find` the port-holder read (`listening_holders`) exits 2 at every call.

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

- `verifiers-staging-token.sh`

  `dispatch` and the Envoy listener authenticate a projected service-account token the staging EKS cluster actually minted
  — the right audience is accepted, the other binary's audience and a missing bearer are refused, each shared token still works, half an OIDC pair refuses either boot, Dispatch starts and serves against an issuer that does not answer (`/healthz` `service_tokens` false, a JWT-shaped bearer `503 OIDC_ISSUER_UNAVAILABLE` until it discovers it in the background), the listener does the same (`/healthz` `oidc` false, `envoy_listener_oidc_issuer_discovered{issuer="cluster"} 0`, a JWT-shaped bearer 503 with `Retry-After: 1`, the shared token served), and a refused token leaves its failure class in the log and nowhere else

- `issue-pod-start-kind.sh`

  on two throwaway kind clusters with Agent Sandbox v1.0.3 and gVisor, made one after the other on one amd64 host at a pushed branch's head, the second of two issue pods of `rust-lang/crates.io-index` that Legion's own loader, `sandboxOptions` and Sandbox runtime build runs its `workspace-init` in at most half the time at the head that it takes at the base, the head's merge base with `main`, each arm on its own commit's worker image;
  at the head that pod's log gives each step's duration, and the durations add up to the run within 10 s, and in both arms its workspace holds the whole tree of a tip of the default branch with no change.
  A tool: a person or an agent runs it by hand, and no CI job does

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
a keeper that never held a port, a wrong password the daemon does not refuse, a refusal that does not name its host or that prints the password, a proxy that exits or holds no port, a first tmux that is a script or mise itself while `mise which tmux` names no tmux (`real_bin_path` refuses), a daemon that exits before it answers `/healthz` (the run stops at once and names the daemon's exit status; a daemon behind the proxy that exits at the first reset, as one that opens its store once does, stops it there), a `/healthz` that never answers (each poll times out after 2 s:
the kept port queues a request no daemon accepts), a `/readyz` that answers anything but 200 at either boot, behind the proxy or from the second daemon of the project (the failure names the status it got and the body with it, which says whether the daemon called itself starting or stopping), a daemon behind the proxy whose log does not hold exactly its two waits to open the store, attempt `1/10` with `retryIn` `1s` and `2/10` with `2s`, a socket held by any process but the daemon and its keeper, a state document that is not boot 1 with cap 4 and no issues, a `P0:` line that does not report 3 in force and in `legion.yaml` with none set while the daemon runs, a `legion project set-p0-bound --bound 0` that does not exit 1 with the daemon's `400 Bad Request (INVALID_P0_BOUND)` named on stderr, a registry without exactly one entry for this run, a `firstBootAt` that moved across the restart,
a second daemon of the project whose log holds no wait of the boot probe `project lock` naming the first daemon's pid within 30 s, that exits or answers `/healthz` while the first serves, or whose log holds no line that it took the project's hold within 30 s of the first daemon's stop, a state document of the second daemon that is not the project's third boot, a daemon that ignored a stop (SIGKILLed on the way out) or exited non-zero on one.
`stop_daemon` reads and judges the exit status, because `daemon.Run` returns 0 on a cancelled context — a non-zero status there is a defect, not a stop.

Two notes on what the script had to learn about its own surface:

- Postgres readiness is probed **over TCP** (`pg_isready -h 127.0.0.1`).
  The container entrypoint's bootstrap phase answers on the unix socket while nothing listens on 5432 yet, and a daemon that connects in that window is reset by the peer.

- The "never the password" assertion is written `grep -q … && exit 1`, not `! grep -q …`:
  `set -e` ignores a negated pipeline (shellcheck SC2251), so the negated form could never fail the run.

### In CI

On every pull request whose diff selects them, the `typecheck` job of `.github/workflows/ci.yaml` runs `go vet -tags e2e ./...` (which also compiles the e2e-tagged live tests of `internal/daemon`) in `packages/daemon`, and its `daemon-go` job installs `tmux` — the tmux runtime's tests drive a real tmux server and skip without one, and the daemon refuses to start without it
— and the pinned `jj` (through mise, as the pi-legion job does)
— the workspace tests drive a real jj, and the daemon resolves jj at boot and refuses to start without it
— then runs `go test ./...` against its Postgres service (`LEGION_TEST_PG_DSN`, and `BROKER_TEST_DATABASE_URL` for the real broker that `internal/cipher`'s contract tests drive, which fail there rather than skip without it), then this script with `LEGION_E2E_PG_DSN` pointing at the same service, so the script runs no docker of its own there.
`daemon-go` is the Go daemon's own job: that suite left the `test` job in dispatch://INFRA-1413, where one filter had to cover both it and the shell-script harnesses.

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

## issue-pod-start-kind.sh

```sh
bash scripts/e2e/issue-pod-start-kind.sh     # → "issue pod start kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/issue-pod-start-small-kind.sh     # → "issue pod start small kind e2e: PASS in <n>s", exit 0
```

Where an issue pod of a large repository spends its start, and whether the head halves it.
Both scripts are tools, as their first lines say: each arm runs the worker image of its own commit, which exists for a pushed branch's head, so no CI job runs either, and a person or an agent runs them on a host at such a head.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`, from a checkout whose `HEAD` is pushed to `cybermonklabs/legion`;
it fetches the rig's pins once with [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s `kind_sandbox_fetch`: kind v0.33.0 by sha256, its node image as `.github/ci-images.yaml` copies it by digest, and gVisor's release by sha512.

The run has two arms, `base` and then `head`, on the one host, so the ratio compares one machine with itself.
Each arm is a cluster of [`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s of its own, `legion-issue-pod-start-<pid>-<arm>`, made and deleted in turn, and deleted on any exit.
`head` is the checkout's commit, and `base` its merge base with `main`, which GitHub's anonymous compare answer names (`https://api.github.com/repos/cybermonklabs/legion/compare/main...<head>`, `.merge_base_commit.sha`), the run's one call to `api.github.com`:
a 403 or a 429 there, the anonymous rate limit, ends the run void, exit 2, naming the answer.
Each arm's pods run `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of its commit>` by digest, and the run fails naming the tag when the registry has none:
`worker-image.yaml` publishes the head's for a pull request's head, and `release.yaml` builds a `main` commit's only for a push whose paths call it, so a base without one needs `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <a branch at the base>`.
The run saves each arm's image from ghcr.io into an OCI layout archive (`kind_sandbox_save_worker_image`) and imports it onto the arm's node under that very reference (`kind_sandbox_import_image`), so no pod pulls it, and every image the node pulls is one of the rig's pinned copies, which the teardown checks.
Both arms run this checkout's script and driver, which build the same pod for both images, since the pod template, the init container's flags and its environment are the same at both commits.
The driver's `legion.yaml` gives the issue pod a CPU limit of 4 and a memory limit of 12Gi, requesting 500m and 2Gi, and the repository cache 2 CPUs and 4Gi, requesting 500m and 1Gi, the same in both arms (`issuePodStartLiveResources`, `internal/daemon/issue_pod_start_kind_test.go`):
the requests only place the pods on the runner's one node, and the memory limit leaves room for the tree the checkout writes, which gVisor counts as the pod's memory.

The node's local-path volumes, the cache's clone and each issue pod's clone and checkout, go to a host directory with at least 30 GB free, through `kind_sandbox_create`'s `VOLUMES`:
`/mnt/legion-e2e`, made with `sudo`, on a GitHub-hosted runner (`RUNNER_ENVIRONMENT=github-hosted`), and a directory of the run's work directory elsewhere.
Before each arm the run reads that directory's free space, and it ends void, exit 2, naming the bytes it needs and has, below 30 GB.
After each arm's cluster is deleted, the run removes the arm's own subdirectory, which `kind delete cluster` leaves, by its exact path and with a busybox container, since the node and the pods wrote it as their own users.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host, the tools, the rig's pins (`kind_sandbox_fetch`), and the volumes' host directory|
|`arms`|the head is `git rev-parse HEAD`, the base is GitHub's merge base of `main` and the head, and the registry has a worker image of each|
|`binaries`|a static test binary of `internal/daemon`, built with no tag, whose `BenchmarkTwoIssuePodsStartLive` (`internal/daemon/issue_pod_start_live_test.go`) both arms run once, with `-test.run '^$' -test.bench '^BenchmarkTwoIssuePodsStartLive$' -test.benchtime 1x`|
|`<arm>-disk`|the volumes' host directory has 30 GB free|
|`<arm>-cluster`, `<arm>-agent-sandbox`, `<arm>-gvisor`|the lib's: the kind cluster on the pinned node image, with the arm's volumes on the host directory, the `legion` namespace and the `standard` storage class; Agent Sandbox's vendored CRD and v1.0.3 manifest, its controller rolled out; gVisor's fetched release as the node's `runsc` handler with a `gvisor` RuntimeClass, and a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor`|
|`<arm>-images`|the arm's worker image, saved from ghcr.io by its digest and imported onto the node under that reference, and the kubeconfig the driver's container on the kind network reads|
|`<arm>-launch`|the driver writes the `legion.yaml` and launches the first issue root through the runtime's `Spawn` under `runtimeClassName: gvisor`; once the repository cache that launch made is Ready, it reads the volume the first pod's claim is bound to and ends the first pod through the runtime's `ReleaseIssue`; the script reads GitHub's tip of the default branch with `git ls-remote` (T0), the driver launches the second root, and the script reads the tip again once the driver returns (T1); each launch and the cache have 30 minutes; a container the kernel killed for memory (`OOMKilled`) fails the run, naming it, and so does a second pod whose `workspace-init` the kubelet restarted|
|`<arm>-provision`|the second pod has one `workspace-init=0` init-container status|
|`<arm>-times`|the run of the second pod's `workspace-init`, its `finishedAt` less its `startedAt`, and the time from the pod's creation to its `roles` container's start, which the driver reads from the pod as the API server holds it, in whole seconds|
|`<arm>-log`|`kubectl logs <pod> -c workspace-init` ends with its workspace line; at the head every step line has a duration, and the durations add up to the run within 10 s; at the base, the summary line's two durations, the transfer's and the history check's|
|`<arm>-workspace`|in the workspace, as the launched architect: `jj sparse list --ignore-working-copy` prints `.`, `jj diff --summary`, the one jj command that snapshots the working copy, prints nothing, `jj diff --stat --ignore-working-copy` prints only `0 files changed, 0 insertions(+), 0 deletions(-)`, `git status --porcelain --untracked-files=no` prints nothing, and `git ls-files \| wc -l`, `git ls-tree -r --name-only HEAD \| wc -l` and the count of files and links `find` lists outside `.git` and `.jj` are equal|
|`<arm>-start-commit`|`@-` is the clone's `origin/<default branch>`, and it is T1, or T0 is an ancestor of it and it an ancestor of T1, by `git merge-base --is-ancestor` in a scratch repository of the run's that fetched T1 with `git fetch --filter=tree:0`|
|`<arm>-refs`|outside `refs/jj/`, the second pod's clone holds its issue's bookmark `refs/heads/legion/START-2`, the default branch, `refs/remotes/origin/HEAD` and `refs/remotes/origin/<default branch>` alone|
|`<arm>-volumes`|the two pods' claims are bound to two different volumes|
|`<arm>-teardown`|each image the arm's node pulled is one of the rig's pinned copies in `ghcr.io/cybermonklabs/legion/ci` (`kind_node_pulls`), the arm's cluster is deleted and its volumes' subdirectory removed|
|`verdict`|prints, for each arm, `ARM <base\|head> commit=<sha> image=<image by digest> run=<s>s create-to-roles=<s>s` and the second pod's `workspace-init` log, then the ratio of the two runs; the head's run is at most half of the base's|

What the proof stands in for lies outside the start:
the agent is a sleep stub, the store answers for an issue's first launch, the repository is public, and the roles' gh files hold a placeholder token.
The loader, the runtime, Agent Sandbox's pod, the repository cache, the init containers, git, jj and gVisor are the real ones.
The driver carries no build tag, so every `go vet` and `go test` of the package compiles it, and a `go test` with no `-bench` never runs it.
`issue_pod_start_kind_test.go`, untagged, builds the proof's `legion.yaml` through the loader and its runtime through `sandboxOptions` and `sandbox.New` on every `go test`, and holds both pods' reservations, the providers Secret and the runtime's leak check reader;
what the cluster holds only the live run sees.
`ISSUE_POD_START_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each arm, the `legion.yaml`, the driver's result, the second pod's manifest, its `workspace-init` log and the node's containerd journal, and on a failure what the cluster held.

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
Ten call sites read a DSN with it before they start anything, each of which creates, resets or drops something on the server its caller's DSN names.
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
The ninth is `dispatch-broker.sh`, a tool, which reads `LEGION_TEST_PG_DSN` with `require_loopback_dsn` before anything builds or starts, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
The tenth is [`dispatch-served-addresses.sh`](#dispatch-served-addressessh)'s `prerequisites` check, which reads `LEGION_TEST_PG_DSN` with `require_loopback_dsn` before it builds anything, sourcing [`lib/loopback-dsn.sh`](#libloopback-dsnsh) itself.
`require_loopback_env` takes the variable's name rather than its value and hands the value to `require_loopback_dsn` with the shell's xtrace off, so a run under `bash -x` traces no DSN, where a caller's own line that passed the DSN would trace it.
[`envoy-session-delivery.sh`](#envoy-session-deliverysh) reads its DSN with `run_database_url` alone, in the step that names the run's own database, through `run_database_url_env`, which takes the variable's name in the same way.
It creates and drops that database with `psql_env`, which takes the name in the same way too, and hands Dispatch the connection string `run_database_url_env` rebuilt from a subshell that turns xtrace off before it expands that string, so a run of it under `bash -x` traces no part of the DSN.
Every proof that writes a server its caller's DSN names reads that DSN with this guard before it starts anything.
That is the first of two frames for the call sites that run a test binary of `packages/daemon`, the sixth, the eighth and the ninth: this guard reads the caller's DSN with libpq in the shell, and that binary reads every DSN it builds from that one back with pgx inside itself (`DatabaseURL`, `packages/daemon/internal/testpg/testdb/testdb.go`).
The rationale is written once, above `require_loopback_dsn` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh): the client the run then writes that server with must be libpq too, because libpq and a URL parser read different text as the host.
That one copy also says which client each call site then writes the server with, what the pinned `github.com/jackc/pgx/v5 v5.11.0` carries for the two proofs that give Dispatch the caller's raw DSN and for the binary's own rewrites, and what a raise of that pin moves.

A caller clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` before its first connection, because this helper reads the DSN alone.
psql reads `PGHOSTADDR`, and `PGSERVICE` with `PGSERVICEFILE` name an entry of `~/.pg_service.conf` that can set `hostaddr`.
Measured with an exported entry that sets `hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and the helper printed `127.0.0.1` for the same DSN.
Each of the five proofs of their own drops the three before its first connection, in the sweep of the environment it does not inherit, and so does `dispatch-served-addresses.sh`.
[`approved-version-news.sh`](#approved-version-newssh), `hook-prompt-two-builds.sh` and `dispatch-broker.sh` unset them before their own calls.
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
The proofs reach it through `run_database_url` in [`lib/loopback-dsn.sh`](#libloopback-dsnsh), which all ten source.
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
[`lib/rig.sh`](#librigsh) sources this file, which is how five of the ten call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts have it: four of the first five and the seventh (pi-legion's skill-scenario rig, `packages/pi-legion/scripts/skill-scenarios/rig.sh`).
The fifth, [`envoy-session-delivery.sh`](#envoy-session-deliverysh), sources it on its own, since that proof keeps an `await_port_file` and a `keep_port` of its own and sources no rig.
The sixth, [`approved-version-news.sh`](#approved-version-newssh), sources it on its own too, and calls `require_loopback_env` in its `arguments` check, before it builds or extracts anything.
The eighth, `hook-prompt-two-builds.sh`, sources it on its own, and calls `require_loopback_env` in its `prerequisites` check, before it takes the base commit's tree.
The ninth, `dispatch-broker.sh`, and the tenth, [`dispatch-served-addresses.sh`](#dispatch-served-addressessh), source it on their own as well, and call `require_loopback_dsn` before anything builds.

```sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"     # sourced, never run
```

- `require_loopback_dsn VAR NAME DSN WHAT`

  assigns VAR the host libpq reads from DSN, which is `127.0.0.1`, `localhost` or `::1`, and returns 0.
  For a DSN [`lib/loopback-dsn.py`](#libloopback-dsnpy) refuses it assigns VAR that refusal line and returns 1, so each caller ends the run in its own words (`|| fail "$db_host"`, and `|| refuse "$db_host"` in [`approved-version-news.sh`](#approved-version-newssh), `hook-prompt-two-builds.sh` and `dispatch-broker.sh`, whose `refuse` exits 2).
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

Every stage proof and rig takes its servers' ports this way.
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
Stage 1 and `clean-session-stop-tmux.sh` print it.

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
[`lib/install-plugin-profile.sh`](#libinstall-plugin-profilesh), which the skill-scenario rig (`packages/pi-legion/scripts/skill-scenarios/rig.sh`) calls.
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
[`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) reads the variable through it.
The repository carries no default: the operator sets it to the `baseUrl` of the `anthropic` provider in their own gateway route (`~/.omp/agent/models.yml`).

```sh
gateway=$(bash scripts/e2e/lib/model-gateway-url.sh)
```

The URL is written into an Oh My Pi `models.yml` as one plain YAML scalar, so the helper exits 1 when the variable is unset, holds a character other than letters, digits and `:/._~-`, ends in a colon (which YAML reads as a mapping key), or is not an `https://` URL.
Its refusal names the variable on stderr and never prints the value, which names production infrastructure;
the scripts that use it print that the route comes from the variable, not the URL.

## lib/install-model-gateway.sh

Routes a named OMP profile's model turns to the Hawk model gateway (middleman) on the operator's own hawk login, the route a devbox's agent sessions use when it is configured for the gateway (`~/.omp/agent/models.yml`:
`X-Api-Key: !hawk-token`), so an Oh My Pi on that profile reaches Anthropic with no provider key.
pi-legion's skill-scenario rig runs it under a `HOME` of its own.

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
It appends one line per invocation, one per mint, one per call that got no key and why, and `hawk-token`'s own stderr to `<dir>/hawk-token.log`, and one line per call and its outcome to `<dir>/hawk-token.calls`; stdout carries the key alone.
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

Every agent's call appends one tab-separated line to `<dir>/hawk-token.calls`:
the time, the caller's pid, the directory Oh My Pi ran it in, the agent, the outcome, and a detail.
The fields, and the values the agent and outcome take, are stated once, in the script's header.
The installer's preflight is no agent's and is left out;
a call that gets no key also says why on stderr, which is where the installer reads the preflight's reason.
The key command tells a spent budget from a refused login only by `hawk-token`'s own sentence (`in <spent> ms of a <budget> ms
budget`, spent at least the budget), since the wrapper exits 1 either way;
a `hawk-token` that words it otherwise has a spent budget recorded as `failed`, never as a starve.

The script creates the profile's two files, `<dir>` and `<cache-dir>`, and removes none of them; the caller does, with its work directory and `<cache-dir>`.

## lib/install-key-file-model-route.sh

Routes a named OMP profile's model turns straight to a model endpoint, Anthropic's own unless `--base-url` names another, keyed from a local file:
the key-file alternative to [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)'s Hawk route, for a devbox that has no Hawk gateway at all.
pi-legion's skill-scenario rig runs it for its `key-file` route (`packages/pi-legion/scripts/skill-scenarios/rig.sh`'s `install_model_route`).
Mirrors the model-route pattern [`deploy/kubernetes/operator-route/models-key-file.yml`](../../deploy/kubernetes/operator-route/models-key-file.yml) gives an operator's pods:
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
`--dest` gets only the call record (`<dest>/anthropic-key.log`, `<dest>/anthropic-key.calls`), which carries no secret, so a caller can keep it as evidence after a failing run.
`--key-dir` gets the key command itself (`<key-dir>/anthropic-key`):
a plain file read, with `--key-file`'s resolved path baked into it, so anyone holding that script can read the key for as long as `--key-file`'s path still holds one
— the caller must give `--key-dir` a path its own cleanup removes unconditionally, on every exit, not the evidence directory or a workspace a failing run keeps for debugging, the same rule [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)'s `--cache-dir` already follows for its own minted token file.
Unlike `hawk-token` there is nothing to mint and no login to lose to a relocked keyring, so there is no cache and no budget:
every call is a plain, fast file read, `served` or `failed` (there is no `timeout` or `killed` here, since nothing is minted or waited on).
It appends one tab-separated line per call to `<dest>/anthropic-key.calls`, in exactly the record shape [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh)'s key command writes
— the installer's preflight (`--preflight`) is no agent's and is left out, the same rule `hawk-token`'s own key command follows.
The profile's `agent/models.yml` points the `anthropic` provider at `--base-url` with `apiKey` and `X-Api-Key` both `!exec <key-dir>/anthropic-key`, and its `agent/config.yml` pins every model role to `anthropic/claude-opus-4-8` and disables every other provider a pane could reach without the key file, the same shape [`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) writes, `startup.setupWizard: false` included.

The script creates the profile's two directories, `<dest>` and `<key-dir>`, and removes neither;
the caller does, with its work directory, `<key-dir>` unconditionally and `<dest>` only when it keeps no evidence.

## lib/model-endpoint.sh

The model endpoint a key file's key is for, or a proof's own model stand-in, sourced by [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh), which checks its base URL with `model_base_url_refusal`;
by `envoy-session-states.sh`, which checks its base URL so and holds it to its key with `model_key_preflight`;
by `clean-session-stop-tmux.sh`, which holds its model stand-in to the run's key with `model_key_preflight`;
and by [`nats-callout-sessions.sh`](#nats-callout-sessionssh), which holds its model stand-in to the run's key with `model_key_preflight` and Codex's route to it with `responses_key_preflight`.
The preflights call the `note` and `fail` of the script that sources the file.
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

## lib/transcript.sh

The stage proof's transcript.
[`approved-version-news.sh`](#approved-version-newssh), `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and `issue-pod-start-kind.sh` source it.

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
`issue-pod-start-kind.sh`, `dispatch-claimant-delivery.sh`, `dispatch-served-addresses.sh`, `verification-results.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `hook-prompt-two-builds.sh` and [`approved-version-news.sh`](#approved-version-newssh) source it.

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

  prints STATUS, or 1 for a status of 0 the run did not reach its end with, for a teardown that keeps evidence for a failure ([`lib/kind-sandbox.sh`](#libkind-sandboxsh)'s `kind_sandbox_teardown`), so a killed run keeps its evidence too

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

`dispatch-broker.sh` (each check its mode selects) and [`dispatch-served-addresses.sh`](#dispatch-served-addressessh) (its two tests) call it.
[`lib/go-tests-passed.test.ts`](lib/go-tests-passed.test.ts) (`bun test scripts/e2e/lib`) drives the function over the log of a run whose `-run` matched no test, a skip, a longer name's line and a subtest's line, over a LOG whose path awk would read as a `name=value` assignment while stdin holds the test's line and a LOG that does not exist, and over a call that names no test and one that names an empty test, and the whole of `dispatch-broker.sh`, which reads its driver's output, over a stand-in driver that exits 0 and stand-ins of `go`, `psql` and `python3`.

## lib/rig.sh

The host-side helpers a stage proof sources for its rig: bounded waits, ports, the processes the run starts, and their teardown.
Stage 1 sources it, as do the docs site's broker and operator-walkthrough recorders and pi-legion's skill-scenario rig.
Five of the ten call sites [`lib/loopback-dsn.py`](#libloopback-dsnpy) counts source it too, for [`lib/loopback-dsn.sh`](#libloopback-dsnsh)'s two helpers, which this file sources for them: four of the first five and the seventh, pi-legion's skill-scenario rig.
`envoy-session-delivery.sh` is the fifth: it sources `lib/loopback-dsn.sh` and [`lib/port-file.sh`](#libport-filesh) on its own, and keeps an `await_port_file` and a `keep_port` of its own.
[`approved-version-news.sh`](#approved-version-newssh) is the sixth: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.
`hook-prompt-two-builds.sh` is the eighth: it sources `lib/loopback-dsn.sh` on its own, and sources no rig.
`dispatch-broker.sh` and [`dispatch-served-addresses.sh`](#dispatch-served-addressessh) are the ninth and the tenth: each sources `lib/loopback-dsn.sh` on its own, and sources no rig.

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
  Every `NAME` must resolve through the caller's own mise configuration; it refuses naming the tool if `mise which` fails.
  Stage 1 prepends `real_bin_path "$work/realbin" tmux` to its daemon's PATH when its first tmux is a script or mise itself, and keeps a real tmux binary, such as CI's apt tmux, otherwise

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
`lib/run-processes.test.ts`, `lib/process-tree.test.ts`, `lib/unread-proc.test.ts`, `lib/role-namespaces.test.ts`, the skill-scenario rig's sweep rows and `packages/pi-legion/scripts/skill-scenarios/rig-isolation.test.ts` use `ownGroup`.
The `lib/` files gate those rows on perl with `hostGate` (`@legion/test-fixtures/host-tools`): a host without perl skips them by name outside CI and fails them by name under `GITHUB_ACTIONS`; the skill-scenario rig's rows skip by name where the host has no perl

## lib/row-waits.ts

The waits a test row of this directory makes on what the kernel does: a process to run a program, to exec, to end.
No fake clock drives the kernel, and a loaded host took more than 10 s to deliver a zombie (2026-11-20, 8 busy loops on two CPUs), so each wait ends on its event, never on a count of polls, and its one bound is the row's own.
Bun ends a row at its bound and names no wait, so each wait gives up `rowWaitMarginMs` (20 s) before that bound, naming what it waited for and what it saw instead.
`rowWaits(rowBoundMs)` makes `rowBoundMs` the bound of every row of the calling file (`setDefaultTimeout`), whatever the runner's command line, and marks each row's start (`beforeEach`): its `end()` is that start plus the bound less the margin, and its `secondsLeft()` the whole seconds from now to that end, which each shell a row starts sets [`until_true_deadline`](#librigsh) from, so every wait of the row, the shell's own polls included, shares one end.
`libRowBoundMs` is 200 s, the bound `bun run test:e2e-lib` gives every row: about twice the slowest row of the directory measured with 8 busy loops on its two CPUs (98.5 s).
`untilTrue(what, end, look)` polls `look` every 50 ms until it answers true, looks once more at `end` itself, as `until_true` does, and then fails naming `what` and `look`'s last answer; `untilGone(pid, what, end)` waits so for `pid` to end, a zombie counting as ended, and refuses at once a pid that names no process at all, which would read as gone.
`lib/row-waits.test.ts` holds each of those; `lib/process-tree.test.ts`, `lib/run-processes.test.ts`, `lib/unread-proc.test.ts`, `lib/own-group.test.ts`, `lib/role-namespaces.test.ts`, `lib/held-port.test.ts` and the skill-scenario rig's sweep rows wait through it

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
The walks of every process read it: `procs_naming` (and so `run_processes`, `marked_processes`, the sweep and the skill-scenario rig's `run_env_pids`), `listening_holders` and `lib/role-namespaces.sh`'s `role_kill_sh`.
A walk of the host's whole `/proc` held a row to the host's process count: on this devbox at 25,474 entries one such walk took 29 s.
Each row of `lib/run-processes.test.ts` walks a root of the processes it started and the test process, and its first row starts a marked process outside that root, which a walk that went back to the host's `/proc` would name.
A harness shell makes the same root for itself with one `ln -s` an entry, as `lib/unread-proc.test.ts`'s row for an agent's member that outlives its TERM does

## lib/process-tree.sh

How a live proof knows a process it started: by the pid it had when it started, read from what started it, and by the program the kernel records it runs (`/proc/<pid>/exe`), never by a walk of the machine's `/proc` for its name, its command line or its working directory.
On a devbox at load 469 one such walk of 29,613 entries took 504 s; every other Oh My Pi there runs under the same name, its own daemon broker child among them; an `omp_invocation`, a wrapper or `exec -a` gives `argv[0]` any name;
and an entry read through `tr | grep -q` under `pipefail` reads as absent whenever grep stops before tr has written the rest, which missed 2 to 4 reads in 100 of a devbox's own environment and every read of one with a mebibyte after the variable.
[`lib/rig.sh`](#librigsh) and [`lib/live-rig.sh`](#liblive-rigsh) source it, and `packages/dispatch/e2e/acceptance/replace-blocks.sh` sources it on its own.
It needs nothing of its caller's.
Its walks of every process (`procs_naming`) read `${proc_root:-/proc}` ([`lib/proc-root.ts`](#libproc-rootts)) and hand the entries to `grep` through `xargs` in calls that fit ARG_MAX, and [`lib/rig.sh`](#librigsh)'s `listening_holders` hands them to `find` on stdin (`-files0-from -`), which needs GNU findutils 4.9 or later: on an older `find` (4.8, Ubuntu 22.04's) it always exits 2.
It reads its `find`'s stderr with `proc_walk_complaint ERRFILE PROC`, which prints its first line that is neither an entry of PROC this user may not read nor one whose process ended during the walk, and fails when there is none.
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
  pi-legion's skill-scenario rig stops each pane process with it (`stop_panes`).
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

- `process_args PID ARRAY`

  reads PID's command line whole into ARRAY, in the calling shell, with no pipe between the read and the check

- `names_dir DIR NAME… PID`, `procs_naming DIR NAME…`

  are whether PID's environment gives one of the NAMEs the value DIR or a path under it, and `PID START` for every process whose environment does, read from every process of the machine (one `grep` per `xargs` batch, then each match read whole), failing with 2 when the walk could not read the machine.
  `names_dir` reads the environment whole, in the calling shell, with no pipe between the read and the check, and turns xtrace off for itself, so a run under `bash -x` writes no value of it into its transcript.
  Both refuse an empty DIR with 2: `NAME=` followed by any absolute path would match it

- `marked_processes DIR`, `stop_marked_processes DIR [GRACE]`

  are a stage proof's run's own processes and its sweep: each process that carries `LEGION_E2E_RUN=DIR`, which the run exports after its transcript starts, or the `XDG_CONFIG_HOME` under DIR that a daemon pane carries, its environment built from the daemon's allow-list (`paneEnvAllowList`, `packages/daemon/internal/runtime/tmux/environment.go`).
  `marked_processes` refuses an empty DIR and a run that has not marked itself.
  `stop_marked_processes` stops each through `freeze_if`, so a pid that passed to another process since gets no signal, and then ends it with everything under it (`kill_frozen`), so a child that cleared its environment goes with it; with GRACE it gives each SIGTERM and GRACE seconds first, and what each had started, its children read while it was stopped for the TERM and theirs under running parents, each parent held to its start (`proc_descendants`), is ended by its own start time if it outlives the process that started it.
  Every stage proof's sweep is this one, and a start that clears its environment (`env -i`) names `LEGION_E2E_RUN` itself.
  A fork of the driver that execs nothing, a background subshell or function, carries the driver's environment from the driver's own exec, without the mark, so no sweep sees it: each is stopped by the pid it had when it started

- `proc_describe PID…`

  prints one line for each PID that runs, with its parent, process group, session, start time (from `/proc/stat`'s `btime`) and command line, the fields of `ps -o pid,ppid,pgid,sid,lstart,args -p`, and nothing for one that has ended.
  [`lib/live-rig.sh`](#liblive-rigsh)'s teardown names each process the run left with it (`live_rig_leftovers`)

- `record_pid_sh`

  the POSIX sh a tmux pane's command runs as `sh -c "$record_pid_sh" record-pid FILE COMMAND…`:
  it writes its own pid and start time to FILE through a rename and execs COMMAND, so FILE names COMMAND's own process.
  `own_session` starts each COMMAND this way, and the docs site's broker recorder its agent machine's helper

- `own_session PIDFILE COMMAND…`

  runs COMMAND in a session of its own (`setsid --fork`) and writes its pid and start time to PIDFILE through `record_pid_sh` before it execs COMMAND, so PIDFILE names COMMAND's own process: `setsid --fork` returns at once, and `$!` is the pid of a process that has already gone.
  `clean-session-stop-tmux.sh` starts its control session this way, and `envoy-session-states.sh` each of its agents

- `recorded_pid FILE EXE`

  prints the pid FILE names while that very process runs EXE (its `/proc/<pid>/exe`): it fails before FILE is written, once the process has ended, and for a pid the kernel has since given to another process, of EXE or not, whose start time is not the one FILE holds

- `launched PID EXE…`

  prints the one process below PID that runs one of the EXEs, going below no process that does: below a pane, the agent past its `sh -c`, its `legion worker-shim` and the `mise x` that execs, whatever helper the shim runs beside it (agent-secrets' keygen and renew).
  It refuses none and more than one, naming them, and on none it names each process it passed and the program it runs.
  The clean-session-stop proof finds its agent with it

- `native_program FILE`

  prints FILE's real path, and refuses a script (`#!`) and a mise shim: a script's process runs its interpreter and a mise shim execs the version mise picks, so no process runs either by the kernel's record.
  `launched` takes its programs through it.
  The clean-session-stop proof refuses an Oh My Pi named in `LEGION_TEST_OMP` that is either

`lib/process-tree.test.ts` (`bun test scripts/e2e/lib`) runs each against processes it starts, under an `ERR` trap that prints:
`record_pid_file` reads from the pid file `record_pid_sh` wrote the pid of the process the command execs into and that process's own start;
`launched` finds a program below `bash` and `sh -c`, and beside a helper child of its parent, and refuses two matches, none, and a tree where only another program runs;
and the processes of the rows that start a line or a helper are gone when they end;
and `native_program` names a link's real path and refuses a script and a mise shim but not mise itself.
Its process-scan rows put a `ps`, `pgrep` and `pkill` on `PATH` that log each call and run nothing: `signalable` refuses the calling shell and, asked from a child shell that does not lead its group, that group's leader, `stop_tree` leaves a process whose parent is not the one it is given and then ends a parent and its two children, `proc_parent`, `proc_group`, `proc_children` and `proc_describe` print nothing for a pid that runs nothing, and none of them starts any of the three.
Where `strace` is on the host, a traced row holds that they open no other process's `/proc` entry, list no directory but the asked processes' `task` directories, and read no other `/proc` file than `/proc/stat` and bash's own `/proc/self/maps`; against the helpers before them each row fails.

## lib/nats-image.sh

Sets `nats_image` to the NATS server image every live proof that starts its own server runs: `testnats.HubImage`, the constant `packages/envoy/internal/testnats/nats.go` declares, which is the clustered hub's `nats:2.15.3-alpine` (`.github/ci-images.yaml`).
The listener and the Legion daemon refuse a nats-server below the floor `packages/envoy/natsversion` holds, every 2.10 among them, so a proof on any older image never brings its stack up; reading the Go tests' own constant keeps the two from drifting.
Needs `$root`; ends the script when it cannot read the constant, and says so on stderr under `set -e` too.
The verifiers proof, the operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it.
`lib/nats-image.test.ts` scans every tracked shell script, and holds each one with a `docker run` line that passes `-js` to starting `"$nats_image"` and sourcing this helper; the drivers above are a floor under that scan.
It also scans every tracked text file but dated plans and changelogs for the nats-server module's path followed by `@` and a version, in any command (`go install`, `go run`, `go get`), a literal version or `@$name` with a literal `name=<version>` in the same file, and fails on any version the floor refuses.
It holds no copy of the floor: it builds `packages/envoy/natsversion/cmd/natsfloor` once and asks it, so the verdict is `natsversion.Refusal`'s, the rule the listener and the daemon refuse a server by, and so it needs `go` on `PATH`.
It does not see a `docker run` continued over lines, `podman` or a launcher that is not a shell script, an `export name=` or `${name:-<version>}` assignment, or a version set in another file the script sources; none is used in the tree.

## lib/omp-home.sh

The run's own `HOME` for Oh My Pi, so a stage proof's isolated profile lives in its work directory and the operator's `~/.omp/profiles` is never written or deleted.
The operator walkthrough's `record-casts.sh` and pi-legion's skill-scenario rig source it, and so do the two model-route libraries ([`lib/install-model-gateway.sh`](#libinstall-model-gatewaysh) and [`lib/install-key-file-model-route.sh`](#libinstall-key-file-model-routesh)) for `omp_setup_wizard_off`.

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
`legion controller start` hands Oh My Pi its caller's environment, so a rig that runs it or an interactive `omp` from the operator's shell puts the list in front of each launch: `env "${omp_session_unsets[@]}" …` in an argv, and `env ${omp_session_unsets[*]} …` in a pane's shell command.

## lib/kind-sandbox.sh

A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a test of the Sandbox runtime on an amd64 Linux host.
`packages/daemon/internal/kindtest` runs each of its functions in a bash of its own, for the kind tests of the daemon and of the Sandbox runtime, and the kind job's set-up runs the ones that need no test process (`.github/actions/kind/cluster.sh`).
[`issue-pod-start-kind.sh`](#issue-pod-start-kindsh) sources it for the cluster of each of its arms.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_sandbox_teardown` when it ends; a script calls it from its `EXIT` trap, with the status [`lib/run-verdict.sh`](#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`LEGION_E2E_KIND` names the kind binary when `kind_sandbox_install_kind` has not run in the shell, and `kind_sandbox_create` refuses any kind but the pinned one.
Every pin of the rig is the file's own: kind's release by sha256, the node image, busybox and PostgreSQL by digest as `.github/ci-images.yaml` copies them, Agent Sandbox v1.0.3's manifest vendored beside its CRD in `packages/daemon/internal/runtime/sandbox/testdata`, and gVisor's dated release by sha512.

Each item below names a function, then what it does.

- `kind_sandbox_install_kind DIR`

  downloads kind v0.33.0 into `DIR`, checks it against its sha256 and makes it the kind the lib runs (`kind_bin`);
  `kind_sandbox_fetch` calls it

- `kind_sandbox_fetch DIR`

  fetches what the rig runs, each read through `kind_retry`'s three tries: the pinned kind into `DIR/kind`, gVisor's release into `DIR/gvisor.tar.zstd`, held to its sha512, and, beside those two downloads, the node image into Docker;
  and it makes the kind network the cluster joins, as kind makes it, so a rule naming the network's bridge can stand before the cluster does

- `kind_sandbox_use NAME WORK`

  names the cluster `NAME` and its files in `WORK` for the functions below, with no cluster made, for a caller that runs each function in a shell of its own

- `kind_sandbox_create NAME WORK [API_PORT [VOLUMES]]`

  creates the cluster `NAME` on the pinned node image, its kubeconfig a file of `WORK` (`kind_kubeconfig`) and its context `kind-NAME` (`kind_context`);
  creates the `legion` namespace and checks kind's `standard` storage class.
  The node's containerd pulls from ghcr.io alone: a pull from any other registry is sent to an address of the node's own where nothing listens.
  `API_PORT`, where given, puts the API server on `127.0.0.1:API_PORT` and makes `https://127.0.0.1:API_PORT` its service-account issuer, whose discovery document and keys anyone may read; an empty one leaves kind's own.
  `VOLUMES`, where given, is a host directory that holds the node's local-path volumes, the ones that class makes: a kind `extraMounts` entry puts it at `/var/local-path-provisioner`, where kind's provisioner writes each volume, so a run whose volumes outgrow the disk of docker's own storage puts them on a disk with room (`issue-pod-start-kind.sh`).
  `kind delete cluster` leaves the volumes' files there, for the caller to remove; without `VOLUMES` the volumes are on the node's own disk.
  Where `sudo -n` runs, this host routes the node's pod subnet through the node's address on the kind network, and the teardown deletes the route

- `kind_k ARGS…`

  `kubectl` against that kubeconfig and context alone, so the caller's kubeconfig and its current context are never read

- `kind_sandbox_install_agent_sandbox`

  applies Agent Sandbox's vendored CRD and v1.0.3 manifest and waits for its controller's rollout

- `kind_sandbox_install_gvisor FETCHED WORK`

  installs gVisor's release, which `kind_sandbox_fetch` left in `FETCHED`, unpacked in `WORK`, into the node's containerd as the `runsc` handler with a `gvisor` RuntimeClass, and fails unless a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor`.
  The pod's whole log is read before it is matched: kubectl writes a log in several writes, so under the caller's `pipefail` a `grep -q` that exits at its first match lets kubectl die of `SIGPIPE` and fails the check on a log that holds the line

- `kind_sandbox_import_image ARCHIVE DIGEST REPOSITORY`

  imports `ARCHIVE`, an OCI layout tar of the worker image (the kind job's docker archive, with zstd layers, or the one `kind_sandbox_save_worker_image` writes), into the node's containerd (`ctr -n k8s.io images import --base-name REPOSITORY --digests`), and fails unless the node then holds `REPOSITORY@DIGEST`, `DIGEST` being the manifest digest the archive's index.json names, so a pod's start never waits on a registry and the node pulls no worker image

- `kind_sandbox_worker_image COMMIT`

  prints the worker image of `COMMIT` by digest: the digest the registry gives `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of COMMIT>`, which `worker-image.yaml` publishes, read with an anonymous pull token that reaches `curl` on its standard input, never on an argv.
  It fails where ghcr.io gives no token, and returns 1, printing nothing, where the registry has no such tag, so the caller fails naming the tag and what publishes it:
  `issue-pod-start-kind.sh` asks it for each arm's commit

- `kind_sandbox_save_worker_image IMAGE ARCHIVE`

  writes `ARCHIVE`, an OCI layout tar of `IMAGE`, a worker image `kind_sandbox_worker_image` named by digest: its manifest, its config and each of its layers, read from ghcr.io through `kind_retry` with a fresh anonymous pull token for each read, which reaches `curl` in a file, never on an argv, and each held to its digest, with an index.json naming the manifest by `IMAGE`'s digest.
  `kind_sandbox_import_image` then puts `IMAGE` on the node under the very reference its pods name, so the node pulls no worker image.
  It fails where `IMAGE`'s digest names no single image manifest:
  `issue-pod-start-kind.sh` saves each arm's image with it

- `kind_sandbox_internal_kubeconfig FILE`

  writes the kubeconfig a container on the kind network reads, whose server is the node's address on that network

- `kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND…`

  runs `COMMAND`, a static binary of `WORK`, in a busybox container named `<the cluster>-NAME` on the kind network beside the node, with `--cpus 2 --memory 2g`, `WORK` mounted at its own path, the caller's user and each `docker run` `OPTION`:
  the pods reach the kind network's containers, while a host firewall can drop what they send the host at the network's gateway.
  The container is busybox as `.github/ci-images.yaml` copies it by digest (`kind_busybox_image`), and the caller's `EXIT` trap removes it by its name;
  `issue-pod-start-kind.sh` runs its launch driver in it

- `kind_sandbox_route_stand_ins ADDRESS GITHUB_PORT GITHUB_PLAIN_PORT SITES_PORT SITE…`

  sends the cluster's pods to the rig's stand-ins for github.com, api.github.com and each `SITE`, gives CoreDNS a Corefile that answers NXDOMAIN for every other name outside `cluster.local`, and returns once every CoreDNS pod serves it (`kind_wait_coredns`): its Deployment's newest ReplicaSet's pods alone, each Ready, none being deleted, and the `kube-dns` endpoints those pods' addresses alone

- `kind_sandbox_check_public_dns`

  runs a pod of the pinned busybox that looks up a public name, and prints `CHECK kind-dns-public-name: PASS` where the answer is NXDOMAIN, or `CHECK kind-dns-public-name: FAIL: <what it got>` and returns 1

- `kind_sandbox_start_postgres PASSWORD`

  starts the pinned PostgreSQL with pgvector in the cluster, whose superuser `postgres` has `PASSWORD`, on a Service the pods reach at its cluster IP and this host at the node's address and the Service's node port, once it accepts connections

- `kind_sandbox_cluster_state EVIDENCE`

  writes what the cluster holds to `EVIDENCE/cluster-state.txt`: its nodes and every pod (`get pods -A -o wide`), the `legion` namespace's Sandboxes and volume claims, the descriptions of the `legion` and `postgres` namespaces' pods with the last 200 lines of each container's log, init containers included, and of its previous run where it has one, every event, CoreDNS's ConfigMap and pods, and the `fake-github` and `tls-sites` Services and EndpointSlices; and the Agent Sandbox controller's log to `EVIDENCE/agent-sandbox-controller.log`.
  A read that fails leaves its error in the file, and the reads after it run all the same

- `kind_sandbox_prepared_state DIR EVIDENCE`

  runs `kind_sandbox_cluster_state` for the cluster a kind job's set-up brought up in `DIR` (`.github/actions/kind/cluster.sh`), where that cluster outlived the test process: a process that Go's alarm ended ran no teardown.
  Where the teardown deleted the cluster, or the set-up named none, it says so; it returns 0 whatever it found.
  The kind action's step "Keep the prepared cluster's state" runs it when a step before it failed

- `kind_sandbox_teardown STATUS EVIDENCE`

  names each name CoreDNS answered NXDOMAIN for, saves each node's containerd journal to `EVIDENCE/containerd-<node>.journal` and names each image the nodes pulled (`kind_node_pulls`), each of which must be `ghcr.io/cybermonklabs/legion/ci` by digest;
  when `STATUS` is not 0, writes the cluster's state to `EVIDENCE` (`kind_sandbox_cluster_state`); then deletes the cluster and the route to its pods.
  It does nothing before `kind_sandbox_use` or `kind_sandbox_create` named a cluster, and deletes nothing once the cluster is gone.
  It returns 3 when a node pulled any other image, or when no journal holds a pull in a run whose `STATUS` is 0, since every rig pulls the gVisor check's busybox

## lib/live-daemon-proof.sh

The helpers [`lib/live-rig.sh`](#liblive-rigsh)'s run takes, sourced by it and never run.
The whole-daemon live proofs that once made a run of this file's own (`live_daemon_proof`) are Go tests now, which `ci.yaml`'s `daemon-live` job runs by name ([`.dispatch/architecture/daemon.md`](../../.dispatch/architecture/daemon.md)).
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

## lib/role-namespaces.sh

The POSIX sh programs a live proof runs in an issue pod's `roles` container to reach one role, whose generation runs in Linux namespaces of its own under its `legion launcher role-init`.
The kind tree rig (`packages/daemon/internal/daemon/kind_tree_rig_live_test.go`) reads `role_enter_sh` and `role_kill_sh` from it, and [`issue-pod-start-kind.sh`](#issue-pod-start-kindsh) sources it for `role_enter_sh`.

```sh
. "$root/scripts/e2e/lib/role-namespaces.sh"     # sourced, never run
```

Each program reads `${proc_root:-/proc}`: the container's own `/proc`, unless a test points it at a fake tree or at a root of its own processes ([`lib/proc-root.ts`](#libproc-rootts)).

Each item below names a program as it runs, then what it does.

- `sh -c "$role_enter_sh" role-enter ROLE COMMAND…`

  runs COMMAND as ROLE's agent sees the pod: it finds ROLE's role-init by its argv, enters that init's user, mount, PID and IPC namespaces, and runs `role_shim_sh` there.
  No role-init of ROLE, or two of them, is exit 1 naming why

- `sh -c "$role_shim_sh" role-shim ROLE COMMAND…`

  is `role_enter_sh`'s second hop, inside the role-init's namespaces: it finds the role's worker-shim, the child of the namespaces' PID 1 whose argv[1] is `worker-shim`, and runs COMMAND in the shim's own user namespace, the agent's.
  No shim, or two, is exit 1 naming why

- `sh -c "$role_kill_sh" role-kill INIT`

  sends SIGKILL to role-init INIT's worker-shim alone.
  role-init reports the shim's death to the launcher, sends SIGTERM to the role's other processes, Oh My Pi among them, waits up to 2 s for them to go and kills what is left, as it does for any shim that ends (`runRoleShim`, `packages/daemon/internal/launcher/roleinit_linux.go`).
  The shim is found first, the child of INIT whose argv[1] is `worker-shim`: no shim or two of them is refused, naming why, and nothing is signalled.

`lib/role-namespaces.test.ts` (`bun test scripts/e2e/lib`) runs `role_kill_sh` on real processes: a stand-in role-init leading a group of its own, whose stand-in shim ends while the role-init, the shim's child and a detached helper, all in its group, stay.
It runs its refusals of no shim and of a child naming `worker-shim` in a later argv word on real processes too, and its refusal of two shims on a fake tree.
It runs `role_enter_sh` and `role_shim_sh` on fake trees with a stand-in `nsenter`.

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
