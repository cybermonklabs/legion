#!/usr/bin/env bash
# K9: a Legion daemon's boot against the secrets broker, reproduced with real processes, so the
# daemon's paced pod-session registration writes are compared with the base's on one fixture.
# The driver, TestBrokerBootRecoveryLive (packages/daemon/internal/daemon/
# broker_boot_recovery_live_test.go, built with -tags e2e), runs two real cipherd processes on
# one PostgreSQL database behind two real nginx sidecars in Docker, each held to a CPU quota with
# --cpus, the real Dispatch introspecting broker tokens at about 29 a second through 180 live role
# tokens, token exchanges at about 15 a second, 630 fixture pods with 1,900 fixture sessions, and
# the daemon's own registrar (brokerRegistrar over cipher.Client) writing every registration,
# through the timeline of the case it is given. scripts/e2e/docs/broker-boot-recovery.md says
# what each case drives, what each condition line checks and how this script reads them.
#
# Run from a checkout of the pull request's head on a Linux host with go, psql, python3,
# docker, git, tar, curl, jq, flock and cmp, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/broker-boot-recovery.sh [--evidence-dir <dir>] [--nginx-image <ref>]
# With no --case it makes the whole of K9: it reads the merge base of HEAD with main from
# GitHub's anonymous compare (lib/merge-base.sh), fetches that one commit when the checkout lacks
# it, and runs --case all on the candidate (the checkout, --cpus 0.2 and one nginx worker) and on
# the base (the merge base's daemon packages, --cpus 0.1 and worker_processes auto), then
# --case upgrade, --case stall and --case cancel on the candidate, and prints one verdict line.
# Where the merge base is the checkout itself, as on main, it runs the candidate's cases alone and
# says that no base differs. One run by hand:
#   bash scripts/e2e/broker-boot-recovery.sh --case restart|replace|all|upgrade|stall|cancel \
#     [--legion-under-test <dir>] [--nginx-cpu <cores>] [--nginx-workers <n|auto>] ...
# --legion-under-test names the checkout whose daemon code the run drives, by default this one;
# another one, such as a worktree of the base commit, is copied from its HEAD commit into a scratch
# tree with this checkout's driver beside its daemon packages. --nginx-cpu and --nginx-workers
# default to the candidate's 0.2 and 1. --nginx-image is the sidecars' image, pinned by digest,
# by default the copy of nginx:1.27-alpine in .github/ci-images.yaml's package, by the digest below.
#
# Both sides run the same driver source, the same three external binaries (cipherd, Dispatch and
# dev-oidc-issuer, which this script builds once from this checkout), the same fixture and the
# same resources but for the sidecars' quota and worker count. The driver prints each binary's
# SHA-256 under its side's name, and a run whose binaries are not the ones built is a harness
# failure. The base's tree is a `git archive` of the merge base with this checkout's driver files
# copied in and the base's adapter (lib/broker-boot-recovery-base.go.txt) written over the
# candidate's (broker_boot_recovery_adapter_live_test.go); no candidate production code goes in.
# LEGION_E2E_REPO_ROOT names this checkout to both sides. The run refuses a head whose daemon code
# is the base's, since the two runs would then compare nothing, and a head that changes
# packages/envoy, whose broker client both sides' drivers link.
#
# The driver prints one `K9_CONDITION <name> PASS|FAIL <details>` line for each condition; this
# script prints them under the run's name and judges each run by them, never by its exit status
# alone. The candidate's all and upgrade must pass every condition; the base's all must fail
# introspection-availability, having counted introspection deadlines and Dispatch's 503
# BROKER_UNAVAILABLE answers, after setup, fixture-load, timeline-complete and sidecar-cpu passed,
# with nr_throttled grown on every sidecar from minute 2 to the end; the stall must fail
# introspection-availability after setup, fixture-load, timeline-complete and stall-observed
# passed; the cancel's counts must match. A failed build, a test that skipped or matched nothing,
# a missing component and a failed setup or load are never a control that bit. After each run's
# verdict the script reads that run's Docker cleanup apart from it (docker_cleanup_of): a run whose
# reaper left no clean record ends the script as a harness failure, never a pass of K9.
#
# LEGION_TEST_PG_DSN is required and names the PostgreSQL every database of the run is made on;
# lib/loopback-dsn.sh's require_loopback_env refuses a host that is not this machine's, reading
# the DSN by its name so `bash -x` traces no credential. BROKER_BOOT_RECOVERY_EVIDENCE_DIR, or
# --evidence-dir, names the evidence directory, by default a fresh one under TMPDIR, kept and
# printed: one directory for each run, with its go test log, one CSV row for each broker call,
# the fixture's metadata, the registrars' logs, each sidecar's cgroup v2 cpu.stat reads and kernel
# listen-queue reads, the journal of the run's Docker objects (docker-objects) and every
# component's log, none holding a token.
# The fixture's tokens, keys and the sidecars' certificate stay in scratch the run removes.
#
# Exit 0 is K9's pass, or a run by hand that ended as its case expects of a candidate. Exit 2 is
# an input the run refuses: a missing tool, a Docker that does not answer, a Docker that does not
# run its containers under cgroup v2 or whose probe container of the nginx image at --cpus 0.1
# --memory 256m reads no nr_periods, nr_throttled or throttled_usec in /sys/fs/cgroup/cpu.stat,
# a missing or non-loopback LEGION_TEST_PG_DSN, an argument it does not take, or, with no --case,
# a compare or a fetch of the base commit that failed. Exit 1 is every other failure, each named by
# its step, a run whose Docker cleanup is not clean among them (cleanup HARNESS); a run by hand of
# the base's timeline or of --case stall exits 1 as K9 expects, its line under the run's name
# saying whether it failed as expected.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=arguments

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
# retry_fetch, for the base tree's Go modules, which the job's module download of this checkout
# does not cover.
# shellcheck source=.github/scripts/ci-retry.sh
. "$root/.github/scripts/ci-retry.sh"

refuse() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 2; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: bash scripts/e2e/broker-boot-recovery.sh [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
       bash scripts/e2e/broker-boot-recovery.sh --case restart|replace|all|upgrade|stall|cancel
         [--legion-under-test <dir>] [--nginx-cpu <cores>] [--nginx-workers <n|auto>]
         [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
With no --case it runs the whole of K9 and prints one verdict line. LEGION_TEST_PG_DSN must name
a loopback PostgreSQL server.
EOF
}

# The sidecars' default image: .github/ci-images.yaml's copy of nginx:1.27-alpine, by digest.
default_image=ghcr.io/cybermonklabs/legion/ci@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10
daemon_dir=packages/daemon/internal/daemon
# The driver's files, which the base's tree takes from this checkout as they are, and the
# adapter file, the one place the two sides differ. broker_boot_recovery_docker_test.go is the
# owner of each case's Docker objects and its reaper; that owner's tests against a fake docker
# (broker_boot_recovery_docker_owner_test.go) are no part of the driver and stay out of the base.
driver_files=(
  broker_boot_recovery_diagnostics_test.go
  broker_boot_recovery_capture_test.go
  broker_boot_recovery_origin_test.go
  broker_boot_recovery_proxy_test.go
  broker_boot_recovery_kernel_test.go
  broker_boot_recovery_docker_test.go
  broker_boot_recovery_lifecycle_live_test.go
  broker_boot_recovery_live_test.go
  broker_boot_recovery_infra_live_test.go
  broker_boot_recovery_network_live_test.go
  broker_boot_recovery_observe_live_test.go
  broker_dispatch_setup_live_test.go
)
adapter_file=broker_boot_recovery_adapter_live_test.go
base_adapter=scripts/e2e/lib/broker-boot-recovery-base.go.txt
# The conditions a passing timeline case and a matching cancel control print, each PASS.
timeline_conditions=(setup fixture-load timeline-complete introspection-availability sidecar-cpu write-bounds
  role-trades live-row-freshness write-accounting authorization)
cancel_conditions=(setup fixture-load timeline-complete cancel-queued cancel-stop-flight cancel-end-flight
  write-accounting authorization)

case_name='' under_test='' nginx_cpu='' nginx_workers='' nginx_image=$default_image
evidence=${BROKER_BOOT_RECOVERY_EVIDENCE_DIR:-}
while [ "$#" -gt 0 ]; do
  case $1 in
    -h | --help)
      usage
      exit 0
      ;;
    --case | --legion-under-test | --nginx-cpu | --nginx-workers | --nginx-image | --evidence-dir)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 needs a value"
      case $1 in
        --case) case_name=$2 ;;
        --legion-under-test) under_test=$2 ;;
        --nginx-cpu) nginx_cpu=$2 ;;
        --nginx-workers) nginx_workers=$2 ;;
        --nginx-image) nginx_image=$2 ;;
        --evidence-dir) evidence=$2 ;;
      esac
      shift 2
      ;;
    *) refuse "it takes no argument '$1' (--help lists the arguments)" ;;
  esac
done
case $case_name in
  '' | restart | replace | all | upgrade | stall | cancel) ;;
  *) refuse "--case $case_name names no case: restart, replace, all, upgrade, stall or cancel" ;;
esac
if [ -z "$case_name" ] && { [ -n "$under_test" ] || [ -n "$nginx_cpu" ] || [ -n "$nginx_workers" ]; }; then
  refuse "--legion-under-test, --nginx-cpu and --nginx-workers choose one run by hand, beside --case"
fi
nginx_cpu=${nginx_cpu:-0.2}
nginx_workers=${nginx_workers:-1}
[[ $nginx_cpu =~ ^[0-9]*\.?[0-9]+$ && $nginx_cpu =~ [1-9] ]] || refuse "--nginx-cpu $nginx_cpu is not a number of cores above 0"
[[ $nginx_workers =~ ^([1-9][0-9]*|auto)$ ]] || refuse "--nginx-workers $nginx_workers is neither a count above 0 nor auto"
[[ $nginx_image =~ ^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$ ]] || refuse "--nginx-image $nginx_image is not an image pinned by its sha256 digest"
if [ -n "$under_test" ]; then
  [ -d "$under_test/packages/daemon" ] || refuse "--legion-under-test $under_test holds no packages/daemon"
  under_test=$(cd "$under_test" && pwd)
else
  under_test=$root
fi

work=''
# The prefix of the names of every Docker object a run makes (BROKER_BOOT_RECOVERY_CONTAINERS: the
# driver names each object <prefix>-<case>-<128 random bits>-<role>), so that a person can read
# which run made an object. Nothing finds or removes an object by it: each case's reaper removes
# the objects it created, by the ID each create printed or by the exact name chosen before it.
containers="broker-boot-recovery-$$"
summary=''

# finish removes the run's scratch, which holds the builds, the base's tree, the fixture's tokens
# and keys and the sidecars' certificate, keeps the evidence, and prints the last line. It touches
# no Docker object.
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    rm -rf -- "$work" || true
  fi
  run_verdict "$status" \
    "broker boot recovery e2e: PASS in $((SECONDS - started))s: $summary (evidence: $evidence)" \
    "broker boot recovery e2e: FAIL at $check after $((SECONDS - started))s${evidence:+ (evidence: $evidence)}"
}
trap 'finish "$?"' EXIT

check=prerequisites
for tool in go psql python3 docker git tar curl jq flock cmp; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
docker info >/dev/null 2>&1 || refuse "docker does not answer, and the nginx sidecars run in it"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the broker and Dispatch run on (postgres://<user>@<host>:<port>/<database>?sslmode=disable)"
# lib/loopback-dsn.sh's require_loopback_dsn says why these three are cleared first.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" || refuse "$db_host"
psql_env LEGION_TEST_PG_DSN -X -q -t -c 'select 1' >/dev/null 2>&1 || refuse "the PostgreSQL LEGION_TEST_PG_DSN names does not answer"

check=evidence
if [ -z "$evidence" ]; then
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/broker-boot-recovery-evidence.XXXXXXXX")
fi
mkdir -p "$evidence" || fail "could not make the evidence directory $evidence"
evidence=$(cd "$evidence" && pwd)
chmod 700 "$evidence"
work=$(mktemp -d "${TMPDIR:-/tmp}/broker-boot-recovery.XXXXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/tmp"
echo "Evidence: $evidence"

base_sha=''
if [ -z "$case_name" ]; then
  check='merge base'
  head=$(git -C "$root" rev-parse HEAD) || refuse "could not read HEAD"
  compare=$(curl -sS --max-time 60 -o "$work/compare.json" -w '%{http_code}' \
    -H 'Accept: application/vnd.github+json' "https://api.github.com/repos/cybermonklabs/legion/compare/main...$head") ||
    refuse "could not read GitHub's compare of main...$head"
  base_sha=$(merge_base_sha "$compare" "$work/compare.json") || refuse "GitHub's compare of main...$head gave no usable merge base"
  if [ "$base_sha" = "$head" ]; then
    echo "No base differs: $head is its own merge base with main, so the candidate's cases run alone"
    base_sha=''
  else
    fetch_base_commit "$root" "$base_sha" || refuse "could not fetch $base_sha from origin"
    echo "Base commit: $base_sha"
  fi
fi

check=build
declare -A built
for name in cipherd dispatch dev-oidc-issuer; do
  go -C "$root/packages/envoy" build -o "$work/bin/$name" "./cmd/$name" || fail "the head's ./cmd/$name did not build"
  built[$name]=$(sha256sum "$work/bin/$name" | cut -d' ' -f1)
  echo "Built $name, sha256 ${built[$name]}"
done

check=image
docker pull -q "$nginx_image" >/dev/null || fail "could not pull $nginx_image"

check=cgroup
# The sidecar-cpu condition reads each sidecar's throttling from its cgroup v2 cpu.stat, so the
# run refuses a Docker that cannot give it, and says what it found.
cgroup_version=$(docker info --format '{{.CgroupVersion}}' 2>/dev/null) || cgroup_version=''
[ "$cgroup_version" = 2 ] ||
  refuse "docker runs its containers under cgroup version '$cgroup_version', not 2: the sidecars' CPU figures are read from cgroup v2's cpu.stat"
probe=$(docker run --rm --cpus 0.1 --memory 256m --entrypoint cat "$nginx_image" /sys/fs/cgroup/cpu.stat 2>&1) ||
  refuse "a probe container of $nginx_image at --cpus 0.1 --memory 256m could not read /sys/fs/cgroup/cpu.stat: $probe"
for figure in nr_periods nr_throttled throttled_usec; do
  grep -q "^$figure " <<<"$probe" ||
    refuse "a probe container of $nginx_image at --cpus 0.1 --memory 256m reads no $figure in /sys/fs/cgroup/cpu.stat: $probe"
done
echo "Docker runs cgroup v2: a probe container of the sidecars' image at --cpus 0.1 --memory 256m reads nr_periods, nr_throttled and throttled_usec in /sys/fs/cgroup/cpu.stat"

# install_driver TREE copies this checkout's driver into TREE's package daemon, with the adapter
# TREE's daemon code takes: the candidate's where TREE's supervise package has BindingWrite, and
# the base's otherwise. It prints which.
install_driver() {
  local tree=$1 file
  for file in "${driver_files[@]}"; do
    cp "$root/$daemon_dir/$file" "$tree/$daemon_dir/$file" || return 1
  done
  if grep -qs '^func BindingWrite(' "$tree"/packages/daemon/internal/supervise/*.go; then
    cp "$root/$daemon_dir/$adapter_file" "$tree/$daemon_dir/$adapter_file" || return 1
    echo candidate
  else
    cp "$root/$base_adapter" "$tree/$daemon_dir/$adapter_file" || return 1
    echo base
  fi
}

# build_driver TREE OUT builds the driver against TREE's daemon packages.
build_driver() {
  go -C "$1/packages/daemon" test -c -tags e2e -o "$2" ./internal/daemon/
}

# run_case NAME SIDE TREE BINARY CASE CPU WORKERS runs the driver BINARY, built in TREE, for one
# case, its evidence in NAME's own directory, and sets case_status to its exit status.
case_status=0
run_case() {
  local name=$1 side=$2 tree=$3 binary=$4 scenario=$5 cpu=$6 workers=$7 timeout=45m
  case $scenario in stall | cancel) timeout=15m ;; esac
  mkdir -p "$evidence/$name" "$work/tmp/$name"
  echo "== $name: --case $scenario against the $side's daemon code, nginx --cpus $cpu, worker_processes $workers"
  set +e
  (
    cd "$tree/$daemon_dir" || exit 1
    BROKER_BOOT_RECOVERY_RUN=1 BROKER_BOOT_RECOVERY_CASE="$scenario" BROKER_BOOT_RECOVERY_ARM="$side" \
      BROKER_BOOT_RECOVERY_DIR="$evidence/$name" BROKER_BOOT_RECOVERY_CONTAINERS="$containers-$name" \
      BROKER_BOOT_RECOVERY_NGINX_CPU="$cpu" BROKER_BOOT_RECOVERY_NGINX_WORKERS="$workers" \
      BROKER_BOOT_RECOVERY_NGINX_IMAGE="$nginx_image" BROKER_BOOT_RECOVERY_CIPHERD_BIN="$work/bin/cipherd" \
      BROKER_BOOT_RECOVERY_DISPATCH_BIN="$work/bin/dispatch" BROKER_BOOT_RECOVERY_ISSUER_BIN="$work/bin/dev-oidc-issuer" \
      LEGION_E2E_REPO_ROOT="$root" TMPDIR="$work/tmp/$name" \
      "$binary" -test.run '^TestBrokerBootRecoveryLive$' -test.v -test.count=1 -test.timeout "$timeout" 2>&1 |
      tee "$evidence/$name/go-test.log"
  )
  case_status=$?
  set -e
}

# verdict_of LOG NAME prints condition NAME's verdict in LOG, its last line, or missing.
verdict_of() {
  awk -v name="$2" '$1 == "K9_CONDITION" && $2 == name { verdict = $3 } END { print (verdict == "" ? "missing" : verdict) }' "$1"
}

# details_of LOG NAME prints condition NAME's details in LOG, one JSON object.
details_of() {
  awk -v name="$2" '$1 == "K9_CONDITION" && $2 == name { details = $0; sub(/^K9_CONDITION [^ ]+ [^ ]+ /, "", details) } END { print details }' "$1"
}

# show_conditions NAME LOG prints each condition line of LOG under the run's name.
show_conditions() {
  awk -v run="$1" '$1 == "K9_CONDITION" { line = $0; sub(/^K9_CONDITION [^ ]+ [^ ]+ /, "", line); print run ": " $3 " " $2 " " line }' "$2"
}

# show_data NAME LOG prints kernel and pass-through counts as evidence, not conditions.
show_data() {
  awk -v run="$1" '$1 == "K9_DATA" && ($2 == "sidecar-listen" || $2 == "pass-through-502") { print run ": " $0 }' "$2"
}

# binaries_of LOG SIDE checks that the run of SIDE ran the three binaries this script built, and
# prints what it found.
binaries_of() {
  local name got
  for name in cipherd dispatch dev-oidc-issuer; do
    got=$(awk -v side="$2" -v name="$name" '$1 == "K9_BINARY" && $2 == side && $3 == name { print $4 }' "$1")
    if [ "$got" != "${built[$name]}" ]; then
      printf 'the %s ran %s %s, not the %s built' "$2" "$name" "${got:-unrecorded}" "${built[$name]}"
      return 1
    fi
  done
  printf 'the %s ran the built cipherd, dispatch and dev-oidc-issuer' "$2"
}

# transport_evidence_of LOG SIDE requires one complete account and its exact JSONL contents.
# It runs before every behavioral expectation, including controls whose Go test must fail.
transport_evidence_of() {
  python3 - "$1" "$2" <<'PY'
import json
import pathlib
import sys

def refuse(reason):
    print("transport-evidence: " + reason)
    sys.exit(1)

def object_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate field")
        result[key] = value
    return result

def invalid_constant(value):
    raise ValueError("nonfinite number")

def decode(value):
    return json.loads(value, object_pairs_hook=object_fields, parse_constant=invalid_constant)

try:
    log = pathlib.Path(sys.argv[1])
    accounts = []
    with log.open() as stream:
        for line in stream:
            fields = line.split(maxsplit=3)
            if fields[:2] == ["K9_CONDITION", "transport-evidence"]:
                accounts.append(fields)
    if len(accounts) != 1:
        refuse("one integrity account is required")
    fields = accounts[0]
    if len(fields) != 4 or fields[2] != "PASS":
        refuse("the integrity account did not pass")
    account = decode(fields[3])
    counts = ("kept_lines", "kept_bytes", "lost_lines", "lost_bytes", "unencodable",
              "flushed_lines", "flushed_bytes", "unwritten", "budget_bytes", "write_errors",
              "drain_errors", "late_lines", "active_dials")
    if not isinstance(account, dict) or any(
            type(account.get(key)) is not int or not 0 <= account[key] <= 2**53 - 1
            for key in counts):
        refuse("a required nonnegative integer count is missing or invalid")
    if account.get("producers_quiesced") is not True:
        refuse("capture producers did not quiesce")
    if any(account[key] != 0 for key in ("lost_lines", "lost_bytes", "unencodable",
                                        "unwritten", "write_errors", "drain_errors",
                                        "late_lines", "active_dials")):
        refuse("capture, persistence or producer integrity failed")
    if not (account["budget_bytes"] == 256 * 1024 * 1024
            and 0 < account["kept_lines"] <= account["kept_bytes"] // 3
            and account["kept_bytes"] <= account["budget_bytes"]
            and account["flushed_lines"] == account["kept_lines"]
            and account["flushed_bytes"] == account["kept_bytes"]):
        refuse("retained and persisted counts are inconsistent")
    lines = size = 0
    with log.with_name("transport-errors.jsonl").open("rb") as stream:
        while raw := stream.readline(1024 * 1024 + 1):
            if len(raw) > 1024 * 1024 or not raw.endswith(b"\n"):
                refuse("JSONL contains an oversized or incomplete line")
            event = decode(raw)
            if not isinstance(event, dict) or event.get("arm") != sys.argv[2] or any(
                    not isinstance(event.get(key), str) or not event[key]
                    for key in ("time", "case", "phase", "component", "operation", "side", "direction")):
                refuse("JSONL contains an invalid diagnostic record")
            lines += 1
            size += len(raw)
            if lines > account["kept_lines"] or size > account["kept_bytes"]:
                refuse("JSONL exceeds the integrity account")
    if lines != account["kept_lines"] or size != account["kept_bytes"]:
        refuse("JSONL is incomplete against the integrity account")
except (OSError, ValueError, TypeError, OverflowError):
    refuse("the integrity account or JSONL could not be read")
print("complete transport evidence")
PY
}

# judge NAME EXPECTATION SIDE STATUS LOG prints whether run NAME ended as EXPECTATION says
# (pass, base, stall or cancel), and returns 1 where it did not. A run that did not reach its
# claim (its binaries, its setup, its load or its timeline) is a harness failure, never a control.
# A base must also have reproduced the cause, its sidecars' nr_throttled grown on every sidecar
# from minute 2 to the end, and judge sets throttled_growth and throttled_usec_growth to the two
# growths its sidecar-cpu line gives.
throttled_growth='' throttled_usec_growth=''
judge() {
  local name=$1 expectation=$2 side=$3 status=$4 log=$5 found='' wanted=() condition verdict deadlines unavailable
  local sidecars throttled_sidecars reasons='' integrity=''
  if ! found=$(binaries_of "$log" "$side"); then
    echo "$name: HARNESS: $found"
    return 1
  fi
  if ! integrity=$(transport_evidence_of "$log" "$side"); then
    echo "$name: HARNESS: $integrity"
    return 1
  fi
  case $expectation in
    pass | cancel)
      if [ "$expectation" = pass ]; then wanted=("${timeline_conditions[@]}"); else wanted=("${cancel_conditions[@]}"); fi
      for condition in "${wanted[@]}"; do
        verdict=$(verdict_of "$log" "$condition")
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }$condition $verdict"
      done
      [ "$status" -eq 0 ] || reasons+="${reasons:+, }the driver exited $status"
      go_tests_passed "$log" TestBrokerBootRecoveryLive >/dev/null || reasons+="${reasons:+, }no --- PASS line of TestBrokerBootRecoveryLive"
      ;;
    base | stall)
      for condition in setup fixture-load timeline-complete; do
        verdict=$(verdict_of "$log" "$condition")
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }HARNESS: $condition $verdict"
      done
      [ "$status" -eq 1 ] || reasons+="${reasons:+, }HARNESS: the driver exited $status, not the 1 of a test that failed"
      awk 'index($0, "--- FAIL: TestBrokerBootRecoveryLive (") == 1 { found = 1 } END { exit !found }' "$log" ||
        reasons+="${reasons:+, }HARNESS: no --- FAIL line of TestBrokerBootRecoveryLive"
      [ "$(verdict_of "$log" introspection-availability)" = FAIL ] || reasons+="${reasons:+, }introspection-availability did not fail"
      if [ "$expectation" = stall ]; then
        verdict=$(verdict_of "$log" stall-observed)
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }HARNESS: stall-observed $verdict"
      else
        deadlines=$(details_of "$log" introspection-availability | jq -r '.introspection_deadlines // 0' 2>/dev/null) || deadlines=0
        unavailable=$(details_of "$log" introspection-availability | jq -r '.dispatch_503_broker_unavailable // 0' 2>/dev/null) || unavailable=0
        [[ $deadlines =~ ^[0-9]+$ && $unavailable =~ ^[0-9]+$ ]] || deadlines=0 unavailable=0
        if [ "$deadlines" -eq 0 ] || [ "$unavailable" -eq 0 ]; then
          reasons+="${reasons:+, }it counted $deadlines introspection deadlines and $unavailable 503 BROKER_UNAVAILABLE answers, not some of each"
        fi
        verdict=$(verdict_of "$log" sidecar-cpu)
        sidecars=$(details_of "$log" sidecar-cpu | jq -r '.sidecars' 2>/dev/null) || sidecars=''
        throttled_sidecars=$(details_of "$log" sidecar-cpu | jq -r '.sidecars_throttled' 2>/dev/null) || throttled_sidecars=''
        throttled_growth=$(details_of "$log" sidecar-cpu | jq -r '.nr_throttled_growth' 2>/dev/null) || throttled_growth=''
        throttled_usec_growth=$(details_of "$log" sidecar-cpu | jq -r '.throttled_usec_growth' 2>/dev/null) || throttled_usec_growth=''
        if [ "$verdict" != PASS ] || ! [[ $sidecars =~ ^[0-9]+$ && $throttled_sidecars =~ ^[0-9]+$ &&
          $throttled_growth =~ ^[0-9]+$ && $throttled_usec_growth =~ ^[0-9]+$ ]]; then
          reasons+="${reasons:+, }HARNESS: sidecar-cpu $verdict: not every CPU figure was measured (a read failed or lacked a figure, a counter fell, a sidecar had no read in the window, or no sidecar-cpu line was printed), and a figure not measured is no measured zero"
        elif [ "$sidecars" -eq 0 ] || [ "$throttled_sidecars" -ne "$sidecars" ]; then
          reasons+="${reasons:+, }the run did not reproduce the cause: from minute 2 to the end the sidecars' nr_throttled grew by $throttled_growth and their throttled_usec by $throttled_usec_growth, nr_throttled on $throttled_sidecars of the $sidecars sidecars"
        fi
      fi
      ;;
  esac
  if [ -n "$reasons" ]; then
    echo "$name: DOES NOT MATCH ($expectation): $reasons; $found"
    return 1
  fi
  case $expectation in
    pass) echo "$name: matches: every condition passed; $found" ;;
    base) echo "$name: matches: it failed on $deadlines introspection deadlines and $unavailable 503 BROKER_UNAVAILABLE answers while nginx was throttled on all $sidecars sidecars, nr_throttled growing by $throttled_growth and throttled_usec by $throttled_usec_growth from minute 2 to the end; $found" ;;
    stall) echo "$name: matches: the held introspections failed it; $found" ;;
    cancel) echo "$name: matches: every cancel count matched; $found" ;;
  esac
}

# docker_cleanup_of DIR waits for this case's reaper, then reports its journal without cleaning.
# Only start-of-line summary entries count; a request's "result <seq> unknown ..." is no summary.
docker_cleanup_of() {
  python3 - "$1" <<'PY'
import fcntl
import pathlib
import sys

journal = pathlib.Path(sys.argv[1]) / "docker-objects"
done = offending = False
try:
    with journal.with_name("docker-objects.lock").open("rb") as lock:
        fcntl.flock(lock, fcntl.LOCK_SH)
        with journal.open() as stream:
            for line in stream:
                line = line.rstrip("\n")
                if line == "done":
                    done = True
                if line.startswith(("leak ", "unknown ", "unverified ")):
                    print(line)
                    offending = True
except (OSError, UnicodeError):
    print("docker cleanup: not clean (lock or journal unavailable)")
    sys.exit(1)
if not done or offending:
    reasons = []
    if not done:
        reasons.append("missing done")
    if offending:
        reasons.append("offending summary entries")
    print("docker cleanup: not clean (" + ", ".join(reasons) + ")")
    sys.exit(1)
print("docker cleanup: clean")
PY
}

# expect NAME EXPECTATION SIDE TREE BINARY CASE CPU WORKERS runs one case and judges it; a run
# that does not match its expectation is added to mismatched. Cleanup is a separate HARNESS
# result after that unchanged behavioral verdict, never a change to the driver's exit status.
mismatched=()
expect() {
  run_case "$1" "$3" "$4" "$5" "$6" "$7" "$8"
  show_conditions "$1" "$evidence/$1/go-test.log"
  show_data "$1" "$evidence/$1/go-test.log"
  judge "$1" "$2" "$3" "$case_status" "$evidence/$1/go-test.log" || mismatched+=("$1")
  echo "$1: Docker cleanup"
  if ! docker_cleanup_of "$evidence/$1"; then
    check='cleanup HARNESS'
    fail "$1: Docker cleanup is not clean"
  fi
}

if [ -z "$case_name" ]; then
  if [ -n "$base_sha" ]; then
    check='base tree'
    if git -C "$root" diff --quiet "$base_sha" HEAD -- packages/daemon ':(exclude)*_test.go' ':(exclude)*.bazel'; then
      fail "the head's daemon code is the base's ($base_sha): the two runs would differ in nothing under test"
    fi
    git -C "$root" diff --quiet "$base_sha" HEAD -- packages/envoy ||
      fail "the head changes packages/envoy since $base_sha, whose broker client both sides' drivers link: they would not share one driver"
    mkdir -p "$work/base"
    (git -C "$root" archive "$base_sha" | tar -x -C "$work/base") || fail "could not take the tree of $base_sha"
    side=$(install_driver "$work/base") || fail "could not write the driver into the base's tree"
    [ "$side" = base ] || fail "the base's supervise package already has BindingWrite: $base_sha is no base of this repair"
  fi
  check='driver build'
  build_driver "$root" "$work/bin/candidate.test" || fail "the driver did not build against the head's daemon packages"
  if [ -n "$base_sha" ]; then
    retry_fetch "the base tree's Go modules" 180 -- go -C "$work/base/packages/daemon" mod download ||
      fail "the Go modules of the base's tree did not download"
    build_driver "$work/base" "$work/bin/base.test" || fail "the driver did not build against the base's daemon packages"
  fi
  check=runs
  expect candidate-all pass candidate "$root" "$work/bin/candidate.test" all 0.2 1
  if [ -n "$base_sha" ]; then
    expect base-all base base "$work/base" "$work/bin/base.test" all 0.1 auto
  fi
  expect candidate-upgrade pass candidate "$root" "$work/bin/candidate.test" upgrade 0.2 1
  expect candidate-stall stall candidate "$root" "$work/bin/candidate.test" stall 0.2 1
  expect candidate-cancel cancel candidate "$root" "$work/bin/candidate.test" cancel 0.2 1
  check=verdict
  [ "${#mismatched[@]}" -eq 0 ] || fail "${mismatched[*]} did not end as K9 expects"
  summary="the candidate passed all and upgrade, ${base_sha:+the base failed on introspection deadlines and 503 BROKER_UNAVAILABLE while nr_throttled grew by $throttled_growth and throttled_usec by $throttled_usec_growth on its sidecars, }the stall failed and every cancel count matched"
else
  check='driver build'
  tree=$under_test
  side=candidate
  if [ "$under_test" != "$root" ]; then
    tree=$work/under-test
    mkdir -p "$tree"
    (git -C "$under_test" archive HEAD | tar -x -C "$tree") || fail "could not take the tree of $under_test's HEAD"
    side=$(install_driver "$tree") || fail "could not write the driver into $under_test's tree"
  fi
  build_driver "$tree" "$work/bin/driver.test" || fail "the driver did not build against $under_test's daemon packages"
  check=run
  name="$side-$case_name"
  expectation=pass
  case $case_name in
    stall) expectation=stall ;;
    cancel) expectation=cancel ;;
    *) [ "$side" = candidate ] || expectation=base ;;
  esac
  expect "$name" "$expectation" "$side" "$tree" "$work/bin/driver.test" "$case_name" "$nginx_cpu" "$nginx_workers"
  check=verdict
  [ "${#mismatched[@]}" -eq 0 ] ||
    fail "$name did not end as --case $case_name expects of the $side; its condition lines are above and in $evidence/$name/go-test.log"
  case $expectation in
    base | stall) fail "TestBrokerBootRecoveryLive failed, as --case $case_name against the $side's daemon code is meant to: the lines above give what $name counted" ;;
  esac
  summary="$name: every condition passed"
fi
run_end
