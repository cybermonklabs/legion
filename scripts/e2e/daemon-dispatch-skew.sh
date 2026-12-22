#!/usr/bin/env bash
# Run packages/daemon/internal/daemon's Go tests of one commit against a Dispatch built from another,
# so the daemon's own tests answer whether a daemon of one commit works beside a Dispatch of another.
#
#   daemon-dispatch-skew.sh --daemon-ref <ref> --dispatch-ref <ref> (--run <regex> | --group <n>)
#                           [--count <n>] [--out <dir>] [--job]
#
# --group n runs GROUPS[n-1] of the daemon ref's internal/daemon/test_groups.bzl as ^(A|B|...)$, the
# pattern Bazel's anchored() (bazel/go/defs.bzl) gives the daemon_group<n>_test part. --count n runs
# each test n times (default 1). --out keeps the run's logs in a new or empty directory.
#
# Locally it makes a git worktree of each ref in a mktemp -d directory and runs
# `go test ./internal/daemon -race -count=<n> -run <regex>` in the daemon worktree's packages/daemon,
# with LEGION_E2E_REPO_ROOT (testbuild.RootEnv) naming the Dispatch worktree, whose packages/envoy
# testbuild builds every Envoy command from. It needs git, go, python3, psql, curl and a Docker on
# this machine: it starts its own PostgreSQL from CI's image with CI's settings, publishing no port,
# and names its address on Docker's bridge network in LEGION_TEST_PG_DSN,
# DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL and LEGION_E2E_PG_DSN, as ci.yaml's test legs
# do. The tests' testnats starts NATS containers of its own, as under Bazel, unless the caller's
# LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name a server. The container is named
# $DAEMON_DISPATCH_SKEW_PG_PREFIX-<random> (default prefix daemon-dispatch-skew). Unless the caller's
# LEGION_TEST_OMP names an Oh My Pi, it downloads the build the daemon commit's .omp-pin names, as
# .github/actions/install-omp does for CI.
#
# --job (with --out) runs the same tests in a build Job through daemon-go-job.sh, with --race, one
# --step per count and LEGION_TEST_OMP naming the worker image's Oh My Pi, and needs what that
# script needs (LEGION_BUILD_JOB_SETTINGS, kubectl, gcloud).
# The Job checks out one commit, the daemon ref. When the Dispatch ref differs, its whole tree goes
# into that checkout as .skew-dispatch/ through --patch, and --env LEGION_E2E_REPO_ROOT names it.
# The patch copies each file the daemon tree already holds (git diff --find-copies-harder) and
# carries the rest; before the Job starts, the script applies it to an index of the daemon commit and
# refuses it unless .skew-dispatch/ then lists every mode, blob and path of the Dispatch commit.
#
# It prints go test's result lines and the output of each failed test, then one RESULT line for each
# test that did not pass every run, a SUMMARY line and a final SKEW PASS or SKEW FAIL. A test that
# failed, skipped, ran fewer times than --count or, for --group, never ran fails the run, as does a
# nonzero go test exit or a run in which no test reported. Exit 0 on SKEW PASS, 1 on a failed run,
# 2 on invalid input, 3 when the tests could not be run. Both worktrees and the container are removed
# at exit, by their exact paths and name.
set -euo pipefail

daemon_ref='' dispatch_ref='' pattern='' group='' count=1 out='' job=false
root='' work='' daemon_tree='' dispatch_tree='' pg='' verdict_printed=false
refuse() { echo "daemon-dispatch-skew: $*" >&2; exit 2; }
die() { echo "daemon-dispatch-skew: $*" >&2; exit 3; }
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$? tree listed
  trap - EXIT
  trap '' INT TERM HUP
  for tree in "$daemon_tree" "$dispatch_tree"; do
    [ -n "$tree" ] || continue
    # The list is read whole before it is judged: grep -q stops reading at its first match, and
    # git writing the rest of a long list then dies of SIGPIPE, which pipefail would make the
    # pipeline's status (lib/rig.sh). A list git cannot give is no listing of the tree.
    listed=$(git -C "$root" worktree list --porcelain) || listed=''
    if grep -Fxq "worktree $tree" <<<"$listed"; then
      git -C "$root" worktree remove --force "$tree" || { echo "daemon-dispatch-skew: could not remove the worktree $tree" >&2; status=3; }
    elif [ -e "$tree" ]; then
      echo "daemon-dispatch-skew: $tree exists but git lists no worktree there" >&2
      status=3
    fi
  done
  if [ -n "$pg" ]; then
    docker rm --force --volumes "$pg" >/dev/null || { echo "daemon-dispatch-skew: could not remove the container $pg" >&2; status=3; }
  fi
  [ -z "$work" ] || rm -rf "$work"
  if [ "$verdict_printed" = false ] || [ "$status" -gt 1 ]; then
    [ "$status" != 0 ] || status=3
    echo "SKEW FAIL (exit $status)"
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
while [ "$#" -gt 0 ]; do
  case "$1" in
    --job) job=true; shift ;;
    --daemon-ref|--dispatch-ref|--run|--group|--count|--out)
      [ "$#" -ge 2 ] || refuse "$1 needs a value"
      case "$1" in
        --daemon-ref) daemon_ref=$2 ;; --dispatch-ref) dispatch_ref=$2 ;; --run) pattern=$2 ;;
        --group) group=$2 ;; --count) count=$2 ;; --out) out=$2 ;;
      esac
      shift 2 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done
[ -n "$daemon_ref" ] && [ -n "$dispatch_ref" ] || refuse '--daemon-ref and --dispatch-ref are required'
if { [ -n "$pattern" ] && [ -n "$group" ]; } || { [ -z "$pattern" ] && [ -z "$group" ]; }; then
  refuse 'give exactly one of --run and --group'
fi
[ -z "$group" ] || [[ $group =~ ^[1-9][0-9]*$ ]] || refuse '--group must be a positive whole number'
[[ $count =~ ^[1-9][0-9]*$ ]] || refuse '--count must be a positive whole number'
[ "$job" = false ] || [ -n "$out" ] || refuse '--job needs --out'
# A Job runs named top-level tests (daemon-go-job.sh's --step), which a subtest pattern cannot name.
[ "$job" = false ] || [[ $pattern != */* ]] || refuse '--job takes a --run pattern of top-level tests only'
if [ -n "$out" ] && { [ -e "$out" ] || [ -L "$out" ]; }; then
  [ -d "$out" ] || refuse "--out is not a directory: $out"
  [ -z "$(find -L "$out" -mindepth 1 -maxdepth 1 -print -quit)" ] || refuse "--out is not empty: $out"
fi

here=$(cd "$(dirname "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
daemon_commit=$(git -C "$root" rev-parse --verify --quiet "$daemon_ref^{commit}") || refuse "--daemon-ref is not a commit: $daemon_ref"
dispatch_commit=$(git -C "$root" rev-parse --verify --quiet "$dispatch_ref^{commit}") || refuse "--dispatch-ref is not a commit: $dispatch_ref"
[ -z "$out" ] || { mkdir -p "$out" && out=$(cd "$out" && pwd); }

work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-dispatch-skew.XXXXXXXX")
# git lists a worktree by its resolved path, which cleanup matches.
work=$(cd "$work" && pwd -P)
daemon_tree="$work/daemon"
dispatch_tree="$work/dispatch"

add_worktree() {
  git -C "$root" -c core.hooksPath=/dev/null worktree add --quiet --detach "$1" "$2" || die "could not make a worktree of $2 at $1"
}

started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
start_seconds=$SECONDS
echo "daemon   $daemon_ref = $daemon_commit"
echo "dispatch $dispatch_ref = $dispatch_commit"
echo "started  $started"

expected="$work/expected"
: > "$expected"
if [ -n "$group" ]; then
  groups_file=packages/daemon/internal/daemon/test_groups.bzl
  git -C "$root" show "$daemon_commit:$groups_file" > "$work/test_groups.bzl" || die "the daemon ref has no $groups_file"
  python3 - "$work/test_groups.bzl" "$group" "$expected" <<'PY' || die "could not read GROUPS[$((group - 1))] of $groups_file"
import ast
import re
import sys

path, number, expected = sys.argv[1], int(sys.argv[2]), sys.argv[3]
tree = ast.parse(open(path, encoding="utf-8").read(), path)
assigned = [node.value for node in tree.body if isinstance(node, ast.Assign)
            and any(isinstance(target, ast.Name) and target.id == "GROUPS" for target in node.targets)]
if len(assigned) != 1:
    sys.exit(f"{path} assigns GROUPS {len(assigned)} times, want once")
groups = ast.literal_eval(assigned[0])
if not 1 <= number <= len(groups):
    sys.exit(f"{path} has {len(groups)} groups, so there is no group {number}")
names = groups[number - 1]
bad = [name for name in names if not isinstance(name, str) or not re.fullmatch(r"Test[A-Za-z0-9_]*", name)]
if not names or bad:
    sys.exit(f"group {number} is empty or holds names that are no top-level test: {bad[:5]}")
with open(expected, "w", encoding="utf-8") as file:
    file.write("".join(name + "\n" for name in names))
PY
  mapfile -t names < "$expected"
  pattern="^($(IFS='|'; echo "${names[*]}"))\$"
  echo "tests    group $group of $daemon_commit:$groups_file, ${#names[@]} names"
else
  echo "tests    -run $pattern"
fi

if [ "$job" = true ]; then
  if [ -n "$group" ]; then
    mapfile -t names < "$expected"
  else
    add_worktree "$daemon_tree" "$daemon_commit"
    listed=$(cd "$daemon_tree/packages/daemon" && go test -list "$pattern" ./internal/daemon) || die "go test -list could not list the daemon ref's tests"
    mapfile -t names < <(grep -E '^Test[A-Za-z0-9_]*$' <<< "$listed" || true)
    [ "${#names[@]}" -gt 0 ] || die "UNKNOWN: -run $pattern names no top-level test of internal/daemon at $daemon_commit"
    echo "tests    ${#names[@]} names: ${names[*]}"
  fi
  step="packages/daemon:./internal/daemon:$(IFS=,; echo "${names[*]}")"
  # Tests that run the real Oh My Pi (testbin.OMP) skip without LEGION_TEST_OMP. The worker image
  # holds the Oh My Pi of its own .omp-pin at /opt/omp (worker.Dockerfile).
  job_args=(--ref "$daemon_commit" --out "$out" --race --env LEGION_TEST_OMP=/opt/omp/bin/omp)
  for ((n = 1; n <= count; n++)); do job_args+=(--step "$step"); done
  if [ "$daemon_commit" != "$dispatch_commit" ]; then
    # The Job's checkout is /scratch/src (daemon-go-job.yaml), so the copy is /scratch/src/.skew-dispatch.
    patch="$work/skew.patch"
    GIT_INDEX_FILE="$work/skew.index" git -C "$root" read-tree "$daemon_commit"
    GIT_INDEX_FILE="$work/skew.index" git -C "$root" read-tree --prefix=.skew-dispatch/ "$dispatch_commit"
    GIT_INDEX_FILE="$work/skew.index" git -C "$root" -c diff.renameLimit=0 diff --cached --binary --no-renames \
      --find-copies-harder --no-ext-diff --no-textconv "$daemon_commit" > "$patch" || die 'could not write the patch of the Dispatch tree'
    GIT_INDEX_FILE="$work/verify.index" git -C "$root" read-tree "$daemon_commit"
    GIT_INDEX_FILE="$work/verify.index" git -C "$root" apply --cached "$patch" || die 'the patch of the Dispatch tree does not apply to the daemon commit'
    GIT_INDEX_FILE="$work/verify.index" git -C "$root" ls-files -z --format='%(objectmode) %(objectname) %(path)' -- .skew-dispatch |
      sed -z 's#^\([0-7]* [0-9a-f]* \)\.skew-dispatch/#\1#' | sort -z > "$work/applied.list"
    git -C "$root" ls-tree -r -z --format='%(objectmode) %(objectname) %(path)' "$dispatch_commit" | sort -z > "$work/dispatch.list"
    [ -s "$work/dispatch.list" ] || die "UNKNOWN: git ls-tree listed nothing of $dispatch_commit"
    cmp -s "$work/applied.list" "$work/dispatch.list" || die 'the patch does not reproduce the Dispatch tree under .skew-dispatch/'
    echo "patch    $(tr -cd '\0' < "$work/dispatch.list" | wc -c) files of $dispatch_commit as .skew-dispatch/, $(stat -c %s "$patch") bytes, checked against an index of $daemon_commit"
    job_args+=(--patch "$patch" --env LEGION_E2E_REPO_ROOT=/scratch/src/.skew-dispatch)
  fi
  set +e
  "$here/daemon-go-job.sh" "${job_args[@]}"
  status=$?
  set -e
  echo "finished $(date -u +%Y-%m-%dT%H:%M:%SZ) after $((SECONDS - start_seconds)) s"
  verdict_printed=true
  if [ "$status" = 0 ]; then echo 'SKEW PASS'; exit 0; fi
  echo "SKEW FAIL (daemon-go-job.sh exited $status)"
  # daemon-go-job.sh's 1 is a failed run and its 2 invalid input, as here; any other status is a
  # run that could not be made.
  case $status in 1) exit 1 ;; 2) exit 2 ;; *) exit 3 ;; esac
fi

# The tests reach Postgres at its address on the Docker daemon's bridge network, which a daemon of
# another machine gives too, so an address there could be another host's.
case ${DOCKER_HOST:-unix://} in
  unix://*) ;;
  *) die "DOCKER_HOST is $DOCKER_HOST: a local run's tests reach its Postgres at the container's address on the Docker daemon's bridge network, which only a Docker on this machine routes here; unset DOCKER_HOST, or run in a build Job with --job" ;;
esac

add_worktree "$daemon_tree" "$daemon_commit"
add_worktree "$dispatch_tree" "$dispatch_commit"

# Tests that run the real Oh My Pi (testbin.OMP) skip without LEGION_TEST_OMP, which CI sets to the
# build the daemon commit's .omp-pin names. Unless the caller names one, the script installs that
# build as .github/actions/install-omp does: the release's linux-x64 archive, held to the sha256 in
# ARG OMP_SHA256 of packages/daemon/docker/worker.Dockerfile.
omp=${LEGION_TEST_OMP:-}
if [ -z "$omp" ]; then
  pin=$(<"$daemon_tree/.omp-pin")
  part='[A-Za-z0-9._-]+'
  [[ $pin =~ ^github:$part/$part@$part$ && $pin != *..* ]] || die "the daemon commit's .omp-pin holds '$pin', which is no github:<owner>/<repo>@<version> pin"
  # The pin's parts are cut out by name rather than read from BASH_REMATCH, which the start scan
  # (lib/source-scan.ts) cannot read, so every word the download, check and unpack below give is
  # one it reads.
  omp_repo=${pin#github:}
  omp_repo=${omp_repo%@*}
  omp_tag=v${pin##*@}
  omp_url="https://github.com/$omp_repo/releases/download/$omp_tag/omp-$omp_tag-linux-x64.tar.gz"
  omp_digest=$(sed -n 's/^ARG OMP_SHA256=//p' "$daemon_tree/packages/daemon/docker/worker.Dockerfile")
  [[ $omp_digest =~ ^[0-9a-f]{64}$ ]] || die "the daemon commit's worker.Dockerfile holds no ARG OMP_SHA256=<64 hex>"
  curl -fsSL --retry 3 --retry-all-errors --retry-delay 10 --max-time 120 -o "$work/omp.tar.gz" "$omp_url" || die "could not download $omp_url"
  [ "$(sha256sum "$work/omp.tar.gz" | cut -d ' ' -f1)" = "$omp_digest" ] || die "$omp_url does not have the sha256 $omp_digest"
  mkdir "$work/omp"
  tar -xzf "$work/omp.tar.gz" -C "$work/omp" --strip-components=1 --no-same-owner || die "could not unpack $omp_url"
  omp="$work/omp/bin/omp"
fi
echo "omp      $omp ($("$omp" --version 2>&1))"

image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
pg="${DAEMON_DISPATCH_SKEW_PG_PREFIX:-daemon-dispatch-skew}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
# The settings, /dev/shm and readiness check of the Postgres service in ci-job-envoy-go.yaml and ci.yaml.
# It publishes no port: Docker's allocator chooses a published host port without asking the kernel
# (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md).
docker run --detach --name "$pg" --network bridge --shm-size=1g -e POSTGRES_PASSWORD=ci "$image" \
  postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1039 \
  -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off >/dev/null || die "could not start $pg"
ready=false
for _ in $(seq 300); do
  if docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres; then ready=true; break; fi
  sleep 1
done
[ "$ready" = true ] || { docker logs "$pg" >&2 || true; die "$pg did not accept connections within 300 s"; }
address=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$pg") || die "could not inspect $pg"
[ -n "$address" ] || die "$pg has no address on Docker's bridge network"
dsn="postgres://postgres:ci@$address:5432/postgres?sslmode=disable"
# psql takes the URL without its password and the password in its environment, so no process's
# arguments hold it.
connections=$(PGPASSWORD=ci PGCONNECT_TIMEOUT=10 psql "postgres://postgres@$address:5432/postgres?sslmode=disable" -XAtq -c 'show max_connections') ||
  die "$address:5432, $pg's address on Docker's bridge network, could not be reached from this process (above): the tests reach Postgres there, so the run needs a Docker that shares this machine's network, a rootful Docker on this Linux machine; run in a build Job with --job otherwise"
[ "$connections" = 1039 ] || die "$pg allows $connections connections, want 1039"
echo "postgres $pg on $address:5432, max_connections $connections"

log_dir=${out:-$work}
# The result reader: it prints go test's result lines, package-level output and each failed test's
# output as the run goes, then writes verdict.tsv and the RESULT and SUMMARY lines. It exits 0 only
# when every test it saw, and every name --group expects, passed all --count runs.
report_py=$(cat <<'PY'
import json
import re
import sys

expected_path, verdict_path, count = sys.argv[1], sys.argv[2], int(sys.argv[3])
expected = [line.strip() for line in open(expected_path, encoding="utf-8") if line.strip()]
result_line = re.compile(r"\s*--- (PASS|FAIL|SKIP): ")
runs, held = {}, {}
write = sys.stdout.write
for raw in sys.stdin:
    try:
        event = json.loads(raw)
    except ValueError:
        write(raw)
        continue
    action, test, text = event.get("Action"), event.get("Test"), event.get("Output", "")
    if action == "build-output" or (action == "output" and test is None):
        write(text)
    elif action == "output":
        held.setdefault(test.split("/", 1)[0], []).append(text)
        if result_line.match(text):
            write(text)
    elif test is not None and "/" not in test and action in ("pass", "fail", "skip"):
        runs.setdefault(test, {"pass": 0, "fail": 0, "skip": 0})[action] += 1
        lines = held.pop(test, [])
        if action == "fail":
            write(f"=== output of failed {test}\n" + "".join(lines) + f"=== end of {test}\n")
    sys.stdout.flush()


def verdict(run):
    if run is None:
        return "MISSING"
    if run["fail"]:
        return "FAIL"
    if run["skip"]:
        return "SKIP"
    return "PASS" if run["pass"] == count else "MISSING"


names = sorted(set(runs) | set(expected))
tally = {"PASS": 0, "FAIL": 0, "SKIP": 0, "MISSING": 0}
with open(verdict_path, "w", encoding="utf-8") as file:
    for name in names:
        result = verdict(runs.get(name))
        tally[result] += 1
        run = runs.get(name, {"pass": 0, "fail": 0, "skip": 0})
        file.write(f"{name}\t{result}\t{run['pass']}\t{run['fail']}\t{run['skip']}\n")
        if result != "PASS":
            write(f"RESULT {name} {result} pass={run['pass']}/{count} fail={run['fail']} skip={run['skip']}\n")
if not runs:
    write("SUMMARY UNKNOWN: no test reported a result\n")
    sys.exit(1)
write(f"SUMMARY tests={len(names)} pass={tally['PASS']} fail={tally['FAIL']} skip={tally['SKIP']} missing={tally['MISSING']}\n")
sys.exit(0 if tally["PASS"] == len(names) else 1)
PY
)
echo "go test  -race -count=$count in $daemon_tree/packages/daemon, LEGION_E2E_REPO_ROOT=$dispatch_tree"
set +e
(
  # go test keeps the rest of the script's environment, so its settings are assignments in front
  # of its command, which bash puts in its environment and in no process's arguments
  # (docs/lib/source-scan.md): the DSNs hold the server's password.
  cd "$daemon_tree/packages/daemon" || exit
  unset LEGION_TEST_BUILD_BAZEL LEGION_E2E_PREBUILT_ENVOY
  LEGION_E2E_REPO_ROOT=$dispatch_tree LEGION_TEST_PG_DSN=$dsn DISPATCH_TEST_DATABASE_URL=$dsn \
    BROKER_TEST_DATABASE_URL=$dsn LEGION_E2E_PG_DSN=$dsn LEGION_TEST_OMP=$omp \
    go test ./internal/daemon -json -race -count="$count" -timeout "$((60 * count))m" -run "$pattern"
) 2> "$log_dir/go-test.stderr.log" | tee "$log_dir/go-test.json" | python3 -c "$report_py" "$expected" "$log_dir/verdict.tsv" "$count"
statuses=("${PIPESTATUS[@]}")
set -e
if [ -s "$log_dir/go-test.stderr.log" ]; then
  echo "--- go test's standard error"
  cat "$log_dir/go-test.stderr.log"
fi
echo "go test exited ${statuses[0]}"
echo "finished $(date -u +%Y-%m-%dT%H:%M:%SZ) after $((SECONDS - start_seconds)) s"
[ "${statuses[1]}" = 0 ] || die 'could not write the test log'
[ "${statuses[2]}" -le 1 ] || die "the result reader failed (exit ${statuses[2]})"
verdict_printed=true
if [ "${statuses[0]}" = 0 ] && [ "${statuses[2]}" = 0 ]; then
  echo 'SKEW PASS'
  exit 0
fi
echo 'SKEW FAIL'
exit 1
