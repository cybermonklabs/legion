#!/usr/bin/env bash
# legion-remote-test.sh: run cybermonklabs/legion tests at one commit in a build Job, never on this
# box. It creates one Job on the MultiKueue manager theorem-multikueue, which runs it on a worker
# cluster. The Job is in namespace `builds` by default, or in the namespace that --namespace names.
# A LINUX pod passes --namespace builds-linux. One Job, one pod: the test container, a PostgreSQL
# sidecar and a NATS sidecar. The usage note is legion-remote-test.md beside this file.
#
# The pod clones the public repository at --ref, runs the command as an unprivileged user
# (uid 1000), copies its whole log to gs://theorem-build-io/out/legion/<run>/pod.log, and prints
# the command's exit code as its last line. This script follows the pod on that worker, copies
# that log to --out, prints its tail, exits with that code, and deletes the Job on the manager.
# --keep-job leaves that delete to the caller, except when --one-shot stops at a second pod. When
# this script stops before the Job's end for any cause but its own stop or the caller's SIGINT or
# SIGTERM, it keeps the Job and prints how to read its result (cleanup).
# --bazel and --script also write the run record gs://theorem-build-io/out/legion/<run>/run-record.json,
# whose test_run or script_run binds the run to the --ref commit, its command, its exit, the object
# that the pod stored and its SHA-256, and the Job (bound_record).
#
# Rendered shared mode (--rendered-shared-job) submits a supplied rendered proof Job instead: it
# retains that Job's proof engine and reports transport status only. The owning check judges the
# fixed execution evidence, not Kubernetes or this watcher. legion-remote-test.md also gives the
# atomic-publication procedure.
set -euo pipefail
# A caller that stops reading this script's output, as `| head -n 1` does, closes the pipe its stdout
# or stderr writes to, and a write there would end the run with SIGPIPE (exit 141) or, where the
# caller ignores SIGPIPE, through errexit, before the Job's end and its delete. So SIGPIPE is
# ignored, and a write to stdout or stderr that fails does not end the run: the run goes on to its
# own end and exit.
trap '' PIPE

readonly REPO_SLUG=cybermonklabs/legion
readonly REPO_URL=https://github.com/cybermonklabs/legion
# The namespace of the Job on the manager and on the worker: --namespace replaces it.
NS=builds
readonly BUCKET=theorem-build-io
# The MultiKueue manager that holds the Job, the workers that can run it, and the context that
# `gcloud container clusters get-credentials` writes for each (legion/references/reads.md, "The
# MultiKueue manager, for build Jobs").
readonly GKE_PROJECT=theorem-agent-infra
readonly MANAGER_CLUSTER=theorem-multikueue MANAGER_REGION=us-central1
readonly DISPATCH_CLUSTER=dispatch DISPATCH_REGION=us-west1
readonly CENTRAL_CLUSTER=theorem-us-central1 CENTRAL_REGION=us-central1 CENTRAL_BUCKET=theorem-build-io-us-central1
# The build I/O bucket of each worker's region (agent-infra bootstrap/buildio.go, buildIOBucket and
# buildIOCentralBucket). A pod restores and stores its Go build cache, up to 1 GiB each way, in its
# own region's bucket. Every other object of a run is in BUCKET on either worker (cluster_pin).
readonly REGION_BUCKETS="$DISPATCH_REGION=$BUCKET $CENTRAL_REGION=$CENTRAL_BUCKET"
readonly MANAGER_CONTEXT=gke_${GKE_PROJECT}_${MANAGER_REGION}_${MANAGER_CLUSTER}
readonly DISPATCH_CONTEXT=gke_${GKE_PROJECT}_${DISPATCH_REGION}_${DISPATCH_CLUSTER}
readonly CENTRAL_CONTEXT=gke_${GKE_PROJECT}_${CENTRAL_REGION}_${CENTRAL_CLUSTER}
# The ordinary test container's image: a build of agent-infra's legion/remote-test from its main
# (dispatch://INFRA-4651), whose revision label names that commit. It is the oven/bun image of
# TEST_IMAGE_BUN (the same layers) plus the apt packages of this pod's list at that commit, and
# Node.js, jj and gh at the versions and
# digests its /usr/share/legion-remote-test/pins.tsv lists. The pinned image has Debian's
# postgresql-client, version 17, but lacks postgresql-client-18, so each pod installs it with apt.
# The pod skips a download only where the image
# holds the tool at this runner's own pin. A ref whose .bun-version row in .github/ci-images.yaml
# has another digest runs on that row's image, and its pod downloads everything. An --arch arm64
# run never takes it: builds of main since dispatch://INFRA-898 are indexes of linux/amd64 and
# linux/arm64, but a pin from before is linux/amd64 alone. The way back (legion-remote-test.md, "The
# ways back"): make this line read `TEST_IMAGE=""`. legion/pin-bump.sh's remote-test move moves this
# line, and TEST_IMAGE_BUN with it, to the newest build of main, and leaves `TEST_IMAGE=""` as it is.
TEST_IMAGE=us-west1-docker.pkg.dev/theorem-agent-infra/legion/remote-test@sha256:8b1a95a3781bd74843c31b9a09047d369f7c76723ad5d9d46920303fe45688b1
readonly TEST_IMAGE_BUN=sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d

# Default size of the test container. Under gVisor the pod is one sandbox: the in-pod sampler reads
# the whole sandbox, the sandbox's CPU and memory limits are the sums of its containers' limits, and
# the node reserves the sum of their requests. So the rule of references/sizing.md of
# skill://running-heavy-jobs (request ceil(1.25 x mean cores), limit ceil(busiest minute), memory
# 1.3 x peak rounded up to a GiB) is held against those sums. Four ./internal/daemon runs on
# 2026-12-15 on `build` (gVisor), at legion 78ab97f3 and d9d14bbd, three whole and one that its
# 45-minute go timeout stopped: mean 1.43 to 1.82 cores, busiest minute 7.02 to 8.75 cores, memory
# peak 4.20 to 4.31 GiB. With PostgreSQL's and NATS's sizes below, the requests are 2 + 1 + 0.25,
# at least ceil(1.25 x 1.82) = 3; the CPU limits 7 + 2 + 1, at least ceil(8.75) = 9; the memory
# 4 + 10 + 0.5 GiB, at least ceil(1.3 x 4.31) = 6 GiB. A native class holds each container to its
# own limits, and there a pod that requests less than it uses shares its node and gets CPU in
# proportion to its request: whole Bazel runs over cybermonklabs/legion's Dispatch store, api and
# embedqueue packages at --cpus 8 used a mean of 5.6 to 6.2 cores, and on an 8-vCPU node beside a
# second such pod their 900 s test deadlines passed (INFRA-7799). So on a native class the test
# container requests its CPU limit less its PostgreSQL's and NATS's requests. --cpus and --mem set
# the limits alone, and the requests start from these figures (the comment "Each request, settled
# once after every option" says how).
DEFAULT_CPU_REQUEST=2
DEFAULT_CPUS=7
# Whole ./internal/launcher runs under gVisor peaked at 2.52 and 2.60 GiB of sandbox memory
# (2026-11-23): ceil(1.3 x 2.60) = 4Gi.
DEFAULT_MEM=4Gi
# On a native class the container's own cgroup holds the build's memory, which the gVisor sandbox
# figure above does not show the same way: whole ./internal/launcher runs at --mem 8Gi peaked at
# 4.00 and 4.04 GiB of working set, and one at 3Gi under --load 4 was OOM-killed (2026-11-23).
# ceil(1.3 x 4.04) = 6Gi.
DEFAULT_MEM_NATIVE=6Gi
# The packages/envoy/infra module compiles its cloud SDKs: ./host/heldportwrapper was OOM-killed at
# 4Gi under gVisor and at 6Gi natively, and passed at 16Gi and at 12Gi with sandbox peaks of 8.58
# and 10.15 GiB (2026-11-23): ceil(1.3 x 10.15) = 14Gi for a --go run in that module, either class.
DEFAULT_MEM_INFRA=14Gi
# Envoy's ./internal/dispatch/api builds and runs one large test binary. Whole-package runs under
# gVisor at 4Gi were OOM-killed in 3 of 5 pods, and the 2 that passed peaked at 5.17 and 5.74 GiB
# of sandbox; at 12Gi both runs passed, at peaks of 5.75 and 6.40 GiB (2026-11-26). 12Gi for a
# --go run that names it, or a pattern over it, either class.
DEFAULT_MEM_DISPATCH_API=12Gi
# --bazel runs bazel test --config=ci, whose build:ci line of Legion's .bazelrc lets Bazel hand its
# local actions 8000 MB at once, beside its server's heap of 1 GiB (startup --host_jvm_args=-Xmx1g).
# 12Gi holds both and the server's other memory, on either class. It is not a measured peak.
DEFAULT_MEM_BAZEL=12Gi
# Disk: 7.2 to 7.4 GiB measured for the daemon in the four runs above (clone, module and build
# caches); the envoy module's and -race's caches are not measured, so 16Gi leaves them room.
DEFAULT_EPHEMERAL=16Gi
# The sidecars, from two whole ./internal/daemon runs on 2026-11-22 at legion main 64887452 (Cloud
# Monitoring): PostgreSQL at most 0.55 cores and 0.31 GB of its own, beside its data on a memory
# emptyDir that each run samples (pgdata); NATS at most 0.03 cores and 0.05 GB, its JetStream store
# on disk. A whole run of envoy's ./internal/dispatch/store wrote 1.99 GiB of PostgreSQL data, and a
# full pgdata fails a test with SQLSTATE 53100 (no space left on device), so pgdata is 8Gi, four
# times that. PostgreSQL's memory limit holds its memory-backed volumes full, pgdata and pgshm's
# 1Gi, and 1Gi of its own memory, more than three times the 0.31 GB above. With
# --postgres-data-disk only pgshm is in memory, so the limit is 3Gi: pgshm full and 2Gi of its own.
readonly PG_CPU_REQ=1 PG_CPU_LIM=2 PG_MEM=10Gi PG_MEM_DATA_DISK=3Gi PG_DATA_LIMIT=8Gi
readonly NATS_CPU_REQ=250m NATS_CPU_LIM=1 NATS_MEM=512Mi

# Exit codes of this script's own failures, outside what a test command returns (0, 1, 2).
readonly EX_USAGE=64 EX_UNREACHABLE=65 EX_INFRA=70
# The exit of a runner that stopped for any cause but its own stop or the caller's (cleanup).
readonly EX_UNFINISHED=75
# --artifacts and --store-key (/work/bin/rt-store). The way back (legion-remote-test.md, "The ways
# back"): make this line read `STORE_FLAGS=off`, and both flags are refused as unknown.
STORE_FLAGS=on
# Go's build cache, which each pod restores before its command and stores after it
# (legion-remote-test.md, "The Go build cache"). The way back (legion-remote-test.md, "The ways
# back"): make this line read `GO_CACHE=off`, and no pod restores or stores it.
GO_CACHE=on

note() { printf 'legion-remote-test: %s\n' "$*" >&2 || :; }
out_refusal() {
	local code=$1
	shift
	if [[ -n ${out:-} ]]; then
		{
			printf 'legion-remote-test: %s\n' "$*"
			if [[ ${mode:-} == shared ]]; then
				printf 'LEGION_REMOTE_TEST_TRANSPORT_EXIT=%s\n' "$code"
			else
				printf 'LEGION_REMOTE_TEST_EXIT=%s\n' "$code"
			fi
		} >>"$out" 2>/dev/null || :
	fi
}
# die CODE WORDS: the refusal, on stderr and, once --out is known, in the log itself, which
# ends with this script's exit marker as a run's log does. A caller that reads the log alone
# then sees the refusal rather than a file that is missing or empty. A die is the runner's own
# choice of its exit, so cleanup deletes a Job that the run made, and end_code names that exit;
# both are set first, so a write that fails, such as to a closed stderr, does not turn it into a
# kept Job.
die() {
	local code=$1
	shift
	exit_chosen=1 end_code=$code
	if (( ${pods_required:-0} )); then record_decision die "$code" "$*"; fi
	note "$*"
	# The follow writes to --out: it ends first, so the refusal is the log's last line.
	if [[ -n ${follow:-} ]]; then
		kill -s KILL "$follow" 2>/dev/null || :
		wait "$follow" 2>/dev/null || :
		follow=""
	fi
	out_refusal "$code" "$*"
	exit "$code"
}

usage() {
	cat <<'EOF' || :
usage: legion-remote-test.sh --ref <40-hex commit> MODE [options]

MODE, exactly one:
  legion-remote-test.sh --rendered-shared-job <job.json> --shared-run-file <resolved.yaml>
    --shared-run-uri gs://theorem-build-io/in/<object> --shared-run-generation <generation>
    --shared-run-sha256 <sha256> [--out <file>] [--tail <n>] [--dry-run] [--keep-job]
  Shared mode follows driver. Its exit is transport status, not the native proof verdict.
  The owning check judges the fixed execution evidence; envoy-judge accepts registered clauses only.
  --go <module dir> <package...>   go test in a module: packages/daemon, packages/envoy, packages/envoy/infra
       pass-through: --run <re> --skip <re> --count <n> --timeout <d> --race --tags <t> -v --p <n>
       The tests the pod cannot run (they start a container, or fail on this runtime) are
       skipped by name, each named in the log; ./internal/cipher/helper picks the native class.
  --bun <dir> <args...>     bun install --frozen-lockfile at the root, then in <dir>:
                            `bun test <args>`, or `bun run ...` / `bun test ...` when <args>
                            starts with run or test. Consumes the rest of the line, so give
                            this tool's options before it: one after it is refused (exit 64),
                            but --postgres-cpus, --postgres-mem, --postgres-data-disk,
                            --postgres-setting, --work-disk, --browser and --namespace go to bun
                            with a warning, and the run does not use them
  --sh '<command>'          any command, run by bash at the repository root
  --bazel <label>           bazel test of one exact label, //<package>:<target> (no ..., and no
                            target all, all-targets or *: exit 64), at the repository root,
                            with --config=ci --nocache_test_results --build_metadata=COMMIT_SHA=<--ref>
                            --build_event_json_file=/work/out/ordinary/bep.json
                            --nobuild_event_json_file_path_conversion and no other option. bazelisk
                            and Bazel are the rows of the ref's .github/ci-tools.yaml, each held to
                            its sha256. The pod stores the leg (the build event file, the label's
                            test.log and test.xml files and its Go ledger) as
                            gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz. Without
                            --class, the class build-nosandbox-spot, since a Bazel action that gets
                            a network namespace fails under gVisor. Default memory 12Gi. Not with
                            --artifacts
  --script <path> <args...> the script at <path>, relative to the repository root, run once with
                            <args>, standard input /dev/null, and its standard output and error in
                            one log, which the pod stores as
                            gs://theorem-build-io/out/legion/<run>/script.log. <path> must be a
                            tracked file of mode 100755 at --ref, reached through no symbolic link,
                            or the pod's setup stops (exit 70). Consumes the rest of the line: an
                            option of this tool after it is refused (exit 64)
  --bazel and --script write the run record gs://theorem-build-io/out/legion/<run>/run-record.json,
  with or without --one-shot: its test_run or script_run binds the --ref commit, the command, its
  exit, the stored object and its SHA-256, and the Job. Neither takes --pr-base.
  Each ordinary mode gets what GitHub's runner gives each step: GITHUB_WORKSPACE, RUNNER_TEMP, and the
  empty files GITHUB_OUTPUT, GITHUB_ENV, GITHUB_PATH and GITHUB_STEP_SUMMARY. Nothing reads those
  files after the command: what it writes there reaches no later command.

options:
  --out <file>        local copy of the full log (default: $TMPDIR/legion-remote-test-<run>.log)
  --cpus <n>          CPU limit of the test container (default 7). The request stays 2 (a whole
                      ./internal/daemon run measured), or <n> where that is less, unless
                      --cpu-request, --request-limits or --load sets it; on a native class it is
                      <n> less PostgreSQL's CPU request and 1 for NATS, at least 2 or <n> where
                      that is less, so the pod requests the CPU it may use. The command's GOMAXPROCS
                      is this number (<n> of --load where that is given), since a gVisor class
                      enforces no per-container CPU limit of its own
  --cpu-request <n>   CPU request of the test container alone, in positive whole CPUs, in place of
                      the default request or of the request that --load sets; the limit stays
                      --cpus, plus --load. A request above that limit is refused (exit 64)
  --second-ref <commit>  fetch a second tree of the same repository at exactly 40 lowercase hex
                      characters. The command gets RT_SECOND_ROOT=/work/second in every ordinary mode.
  --input <name>=<object>#<generation>@<sha256>
                      fetch generation <generation> of gs://theorem-build-io/in/<object> to
                      /work/in/<name>. Repeat for more inputs. Each name is unique, with only
                      letters, digits, . _ -, excluding the names "." and "..". Objects follow
                      rt-store's name rule. The generation is the object's decimal generation
                      number, with no leading zero. The SHA-256 is 64 lowercase hex characters.
                      The command gets RT_INPUTS=/work/in. The Job names the worker dispatch,
                      in that bucket's region (pod annotation theorem.dev/cluster: dispatch).
                      A malformed pin or input is refused before any call or Job (exit 64).
                      A second checkout failure, input fetch failure (that generation absent
                      included) or hash mismatch stops pod setup (exit 3), before the command.
                      The client reports setup failure as 70.
  --browser           use the ref's pinned built browser image, with its Node, browsers and PostgreSQL
                      binaries. Copy Bun from the ref's pinned oven/bun image. No apt installs.
                      /dev/shm is memory-backed, bounded at 1Gi, and counts against --mem.
                      --load is not supported because this image does not supply stress-ng.
                      After --bun the option is neither checked nor used (see --bun)
  --mem <n>Gi|<n>Mi   memory limit of the test container (default 4Gi under gVisor, 6Gi on a native
                      class: whole ./internal/launcher runs measured). The request stays the run's
                      default memory, or <n> where that is less, unless --mem-request sets it. It is
                      raised, up to <n>, where the pod's memory limit would be more than twice its
                      memory request, which builds-bet refuses
  --mem-request <n>Gi|<n>Mi  memory request of the test container alone; the limit stays --mem or
                      its default. A request above that limit is refused (exit 64)
  --request-limits    for a run that measures time: each container's CPU request is its CPU limit
                      (the test container's --cpus plus --load, PostgreSQL's --postgres-cpus, NATS's
                      1, each toolchain copy's 2), the pod template gets the label
                      theorem.dev/cpu-qos: guaranteed, so the manager's build-cpu-burst keeps those
                      CPU requests, and the Job's kind is legion-remote-test-timed. Memory requests
                      stay as without it, so the pod is Guaranteed only where each memory request
                      already equals its limit, as at the default sizes. Not with --cpu-request or
                      --postgres-cpu-request (exit 64)
  --postgres-cpus <n>  PostgreSQL CPU request and limit, in positive whole CPUs
                      (default request 1, limit 2)
  --postgres-cpu-request <n>  PostgreSQL CPU request alone, in positive whole CPUs; the limit stays
                      --postgres-cpus or its default 2. A request above that limit is refused (exit 64)
  --postgres-mem <n>Gi|<n>Mi  PostgreSQL memory request and limit (default 10Gi, or 3Gi with
                      --postgres-data-disk). It holds PostgreSQL's own memory and the files of its
                      memory-backed volumes: pgshm (at most 1Gi) and, without --postgres-data-disk,
                      pgdata (at most 8Gi)
  --postgres-mem-request <n>Gi|<n>Mi  PostgreSQL memory request alone; the limit stays
                      --postgres-mem or its default (10Gi, or 3Gi with --postgres-data-disk). A
                      request above that limit is refused (exit 64)
  --postgres-data-disk <n>Gi|<n>Mi
                      disk-backed PostgreSQL data volume of that size; PostgreSQL's ephemeral-storage
                      request and limit are that size plus 1Gi, in Mi, the 1Gi for its writable layer
                      and logs, and its memory default is 3Gi (default: memory-backed 8Gi data
                      volume, counted in --postgres-mem, and ephemeral-storage request and limit 1Gi)
  --postgres-setting <name>=<value>
                      add -c <name>=<value>, as written, to PostgreSQL's command line, after its
                      defaults -c max_connections=<m> -c log_checkpoints=off
                      -c pg_textsearch.compress_segments=off, where <m> is the max_connections
                      of the ref's .github/scripts/postgres-service-settings.sh, the value CI's
                      Postgres services start with, or 1000 at a ref without that file (a file
                      with no one-line settings=(…) list naming max_connections=<digits> is
                      refused, exit 70). Repeat --postgres-setting for more settings, kept in
                      order. PostgreSQL takes the last value of a name, so max_connections=<n>
                      replaces <m> (default: no setting added). Before
                      --bun, a missing <name>=<value>, or one with no = or an empty <name>, is
                      refused (exit 64); after --bun the option is neither checked nor used
                      (see --bun)
  --work-disk <n>Gi|<n>Mi  work volume size and test container ephemeral-storage request and limit
                      (default 16Gi)
  --load <n>          stress-ng --cpu <n> beside the test, both pinned to the same <n> CPUs
                      (defaults to build-nosandbox-spot, or build-arm-spot with --arch arm64.
                      Also takes --class build-nosandbox or build-nosandbox-c4d.
                      gVisor does not enforce CPU affinity)
  --class <class>     build (default), build-long, build-long-ondemand, build-c4d,
                      build-nosandbox-spot, build-nosandbox, build-nosandbox-c4d;
                      build-arm-spot with --arch arm64 alone, where it is the default
  --arch <arch>       amd64 (default) or arm64. arm64 runs natively on build-arm-spot (Arm machines,
                      Spot) with the ref's oven/bun image, the jj of the ref's jj-aarch64 row, and
                      Node and gh for linux-arm64, each downloaded and held to its sha256. It refuses
                      --omp and --browser, which have no arm64 artifact, --one-shot, whose classes
                      are on demand, and any other --class
  --deadline <secs>   the Job's activeDeadlineSeconds (default 7200, or --timeout + 1800)
                      ceiling 43200 s, or 86400 s on build-nosandbox
  --tail <n>          lines of the log's tail to print (default 80)
  --title <text>      session title for the Job's annotation (default: read from the session)
  --owner <login>     the label owner: the Theorem member who answers for the run's cost (default:
                      theorem.person of OTEL_RESOURCE_ATTRIBUTES, the part before @theorem.dev;
                      sjawhar for sami@theorem.dev)
  --project <key>     the label project: the key of the Dispatch project whose work the run does
                      (default: LEGION_PROJECT). The Job and its pod carry
                      owner, project and lane: legion-remote-test. Each value starts with a
                      lower-case letter, holds only lower-case letters, digits, _ and -, ends in
                      a lower-case letter or a digit, and has 63 characters at most
  --namespace <name>  the namespace of the Job on the manager, and of each read and delete of the
                      Job, its Workload and its pods, on the manager and on the worker: builds
                      (default) or builds-<lower-case letters and digits>; any other value is
                      refused (exit 64). A LINUX pod passes --namespace builds-linux, the
                      namespace of its build Jobs. After --bun the option is neither checked nor
                      used (see --bun)
  --expect-secs <secs>  the run the Job states, in seconds, for its CPU-hours, memory-hours and
                      cost annotations (default: the go -timeout, or 20 minutes, plus 10 minutes,
                      never above the deadline); refused above the deadline
  --expected-tokens <n> the model tokens one run is expected to use: the Job's annotation
                      theorem.dev/expected-tokens; --model-gateway needs it
  --model-gateway     open the pod's route to the model gateway (pod label
                      builds.theorem.dev/model-gateway: "true"), name the worker dispatch, where
                      the gateway answers (pod annotation theorem.dev/cluster: dispatch), and
                      write /work/bin/model-token, which prints a fresh identity token for the
                      gateway on each call; needs --model-audience and --expected-tokens
  --model-audience <audience>  the audience of that token; only with --model-gateway
  --artifacts <dir>   at the pod's end, store <dir> (absolute, under /work) whole as
                      gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz, whatever the command's
                      exit; also writes /work/bin/rt-store, as --store-key does
  --store-key <key>   write /work/bin/rt-store and set RT_STORE=/work/bin/rt-store for the command:
                      `rt-store put <file> <name>`, `list <prefix>` and `get <name> <file>`, each
                      under gs://theorem-build-io/out/legion/scored/<key>/ (default <key>: the run's
                      id), with an access token of the pod's own account. With either option the
                      Job names the worker dispatch, in that bucket's region (pod annotation
                      theorem.dev/cluster: dispatch)
  --omp               install the Oh My Pi the commit pins, the omp row of .github/ci-tools.yaml
                      or, at a commit with no such row, .omp-pin, and set LEGION_TEST_OMP, as CI's
                      install-omp does at that commit; without it the tests that run the real Oh
                      My Pi skip.
                      A --go run with it also runs bun install --frozen-lockfile at the root first,
                      as the plugin tests that pack pi-envoy and pi-legion need
  --pr-base <branch>  run as CI's pull_request jobs do: the tree is --ref merged into <branch>'s tip
                      (actions/checkout's merge ref), and origin is a local stand-in for GitHub
                      that holds that merge commit and <branch>; gh 2.104.0 is installed, the pod
                      gets no GitHub token (cybermonklabs/legion is public, so the clone and the
                      fetch need none; a test that reads GitHub with a token, such as
                      check-pr-text.sh under --pr, runs in CI), and GITHUB_REPOSITORY,
                      GITHUB_EVENT_NAME=pull_request, GITHUB_EVENT_PATH and GITHUB_SHA (the merge
                      commit) are set; for .github/scripts that read GitHub with no token or fetch
                      GITHUB_SHA from origin, such as check-daemon-api-contract.sh and
                      edited-migrations-base.sh
  --pr <number>       with --pr-base: the pull request the run stands for. The event payload holds
                      its number and GITHUB_REF is refs/pull/<number>/merge, as in CI;
                      check-pr-text.sh reads that pull request from GitHub with a token, so it
                      runs in CI, not here
  --keep-job          leave the Job on the manager for the caller to delete, except when
                      --one-shot stops at a second pod. The exit code is the same as without it.
                      At the end, also at an early stop once the Job exists (exit 70, a signal),
                      one line on stderr names the Job and the delete to run:
                      legion-remote-test: kept job namespace=<ns> name=<job> manager=<cluster>
                      run=<run>; the caller deletes it with <command>
                      Kueue still deletes the worker's copy of the Job, with its pods and their
                      logs, when the Job ends
  --one-shot          at most one pod invokes the command, through a bucket claim gate.
                      Backoff 0, an on-demand class, exit 70 for a failed Job, a second pod read
                      or unknown pod-object evidence.
  --dry-run           build the Job and dry-run it on the manager theorem-multikueue; submit nothing
exit: the test command's own exit code, read from the log; 64 usage, 65 commit not reachable,
      70 the Job ended with no exit line (setup failure, OOM, deadline, eviction);
      with --one-shot also a failed Job, a second pod read or unknown pod-object evidence; with
      --bazel or --script also a run whose run record the runner could not make or store; or the
      tool stopped before or while it made the Job (for example a file it cannot read at the ref,
      a missing row of the ref's .github/ci-images.yaml, no credentials for the manager, or a Job
      the manager refuses);
      75 after it made the Job, the tool stopped for a cause that neither it nor its caller chose:
      an outside signal killed a child of the tool, or a command of the tool failed. A stop before
      the Job's end then keeps the Job whatever --keep-job says, and lines on stderr and in --out
      say so and name the reads of the Job's end and of its log. A command that exits 75 gives 75
      too: only those lines tell the two apart. SIGINT and SIGTERM are the caller's stop: the tool
      deletes the Job at once, as at its own stop, also while it follows the log, and ends by that
      signal
EOF
}

# ---------------------------------------------------------------- arguments
ref="" mode="" dir="" sh_cmd="" out="" cpus="" mem="" load=0 class="" deadline="" tail_n=80
title="" dry_run=0 keep_job=0 one_shot=0 class_given=0 go_p="" race=0 verbose=0 omp=0 browser=0 arch=amd64
second_ref="" input_specs="" input_names=()
pkgs=() bun_args=() go_flags=() bazel_label="" script_path="" script_args=()
go_only_flag_used="" user_skip="" pr_base="" pr_number=""
stated_secs="" expected_tokens="" model_gateway=0 model_audience=""
artifacts="" store_key="" store=0
owner="" owner_from="" project="" project_from=""
postgres_cpu_req=$PG_CPU_REQ postgres_cpus=$PG_CPU_LIM postgres_mem=$PG_MEM postgres_mem_given=0 work_disk=$DEFAULT_EPHEMERAL
postgres_data_medium=Memory postgres_data_limit=$PG_DATA_LIMIT postgres_ephemeral=1Gi postgres_settings=()
shared_job="" shared_run_file="" shared_run_uri="" shared_run_generation="" shared_run_sha256=""
shared_incompatible="" shared_record_attempted=0 shared_record_saved=0 shared_record_state=unknown shared_status=unknown shared_submitted_job=""
main_container="test"
# The request flags' values, "" where not given, and --request-limits, 0 where not given. They stay
# apart from the requests that --postgres-cpus and --postgres-mem set, so a request flag wins in
# whichever order the two come.
cpu_request="" mem_request="" postgres_cpu_request="" postgres_mem_request="" request_limits=0

set_mode() {
	[[ -z $mode ]] || die "$EX_USAGE" "give exactly one execution mode (got --$mode and --$1)"
	mode=$1
}
need() { (($2 >= 2)) || die "$EX_USAGE" "$1 needs a value"; }

while (($#)); do
	case $1 in
	--rendered-shared-job | --shared-run-file | --shared-run-uri | --shared-run-generation | --shared-run-sha256 | --out | --tail | --dry-run | --keep-job | -h | --help) ;;
	*) shared_incompatible=${shared_incompatible:-$1} ;;
	esac
	case $1 in
	--rendered-shared-job)
		set_mode shared
		need "$1" $#
		shared_job=$2
		shift 2
		;;
	--shared-run-file | --shared-run-uri | --shared-run-generation | --shared-run-sha256)
		need "$1" $#
		case $1 in
		--shared-run-file) shared_run_file=$2 ;;
		--shared-run-uri) shared_run_uri=$2 ;;
		--shared-run-generation) shared_run_generation=$2 ;;
		--shared-run-sha256) shared_run_sha256=$2 ;;
		esac
		shift 2
		;;
	--ref)
		need "$1" $#
		ref=$2
		shift 2
		;;
	--second-ref)
		need "$1" $#
		[[ $2 =~ ^[0-9a-f]{40}$ ]] || die "$EX_USAGE" "--second-ref must be a 40-hex lowercase commit id, got '$2'"
		second_ref=$2
		shift 2
		;;
	--input)
		need "$1" $#
		[[ $2 =~ ^([A-Za-z0-9._-]+)=([A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*)#([1-9][0-9]{0,18})@([0-9a-f]{64})$ ]] ||
			die "$EX_USAGE" "--input takes <name>=<object>#<generation>@<64 lowercase hex sha256>, got '$2'"
		input_name=${BASH_REMATCH[1]} input_object=${BASH_REMATCH[2]}
		[[ $input_name != . && $input_name != .. && /$input_object/ != */../* && /$input_object/ != */./* ]] ||
			die "$EX_USAGE" "--input names must not be . or .., and objects must not have . or .. segments, got '$2'"
		for prior in "${input_names[@]}"; do
			[[ $prior != "$input_name" ]] || die "$EX_USAGE" "--input repeats the name '$input_name'"
		done
		input_names+=("$input_name")
		input_specs+="${input_specs:+$'\n'}$2"
		shift 2
		;;
	--go)
		set_mode go
		need "$1" $#
		dir=$2
		shift 2
		while (($#)) && [[ $1 != -* ]]; do
			pkgs+=("$1")
			shift
		done
		;;
	--bun)
		set_mode bun
		need "$1" $#
		dir=$2
		shift 2
		bun_args=("$@")
		shift $#
		# --bun takes the rest of the line, so an option of this tool written after it would reach
		# bun, which ignores what it does not know: the run would lose it without a word.
		for a in "${bun_args[@]}"; do
			case $a in
			--rendered-shared-job | --shared-run-file | --shared-run-uri | --shared-run-generation | --shared-run-sha256)
				die "$EX_USAGE" "$a comes after --bun: put this tool's options before --bun"
				;;
			--ref | --second-ref | --input | --out | --cpus | --mem | --load | --class | --arch | --deadline | --tail | --title | --owner | --project | --omp | --pr-base | --pr | --dry-run | --keep-job | --one-shot | --go | --sh | --bazel | --script | --expect-secs | --expected-tokens | --model-gateway | --model-audience | --artifacts | --store-key | --cpu-request | --mem-request | --postgres-cpu-request | --postgres-mem-request | --request-limits)
				die "$EX_USAGE" "$a comes after --bun, which passes the rest of the line to bun: put this tool's options before --bun"
				;;
			# A line written before this tool took these seven as its own could pass them to bun.
			# Such a line still does, with a warning that names each one and none of its values.
			--postgres-cpus | --postgres-mem | --postgres-data-disk | --postgres-setting | --work-disk | --browser | --namespace)
				note "warning: $a comes after --bun, where an option of this tool is a usage error (exit 64). It is not refused here: it goes to bun with the rest of the line, and this run does not use it. Put this tool's options before --bun"
				;;
			esac
		done
		;;
	--sh)
		set_mode sh
		need "$1" $#
		sh_cmd=$2
		shift 2
		;;
	--bazel)
		set_mode bazel
		need "$1" $#
		bazel_label=$2
		shift 2
		;;
	--script)
		set_mode script
		need "$1" $#
		script_path=$2
		shift 2
		script_args=("$@")
		shift $#
		# --script takes the rest of the line, as --bun does, and the run record names each of its
		# words as an argument of the script: an option of this tool written there is refused.
		for a in "${script_args[@]}"; do
			case $a in
			--rendered-shared-job | --shared-run-file | --shared-run-uri | --shared-run-generation | --shared-run-sha256 | \
				--ref | --second-ref | --input | --out | --cpus | --mem | --load | --class | --arch | --deadline | --tail | --title | --owner | --project | --omp | --pr-base | --pr | --dry-run | --keep-job | --one-shot | --go | --bun | --sh | --bazel | --script | --expect-secs | --expected-tokens | --model-gateway | --model-audience | --artifacts | --store-key | --cpu-request | --mem-request | --postgres-cpu-request | --postgres-mem-request | --request-limits | \
				--postgres-cpus | --postgres-mem | --postgres-data-disk | --postgres-setting | --work-disk | --browser | --namespace)
				die "$EX_USAGE" "$a comes after --script, which passes the rest of the line to the script: put this tool's options before --script"
				;;
			esac
		done
		;;
	--run | --skip | --count | --timeout | --tags)
		need "$1" $#
		if [[ $1 == --skip ]]; then user_skip=$2; else go_flags+=("-${1#--}" "$2"); fi
		[[ $1 == --timeout ]] && go_timeout=$2
		go_only_flag_used=$1
		shift 2
		;;
	--race)
		race=1
		go_only_flag_used=$1
		shift
		;;
	-v)
		verbose=1
		go_only_flag_used=$1
		shift
		;;
	--p)
		need "$1" $#
		go_p=$2
		go_only_flag_used=$1
		shift 2
		;;
	--out)
		need "$1" $#
		out=$2
		shift 2
		;;
	--cpus)
		need "$1" $#
		cpus=$2
		shift 2
		;;
	--mem)
		need "$1" $#
		mem=$2
		shift 2
		;;
	--postgres-cpus)
		need "$1" $#
		postgres_cpu_req=$2 postgres_cpus=$2
		shift 2
		;;
	--postgres-mem)
		need "$1" $#
		postgres_mem=$2 postgres_mem_given=1
		shift 2
		;;
	--cpu-request)
		need "$1" $#
		cpu_request=$2
		shift 2
		;;
	--mem-request)
		need "$1" $#
		mem_request=$2
		shift 2
		;;
	--request-limits)
		request_limits=1
		shift
		;;
	--postgres-cpu-request)
		need "$1" $#
		postgres_cpu_request=$2
		shift 2
		;;
	--postgres-mem-request)
		need "$1" $#
		postgres_mem_request=$2
		shift 2
		;;
	--postgres-data-disk)
		need "$1" $#
		postgres_data_medium="" postgres_data_limit=$2
		shift 2
		;;
	--postgres-setting)
		need "$1" $#
		# One more -c of PostgreSQL, as written: PostgreSQL judges the name and the value.
		[[ $2 =~ ^[^=]+= ]] || die "$EX_USAGE" "--postgres-setting takes <name>=<value>, with a name before the first =, got '$2'"
		postgres_settings+=("$2")
		shift 2
		;;
	--work-disk)
		need "$1" $#
		work_disk=$2
		shift 2
		;;
	--load)
		need "$1" $#
		load=$2
		shift 2
		;;
	--class)
		need "$1" $#
		class=$2 class_given=1
		shift 2
		;;
	--arch)
		need "$1" $#
		arch=$2
		shift 2
		;;
	--deadline)
		need "$1" $#
		deadline=$2
		shift 2
		;;
	--tail)
		need "$1" $#
		tail_n=$2
		shift 2
		;;
	--title)
		need "$1" $#
		title=$2
		shift 2
		;;
	--owner)
		need "$1" $#
		owner=$2 owner_from=--owner
		shift 2
		;;
	--project)
		need "$1" $#
		project=$2 project_from=--project
		shift 2
		;;
	--omp)
		omp=1
		shift
		;;
	--browser)
		browser=1
		shift
		;;
	--pr-base)
		need "$1" $#
		pr_base=$2
		shift 2
		;;
	--pr)
		need "$1" $#
		pr_number=$2
		shift 2
		;;
	--dry-run)
		dry_run=1
		shift
		;;
	--keep-job)
		keep_job=1
		shift
		;;
	--one-shot)
		one_shot=1
		shift
		;;
	# --namespace and the three flags of the stated run and the model gateway check their values
	# here, so a flag whose value is missing (the next option taken as its value) is named, not the
	# word after it.
	--namespace)
		need "$1" $#
		[[ $2 =~ ^builds(-[a-z0-9]+)?$ ]] ||
			die "$EX_USAGE" "--namespace takes builds, or builds- followed by lower-case letters and digits, got '$2'"
		NS=$2
		shift 2
		;;
	--expect-secs)
		need "$1" $#
		[[ $2 =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--expect-secs takes a positive whole number of seconds, got '$2'"
		stated_secs=$2
		shift 2
		;;
	--expected-tokens)
		need "$1" $#
		[[ $2 =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--expected-tokens takes a positive whole number of tokens, got '$2'"
		expected_tokens=$2
		shift 2
		;;
	--model-gateway)
		model_gateway=1
		shift
		;;
	--model-audience)
		need "$1" $#
		# It goes into the metadata server's query string and into /work/bin/model-token as written.
		[[ $2 =~ ^[A-Za-z0-9][A-Za-z0-9._:/-]*$ ]] ||
			die "$EX_USAGE" "--model-audience takes a token audience of letters, digits and . _ : / -, got '$2'"
		model_audience=$2
		shift 2
		;;
	--artifacts | --store-key)
		[[ $STORE_FLAGS == on ]] || {
			usage >&2
			die "$EX_USAGE" "unknown argument: $1 (STORE_FLAGS is off in this runner)"
		}
		need "$1" $#
		if [[ $1 == --artifacts ]]; then
			# An absolute directory under /work, the pod's own volume, that tar and the log name as written.
			[[ $2 =~ ^/work/[A-Za-z0-9._/-]+$ && $2 != *..* && $2 != */ ]] ||
				die "$EX_USAGE" "--artifacts takes a directory under /work of letters, digits and . _ / -, with no .. and no trailing /, got '$2'"
			artifacts=$2
		else
			# It is one segment of every object name rt-store makes.
			[[ $2 =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ && ${#2} -le 200 ]] ||
				die "$EX_USAGE" "--store-key takes a key of letters, digits and . _ - (200 at most), starting with a letter or digit, got '$2'"
			store_key=$2
		fi
		store=1
		shift 2
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		if [[ $mode == go && $1 != -* ]]; then
			pkgs+=("$1")
			shift
			continue
		fi
		usage >&2
		die "$EX_USAGE" "unknown argument: $1"
		;;
	esac
done

if [[ $mode == shared ]]; then
	[[ -z $shared_incompatible ]] ||
		die "$EX_USAGE" "--rendered-shared-job refuses $shared_incompatible: the rendered Job owns its execution settings"
	[[ $tail_n =~ ^[0-9]+$ ]] || die "$EX_USAGE" "--tail takes a number of lines"
else
	[[ -z $shared_run_file && -z $shared_run_uri && -z $shared_run_generation && -z $shared_run_sha256 ]] ||
		die "$EX_USAGE" "--shared-run-* needs --rendered-shared-job"
[[ $ref =~ ^[0-9a-f]{40}$ ]] || die "$EX_USAGE" "--ref must be a 40-hex commit id, got '${ref}'"
[[ -n $mode ]] || {
	usage >&2
	die "$EX_USAGE" "give one of --go, --bun, --sh, --bazel, --script"
}
if [[ -n $go_only_flag_used && $mode != go ]]; then
	die "$EX_USAGE" "$go_only_flag_used passes through to go test and needs --go"
fi
case $mode in
go)
	[[ $dir =~ ^packages/[A-Za-z0-9._/-]+$ && $dir != *..* ]] ||
		die "$EX_USAGE" "--go takes a module directory under packages/ (packages/daemon, packages/envoy, packages/envoy/infra), got '$dir'"
	((${#pkgs[@]})) || die "$EX_USAGE" "--go $dir needs at least one package, such as ./internal/prompts"
	;;
bun)
	[[ -n $dir && $dir != /* && $dir != *..* ]] || die "$EX_USAGE" "--bun takes a directory relative to the repository root"
	;;
sh) [[ -n $sh_cmd ]] || die "$EX_USAGE" "--sh needs a command" ;;
bazel)
	# One exact label, which goes into a bazel query's set("<label>") and the run record as written.
	# Bazel reads ... in a package, and the targets all, all-targets and *, as patterns of several
	# targets; a record names one label, and the leg keeps the results of that label alone.
	if ! [[ $bazel_label =~ ^//([A-Za-z0-9._+-]+(/[A-Za-z0-9._+-]+)*)?:([A-Za-z0-9._+=,@~/-]+)$ ]] ||
		[[ $bazel_label == *...* || /${BASH_REMATCH[1]}/ == */./* || /${BASH_REMATCH[1]}/ == */../* ||
			/${BASH_REMATCH[3]}/ == */./* || /${BASH_REMATCH[3]}/ == */../* || ${BASH_REMATCH[3]} == all || ${BASH_REMATCH[3]} == all-targets ]]; then
		die "$EX_USAGE" "--bazel takes one exact Bazel label, //<package>:<target>, of letters, digits and . _ + - /, and also = , @ ~ in the target, with no ... and no . or .. part, and no target all, all-targets or *, which name several targets; got '$bazel_label'"
	fi
	[[ -z $artifacts ]] ||
		die "$EX_USAGE" "--bazel stores its own gs://$BUCKET/out/legion/<run>/artifacts.tar.gz, the leg of /work/out: give it without --artifacts"
	;;
script)
	[[ -n $script_path && "/$script_path/" != *//* && "/$script_path/" != */./* && "/$script_path/" != */../* ]] ||
		die "$EX_USAGE" "--script takes the path of a script relative to the repository root, with no empty, . or .. part, got '$script_path'"
	;;
esac
[[ -z $pr_base || ($pr_base =~ ^[A-Za-z0-9._/-]+$ && $pr_base != *..*) ]] || die "$EX_USAGE" "--pr-base takes a branch name, got '$pr_base'"
[[ -z $pr_number || $pr_number =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--pr takes a pull request number, got '$pr_number'"
[[ -z $pr_number || -n $pr_base ]] || die "$EX_USAGE" "--pr needs --pr-base: a pull request's event is that of a head merged into its base"
# The run record of --bazel and --script binds the --ref commit, which the pod checks out; with
# --pr-base the pod would run a merge commit of its own making instead.
if [[ -n $pr_base && ($mode == bazel || $mode == script) ]]; then
	die "$EX_USAGE" "--$mode runs at the --ref commit, which its run record names, and --pr-base runs a merge of it: give --$mode without --pr-base"
fi
if ((model_gateway)); then
	[[ -n $model_audience ]] || die "$EX_USAGE" "--model-gateway needs --model-audience <audience>, the audience of the gateway's identity token"
	# build-cost-and-size asks theorem.dev/expected-tokens of a Job whose pods may call the gateway.
	[[ -n $expected_tokens ]] ||
		die "$EX_USAGE" "--model-gateway needs --expected-tokens <n>: the cluster's build-cost-and-size asks theorem.dev/expected-tokens of a Job whose pods may call the model gateway"
elif [[ -n $model_audience ]]; then
	die "$EX_USAGE" "--model-audience '$model_audience' needs --model-gateway, which writes the token command that uses it"
fi
# --arch: the architecture of the pod's machine, images and downloaded tools. arm64 runs on the
# class build-arm-spot alone, and refuses an option whose artifact has no arm64 build, and
# --one-shot, which runs on an on-demand class: build-arm-spot, the default of an arm64 run, is
# Spot, and no on-demand class takes Arm machines.
[[ $arch == amd64 || $arch == arm64 ]] || die "$EX_USAGE" "--arch takes amd64 or arm64, got '$arch'"
if [[ $arch == arm64 ]]; then
	((omp == 0)) || die "$EX_USAGE" "--arch arm64 does not take --omp: the Oh My Pi that a ref pins is a linux-x64 archive"
	((browser == 0)) || die "$EX_USAGE" "--arch arm64 does not take --browser: the ref's browser image is built for linux/amd64 alone"
	((one_shot == 0)) || die "$EX_USAGE" "--arch arm64 does not take --one-shot: --one-shot runs on an on-demand class, and the one class of an arm64 run, build-arm-spot, is Spot"
	[[ -z $class || $class == build-arm-spot ]] || die "$EX_USAGE" "--arch arm64 runs on the class build-arm-spot alone, got --class $class"
elif [[ $class == build-arm-spot ]]; then
	die "$EX_USAGE" "--class build-arm-spot needs --arch arm64: its machines are Arm, and the images and tools of an amd64 run are not"
fi
# The labels owner and project of the Job and its pod, beside lane:
# legion-remote-test. An owner names a Theorem member, never a lane. Each value is checked here,
# before this script makes or asks anything.
if [[ -z $owner_from ]]; then
	person=""
	IFS=, read -ra otel_pairs <<<"${OTEL_RESOURCE_ATTRIBUTES:-}"
	for pair in "${otel_pairs[@]}"; do [[ $pair == theorem.person=* ]] && person=${pair#theorem.person=}; done
	case $person in
	sami@theorem.dev) owner=sjawhar ;;
	?*@theorem.dev) owner=${person%@theorem.dev} ;;
	*) die "$EX_USAGE" "give --owner <login>: theorem.person in OTEL_RESOURCE_ATTRIBUTES must be <login>@theorem.dev for the label owner, got '$person'" ;;
	esac
	owner_from="theorem.person in OTEL_RESOURCE_ATTRIBUTES"
fi
if [[ -z $project_from ]]; then
	project=${LEGION_PROJECT:-}
	[[ -n $project ]] || die "$EX_USAGE" "give --project <key>, the Dispatch project's key for the label project: LEGION_PROJECT is empty or unset"
	project_from=LEGION_PROJECT
fi
# label_value SOURCE NAME VALUE: refuse VALUE, the NAME from SOURCE, unless it is a label value.
label_value() { [[ $3 =~ ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$ ]] || die "$EX_USAGE" "$1 gives the $2 '$3', which is not a label value. A label value starts with a lower-case letter, holds only lower-case letters, digits, _ and -, ends in a lower-case letter or a digit, and has 63 characters at most (dispatch://INFRA-1033/spec, \"The label values\", and the Kubernetes rule for a label value, https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#syntax-and-character-set)"; }
label_value "$owner_from" owner "$owner"
[[ $owner != legion-remote-test ]] ||
	die "$EX_USAGE" "$owner_from gives the owner 'legion-remote-test', which is this runner's lane, the value of the label lane: an owner names a Theorem member (dispatch://INFRA-1033/spec, \"The label values\")"
label_value "$project_from" project "$project"
owner_labels=$(jq -nc --arg owner "$owner" --arg project "$project" '{owner: $owner, project: $project, lane: "legion-remote-test"}')
cpus=${cpus:-$DEFAULT_CPUS}
mem=${mem:-}
[[ $cpus =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--cpus takes a whole number of CPUs, got '$cpus'"
[[ -z $mem || $mem =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--mem takes <n>Gi or <n>Mi, got '$mem'"
[[ $postgres_cpus =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--postgres-cpus takes a whole number of CPUs, got '$postgres_cpus'"
# Without --postgres-mem, a disk-backed pgdata leaves pgshm alone in PostgreSQL's memory.
((postgres_mem_given)) || [[ -n $postgres_data_medium ]] || postgres_mem=$PG_MEM_DATA_DISK
[[ $postgres_mem =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--postgres-mem takes <n>Gi or <n>Mi, got '$postgres_mem'"
[[ -z $cpu_request || $cpu_request =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--cpu-request takes a whole number of CPUs, got '$cpu_request'"
[[ -z $mem_request || $mem_request =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--mem-request takes <n>Gi or <n>Mi, got '$mem_request'"
[[ -z $postgres_cpu_request || $postgres_cpu_request =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--postgres-cpu-request takes a whole number of CPUs, got '$postgres_cpu_request'"
[[ -z $postgres_mem_request || $postgres_mem_request =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--postgres-mem-request takes <n>Gi or <n>Mi, got '$postgres_mem_request'"
[[ $postgres_data_limit =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--postgres-data-disk takes <n>Gi or <n>Mi, got '$postgres_data_limit'"
# whole_above N M: whether the whole number N is above M. Neither has a leading zero, so the longer
# is the larger, and two of one length compare as strings, at any size.
whole_above() { ((${#1} > ${#2})) || { ((${#1} == ${#2})) && [[ $1 > $2 ]]; }; }
# mebibytes SIZE...: the sum of the SIZEs, each <n>Gi or <n>Mi, in whole Mi. python3 adds them
# exactly, at any size, where bash's integers would overflow; the cost's memory_gib, below, gives
# a fractional GiB instead.
mebibytes() {
	python3 -c '
import sys
if hasattr(sys, "set_int_max_str_digits"):
    sys.set_int_max_str_digits(0)  # where it has this limit, Python refuses over 4300 digits by default
print(sum(int(size[:-2]) * (1024 if size.endswith("Gi") else 1) for size in sys.argv[1:]))
' "$@"
}
# memory_default_request DEFAULT LIMIT PG_REQUEST PG_LIMIT NATS: the test container's memory request
# where no flag sets it: DEFAULT, raised to the least request that holds the pod's memory limit at
# most twice its memory request (the test container, PostgreSQL at PG_REQUEST and PG_LIMIT, and NATS
# at NATS for both), and held to LIMIT. The pod's init containers request their limits, so the
# regular containers and sidecars decide the ratio. It is written as LIMIT where it equals LIMIT, as
# DEFAULT where it equals DEFAULT, and otherwise in whole Gi or Mi.
memory_default_request() {
	python3 -c '
import sys
if hasattr(sys, "set_int_max_str_digits"):
    sys.set_int_max_str_digits(0)  # where it has this limit, Python refuses over 4300 digits by default
def mi(size):
    return int(size[:-2]) * (1024 if size.endswith("Gi") else 1)
default, limit = sys.argv[1], sys.argv[2]
d, m, pg_request, pg_limit, nats = (mi(size) for size in sys.argv[1:6])
floor = (m + pg_limit + nats + 1) // 2 - pg_request - nats
request = min(m, max(min(d, m), floor))
if request == m:
    print(limit)
elif request == d:
    print(default)
elif request % 1024 == 0:
    print("%dGi" % (request // 1024))
else:
    print("%dMi" % request)
' "$@"
}
# A disk-backed pgdata counts against the pod's ephemeral-storage limit, the sum of its containers'
# limits, so PostgreSQL's ephemeral-storage request and limit are the data size plus the 1Gi of its
# writable layer and logs.
if [[ -z $postgres_data_medium ]]; then
	postgres_ephemeral=$(mebibytes "$postgres_data_limit" 1Gi) ||
		die "$EX_INFRA" "python3 could not add 1Gi to the --postgres-data-disk size $postgres_data_limit"
	postgres_ephemeral+=Mi
fi
[[ $work_disk =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || die "$EX_USAGE" "--work-disk takes <n>Gi or <n>Mi, got '$work_disk'"
[[ $load =~ ^[0-9]+$ ]] || die "$EX_USAGE" "--load takes a whole number of stress-ng workers, got '$load'"
if ((browser && load > 0)); then
	die "$EX_USAGE" "--browser does not support --load: the pinned browser image does not supply stress-ng"
fi
[[ $tail_n =~ ^[0-9]+$ ]] || die "$EX_USAGE" "--tail takes a number of lines"
[[ -z $go_p || $go_p =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--p takes a whole number"

# A given --class is checked here; a class that the runner chooses under --one-shot is made on
# demand below, before the default.
if ((one_shot && class_given)) && [[ $class != build-long-ondemand && $class != build-nosandbox && $class != build-nosandbox-c4d ]]; then
	die "$EX_USAGE" "--one-shot takes --class build-long-ondemand, build-nosandbox or build-nosandbox-c4d, which run on demand, got '$class': a Spot node can be taken back mid-run, and a one-shot run is not run again"
fi
# The class: gVisor's sandbox accepts sched_setaffinity and does not enforce it (two stress-ng
# workers pinned to CPU 0 used 11.84 s of CPU in 6 s under gVisor, 6.00 s on the native class), so
# a pinned load runs on the native Spot class, where the kernel holds the pin. An --arch arm64 run
# takes build-arm-spot, its one class, which is native too: the class picks below do not run.
if [[ $arch == arm64 ]]; then
	class=${class:-build-arm-spot}
elif ((load > 0)); then
	class=${class:-build-nosandbox-spot}
	[[ $class == build-nosandbox-spot || $class == build-nosandbox || $class == build-nosandbox-c4d ]] ||
		die "$EX_USAGE" "--load needs a native class (build-nosandbox-spot, build-nosandbox or build-nosandbox-c4d): gVisor does not enforce CPU affinity, so the pin would not hold"
fi
# The packages whose tests need the native kernel, each with the reason, as "<module dir>|<package>
# [@<build tag>]|<reason>"; an entry with a tag holds only for a run that sets it (--tags). A --go
# run that names one, or a pattern that covers one (./..., ./internal/...), runs on
# build-nosandbox-spot when --class is not given, and says so.
NATIVE_PACKAGES=(
	"packages/envoy|internal/cipher/helper|gVisor has no SO_PEERPIDFD, which the helper's peer check reads"
	"packages/envoy|cmd/cipher|gVisor has no SO_PEERPIDFD, which the helper's peer check reads, nor a SigIgn line in /proc"
	"packages/envoy|cmd/cipher-helper|gVisor has no SO_PEERPIDFD, which the helper's peer check reads"
	"packages/envoy|cmd/dispatch@memory|gVisor has no /proc/<pid>/clear_refs, which the memory tests write to reset the server's peak memory"
)
native_for() { # $1 a module dir, $2 a go package pattern, $3 the run's build tags: the first listed package it covers
	local entry rest nd np nt reason p=${2#./}
	p=${p%/}
	for entry in "${NATIVE_PACKAGES[@]}"; do
		nd=${entry%%|*} rest=${entry#*|}
		np=${rest%%|*} reason=${rest#*|}
		[[ $nd == "$1" ]] || continue
		nt=""
		[[ $np == *@* ]] && nt=${np#*@} np=${np%@*}
		[[ -z $nt || ",${3//[ ,]/,}," == *",$nt,"* ]] || continue
		if [[ $p == "$np" || $p == "..." || ($p == */... && ($np == "${p%/...}" || $np == "${p%/...}"/*)) ]]; then
			echo "./$np${nt:+ with -tags $nt}: $reason"
			return 0
		fi
	done
	return 1
}
names_package() { # $1 a package of the --go module: whether a named package is it, or a pattern covers it
	local p
	for p in "${pkgs[@]}"; do
		p=${p#./}
		p=${p%/}
		if [[ $p == "$1" || $p == "..." || ($p == */... && ($1 == "${p%/...}" || $1 == "${p%/...}"/*)) ]]; then return 0; fi
	done
	return 1
}
# The tests one runtime of the pod cannot run, as "<gvisor|native>|<module dir>|<package>|<tests>|
# <the class that runs them, or ->|<reason>". A --go run skips those of its packages by name, with a
# line naming each and why, beside the tests that start a container, which the pod finds in the
# checkout itself (rt-skips.py below). A run whose --run names only tests of the gvisor rows that
# the native class runs, and that gives no --class, runs on that class instead of skipping them.
# CI runs them all. The pods keep the runtime's own AppArmor and seccomp confinement.
ENV_SKIPS=(
	"gvisor|packages/daemon|internal/daemon|TestATerminalAttemptIgnoresSIGTSTP,TestATerminalAttemptLeavesLaterChildrenSIGTTOUsDefault|build-nosandbox-spot|gVisor's /proc has no SigIgn; they pass with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/daemon|TestTheStoreLockOfACloneWaitsForTheClonesLockAcrossProcesses|build-nosandbox-spot|gVisor has no /proc/locks; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/launcher|TestTheDeleterAnswersARemovalItCannotMakeAsARefusal|-|gVisor reports the removal it refuses as made, and the native class has no role namespaces for it"
	"gvisor|packages/daemon|internal/workspace|TestTwoProvisionsOfOneCloneTakeTurns|build-nosandbox-spot|gVisor has no /proc/locks; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/workspace|TestALinkedJJIsRefusedBeforeTheInUseRecordIsReadOrWritten|build-nosandbox-spot|gVisor opens a .jj symlink that O_DIRECTORY with O_NOFOLLOW must refuse; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/workspace|TestALinkedJJIsRefusedBeforeTheCreationRecordIsReadOrWritten|build-nosandbox-spot|gVisor opens a .jj symlink that O_DIRECTORY with O_NOFOLLOW must refuse; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|cmd/legion|TestLegionGhLeavesAnIgnoredHangupIgnoredForGh|build-nosandbox-spot|gVisor's /proc has no SigIgn; it passes with --class build-nosandbox-spot"
	"gvisor|packages/envoy|internal/testnats|TestAServerThatLoggedAFatalErrorFailsItsStartEvenOnceReady|build-nosandbox-spot|gVisor lets the server's profiler bind the [::] port the test holds, so no fatal error is logged; it passes with --class build-nosandbox-spot"
	"gvisor|packages/envoy|testexec|TestAnExecutableWrittenWhileTheProcessForksRuns|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork test by design; it passes with --class build-nosandbox-spot"
	"gvisor|packages/envoy|programfile|TestAProgramWrittenWhileTheProcessForksRuns,TestAProgramAppendedToWhileTheProcessForksRuns|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork tests by design; they pass with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/workspace|TestTheProvisioningHelperRunsWhileTheProcessForks|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork test by design; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/runtime/workerbin|TestTheScriptsInstallWritesRunWhileTheProcessForks|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork test by design; it passes with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/leakguard|TestAServedCheckInstalledWhileTheProcessForksRuns,TestAPrivateCopyMadeWhileTheProcessForksRuns|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork tests by design; they pass with --class build-nosandbox-spot"
	"gvisor|packages/daemon|internal/launcher|TestAProgramCopiedIntoARolesConfigHomeWhileTheProcessForksRuns|build-nosandbox-spot|gVisor runs a program held open for writing rather than refuse it with ETXTBSY, so testexec.RunsBeside fails the fork test by design; it passes with --class build-nosandbox-spot"
	"native|packages/daemon|internal/launcher|TestARemovalThatFailsDeepInATreeAnswersABoundedError|build|the native node's AppArmor profile refuses a path of more than about 8 KB, and the test's chain is 100 KB deep"
	"native|packages/daemon|internal/rolefile|TestRemoveTreeOfADeepTreeHoldsItsMemoryBound|build|the native node's AppArmor profile refuses a path of more than about 8 KB, which the test's tree passes at level 4061"
)
if [[ -z $class && $mode == go ]]; then
	run_tags=""
	for ((i = 0; i < ${#go_flags[@]}; i += 2)); do [[ ${go_flags[i]} == -tags ]] && run_tags=${go_flags[i + 1]}; done
	for p in "${pkgs[@]}"; do
		if why=$(native_for "$dir" "$p" "$run_tags"); then
			class=build-nosandbox-spot
			note "class build-nosandbox-spot, picked for $why"
			break
		fi
	done
fi
# A --run of the form ^Name$ or ^(Name|Name)$ whose every name is a gvisor row's test the native
# class runs: that class, rather than a gVisor run that skips all it was asked for.
run_re=""
for ((i = 0; i < ${#go_flags[@]}; i += 2)); do [[ ${go_flags[i]} == -run ]] && run_re=${go_flags[i + 1]}; done
if [[ -z $class && $mode == go && $load == 0 && $run_re =~ ^\^\(?([A-Za-z0-9_|]+)\)?\$$ ]]; then
	IFS='|' read -r -a asked <<<"${BASH_REMATCH[1]}"
	native_ok=" "
	for entry in "${ENV_SKIPS[@]}"; do
		IFS='|' read -r e_runtime e_dir e_pkg e_tests e_alt e_reason <<<"$entry"
		[[ $e_runtime == gvisor && $e_dir == "$dir" && $e_alt == build-nosandbox-spot ]] && native_ok+="${e_tests//,/ } "
	done
	all=1
	for t in "${asked[@]}"; do [[ $native_ok == *" $t "* ]] || all=0; done
	if ((all && ${#asked[@]})); then
		class=build-nosandbox-spot
		note "class build-nosandbox-spot, picked because --run names only tests gVisor cannot run: ${asked[*]}"
	fi
fi
# --bazel without --class: the native class. Under gVisor each sandboxed action that gets a network
# namespace of its own fails ("ioctl": Inappropriate ioctl for device), and Legion's .bazelrc gives
# such a namespace to every action that is not tagged requires-network (Legion's
# docs/testing/running-tests-with-bazel.md).
if [[ -z $class && $mode == bazel ]]; then
	class=build-nosandbox-spot
	note "class build-nosandbox-spot, picked for --bazel: under gVisor, a Bazel action that gets a network namespace of its own fails"
fi
# The runner's own choice under --one-shot: the on-demand class of the same runtime.
if ((one_shot)); then
	case $class in
	"") class=build-long-ondemand ;;
	build-nosandbox-spot)
		class=build-nosandbox
		note "--one-shot: class build-nosandbox, the on-demand native class, in place of build-nosandbox-spot"
		;;
	esac
fi
class=${class:-build}
case $class in
build | build-long | build-long-ondemand | build-c4d) runtime=gvisor ;;
build-nosandbox-spot | build-nosandbox | build-nosandbox-c4d | build-arm-spot) runtime="" ;;
*) die "$EX_USAGE" "--class takes build, build-long, build-long-ondemand, build-c4d, build-nosandbox-spot, build-nosandbox or build-nosandbox-c4d, got '$class'" ;;
esac
# The run's default memory: the memory limit without --mem, and the base of the default request.
mem_default=$DEFAULT_MEM
[[ -z $runtime ]] && mem_default=$DEFAULT_MEM_NATIVE
[[ $mode == go && $dir == packages/envoy/infra ]] && mem_default=$DEFAULT_MEM_INFRA
[[ $mode == go && $dir == packages/envoy ]] && names_package internal/dispatch/api && mem_default=$DEFAULT_MEM_DISPATCH_API
[[ $mode == bazel ]] && mem_default=$DEFAULT_MEM_BAZEL
mem=${mem:-$mem_default}
test_cpus=$((cpus + load))
# Each request, settled once after every option: the request flag where it is given. Else
# --request-limits requests each container's CPU limit, and a load run the test container's, since
# its load uses it. Else --cpus and --mem set the limits alone, and each request is the measured
# default held to its limit; on a native class the test container's CPU request is its limit less
# PostgreSQL's request and NATS's quarter CPU, in whole CPUs, so the pod requests the CPU it may
# use and a neighbour on its node cannot hold it below that. The memory request is also raised
# where the pod's memory limit would be more than twice its memory request: in builds-bet the
# LimitRange refuses such a pod, and the manager's dry run does not show that refusal
# (legion-remote-test.md, "Requests below the limits").
if ((request_limits)) && [[ -n $cpu_request || -n $postgres_cpu_request ]]; then
	die "$EX_USAGE" "--request-limits sets each container's CPU request to its CPU limit: give it without --cpu-request and --postgres-cpu-request"
fi
postgres_cpu_req=${postgres_cpu_request:-$postgres_cpu_req}
if [[ -n $cpu_request ]]; then
	cpu_req=$cpu_request
elif ((request_limits || load > 0)) || whole_above "$DEFAULT_CPU_REQUEST" "$test_cpus"; then
	cpu_req=$test_cpus
elif [[ -z $runtime ]]; then
	cpu_req=$((test_cpus - postgres_cpu_req - 1))
	((cpu_req >= DEFAULT_CPU_REQUEST)) || cpu_req=$DEFAULT_CPU_REQUEST
else
	cpu_req=$DEFAULT_CPU_REQUEST
fi
# NATS's CPU request in the Job and in CPUs for the stated cost, and the toolchain copies'.
nats_cpu_req=$NATS_CPU_REQ nats_cpus=0.25 toolchain_cpu_req=1
if ((request_limits)); then
	postgres_cpu_req=$postgres_cpus nats_cpu_req=$NATS_CPU_LIM nats_cpus=$NATS_CPU_LIM toolchain_cpu_req=2
fi
postgres_mem_req=${postgres_mem_request:-$postgres_mem}
if [[ -n $mem_request ]]; then
	mem_req=$mem_request
else
	mem_req=$(memory_default_request "$mem_default" "$mem" "$postgres_mem_req" "$postgres_mem" "$NATS_MEM") ||
		die "$EX_INFRA" "python3 could not read the default memory request $mem_default, the limit $mem and PostgreSQL's and NATS's memory in Mi"
fi
# Kubernetes refuses a container whose request is above its limit, but the manager's dry run says
# so only after the runner's first calls, as exit 70. So each request flag is held to its own limit
# here, before any call.
# memory_above REQUEST LIMIT: whether the memory REQUEST is above LIMIT, each <n>Gi or <n>Mi.
memory_above() {
	local request limit
	request=$(mebibytes "$1") && limit=$(mebibytes "$2") ||
		die "$EX_INFRA" "python3 could not read the memory request $1 and the limit $2 in Mi"
	whole_above "$request" "$limit"
}
if [[ -n $cpu_request ]] && whole_above "$cpu_req" "$test_cpus"; then
	die "$EX_USAGE" "--cpu-request $cpu_req is above the test container's CPU limit, $test_cpus (--cpus, plus --load): give a request at most its limit"
fi
if [[ -n $mem_request ]] && memory_above "$mem_req" "$mem"; then
	die "$EX_USAGE" "--mem-request $mem_req is above the test container's memory limit, $mem (--mem or its default): give a request at most its limit"
fi
if [[ -n $postgres_cpu_request ]] && whole_above "$postgres_cpu_req" "$postgres_cpus"; then
	die "$EX_USAGE" "--postgres-cpu-request $postgres_cpu_req is above PostgreSQL's CPU limit, $postgres_cpus (--postgres-cpus or its default): give a request at most its limit"
fi
if [[ -n $postgres_mem_request ]] && memory_above "$postgres_mem_req" "$postgres_mem"; then
	die "$EX_USAGE" "--postgres-mem-request $postgres_mem_req is above PostgreSQL's memory limit, $postgres_mem (--postgres-mem or its default): give a request at most its limit"
fi
env_skips=""
for entry in "${ENV_SKIPS[@]}"; do
	IFS='|' read -r e_runtime e_dir e_pkg e_tests e_alt e_reason <<<"$entry"
	[[ $e_runtime == "${runtime:-native}" && $e_dir == "$dir" ]] && env_skips+="$e_pkg|$e_tests|$e_reason"$'\n'
done

# The deadline: a go -timeout bounds the test; 30 minutes cover the pod's start and setup.
duration_secs() { # 90s, 20m, 2h, 1h30m -> seconds
	local d=$1 total=0 n unit
	[[ $d =~ ^([0-9]+[hms])+$ ]] || return 1
	while [[ $d =~ ^([0-9]+)([hms])(.*)$ ]]; do
		n=${BASH_REMATCH[1]} unit=${BASH_REMATCH[2]} d=${BASH_REMATCH[3]}
		case $unit in h) total=$((total + n * 3600)) ;; m) total=$((total + n * 60)) ;; s) total=$((total + n)) ;; esac
	done
	echo "$total"
}
go_timeout_secs=""
if [[ -n ${go_timeout:-} ]]; then
	go_timeout_secs=$(duration_secs "$go_timeout") || die "$EX_USAGE" "--timeout takes a Go duration such as 20m or 2h, got '$go_timeout'"
fi
if [[ -z $deadline ]]; then
	deadline=7200
	if [[ -n $go_timeout_secs ]] && ((go_timeout_secs + 1800 > deadline)); then deadline=$((go_timeout_secs + 1800)); fi
fi
[[ $deadline =~ ^[1-9][0-9]*$ ]] || die "$EX_USAGE" "--deadline takes seconds"
max_deadline=43200
[[ $class == build-nosandbox ]] && max_deadline=86400
((deadline <= max_deadline)) || die "$EX_USAGE" "--deadline $deadline is above the $class ceiling of $max_deadline s"
# The stated run is one run of the Job, which its deadline ends: no longer than the deadline.
if [[ -n $stated_secs ]] && whole_above "$stated_secs" "$deadline"; then
	die "$EX_USAGE" "--expect-secs $stated_secs is above the Job's deadline of $deadline s: give --deadline $stated_secs or more, or a shorter --expect-secs"
fi

fi

# ---------------------------------------------------------------- the command the pod runs
q() { (($# == 0)) || printf '%q ' "$@"; } # shell-quoted words; nothing for no words (printf alone prints '')
case $mode in
go)
	flags=()
	((verbose)) && flags+=(-v)
	((race)) && flags+=(-race)
	flags+=("${go_flags[@]}")
	build_flags=()
	((race)) && build_flags+=(-race)
	for ((i = 0; i < ${#go_flags[@]}; i += 2)); do
		[[ ${go_flags[i]} == -tags ]] && build_flags+=(-tags "${go_flags[i + 1]}")
	done
	# The daemon's NATS tests share the pod's one nats-server, and testnats resets it for one test
	# binary at a time (packages/daemon/internal/testnats/nats.go, README "Development"), so several
	# daemon packages run with -p 1, after a parallel build that leaves the compile cache warm.
	multi=0
	((${#pkgs[@]} > 1)) && multi=1
	for p in "${pkgs[@]}"; do [[ $p == *...* ]] && multi=1; done
	warm=""
	if [[ -z $go_p && $dir == packages/daemon && $multi == 1 ]]; then
		go_p=1
		warm="echo 'legion-remote-test: building the test binaries in parallel before the -p 1 run'; go test -exec /bin/true $(q "${build_flags[@]}")$(q "${pkgs[@]}")>/dev/null 2>&1 || true; "
	fi
	[[ -n $go_p ]] && flags+=(-p "$go_p")
	rt_dir=$dir
	# The modules that the named packages and their tests import, fetched first and quietly, so the
	# log holds the test's lines and not go test's `go: downloading` lines. Only those: the
	# `go mod download` this replaced fetched every module of go.work's graph, both modules' 557,
	# for every run. A test that runs go on a package the run does not name (`go build
	# ./cmd/legion`, `go list ./...`) fetches what that needs itself, from the same proxy. The exit
	# is not read, as the download's was not: go test names the fault. The way back:
	# legion-remote-test.md, "The module fetch".
	modules="go list -e -deps -test $(q "${build_flags[@]}")$(q "${pkgs[@]}")>/dev/null 2>&1; "
	# Then rt-skips.py names the tests the pod cannot run and joins them to the caller's --skip.
	tags=""
	for ((i = 0; i < ${#go_flags[@]}; i += 2)); do [[ ${go_flags[i]} == -tags ]] && tags=${go_flags[i + 1]}; done
	# With --omp, the Oh My Pi tests that load the real plugins pack them with `bun pm pack`, which
	# needs the workspace installed, as CI's plugin-pack job installs it.
	bun_first=""
	((omp)) && bun_first="(cd \"\$RT_ROOT\" && bun install --frozen-lockfile) >/work/tmp/bun-install.log 2>&1 || { tail -n 20 /work/tmp/bun-install.log; echo 'legion-remote-test: bun install --frozen-lockfile failed'; exit 3; }; "
	rt_cmd="[ -f go.mod ] || { echo 'legion-remote-test: $dir holds no go.mod at this commit'; exit 2; }; ${bun_first}${modules}RT_SKIP=\$(RT_GO_TAGS=$(q "$tags")python3 /work/rt-skips.py $(q "${pkgs[@]}")) || exit 3; ${warm}go test $(q "${flags[@]}")\${RT_SKIP:+-skip \"\$RT_SKIP\"} $(q "${pkgs[@]}")"
	;;
bun)
	rt_dir=$dir
	if [[ ${bun_args[0]:-} == run || ${bun_args[0]:-} == test ]]; then
		bun_cmd="bun $(q "${bun_args[@]}")"
	else
		bun_cmd="bun test $(q "${bun_args[@]}")"
	fi
	rt_cmd="(cd \"\$RT_ROOT\" && bun install --frozen-lockfile) && $bun_cmd"
	;;
sh)
	rt_dir=.
	rt_cmd=$sh_cmd
	;;
bazel)
	rt_dir=.
	# bazel test's options, in the order the run record names them. Bazel records them in the build
	# event file's explicit command line as given, but --nocache_test_results as
	# --cache_test_results=0, so no other option goes on that command line. First the label itself
	# must be one test rule, as bazel query --output=label_kind gives it: a test_suite or an alias
	# runs other targets, whose results the leg, which keeps the label's own, would not hold. Else
	# the command writes why to /work/rt-bazel/refused and runs no bazel test. The second query is
	# the go_tests rule of Legion's .github/scripts/ci-leg.sh for the one label: whether it is a Go
	# test, as CI decides it, for the leg's Go ledger. Its answer and bazel test's own exit go to
	# /work/rt-bazel, where the pod reads them after the command (bazel_leg).
	bazel_flags=(--config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$ref"
		--build_event_json_file=/work/out/ordinary/bep.json --nobuild_event_json_file_path_conversion)
	bazel_query="let p = set(\"$bazel_label\") in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))"
	rt_cmd="q=0; bazel query --output=label_kind $(q "$bazel_label")>/work/rt-bazel/kind || q=\$?; case \"\$q:\$(cat /work/rt-bazel/kind)\" in 0:*_test\\ rule\\ $(q "$bazel_label")) ;; *) echo \"$bazel_label is no test rule: bazel query --output=label_kind exited \$q and printed '\$(head -c 300 /work/rt-bazel/kind)'\" >/work/rt-bazel/refused; echo \"legion-remote-test: --bazel: \$(cat /work/rt-bazel/refused)\"; exit 2 ;; esac; "
	rt_cmd+="q=0; bazel query --output=streamed_jsonproto --noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=data,tags $(q "$bazel_query")>/work/rt-bazel/query || q=\$?; echo \"\$q\" >/work/rt-bazel/query.rc; t=0; bazel test $(q "${bazel_flags[@]}" "$bazel_label")|| t=\$?; echo \"\$t\" >/work/rt-bazel/test.rc; bazel shutdown; exit \"\$t\""
	;;
script)
	rt_dir=.
	# exec, so the command's exit is the script's own. The pod gives it /dev/null as standard input
	# and one log for its standard output and error.
	rt_cmd="exec ./$(q "$script_path" "${script_args[@]}")"
	;;
esac

# ---------------------------------------------------------------- the ref and its images
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-remote-test.XXXXXX")
# job_ended: the runner read the Job's end. exit_chosen: the runner (die, its last exit) or its
# caller (SIGINT, SIGTERM) chose this exit; caller_signal is the caller's signal, which the runner
# ends by. late_signal: the first caller signal that came while cleanup ran. pods_required: the Job
# of a one-shot run exists, so cleanup stores the last object of each watched pod (watched_store);
# job_gone leaves it set. end_code: the exit that die or the run's own end chose; any other end
# leaves it empty. evidence and evidence_why: what watched_store stored. follow: the log follow
# that runs in the background (follow_reap), which cleanup ends with every other child that runs.
# bound: the test_run or script_run of a --bazel or --script run's record (bound_record), and
# record_stored: 1 once run_record stored a one-shot run's record.
job="" watch="" follow="" job_ended=0 exit_chosen=0 caller_signal="" late_signal=""
pods_required=0 end_code="" evidence=unknown evidence_why="" bound="" record_stored=0
# The read of the Job's end: its conditions whose status is True, as "Type:Reason " pairs.
readonly END_JSONPATH='{range .status.conditions[?(@.status=="True")]}{.type}{":"}{.reason}{" "}{end}'
readonly RECORD_HAZARD_RE='DeadlineExceeded|DisruptionTarget|Evict|Delet'
# Event indices order the caller's reads and decisions. UTC values never decide that order.
record_event() {
	record_index=$((record_index + 1))
	record_at=$(date -u +%FT%TZ) || record_at=unknown
	printf -v record_stamp '{"at":"%s","event_index":%d}' "$record_at" "$record_index"
}
record_terminal() {
	[[ $terminal_observed != '"unknown"' ]] || terminal_observed=$record_stamp
}
record_decision() {
	(( ${pods_required:-0} )) || return 0
	record_event
	decision_out_size=$(wc -c <"$out" 2>/dev/null) || decision_out_size=0
	decision_object=$held_object decision_read=$held_read decision_worker=${worker:-unknown}
	stop_decision=$(jq -nc --arg kind "$1" --arg code "${2:-unknown}" --arg reason "${3:-unknown}" --argjson time "$record_stamp" '
		{kind: $kind, code: (if $code == "unknown" then $code else ($code | tonumber) end), reason: $reason} + $time') ||
		stop_decision='"unknown"'
}
# record_hazard_add JSON: one p2 fact, with the current read's event. Its effect is "fails" for a
# hazard seen before the terminal phase, or "unknown" where the watch cannot order the two. An equal
# earlier entry stays as it was, so each fact keeps the read that first saw it.
record_hazard_add() {
	record_hazards=$(jq -c --argjson entry "$1" --argjson read_at "$record_stamp" '
		if any(.[]; del(.read_at) == $entry) then . else . + [$entry + {read_at: $read_at}] end' <<<"$record_hazards")
}
record_conditions() {
	((one_shot)) || return 0
	record_event
	conditions_values=$1 conditions_ok=$2 conditions_read_at=$record_stamp
	if [[ $2 == 1 ]]; then
		if [[ $1 =~ $RECORD_HAZARD_RE ]]; then
			record_hazard_add "$(jq -nc --arg values "$1" '{kind: "job_condition", effect: "fails", values: ($values | [splits("[[:space:]]+") | select(length > 0)])}')"
		fi
		if [[ $1 == *Complete:* || $1 == *Failed:* ]]; then record_terminal; fi
	fi
}
record_read_pods() {
	held_object='null' held_read='"unknown"' record_pods='[]'
	[[ -n $worker && -f $work/pods-$worker.watch ]] || return 0
	# Keep the complete prefix from one read, including hazards absent from a later object.
	jq -c . "$work/pods-$worker.watch" >"$work/record-watch.json" 2>/dev/null || :
	record_pods=$(latest_pods <"$work/record-watch.json") || return 0
	record_event
	held_read=$record_stamp
	held_object=$(jq -c --arg pod "$command_pod" '
		if $pod != "" then map(select(.metadata.name == $pod)) else . end |
		if length == 1 then .[0] else null end' <<<"$record_pods")
	[[ $held_object != null ]] || held_read='"unknown"'
	# A pod's objects arrive in watch order. A terminal status reason that names a hazard ended the pod.
	# A deletion or disruption counts only before that pod uid's first terminal object without it:
	# seen before any terminal object it fails p2, seen first on a terminal object its order is
	# unknown, and after a clean terminal object it is no hazard (Kueue deletes the worker's pods
	# seconds after the Job completes).
	record_hazards=$(jq -sc --arg hazard "$RECORD_HAZARD_RE" --argjson read_at "$record_stamp" --argjson previous "$record_hazards" '
		reduce .[] as $o ({entries: $previous, clean: {}};
			($o.metadata.uid // "unknown") as $uid |
			(($o.status.phase // "") as $p | $p == "Succeeded" or $p == "Failed") as $terminal |
			($o.metadata.deletionTimestamp != null) as $deleted |
			any($o.status.conditions[]?; .type == "DisruptionTarget" and .status == "True") as $disrupted |
			(($o.status.reason // "") | test($hazard)) as $reasoned |
			(if ($deleted or $disrupted or $reasoned) | not then null
			 elif ($terminal | not) or $reasoned then "fails"
			 elif .clean[$uid] then null
			 else "unknown" end) as $effect |
			(if $terminal and (($deleted or $disrupted) | not) then .clean[$uid] = true else . end) |
			if $effect == null then . else
				({kind:"watched_object", effect:$effect, name:$o.metadata.name, uid:$uid,
				  resourceVersion:($o.metadata.resourceVersion // "unknown"), phase:($o.status.phase // "unknown"),
				  reason:($o.status.reason // "unknown"), deletion_observed:$deleted, disruption_target:$disrupted}) as $entry |
				.entries |= (if any(.[]; del(.read_at) == $entry) then . else . + [$entry + {read_at: $read_at}] end)
			end) | .entries' "$work/record-watch.json")
	if jq -e 'any(.[]; .status.phase == "Succeeded" or .status.phase == "Failed")' <<<"$record_pods" >/dev/null; then record_terminal; fi
}
record_init() {
	local script_dir prefix commit blob own_blob
	record_index=0 record_stamp='"unknown"' terminal_observed='"unknown"'
	held_object=null held_read='"unknown"' decision_object=null decision_read='"unknown"' decision_worker=unknown
	stop_decision='"unknown"' decision_out_size=""
	conditions_values="" conditions_ok=0 conditions_read_at='"unknown"'
	held_receipt='"unknown"' image_object=null command_pod="" command_worker="" record_hazards='[]'
	watched_token="" watched_token_read=0
	script_commit=unknown
	if cat "/proc/$$/fd/255" >"$work/runner-script" && script_sum=$(sha256sum "$work/runner-script"); then
		script_sum=${script_sum%% *}
	else
		script_sum=unknown
	fi
	script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P) || return 0
	if commit=$(git -C "$script_dir" rev-parse HEAD 2>/dev/null) &&
		prefix=$(git -C "$script_dir" rev-parse --show-prefix 2>/dev/null) &&
		blob=$(git -C "$script_dir" rev-parse "HEAD:$prefix${BASH_SOURCE[0]##*/}" 2>/dev/null) &&
		own_blob=$(git -C "$script_dir" hash-object "$work/runner-script" 2>/dev/null) && [[ $blob == "$own_blob" ]]; then
		script_commit=$commit
	fi
}
run_record() {
	local record name state conditions_record p1=unknown p2=unknown p3=unknown whole=unknown shell_codes="" exit_codes="" inputs_record
	conditions_record=$(jq -nc --arg values "$conditions_values" --arg ok "$conditions_ok" --argjson read_at "$conditions_read_at" '
		{values: (if $ok == "1" then ($values | [splits("[[:space:]]+") | select(length > 0)]) else "unknown" end), read_at: $read_at}')
	state=$(jq -c '
		[.status.containerStatuses[]? | select(.name == "test")] as $cs |
		if . == null or ($cs | length) > 1 then {kind:"unknown", exitCode:"unknown"}
		elif ($cs | length) == 0 then {kind:"none", exitCode:"unknown"}
		else $cs[0].state // {} |
			if (keys | length) > 1 then {kind:"unknown", exitCode:"unknown"}
			elif has("terminated") then {kind:"terminated", exitCode:(.terminated.exitCode // "unknown")}
			elif has("running") then {kind:"running", exitCode:"unknown"}
			elif has("waiting") then {kind:"waiting", exitCode:"unknown"}
			else {kind:"none", exitCode:"unknown"} end end' <<<"$decision_object")
	read -r shell_codes exit_codes < <(head -c "$decision_out_size" "$out" 2>/dev/null |
		jq -nRr 'reduce inputs as $line ({shell: [], exit: []};
			.shell += [$line | capture("the test command exited (?<rc>[0-9]+)$") | .rc | tonumber] |
			.exit += [$line | capture("^LEGION_REMOTE_TEST_EXIT=(?<rc>[0-9]+)$") | .rc | tonumber]) |
			"\(.shell | tojson) \(.exit | tojson)"') || :
	shell_codes=${shell_codes:-'[]'} exit_codes=${exit_codes:-'[]'}
	inputs_record=$(head -c "$decision_out_size" "$out" 2>/dev/null | jq -nRc --arg specs "$input_specs" '
		[inputs | capture("^legion-remote-test: \\S+ \\+[0-9]+s input (?<name>\\S+) object (?<object>\\S+) generation (?<generation>[0-9]+) size (?<size>[0-9]+) sha256 (?<sha256>[0-9a-f]{64})$")] as $seen |
		[$specs | splits("\n") | capture("^(?<name>[^=]+)=(?<object>[^#]+)#(?<generation>[0-9]+)@(?<sha256>[0-9a-f]{64})$")] |
		map(. as $pin | $pin + {read: ([$seen[] | select(.name == $pin.name and .object == $pin.object and
			.generation == $pin.generation and .sha256 == $pin.sha256) | {size: (.size | tonumber)}] |
			if length == 1 then .[0] else "unknown" end)})') || inputs_record='"unknown"'
	if jq -ne --argjson shell "$shell_codes" --argjson exit "$exit_codes" '
		($shell | length) == 1 and ($exit | length) == 1' >/dev/null; then
		p1=fails
		if jq -ne --argjson shell "$shell_codes" --argjson exit "$exit_codes" \
			'$shell[0] == $exit[0]' >/dev/null; then p1=holds; fi
	fi
	if jq -e 'any(.[]; .effect == "fails")' <<<"$record_hazards" >/dev/null; then
		p2=fails
	elif [[ $record_hazards != '[]' ]]; then
		p2=unknown
	elif [[ $terminal_observed != '"unknown"' && $held_receipt != '"unknown"' ]] &&
		[[ $conditions_ok == 1 ]]; then
		p2=holds
	fi
	if [[ $stop_decision != '"unknown"' ]]; then
		if [[ $terminal_observed != '"unknown"' ]]; then
			if jq -ne --argjson terminal "$terminal_observed" --argjson decision "$stop_decision" '$terminal.event_index < $decision.event_index' >/dev/null; then p3=holds; else p3=fails; fi
		elif jq -e '.kind == "die"' <<<"$stop_decision" >/dev/null &&
			jq -e '.kind == "running" or .kind == "waiting"' <<<"$state" >/dev/null; then
			p3=fails
		fi
	fi
	if [[ $p1 == holds && $p2 == holds && $p3 == holds && $held_receipt != '"unknown"' ]] &&
		jq -ne --argjson held "$decision_object" --argjson state "$state" --argjson stop "$stop_decision" '
			$stop.kind == "none" and $state.kind == "terminated" and ($state.exitCode | type) == "number" and
			$held.metadata.name != null and $held.metadata.uid != null and $held.metadata.resourceVersion != null' >/dev/null; then
		whole=p1_p3_hold_p4_for_consumer
	fi
	record=$(jq -nc --arg sum "$script_sum" --arg commit "$script_commit" --slurpfile job "$work/job.json" \
		--argjson pod "$image_object" --argjson held "$decision_object" --argjson state "$state" --argjson read_at "$decision_read" \
		--argjson receipt "$held_receipt" --argjson decision "$stop_decision" --argjson terminal "$terminal_observed" \
		--argjson conditions "$conditions_record" --argjson shell "$shell_codes" --argjson exits "$exit_codes" \
		--argjson hazards "$record_hazards" --argjson inputs "$inputs_record" --arg worker "$decision_worker" \
		--arg out "$out" --arg pod_log "${log_src:-unknown}" --arg command_pod "$command_pod" \
		--arg p1 "$p1" --arg p2 "$p2" --arg p3 "$p3" --arg whole "$whole" --argjson bound "${bound:-null}" '
		def known: if . == null or . == "" then "unknown" else . end;
		($job[0].spec.template.spec | [.containers[], .initContainers[]?]) as $containers |
		{runner:{script_sha256:$sum, agent_infra_commit:$commit},
		 images:{configured:($containers | map({key:.name,value:.image}) | from_entries),
		 observed:($containers | map(.name as $name | {key:$name,value:
			([$pod.status.containerStatuses[]?, $pod.status.initContainerStatuses[]?] | map(select(.name == $name)) |
			 if length == 1 and (.[0].imageID // "" | test("(^|[/@])sha256:[0-9a-f]{64}$"))
			 then .[0].imageID else "unknown" end)}) | from_entries)},
		 inputs:$inputs,
		 stop_decision:$decision,
		 held_state:{name:($held.metadata.name | known), uid:($held.metadata.uid | known),
			worker:$worker,
			resourceVersion:($held.metadata.resourceVersion | known), phase:($held.status.phase | known),
			test_container_state:$state, read_at:$read_at, receipt_reference:$receipt},
		 terminal_observed_at:$terminal, job_conditions:$conditions, signal_time:"unknown",
		 predicates:{p1:{value:$p1, reference:{source:$out, pod_log:$pod_log, shell_return_codes:$shell, exit_markers:$exits,
			pod:($held.metadata.name | known), resourceVersion:($held.metadata.resourceVersion | known)}},
			p2:{value:$p2, reference:{job_conditions:$conditions, watched_object:$receipt, hazards:$hazards}},
			p3:{value:$p3, reference:{stop_decision:$decision, terminal_observed_at:$terminal}},
			p4:{value:"not_read_by_runner", reference:"the command\u0027s own output",
				output_reference:(if $command_pod == "" then "unknown" else {out:$out, pod_log:$pod_log, pod:$command_pod} end)}},
		 whole_job:$whole} + ($bound // {})') || return 1
	printf '%s\n' "$record" >"$work/run-record.json" || return 1
	evidence_note "run record $record"
	name=out/legion/$run/run-record.json
	watched_send "$work/run-record.json" "$name"
	if [[ -n $put_verdict ]]; then
		record_stored=1
		evidence_note "run record receipt: $put_receipt"
	else
		evidence_note "run record receipt: unknown ($put_why)"
	fi
}
# bound_record EXIT: the part of the run record that binds a --bazel or --script run, in bound:
# test_run or script_run, with the --ref commit, the command, EXIT (the command's exit, which is
# bazel test's own or the script's), the object that the pod stored and its sha256, and the Job.
# The pod's log names the object and the sha256 of what the pod stored; the runner reads the object
# and holds it to that sha256, so the record names the bytes of the pod whose log gave EXIT. A
# --one-shot run's record, which run_record writes in cleanup, holds it; any other run's record is
# written here, with the runner's provenance. A record that the runner cannot make or store ends the
# run with EX_INFRA.
bound_record() {
	local name object line why sum got record
	case $mode in
	bazel) name=artifacts.tar.gz ;;
	*) name=script.log ;;
	esac
	object=gs://$BUCKET/out/legion/$run/$name
	line=$(grep -aE "^legion-remote-test: [0-9:]+Z \+[0-9]+s --$mode: stored ${object//./\\.}, [0-9]+ bytes, sha256 [0-9a-f]{64}\$" "$out" | tail -n 1) || :
	if [[ -z $line ]]; then
		why=$(grep -aE "^legion-remote-test: [0-9:]+Z \+[0-9]+s --$mode: " "$out" | tail -n 1 | sed -E 's/^legion-remote-test: [0-9:]+Z \+[0-9]+s //') || :
		die "$EX_INFRA" "--$mode: the pod's log names no store of $object (${why:-no line of the pod says why}), so no run record binds this run"
	fi
	sum=${line##* }
	gcloud storage cp --no-user-output-enabled "$object" "$work/$name" 2>"$work/$name.err" &
	if ! waited $!; then
		die "$EX_INFRA" "--$mode: cannot read $object, which the pod's log names as stored ($(tr '\n' ' ' <"$work/$name.err" | cut -c1-200)), so no run record binds this run"
	fi
	got=$(sha256sum <"$work/$name") || die "$EX_INFRA" "--$mode: cannot hash $work/$name, so no run record binds this run"
	got=${got%% *}
	[[ $got == "$sum" ]] ||
		die "$EX_INFRA" "--$mode: $object has sha256 $got, and the pod's log names $sum, so it is no object of the pod whose log this is, and no run record binds this run"
	if [[ $mode == bazel ]]; then
		bound=$(jq -nc --arg commit "$ref" --arg label "$bazel_label" --argjson exit "$1" --arg object "$object" --arg sha256 "$got" \
			--arg job "$job" --arg namespace "$NS" '{test_run: {commit: $commit, label: $label, flags: $ARGS.positional, exit: $exit,
			evidence: {object: $object, sha256: $sha256}, job: {name: $job, namespace: $namespace}}}' --args -- "${bazel_flags[@]}")
	else
		bound=$(jq -nc --arg commit "$ref" --arg script "$script_path" --argjson exit "$1" --arg object "$object" --arg sha256 "$got" \
			--arg job "$job" --arg namespace "$NS" '{script_run: {commit: $commit, script: $script, args: $ARGS.positional, exit: $exit,
			log: {object: $object, sha256: $sha256}, job: {name: $job, namespace: $namespace}}}' --args -- "${script_args[@]}")
	fi
	if ((one_shot)); then return 0; fi
	record=$(jq -c --arg sum "$script_sum" --arg commit "$script_commit" '{runner: {script_sha256: $sum, agent_infra_commit: $commit}} + .' <<<"$bound")
	printf '%s\n' "$record" >"$work/run-record.json" || die "$EX_INFRA" "--$mode: cannot write $work/run-record.json"
	evidence_note "run record $record"
	mkdir -p "$work/watched"
	watched_send "$work/run-record.json" "out/legion/$run/run-record.json" || :
	[[ -n $put_verdict ]] || die "$EX_INFRA" "--$mode: the run record gs://$BUCKET/out/legion/$run/run-record.json was not stored ($put_why)"
	evidence_note "run record receipt: $put_receipt"
}
watch_stop() {
	if [[ -n $watch ]]; then kill "$watch" 2>/dev/null || true; fi
	watch=""
}
# evidence_note WORDS: cleanup's evidence line, on stderr and appended to --out.
# A failed write ends no part of cleanup.
evidence_note() {
	note "$*" || :
	[[ -z ${out:-} ]] || printf 'legion-remote-test: %s\n' "$*" >>"$out" 2>/dev/null || :
}
# watched_put FILE NAME TOKEN: one create of FILE as the object NAME with ifGenerationMatch=0, then
# one read of NAME's metadata, each bounded to 30 s and never tried again. TOKEN goes to curl on
# standard input, so no argument of a process holds it. put_verdict is set only when the read gives
# FILE's size and MD5, and also the create's generation after a create that answered 200: stored
# after that 200, "stored (create unanswered)" after no HTTP answer, and "stored (already present)"
# after 412. Otherwise put_why says why the object is unknown. put_gen is the generation read back,
# and put_size and put_sum are FILE's size and SHA-256.
watched_put() {
	local file=$1 name=$2 token=$3 md5 code answer cgen="" rcode rgen rsize rmd5
	put_verdict="" put_gen="" put_size="" put_sum="" put_why="" put_receipt=""
	if ! put_size=$(wc -c <"$file") || ! md5=$(md5sum "$file") || ! put_sum=$(sha256sum "$file"); then
		put_why="cannot read $file"
		return 1
	fi
	put_size=${put_size//[!0-9]/} md5=${md5%% *} put_sum=${put_sum%% *}
	code=$(printf 'Authorization: Bearer %s\n' "$token" |
		curl -sS --max-time 30 -o "$file.create" -w '%{http_code}' -X POST -H @- -H 'Content-Type: application/json' \
			--data-binary "@$file" "https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&name=$name&ifGenerationMatch=0" \
			2>>"$work/watched/curl.err")
	[[ $code =~ ^[0-9]{3}$ ]] || code=000
	answer="answered HTTP $code"
	[[ $code != 000 ]] || answer="gave no HTTP answer"
	case $code in
	200)
		cgen=$(jq -r '.generation // empty' "$file.create" 2>/dev/null)
		if [[ ! $cgen =~ ^[0-9]+$ ]]; then
			put_why="the create answered HTTP 200 with no generation"
			return 1
		fi
		;;
	000 | 412) ;;
	*)
		put_why="the create $answer"
		return 1
		;;
	esac
	rcode=$(printf 'Authorization: Bearer %s\n' "$token" |
		curl -sS --max-time 30 -o "$file.meta" -w '%{http_code}' -H @- \
			"https://storage.googleapis.com/storage/v1/b/$BUCKET/o/${name//\//%2F}" 2>>"$work/watched/curl.err")
	if [[ $rcode != 200 ]]; then
		put_why="the create $answer, and the metadata read answered HTTP ${rcode:-000}"
		return 1
	fi
	rgen=$(jq -r '.generation // empty' "$file.meta" 2>/dev/null)
	rsize=$(jq -r '.size // empty' "$file.meta" 2>/dev/null)
	rmd5=$(jq -r '.md5Hash // empty' "$file.meta" 2>/dev/null | base64 -d 2>/dev/null | od -An -vtx1 | tr -d ' \n')
	if [[ $rgen =~ ^[0-9]+$ && $rsize == "$put_size" && $rmd5 == "$md5" && ($code != 200 || $rgen == "$cgen") ]]; then
		put_gen=$rgen
		case $code in
		200) put_verdict=stored ;;
		000) put_verdict="stored (create unanswered)" ;;
		*) put_verdict="stored (already present)" ;;
		esac
		put_receipt="$put_verdict gs://$BUCKET/$name generation $put_gen size $put_size sha256 $put_sum"
		return 0
	fi
	put_why="the create $answer${cgen:+ with generation $cgen}, and the metadata read gives generation ${rgen:-none}, size ${rsize:-none} and MD5 ${rmd5:-none}, where the object sent has size $put_size and MD5 $md5"
	return 1
}
watched_send() {
	if ((!watched_token_read)); then
		watched_token_read=1
		watched_token=$(timeout 30 gcloud auth print-access-token 2>"$work/watched/token.err") || watched_token=""
	fi
	put_verdict="" put_why="no access token from gcloud auth print-access-token" put_receipt=""
	[[ -z $watched_token ]] || watched_put "$1" "$2" "$watched_token"
}
# watched_store: the store of the watched pods of a one-shot run whose Job was created. It reads
# each worker's watch file once, after watch_stop asked the watch to stop, and watch_pods gives the
# last complete object of each pod in it: a half-written final object is dropped, and a line that
# the watch writes after the read is not in the object. It stores each object as
# gs://$BUCKET/out/legion/$run/watched/<worker>/<pod>.json with watched_put and a token of the
# caller's own Google account, and prints one line for it. evidence is known only when the files
# held at least one object and each one was stored; evidence_why says why not. cleanup calls it as
# `watched_store || :`, so errexit ends none of its commands: a failure makes an object unknown.
watched_store() {
	local f wname objs object pod uid phase terminal name about n=0 stored=0 unread=""
	local -a list
	evidence=unknown evidence_why="no watch file holds a complete pod object"
	mkdir -p "$work/watched"
	for f in "$work"/pods-*.watch; do
		[[ -f $f ]] || continue
		wname=${f#"$work/pods-"}
		wname=${wname%.watch}
		if ! objs=$(watch_pods "$f"); then
			unread+=" $wname"
			continue
		fi
		mapfile -t list < <(jq -c '.[]' <<<"$objs")
		for object in "${list[@]}"; do
			n=$((n + 1))
			pod="" uid="" phase=""
			IFS=$'\t' read -r pod uid phase < <(jq -r '[.metadata.name, .metadata.uid // "-", .status.phase // "-"] | map(tostring) | @tsv' <<<"$object")
			if [[ $pod == "$command_pod" && $wname == "$command_worker" ]]; then image_object=$object; fi
			terminal=no
			if [[ $phase == Succeeded || $phase == Failed ]]; then terminal=yes; fi
			name=out/legion/$run/watched/$wname/$pod.json
			about="the last complete object in the watch file, as read after the stop request, phase $phase, terminal: $terminal"
			put_verdict="" put_why=""
			# Run ids, worker names and pod names hold only these characters, so the metadata read's
			# substitution of each / encodes the whole name.
			if ! [[ $run =~ ^[A-Za-z0-9.-]+$ && $wname =~ ^[A-Za-z0-9.-]+$ && $pod =~ ^[A-Za-z0-9.-]+$ ]]; then
				put_why="the object name $name holds a character other than letters, digits, - and ."
			elif ! printf '%s\n' "$object" >"$work/watched/$n.json"; then
				put_why="cannot write $work/watched/$n.json"
			else
				watched_send "$work/watched/$n.json" "$name"
			fi
			if [[ -n $put_verdict ]]; then
				stored=$((stored + 1))
				evidence_note "watched pod $pod (uid $uid) on $wname: $put_receipt; $about"
				if [[ $wname == "$decision_worker" && $object == "$decision_object" ]] && jq -e '.metadata.resourceVersion != null' <<<"$object" >/dev/null; then
					held_receipt=$(jq -nc --arg object "gs://$BUCKET/$name" --arg generation "$put_gen" --arg sha256 "$put_sum" \
						'{object:$object, generation:$generation, sha256:$sha256}')
				fi
			else
				evidence_note "watched pod $pod (uid $uid) on $wname: unknown ($put_why); $about"
			fi
		done
	done
	if [[ -n $unread ]]; then
		evidence_why="the watch file of a worker could not be read:$unread"
	elif ((n > stored)); then
		evidence_why="$((n - stored)) of $n pod objects not stored"
	elif ((n > 0)); then
		evidence=known evidence_why=""
	fi
}
# waited PID: waits for PID, a child started with &, and answers its exit status. Each blocking call
# after the create runs so, as `cmd >file & waited $!`: Bash runs a trapped SIGINT or SIGTERM only
# once a foreground child ends, but at once during wait, so a caller's stop reaches cleanup while a
# read or a sleep runs, and cleanup ends that child. A child that a signal kills ends
# wait with its status, as it would end a foreground child. The child's redirections stay on the
# child: on a call of this function they would also hold for cleanup, if a trap ran it here. cmd is
# a command, never a function: Bash runs a function started with & in a subshell, and the call is
# then the subshell's child, which cleanup's kill of PID does not reach, so the call runs on after
# the runner's end. A function that makes such a call starts it with & and calls waited itself.
waited() {
	local child=$1 rc=0
	wait "$child" || rc=$?
	return "$rc"
}
# cleanup deletes the Job, unless --keep-job, once the Job ended or the runner or its caller chose
# the exit. Any other exit ends the Job's watcher, not the run: an outside signal that kills a
# child, as the memory guard's SIGKILL of the loop's sleep does, or a command of the runner that
# fails, each of which set -e turns into this exit, or a signal other than SIGINT and SIGTERM. The
# pod runs on and stores its log, so cleanup keeps a Job that has not ended, names the reads of its
# result on stderr and in --out, and exits EX_UNFINISHED in place of the failed command's code.
cleanup() {
	local rc=$? why how end ending named="" s
	local status=$rc
	# The run's INT and TERM traps end with a bare exit, which inside cleanup would end it at once,
	# before the store, the record, the removal of $work and the re-raise. Cleanup's traps note only
	# the first later signal, in late_signal, and leave exit_chosen and caller_signal as the stop that
	# started cleanup set them, so that stop alone decides whether the Job is kept or deleted.
	# shellcheck disable=SC2064 # $s names each trap's own signal, so it expands when the trap is set
	for s in INT TERM; do trap "late_signal=\${late_signal:-$s}" "$s"; done
	if [[ -z $end_code ]]; then record_decision no_runner_verdict || :; fi
	watch_stop
	# Each child that still runs: the follow, and a read or a wait, also one that a signal reached
	# before waited began to wait on it.
	for s in $(jobs -rp); do kill "$s" 2>/dev/null || true; done
	if [[ -n $job ]]; then
		if [[ $mode == shared ]] && ! shared_capture; then
			((rc != 0)) || rc=$EX_INFRA
		fi
		local kept="kept job namespace=$NS name=$job manager=$MANAGER_CLUSTER run=$run; the caller deletes it with $mk_text delete job $job"
		if ((!exit_chosen)); then
			rc=$EX_UNFINISHED
			local cleanup_lines=()
			if [[ $mode == shared ]]; then
				cleanup_lines+=("shared transport stopped before it established a result; this is not the native proof verdict"
					"$kept" "read the complete manager Job with $mk_text get job $job -o json"
					"read shared evidence under gs://$BUCKET/results/$shared_folder/envoy-harness/$run/")
			else
				if ((job_ended)); then
					cleanup_lines+=("the runner stopped after the Job's end, before it read the result")
				else
					cleanup_lines+=("the runner stopped before the Job's end, and the Job runs on: its pod stores its log${artifacts:+ and its --artifacts} in the bucket"
						"$kept" "read the Job's end with $mk_text get job $job -o jsonpath='$END_JSONPATH'")
				fi
				cleanup_lines+=("read its log, once the pod stores it, with gcloud storage cat gs://$BUCKET/out/legion/$run/pod.log")
				[[ -z $artifacts ]] || cleanup_lines+=("its --artifacts, once the pod stores them, are gs://$BUCKET/out/legion/$run/artifacts.tar.gz")
			fi
			printf 'legion-remote-test: %s\n' "${cleanup_lines[@]}" | tee -a "$out" >&2 || :
		fi
		if ((exit_chosen || job_ended)); then
			if ((keep_job)); then
				note "$kept"
			elif "${mk[@]}" delete "job/$job" --wait=false >/dev/null 2>&1; then
				note "deleted job $NS/$job on the manager $MANAGER_CLUSTER"
			else
				note "could not delete job $NS/$job: delete it with $mk_text delete job $job"
			fi
		fi
	fi
	if [[ $mode == shared && -n $shared_submitted_job ]]; then
		local f worker_name pod_records=()
		for f in "$work"/pods-*.watch; do
			[[ -s $f ]] || continue
			worker_name=${f#"$work/pods-"}
			worker_name=${worker_name%.watch}
			if watch_pods "$f" >"$out.pods-$worker_name.json"; then
				pod_records+=("$out.pods-$worker_name.json")
			else
				shared_status=unknown
				((rc != 0)) || rc=$EX_INFRA
			fi
		done
		jq -n --arg run "$run" --arg job "$shared_submitted_job" --arg ns "$NS" --arg status "$shared_status" \
			--arg uri "$shared_run_uri" --arg generation "$shared_run_generation" --arg sha "$shared_run_sha256" \
			--arg record "$out.manager-job.json" --argjson saved "$shared_record_saved" --argjson exit "$rc" \
			--arg folder "$shared_folder" --arg bucket "$BUCKET" --args '
			{run_id: $run, job_name: $job, namespace: $ns, transport_status: $status, transport_exit: $exit,
			 proof_verdict: "unknown", verdict_owner: "owning check over fixed shared execution evidence",
			 run_file: {uri: $uri, generation: $generation, sha256: $sha},
			 manager_job_record: (if $saved == 1 then $record else null end),
			 results_bucket: $bucket, results_folder: $folder, worker_pod_records: $ARGS.positional}
		' -- "${pod_records[@]}" >"$out.transport.json" || { ((rc != 0)) || rc=$EX_INFRA; }
		note "shared transport $shared_status; exit $rc is not the native proof verdict; result $out.transport.json"
	fi
	# A one-shot run whose Job was created stores its watched pods' objects after the Job's delete or
	# the kept-Job lines, so the store never delays the delete, and before $work, which holds the
	# watch files, goes. Unknown evidence, or a record that binds a --bazel or --script run and was
	# not stored, turns the run's own exit, unless it is 70, into 70, and the line keeps that exit.
	# An end with no end_code, the caller's signal or an exit that neither the runner nor its caller
	# chose, names no verdict and keeps the end that the lines above chose.
	if ((pods_required)); then
		watched_store || :
		run_record || evidence_note "run record receipt: unknown (cannot construct the run record)"
		if [[ -z $end_code ]]; then
			how="status $status" end="exit $rc" named=$late_signal ending=${caller_signal:-$late_signal}
			[[ -z $caller_signal ]] || how="the caller's SIG$caller_signal"
			[[ -z $named ]] || how+=", then the caller's SIG$named during cleanup"
			[[ -z $ending ]] || end="ends by SIG$ending"
			evidence_note "--one-shot: the run ended before the runner's own end ($how), with pod-object evidence $evidence; no verdict; $end"
		elif [[ $evidence != known ]] && ((end_code != EX_INFRA)); then
			why="--one-shot: pod-object evidence unknown ($evidence_why); the run's own exit was $end_code; exit $EX_INFRA"
			note "$why" || :
			out_refusal "$EX_INFRA" "$why"
			rc=$EX_INFRA
		elif [[ -n $bound ]] && ((record_stored == 0 && end_code != EX_INFRA)); then
			why="--$mode: the run record that binds this run was not stored; the run's own exit was $end_code; exit $EX_INFRA"
			note "$why" || :
			out_refusal "$EX_INFRA" "$why"
			rc=$EX_INFRA
		fi
	fi
	rm -rf "$work"
	# A signal that no line above named, also one that came after the no-verdict line, is named here,
	# with the signal the runner ends by, which supersedes the end that line planned.
	ending=${caller_signal:-$late_signal}
	[[ -z $late_signal || -n $named ]] || evidence_note "the caller's SIG$late_signal came during cleanup; the run ends by SIG$ending"
	if [[ -n $ending ]]; then
		trap - "$ending" EXIT
		kill -s "$ending" $$
	fi
	exit "$rc"
}
trap cleanup EXIT
# shellcheck disable=SC2064 # $s names each trap's own signal, so it expands when the trap is set
for s in INT TERM; do trap "exit_chosen=1 caller_signal=$s; exit" "$s"; done

shared_prepare() {
	python3 - "$shared_job" "$shared_run_file" "$shared_run_uri" "$shared_run_generation" "$shared_run_sha256" "$work/job.json" <<'SHARED_JOB'
import base64
import hashlib
import json
import re
import secrets
import sys
from pathlib import Path

def require(ok, message):
    if not ok:
        raise ValueError(message)

def unique(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "duplicate JSON key: " + key)
        result[key] = value
    return result

try:
    source, run_file, uri, generation, digest, target = sys.argv[1:]
    require(re.fullmatch(r"[1-9][0-9]{0,19}", generation), "run-file generation is missing or invalid")
    require(re.fullmatch(r"[0-9a-f]{64}", digest), "run-file SHA-256 is missing or invalid")
    prefix = "gs://theorem-build-io/"
    require(uri.startswith(prefix + "in/"), "run-file URI must be under gs://theorem-build-io/in/")
    obj = uri[len(prefix):]
    require(re.fullmatch(r"[-A-Za-z0-9_./]+", obj) and
            all(part not in ("", ".", "..") for part in obj.split("/")), "run-file URI is not a plain object name")
    job = json.loads(Path(source).read_text(), object_pairs_hook=unique)
    require(job["apiVersion"] == "batch/v1" and job["kind"] == "Job", "input must be one batch/v1 Job")
    meta, spec = job["metadata"], job["spec"]
    require(not any(k in meta for k in ("name", "uid", "resourceVersion")) and "status" not in job,
            "input must be a rendered Job, not an existing Job record")
    require(meta["namespace"] == "builds", "fixed shared recorder requires namespace builds")
    pod = spec["template"]["spec"]
    containers = pod["containers"]
    require(sorted(c["name"] for c in containers) == ["driver", "nats-0", "nats-1", "nats-2"],
            "rendered Job must retain driver and its NATS containers")
    require(not pod.get("initContainers"), "rendered shared Job must not have generic init containers")
    require(pod["automountServiceAccountToken"] is False and pod["restartPolicy"] == "Never",
            "rendered Job must retain its shared isolation")
    require(pod["nodeSelector"]["cloud.google.com/compute-class"] == "build-nosandbox-c4d",
            "rendered Job must retain its native class")
    require(spec["backoffLimit"] == 1 and spec["completions"] == 1 and spec["parallelism"] == 1 and
            spec["podReplacementPolicy"] == "Failed", "rendered Job must retain its shared attempts")
    require(isinstance(pod["activeDeadlineSeconds"], int) and pod["activeDeadlineSeconds"] > 0 and
            spec["activeDeadlineSeconds"] == 2 * pod["activeDeadlineSeconds"], "rendered Job has inconsistent deadlines")
    require(any(v["name"] == "work" and v.get("emptyDir") for v in pod["volumes"]), "rendered Job has no shared work volume")
    driver = next(c for c in containers if c["name"] == "driver")
    require(driver["command"] == ["/bin/bash", "-c"] and len(driver["args"]) == 1, "driver bootstrap has an unknown command shape")
    entries = driver["env"]
    require(len({e["name"] for e in entries}) == len(entries), "driver has duplicate environment entries")
    env = {e["name"]: e.get("value") for e in entries}
    run = env["RUN_ID"]
    require(isinstance(run, str) and re.fullmatch(r"[a-z0-9](?:[-a-z0-9]{0,38}[a-z0-9])?", run), "driver has no literal RUN_ID")
    require(meta["generateName"] == "envoy-harness-" + run + "-", "generated name does not match RUN_ID")
    require(env["BUCKET"] == "theorem-build-io", "run-file and result buckets differ")
    require(re.fullmatch(r"[A-Za-z0-9][-A-Za-z0-9_.]{0,127}", env["RESULTS_FOLDER"]),
            "driver results-folder identity is missing or invalid")
    require(env["HARNESS_COMMIT"] == "c070eff6e58531bf2453326ae7ea46cc4f5fdb69", "driver does not name the fixed shared harness")
    require(env["RUN_FILE"] and env["RUN_FILE_SHA256"] == digest, "run-file descriptor identity or hash differs")
    require(env["POD_DEADLINE_SECONDS"] == str(pod["activeDeadlineSeconds"]) and
            env["DEADLINE_RESERVE_SECONDS"] == "300" and env["FINALIZATION_BOUND_SECONDS"] == "120",
            "driver deadline or finalization bounds differ")
    require(bool(env["HARNESS_REPO"]) != bool(env["BUNDLE_OBJECT"]), "driver harness source is missing or ambiguous")
    if env["BUNDLE_OBJECT"]:
        require(env["BUNDLE_OBJECT"].startswith("in/" + env["RESULTS_FOLDER"] + "/envoy-harness/") and
                re.fullmatch(r"[-A-Za-z0-9_./]+", env["BUNDLE_OBJECT"]) and ".." not in env["BUNDLE_OBJECT"] and
                re.fullmatch(r"[1-9][0-9]{0,19}", env["BUNDLE_GENERATION"]) and
                re.fullmatch(r"[0-9a-f]{64}", env["BUNDLE_SHA256"]), "harness bundle identity is incomplete")
    data = Path(run_file).read_bytes()
    require(data and hashlib.sha256(data).hexdigest() == digest, "resolved run-file SHA-256 differs")
    require(base64.b64decode(env["RUN_FILE_B64"], validate=True) == data, "resolved run bytes differ from the renderer")
    for name, path in (
        ("POD_UID", "metadata.uid"), ("POD_NAME", "metadata.name"), ("NODE_NAME", "spec.nodeName"),
        ("JOB_NAME", "metadata.labels['batch.kubernetes.io/job-name']"),
        ("JOB_UID", "metadata.labels['batch.kubernetes.io/controller-uid']"),
    ):
        entry = next(e for e in entries if e["name"] == name)
        require(entry.get("valueFrom", {}).get("fieldRef", {}).get("fieldPath") == path and "value" not in entry,
                "driver lost its actual " + name)
    for c in containers:
        require(c["image"] == env["IMAGE"] and re.fullmatch(r".+@sha256:[0-9a-f]{64}", c["image"]),
                "shared container image is not the rendered native image")
        require({"name": "work", "mountPath": "/work"} in c["volumeMounts"], "shared container lost /work")
    for key in ("owner", "project"):
        require(meta["labels"].get(key) and meta["labels"][key] == spec["template"]["metadata"]["labels"].get(key),
                "rendered Job and pod have inconsistent " + key)
    sessions = [(k, v) for k, v in meta["labels"].items() if k.endswith("/omp-session")]
    require(len(sessions) == 1 and sessions[0][1] and
            spec["template"]["metadata"]["labels"].get(sessions[0][0]) == sessions[0][1], "rendered Job has no consistent session")
    script = driver["args"][0]
    decode = """printf '%s' "$RUN_FILE_B64" | base64 -d > /work/run.yaml"""
    check = """printf '%s  /work/run.yaml\\n' "$RUN_FILE_SHA256" | sha256sum -c -"""
    require(script.count(decode) == 1 and script.count("RUN_FILE_B64") == 1 and
            script.split(decode, 1)[1].lstrip().startswith(check), "driver bootstrap transport is unknown")
    require(not any(e["name"] in ("RUN_FILE_OBJECT", "RUN_FILE_GENERATION") for e in entries),
            "driver already has run-file transport overrides")
    driver["args"][0] = script.replace(decode,
        'curl -sS --fail-with-body -m 300 -H @<(auth_header) -o /work/run.yaml '
        '"https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$(uri "$RUN_FILE_OBJECT")?generation=$RUN_FILE_GENERATION&alt=media"')
    driver["env"] = [e for e in entries if e["name"] != "RUN_FILE_B64"] + [
        {"name": "RUN_FILE_OBJECT", "value": obj}, {"name": "RUN_FILE_GENERATION", "value": generation}]
    require("legion-remote-test/transport" not in meta["labels"], "rendered Job already has a transport identity")
    meta["labels"]["legion-remote-test/transport"] = secrets.token_hex(16)
    Path(target).write_text(json.dumps(job) + "\n")
except (OSError, ValueError, KeyError, TypeError, StopIteration) as error:
    print("shared Job transport: " + str(error), file=sys.stderr)
    sys.exit(64)
SHARED_JOB
}

shared_capture() {
	if ((shared_record_attempted)); then ((shared_record_saved)); return; fi
	shared_record_attempted=1
	"${mk[@]}" get job "$job" -o json >"$work/manager-job.json" 2>"$work/manager-job.err" &
	if ! waited $!; then
		keep_job=1
		note "cannot retain the actual manager Job record: $(cat "$work/manager-job.err"); keeping the Job"
		return 1
	fi
	cp "$work/manager-job.json" "$out.manager-job.json" || { keep_job=1; return 1; }
	shared_record_saved=1
	if jq -e --arg job "$job" --arg ns "$NS" --arg uid "${uid:-}" --arg run "$run" '
		.apiVersion == "batch/v1" and .kind == "Job" and .metadata.name == $job and
		.metadata.namespace == $ns and (.metadata.uid | type == "string" and length > 0) and
		($uid == "" or .metadata.uid == $uid) and .metadata.generateName == ("envoy-harness-" + $run + "-") and
		(.metadata.name | startswith("envoy-harness-" + $run + "-")) and
		([.spec.template.spec.containers[] | select(.name == "driver") | .env[] |
			select(.name == "RUN_ID" and .value == $run and (has("valueFrom") | not))] | length == 1) and
		((.status.active // 0) == 0) and
		([.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))] | length == 1)
	' "$out.manager-job.json" >/dev/null; then
		shared_record_state=$(jq -r 'if any(.status.conditions[]; .status == "True" and .type == "Failed") then "failed" else "complete" end' "$out.manager-job.json")
	else
		note "manager Job identity or completion is uncertain; retaining its actual record without a proof verdict"
	fi
}

if [[ $mode == shared ]]; then
	shared_prepare || die "$EX_USAGE" "cannot adapt the rendered shared Job and its exact run-file inputs"
	NS=$(jq -r .metadata.namespace "$work/job.json")
	run=$(jq -r '.spec.template.spec.containers[] | select(.name == "driver") | .env[] | select(.name == "RUN_ID") | .value' "$work/job.json")
	shared_folder=$(jq -r '.spec.template.spec.containers[] | select(.name == "driver") | .env[] | select(.name == "RESULTS_FOLDER") | .value' "$work/job.json")
	run_selector="legion-remote-test/transport=$(jq -r '.metadata.labels["legion-remote-test/transport"]' "$work/job.json")"
	main_container=driver
	out=${out:-${TMPDIR:-/tmp}/legion-remote-test-$run.log}
	mkdir -p "$(dirname "$out")"
	cp "$work/job.json" "${out%.log}.job.json"
else
# Files at $ref come from raw.githubusercontent.com, which spends none of the GitHub API budget
# every session shares. A commit id GitHub does not hold answers 404 there, as a missing file does.
ref_file() { curl -fsSL --retry 3 "https://raw.githubusercontent.com/$REPO_SLUG/$ref/$1"; }

# Reachability, asked of the API only when go.work, which every commit of the repository holds,
# cannot be read: GitHub answers 422 or 404 for a commit it does not hold. The pod's fetch by id is
# the last word.
if ! ref_file go.work >"$work/go.work" 2>"$work/go.work.err"; then
	if ! err=$(gh api "repos/$REPO_SLUG/commits/$ref" --jq .sha 2>&1 >/dev/null); then
		if [[ $err == *"HTTP 422"* || $err == *"HTTP 404"* || $err == *"No commit found"* ]]; then
			die "$EX_UNREACHABLE" "commit $ref is not reachable in $REPO_URL ($(grep -E 'HTTP|No commit' <<<"$err" | head -n 1)). Push it first."
		fi
	fi
	die "$EX_INFRA" "cannot read go.work at $ref from raw.githubusercontent.com: $(cat "$work/go.work.err")"
fi
# ref_file_or_empty PATH FILE: PATH at $ref into FILE, for a file that an older ref may not hold.
# FILE is empty where raw.githubusercontent.com answers 404: go.work's read showed that GitHub holds
# the commit, so a 404 is a file the commit does not hold. Any other failure ends the run, so a
# failed read never passes for a file the ref lacks.
ref_file_or_empty() {
	ref_file "$1" >"$2" 2>"$2.err" && return
	grep -qE 'returned error: 404( |$)' "$2.err" ||
		die "$EX_INFRA" "cannot read $1 at $ref from raw.githubusercontent.com: $(cat "$2.err")"
	: >"$2"
}
ref_file .github/ci-images.yaml >"$work/ci-images.yaml" || die "$EX_INFRA" "cannot read .github/ci-images.yaml at $ref"
ref_file .bun-version >"$work/bun-version" || die "$EX_INFRA" "cannot read .bun-version at $ref"
ref_file_or_empty .github/ci-tools.yaml "$work/ci-tools.yaml"
ref_file_or_empty packages/daemon/internal/testnats/container.go "$work/container.go"
# The PostgreSQL sidecar allows the max_connections that CI's Postgres services start with at $ref:
# the max_connections= of the settings list in .github/scripts/postgres-service-settings.sh, the
# list that file holds every service's command line to. The Dispatch suites are sized from it
# (testlimits.FullSizeServerConnections plus the superuser reserve), and on a smaller server a start
# of a build that ignores DISPATCH_TEST_POOL_BUDGET is refused once eight Dispatch processes run
# at once (requireRoomAtProductionSizes, cmd/dispatch/connection_ceiling_test.go): at 1000, main
# 6ad3bb3e's //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test failed so, by how many
# of its tests ran together, and passed at 1055. A ref without that file keeps 1000: the 404 of
# raw.githubusercontent.com leaves it empty. A file whose max_connections this read cannot find,
# because it holds no one-line settings=( list with max_connections=<digits>, ends the run with exit
# 70 and the lines it found there: that is a change of the file's format, which this read must
# follow, and a silent 1000 would bring back the refusals above.
# TestPostgresSettingsPreserveDefaultsPrecedenceAndLiteralValues holds the 1000, and
# TestPostgresSettingsRefuseAnUnreadableCIMaxConnections the refusal.
ref_file_or_empty .github/scripts/postgres-service-settings.sh "$work/postgres-service-settings.sh"
pg_max_connections=1000
if [[ -s $work/postgres-service-settings.sh ]]; then
	pg_max_connections=$(sed -nE 's/^settings=\((.* )?max_connections=([0-9]+)[ )].*/\2/p' "$work/postgres-service-settings.sh" | sed -n 1p)
	if [[ -z $pg_max_connections ]]; then
		pg_settings_found=$(grep -nE '^[^#]*(settings=\(|max_connections)' "$work/postgres-service-settings.sh" | sed -n 1,3p | paste -sd '|' - || true)
		die "$EX_INFRA" ".github/scripts/postgres-service-settings.sh at $ref has no one-line settings=(…) list with max_connections=<digits>, so this script cannot read the max_connections of CI's Postgres services; its lines outside comments that name settings=( or max_connections, as line:text: ${pg_settings_found:-none}"
	fi
fi

registry=$(yq -r '.registry // ""' "$work/ci-images.yaml")
[[ -n $registry ]] || die "$EX_INFRA" ".github/ci-images.yaml at $ref names no registry"
# row_digest REGEX: the digest of the first row whose upstream matches REGEX. sed -n 1p reads all
# of yq's answer: a head -n 1 would close the pipe at its first line while yq still writes the other
# matches, and under pipefail yq's SIGPIPE would end the run with 141 and no word; a failed yq still
# fails the read.
row_digest() {
	yq -r ".images[] | select((.upstream // \"\") | test(\"$1\")) | .digest" "$work/ci-images.yaml" | sed -n 1p
}
go_version=$(awk '$1 == "go" {print $2; exit}' "$work/go.work")
bun_version=$(tr -d '[:space:]' <"$work/bun-version")
[[ -n $go_version && -n $bun_version ]] || die "$EX_INFRA" "cannot read the Go version from go.work or the Bun version from .bun-version at $ref"
# The object of the Go build cache that this run restores and stores: one for each Go version, mode,
# directory and architecture, so the runs of one module start from each other's compiled packages.
gocache=""
[[ $GO_CACHE == on ]] && gocache="out/legion/gocache/go${go_version//[^A-Za-z0-9._-]/-}/$mode${dir:+-${dir//[^A-Za-z0-9._-]/-}}.tar.gz"
# A store keeps only the entries that its run used or added, so an object that both architectures
# shared would hold the entries of its last run's architecture alone.
[[ $arch == amd64 || -z $gocache ]] || gocache=${gocache%.tar.gz}-arm64.tar.gz

d=$(row_digest "^docker.io/oven/bun:${bun_version//./\\.}(@|$)")
[[ -n $d ]] || die "$EX_INFRA" ".github/ci-images.yaml at $ref has no row for docker.io/oven/bun:$bun_version"
image_bun="$registry@$d"
# The test container runs TEST_IMAGE where TEST_IMAGE is built on this ref's own Bun image and the run
# is amd64, else that Bun image; browser mode never substitutes the ordinary runner image for the
# ref's built browser image.
image_test=$image_bun
if ((browser)); then
	[[ $d =~ ^sha256:[0-9a-f]{64}$ ]] ||
		die "$EX_INFRA" "--browser: the oven/bun:$bun_version row at $ref has no sha256 digest"
	browser_digest=$(yq -r '[.images[] | select(.built == ".github/docker/browser.Dockerfile")] | select(length == 1) | .[0].digest // ""' "$work/ci-images.yaml")
	[[ $browser_digest =~ ^sha256:[0-9a-f]{64}$ ]] ||
		die "$EX_INFRA" "--browser: .github/ci-images.yaml at $ref must have one built .github/docker/browser.Dockerfile row with a sha256 digest"
	image_test="$registry@$browser_digest"
elif [[ $arch == arm64 ]]; then
	note "--arch arm64: the test container is $image_bun, the ref's oven/bun:$bun_version row, and the pod downloads every tool"
elif [[ -n $TEST_IMAGE && $d == "$TEST_IMAGE_BUN" ]]; then
	image_test=$TEST_IMAGE
elif [[ -n $TEST_IMAGE ]]; then
	note "bun $bun_version at $ref is ${d:0:19}…, and the test image is built on ${TEST_IMAGE_BUN:0:19}…: the test container is $image_bun, and the pod downloads every tool"
fi
d=$(row_digest "^docker.io/library/golang:${go_version//./\\.}-alpine(@|$)")
gotoolchain=local
if [[ -z $d ]]; then
	d=$(row_digest '^docker.io/library/golang:')
	[[ -n $d ]] || die "$EX_INFRA" ".github/ci-images.yaml at $ref has no golang row"
	gotoolchain=auto
	note "no golang:$go_version-alpine row at $ref: the pod's go fetches go$go_version itself (GOTOOLCHAIN=auto)"
fi
image_go="$registry@$d"
# CI's Postgres services use the image built from the Dockerfile below: pgvector with
# pg_textsearch preloaded by the postgresql.conf.sample that initdb copies.
# A function, so legion-remote-test_test.sh runs it against fixture files.
postgres_read() {
	d=$(yq -r '.images[] | select(.built == ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile") | .digest' "$work/ci-images.yaml" | sed -n 1p)
	if [[ -z $d ]]; then
		d=$(row_digest '^docker.io/pgvector/pgvector')
		[[ -n $d ]] || die "$EX_INFRA" ".github/ci-images.yaml at $ref has no pgvector-textsearch row and no row for docker.io/pgvector/pgvector"
		note "no pgvector-textsearch row at $ref: the PostgreSQL sidecar is the pgvector row's image, without pg_textsearch"
	fi
	image_pg="$registry@$d"
}
postgres_read
# The NATS sidecar runs the nats-server release that the ref's daemon testnats pool runs: the pool
# refuses an older external server. container.go declares it as Release, and the image is the row
# docker.io/library/nats:<Release>-alpine, whose entrypoint runs the container's args. At a ref
# whose container.go declares no Release, nats.go names the image as Image. There is no fallback:
# the first nats:*-alpine row can be an older release than the pool accepts.
nats_release=$(sed -nE 's/^const Release = "([^"]+)".*/\1/p' "$work/container.go")
if [[ -n $nats_release ]]; then
	[[ $nats_release =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
		die "$EX_INFRA" "packages/daemon/internal/testnats/container.go at $ref declares testnats.Release as '$nats_release', not one nats-server release"
	d=$(row_digest "^docker.io/library/nats:${nats_release//./\\.}-alpine(@|$)")
	[[ -n $d ]] || die "$EX_INFRA" "testnats.Release at $ref is $nats_release, and .github/ci-images.yaml there has no row for docker.io/library/nats:$nats_release-alpine"
	[[ $d =~ ^sha256:[0-9a-f]{64}$ ]] ||
		die "$EX_INFRA" "the docker.io/library/nats:$nats_release-alpine row of .github/ci-images.yaml at $ref has no sha256 digest"
	image_nats="$registry@$d"
else
	ref_file_or_empty packages/daemon/internal/testnats/nats.go "$work/nats.go"
	image_nats=$(sed -nE 's/^const Image = "([^"]+)".*/\1/p' "$work/nats.go")
	[[ -n $image_nats ]] || die "$EX_INFRA" "no NATS release at $ref: packages/daemon/internal/testnats/container.go declares no testnats.Release, and nats.go no testnats.Image"
fi
# jj_read: the jj that the pod installs, in jj_url, jj_member and jj_sha, from the row jj of
# .github/ci-tools.yaml, or for --arch arm64 its row jj-aarch64. An arm64 run at a ref with a jj
# row and no such jj-aarch64 row ends with EX_INFRA: the pod never installs the amd64 jj in its
# place. A ref with neither row gives no jj. A function, so legion-remote-test_test.sh runs it
# against fixture files.
jj_read() {
	local row=jj
	[[ $arch == amd64 ]] || row=jj-aarch64
	jj_url=$(yq -r ".tools[]? | select(.name == \"$row\") | (.mirror_from // .primary // \"\")" "$work/ci-tools.yaml" | sed -n 1p)
	jj_member=$(yq -r ".tools[]? | select(.name == \"$row\") | (.mirror_member // .primary_member // \"\")" "$work/ci-tools.yaml" | sed -n 1p)
	jj_sha=$(yq -r ".tools[]? | select(.name == \"$row\") | (.digest // \"\")" "$work/ci-tools.yaml" | sed -n 1p)
	[[ -z $jj_url || -z $jj_sha ]] || return 0
	if [[ $row == jj-aarch64 && -n $(yq -r '.tools[]? | select(.name == "jj") | .name' "$work/ci-tools.yaml" | head -n 1) ]]; then
		die "$EX_INFRA" "--arch arm64: .github/ci-tools.yaml at $ref has a jj row and no jj-aarch64 row with an address and a digest, and the pod does not install the amd64 jj in its place"
	fi
	note "no $row row in .github/ci-tools.yaml at $ref: the pod has no jj, and tests that need it skip"
}
jj_read
bazelisk_url="" bazelisk_sha="" bazel_url="" bazel_sha="" bazel_release=""
# bazel_read: what --bazel installs, as Legion's CI action .github/actions/setup-bazel installs it:
# bazelisk from the row bazelisk of .github/ci-tools.yaml, and the Bazel that .bazelversion names
# from the row bazel, or for --arch arm64 the rows bazelisk-aarch64 and bazel-aarch64, each at its
# primary address and held to its digest. The bazel row must be .bazelversion's version, or bazelisk
# would pass its binary over. It sets bazelisk_url, bazelisk_sha, bazel_url, bazel_sha and
# bazel_release, the name of bazelisk's cache entry for that release, or the run ends with
# EX_INFRA. A function, so the tests run it against fixture files.
bazel_read() {
	local suffix="" machine=x86_64 version pinned
	[[ $arch == amd64 ]] || suffix=-aarch64 machine=arm64
	tools_field() { yq -r ".tools[]? | select(.name == \"$1\") | (.$2 // \"\")" "$work/ci-tools.yaml" | sed -n 1p; }
	bazelisk_url=$(tools_field "bazelisk$suffix" primary) bazelisk_sha=$(tools_field "bazelisk$suffix" digest)
	bazel_url=$(tools_field "bazel$suffix" primary) bazel_sha=$(tools_field "bazel$suffix" digest)
	version=$(tools_field "bazel$suffix" version)
	[[ $bazelisk_url =~ ^https://[A-Za-z0-9./_-]+$ && $bazelisk_sha =~ ^[0-9a-f]{64}$ &&
		$bazel_url =~ ^https://[A-Za-z0-9./_-]+$ && $bazel_sha =~ ^[0-9a-f]{64}$ && $version =~ ^[0-9][A-Za-z0-9._-]*$ ]] ||
		die "$EX_INFRA" "--bazel: .github/ci-tools.yaml at $ref has no rows bazelisk$suffix and bazel$suffix, each with an https primary address and a sha256 digest, and a bazel$suffix version"
	pinned=$(tr -d '[:space:]' <"$work/bazelversion")
	[[ $pinned == "$version" ]] ||
		die "$EX_INFRA" "--bazel: .bazelversion at $ref pins '$pinned', and the bazel$suffix row of .github/ci-tools.yaml is $version: bazelisk would pass the row's binary over"
	bazel_release=bazel-$version-linux-$machine
	note "--bazel: bazelisk and Bazel $version, the rows bazelisk$suffix and bazel$suffix of .github/ci-tools.yaml at $ref, each held to its sha256"
}
if [[ $mode == bazel ]]; then
	ref_file_or_empty .bazelversion "$work/bazelversion"
	bazel_read
fi
omp_url="" omp_sha="" omp_digest_from="" omp_pin=""
# omp_read: what --omp installs, in omp_pin, omp_url, omp_sha and omp_digest_from, or the run ends
# with EX_INFRA. A function, so legion-remote-test_test.sh runs it against fixture files.
omp_read() {
	# The archive CI's .github/actions/install-omp installs at this commit, at the release asset
	# address, which is no GitHub API call. Where .github/ci-tools.yaml has an omp row, the action
	# installs that row's primary, the build github:<owner>/oh-my-pi@<version> with the owner of
	# that address, held to the row's digest. At a commit with no such row it installs .omp-pin's
	# release, held to the digest that action holds it to: from 2026-11-21 the worker image's
	# ARG OMP_SHA256; before, the action ran `mise install <pin>`, whose github backend takes the
	# asset and its digest from the release record, read here with one API call (the two agree
	# where both exist: aef5ca3a… for 18.18.6-sami.20261122-091943).
	if [[ -n $(yq -r '.tools[]? | select(.name == "omp") | .name' "$work/ci-tools.yaml" | head -n 1) ]]; then
		omp_version=$(yq -r '.tools[]? | select(.name == "omp") | (.version // "")' "$work/ci-tools.yaml" | sed -n 1p)
		omp_url=$(yq -r '.tools[]? | select(.name == "omp") | (.primary // "")' "$work/ci-tools.yaml" | sed -n 1p)
		omp_sha=$(yq -r '.tools[]? | select(.name == "omp") | (.digest // "")' "$work/ci-tools.yaml" | sed -n 1p)
		[[ $omp_url =~ ^https://github\.com/([A-Za-z0-9._-]+)/oh-my-pi/releases/download/v([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)$ && ${BASH_REMATCH[2]} == "$omp_version" && $omp_url != *..* ]] ||
			die "$EX_INFRA" "--omp: the omp row of .github/ci-tools.yaml at $ref gives version '$omp_version' and primary '$omp_url', no Oh My Pi build released at https://github.com/<owner>/oh-my-pi/releases/download/v<version>/"
		pin="github:${BASH_REMATCH[1]}/oh-my-pi@$omp_version" omp_asset=${BASH_REMATCH[3]}
		omp_digest_from=".github/ci-tools.yaml's omp row"
		[[ $omp_sha =~ ^[0-9a-f]{64}$ ]] || die "$EX_INFRA" "--omp: the omp row of .github/ci-tools.yaml at $ref gives digest '$omp_sha', no sha256"
	else
		pin=$(ref_file .omp-pin | tr -d '[:space:]') || die "$EX_INFRA" "--omp: cannot read .omp-pin at $ref, which has no omp row in .github/ci-tools.yaml"
		[[ $pin =~ ^github:([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+)$ && $pin != *..* ]] ||
			die "$EX_INFRA" "--omp: .omp-pin at $ref holds '$pin', no github:<owner>/<repo>@<version> pin"
		omp_repo="${BASH_REMATCH[1]}/${BASH_REMATCH[2]}" omp_tag="v${BASH_REMATCH[3]}"
		omp_asset="omp-$omp_tag-linux-x64.tar.gz"
		omp_url="https://github.com/$omp_repo/releases/download/$omp_tag/$omp_asset"
		omp_sha=$(ref_file packages/daemon/docker/worker.Dockerfile | sed -n 's/^ARG OMP_SHA256=//p' | sed -n 1p)
		omp_digest_from="worker.Dockerfile's ARG OMP_SHA256"
		if [[ -z $omp_sha ]]; then
			omp_sha=$(gh api "repos/$omp_repo/releases/tags/$omp_tag" --jq ".assets[] | select(.name == \"$omp_asset\") | .digest" 2>"$work/omp.err" | sed -n 's/^sha256://p' | sed -n 1p)
			omp_digest_from="the release record of $omp_repo $omp_tag, as mise install reads it"
		fi
		[[ $omp_sha =~ ^[0-9a-f]{64}$ ]] ||
			die "$EX_INFRA" "--omp: no sha256 for $omp_asset at $ref: worker.Dockerfile holds no ARG OMP_SHA256, and the release record answered '$omp_sha' ($(grep -sE 'HTTP|error' "$work/omp.err" | head -n 1))"
	fi
	omp_pin=$pin
	note "--omp: $omp_asset, held to sha256 ${omp_sha:0:12}… from $omp_digest_from"
}
if ((omp)); then omp_read; fi
pr_base_sha="" gh_url="" gh_sha=""
if [[ -n $pr_base ]]; then
	# The pod gets no GitHub token: cybermonklabs/legion is public, so the clone and the fetch need
	# none. A test that reads GitHub with a token, such as check-pr-text.sh under --pr, runs in CI.
	pr_base_sha=$(git ls-remote "$REPO_URL" "refs/heads/$pr_base" | awk '{print $1}')
	[[ $pr_base_sha =~ ^[0-9a-f]{40}$ ]] || die "$EX_USAGE" "--pr-base: $REPO_URL has no branch $pr_base"
	if [[ -n $pr_number ]]; then
		# The pull request must exist: its head ref, read as the base branch is, with no API call.
		# A head that moved past --ref is CI's case too (a run for an earlier push), so it is named
		# and not refused.
		pr_head=$(git ls-remote "$REPO_URL" "refs/pull/$pr_number/head" | awk '{print $1}')
		[[ $pr_head =~ ^[0-9a-f]{40}$ ]] || die "$EX_USAGE" "--pr: $REPO_URL has no pull request $pr_number"
		[[ $pr_head == "$ref" ]] ||
			note "--pr: pull request #$pr_number's head is ${pr_head:0:12}, not --ref; the event payload names --ref as its head"
		note "--pr: the event is that of pull request #$pr_number, GITHUB_REF=refs/pull/$pr_number/merge"
	fi
	# The GitHub CLI of CI's ubuntu-24.04 runner image (its readme lists GitHub CLI 2.104.0), from
	# the release, held to the sha256 of the release's checksums file: its linux_amd64 archive, or
	# for --arch arm64 its linux_arm64 archive.
	gh_url=https://github.com/cli/cli/releases/download/v2.104.0/gh_2.104.0_linux_amd64.tar.gz
	gh_sha=98cb101ad87dbbd3f6b2f2bfcbd43197ccd07643140121d8a9cfaa91eadbc24e
	if [[ $arch == arm64 ]]; then
		gh_url=https://github.com/cli/cli/releases/download/v2.104.0/gh_2.104.0_linux_arm64.tar.gz
		gh_sha=cb34cefc6f4e77b90731374a2b737516bb8f3033c6ca46aa949e5344f68069e3
	fi
	note "--pr-base: $ref merged into $pr_base at ${pr_base_sha:0:12}, with gh 2.104.0 and no GitHub token"
fi

# ---------------------------------------------------------------- the Job
run="$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')"
# rt-store's key: the run's id unless --store-key names one, so a Job run again with the same line
# reads and writes the same names.
((store)) && store_key=${store_key:-$run}
out=${out:-${TMPDIR:-/tmp}/legion-remote-test-$run.log}
mkdir -p "$(dirname "$out")"

session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
if [[ -z $title && -n $session && ${OMP_SESSION_STORAGE:-} != sql ]]; then
	f=$(compgen -G "$HOME/.omp/agent/sessions/*/*_${session}.jsonl" | sed -n 1p || true)
	[[ -n $f ]] && title=$(jq -r -n 'input | .title // empty' "$f" 2>/dev/null || true)
fi
title=${title:-legion-remote-test $mode at ${ref:0:12}}

# Cost at list price, a conservative on-demand figure for the classes' C4D/N4D machines:
# $0.035 per vCPU-hour and $0.0047 per GiB-hour. The expected run is --expect-secs where it is
# given; else the go -timeout, or 20 minutes, plus 10 minutes of start and setup, never above the
# deadline. Each container books its requests, which the node holds for it.
memory_gib() {
	awk -v m="$1" 'BEGIN { if (m ~ /Gi$/) print substr(m, 1, length(m) - 2) + 0; else print (substr(m, 1, length(m) - 2) + 0) / 1024 }'
}
mem_gib=$(memory_gib "$mem_req")
postgres_mem_gib=$(memory_gib "$postgres_mem_req")
# GOMAXPROCS for the test command, which makes --cpus true on both classes. A native class gives
# the test container a cpu.max of test_cpus, and a --load run pins the command to <load> CPUs with
# taskset, so Go reads <load> there and test_cpus otherwise. A gVisor sandbox has neither: the pod
# sees the node's CPUs, the sandbox's own limit is the pod's sum (the test container's, PostgreSQL's
# and NATS's), and nothing enforces --cpus inside it, so Go read 7 where --cpus said 4 and `go test
# -parallel`, which follows GOMAXPROCS, ran 7 tests at once. The value is given on every class, so
# one number is read on both and a timing on the default class is not generous against CI's runner.
gomaxprocs=$((load > 0 ? load : test_cpus))
pod_cpu=$(awk -v c="$cpu_req" -v pg="$postgres_cpu_req" -v n="$nats_cpus" 'BEGIN { print c + pg + n }')
pod_mem=$(awk -v m="$mem_gib" -v pg="$postgres_mem_gib" 'BEGIN { print m + pg + 0.5 }')
if [[ -n $stated_secs ]]; then
	expect_secs=$stated_secs
else
	expect_secs=$(((${go_timeout_secs:-1200}) + 600))
	((expect_secs > deadline)) && expect_secs=$deadline
fi
# A run short enough to round to 0.00 was refused by admission, which reads a zero cost as
# no reservation. Each figure is therefore floored at 0.01, which is the smallest the two
# decimals can say, so a short run states a cost rather than none.
read -r cpu_hours mem_hours cost < <(awk -v c="$pod_cpu" -v m="$pod_mem" -v s="$expect_secs" 'BEGIN {
	h = s / 3600; ch = c * h; mh = m * h; co = c * h * 0.035 + m * h * 0.0047;
	if (ch < 0.01) ch = 0.01; if (mh < 0.01) mh = 0.01; if (co < 0.01) co = 0.01;
	printf "%.2f %.2f %.2f\n", ch, mh, co }')

pod_script=$(
	cat <<'POD'
set -uo pipefail
# The pod's own directory: its log, its diagnostics and the --artifacts stage. It is outside /work,
# so no --artifacts directory, /work/. included, can hold it, and uid 1000, which runs the command,
# cannot read or change it.
install -d -m 0700 /var/lib/legion-remote-test
exec > >(tee -a /var/lib/legion-remote-test/pod.log) 2>&1
t0=$(date +%s)
say() { printf 'legion-remote-test: %s +%ss %s\n' "$(date -u +%H:%M:%SZ)" "$(($(date +%s) - t0))" "$*"; }
gcs_token() { # an access token of this pod's Google account, from the metadata server
	curl -fsS --retry 3 -H 'Metadata-Flavor: Google' \
		http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token |
		sed -E 's/.*"access_token":"([^"]+)".*/\1/'
}
upload() { # $1 a local file, $2 its object name under out/legion/$RT_RUN/, $3 its content type (default text)
	command -v curl >/dev/null || return 1
	local tok precondition=""
	tok=$(gcs_token) || return 1
	[[ ${RT_ONE_SHOT:-0} != 1 || $2 != pod.log ]] || precondition="&ifGenerationMatch=0"
	# Keep brackets and braces in local file paths literal.
	curl -fsS --retry 3 -o /dev/null -X POST -H "Authorization: Bearer $tok" \
		-H "Content-Type: ${3:-text/plain; charset=utf-8}" --globoff --upload-file "$1" \
		"https://storage.googleapis.com/upload/storage/v1/b/$RT_BUCKET/o?uploadType=media&name=out/legion/$RT_RUN/$2$precondition"
}
logged() { # $1 the line that must reach the log before the container exits
	local _
	for _ in 1 2 3 4 5 6 7 8 9 10; do grep -qxF "$1" /var/lib/legion-remote-test/pod.log && return 0; sleep 0.5; done
	return 1
}
finish() { # $1 the last line, $2 the container's exit code
	echo "$1"
	logged "$1"
	if upload /var/lib/legion-remote-test/pod.log pod.log; then say "log copied to gs://$RT_BUCKET/out/legion/$RT_RUN/pod.log"
	else say "could not copy the log to gs://$RT_BUCKET/out/legion/$RT_RUN/pod.log"; fi
	exit "$2"
}
setup_fail() { say "setup failed ($1): $2"; finish "LEGION_REMOTE_TEST_SETUP_FAILED=$1" 3; }
retry() { local n=0; until "$@"; do n=$((n + 1)); ((n >= 4)) && return 1; say "retry $n of: $*"; sleep $((n * 5)); done; }
# bazel_install: for --bazel, the setup that Legion's CI action .github/actions/setup-bazel makes,
# from the rows of .github/ci-tools.yaml that the runner read at --ref: bazelisk as
# /usr/local/bin/bazel, and the Bazel that .bazelversion names in bazelisk's own cache, laid out as
# bazelisk v1.31.0 reads it (downloads/metadata/bazelbuild/<release> holds the sha256 of the
# release, and downloads/sha256/<sha256>/bin/bazel is the binary), so bazelisk downloads nothing.
# Each file is held to its row's sha256. The image holds no Bazel.
bazel_install() {
	local cache=/work/cache/bazelisk/downloads bin
	retry curl -fsSL --max-time 120 "$RT_BAZELISK_URL" -o /work/bazelisk || setup_fail bazel "cannot download $RT_BAZELISK_URL"
	echo "$RT_BAZELISK_SHA  /work/bazelisk" | sha256sum -c --quiet ||
		setup_fail bazel "bazelisk's sha256 is not .github/ci-tools.yaml's $RT_BAZELISK_SHA"
	install -m 0755 /work/bazelisk /usr/local/bin/bazel && rm -f /work/bazelisk ||
		setup_fail bazel "cannot install bazelisk as /usr/local/bin/bazel"
	bin=$cache/sha256/$RT_BAZEL_SHA/bin
	mkdir -p "$bin" "$cache/metadata/bazelbuild" || setup_fail bazel "cannot make bazelisk's cache $cache"
	retry curl -fsSL --max-time 300 "$RT_BAZEL_URL" -o "$bin/bazel" || setup_fail bazel "cannot download $RT_BAZEL_URL"
	echo "$RT_BAZEL_SHA  $bin/bazel" | sha256sum -c --quiet ||
		setup_fail bazel "Bazel's sha256 is not .github/ci-tools.yaml's $RT_BAZEL_SHA"
	chmod 0755 "$bin/bazel" && printf '%s' "$RT_BAZEL_SHA" >"$cache/metadata/bazelbuild/$RT_BAZEL_RELEASE" ||
		setup_fail bazel "cannot write bazelisk's cache $cache"
	say "bazel: bazelisk (sha256 ${RT_BAZELISK_SHA:0:12}…) as /usr/local/bin/bazel, and $RT_BAZEL_RELEASE (sha256 ${RT_BAZEL_SHA:0:12}…) in its cache"
}

say "ref $RT_REF, run $RT_RUN, class $RT_CLASS, image $RT_IMAGE, $(nproc) CPUs visible, kernel $(uname -r), AppArmor $(cat /proc/self/attr/current 2>/dev/null || echo none)"
# UID 1000 is bun in the ordinary image, but can name another account in a browser image.
test_user=$(getent passwd 1000) || setup_fail user "the test image has no passwd account for uid 1000"
test_user=${test_user%%:*}
[[ -n $test_user ]] || setup_fail user "the test image has no passwd account name for uid 1000"
export DEBIAN_FRONTEND=noninteractive
# What the tests spawn that the bun image lacks, as CI's ubuntu-24.04 runner has it: git, gcc, make,
# patch (cybermonklabs/legion's packages/envoy/scripts/forced-order.sh), e2fsprogs (mkfs.ext4,
# which the data-disk tests of cybermonklabs/legion's packages/envoy/infra/gcp run), iproute2 (ss),
# util-linux (flock, setpriv, unshare), procps, psql, python3 with PyYAML (python3-yaml, as the
# runner's system python3), perl (shasum), jq, openssl; and what CI's jobs install themselves:
# tmux, zsh.
pkgs=(git tmux zsh gcc g++ make patch e2fsprogs libc6-dev util-linux procps iproute2 curl ca-certificates postgresql-client-18 python3 python3-yaml perl jq openssl xz-utils)
((RT_LOAD > 0)) && pkgs+=(stress-ng)
# The test image (TEST_IMAGE) holds the other packages and Debian's postgresql-client, version 17,
# but not postgresql-client-18. It also holds Node.js, jj and gh at the pins of its pins.tsv: one
# row a tool, "tool version sha256 of", tab-separated. A download is skipped only
# where the image holds the tool at this runner's own pin: a tool at another pin is downloaded, as
# before. A tool of the image that this run installs nowhere (jj where the ref has no
# .github/ci-tools.yaml row, gh without --pr-base) is removed, so the pod has none, as before. Each
# such decision is one log line that starts "image holds". The CI Bun image has no pins.tsv and
# lacks the packages, and its pod downloads all, with no such line.
pins=/usr/share/legion-remote-test/pins.tsv
pin_of() { # $1 a tool: "<version> <sha256>" of its pins.tsv row, or nothing
	[[ -r $pins ]] && awk -F'\t' -v t="$1" '$1 == t { print $2, $3; exit }' "$pins"
}
pin_text() { # $1 a tool: its pins.tsv row, for a log line
	local v s
	read -r v s <<<"$(pin_of "$1")"
	if [[ -n $s ]]; then printf '%s %s (sha256 %s…)' "$1" "$v" "${s:0:12}"; else printf '%s, with no pins.tsv row,' "$1"; fi
}
held() { # $1 a tool, $2 this runner's sha256 for it, $3 its version or "": whether pins.tsv holds it so
	local v s
	read -r v s <<<"$(pin_of "$1")"
	[[ -n $2 && $s == "$2" && (-z $3 || $v == "$3") ]]
}
if [[ $RT_BROWSER == 1 ]]; then
	say "browser image: apt-get skipped to preserve its browser host packages"
else
	missing=()
	for p in "${pkgs[@]}"; do
		[[ $(dpkg-query -W -f='${db:Status-Abbrev}' "$p" 2>/dev/null) == "ii "* ]] || missing+=("$p")
	done
	if ((${#missing[@]} == 0)); then
		say "image holds all ${#pkgs[@]} apt packages (dpkg-query): apt-get skipped"
	else
		[[ -r $pins ]] && say "image holds $((${#pkgs[@]} - ${#missing[@]})) of the ${#pkgs[@]} apt packages, not ${missing[*]}: apt-get installs them all"
		# Debian trixie's default client is 17. PGDG supplies 18, which can dump the sidecar's server.
		if [[ " ${missing[*]} " == *" postgresql-client-18 "* ]]; then
			# The key download needs curl and CA certificates. The CI Bun image has no curl.
			if [[ " ${missing[*]} " == *" curl "* || " ${missing[*]} " == *" ca-certificates "* ]]; then
				retry apt-get -o APT::Update::Error-Mode=any update -qq >>/var/lib/legion-remote-test/apt.log 2>&1 ||
					setup_fail apt "apt-get update: $(tail -n 5 /var/lib/legion-remote-test/apt.log)"
				retry apt-get install -y -qq --no-install-recommends ca-certificates curl >>/var/lib/legion-remote-test/apt.log 2>&1 ||
					setup_fail apt "apt-get install: $(tail -n 5 /var/lib/legion-remote-test/apt.log)"
			fi
			key=/usr/share/keyrings/legion-pgdg.asc
			retry curl -fsSL --max-time 120 https://www.postgresql.org/media/keys/ACCC4CF8.asc -o "$key" ||
				setup_fail apt "cannot download the PostgreSQL repository key"
			echo "0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76  $key" | sha256sum -c --quiet ||
				setup_fail apt "the PostgreSQL repository key has the wrong sha256"
			codename=$(. /etc/os-release && echo "$VERSION_CODENAME")
			printf 'deb [signed-by=%s] https://apt.postgresql.org/pub/repos/apt %s-pgdg main\n' "$key" "$codename" \
				>/etc/apt/sources.list.d/legion-pgdg.list || setup_fail apt "cannot configure the PostgreSQL repository"
		fi
		# Error-Mode=any makes an index that apt cannot fetch, the PGDG one too, fail the update, so
		# retry runs the update again rather than an install with no index.
		retry apt-get -o APT::Update::Error-Mode=any update -qq >>/var/lib/legion-remote-test/apt.log 2>&1 || setup_fail apt "apt-get update: $(tail -n 5 /var/lib/legion-remote-test/apt.log)"
		retry apt-get install -y -qq --no-install-recommends "${pkgs[@]}" >>/var/lib/legion-remote-test/apt.log 2>&1 ||
			setup_fail apt "apt-get install: $(tail -n 5 /var/lib/legion-remote-test/apt.log)"
	fi
fi
# The absolute name localhost. resolves on CI's runner, whose systemd-resolved answers it itself;
# here glibc's files backend matches only "localhost" and the node's DNS answers NXDOMAIN, which
# failed envoy's cmd/cipher row that dials localhost. (2026-11-23). /etc/hosts carries it too.
grep -qE '[[:space:]]localhost\.([[:space:]]|$)' /etc/hosts || printf '127.0.0.1\tlocalhost.\n::1\tlocalhost.\n' >>/etc/hosts ||
	say "could not add localhost. to /etc/hosts"
# Node as CI's ubuntu-24.04 runner has it on PATH (its readme: Node.js 22.23.5, the default of
# 22.23.5 and 24.22.3), ahead of the bun image's Bun-as-node fallback, which drops the first
# argument of `node -e <script> a b`. From nodejs.org, held to the sha256 of its SHASUMS256.txt.
if [[ $RT_BROWSER == 1 ]]; then
	export PATH="/toolchain/go/bin:/toolchain/bun:$PATH"
	[[ -n ${PLAYWRIGHT_BROWSERS_PATH:-} && -d $PLAYWRIGHT_BROWSERS_PATH ]] ||
		setup_fail browser "the pinned image has no PLAYWRIGHT_BROWSERS_PATH directory"
	for tool in bun bunx node npm initdb pg_ctl pg_config psql; do
		command -v "$tool" >/dev/null || setup_fail browser "the pinned image and toolchain have no $tool on PATH"
	done
	say "browser image: keeping Node $(node --version), browsers at $PLAYWRIGHT_BROWSERS_PATH and PostgreSQL binaries at $(pg_config --bindir)"
else
	export PATH=/toolchain/go/bin:/opt/node/bin:$PATH
	node_version=22.23.5
	node_url=https://nodejs.org/dist/v$node_version/node-v$node_version-linux-x64.tar.xz
	node_sha=cdeb8670a0c81f51b4dc4ac61919f9b1ad917b304bf8221eb939570663d240f8
	if held node "$node_sha" "$node_version" && [[ $(/opt/node/bin/node --version 2>/dev/null) == "v$node_version" ]]; then
		say "image holds $(pin_text node) at this runner's pin: download skipped"
	else
		[[ -r $pins ]] && say "image holds $(pin_text node), not this runner's pin (node $node_version, sha256 ${node_sha:0:12}…): downloading"
		retry curl -fsSL --max-time 120 "$node_url" -o /work/node.tar.xz || setup_fail node "cannot download $node_url"
		echo "$node_sha  /work/node.tar.xz" | sha256sum -c --quiet || setup_fail node "node's archive is not the pinned sha256 $node_sha"
		rm -rf /opt/node && mkdir -p /opt/node && tar -xJf /work/node.tar.xz -C /opt/node --strip-components=1 --no-same-owner && rm -f /work/node.tar.xz ||
			setup_fail node "cannot unpack node"
	fi
	[[ $(command -v node) == /opt/node/bin/node ]] || setup_fail node "node on PATH is $(command -v node), not /opt/node/bin/node"
fi
go version || setup_fail go "no go in /toolchain/go"
if [[ -n $RT_JJ_URL ]]; then
	# The row's digest is of the jj binary, as the pins.tsv row's is: the image's binary is checked too.
	if held jj "$RT_JJ_SHA" "" && echo "$RT_JJ_SHA  /usr/local/bin/jj" | sha256sum -c --quiet >/dev/null 2>&1; then
		say "image holds $(pin_text jj) at this runner's pin (.github/ci-tools.yaml): download skipped"
	else
		[[ -r $pins ]] && say "image holds $(pin_text jj), not this runner's pin (.github/ci-tools.yaml, sha256 ${RT_JJ_SHA:0:12}…): downloading"
		mkdir -p /tmp/jj
		retry curl -fsSL "$RT_JJ_URL" -o /tmp/jj/asset || setup_fail jj "cannot download $RT_JJ_URL"
		if [[ -n $RT_JJ_MEMBER ]]; then tar -xzf /tmp/jj/asset -C /tmp/jj "$RT_JJ_MEMBER" || setup_fail jj "no $RT_JJ_MEMBER in $RT_JJ_URL"; bin=/tmp/jj/$RT_JJ_MEMBER
		else bin=/tmp/jj/asset; fi
		echo "$RT_JJ_SHA  $bin" | sha256sum -c --quiet || setup_fail jj "jj's sha256 is not .github/ci-tools.yaml's $RT_JJ_SHA"
		install -m 0755 "$bin" /usr/local/bin/jj
	fi
elif [[ -r $pins && -e /usr/local/bin/jj ]]; then
	rm -f /usr/local/bin/jj || setup_fail jj "cannot remove the image's /usr/local/bin/jj"
	say "image holds $(pin_text jj), and this ref has no jj row in .github/ci-tools.yaml: removed it, so the pod has no jj"
fi
if [[ $RT_BROWSER == 1 ]]; then
	tmux_note="" browser_note="; optional tmux, zsh and stress-ng are not supplied by browser mode"
else
	tmux_note=", $(tmux -V)" browser_note=""
fi
say "toolchain: $(go version | cut -d' ' -f3), bun $(bun --version), node $(node --version), npm $(npm --version), $(git --version)$tmux_note, $(command -v jj >/dev/null && jj --version | cut -d' ' -f1-2 || echo 'no jj')$browser_note"
if [[ -n $RT_OMP_URL ]]; then
	retry curl -fsSL --max-time 300 "$RT_OMP_URL" -o /work/omp.tar.gz || setup_fail omp "cannot download $RT_OMP_URL"
	echo "$RT_OMP_SHA  /work/omp.tar.gz" | sha256sum -c --quiet || setup_fail omp "the Oh My Pi archive's sha256 is not the pinned $RT_OMP_SHA"
	mkdir -p /work/omp && tar -xzf /work/omp.tar.gz -C /work/omp --strip-components=1 --no-same-owner && rm -f /work/omp.tar.gz ||
		setup_fail omp "cannot unpack the Oh My Pi archive"
	say "Oh My Pi: $(/work/omp/bin/omp --version 2>&1 | head -n 1), LEGION_TEST_OMP=/work/omp/bin/omp"
fi
if [[ -n $RT_GH_URL ]]; then
	if held gh "$RT_GH_SHA" "" && [[ -x /usr/local/bin/gh ]]; then
		say "image holds $(pin_text gh) at this runner's pin: download skipped"
	else
		[[ -r $pins ]] && say "image holds $(pin_text gh), not this runner's pin (sha256 ${RT_GH_SHA:0:12}…): downloading"
		retry curl -fsSL --max-time 120 "$RT_GH_URL" -o /work/gh.tar.gz || setup_fail gh "cannot download $RT_GH_URL"
		echo "$RT_GH_SHA  /work/gh.tar.gz" | sha256sum -c --quiet || setup_fail gh "gh's archive is not the pinned sha256 $RT_GH_SHA"
		tar -xzf /work/gh.tar.gz -C /usr/local --strip-components=1 --no-same-owner --wildcards '*/bin/gh' && rm -f /work/gh.tar.gz ||
			setup_fail gh "cannot unpack gh"
	fi
	say "$(gh --version | head -n 1)"
elif [[ -r $pins && -e /usr/local/bin/gh ]]; then
	rm -f /usr/local/bin/gh || setup_fail gh "cannot remove the image's /usr/local/bin/gh"
	say "image holds $(pin_text gh), and this run installs no gh (no --pr-base): removed it, so the pod has no gh"
fi
[[ -z ${RT_BAZELISK_URL:-} ]] || bazel_install

mkdir -p /work/src && cd /work/src && git init -q && git remote add origin "$RT_REPO"
fetch_fail() { # REF [MARKER]: distinguish a second-tree failure from an unreachable main --ref.
	cat /var/lib/legion-remote-test/fetch.err
	grep -qiE 'not our ref|could not find remote ref|no such remote ref|unadvertised object' /var/lib/legion-remote-test/fetch.err &&
		setup_fail "${2:-ref-unreachable}" "$RT_REPO has no commit $1"
	setup_fail fetch "git fetch of $1 from $RT_REPO failed"
}
if [[ -z $RT_PR_BASE_SHA ]]; then
	retry git fetch -q --depth 1 origin "$RT_REF" 2>/var/lib/legion-remote-test/fetch.err || fetch_fail "$RT_REF"
	git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD || setup_fail checkout "cannot check out $RT_REF"
	[[ $(git rev-parse HEAD) == "$RT_REF" ]] || setup_fail checkout "HEAD is $(git rev-parse HEAD), not $RT_REF"
else
	# The tree CI's pull_request jobs test: actions/checkout's merge ref, the head merged into the
	# base's tip, whose first parent is that tip. Both histories come whole and their files on
	# demand (a blobless fetch), so the merge finds its base.
	retry git fetch -q --filter=blob:none origin "$RT_REF" "$RT_PR_BASE_SHA" 2>/var/lib/legion-remote-test/fetch.err || fetch_fail "$RT_REF or $RT_PR_BASE_SHA"
	git -c advice.detachedHead=false checkout -q --detach "$RT_PR_BASE_SHA" || setup_fail checkout "cannot check out $RT_PR_BASE_SHA"
	who=(-c user.name=legion-remote-test -c user.email=legion-remote-test@users.noreply.github.com)
	if git merge-base --is-ancestor "$RT_REF" "$RT_PR_BASE_SHA"; then
		# A head the base already holds merges to the base's own tree; git merge would answer
		# "Already up to date" and make no commit, so the commit is made directly: the base's tree,
		# first parent the base's tip, and the head as second parent unless it is that tip itself.
		parents=(-p "$RT_PR_BASE_SHA")
		[[ $RT_REF == "$RT_PR_BASE_SHA" ]] || parents+=(-p "$RT_REF")
		merged=$(git "${who[@]}" commit-tree "$RT_PR_BASE_SHA^{tree}" "${parents[@]}" -m "Merge $RT_REF into $RT_PR_BASE_SHA") &&
			git -c advice.detachedHead=false checkout -q --detach "$merged" || setup_fail checkout "cannot make the merge commit"
	else
		git "${who[@]}" merge -q --no-ff --no-edit -m "Merge $RT_REF into $RT_PR_BASE_SHA" "$RT_REF" >/var/lib/legion-remote-test/merge.log 2>&1 ||
			{ cat /var/lib/legion-remote-test/merge.log; setup_fail merge-conflict "$RT_REF does not merge into $RT_PR_BASE ($RT_PR_BASE_SHA) cleanly"; }
	fi
	[[ $(git rev-parse HEAD^1) == "$RT_PR_BASE_SHA" ]] || setup_fail checkout "the merge's first parent is not $RT_PR_BASE_SHA"
	[[ $RT_REF == "$RT_PR_BASE_SHA" || $(git rev-parse HEAD^2 2>/dev/null) == "$RT_REF" ]] ||
		setup_fail checkout "the merge's second parent is not $RT_REF"
	# The event payload, with the fields check-pr-text.sh reads of a pull_request event:
	# pull_request.number (with --pr only, as is the top-level number GitHub writes beside it),
	# pull_request.base.sha and pull_request.head.sha, beside pull_request.base.ref as GitHub writes
	# it. check-daemon-api-contract.sh reads no field of it: it reads GITHUB_EVENT_NAME, and it takes
	# the base from the first parent of the merge commit.
	jq -n --arg base_ref "$RT_PR_BASE" --arg base_sha "$RT_PR_BASE_SHA" --arg head_sha "$RT_REF" --arg pr "$RT_PR" '
		{pull_request: {base: {ref: $base_ref, sha: $base_sha}, head: {sha: $head_sha}}} |
		if $pr == "" then . else {number: ($pr | tonumber)} + . | .pull_request = ({number: ($pr | tonumber)} + .pull_request) end' \
		>/work/event.json || setup_fail event "cannot write the event payload"
	# CI's GITHUB_SHA is GitHub's own merge commit (refs/pull/<n>/merge), which GitHub serves, and a
	# step may fetch it from origin: edited-migrations-base.sh runs `git fetch --depth=2 origin
	# "$GITHUB_SHA"`. GitHub does not hold this pod's merge commit and answers "not our ref", so
	# origin becomes a local stand-in that holds it: a bare repository that borrows this checkout's
	# objects (alternates), carries the base branch, and answers a blobless fetch by sha. GitHub
	# stays the source of the files fetched on demand: the promisor remote `github`, which git asks
	# before origin (extensions.partialClone puts origin last), so no lazy fetch asks the stand-in
	# for a file it lacks.
	pr_merge=$(git rev-parse HEAD)
	{ git init -q --bare /work/origin.git &&
		echo /work/src/.git/objects >/work/origin.git/objects/info/alternates &&
		git -C /work/origin.git config uploadpack.allowFilter true &&
		git -C /work/origin.git config uploadpack.allowAnySHA1InWant true &&
		git -C /work/origin.git update-ref "refs/heads/$RT_PR_BASE" "$RT_PR_BASE_SHA" &&
		{ [[ -z $RT_PR ]] || git -C /work/origin.git update-ref "refs/pull/$RT_PR/merge" "$pr_merge"; } &&
		git -C /work/origin.git cat-file -e "$pr_merge^{commit}" &&
		git config remote.github.url "$RT_REPO" && git config remote.github.promisor true &&
		git config remote.github.partialclonefilter blob:none &&
		git remote set-url origin /work/origin.git && git config remote.origin.promisor true &&
		git config remote.origin.partialclonefilter blob:none && git config extensions.partialClone origin; } ||
		setup_fail origin "cannot make the local stand-in for origin at /work/origin.git"
fi
[[ -d /work/src/$RT_DIR ]] || setup_fail no-dir "$RT_REF has no directory $RT_DIR"
say "checked out $(git log -1 --format='%H %s')"
# --script: the file that the record names is the one that runs. At the checked-out --ref its path
# is one tracked regular file of mode 100755; a symbolic link, of the script or of a directory above
# it, has mode 120000 in the tree and is no such file. In the working tree the path resolves to
# itself inside the checkout. Any other path stops the setup, before the command.
if [[ -n ${RT_SCRIPT:-} ]]; then
	script_entry=$(git ls-tree HEAD -- "$RT_SCRIPT" 2>/dev/null) || script_entry=""
	script_re=$'^100755 blob [0-9a-f]{40,64}\t(.*)$'
	[[ $script_entry =~ $script_re && ${BASH_REMATCH[1]} == "$RT_SCRIPT" ]] ||
		setup_fail script "$RT_SCRIPT is no tracked file of mode 100755 at $RT_REF (git ls-tree gives: ${script_entry:-nothing})"
	script_top=$(realpath -e /work/src) || setup_fail script "cannot resolve /work/src"
	script_real=$(realpath -e "/work/src/$RT_SCRIPT" 2>/dev/null) || script_real=""
	[[ $script_real == "$script_top/$RT_SCRIPT" && -f $script_real ]] ||
		setup_fail script "$RT_SCRIPT does not resolve to itself inside the checkout (it resolves to ${script_real:-nothing})"
	say "--script: $RT_SCRIPT is a tracked file of mode 100755 at $RT_REF"
fi

if [[ -n ${RT_SECOND_REF:-} ]]; then
	mkdir -p /work/second && cd /work/second && git init -q && git remote add origin "$RT_REPO" ||
		setup_fail second-ref "cannot initialize the second checkout"
	retry git fetch -q --depth 1 origin "$RT_SECOND_REF" 2>/var/lib/legion-remote-test/fetch.err || fetch_fail "$RT_SECOND_REF" second-ref
	git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD || setup_fail second-ref "cannot check out $RT_SECOND_REF"
	[[ $(git rev-parse HEAD) == "$RT_SECOND_REF" ]] ||
		setup_fail second-ref "second HEAD is $(git rev-parse HEAD), not $RT_SECOND_REF"
	say "checked out second $(git log -1 --format='%H %s')"
	chown -R 1000:1000 /work/second || setup_fail second-ref "cannot set the second checkout's owner"
	cd /work/src || setup_fail checkout "cannot return to the main checkout"
fi

input_fail() {
	setup_fail input "input $input_name ($input_object#$input_generation): ${1:+$1, }expected sha256 $input_expected, actual sha256 $2"
}
# Any build member may replace an object under in/ (heavy-work.md, "Staging by a rewrite or by
# gcloud storage cp"), so each input is read at its pinned generation and its hash checked.
if [[ -n ${RT_INPUT_SPECS:-} ]]; then
	mkdir -p /work/in || setup_fail input "cannot make /work/in"
	while IFS='=#@' read -r input_name input_object input_generation input_expected; do
		if ! input_tok=$(gcs_token) || [[ -z $input_tok ]]; then
			input_fail 'no access token' unavailable
		fi
		input_path=/work/in/$input_name input_full=in/$input_object
		curl -fsS --max-time 900 --retry 3 -H "Authorization: Bearer $input_tok" -o "$input_path" \
			"https://storage.googleapis.com/storage/v1/b/$RT_BUCKET/o/${input_full//\//%2F}?alt=media&generation=$input_generation" ||
			input_fail 'fetch failed' unavailable
		input_actual=$(sha256sum "$input_path" | cut -d' ' -f1) ||
			input_fail 'hash failed' unavailable
		[[ $input_actual == "$input_expected" ]] ||
			input_fail '' "$input_actual"
		input_size=$(stat -c %s "$input_path") || setup_fail input "cannot read the size of input $input_name"
		say "input $input_name object $input_object generation $input_generation size $input_size sha256 $input_actual"
	done <<<"$RT_INPUT_SPECS"
	chown -R 1000:1000 /work/in || setup_fail input "cannot set the inputs' owner"
fi

# The Oh My Pi the CHECKOUT names, which is not always the one --ref names. The runner resolves
# the pin at --ref and the pod installs that archive before the clone; with --pr-base the tree
# under test is the merge, and a base that moved the pin leaves the merge naming the base's. CI
# installs the pin of the checkout it tests (.github/actions/install-omp reads the merge ref's omp
# row of .github/ci-tools.yaml, or its .omp-pin where it has no such row), so a pod that keeps
# --ref's pin runs the base's tests against the branch's older host and fails tests CI passes.
# Where the two differ the pod installs the checkout's, held to the sha256 the checkout's own omp
# row carries, or with no such row its own worker.Dockerfile. python3 reads the row, as the
# checkout's .github/scripts/ci-tools.sh does. Each decision is one line that starts "Oh My Pi
# pin", so a log says which pin ran. A function, so legion-remote-test_test.sh runs it against
# fixture checkouts.
checkout_omp() {
	# The checkout's omp row: its version, primary and digest, separated by \x1f; nothing where its
	# .github/ci-tools.yaml has no omp row, or it has no such file.
	tree_row=$(python3 -c '
import os, yaml
path = "/work/src/.github/ci-tools.yaml"
document = yaml.safe_load(open(path)) if os.path.exists(path) else None
for row in (document or {}).get("tools") or []:
    if isinstance(row, dict) and row.get("name") == "omp":
        print("\x1f".join("" if row.get(k) is None else str(row[k]) for k in ("version", "primary", "digest")))
        break
' 2>/var/lib/legion-remote-test/omp-row.err) || setup_fail omp-pin "python3 could not read the checkout's .github/ci-tools.yaml: $(tail -n 1 /var/lib/legion-remote-test/omp-row.err)"
	if [[ -n $tree_row ]]; then
		IFS=$'\x1f' read -r tree_version tree_url tree_sha <<<"$tree_row"
		[[ $tree_url =~ ^https://github\.com/([A-Za-z0-9._-]+)/oh-my-pi/releases/download/v([A-Za-z0-9._-]+)/[A-Za-z0-9._-]+$ && ${BASH_REMATCH[2]} == "$tree_version" && $tree_url != *..* ]] ||
			setup_fail omp-pin "the checkout's omp row of .github/ci-tools.yaml gives version '$tree_version' and primary '$tree_url', no Oh My Pi build released at https://github.com/<owner>/oh-my-pi/releases/download/v<version>/"
		tree_pin="github:${BASH_REMATCH[1]}/oh-my-pi@$tree_version" tree_sha_of="its omp row of .github/ci-tools.yaml"
	else
		tree_pin=$(tr -d '[:space:]' </work/src/.omp-pin 2>/dev/null)
		[[ -n $tree_pin ]] || setup_fail omp-pin "the checkout has no omp row in .github/ci-tools.yaml and no .omp-pin, and this run installs an Oh My Pi"
		tree_url="" tree_sha="" tree_sha_of="its worker.Dockerfile's ARG OMP_SHA256"
	fi
	if [[ $tree_pin == "$RT_OMP_PIN" ]]; then
		say "Oh My Pi pin: the checkout names $tree_pin, which is the one installed"
	else
		if [[ -z $tree_url ]]; then
			[[ $tree_pin =~ ^github:([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)@([A-Za-z0-9._-]+)$ && $tree_pin != *..* ]] ||
				setup_fail omp-pin "the checkout's .omp-pin holds '$tree_pin', no github:<owner>/<repo>@<version> pin"
			tree_tag="v${BASH_REMATCH[3]}"
			tree_url="https://github.com/${BASH_REMATCH[1]}/${BASH_REMATCH[2]}/releases/download/$tree_tag/omp-$tree_tag-linux-x64.tar.gz"
			tree_sha=$(sed -n 's/^ARG OMP_SHA256=//p' /work/src/packages/daemon/docker/worker.Dockerfile | sed -n 1p)
		fi
		[[ $tree_sha =~ ^[0-9a-f]{64}$ ]] ||
			setup_fail omp-pin "the checkout names $tree_pin, and $tree_sha_of gives no sha256 to hold that archive to"
		say "Oh My Pi pin: the checkout names $tree_pin, where --ref names $RT_OMP_PIN: installing the checkout's"
		retry curl -fsSL --max-time 300 "$tree_url" -o /work/omp-tree.tar.gz || setup_fail omp-pin "cannot download $tree_url"
		echo "$tree_sha  /work/omp-tree.tar.gz" | sha256sum -c --quiet ||
			setup_fail omp-pin "the checkout's Oh My Pi archive is not the sha256 $tree_sha_of names, $tree_sha"
		rm -rf /work/omp && mkdir -p /work/omp &&
			tar -xzf /work/omp-tree.tar.gz -C /work/omp --strip-components=1 --no-same-owner && rm -f /work/omp-tree.tar.gz ||
			setup_fail omp-pin "cannot unpack the checkout's Oh My Pi archive"
		say "Oh My Pi: $(/work/omp/bin/omp --version 2>&1 | head -n 1) at the checkout's pin, LEGION_TEST_OMP=/work/omp/bin/omp"
	fi
}
if [[ -n $RT_OMP_URL ]]; then checkout_omp; fi

ok=0
for _ in $(seq 1 120); do pg_isready -q -h 127.0.0.1 -p 5432 -U postgres && { ok=1; break; }; sleep 1; done
((ok)) || setup_fail postgres "PostgreSQL did not answer on 127.0.0.1:5432 in 120 s"
ok=0
for _ in $(seq 1 60); do curl -fsS -o /dev/null http://127.0.0.1:8222/healthz && { ok=1; break; }; sleep 1; done
((ok)) || setup_fail nats "nats-server did not answer on 127.0.0.1:8222 in 60 s"
say "services: $(PGPASSWORD=ci psql -h 127.0.0.1 -U postgres -Atc 'select split_part(version(), $$ on $$, 1) || $$, max_connections $$ || current_setting($$max_connections$$) || $$, shared_preload_libraries [$$ || current_setting($$shared_preload_libraries$$) || $$]$$'), nats-server $(curl -fsS http://127.0.0.1:8222/varz | jq -r .version) with JetStream"

mkdir -p /work/home /work/gopath /work/gocache /work/tmp /work/cache
chown -R 1000:1000 /work/src /work/home /work/gopath /work/gocache /work/tmp /work/cache
# RUNNER_TEMP, which GitHub's runner gives every step, and with --pr-base the stand-in for origin,
# are the test user's too.
mkdir -p /work/runner-temp/_runner_file_commands && chown -R 1000:1000 /work/runner-temp
[[ -z $RT_PR_BASE_SHA ]] || chown -R 1000:1000 /work/origin.git
# --bazel: bazel test writes its build event file under /work/out/ordinary, and the command writes
# its query's answer and bazel test's own exit to /work/rt-bazel, as the test user.
if [[ -n ${RT_BAZEL_LABEL:-} ]]; then
	install -d -o 1000 -g 1000 /work/out /work/out/ordinary /work/rt-bazel ||
		setup_fail bazel "cannot make /work/out/ordinary and /work/rt-bazel"
fi
# rt-skips.py: the -skip regex of a --go run, from the module directory: the caller's --skip, joined
# to the tests of the named packages that start a container (directly or through a helper of the
# package: testcontainers, testnats.StartImage*, HubImage, smoke; in the daemon its testnats'
# StartContainer, and any StartNkeyAuthorized* whose name does not end in InProcess), and to the
# tests RT_ENV_SKIPS names for this runtime. Without Docker most such tests panic the whole test
# binary; the daemon's StartContainer fails its test, for want of the image helper that only
# Bazel's container part gives a test. The daemon's StartNkeyAuthorized*InProcess start their NATS
# server inside the test process, so their tests run in the pod. It says each name and why on stderr.
cat >/work/rt-skips.py <<'PY'
import os, re, subprocess, sys

def run(*argv):
    return subprocess.run(argv, capture_output=True, text=True, check=True).stdout

# The module is the directory the run stands in (go.work spans two, so go list -m names both). The
# files read are those go compiles for these tags: a test behind a build tag the run does not set
# is not in the binary and needs no skip.
module = os.getcwd()
tags = os.environ.get("RT_GO_TAGS", "")
try:
    listed = run("go", "list", *(["-tags", tags] if tags else []), "-f",
                 "{{.Dir}}|{{join .GoFiles \" \"}} {{join .TestGoFiles \" \"}} {{join .XTestGoFiles \" \"}}", *sys.argv[1:])
except subprocess.CalledProcessError as e:
    # go test reports the same fault in its own words; no skip is computed for it.
    print(f"legion-remote-test: go list could not list the packages, so no test is skipped: {e.stderr.strip()[-300:]}", file=sys.stderr)
    listed = ""
start = r"testnats\.(StartImage\w*|HubImage)|testcontainers\.|\bsmoke\.(Run|Start|New)\w*\(|\btests3\.Start\("
if os.path.basename(module) == "daemon":
    start += r"|testnats\.(StartNkeyAuthorized(?!\w*InProcess)\w*|StartImage|StartContainer)\("
start = re.compile(start)
# Inside a testnats package itself, URL and JetStream reach testcontainers only where no server is
# named, and the pod names one (LEGION_TEST_NATS_URL), so following testcontainers there would skip
# nearly every test of the fixture. Its own tests start a container through its unconditional
# starters alone: StartImage*, and in the daemon StartContainer and the startContainer it calls,
# which run a NATS server release through the image helper, and any StartNkeyAuthorized* that is
# not an in-process one (in Envoy every StartNkeyAuthorized* is in-process).
fixture_start = re.compile(r"(?<![\w.])StartImage\w*\(" + (r"|(?<![\w.])(StartNkeyAuthorized(?!\w*InProcess)\w*|[Ss]tartContainer)\(" if os.path.basename(module) == "daemon" else ""))
func = re.compile(r"^func (\([^)]*\) )?(\w+)\(", re.M)
table = [line.split("|", 2) for line in os.environ.get("RT_ENV_SKIPS", "").splitlines() if line.strip()]
names = set()
for line in listed.splitlines():
    d, _, compiled = line.partition("|")
    rel = os.path.relpath(d, module)
    bodies = {}
    for n in sorted(set(compiled.split())):
        if n.endswith(".go"):
            src = open(os.path.join(d, n), encoding="utf-8", errors="replace").read()
            marks = [(m.start(), m.group(2)) for m in func.finditer(src)] + [(len(src), None)]
            for (a, name), (b, _) in zip(marks, marks[1:]):
                bodies[name] = bodies.get(name, "") + src[a:b]
    seeds = fixture_start if os.path.basename(d) == "testnats" else start
    hits = {n for n, body in bodies.items() if seeds.search(body)}
    while True:
        grown = {n for n, body in bodies.items() if n not in hits and any(re.search(rf"\b{h}\(", body) for h in hits)}
        if not grown:
            break
        hits |= grown
    found = [(sorted(n for n in hits if n.startswith("Test") and n != "TestMain"), "they start a container, and the pod has no Docker")]
    found += [(tests.split(","), reason) for pkg, tests, reason in table if pkg == rel]
    for tests, reason in found:
        if tests:
            names.update(tests)
            print(f"legion-remote-test: skipping in ./{rel}: {', '.join(tests)} ({reason}; CI runs them)", file=sys.stderr)
auto = "^(" + "|".join(sorted(names)) + ")$" if names else ""
user = os.environ.get("RT_USER_SKIP", "")
if user and auto and "/" in user:
    print("legion-remote-test: --skip names a subtest, so the skips above are not joined to it and those tests run", file=sys.stderr)
    print(user)
else:
    print("|".join(s for s in (user, auto) if s))
PY
# bazel_leg RC: the leg of a --bazel run in the form of a bazel-bep-* artifact of Legion's ci.yaml
# test leg, which its .github/scripts/leg-evidence.sh keeps, for the one label, packed as
# artifacts.tar.gz with each name relative to the leg, and stored. The leg holds ordinary/bep.json,
# bazel test's build event file; under ordinary/testlogs/, each test.log and test.xml that a result
# of the label names; and under ordinary/go-test-events/ the Go ledger: the events file of each
# executed result of a Go label, which go tool test2json makes of the result's test.log, and in
# bazel/remote-1/, go-targets.txt, which names the label where the query finds it a Go test, and
# executed.jsonl, which names each events file. The pod stores the leg only whole, and only where
# bazel test's own exit, as the command wrote it, is RC, the command's exit. The runner reads the
# line that names the stored object and its sha256 for the run record. Any other end is said, and
# changes no exit.
bazel_leg() {
	local own=/var/lib/legion-remote-test t="" q="" go=0 names stage
	local object="gs://$RT_BUCKET/out/legion/$RT_RUN/artifacts.tar.gz"
	if [[ -s /work/rt-bazel/refused ]]; then
		say "--bazel: $(head -c 1000 /work/rt-bazel/refused | tr '\n' ' '): no bazel test ran, and the leg is not stored"
		return 0
	fi
	read -r t </work/rt-bazel/test.rc 2>/dev/null
	if [[ $t != "$1" ]]; then
		say "--bazel: bazel test's own exit is ${t:-not written}, and the command's $1: the leg is not stored"
		return 0
	fi
	if [[ ! -s /work/out/ordinary/bep.json ]]; then
		say "--bazel: bazel test wrote no build event file /work/out/ordinary/bep.json: the leg is not stored"
		return 0
	fi
	read -r q </work/rt-bazel/query.rc 2>/dev/null
	if [[ $q != 0 ]] || ! names=$(jq -rn '
		def listed($name): [.attribute[]? | select(.name == $name) | .stringListValue[]?];
		def inner: listed("tags") | any(.[]; . == "ci-inner");
		[inputs | select(.type == "RULE") | .rule] as $rules
		| [$rules[] | select(.ruleClass == "go_test" and inner) | .name] as $inners
		| $rules[] | select(inner | not)
		| select(.ruleClass == "go_test" or any(listed("data")[]; . as $item | any($inners[]; . == $item)))
		| .name' /work/rt-bazel/query 2>/dev/null); then
		say "--bazel: the bazel query of $RT_BAZEL_LABEL exited ${q:-with no exit written}, or its answer cannot be read, so whether it is a Go test is unknown: the leg is not stored"
		return 0
	fi
	! grep -qxF -e "$RT_BAZEL_LABEL" -e "@@$RT_BAZEL_LABEL" <<<"$names" || go=1
	if ! stage=$(mktemp -d "$own/leg.XXXXXX"); then
		say "--bazel: no stage under $own: the leg is not stored"
		return 0
	fi
	if (cd / && python3 "$own/rt-leg.py" /work/out/ordinary/bep.json "$RT_BAZEL_LABEL" "$go" "$stage/leg") 2>"$stage/err" &&
		tar -C "$stage/leg" -czf "$stage/artifacts.tar.gz" . 2>>"$stage/err"; then
		if upload "$stage/artifacts.tar.gz" artifacts.tar.gz application/gzip; then
			say "--bazel: stored $object, $(stat -c %s "$stage/artifacts.tar.gz") bytes, sha256 $(sha256sum "$stage/artifacts.tar.gz" | cut -d' ' -f1)"
		else
			say "--bazel: could not store $object"
		fi
	else
		say "--bazel: the leg of $RT_BAZEL_LABEL could not be made ($(tail -c 1000 "$stage/err")): the leg is not stored"
	fi
	rm -rf -- "$stage"
}
if [[ -n ${RT_BAZEL_LABEL:-} ]]; then
	cat >/var/lib/legion-remote-test/rt-leg.py <<'PY' || setup_fail bazel "cannot write /var/lib/legion-remote-test/rt-leg.py"
# rt-leg.py BEP LABEL GO LEG: the leg that bazel_leg says, made in the new directory LEG from the
# build event file BEP of bazel test's run of LABEL. GO is 1 where LABEL is a Go test.
import json, os, shutil, subprocess, sys

bep, label, go, leg = sys.argv[1:5]
label = label.removeprefix("@@")
pkg, _, target = label.removeprefix("//").partition(":")
ordinary = os.path.join(leg, "ordinary")
events_dir = os.path.join(ordinary, "go-test-events")
ledger = os.path.join(events_dir, "bazel", "remote-1")
os.makedirs(ledger)
shutil.copyfile(bep, os.path.join(ordinary, "bep.json"))
executed, results = [], 0
with open(bep, "rb") as f:
    lines = f.read().splitlines()
for line in lines:
    try:
        event = json.loads(line)
    except ValueError:
        continue
    i = event.get("id", {}).get("testResult")
    if not i or i.get("label", "").removeprefix("@@") != label:
        continue
    results += 1
    result = event.get("testResult", {})
    # --nobuild_event_json_file_path_conversion keeps each output a file:// path on this machine.
    # Each test.log and test.xml that the result names is kept, and the leg is not made where one
    # is missing or not under a testlogs directory, nor where an executed result of a Go label has
    # no test.log: a leg without them is not whole.
    outputs = {o.get("name"): o.get("uri", "") for o in result.get("testActionOutput", []) if o.get("name") in ("test.log", "test.xml")}
    paths = {}
    for name, uri in sorted(outputs.items()):
        path = uri[7:] if uri.startswith("file://") else ""
        if "/testlogs/" not in path or not os.path.isfile(path):
            sys.exit("the result %s/%s/%s of %s names %s at %r, which is no file under a testlogs directory" % (i.get("run", 1), i.get("shard", 0), i.get("attempt", 1), label, name, uri))
        kept = os.path.join(ordinary, "testlogs", path.split("/testlogs/", 1)[1])
        os.makedirs(os.path.dirname(kept), exist_ok=True)
        shutil.copyfile(path, kept)
        paths[name] = path
    cached = result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely")
    if go == "1" and not cached:
        if "test.log" not in paths:
            sys.exit("the executed result %s/%s/%s of the Go label %s names no test.log" % (i.get("run", 1), i.get("shard", 0), i.get("attempt", 1), label))
        name = "bazel-remote-1-%s-%s-%s-%s-%s.jsonl" % (pkg.replace("/", "-"), target, i.get("run", 1), i.get("shard", 0), i.get("attempt", 1))
        with open(paths["test.log"], "rb") as log:
            converted = subprocess.run(["go", "tool", "test2json"], stdin=log, capture_output=True)
        if converted.returncode:
            sys.exit("go tool test2json could not convert %s: %s" % (paths["test.log"], converted.stderr.decode(errors="replace")[-300:]))
        kept = os.path.join(events_dir, name)
        os.makedirs(os.path.dirname(kept), exist_ok=True)
        with open(kept, "wb") as out:
            out.write(converted.stdout)
        executed.append({"id": i, "events": name})
# A leg with no result of the label binds nothing: Bazel built no test of it, or ran other targets.
if not results:
    sys.exit("the build event file holds no result of %s" % label)
with open(os.path.join(ledger, "go-targets.txt"), "w") as f:
    f.write(label + "\n" if go == "1" else "")
with open(os.path.join(ledger, "executed.jsonl"), "w") as f:
    f.write("".join(json.dumps(x) + "\n" for x in executed))
PY
fi
dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
test_path=/toolchain/go/bin:/opt/node/bin:/work/gopath/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/bun-node-fallback-bin
[[ $RT_BROWSER != 1 ]] || test_path="/work/gopath/bin:$PATH"
test_env=(
	HOME=/work/home "USER=$test_user" "LOGNAME=$test_user" SHELL=/bin/bash LANG=C.UTF-8 TERM=dumb
	"PATH=$test_path"
	GOPATH=/work/gopath GOCACHE=/work/gocache GOMODCACHE=/work/gopath/pkg/mod
	"GOTOOLCHAIN=$RT_GOTOOLCHAIN" 'GOPROXY=https://proxy.golang.org|direct'
	TMPDIR=/work/tmp XDG_CACHE_HOME=/work/cache BUN_INSTALL_CACHE_DIR=/work/cache/bun BUN_RUNTIME_TRANSPILER_CACHE_PATH=0
	"LEGION_TEST_PG_DSN=$dsn" "BROKER_TEST_DATABASE_URL=$dsn" "DISPATCH_TEST_DATABASE_URL=$dsn" "LEGION_E2E_PG_DSN=$dsn"
	LEGION_TEST_NATS_URL=nats://127.0.0.1:4222 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:8222
	TESTCONTAINERS_RYUK_DISABLED=true
	"RT_ROOT=/work/src" "RT_DIR=/work/src/$RT_DIR" "RT_CMD=$RT_CMD"
	"RT_ENV_SKIPS=$RT_ENV_SKIPS" "RT_USER_SKIP=$RT_USER_SKIP"
	# The run's identity, for a command that records where it ran: the pod's name and uid, its Job's
	# name and uid and its namespace (the downward API), and the test container's image.
	"PROOF_POD_NAME=$PROOF_POD_NAME" "PROOF_POD_UID=$PROOF_POD_UID" "PROOF_JOB_NAME=$PROOF_JOB_NAME"
	"PROOF_JOB_UID=$PROOF_JOB_UID" "PROOF_NAMESPACE=$PROOF_NAMESPACE" "PROOF_IMAGE=$PROOF_IMAGE"
	# What GitHub's runner gives every step, whatever the event: the checkout, a scratch directory,
	# and the files a step writes its outputs, environment, PATH additions and job summary to, under
	# the names the runner gives them.
	GITHUB_WORKSPACE=/work/src RUNNER_TEMP=/work/runner-temp
	GITHUB_OUTPUT=/work/runner-temp/_runner_file_commands/set_output
	GITHUB_ENV=/work/runner-temp/_runner_file_commands/set_env
	GITHUB_PATH=/work/runner-temp/_runner_file_commands/add_path
	GITHUB_STEP_SUMMARY=/work/runner-temp/_runner_file_commands/step_summary
)
[[ $RT_BROWSER != 1 ]] || test_env+=("PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH")
# GOMAXPROCS is the CPUs the command may use (the runner's gomaxprocs), so --cpus means the same on
# a gVisor class, which enforces no per-container CPU limit, as on a native one, which does.
test_env+=("GOMAXPROCS=$RT_GOMAXPROCS")
[[ -z ${RT_SECOND_REF:-} ]] || test_env+=(RT_SECOND_ROOT=/work/second)
[[ -z ${RT_INPUT_SPECS:-} ]] || test_env+=(RT_INPUTS=/work/in)
# Only with --omp: the Oh My Pi tests treat an empty LEGION_TEST_OMP as a binary named "", and fail.
[[ -n $RT_OMP_URL ]] && test_env+=(LEGION_TEST_OMP=/work/omp/bin/omp)
# Only with --bazel: bazelisk reads the cache that bazel_install filled, and BAZELISK_VERIFY_SHA256
# holds a download that it would make after all to the bazel row's digest, as setup-bazel sets both.
[[ -z ${RT_BAZEL_LABEL:-} ]] || test_env+=(BAZELISK_HOME=/work/cache/bazelisk "BAZELISK_VERIFY_SHA256=$RT_BAZEL_SHA")
# Only with --pr-base: the names of the pull_request event that CI's lint job gives a script, and
# GITHUB_SHA, the merge commit checked out, which origin, the stand-in above, holds. The pod sets
# JOB_TIMEOUT_MINUTES as CI's job sets it. With --pr, GITHUB_REF is the pull request's merge ref,
# which the stand-in names too; without it, GITHUB_REF is unset, since the run then stands for no
# pull request.
if [[ -n $RT_PR_BASE_SHA ]]; then
	test_env+=("GITHUB_REPOSITORY=${RT_REPO#https://github.com/}"
		GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH=/work/event.json "GITHUB_BASE_REF=$RT_PR_BASE"
		"GITHUB_SHA=$pr_merge" "JOB_TIMEOUT_MINUTES=$RT_DEADLINE_MINUTES")
	[[ -z $RT_PR ]] || test_env+=("GITHUB_REF=refs/pull/$RT_PR/merge")
fi
# Those four files are made empty for the one step text this pod runs, as the runner makes them new
# for each step. Nothing reads them after it: no later step exists for a value written there to
# reach, and no summary is shown.
for f in set_output set_env add_path step_summary; do
	install -m 0644 -o 1000 -g 1000 /dev/null "/work/runner-temp/_runner_file_commands/$f" ||
		setup_fail runner-temp "cannot make /work/runner-temp/_runner_file_commands/$f"
done
# Go's build cache: cache entries are files or executable directories at depth two. Go marks the
# directory, not its executable child, on use (cmd/go/internal/cache.DiskCache.OutputFile).
# The byte and entry limits bound a restore on the 16Gi work volume; the time limits include zone
# and token lookups, retries, archive work and cleanup. The guide records their measurements and
# trade-offs.
RT_GOCACHE_SECONDS=${RT_GOCACHE_SECONDS:-180}
RT_GOCACHE_CLEANUP_SECONDS=${RT_GOCACHE_CLEANUP_SECONDS:-30}
RT_GOCACHE_MAX_COMPRESSED=${RT_GOCACHE_MAX_COMPRESSED:-1073741824}
RT_GOCACHE_MAX_UNPACKED=${RT_GOCACHE_MAX_UNPACKED:-4294967296}
RT_GOCACHE_MAX_MEMBERS=${RT_GOCACHE_MAX_MEMBERS:-65536}
gocache_entries() {
	find /work/gocache -mindepth 2 -maxdepth 2 \
		-path '/work/gocache/[0-9a-f][0-9a-f]/*' -name '*-[ad]' \
		\( -type f -o \( -type d -name '*-d' \) \) "$@" -printf '%P\0'
}
# gocache_bucket: the build I/O bucket of this pod's region, the region of the zone that the
# metadata server gives, in RT_GOCACHE_BUCKETS; else, with status 1, why there is none. The other
# region's bucket never stands in, since each byte of the cache would then cross regions.
gocache_bucket() {
	local zone pair
	if ! zone=$(curl -fsS --retry 3 -H 'Metadata-Flavor: Google' \
		http://metadata.google.internal/computeMetadata/v1/instance/zone 2>/var/lib/legion-remote-test/gocache.err) || [[ -z $zone ]]; then
		echo "the metadata server gave no zone"
		return 1
	fi
	zone=${zone##*/}
	for pair in $RT_GOCACHE_BUCKETS; do
		if [[ ${pair%%=*} == "${zone%-*}" ]]; then
			echo "${pair#*=}"
			return 0
		fi
	done
	echo "zone ${zone:0:100} is in no region of RT_GOCACHE_BUCKETS ($RT_GOCACHE_BUCKETS)"
	return 1
}
gocache_restore() {
	local t bucket tok code transfer_rc gen="" bytes n stage stage_rc detail
	t=$(date +%s)
	if ! bucket=$(gocache_bucket); then
		say "go cache: $bucket; starting empty and not storing"
		return 0
	fi
	if ! tok=$(gcs_token 2>/var/lib/legion-remote-test/gocache.err); then
		say "go cache: token lookup failed; starting empty and not storing"
		return 0
	fi
	code=$(curl -sS --max-time "$RT_GOCACHE_SECONDS" --retry 3 \
		--max-filesize "$RT_GOCACHE_MAX_COMPRESSED" -D /work/gocache.head \
		-o /work/gocache.tar.gz -w '%{http_code}' -H "Authorization: Bearer $tok" \
		"https://storage.googleapis.com/storage/v1/b/$bucket/o/${RT_GOCACHE//\//%2F}?alt=media" 2>/var/lib/legion-remote-test/gocache.err)
	transfer_rc=$?
	if ((transfer_rc != 0)); then
		say "go cache: read failed (curl $transfer_rc, HTTP ${code:-none}, compressed limit $RT_GOCACHE_MAX_COMPRESSED bytes); starting empty and not storing gs://$bucket/$RT_GOCACHE"
	elif [[ $code == 404 ]]; then
		gen=0
		say "go cache: gs://$bucket/$RT_GOCACHE does not exist yet; starting empty"
	elif [[ $code != 200 ]]; then
		say "go cache: read answered HTTP $code; starting empty and not storing gs://$bucket/$RT_GOCACHE"
	else
		gen=$(sed -nE 's/^x-goog-generation: *([0-9]+).*/\1/Ip' /work/gocache.head | tail -n 1)
		bytes=$(stat -c %s /work/gocache.tar.gz)
		if [[ -z $gen || ! $bytes =~ ^[0-9]+$ ]]; then
			gen=""
			say "go cache: read gave no generation or size; starting empty and not storing gs://$bucket/$RT_GOCACHE"
		elif ((bytes > RT_GOCACHE_MAX_COMPRESSED)); then
			gen=""
			say "go cache: compressed archive exceeds $RT_GOCACHE_MAX_COMPRESSED bytes; starting empty and not storing gs://$bucket/$RT_GOCACHE"
		else
			if {
				stage=directory-setup
				install -d -o 1000 -g 1000 /work/gocache.restore 2>/var/lib/legion-remote-test/gocache.restore.err
			} && {
				stage=unpack
				runuser -u "$test_user" -- python3 /work/rt-gocache.py unpack /work/gocache.tar.gz /work/gocache.restore 2>/var/lib/legion-remote-test/gocache.restore.err
			} && {
				stage=test-cache-expiry
				(cd /work/home && runuser -u "$test_user" -- env -i "${test_env[@]}" GOCACHE=/work/gocache.restore go clean -testcache) 2>/var/lib/legion-remote-test/gocache.restore.err
			} && {
				stage=trim-refresh
				runuser -u "$test_user" -- bash -c 'printf "%s\n" "$1" >"$2/trim.txt"' _ "$(date +%s)" /work/gocache.restore 2>/var/lib/legion-remote-test/gocache.restore.err
			} && {
				stage=publication
				mv -T /work/gocache.restore /work/gocache 2>/var/lib/legion-remote-test/gocache.restore.err
			}; then
				n=$(gocache_entries | tr -cd '\0' | wc -c)
				say "go cache: restored gs://$bucket/$RT_GOCACHE, generation $gen: $bytes compressed bytes, $n entries, in $(($(date +%s) - t)) s; expired test results and refreshed trim.txt"
			else
				stage_rc=$?
				# Only local restore stages write this file, never token lookup or curl.
				detail=$(head -c 300 /var/lib/legion-remote-test/gocache.restore.err | tr '\r\n' '  ')
				say "go cache: restore $stage failed (exit $stage_rc)${detail:+: $detail}; starting empty; a store may replace generation $gen of gs://$bucket/$RT_GOCACHE"
			fi
		fi
	fi
	if [[ -n $gen ]]; then
		printf '%s %s %s\n' "$gen" "$(date +%s)" "$bucket" >/var/lib/legion-remote-test/gocache.state
	fi
}
gocache_store() {
	local t gen since bucket n bytes tok code transfer_rc stored_gen
	[[ -f /var/lib/legion-remote-test/gocache.state ]] || return 0
	read -r gen since bucket </var/lib/legion-remote-test/gocache.state
	[[ $gen =~ ^[0-9]+$ && $since =~ ^[0-9]+$ && -n $bucket ]] || return 0
	t=$(date +%s)
	if ! gocache_entries -newermt "@$since" >/work/gocache.list; then
		say "go cache: could not list entries; nothing stored"
		return 0
	fi
	n=$(tr -cd '\0' </work/gocache.list | wc -c)
	if ((n == 0)); then
		say "go cache: no used or new entries remain; nothing stored"
		return 0
	fi
	if ((n > RT_GOCACHE_MAX_MEMBERS)); then
		say "go cache: selection exceeds $RT_GOCACHE_MAX_MEMBERS members; nothing stored"
		return 0
	fi
	# --sh commands and Go's own Trim may delete restored entries. Equal counts cannot prove that
	# names or contents stayed unchanged, so each nonempty selection is stored.
	if ! python3 /work/rt-gocache.py pack /work/gocache.tar.gz /work/gocache /work/gocache.list 2>/var/lib/legion-remote-test/gocache.err; then
		say "go cache: packing failed or exceeded the byte/member limits; nothing stored"
		return 0
	fi
	bytes=$(stat -c %s /work/gocache.tar.gz)
	if ! tok=$(gcs_token 2>/var/lib/legion-remote-test/gocache.err); then
		say "go cache: token lookup failed; nothing stored"
		return 0
	fi
	code=$(curl -sS --max-time "$RT_GOCACHE_SECONDS" --retry 3 -o /var/lib/legion-remote-test/gocache.answer \
		-w '%{http_code}' -X POST -T /work/gocache.tar.gz \
		-H "Authorization: Bearer $tok" -H 'Content-Type: application/gzip' \
		"https://storage.googleapis.com/upload/storage/v1/b/$bucket/o?uploadType=media&name=$RT_GOCACHE&ifGenerationMatch=$gen" 2>/var/lib/legion-remote-test/gocache.err)
	transfer_rc=$?
	if ((transfer_rc != 0)); then
		say "go cache: store failed (curl $transfer_rc, HTTP ${code:-none}); command exit unchanged"
	elif [[ $code == 200 ]]; then
		stored_gen=$(jq -r '.generation // empty' /var/lib/legion-remote-test/gocache.answer 2>/dev/null)
		[[ $stored_gen =~ ^[0-9]+$ ]] || stored_gen=unknown
		say "go cache: stored gs://$bucket/$RT_GOCACHE, generation $stored_gen: $n selected entries, $bytes compressed bytes, in $(($(date +%s) - t)) s"
	elif [[ $code == 412 ]]; then
		say "go cache: not stored: gs://$bucket/$RT_GOCACHE no longer matches generation $gen; a prior upload attempt may already have succeeded"
	else
		say "go cache: store answered HTTP $code; command exit unchanged"
	fi
}
# Run each complete operation in a process group that timeout can terminate, including its curl
# retries, zone and token lookups and archive subprocesses. The generation, the since-time and the
# restore's bucket cross to the store in the state file; test_env and the exported functions cross
# as shell code.
# A timeout cannot change the command's saved rc in the parent shell.
gocache_step() {
	local step=$1 status=0 cleanup_status=0
	local cleanup=(/work/gocache.restore /work/gocache.tar.gz /work/gocache.head /work/gocache.list)
	[[ -n ${RT_GOCACHE:-} ]] || return 0
	timeout --kill-after=1s "${RT_GOCACHE_SECONDS}s" bash -c \
		"set -uo pipefail; $(declare -p test_env)"$'\n''"$@"' _ "gocache_$step" || status=$?
	if ((status != 0)); then
		say "go cache: $step failed or exceeded its ${RT_GOCACHE_SECONDS}s total work budget (exit $status); command exit unchanged"
		[[ $step != restore ]] || cleanup+=(/var/lib/legion-remote-test/gocache.state)
	fi
	timeout --kill-after=1s "${RT_GOCACHE_CLEANUP_SECONDS}s" rm -rf "${cleanup[@]}" || cleanup_status=$?
	if ((cleanup_status != 0)); then
		say "go cache: temporary-file cleanup failed or exceeded ${RT_GOCACHE_CLEANUP_SECONDS}s; partial staging is not used as GOCACHE"
	fi
	return 0
}
if [[ -n ${RT_GOCACHE:-} ]]; then
	# Streaming byte limits apply before a write can exceed its bound. Extraction accepts only
	# relative regular files and directories, and publishes the staging directory only on success.
	cat >/work/rt-gocache.py <<'PY'
import gzip
import os
import resource
import shutil
import sys
import tarfile
import time

compressed_limit = int(os.environ["RT_GOCACHE_MAX_COMPRESSED"])
unpacked_limit = int(os.environ["RT_GOCACHE_MAX_UNPACKED"])
member_limit = int(os.environ["RT_GOCACHE_MAX_MEMBERS"])
chunk = 1024 * 1024
# Many small extended headers can accumulate parser state without large individual reads.
resource.setrlimit(resource.RLIMIT_AS, (256 * 1024 * 1024, 256 * 1024 * 1024))


class BoundedTarInfo(tarfile.TarInfo):
    # CPython's _proc_member hook runs before its PAX/GNU readers buffer a metadata body.
    def _proc_member(self, archive):
        if self.type in (tarfile.XHDTYPE, tarfile.XGLTYPE, tarfile.SOLARIS_XHDTYPE,
                         tarfile.GNUTYPE_LONGNAME, tarfile.GNUTYPE_LONGLINK):
            if self.size > 1024 * 1024:
                raise ValueError("extended header exceeds 1048576 bytes")
        return super()._proc_member(archive)


class Reader:
    def __init__(self, source):
        self.source = source
        self.count = 0
        self.tail = b""

    def read(self, size):
        if size < 0 or size > chunk:
            raise ValueError("unsupported archive read size")
        data = self.source.read(min(size, unpacked_limit - self.count + 1))
        self.count += len(data)
        if self.count > unpacked_limit:
            raise ValueError("unpacked byte limit")
        self.tail = (self.tail + data[-1024:])[-1024:]
        return data


class Writer:
    def __init__(self, target, limit):
        self.target = target
        self.limit = limit
        self.count = 0

    def write(self, data):
        if self.count + len(data) > self.limit:
            raise ValueError("archive byte limit")
        self.count += len(data)
        return self.target.write(data)

    def flush(self):
        self.target.flush()


def member_name(member):
    name = member.name.rstrip("/")
    if (not name or name.startswith("/") or
            any(part in ("", ".", "..") for part in name.split("/")) or
            not (member.isfile() or member.isdir()) or member.issparse()):
        raise ValueError("unsupported archive member")
    return name


def unpack(path, root):
    directories = []
    seen = set()
    with gzip.open(path, "rb") as source:
        bounded = Reader(source)
        with tarfile.open(fileobj=bounded, mode="r|", tarinfo=BoundedTarInfo) as archive:
            for member in archive:
                name = member_name(member)
                if name in seen:
                    raise ValueError("duplicate archive member")
                if len(seen) >= member_limit:
                    raise ValueError("too many archive members")
                if member.size > unpacked_limit:
                    raise ValueError("oversized archive member")
                seen.add(name)
                target = os.path.join(root, name)
                mode = member.mode & 0o777
                if member.isdir():
                    os.makedirs(target, exist_ok=True)
                    directories.append((target, mode | 0o700, member.mtime))
                else:
                    os.makedirs(os.path.dirname(target), exist_ok=True)
                    with archive.extractfile(member) as src, open(target, "xb") as dst:
                        shutil.copyfileobj(src, dst, chunk)
                    os.chmod(target, mode | 0o600)
                    os.utime(target, (member.mtime, member.mtime))
        # Read through the gzip footer: truncation and CRC failures must reject even an archive
        # whose tar end marker was already seen. Count record padding against the byte bound.
        while bounded.read(chunk):
            pass
        if bounded.tail != bytes(1024):
            raise ValueError("missing tar end records")
    for target, mode, mtime in reversed(directories):
        os.chmod(target, mode)
        os.utime(target, (mtime, mtime))


def pack(path, root, names_path):
    count = 0
    stamp = int(time.time()) - 7200

    def selected(member):
        nonlocal count
        member_name(member)
        count += 1
        if count > member_limit or member.size > unpacked_limit:
            raise ValueError("archive member limit")
        member.mtime = stamp
        return member

    with open(names_path, "rb") as names, open(path, "wb") as target:
        compressed = Writer(target, compressed_limit)
        with gzip.GzipFile(filename="", fileobj=compressed, mode="wb", compresslevel=1) as output:
            with tarfile.open(fileobj=Writer(output, unpacked_limit), mode="w|") as archive:
                for name in names.read().split(b"\0"):
                    if name:
                        name = os.fsdecode(name)
                        archive.add(os.path.join(root, name), arcname=name, filter=selected)


try:
    if sys.argv[1] == "unpack":
        unpack(sys.argv[2], sys.argv[3])
    else:
        pack(sys.argv[2], sys.argv[3], sys.argv[4])
except (OSError, EOFError, MemoryError, RecursionError, TypeError, ValueError, tarfile.TarError) as error:
    print(f"go cache archive: {type(error).__name__}: {error}", file=sys.stderr)
    sys.exit(1)
PY
	export t0 test_user RT_GOCACHE_SECONDS RT_GOCACHE_CLEANUP_SECONDS RT_GOCACHE_MAX_COMPRESSED RT_GOCACHE_MAX_UNPACKED RT_GOCACHE_MAX_MEMBERS
	export -f say gcs_token gocache_entries gocache_bucket gocache_restore gocache_store
	gocache_step restore
fi
POD
)
# With --model-gateway, the pod's script goes on here, as root, before the sampler: it writes
# /work/bin/model-token and has uid 1000 run it once. Without it, the script is unchanged.
pod_gateway=""
if ((model_gateway)); then
	pod_gateway=$(
		cat <<'POD'
# --model-gateway: /work/bin/model-token prints an identity token of this pod's Google account for
# the model gateway, asked of the metadata server on each call and stored nowhere, so a provider
# block's key can be `!/work/bin/model-token`. Its stdout is the token alone; a refusal exits 1
# with the reason on stderr. The Job's pod label builds.theorem.dev/model-gateway opens the
# cluster's NetworkPolicy model-gateway: TCP 4000 to the gateway's pods, and nothing else.
model_token_text() {
	printf "#!/bin/sh\naud='%s'\n" "$RT_MODEL_AUDIENCE"
	cat <<'TOKEN'
# /work/bin/model-token, written by legion-remote-test.sh --model-gateway: an identity token of
# this pod's Google account for the audience above, asked of the metadata server on each call and
# stored nowhere. Stdout is the token alone; a refusal exits 1 with its reason on stderr.
url="http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=$aud&format=full"
if ! tok=$(/usr/bin/curl -sS --fail-with-body --max-time 30 --retry 3 -H 'Metadata-Flavor: Google' "$url"); then
	printf 'model-token: the metadata server gave no identity token for audience %s: %.300s\n' "$aud" "$tok" >&2
	exit 1
fi
case $tok in
eyJ*.*.*) printf '%s' "$tok" ;;
*)
	printf 'model-token: the metadata server answered %s bytes that are no identity token\n' "${#tok}" >&2
	exit 1
	;;
esac
TOKEN
}
if ! { mkdir -p /work/bin && model_token_text >/work/bin/model-token && chmod 0755 /work/bin /work/bin/model-token; }; then
	setup_fail model-token "cannot write /work/bin/model-token"
fi
if n=$(runuser -u "$test_user" -- env -i /work/bin/model-token 2>/var/lib/legion-remote-test/model-token.err | wc -c) && ((n > 0)); then
	say "--model-gateway: /work/bin/model-token gave uid 1000 an identity token of $n bytes for audience $RT_MODEL_AUDIENCE"
else
	setup_fail model-token "/work/bin/model-token gave uid 1000 no token: $(head -c 300 /var/lib/legion-remote-test/model-token.err)"
fi
POD
	)
fi
# With --artifacts or --store-key, the pod's script goes on here, as root, before the sampler: it
# writes /work/bin/rt-store, makes the --artifacts directory the test user's, and has uid 1000 list
# the key's names once. Without them, the script is unchanged.
pod_store=""
if ((store)); then
	pod_store=$(
		cat <<'POD'
# --artifacts and --store-key: /work/bin/rt-store, the store of a scored run's files. It takes an
# access token of this pod's own Google account from the metadata server on each call, as upload()
# does, and stores it nowhere. It uses no signed URL and names no other account.
rt_store_text() {
	printf '#!/bin/bash\nbucket=%q\nbase=%q\n' "$RT_BUCKET" "out/legion/scored/$RT_STORE_KEY/"
	cat <<'STORE'
# /work/bin/rt-store, written by legion-remote-test.sh --artifacts or --store-key: the store of a
# run's files under gs://$bucket/$base, with an access token of this pod's own Google account,
# asked of the metadata server on each call and stored nowhere. A name is relative to $base, of
# letters, digits and . _ - /, with no leading or trailing /, no empty segment and no . or ..
# segment; a list prefix is such a name, a name with a trailing /, or nothing.
#   rt-store put <file> <name>   stores <file> as <name>; prints "stored <name> sha256 <hex>"
#   rt-store list <prefix>       prints each stored name under <prefix>, one a line
#   rt-store get <name> <file>   writes <name> to <file>; prints "got <name> sha256 <hex>"
# A refusal exits 1 with its reason on stderr; a usage error exits 2.
set -uo pipefail
PATH=/usr/local/bin:/usr/bin:/bin
fail() { printf 'rt-store: %s\n' "$*" >&2; exit 1; }
usage() { printf 'usage: rt-store put <file> <name> | list <prefix> | get <name> <file>\n' >&2; exit 2; }
named() { [[ $1 =~ ^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$ && /$1/ != */../* && /$1/ != */./* ]]; }
enc() { local s=$1; printf '%s' "${s//\//%2F}"; }
token() {
	local answer
	answer=$(curl -sS --fail-with-body --max-time 30 --retry 3 -H 'Metadata-Flavor: Google' \
		http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token) ||
		fail "the metadata server gave no access token: ${answer:0:300}"
	tok=$(jq -r '.access_token // empty' <<<"$answer" 2>/dev/null)
	[[ -n $tok ]] || fail "the metadata server answered no access_token"
}
case ${1:-} in
put)
	(($# == 3)) || usage
	file=$2 name=$3
	named "$name" || fail "'$name' is no name rt-store takes"
	[[ -f $file && -r $file ]] || fail "no readable file $file"
	size=$(stat -c %s "$file") sum=$(sha256sum "$file" | cut -d' ' -f1)
	token
	# Read the file in blocks instead of holding the complete request body in memory.
	# Keep brackets and braces in local file paths literal.
	answer=$(curl -sS --fail-with-body --max-time 900 --retry 3 -X POST -H "Authorization: Bearer $tok" \
		-H 'Content-Type: application/octet-stream' --globoff --upload-file "$file" \
		"https://storage.googleapis.com/upload/storage/v1/b/$bucket/o?uploadType=media&name=$(enc "$base$name")") ||
		fail "the store of $name failed: ${answer:0:300}"
	stored=$(jq -r '.size // empty' <<<"$answer" 2>/dev/null)
	[[ $stored == "$size" ]] || fail "the store of $name answered size '$stored', and $file holds $size bytes"
	printf 'stored %s sha256 %s\n' "$name" "$sum"
	;;
list)
	(($# == 2)) || usage
	prefix=$2
	[[ -z $prefix ]] || named "${prefix%/}" || fail "'$prefix' is no prefix rt-store takes"
	token
	page=""
	while :; do
		answer=$(curl -sS --fail-with-body --max-time 60 --retry 3 -G -H "Authorization: Bearer $tok" \
			--data-urlencode "prefix=$base$prefix" --data-urlencode 'fields=items(name),nextPageToken' \
			${page:+--data-urlencode "pageToken=$page"} "https://storage.googleapis.com/storage/v1/b/$bucket/o") ||
			fail "the list of $prefix failed: ${answer:0:300}"
		jq -r --arg base "$base" '.items[]?.name | ltrimstr($base)' <<<"$answer" || fail "the list of $prefix answered no JSON"
		page=$(jq -r '.nextPageToken // empty' <<<"$answer")
		[[ -n $page ]] || break
	done
	;;
get)
	(($# == 3)) || usage
	name=$2 file=$3
	named "$name" || fail "'$name' is no name rt-store takes"
	token
	code=$(curl -sS --max-time 900 --retry 3 -o "$file.part" -w '%{http_code}' -H "Authorization: Bearer $tok" \
		"https://storage.googleapis.com/storage/v1/b/$bucket/o/$(enc "$base$name")?alt=media") ||
		{ rm -f "$file.part"; fail "the read of $name failed"; }
	if [[ $code != 200 ]]; then
		body=$(head -c 300 "$file.part" 2>/dev/null)
		rm -f "$file.part"
		fail "the read of $name answered HTTP $code: $body"
	fi
	mv -f "$file.part" "$file" || fail "cannot write $file"
	printf 'got %s sha256 %s\n' "$name" "$(sha256sum "$file" | cut -d' ' -f1)"
	;;
*) usage ;;
esac
STORE
}
if ! { mkdir -p /work/bin && rt_store_text >/work/bin/rt-store && chmod 0755 /work/bin /work/bin/rt-store; }; then
	setup_fail rt-store "cannot write /work/bin/rt-store"
fi
# /work is root's: the --artifacts directory is made here, the test user's, for the command to fill.
if [[ -n ${RT_ARTIFACTS:-} ]] && ! install -d -o 1000 -g 1000 "$RT_ARTIFACTS"; then
	setup_fail artifacts "cannot make $RT_ARTIFACTS"
fi
if names=$(runuser -u "$test_user" -- env -i /work/bin/rt-store list '' 2>/var/lib/legion-remote-test/rt-store.err); then
	say "--store-key: /work/bin/rt-store (RT_STORE) stores under gs://$RT_BUCKET/out/legion/scored/$RT_STORE_KEY/, which holds $(grep -c . <<<"$names") names; uid 1000 listed it"
else
	setup_fail rt-store "uid 1000 could not list gs://$RT_BUCKET/out/legion/scored/$RT_STORE_KEY/: $(head -c 300 /var/lib/legion-remote-test/rt-store.err)"
fi
test_env+=(RT_STORE=/work/bin/rt-store)
POD
	)
fi
# The rest of the pod's script: the sampler, the test command, and the exit line.
pod_run=$(
	if ((one_shot)); then
		cat <<'POD'
# The claim lets at most one pod of this run invoke the command, also after Kueue resumes the Job.
# Refusal must not use finish: it must upload nothing, including a log when no pod.log exists.
claim="out/legion/$RT_RUN/one-shot-claim"
claim_answer=/var/lib/legion-remote-test/one-shot-claim.answer
claim_code=000
if claim_tok=$(gcs_token); then
	claim_code=$(curl -sS --max-time 30 -o "$claim_answer" -w '%{http_code}' -X POST \
		-H "Authorization: Bearer $claim_tok" -H 'Content-Type: text/plain; charset=utf-8' \
		--data-binary "$HOSTNAME $(date -u +%Y-%m-%dT%H:%M:%SZ)" \
		"https://storage.googleapis.com/upload/storage/v1/b/$RT_BUCKET/o?uploadType=media&name=$claim&ifGenerationMatch=0") || claim_code=000
fi
if [[ $claim_code == 200 ]] && jq -e -s --arg name "$claim" \
	'length == 1 and (.[0] | .name == $name and (.generation // "" | length > 0))' \
	"$claim_answer" >/dev/null 2>&1; then
	say "one-shot: pod $HOSTNAME created gs://$RT_BUCKET/$claim"
else
	say "one-shot: gs://$RT_BUCKET/$claim answered HTTP $claim_code; the answer does not confirm the object; command not run"
	echo 'LEGION_REMOTE_TEST_SETUP_FAILED=one-shot-claim'
	logged 'LEGION_REMOTE_TEST_SETUP_FAILED=one-shot-claim'
	exit 3
fi
POD
	fi
	cat <<'POD'

# The sampler: the cgroup this container reads (the sandbox's under gVisor, the container's on a
# native class), every 5 s: seconds, CPU nanoseconds, memory bytes. On cgroup v2 (native) memory is
# the working set, memory.current less inactive_file, as Kubernetes counts it: memory.current and
# memory.peak hold page cache, which reached the limit itself on a native run and hid the use.
sample() {
	local cpu="" mem=""
	if [[ -r /sys/fs/cgroup/cpu.stat ]]; then
		cpu=$(awk '$1 == "usage_usec" {printf "%.0f", $2 * 1000}' /sys/fs/cgroup/cpu.stat)
		mem=$(awk -v cur="$(cat /sys/fs/cgroup/memory.current 2>/dev/null)" '$1 == "inactive_file" {print cur - $2}' /sys/fs/cgroup/memory.stat 2>/dev/null)
	elif [[ -r /sys/fs/cgroup/cpuacct/cpuacct.usage ]]; then
		cpu=$(cat /sys/fs/cgroup/cpuacct/cpuacct.usage); mem=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes 2>/dev/null)
	fi
	echo "$(date +%s) ${cpu:-NA} ${mem:-NA} $(du -sb /pgdata 2>/dev/null | cut -f1)"
}
(while :; do sample >>/var/lib/legion-remote-test/usage.tsv; sleep 5; done) &
sampler=$!

prefix=()
stress=""
if ((RT_LOAD > 0)); then
	cpus=$(awk '/^Cpus_allowed_list/ {print $2}' /proc/self/status | tr ',' '\n' |
		awk -F- '{ if (NF == 2) for (i = $1; i <= $2; i++) print i; else print $1 }' | head -n "$RT_LOAD" | paste -sd, -)
	(($(tr ',' '\n' <<<"$cpus" | wc -l) == RT_LOAD)) || setup_fail load "this container may use fewer than $RT_LOAD CPUs ($cpus)"
	stress-ng --cpu "$RT_LOAD" --taskset "$cpus" --timeout 86400s --metrics-brief >/var/lib/legion-remote-test/stress.log 2>&1 &
	stress=$!
	sleep 2
	say "stress-ng (pid $stress) runs $(pgrep -c -P "$stress") cpu workers, on CPUs: $(for p in $(pgrep -P "$stress"); do taskset -cp "$p" | sed 's/.*: //'; done | sort -u | paste -sd' ' -)"
	prefix=(taskset -c "$cpus")
fi

# What the pod's network carried before the command, every interface but lo (/proc/net/dev): the
# setup's downloads, nearly all through the cluster's Cloud NAT. The +Ns of this line is the setup's
# seconds since the test container started.
say "setup done: since the pod started its network received $(awk 'NR > 2 { sub(/:/, " "); if ($1 != "lo") rx += $2 } END { printf "%.0f", rx }' /proc/net/dev 2>/dev/null) bytes and sent $(awk 'NR > 2 { sub(/:/, " "); if ($1 != "lo") tx += $10 } END { printf "%.0f", tx }' /proc/net/dev 2>/dev/null) bytes, every interface but lo"
say "running in $RT_DIR as uid 1000: $RT_CMD"
if [[ -n ${RT_SCRIPT:-} ]]; then
	# --script: root opens the log, so it holds the script's standard output and error alone, and
	# the test user cannot reach it by its path. The copy taken at the script's end is the log that
	# the pod prints and stores: a process that outlives the script writes to script.out alone.
	"${prefix[@]}" runuser -u "$test_user" -- env -i "${test_env[@]}" bash -c 'cd "$RT_DIR" || exit 2
	eval "$RT_CMD"' </dev/null >/var/lib/legion-remote-test/script.out 2>&1
	rc=$?
	cp /var/lib/legion-remote-test/script.out /var/lib/legion-remote-test/script.log || say "--script: could not copy the script's log"
	cat /var/lib/legion-remote-test/script.log
else
	"${prefix[@]}" runuser -u "$test_user" -- env -i "${test_env[@]}" bash -c '
		cd "$RT_DIR" || exit 2
		echo "legion-remote-test: the test command runs on CPUs $(taskset -cp $$ | sed "s/.*: //")"
		eval "$RT_CMD"'
	rc=$?
fi
say "the test command exited $rc"
sample >>/var/lib/legion-remote-test/usage.tsv
kill "$sampler" 2>/dev/null

# --artifacts: the directory whole, whatever the command's exit, which rc already holds. The archive
# and tar's stderr are written in a stage in the pod's own directory. The stage is removed before
# the Go cache store, to free its disk. A failed pack or store is said, and changes no exit.
if [[ -n ${RT_ARTIFACTS:-} ]]; then
	if stage=$(mktemp -d /var/lib/legion-remote-test/artifacts.XXXXXX); then
		if tar -C "${RT_ARTIFACTS%/*}" -czf "$stage/artifacts.tar.gz" "${RT_ARTIFACTS##*/}" 2>"$stage/artifacts.err"; then
			say "--artifacts: $RT_ARTIFACTS packed, $(stat -c %s "$stage/artifacts.tar.gz") bytes, sha256 $(sha256sum "$stage/artifacts.tar.gz" | cut -d' ' -f1)"
			if upload "$stage/artifacts.tar.gz" artifacts.tar.gz application/gzip; then
				say "--artifacts: stored as gs://$RT_BUCKET/out/legion/$RT_RUN/artifacts.tar.gz"
			else
				say "--artifacts: could not store gs://$RT_BUCKET/out/legion/$RT_RUN/artifacts.tar.gz"
			fi
		else
			say "--artifacts: could not pack $RT_ARTIFACTS: $(head -c 300 "$stage/artifacts.err")"
		fi
		rm -rf -- "$stage"
	else
		say "--artifacts: could not pack $RT_ARTIFACTS: could not make a stage under /var/lib/legion-remote-test"
	fi
fi

# --script: the script's log, whatever its exit. The runner reads the line that names the stored
# object and its sha256 for the run record.
if [[ -n ${RT_SCRIPT:-} ]]; then
	if upload /var/lib/legion-remote-test/script.log script.log; then
		say "--script: stored gs://$RT_BUCKET/out/legion/$RT_RUN/script.log, $(stat -c %s /var/lib/legion-remote-test/script.log) bytes, sha256 $(sha256sum /var/lib/legion-remote-test/script.log | cut -d' ' -f1)"
	else
		say "--script: could not store gs://$RT_BUCKET/out/legion/$RT_RUN/script.log"
	fi
fi
[[ -z ${RT_BAZEL_LABEL:-} ]] || bazel_leg "$rc"

if [[ -n $stress ]]; then
	kill -INT "$stress" 2>/dev/null; wait "$stress" 2>/dev/null
	say "stress-ng's metrics: $(grep -E 'metrc:.* cpu ' /var/lib/legion-remote-test/stress.log | sed 's/.*metrc: //')"
fi
awk -v peakfile="$( [[ -r /sys/fs/cgroup/memory/memory.max_usage_in_bytes ]] && echo /sys/fs/cgroup/memory/memory.max_usage_in_bytes || echo /dev/null)" '
	$2 != "NA" { n++; t[n] = $1; c[n] = $2; if ($3 != "NA" && $3 > mem) mem = $3; if ($4 + 0 > pg) pg = $4 }
	END {
		if (n < 2 || t[n] == t[1]) { print "legion-remote-test: usage: too short to sample"; exit }
		busy = 0
		for (i = 1; i <= n; i++) for (j = i + 1; j <= n; j++) if (t[j] - t[i] >= 60) { r = (c[j] - c[i]) / 1e9 / (t[j] - t[i]); if (r > busy) busy = r; break }
		if ((getline peak < peakfile) > 0 && peak + 0 > mem) mem = peak
		printf "legion-remote-test: usage: %d s, mean %.2f cores, busiest minute %.2f cores, memory peak %.2f GiB (the %s cgroup), PostgreSQL data peak %.2f GiB of its %s volume\n",
			t[n] - t[1], (c[n] - c[1]) / 1e9 / (t[n] - t[1]), busy, mem / 1073741824, ENVIRON["RT_RUNTIME"] == "gvisor" ? "gVisor sandbox" : "test container", pg / 1073741824, ENVIRON["RT_PG_DATA"]
	}' /var/lib/legion-remote-test/usage.tsv
say "disk: $(du -sh /work/src /work/gopath /work/gocache /work/tmp /work/home /work/cache 2>/dev/null | awk '{printf "%s %s, ", $2, $1}')"
# Go's build cache: a failed store is said, and changes no exit.
gocache_step store
finish "LEGION_REMOTE_TEST_EXIT=$rc" 0
POD
)
[[ -z $pod_gateway ]] || pod_script+=$'\n'"$pod_gateway"
[[ -z $pod_store ]] || pod_script+=$'\n'"$pod_store"
pod_script+=$'\n'"$pod_run"

restartable_label='{}'
tolerations='[]'
grace=30
# The node keys that the Job adds to its class's: none for amd64.
arch_selector='{}'
if [[ $class == build-nosandbox-spot ]]; then
	restartable_label='{"theorem.dev/restartable": "true"}'
	tolerations='[{"key": "cloud.google.com/gke-spot", "operator": "Equal", "value": "true", "effect": "NoSchedule"}]'
	grace=25
elif [[ $class == build-arm-spot ]]; then
	# GKE taints each Arm node kubernetes.io/arch=arm64:NoSchedule, and adds its toleration to a pod
	# that selects arm64 nodes and names none. The Job names it, beside Spot's, so GKE writes nothing
	# to the worker's copy of the Job: Kueue ends a Workload whose stored copy a write made unequal
	# to the manager's (agent-infra cluster-grants/managerrequestfloor.go,
	# declareManagerRequestFloor). The class is Spot, so the pod has the grace and the label
	# theorem.dev/restartable of build-nosandbox-spot.
	restartable_label='{"theorem.dev/restartable": "true"}'
	tolerations='[{"key": "kubernetes.io/arch", "operator": "Equal", "value": "arm64", "effect": "NoSchedule"}, {"key": "cloud.google.com/gke-spot", "operator": "Equal", "value": "true", "effect": "NoSchedule"}]'
	grace=25
	arch_selector='{"kubernetes.io/arch": "arm64"}'
fi
# node_arm64: the pod's Node for --arch arm64. The pod's script holds the two pin lines of the
# linux-x64 archive that an amd64 pod installs. This makes them the linux-arm64 archive's, held to
# the sha256 of that release's SHASUMS256.txt, and ends with EX_INFRA unless it finds each line
# exactly once: no arm64 pod gets the amd64 archive. The amd64 pod's script stays as it is.
node_arm64() {
	local pair from to n tab=$'\t' nl=$'\n'
	# shellcheck disable=SC2016 # the pod's bash expands $node_version
	for pair in \
		'node_url=https://nodejs.org/dist/v$node_version/node-v$node_version-linux-x64.tar.xz node_url=https://nodejs.org/dist/v$node_version/node-v$node_version-linux-arm64.tar.xz' \
		'node_sha=cdeb8670a0c81f51b4dc4ac61919f9b1ad917b304bf8221eb939570663d240f8 node_sha=2babb9eb5264860d540849f4b064a6fbdebcdc323657d9d382ce23d313fd5e09'; do
		from=$tab${pair%% *} to=$tab${pair#* }
		n=$(grep -cxF -- "$from" <<<"$pod_script") || n=0
		((n == 1)) ||
			die "$EX_INFRA" "--arch arm64: the pod's script holds the Node pin line '${pair%% *}' $n times, and node_arm64 puts the linux-arm64 archive's in the place of one alone"
		pod_script=${pod_script/"$nl$from$nl"/"$nl$to$nl"}
	done
}
[[ $arch == amd64 ]] || node_arm64
gateway_label='{}'
((model_gateway)) && gateway_label='{"builds.theorem.dev/model-gateway": "true"}'
# A Job names its cluster with the annotation theorem.dev/cluster on its pod template, never with a
# label (legion/references/heavy-work.md, "Run a Job in `builds`", step 2). These runs name dispatch,
# with one annotation for any of them:
# - --model-gateway: the gateway's address that a build pod uses answers only there, since
#   theorem-us-central1 has no namespace model-gateway.
# - --input, --store-key and --artifacts: their objects, which can be large, are in BUCKET, in
#   dispatch's region, so the Job goes to them rather than read or write them across regions. A copy
#   in each region's bucket would not do: an input is staged before the worker is known, at a
#   generation that only that bucket's object has, and spend/sizejob/rescore/stage.sh reads the
#   scored store of rt-store in BUCKET alone.
# - --bazel: its artifacts.tar.gz, which holds every test log of its label and can be large, is in
#   BUCKET too, for the same reason.
# The pod's other objects in BUCKET, its pod.log, the script.log of --script and its one-shot claim,
# are typically a few MB, and need no pin. The watched objects and the run record are the runner's:
# it writes them wherever it runs, whatever the worker.
cluster_pin='{}'
if ((model_gateway || store)) || [[ -n $input_specs || $mode == bazel ]]; then
	cluster_pin=$(jq -nc --arg c "$DISPATCH_CLUSTER" '{"theorem.dev/cluster": $c}')
fi
# --request-limits labels the pod template theorem.dev/cpu-qos: guaranteed, the opt-out of the
# manager's build-cpu-burst (agent-infra cluster-grants/README.md, "The opt-out"), which otherwise
# lowers a CPU request equal to its limit. Its kind is legion-remote-test-timed: the daily reading
# writes no cpu__ row of build-kind-sizes for a namespace, kind and class with a labelled run in its
# window, and without that row build-cpu-burst gives every other run of the kind its default share.
cpu_qos_label='{}' job_kind=legion-remote-test
if ((request_limits)); then
	cpu_qos_label='{"theorem.dev/cpu-qos": "guaranteed"}' job_kind=legion-remote-test-timed
fi

jq -n \
	--arg ns "$NS" --arg session "$session" --arg title "$title" --arg run "$run" --arg ref "$ref" \
	--arg second_ref "$second_ref" --arg input_specs "$input_specs" \
	--argjson ownerLabels "$owner_labels" \
	--arg cost "$cost" --arg cpuh "$cpu_hours" --arg memh "$mem_hours" --argjson deadline "$deadline" \
	--arg class "$class" --arg runtime "$runtime" --argjson restartable "$restartable_label" \
	--argjson tolerations "$tolerations" --argjson grace "$grace" --argjson archSelector "$arch_selector" \
	--arg image_test "$image_test" --arg image_bun "$image_bun" --arg browser "$browser" --arg image_go "$image_go" --arg image_pg "$image_pg" --arg image_nats "$image_nats" \
	--arg cpus "$test_cpus" --arg cpu_req "$cpu_req" --arg mem "$mem" --arg mem_req "$mem_req" --arg eph "$work_disk" \
	--arg pg_data_medium "$postgres_data_medium" --arg pg_data_limit "$postgres_data_limit" --arg pg_eph "$postgres_ephemeral" \
	--arg pg_cpu_req "$postgres_cpu_req" --arg pg_cpu_lim "$postgres_cpus" --arg pg_mem "$postgres_mem" --arg pg_mem_req "$postgres_mem_req" --arg pg_max_connections "$pg_max_connections" \
	--arg nats_cpu_req "$nats_cpu_req" --arg nats_cpu_lim "$NATS_CPU_LIM" --arg nats_mem "$NATS_MEM" --arg toolchain_cpu_req "$toolchain_cpu_req" \
	--arg script "$pod_script" --arg repo "$REPO_URL" --arg bucket "$BUCKET" --arg load "$load" \
	--arg rt_dir "$rt_dir" --arg rt_cmd "$rt_cmd" --arg gotoolchain "$gotoolchain" \
	--arg jj_url "$jj_url" --arg jj_member "$jj_member" --arg jj_sha "$jj_sha" --arg omp_url "$omp_url" --arg omp_sha "$omp_sha" --arg omp_pin "$omp_pin" --arg gomaxprocs "$gomaxprocs" \
	--arg env_skips "$env_skips" --arg user_skip "$user_skip" \
	--arg pr_base "$pr_base" --arg pr_base_sha "$pr_base_sha" --arg pr "$pr_number" --arg gh_url "$gh_url" --arg gh_sha "$gh_sha" \
	--arg deadline_minutes "$((deadline / 60))" --argjson pin "$cluster_pin" --arg kind "$job_kind" \
	--arg tokens "$expected_tokens" --arg audience "$model_audience" --argjson gateway "$gateway_label" --argjson cpuQos "$cpu_qos_label" \
	--arg store_key "$store_key" --arg artifacts "$artifacts" --arg gocache "$gocache" --arg gocache_buckets "$REGION_BUCKETS" \
	--arg default_cpus "$DEFAULT_CPUS" --arg default_mem "$DEFAULT_MEM" --arg one_shot "$one_shot" \
	--arg bazel_label "$bazel_label" --arg bazelisk_url "$bazelisk_url" --arg bazelisk_sha "$bazelisk_sha" \
	--arg bazel_url "$bazel_url" --arg bazel_sha "$bazel_sha" --arg bazel_release "$bazel_release" \
	--arg rt_script "$script_path" '
def envlist($pairs): [$pairs | to_entries[] | {name: .key, value: .value}];
def fieldenv($name; $path): {name: $name, valueFrom: {fieldRef: {apiVersion: "v1", fieldPath: $path}}};
def toolchain_copy($name; $image; $copy): {
  name: $name, image: $image, command: ["/bin/sh", "-c", $copy],
  resources: {requests: {cpu: $toolchain_cpu_req, memory: "1Gi", "ephemeral-storage": "1Gi"}, limits: {cpu: "2", memory: "1Gi", "ephemeral-storage": "1Gi"}},
  volumeMounts: [{name: "toolchain", mountPath: "/toolchain"}]
};
($session | if . == "" then {} else {"theorem.dev/omp-session": .} end) as $sessionLabel |
{
  apiVersion: "batch/v1", kind: "Job",
  metadata: {
    generateName: "legion-rt-", namespace: $ns,
    labels: ({"theorem.dev/kind": $kind, "legion-remote-test/run": $run} + $ownerLabels + $sessionLabel),
    annotations: ({
      "theorem.dev/omp-session-title": $title,
      "theorem.dev/cost-usd": $cost,
      "theorem.dev/expected-cpu-hours": $cpuh,
      "theorem.dev/expected-memory-gib-hours": $memh,
      "legion-remote-test/ref": $ref
    } + (if $tokens == "" then {} else {"theorem.dev/expected-tokens": $tokens} end))
  },
  spec: {
    backoffLimit: (if $one_shot == "1" then 0 else 3 end),
    podReplacementPolicy: "Failed",
    ttlSecondsAfterFinished: 86400,
    activeDeadlineSeconds: $deadline,
    podFailurePolicy: {rules: (
      (if $one_shot == "1" then [] else [{action: "Count", onPodConditions: [{type: "DisruptionTarget"}]}] end)
      + [{action: "FailJob", onExitCodes: {containerName: "test", operator: "In", values: [3, 137]}}]
    )},
    template: {
      metadata: {
        # The labels of a Job do not reach its pods, so the template carries owner, project and lane too.
        # --model-gateway adds builds.theorem.dev/model-gateway, the label the cluster NetworkPolicy
        # model-gateway selects: the pod may then open TCP 4000 to the gateway pods, and nothing more.
        labels: ({"theorem.dev/kind": $kind} + $ownerLabels + $sessionLabel + $restartable + $gateway + $cpuQos),
        annotations: ({
          "theorem.dev/omp-session-title": $title,
          "size.theorem.dev/source": "measured",
          "size.theorem.dev/test": "{\"runs\":4,\"window\":\"2026-12-15..2026-12-15\",\"cpu_mean_p95\":1.82,\"cpu_peak_p95\":8.75,\"mem_peak_max_gib\":4.31,\"mem_peak_max_gib_native\":4.04,\"eph_peak_max_gib\":7.4,\"at\":\"2026-12-15T11:00Z\",\"tool\":\"in-pod cgroup sampler of legion-remote-test.sh, the whole gVisor sandbox; mem_peak_max_gib_native is from internal/launcher runs of 2026-11-23\"}"
        } + $pin)
      },
      spec: ({
        restartPolicy: "Never",
        automountServiceAccountToken: false,
        enableServiceLinks: false,
        activeDeadlineSeconds: $deadline,
        terminationGracePeriodSeconds: $grace,
        nodeSelector: ({"cloud.google.com/compute-class": $class} + $archSelector),
        tolerations: $tolerations,
        volumes: ([
          {name: "work", emptyDir: {sizeLimit: $eph}},
          {name: "toolchain", emptyDir: {sizeLimit: "2Gi"}},
          {name: "pgdata", emptyDir: ((if $pg_data_medium == "" then {} else {medium: $pg_data_medium} end) + {sizeLimit: $pg_data_limit})},
          {name: "pgshm", emptyDir: {medium: "Memory", sizeLimit: "1Gi"}},
          {name: "natsdata", emptyDir: {sizeLimit: "2Gi"}}
        ] + (if $browser == "1" then [{name: "browsershm", emptyDir: {medium: "Memory", sizeLimit: "1Gi"}}] else [] end)),
        initContainers: ([
          {
            name: "postgres", image: $image_pg, restartPolicy: "Always",
            # log_checkpoints=off: a test that makes or drops a database forces an immediate
            # checkpoint, and the default logs each one. The compute spend lane measured 21.2 GiB
            # of Cloud Logging a day from these pods, 97% of it those two lines, about $10.6 a day
            # (dispatch://INFRA-3570/comment/96a2715c-3fac-4a1a-a839-0de8598e0f4c). Errors and
            # FATAL lines are still logged.
            # max_connections=$pg_max_connections: what the Postgres services of CI allow at the
            # ref (pg_max_connections above), so the cmd/dispatch suites meet the server they are
            # sized for; 1000 at a ref without that file.
            # pg_textsearch.compress_segments=off: the Postgres services of CI and the production
            # database set it off, and a test of a search that reads a spilled index fails on a
            # server that compresses its segments. On an image without pg_textsearch the setting
            # does nothing.
            # Each --postgres-setting, in $ARGS.positional (the --args at the end of this call),
            # follows as one more -c, as written and in the order given, every $ doubled as in the
            # command of the test container below. PostgreSQL takes the last value of a name, so a
            # setting can replace max_connections.
            # Do not override shared_preload_libraries here: that removes the preload configured by the image.
            args: (["postgres", "-c", "max_connections=\($pg_max_connections)", "-c", "log_checkpoints=off",
                    "-c", "pg_textsearch.compress_segments=off"]
              + [$ARGS.positional[] | ("-c", gsub("\\$"; "$$"))]),
            # By default initdb trusts every TCP login from loopback (127.0.0.1/32, ::1/128), where
            # the test container connects; the CI service sees the logins of the runner come from
            # the Docker bridge and checks their password. Check them here too.
            env: envlist({POSTGRES_PASSWORD: "ci", POSTGRES_INITDB_ARGS: "--auth-host=scram-sha-256"}),
            resources: {
              requests: {cpu: $pg_cpu_req, memory: $pg_mem_req, "ephemeral-storage": $pg_eph},
              limits: {cpu: $pg_cpu_lim, memory: $pg_mem, "ephemeral-storage": $pg_eph}
            },
            volumeMounts: [{name: "pgdata", mountPath: "/var/lib/postgresql"}, {name: "pgshm", mountPath: "/dev/shm"}]
          },
          {
            name: "nats", image: $image_nats, restartPolicy: "Always",
            # As the uid of the tests, so the store under /data, which the test container mounts too,
            # is theirs to read and plant in: testnats reads the store of an external server, as the
            # pod has, on "this host", at the store_dir its jsz endpoint names.
            securityContext: {runAsUser: 1000, runAsGroup: 1000},
            args: ["nats-server", "-js", "-a", "127.0.0.1", "-p", "4222", "-m", "8222", "-sd", "/data"],
            resources: {
              requests: {cpu: $nats_cpu_req, memory: $nats_mem, "ephemeral-storage": "1Gi"},
              limits: {cpu: $nats_cpu_lim, memory: $nats_mem, "ephemeral-storage": "1Gi"}
            },
            volumeMounts: [{name: "natsdata", mountPath: "/data"}]
          },
          toolchain_copy("go-toolchain"; $image_go; "cp -a /usr/local/go /toolchain/go")
        ] + (if $browser == "1" then [
          toolchain_copy("bun-toolchain"; $image_bun; "mkdir -p /toolchain/bun && cp -pL /usr/local/bin/bun /toolchain/bun/bun && ln -sf bun /toolchain/bun/bunx")
        ] else [] end)),
        containers: [{
          name: "test", image: $image_test,
          # Kubernetes expands $(NAME) and reduces $$ to $ in the command and env values of a
          # container, so every $ is doubled to reach bash as written.
          command: ["/bin/bash", "-c", ($script | gsub("\\$"; "$$"))],
          env: (envlist({
            RT_REF: $ref, RT_RUN: $run, RT_REPO: $repo, RT_BUCKET: $bucket, RT_CLASS: $class, RT_IMAGE: $image_test, RT_BROWSER: $browser,
            RT_RUNTIME: (if $runtime == "" then "native" else $runtime end),
            RT_LOAD: $load, RT_DIR: $rt_dir, RT_CMD: $rt_cmd, RT_GOTOOLCHAIN: $gotoolchain,
            RT_JJ_URL: $jj_url, RT_JJ_MEMBER: $jj_member, RT_JJ_SHA: $jj_sha, RT_OMP_URL: $omp_url, RT_OMP_SHA: $omp_sha, RT_OMP_PIN: $omp_pin,
            RT_GOMAXPROCS: $gomaxprocs,
            RT_ENV_SKIPS: $env_skips, RT_USER_SKIP: $user_skip,
            RT_PR_BASE: $pr_base, RT_PR_BASE_SHA: $pr_base_sha, RT_PR: $pr, RT_GH_URL: $gh_url, RT_GH_SHA: $gh_sha,
            RT_DEADLINE_MINUTES: $deadline_minutes,
            RT_PG_DATA: ($pg_data_limit + (if $pg_data_medium == "" then " disk-backed" else " memory-backed" end))
          } + (if $one_shot == "1" then {RT_ONE_SHOT: $one_shot} else {} end)
            + (if $second_ref == "" then {} else {RT_SECOND_REF: $second_ref} end)
            + (if $input_specs == "" then {} else {RT_INPUT_SPECS: $input_specs} end)
            + (if $audience == "" then {} else {RT_MODEL_AUDIENCE: $audience} end)
            + (if $store_key == "" then {} else {RT_STORE_KEY: $store_key} end)
            + (if $artifacts == "" then {} else {RT_ARTIFACTS: $artifacts} end)
            + (if $bazel_label == "" then {} else {RT_BAZEL_LABEL: $bazel_label, RT_BAZELISK_URL: $bazelisk_url, RT_BAZELISK_SHA: $bazelisk_sha,
                RT_BAZEL_URL: $bazel_url, RT_BAZEL_SHA: $bazel_sha, RT_BAZEL_RELEASE: $bazel_release} end)
            + (if $rt_script == "" then {} else {RT_SCRIPT: $rt_script} end)
            + (if $gocache == "" then {} else {RT_GOCACHE: $gocache, RT_GOCACHE_BUCKETS: $gocache_buckets} end)
            + {PROOF_IMAGE: $image_test} | map_values(gsub("\\$"; "$$")))
            + [fieldenv("PROOF_POD_NAME"; "metadata.name"), fieldenv("PROOF_POD_UID"; "metadata.uid"),
              fieldenv("PROOF_JOB_NAME"; "metadata.labels[\u0027batch.kubernetes.io/job-name\u0027]"),
              fieldenv("PROOF_JOB_UID"; "metadata.labels[\u0027batch.kubernetes.io/controller-uid\u0027]"),
              fieldenv("PROOF_NAMESPACE"; "metadata.namespace")]),
          resources: {
            requests: {cpu: $cpu_req, memory: $mem_req, "ephemeral-storage": $eph},
            limits: {cpu: $cpus, memory: $mem, "ephemeral-storage": $eph}
          },
          volumeMounts: ([
            {name: "work", mountPath: "/work"}, {name: "toolchain", mountPath: "/toolchain"},
            {name: "pgdata", mountPath: "/pgdata", readOnly: true},
            {name: "natsdata", mountPath: "/data"}
          ] + (if $browser == "1" then [{name: "browsershm", mountPath: "/dev/shm"}] else [] end))
        }]
      } + (if $runtime == "" then {} else {runtimeClassName: $runtime} end))
    }
  }
}' --args -- "${postgres_settings[@]}" >"$work/job.json"
	run_selector="legion-remote-test/run=$run"
fi
readonly NS

# ---------------------------------------------------------------- the cluster
# Each kubectl call below names its cluster itself. KUBECTL_ROUTE=off makes a Legion pod's
# /opt/legion/bin/kubectl (legion/kubectlroute/kubectl) change none of them.
export KUBECTL_ROUTE=off
take_credentials() { # CLUSTER REGION FILE: reads.md's get-credentials of CLUSTER into FILE, its output in $work/credentials-CLUSTER.log
	# <&0: Bash gives a command started with & /dev/null as stdin, and gcloud's reauth asks only on a terminal.
	KUBECONFIG=$3 gcloud container clusters get-credentials "$1" --region "$2" --project "$GKE_PROJECT" >"$work/credentials-$1.log" 2>&1 <&0 &
	waited $!
}
# kubectl_text CLUSTER REGION CONTEXT FILE: the start of a kubectl call that a message prints for
# the reader, up to its verb. The reader runs it in a new shell, where no kubeconfig of this run
# remains, so it writes its own first. ${TMPDIR:-/tmp} stays literal, for the reader's shell to expand.
kubectl_text() {
	printf '%s' "KUBECONFIG=\${TMPDIR:-/tmp}/$4 gcloud container clusters get-credentials $1 --region $2 --project $GKE_PROJECT && KUBECONFIG=\${TMPDIR:-/tmp}/$4 kubectl --context $3 -n $NS"
}
# The manager's credentials, taken as this pod's or this box's own Google identity into a
# kubeconfig private to this run: another session's get-credentials cannot switch it.
take_credentials "$MANAGER_CLUSTER" "$MANAGER_REGION" "$work/multikueue-kubeconfig" || {
	cat "$work/credentials-$MANAGER_CLUSTER.log" >&2 || :
	die "$EX_INFRA" "cannot get credentials for the manager $MANAGER_CLUSTER"
}
mk=(env KUBECONFIG="$work/multikueue-kubeconfig" kubectl --context "$MANAGER_CONTEXT" -n "$NS")
mk_text=$(kubectl_text "$MANAGER_CLUSTER" "$MANAGER_REGION" "$MANAGER_CONTEXT" multikueue-kubeconfig)
dry=$("${mk[@]}" create --dry-run=server -f "$work/job.json" -o name 2>&1) ||
	die "$EX_INFRA" "the manager $MANAGER_CLUSTER refused the Job: $dry"
if ((dry_run)); then
	cp "$work/job.json" "${out%.log}.job.json"
	note "dry run passed on the manager $MANAGER_CLUSTER ($dry); the Job is ${out%.log}.job.json; nothing submitted"
	exit 0
fi
# Many sessions create build Jobs at once, and the quota's admission refuses all but one of a burst
# with a Conflict ("the object has been modified") and creates nothing. Such a create, and one cut
# off by the network, is tried again; before each retry the run's own label finds a Job an earlier
# try did create, so no run makes two.
if ((one_shot)) || [[ $mode == bazel || $mode == script ]]; then record_init; fi
for try in 1 2 3 4 5 6; do
	if job=$("${mk[@]}" create -f "$work/job.json" -o jsonpath='{.metadata.name}' 2>"$work/create.err"); then break; fi
	job=$("${mk[@]}" get jobs -l "$run_selector" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
	[[ -n $job ]] && break
	grep -qiE 'Conflict|the object has been modified|timeout|connection (refused|reset)|ServiceUnavailable|Too Many Requests|etcdserver|EOF' "$work/create.err" && ((try < 6)) ||
		die "$EX_INFRA" "the Job was not created: $(tr '\n' ' ' <"$work/create.err")"
	note "the create was refused ($(head -c 160 "$work/create.err")); trying again"
	sleep $((try * 3)) & waited $!
done
# The Job exists: its create answered, or the run's label found it. A one-shot run now owes the
# store of its watched pods (watched_store).
pods_required=$one_shot
[[ $mode != shared ]] || shared_submitted_job=$job
load_note=""
((load > 0)) && load_note=", $load stress-ng workers on the same CPUs"
if [[ $mode == shared ]]; then
	note "job $NS/$job: shared driver; run $run; transport exit is not the native proof verdict"
else
	note "job $NS/$job: $mode at ${ref:0:12} on $class (${runtime:-native}), test container $test_cpus CPU $mem$load_note; run $run"
fi
note "following the log into $out"

# The worker that runs the Job, the kubectl that reads the Job's pods there (wk; wk_text and wk_who
# for a message), and the watch of those pods. Kueue deletes the worker's copy of the Job, with its
# pods, seconds after the Job ends (legion/references/heavy-work.md, "Run a Job in `builds`"), so
# the pods' states come from the watch, which runs in the background until the end, into a file of
# each worker's own.
worker="" worker_now="" uid="" wk=() wk_text="" wk_who="" unread="" cred_note=0 cred_try=0
worker_read_failed=0 worker_read_note=0
# job_gone FILE: the Job is gone from the manager, as the NotFound in FILE says. Its Workload and
# its copy on the worker go with it, so the run ends with that answer. The run has no Job left to
# delete.
job_gone() {
	local name=$job
	if ((one_shot)) && [[ $terminal_observed == '"unknown"' ]]; then
		record_event
		record_hazard_add "$(jq -nc --arg answer "$(tail -n 1 "$1")" '{kind: "job_gone", effect: "unknown", answer: $answer,
			missing: "no terminal pod phase or Job condition was read before the Job was gone, so the deletion cannot be ordered against the pod'"'"'s end"}')"
	fi
	job=""
	die "$EX_INFRA" "the Job $NS/$name is gone from the manager $MANAGER_CLUSTER: $(tail -n 1 "$1")"
}
# worker_read: worker_now, the worker that the Job's Workload names in status.clusterName on the
# manager, found by the Job's uid as job-where finds it. It is empty while no worker has admitted
# the Job. A read that fails keeps the worker already known. When a known worker's Workload is
# gone, a read of the Job tells a Job given back to the manager from a Job deleted there.
# A failed read other than the Job's NotFound does not end the run: the next pass reads again, and
# the read of the Job's end bounds a manager that stays unreachable. While no worker is known and
# the last read failed, the runner cannot tell whether a worker admitted the Job, so the loop
# does not say that none has.
worker_read() {
	local names
	worker_now=$worker
	if [[ -z $uid ]]; then
		"${mk[@]}" get job "$job" -o jsonpath='{.metadata.uid}' >"$work/uid" 2>"$work/worker.err" &
		if ! waited $!; then
			grep -q '(NotFound)' "$work/worker.err" && job_gone "$work/worker.err"
			worker_read_fault
			return 0
		fi
		uid=$(<"$work/uid")
	fi
	[[ -n $uid ]] || return 0
	"${mk[@]}" get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" \
		-o jsonpath='{range .items[*]}{.status.clusterName}{"\n"}{end}' >"$work/workloads" 2>"$work/worker.err" &
	if ! waited $!; then
		worker_read_fault
		return 0
	fi
	names=$(<"$work/workloads")
	worker_read_failed=0
	worker_now=${names%%$'\n'*}
	if [[ -z $worker_now && -n $worker ]]; then
		if job_conditions; then
			record_conditions "$(<"$work/conditions")" 1
		else
			record_conditions "" 0
			grep -q '(NotFound)' "$work/conditions.err" && job_gone "$work/conditions.err"
			worker_now=$worker
		fi
	fi
}
worker_read_fault() { # the error of a failed read is in $work/worker.err
	local now
	now=$(date +%s)
	worker_read_failed=1
	if ((now - worker_read_note >= 60)); then
		worker_read_note=$now
		note "could not read the Job's worker on the manager $MANAGER_CLUSTER ($(tail -n 1 "$work/worker.err")); trying again"
	fi
}
# worker_kubectl: wk for the worker, with credentials taken once the Workload names it. dispatch is
# read, in a pod of dispatch with no KUBECONFIG of its own, with the pod's own in-cluster account;
# elsewhere, a pod whose start sets KUBECONFIG among them, with credentials of this run's own in the
# work directory, as theorem-us-central1 is. It returns 1 when get-credentials fails, and 2 for a
# worker of another name, on which this script reads no pod.
worker_kubectl() {
	local cluster region context file
	case $worker in
	"$DISPATCH_CLUSTER")
		if [[ -n ${KUBERNETES_SERVICE_HOST:-} && -z ${KUBECONFIG:-} ]]; then
			wk=(env -u KUBECONFIG kubectl -n "$NS")
			wk_text="KUBECTL_ROUTE=off kubectl -n $NS" wk_who=" (the pod's own account in $DISPATCH_CLUSTER)"
			return 0
		fi
		cluster=$DISPATCH_CLUSTER region=$DISPATCH_REGION context=$DISPATCH_CONTEXT file=dispatch-kubeconfig
		;;
	"$CENTRAL_CLUSTER")
		cluster=$CENTRAL_CLUSTER region=$CENTRAL_REGION context=$CENTRAL_CONTEXT file=central-kubeconfig
		;;
	*) return 2 ;;
	esac
	take_credentials "$cluster" "$region" "$work/$file" || return 1
	wk=(env KUBECONFIG="$work/$file" kubectl --context "$context" -n "$NS")
	wk_text=$(kubectl_text "$cluster" "$region" "$context" "$file") wk_who=""
}
# watch_start: a watch of the Job's pods on the worker, in the background, appended to the worker's
# own file. The API server ends a watch after 30 to 60 minutes, and kubectl then exits 0: the
# subshell starts the watch again when the server ends it. A kill of the subshell stops the watch,
# since its TERM trap kills kubectl (env execs kubectl, so $k is kubectl itself). Bash resets the
# EXIT trap in a ( ) subshell, so cleanup does not run there.
watch_start() {
	(
		k=""
		trap 'kill "$k" 2>/dev/null; exit 0' TERM
		while :; do
			"${wk[@]}" get pods -l "batch.kubernetes.io/job-name=$job" --watch -o json >>"$work/pods-$worker.watch" 2>>"$work/watch.err" &
			k=$!
			wait "$k" || true
			sleep 5
		done
	) </dev/null >/dev/null 2>>"$work/watch.err" &
	watch=$!
}
latest_pods() {
	jq -s 'reduce .[] as $p ({}; .[$p.metadata.name] = $p) | [.[]] | sort_by(.metadata.creationTimestamp)'
}
# watch_pods FILE...: the last state that the watches printed of each pod, oldest pod first,
# as one JSON array. jq -c prints each whole object of each file, and stops at one still being written.
watch_pods() {
	local f
	for f; do jq -c . "$f" 2>/dev/null || true; done | latest_pods
}
pod_line() { # [PODS]: newest pod of PODS, a watch_pods array, else of the worker's watch: name phase main-container-state reason node
	[[ -n $worker ]] || return 0
	if (($#)); then printf '%s\n' "$1"; else watch_pods "$work/pods-$worker.watch"; fi | jq -r --arg container "$main_container" '
		last // empty |
		((.status.containerStatuses // []) | map(select(.name == $container)) | first // {}) as $c |
		((.status.initContainerStatuses // []) | map(select(.state.waiting.reason // "" | test("Err|BackOff|Invalid"))) | first // {}) as $i |
		[.metadata.name, (.status.phase // "-"),
		 ($c.state // {} | keys | first // "none"),
		 ($c.state.waiting.reason // $c.state.terminated.reason // $i.state.waiting.reason //
		  ((.status.conditions // []) | map(select(.status == "False" and .reason != null)) | first | .reason) // "-"),
		 (.spec.nodeName // "-")] | @tsv'
}
# job_pods: the name of each pod that the watch on any worker printed, once each, oldest first.
job_pods() {
	watch_pods "$work"/pods-*.watch | jq -r '.[].metadata.name'
}
job_conditions() { # the read of the Job's end, into $work/conditions and its error into $work/conditions.err
	"${mk[@]}" get job "$job" -o jsonpath="$END_JSONPATH" >"$work/conditions" 2>"$work/conditions.err" &
	waited $!
}
# The log follow runs in the background, and the loop goes on reading the Job's end on the manager
# while it runs: a follow can stop writing and never exit while the pod runs on to its end, and the
# runner then still ends with the stored log's exit code. follow_reap collects the exit of a follow
# that has ended; one that exits other than 0 stopped reading before the pod's end, and the runner
# says so, with the last line the follow wrote to stderr. follow_noted: the runner said that the
# follow of followed stopped; follow_from: the size of --out when that follow started.
follow_reap() {
	local rc=0
	if [[ -z $follow ]] || kill -0 "$follow" 2>/dev/null; then return 0; fi
	wait "$follow" || rc=$?
	follow=""
	((rc == 0)) && return 0
	follow_noted=1
	note "the follow of pod $followed stopped (exit $rc: $(tail -n 1 "$work/logs.err")): the runner reads the Job's end on the manager, and --out becomes the pod's stored log at the end"
}
# follow_stop WHEN: the end of a follow that still runs WHEN, once it has written nothing to --out
# for 30 s, read in the loop's waits of 5 s, so a follow that still reads the rest of the log goes
# on. A follow that still runs then stopped writing: the runner says so, and when --out last grew,
# and stops it with SIGKILL, which also ends a process that a SIGSTOP holds.
follow_stop() {
	local idle=0 size grown last
	size=$(wc -c <"$out")
	while :; do
		follow_reap
		[[ -n $follow ]] || return 0
		((idle < 6)) || break
		sleep 5 & waited $!
		grown=$(wc -c <"$out")
		if [[ $grown == "$size" ]]; then idle=$((idle + 1)); else size=$grown idle=0; fi
	done
	kill -s KILL "$follow" 2>/dev/null || :
	wait "$follow" 2>/dev/null || :
	follow=""
	follow_noted=1
	last=$(date -u -r "$out" +%H:%M:%SZ) || last=unknown
	note "the follow of pod $followed still ran $1, and --out had not grown for 30 s, since $last: the runner stopped it, and --out becomes the pod's stored log"
}

: >"$out"
followed="" follow_from=0 follow_noted=0 last_pod="" last_note=0 bad_since=0 attempt=0 conds_bad_since=0 conds_note=0
while :; do
	worker_read
	if [[ $worker_now != "$worker" ]]; then
		watch_stop
		[[ -z $worker ]] || note "the worker $worker gave the Job back to the manager $MANAGER_CLUSTER"
		worker=$worker_now wk=() wk_text="" wk_who="" last_pod="" cred_try=0
		[[ -z $worker ]] || note "the manager $MANAGER_CLUSTER placed the Job on the worker $worker"
	fi
	if [[ -n $worker ]] && ((${#wk[@]} == 0)) && (($(date +%s) - cred_try >= 60)); then
		wrc=0
		worker_kubectl || wrc=$?
		((wrc != 1)) || cred_try=$(date +%s)
		if ((wrc == 2)) && [[ $unread != "$worker" ]]; then
			unread=$worker
			note "this script reads no pod on the worker $worker: it waits for the Job's end on the manager and copies the log from the bucket"
		elif ((wrc == 1 && $(date +%s) - cred_note >= 60)); then
			cred_note=$(date +%s)
			note "cannot get credentials for the worker $worker ($(tail -n 1 "$work/credentials-$worker.log")); trying again, and reading the Job's end on the manager"
		fi
	fi
	if ((${#wk[@]})) && { [[ -z $watch ]] || ! kill -0 "$watch" 2>/dev/null; }; then watch_start; fi
	pod="" phase="" cstate="" reason="" node=""
	if ((one_shot)); then
		record_read_pods
		IFS=$'\t' read -r pod phase cstate reason node < <(pod_line "$record_pods") || pod=""
	else
		IFS=$'\t' read -r pod phase cstate reason node < <(pod_line) || pod=""
	fi
	if [[ -n $pod ]]; then last_pod=$pod; fi
	# Kueue can resume a suspended Job with a new pod. The claim gate stops its command.
	# The client's second-pod stop also deletes the Job on workers whose pods it reads.
	if ((one_shot)); then
		mapfile -t job_pod_names < <(job_pods)
		if ((${#job_pod_names[@]} > 1)); then
			kept=""
			((keep_job)) && kept=", in spite of --keep-job"
			# A Job left on the manager would start another pod.
			keep_job=0
			die "$EX_INFRA" "--one-shot: the Job started a second pod, ${job_pod_names[1]}, after the pod ${job_pod_names[0]}: the run is unknown, and the runner deletes the Job$kept, so that it starts no further pod"
		fi
	fi
	if [[ -n $pod && $pod != "$followed" && ($cstate == running || $cstate == terminated) ]] && ((${#wk[@]})); then
		[[ -z $follow ]] || follow_stop "once the pod $pod ran"
		attempt=$((attempt + 1))
		note "attempt $attempt: pod $pod on node $node runs the test"
		((attempt > 1)) && printf '\n==== attempt %d: pod %s ====\n' "$attempt" "$pod" >>"$out"
		if ((one_shot)); then command_pod=$pod command_worker=$worker; fi
		follow_from=$(wc -c <"$out") follow_noted=0
		"${wk[@]}" logs -f "pod/$pod" -c "$main_container" >>"$out" 2>>"$work/logs.err" &
		follow=$! followed=$pod
	fi
	follow_reap
	# A NotFound ends the run: a Job deleted on the manager does not come back. Any other failed
	# read is tried again, for 600 s at most once no follow runs; while one runs, with no bound.
	if job_conditions; then
		conds=$(<"$work/conditions") conds_bad_since=0
		record_conditions "$conds" 1
	else
		record_conditions "" 0
		grep -q '(NotFound)' "$work/conditions.err" && job_gone "$work/conditions.err"
		conds="" now=$(date +%s)
		if [[ -n $follow ]]; then
			conds_bad_since=0
		elif ((!conds_bad_since)); then
			conds_bad_since=$now
		fi
		conds_err=$(tail -n 1 "$work/conditions.err")
		((!conds_bad_since || now - conds_bad_since < 600)) ||
			die "$EX_INFRA" "cannot read the Job's end on the manager $MANAGER_CLUSTER for $((now - conds_bad_since)) s: $conds_err"
		if ((now - conds_note >= 60)); then
			conds_note=$now
			note "could not read the Job's end on the manager $MANAGER_CLUSTER ($conds_err); trying again"
		fi
	fi
	if [[ $conds == *Complete:* || $conds == *Failed:* ]]; then break; fi
	now=$(date +%s)
	if [[ $reason =~ (ErrImagePull|ImagePullBackOff|InvalidImageName|CreateContainerConfigError) ]]; then
		((bad_since)) || bad_since=$now
		((now - bad_since < 180)) || die "$EX_INFRA" "pod $pod cannot start: $reason for $((now - bad_since)) s ($wk_text describe pod $pod$wk_who)"
	else
		bad_since=0
	fi
	if ((now - last_note >= 60)) && [[ $cstate != running ]]; then
		if [[ -z $worker ]]; then
			((worker_read_failed)) || note "waiting: the manager $MANAGER_CLUSTER holds the Job, and no worker has admitted it yet"
		else
			note "waiting: pod ${pod:-none yet} on $worker ${phase:-} ${cstate:-} ${reason:-}"
		fi
		last_note=$now
	fi
	# While the follow runs, the Job's end is read every 30 s, and at once after the follow ends.
	if [[ -n $follow ]]; then
		for ((pass = 0; pass < 6; pass++)); do
			kill -0 "$follow" 2>/dev/null || break
			sleep 5 & waited $!
		done
	else
		sleep 5 & waited $!
	fi
done
job_ended=1
follow_stop "after the Job's end"
watch_stop
note "job ended: $conds"

if [[ $mode == shared ]]; then
	shared_capture || die "$EX_INFRA" "shared transport is unknown without the complete actual manager Job record"
	shared_status=$shared_record_state
	[[ -n $followed ]] || shared_status=unknown
	cp "$out" "$out.attempts"
	printf -- '---- the last %s lines of %s ----\n' "$tail_n" "$out" 2>/dev/null || :
	tail -n "$tail_n" "$out" 2>/dev/null || (($? < 128))
	note "shared transport $shared_status; this is not the native proof verdict"
	note "native checks require their owning artifact oracle and the complete fixed execution evidence"
	note "registered shared clauses may use: $(q loadgen envoy-judge -check '<registered-check>' -bucket "$BUCKET" -results-folder "$shared_folder" -run "$run" -job-record "$out.manager-job.json")"
	exit_chosen=1 end_code=0
	[[ $shared_status == complete ]] || end_code=$EX_INFRA
	exit "$end_code"
fi

# The whole log: the pod's own copy in the bucket, else the newest pod's log on the worker (10 MiB at
# most), which Kueue has most often deleted by then, else the stream this script followed.
log_src="gs://$BUCKET/out/legion/$run/pod.log"
gcloud storage cp --no-user-output-enabled "$log_src" "$work/pod.log" 2>"$work/cp.err" &
if ! waited $!; then
	note "no log in $log_src ($(tr '\n' ' ' <"$work/cp.err" | cut -c1-200)); reading the pod's log instead"
	if [[ -n $last_pod ]] && ((${#wk[@]})) && { "${wk[@]}" logs "pod/$last_pod" -c test >"$work/pod.log" 2>/dev/null & waited $!; }; then
		log_src="$wk_text logs pod/$last_pod -c test$wk_who"
	else
		cp "$out" "$work/pod.log"
		log_src="the stream this script followed"
	fi
fi
# A follow that ended before the pod's end and drew no line, such as one that exits 0 when the API
# server closes the stream: what it read has no exit line, where the pod's own log has one. The
# followed pod must be the newest pod the watch saw (last_pod, which a move to another worker
# empties), or the stored log can be another pod's. The last read of the Job's Workload must have
# answered too: while those reads fail, a move goes unseen and leaves last_pod as it was.
if [[ -n $followed && $followed == "$last_pod" && $follow_noted == 0 && $worker_read_failed == 0 && $log_src != "the stream this script followed" ]]; then
	tail -c +$((follow_from + 1)) "$out" >"$work/followed.last"
	if ! grep -aqE '^LEGION_REMOTE_TEST_EXIT=[0-9]+$' "$work/followed.last" && grep -aqE '^LEGION_REMOTE_TEST_EXIT=[0-9]+$' "$work/pod.log"; then
		note "the follow of pod $followed ended before the pod's end: it read no LEGION_REMOTE_TEST_EXIT line, and --out is the pod's stored log"
	fi
fi
# --out becomes one pod's own copy, and a pod that was evicted, or that a restart replaced,
# uploads none: its lines would be lost. <out>.attempts keeps the followed stream of every
# attempt, in order: the first attempt's lines first, and each later attempt's after its
# "==== attempt N" line (N from 2), so a Job's earlier pods stay readable (rig.sh check-stored
# needs every pod's `stored` lines).
cp "$out" "$out.attempts"
cp "$work/pod.log" "$out"

if ((store)); then
	note "--store-key: rt-store's names are under gs://$BUCKET/out/legion/scored/$store_key/"
	[[ -z $artifacts ]] || note "--artifacts: $artifacts, if the pod stored it, is gs://$BUCKET/out/legion/$run/artifacts.tar.gz (the log names its sha256)"
fi
rc_line=$(grep -aE '^LEGION_REMOTE_TEST_EXIT=[0-9]+$' "$out" | tail -n 1 || true)
setup_line=$(grep -aE '^LEGION_REMOTE_TEST_SETUP_FAILED=' "$out" | tail -n 1 || true)
# A write that fails, such as to a closed stdout, goes on to the exit, and says nothing on stderr;
# a tail that a signal kills ends the run (exit 75).
printf -- '---- the last %s lines of %s ----\n' "$tail_n" "$out" 2>/dev/null || :
tail -n "$tail_n" "$out" 2>/dev/null || (($? < 128))
printf -- '----\n' 2>/dev/null || :
# A refused replacement leaves the earlier pod's stored log intact, including any exit line.
one_shot_failed=0
if ((one_shot)) && [[ $conds == *Failed:* ]]; then one_shot_failed=1; fi
if [[ -n $rc_line ]] && ((!one_shot_failed)); then
	rc=${rc_line#*=}
	exit_chosen=1
	if ((rc != 0)); then
		fails=$(grep -m 40 -aE '^(--- FAIL|FAIL($|[[:space:]])|panic:|\(fail\) )' "$out" || true)
		[[ -z $fails ]] || printf -- '---- failure lines ----\n%s\n----\n' "$fails" 2>/dev/null || :
	fi
	note "full log: $out (copied from $log_src)"
	note "exit $rc: the test command's own exit code, read from the log"
	[[ $mode != bazel && $mode != script ]] || bound_record "$rc"
	record_decision none
	end_code=$rc
	exit "$rc"
fi
# The pod lines: the last state that the watch on each worker printed of each pod, since the worker
# holds no pod of the Job once it ends.
diag=""
for f in "$work"/pods-*.watch; do
	[[ -s $f ]] || continue
	wname=${f#"$work/pods-"}
	wname=${wname%.watch}
	lines=$(watch_pods "$f" | jq -r --arg w "$wname" '.[] |
		"pod \(.metadata.name) on \($w): \(.status.phase) \(.status.reason // "")" ,
		((.status.initContainerStatuses // []) + (.status.containerStatuses // []) | .[] |
		 "  \(.name): \(.state | tostring)")' | cut -c1-300 || true)
	[[ -z $lines ]] || diag+=${diag:+$'\n'}$lines
done
note "full log: $out (copied from $log_src)"
[[ -z $diag ]] || printf '%s\n' "$diag" >&2 || :
if ((one_shot_failed)); then
	die "$EX_INFRA" "--one-shot: the Job ended with $conds: the run is unknown, even if an earlier pod's log has an exit line"
fi
if [[ $setup_line == *=ref-unreachable ]]; then die "$EX_UNREACHABLE" "the pod could not fetch $ref from $REPO_URL"; fi
if [[ $setup_line == *=no-dir ]]; then die "$EX_USAGE" "$ref has no directory $rt_dir"; fi
die "$EX_INFRA" "no exit line in the log: ${setup_line:-the Job ended with $conds}"
