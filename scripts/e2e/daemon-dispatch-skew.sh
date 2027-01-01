#!/usr/bin/env bash
set -euo pipefail
set +x

daemon_ref='' dispatch_ref='' pattern='' group='' count=1 out='' job=false test_binary='' prebuilt_envoy='' prebuilt_trees='' test2json=''
root='' work='' daemon_tree='' dispatch_tree='' pg='' password='' verdict_printed=false unpacking=''
skew_postgres='' pg_evidence='' pg_private=''
refuse() { echo "daemon-dispatch-skew: $*" >&2; exit 2; }
die() { echo "daemon-dispatch-skew: $*" >&2; exit 3; }
step() {
  local stamp
  stamp=$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ) || stamp="UNKNOWN (date exited $?)"
  echo "daemon-dispatch-skew: step $1 $stamp"
}
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$? tree listed leaked scan removed=false
  trap - EXIT
  trap '' INT TERM HUP
  step cleanup-start
  if [ -n "$unpacking" ]; then
    kill "$unpacking" 2>/dev/null || :
    wait "$unpacking" 2>/dev/null || :
  fi
  if [ -n "$pg" ]; then
    TESTCONTAINERS_RYUK_DISABLED=true timeout --foreground -k 5 90 "$skew_postgres" remove --name "$pg" \
      --evidence "$pg_evidence" --private "$pg_private" || {
      echo "daemon-dispatch-skew: could not remove the container $pg" >&2
      [ "$status" -ne 0 ] || status=3
    }
    step pg-removed
  fi
  for tree in "$daemon_tree" "$dispatch_tree"; do
    [ -n "$tree" ] || continue
    if ! listed=$(git -C "$root" worktree list --porcelain); then
      echo "daemon-dispatch-skew: UNKNOWN: could not read the worktree registry of $root, so cannot tell whether $tree is still registered" >&2
      [ "$status" -ne 0 ] || status=3
    elif grep -Fxq "worktree $tree" <<<"$listed"; then
      removed=true
      git -C "$root" worktree remove --force "$tree" || {
        echo "daemon-dispatch-skew: could not remove the worktree $tree" >&2
        [ "$status" -ne 0 ] || status=3
      }
    elif [ -e "$tree" ]; then
      echo "daemon-dispatch-skew: $tree exists but git lists no worktree there" >&2
      [ "$status" -ne 0 ] || status=3
    fi
  done
  [ "$removed" = false ] || step worktrees-removed
  if [ -n "$password" ] && [ -n "$out" ] && [ -d "$out" ]; then
    scan=0
    leaked=$(grep -rlF -f "$work/password" -- "$out" 2>/dev/null) || scan=$?
    if [ -n "$leaked" ]; then
      echo "daemon-dispatch-skew: the generated database password is in $(paste -sd ' ' <<<"$leaked")" >&2
      status=3
    elif [ "$scan" -gt 1 ]; then
      echo "daemon-dispatch-skew: UNKNOWN: could not scan --out for the generated database password (grep exited $scan)" >&2
      status=3
    fi
  fi
  if [ -n "$work" ] && ! rm -rf -- "$work"; then
    echo "daemon-dispatch-skew: could not remove the scratch directory $work" >&2
    [ "$status" -ne 0 ] || status=3
  fi
  step cleanup-done
  if [ "$verdict_printed" = false ] || [ "$status" -gt 1 ]; then
    [ "$status" != 0 ] || status=3
    echo "SKEW FAIL (exit $status)"
  fi
  exit "$status"
}
trap cleanup EXIT
trap "trap '' INT TERM HUP; exit 130" INT
trap "trap '' INT TERM HUP; exit 143" TERM
trap "trap '' INT TERM HUP; exit 129" HUP
while [ "$#" -gt 0 ]; do
  case "$1" in
    --job) job=true; shift ;;
    --daemon-ref|--dispatch-ref|--run|--group|--count|--out|--test-binary|--prebuilt-envoy|--prebuilt-trees|--test2json)
      [ "$#" -ge 2 ] || refuse "$1 needs a value"
      case "$1" in
        --daemon-ref) daemon_ref=$2 ;; --dispatch-ref) dispatch_ref=$2 ;; --run) pattern=$2 ;;
        --group) group=$2 ;; --count) count=$2 ;; --out) out=$2 ;;
        --test-binary) test_binary=$2 ;; --prebuilt-envoy) prebuilt_envoy=$2 ;; --prebuilt-trees) prebuilt_trees=$2 ;;
        --test2json) test2json=$2 ;;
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
[ "$job" = false ] || [[ $pattern != */* ]] || refuse '--job takes a --run pattern of top-level tests only'
if [ -n "$test_binary$prebuilt_envoy" ]; then
  [ -n "$test_binary" ] && [ -n "$prebuilt_envoy" ] || refuse '--test-binary and --prebuilt-envoy go together'
  [ "$job" = false ] || refuse '--test-binary and --prebuilt-envoy run in local mode, not with --job'
  resolved=$(realpath -e -- "$test_binary") && [ -f "$resolved" ] && [ -x "$resolved" ] || refuse "--test-binary is no executable file: $test_binary"
  test_binary=$resolved
  resolved=$(realpath -e -- "$prebuilt_envoy") && [ -f "$resolved/dispatch" ] && [ -x "$resolved/dispatch" ] ||
    refuse "--prebuilt-envoy is no directory that holds an executable dispatch: $prebuilt_envoy"
  prebuilt_envoy=$resolved
fi
if [ -n "$prebuilt_trees" ]; then
  [ -n "$test_binary" ] || refuse '--prebuilt-trees goes with --test-binary and --prebuilt-envoy'
  resolved=$(realpath -e -- "$prebuilt_trees") && [ -d "$resolved" ] || refuse "--prebuilt-trees is no directory: $prebuilt_trees"
  prebuilt_trees=$resolved
fi
converter='go tool test2json'
if [ -n "$test2json" ]; then
  [ -n "$test_binary" ] || refuse '--test2json goes with --test-binary and --prebuilt-envoy'
  resolved=$(realpath -e -- "$test2json") && [ -f "$resolved" ] && [ -x "$resolved" ] || refuse "--test2json is no executable file: $test2json"
  test2json=$resolved converter=test2json
fi
if [ -n "$out" ] && { [ -e "$out" ] || [ -L "$out" ]; }; then
  [ -d "$out" ] || refuse "--out is not a directory: $out"
  entries=$(find -L "$out" -mindepth 1 -maxdepth 1 -print -quit) || die "UNKNOWN: could not list --out $out (find exited $?)"
  [ -z "$entries" ] || refuse "--out is not empty: $out"
fi

here=$(cd "$(dirname "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
daemon_commit=$(git -C "$root" rev-parse --verify --quiet "$daemon_ref^{commit}") || refuse "--daemon-ref is not a commit: $daemon_ref"
dispatch_commit=$(git -C "$root" rev-parse --verify --quiet "$dispatch_ref^{commit}") || refuse "--dispatch-ref is not a commit: $dispatch_ref"
for commit in "$daemon_commit" "$dispatch_commit"; do
  [ -z "$prebuilt_trees" ] || [ -f "$prebuilt_trees/$commit.tar" ] || refuse "--prebuilt-trees holds no $commit.tar: $prebuilt_trees"
done
[ -z "$out" ] || { mkdir -p "$out" && out=$(cd "$out" && pwd); }

work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-dispatch-skew.XXXXXXXX") || die 'could not make a scratch directory'
resolved=$(cd "$work" && pwd -P) || die "could not resolve the scratch directory $work"
work=$resolved
daemon_tree="$work/daemon"
dispatch_tree="$work/dispatch"

add_worktree() {
  if [ -z "$prebuilt_trees" ]; then
    git -C "$root" -c core.hooksPath=/dev/null worktree add --quiet --detach "$1" "$2" || die "could not make a worktree of $2 at $1"
    return
  fi
  git -C "$root" -c core.hooksPath=/dev/null worktree add --quiet --no-checkout --detach "$1" "$2" || die "could not make a worktree of $2 at $1"
}

unpack_trees() {
  local status=0
  TAR_OPTIONS='' tar -xmf "$prebuilt_trees/$daemon_commit.tar" -C "$daemon_tree" &
  unpacking=$!
  TAR_OPTIONS='' tar -xmf "$prebuilt_trees/$dispatch_commit.tar" -C "$dispatch_tree" ||
    die "could not unpack $prebuilt_trees/$dispatch_commit.tar into the worktree $dispatch_tree"
  wait "$unpacking" || status=$?
  unpacking=''
  [ "$status" = 0 ] || die "could not unpack $prebuilt_trees/$daemon_commit.tar into the worktree $daemon_tree"
  git -C "$daemon_tree" read-tree HEAD || die "could not read the tree of $daemon_commit into the index of the worktree $daemon_tree"
  git -C "$dispatch_tree" read-tree HEAD || die "could not read the tree of $dispatch_commit into the index of the worktree $dispatch_tree"
}

stamp_flags() {
  [ ! -f "$daemon_tree/packages/envoy/scripts/nats-server-stamp.sh" ] ||
    "$daemon_tree/packages/envoy/scripts/nats-server-stamp.sh"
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
  groups_entry=$(git -C "$root" ls-tree "$daemon_commit" -- "$groups_file") || die "could not inspect $groups_file at the daemon ref"
  [ -n "$groups_entry" ] || refuse "the daemon ref has no numeric groups ($groups_file is absent); select tests with --run <regex>"
  git -C "$root" show "$daemon_commit:$groups_file" > "$work/test_groups.bzl" || die "could not read $groups_file at the daemon ref"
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
    listed=$(cd "$daemon_tree/packages/daemon" && go test $(stamp_flags) -list "$pattern" ./internal/daemon) || die "go test -list could not list the daemon ref's tests"
    mapfile -t names < <(grep -E '^Test[A-Za-z0-9_]*$' <<< "$listed" || true)
    [ "${#names[@]}" -gt 0 ] || die "UNKNOWN: -run $pattern names no top-level test of internal/daemon at $daemon_commit"
    echo "tests    ${#names[@]} names: ${names[*]}"
  fi
  step="packages/daemon:./internal/daemon:$(IFS=,; echo "${names[*]}")"
  job_args=(--ref "$daemon_commit" --out "$out" --race --env LEGION_TEST_OMP=/opt/omp/bin/omp)
  for ((n = 1; n <= count; n++)); do job_args+=(--step "$step"); done
  if [ "$daemon_commit" != "$dispatch_commit" ]; then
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
  case $status in 1) exit 1 ;; 2) exit 2 ;; *) exit 3 ;; esac
fi

step local-start
if [[ ${CC:-} == */zig-cc.sh ]]; then
  [ -n "${LEGION_ZIG:-}" ] || die "CC is $CC, which runs the Zig binary that LEGION_ZIG names, and LEGION_ZIG is empty"
  zig=$(realpath -e -- "$LEGION_ZIG") || die "cannot resolve the Zig binary $LEGION_ZIG"
  zig_cc=$(realpath -e -- "$CC") || die "cannot resolve the cc tool $CC"
  [[ $zig != *"'"* && $zig_cc != *"'"* ]] || die "a quote in the Zig binary's path $zig or the cc tool's path $zig_cc"
  [[ $work != *[[:space:]\'\"\\]* ]] || die "the scratch directory $work holds a space, a quote or a backslash, which Go would split or unquote in CC; set TMPDIR to a plain path"
  mkdir "$work/cc"
  printf "#!/bin/sh\nexport LEGION_ZIG='%s'\nexec '%s' \"\$@\"\n" "$zig" "$zig_cc" >"$work/cc/zig-cc"
  chmod 0755 "$work/cc/zig-cc"
  export CC=$work/cc/zig-cc
  echo "cc       $CC runs $zig_cc with LEGION_ZIG=$zig"
fi

docker_daemon=${DOCKER_HOST:-}
if [ -z "$docker_daemon" ]; then
  docker_daemon=$(timeout --foreground -k 2 30 docker context inspect --format '{{.Endpoints.docker.Host}}') ||
    die "could not read the current Docker context's endpoint (docker context inspect), so the run cannot tell whether its Docker is on this machine"
fi
case ${docker_daemon:-unix://} in
  unix://*) ;;
  *) die "the Docker daemon is at $docker_daemon, not a local socket: a local run's tests reach its Postgres at the container's address on the Docker daemon's bridge network, which only a daemon on this machine routes here, so the run takes its daemon only through a local socket; use one (unset DOCKER_HOST, or a local docker context), or run in a build Job with --job" ;;
esac
[ -z "$docker_daemon" ] || export DOCKER_HOST=$docker_daemon
skew_postgres=${SKEW_POSTGRES:-}
if [ -n "$skew_postgres" ]; then
  [[ $skew_postgres == /* && -f $skew_postgres && -x $skew_postgres ]] ||
    refuse "SKEW_POSTGRES is $skew_postgres, not the absolute path of an executable file"
else
  (cd "$root/packages/envoy" && timeout --foreground -k 10 600 go build -o "$work/skew-postgres" ./internal/skewpostgres/cmd/skew-postgres) ||
    die "could not build skew-postgres in $root/packages/envoy (exit $?)"
  skew_postgres=$work/skew-postgres
fi

step worktrees-start
add_worktree "$daemon_tree" "$daemon_commit"
add_worktree "$dispatch_tree" "$dispatch_commit"
[ -z "$prebuilt_trees" ] || unpack_trees
step worktrees-done
if [ -n "$prebuilt_trees" ]; then
  diag_mark=$work/diag-mark
  touch "$diag_mark"
  sleep 0.1
  diag_ctrl=$(find "$dispatch_tree" -maxdepth 1 -type f -name '*.md' -print -quit)
  head -c 1 "$diag_ctrl" >/dev/null || echo "skew-diag: control read of $diag_ctrl failed"
  echo "skew-diag: control read ${diag_ctrl#"$dispatch_tree"/}"
  : >"$daemon_tree/skew-diag-write-control"
  echo "skew-diag: mount options $(findmnt -no OPTIONS -T "$daemon_tree" 2>&1 | paste -sd ' ')"
  diag_src=$(readlink -f "$prebuilt_trees/$daemon_commit.tar")
  echo "skew-diag: archive device $(stat -c %d "$diag_src") work device $(stat -c %d "$work") archive mount $(findmnt -no TARGET,FSTYPE -T "$diag_src" 2>&1 | paste -sd ' ') work mount $(findmnt -no TARGET,FSTYPE -T "$work" 2>&1 | paste -sd ' ')"
  diag_t=$(date +%s%N)
  if diag_err=$(ln "$diag_src" "$work/diag-link" 2>&1); then
    echo "skew-diag: link(2) of the runfiles archive into the work directory: ok in $((($(date +%s%N) - diag_t) / 1000)) us"
    rm -f "$work/diag-link"
  else
    echo "skew-diag: link(2) of the runfiles archive into the work directory: failed: $diag_err"
  fi
fi

omp=${LEGION_TEST_OMP:-}
if [ -z "$omp" ]; then
  pin=$(<"$daemon_tree/.omp-pin")
  part='[A-Za-z0-9._-]+'
  [[ $pin =~ ^github:$part/$part@$part$ && $pin != *..* ]] || die "the daemon commit's .omp-pin holds '$pin', which is no github:<owner>/<repo>@<version> pin"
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
step omp-done

image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
log_dir=${out:-$work}
pg_evidence=${SKEW_ARM_EVIDENCE:-$log_dir/postgres}
pg_private=${SKEW_ARM_PRIVATE:-$work/postgres-private}
(umask 077 && mkdir -p "$pg_evidence" "$pg_private") || die "could not make the Postgres evidence directory $pg_evidence and private directory $pg_private"
prefix=${DAEMON_DISPATCH_SKEW_PG_PREFIX:-daemon-dispatch-skew-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')}
pg="$prefix-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
[[ $password =~ ^[0-9a-f]{32}$ ]] || die 'could not generate the database password'
(umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$password" >"$work/postgres.env" &&
  printf '%s\n' "$password" >"$work/password" && printf 's/%s/[redacted]/g\n' "$password" >"$work/redact.sed") ||
  die 'could not write the private password files'
redact() { LC_ALL=C sed -u -f "$work/redact.sed"; }
started_pg=$(TESTCONTAINERS_RYUK_DISABLED=true timeout --foreground -k 10 600 "$skew_postgres" start --image "${SKEW_PG_TAG:-$image}" \
  --pin "$image" --name "$pg" --prefix "$prefix" --env-file "$work/postgres.env" --evidence "$pg_evidence" --private "$pg_private" -- \
  postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1039 \
  -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off) || die "could not start $pg (skew-postgres start exited $?)"
step pg-started
started_form=$'^id=[0-9a-f]{64}\naddress=([0-9a-f.:]+)$'
[[ $started_pg =~ $started_form ]] || die "skew-postgres start of $pg printed other than one id=<64 hexadecimal digits> line and one address= line"
address=${BASH_REMATCH[1]}
login="postgres:$password"
dsn="postgres://$login@$address:5432/postgres?sslmode=disable"
pg_query() {
  PGPASSWORD=$password PGCONNECT_TIMEOUT=10 timeout --foreground -k 2 30 \
    psql "postgres://postgres@$address:5432/postgres?sslmode=disable" -XAtq -F ' ' -c "$1" 2>"$work/psql.stderr"
}
psql_reason() {
  local reason
  reason=$(redact <"$work/psql.stderr") || reason=''
  reason=${reason//$'\n'/ }
  printf 'UNKNOWN (psql exited %s%s)' "$1" "${reason:+: ${reason:0:200}}"
}
psql_value() {
  local value
  value=$(printf '%s\n' "$1" | redact) || value=''
  value=${value//$'\n'/ }
  printf '%s' "${value:0:80}"
}
connections=$(pg_query 'show max_connections') || {
  redact <"$work/psql.stderr" >&2 || true
  die "$address:5432, $pg's address on Docker's bridge network, could not be reached from this process (above): the tests reach Postgres there, so the run needs a Docker that shares this machine's network, a rootful Docker on this Linux machine; run in a build Job with --job otherwise"
}
[ "$connections" = 1039 ] || die "$pg allows $connections connections, want 1039"
echo "postgres $pg on $address:5432, max_connections $connections"
shown_dsn=${dsn/":$password@"/"@"}
[[ $shown_dsn != *"$password"* ]] || die 'could not redact the test DSN'
echo "test DSN $shown_dsn"
lsn='^[0-9A-F]+/[0-9A-F]+$'
if wal_before=$(pg_query 'select pg_current_wal_lsn()'); then
  [[ $wal_before =~ $lsn ]] || wal_before="UNKNOWN (not an LSN: $(psql_value "$wal_before"))"
else
  wal_before=$(psql_reason $?)
fi
echo "wal_lsn_before_go_test=$wal_before"
step wal-before-done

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
form=go-test
if [ -n "$test_binary" ]; then
  form=test-binary
  goroot=$(go env GOROOT) || die "could not read GOROOT, whose go is on the test binary's PATH"
  echo "test binary $test_binary -test.count=$count under ${test2json:-go tool test2json} in $daemon_tree/packages/daemon/internal/daemon, LEGION_E2E_REPO_ROOT=$dispatch_tree, LEGION_E2E_PREBUILT_ENVOY=$prebuilt_envoy"
else
  echo "go test  -race -count=$count in $daemon_tree/packages/daemon, LEGION_E2E_REPO_ROOT=$dispatch_tree"
fi
run_tests() {
  local -a convert=(go tool test2json)
  [ -z "$test2json" ] || convert=("$test2json")
  if [ "$form" = test-binary ]; then
    cd "$daemon_tree/packages/daemon/internal/daemon" || exit
    unset LEGION_TEST_BUILD_BAZEL
    PATH="$goroot/bin:$PATH" PWD="$PWD" LEGION_E2E_REPO_ROOT=$dispatch_tree LEGION_E2E_PREBUILT_ENVOY=$prebuilt_envoy \
      LEGION_TEST_PG_DSN=$dsn DISPATCH_TEST_DATABASE_URL=$dsn BROKER_TEST_DATABASE_URL=$dsn LEGION_E2E_PG_DSN=$dsn \
      LEGION_TEST_OMP=$omp GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly SKEW_STATUS_FILE=$log_dir/test-binary.exit \
      "${convert[@]}" -t -p github.com/sjawhar/legion/daemon/internal/daemon \
      bash -c '"$@"; status=$?; echo "$status" >"$SKEW_STATUS_FILE"; exit "$status"' skew-test \
      "$test_binary" -test.v=test2json -test.paniconexit0 -test.timeout="$((60 * count))m" -test.count="$count" -test.run "$pattern"
  else
    cd "$daemon_tree/packages/daemon" || exit
    unset LEGION_TEST_BUILD_BAZEL LEGION_E2E_PREBUILT_ENVOY
    LEGION_E2E_REPO_ROOT=$dispatch_tree LEGION_TEST_PG_DSN=$dsn DISPATCH_TEST_DATABASE_URL=$dsn \
      BROKER_TEST_DATABASE_URL=$dsn LEGION_E2E_PG_DSN=$dsn LEGION_TEST_OMP=$omp \
      go test $(stamp_flags) ./internal/daemon -json -race -count="$count" -timeout "$((60 * count))m" -run "$pattern"
  fi
}
set +e
(run_tests) 2>"$work/$form.stderr.raw" | redact | tee "$log_dir/$form.json" | python3 -c "$report_py" "$expected" "$log_dir/verdict.tsv" "$count"
statuses=("${PIPESTATUS[@]}")
step tests-done
redact <"$work/$form.stderr.raw" >"$log_dir/$form.stderr.log"
stderr_status=$?
set -e
if [ -n "$prebuilt_trees" ]; then
  diag_t=$(date +%s%N)
  for diag_tree in "$daemon_tree" "$dispatch_tree"; do
    diag_name=${diag_tree##*/}
    find "$diag_tree" \( -newer "$diag_mark" -o -cnewer "$diag_mark" \) -fprintf "$work/diag-written-$diag_name" '%y %P\n' , \
      -type f -anewer "$diag_mark" -fprintf "$work/diag-read-$diag_name" '%P\n' 2>/dev/null || echo "skew-diag: find in $diag_name exited $?"
    echo "skew-diag: $diag_name: $(wc -l <"$work/diag-written-$diag_name") written, created or changed; $(wc -l <"$work/diag-read-$diag_name") files read"
    sed -n "1,120s/^/skew-diag: written $diag_name /p" "$work/diag-written-$diag_name"
    { sed 's#/[^/]*$##' "$work/diag-read-$diag_name" | sort | uniq -c | sort -rn | sed -n "1,60s/^/skew-diag: read dir $diag_name /p"; } || true
    sed -n "1,200s/^/skew-diag: read $diag_name /p" "$work/diag-read-$diag_name"
  done
  echo "skew-diag: scan took $((($(date +%s%N) - diag_t) / 1000000)) ms"
fi
status=${statuses[0]}
if [ "$form" = test-binary ]; then
  status=UNKNOWN
  ! read -r value 2>/dev/null <"$log_dir/test-binary.exit" || [[ ! $value =~ ^[0-9]+$ ]] || status=$value
fi
printf '%s\n' "$status" >"$log_dir/$form.exit" || die "could not write $log_dir/$form.exit"
wal_after='UNKNOWN (no reading before go test)' wal_bytes='UNKNOWN (no reading before go test)'
if [[ $wal_before =~ $lsn ]]; then
  if reading=$(pg_query "select l, pg_wal_lsn_diff(l, '$wal_before') from (select pg_current_wal_lsn() as l) s"); then
    if [[ $reading =~ ^[0-9A-F]+/[0-9A-F]+\ -?[0-9]+$ ]]; then
      wal_after=${reading%% *} wal_bytes=${reading#* }
    else
      wal_after="UNKNOWN (not an LSN and a byte count: $(psql_value "$reading"))" wal_bytes=$wal_after
    fi
  else
    wal_after=$(psql_reason $?) wal_bytes=$wal_after
  fi
fi
echo "wal_lsn_after_go_test=$wal_after"
echo "wal_bytes_during_go_test=$wal_bytes"
if [ -s "$log_dir/$form.stderr.log" ]; then
  if [ "$form" = go-test ]; then echo "--- go test's standard error"; else echo "--- $converter's standard error"; fi
  cat "$log_dir/$form.stderr.log"
fi
if [ "$form" = go-test ]; then
  echo "go test exited $status"
else
  echo "test binary exited $status; $converter exited ${statuses[0]}"
fi
echo "finished $(date -u +%Y-%m-%dT%H:%M:%SZ) after $((SECONDS - start_seconds)) s"
[ "${statuses[1]}" = 0 ] && [ "${statuses[2]}" = 0 ] && [ "$stderr_status" = 0 ] || die 'could not write the test log'
[ "${statuses[3]}" -le 1 ] || die "the result reader failed (exit ${statuses[3]})"
if [ "$form" = test-binary ] && { [ "$status" = 0 ] || [ "${statuses[0]}" = 0 ]; } && [ "$status" != "${statuses[0]}" ]; then
  die "$converter exited ${statuses[0]} and the test binary $status: the converter must exit 0 exactly when the binary did"
fi
# go in a workspace adds the sum of a module that no sums file of the build pins to go.work.sum, even
# with -mod=readonly. A sums file that go test changed, added or wrote where .gitignore hides it means
# a build read a module that its own commit does not pin, so no verdict on the tests holds.
sums=''
for tree in "$daemon_tree" "$dispatch_tree"; do
  changed=$(git -C "$tree" status --porcelain --untracked-files=all --ignored=matching -- '*.sum') ||
    die "could not read the sums files of the worktree $tree"
  while IFS= read -r line; do
    [ -z "$line" ] || sums+=$'\n'"${tree##*/}: $line"
  done <<<"$changed"
done
[ -z "$sums" ] || die "go test changed these sums files, so a build read a module that its own commit does not pin:$sums"
verdict_printed=true
if [ "$status" = 0 ] && [ "${statuses[3]}" = 0 ]; then
  echo 'SKEW PASS'
  exit 0
fi
echo 'SKEW FAIL'
exit 1
