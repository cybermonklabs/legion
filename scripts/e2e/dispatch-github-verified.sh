#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd -P)
self=$here/$(basename "$0")
dgv_root=$(cd "$here/../.." && pwd -P)
started=$SECONDS
label='dispatch github verified e2e'
usage='bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>'

refuse() {
  echo "FAIL prerequisites: $*" >&2
  exit 2
}

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$dgv_root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/port-range.sh
. "$dgv_root/scripts/e2e/lib/port-range.sh"
# shellcheck source-path=SCRIPTDIR source=lib/github-verified-store.sh
. "$dgv_root/scripts/e2e/lib/github-verified-store.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$dgv_root/scripts/e2e/lib/nats-server.sh"

dispatch_commit=''
listener_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --dispatch-commit | --listener-commit)
      [ $# -ge 2 ] || refuse "$1 takes a commit: $usage"
      if [ "$1" = --dispatch-commit ]; then dispatch_commit=$2; else listener_commit=$2; fi
      shift 2
      ;;
    --dispatch-commit=*)
      dispatch_commit=${1#*=}
      shift
      ;;
    --listener-commit=*)
      listener_commit=${1#*=}
      shift
      ;;
    *) refuse "unknown argument '$1': $usage" ;;
  esac
done
[[ "$dispatch_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--dispatch-commit must name the commit production's Dispatch serves by its 40 lowercase hex characters: $usage"
[[ "$listener_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--listener-commit must name the commit production's GitHub webhook listener serves by its 40 lowercase hex characters: $usage"

dgv_evidence=${DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR:-}
dgv_pg_port=${DISPATCH_GITHUB_VERIFIED_PG_PORT:-15091}
dgv_caller_home=$HOME
dgv_pg_bin=/usr/lib/postgresql/18/bin

[ "$(id -u)" -ne 0 ] || refuse "run it as a user other than root: initdb, which this run and the browser harness run, refuses root"
for tool in git go bun node curl wget weed jq timeout localedef sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
for tool in initdb pg_ctl postgres psql; do
  [ -x "$dgv_pg_bin/$tool" ] || refuse "$dgv_pg_bin/$tool is missing: the run needs PostgreSQL 18 there, as the CI browser image installs it"
done
(cd / && HOME=/nonexistent go version) >/dev/null 2>&1 ||
  refuse "go does not run without the caller's HOME: put the go binary itself on PATH, not a shim"
(cd / && HOME=/nonexistent bun --version) >/dev/null 2>&1 ||
  refuse "bun does not run without the caller's HOME: put the bun binary itself on PATH, not a shim"
port_problem=$(given_ports_problem "dispatch github verified" "$dgv_pg_port" "${dgv_store_ports[@]}") ||
  refuse "$port_problem: this run binds PostgreSQL's port (DISPATCH_GITHUB_VERIFIED_PG_PORT, default 15091) and the file store's 15092-15099"
git -C "$dgv_root" rev-parse --git-dir >/dev/null 2>&1 ||
  refuse "$dgv_root is no git checkout: run the driver from a clone of this repository"
git -C "$dgv_root" remote get-url origin >/dev/null 2>&1 ||
  refuse "the checkout has no remote origin to fetch the commits from"
go_cache=${GOCACHE:-$(cd / && go env GOCACHE)}
go_module_cache=${GOMODCACHE:-$(cd / && go env GOMODCACHE)}
bun_cache=${BUN_INSTALL_CACHE_DIR:-$dgv_caller_home/.bun/install/cache}
browsers=${PLAYWRIGHT_BROWSERS_PATH:-$dgv_caller_home/.cache/ms-playwright}

if [ -n "$dgv_evidence" ]; then
  mkdir -p "$dgv_evidence" || refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$dgv_evidence cannot be made"
  [ -z "$(ls -A "$dgv_evidence")" ] ||
    refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$dgv_evidence holds files already: name an empty directory, so the summary is this run's alone"
else
  dgv_evidence=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified-evidence.XXXXXXXX")
fi
dgv_evidence=$(cd "$dgv_evidence" && pwd -P)
mkdir -p "$dgv_evidence/logs" "$dgv_evidence/playwright"
: >"$dgv_evidence/steps.tsv"

dgv_work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified.XXXXXXXX")
dgv_pg_socket_dir=$(umask 077 && mktemp -d /tmp/dgv-pg.XXXXXXXX) || {
  rm -rf "$dgv_work"
  refuse "could not create a private PostgreSQL socket directory in /tmp"
}
dgv_pw_root=$(umask 077 && mktemp -d /tmp/dgv-pw.XXXXXXXX) || {
  rm -rf "$dgv_work" "$dgv_pg_socket_dir"
  refuse "could not create a private directory in /tmp for the browser harness"
}
dispatch_tree=$dgv_work/dispatch-tree
listener_tree=$dgv_work/listener-tree
[ "$listener_commit" != "$dispatch_commit" ] || listener_tree=$dispatch_tree
dgv_verified_dir=$dispatch_tree/packages/envoy/out/dispatch-verified-github
dgv_static_dir=$dispatch_tree/packages/envoy/out/dispatch-e2e-broker
dgv_listener_bin=$dgv_work/listener-bin/listener
dgv_store_dir=$dgv_evidence/file-store
trees=()
step_seconds=1800
stop_seconds=120
dgv_step_log=''
step_pid=''
step_expired=''
last_rc=0
final_status=1
merged='not read'

repo_git() { HOME=$dgv_caller_home GIT_TERMINAL_PROMPT=0 git -C "$dgv_root" "$@"; }

group_runs() {
  local stat_file stat
  local -a fields
  for stat_file in /proc/[0-9]*/stat; do
    stat=''
    { IFS= read -r -d '' stat <"$stat_file"; } 2>/dev/null || :
    [ -n "$stat" ] || continue
    read -r -a fields <<<"${stat##*) }"
    [ "${fields[2]:-}" != "$1" ] || [ "${fields[0]}" = Z ] || return 0
  done
  return 1
}

wait_group() {
  local deadline=$((SECONDS + stop_seconds))
  echo "$2: waiting up to ${stop_seconds}s until no process of the step whose log is $dgv_step_log runs" >&2
  while group_runs "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  if group_runs "$1"; then
    echo "$2: the step whose log is $dgv_step_log still ran ${stop_seconds}s after its TERM, so its process group gets a KILL, which leaves a browser harness's stacks running" >&2
    kill -KILL -- "-$1" 2>/dev/null || :
    deadline=$((SECONDS + 5))
    while group_runs "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  fi
  return 0
}

stop_step() {
  if [ -z "$step_expired" ]; then
    kill -TERM "$step_pid" 2>/dev/null
    wait "$step_pid" 2>/dev/null
  fi
  wait_group "$step_pid" teardown
  step_pid=''
}

teardown() {
  local commands
  [ -z "$step_pid" ] || stop_step
  trap '' INT TERM HUP
  (
    if [ -s "$dgv_work/weed.pid" ]; then
      pid=$(cat "$dgv_work/weed.pid")
      kill "$pid" 2>/dev/null
      for _ in 1 2 3 4 5 6 7 8 9 10; do
        kill -0 "$pid" 2>/dev/null || break
        sleep 1
      done
      kill -9 "$pid" 2>/dev/null
    fi
    if [ -f "$dgv_work/pg/postmaster.pid" ]; then
      "$dgv_pg_bin/pg_ctl" -D "$dgv_work/pg" -m fast -w -t 60 stop >/dev/null 2>&1
    fi
    for tree in "${trees[@]}"; do
      [ ! -d "$tree" ] || repo_git worktree remove --force "$tree" >/dev/null 2>&1
    done
    rm -rf "$dgv_work" "$dgv_pg_socket_dir" "$dgv_pw_root"
    repo_git worktree prune >/dev/null 2>&1
  ) &
  commands=$!
  trap 'ignored INT' INT
  trap 'ignored TERM' TERM
  trap 'ignored HUP' HUP
  while kill -0 "$commands" 2>/dev/null; do wait "$commands"; done
  [ ! -e "$dgv_work" ] || echo "teardown: the work directory $dgv_work is still there: remove it by hand" >&2
}

ignored() {
  echo "teardown: $1 ignored, since the teardown is running, and the commands it runs after the step's stop ignore it too: it takes up to $((stop_seconds + 75))s to stop the step, the file store and the Go tests' PostgreSQL, then removes the work directory; a KILL ends the driver at once and can leave them running" >&2
}

cleanup() {
  local rc=$1
  trap - EXIT
  trap 'ignored INT' INT
  trap 'ignored TERM' TERM
  trap 'ignored HUP' HUP
  set +e
  teardown
  run_verdict "$rc" \
    "$label: PASS in $((SECONDS - started))s (evidence: $dgv_evidence)" \
    "$label: FAIL after $((SECONDS - started))s (evidence: $dgv_evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM
trap 'cleanup 129' HUP

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    PATH | TMPDIR | LANG | LANGUAGE | LC_* | TZ | TERM | USER | LOGNAME | SHELL | HOSTNAME | PWD | OLDPWD | SHLVL) ;;
    GOROOT | GOTOOLCHAIN | GOPROXY | GOSUMDB | GONOSUMDB | GOPRIVATE | GONOPROXY | GOINSECURE) ;;
    http_proxy | https_proxy | no_proxy | HTTP_PROXY | HTTPS_PROXY | NO_PROXY | SSL_CERT_FILE | SSL_CERT_DIR) ;;
    *) unset "$name" 2>/dev/null || true ;;
  esac
done
export HOME=$dgv_work/home GOCACHE=$go_cache GOMODCACHE=$go_module_cache
export BUN_INSTALL_CACHE_DIR=$bun_cache PLAYWRIGHT_BROWSERS_PATH=$browsers
mkdir -p "$HOME"

step() {
  local name=$1 checks=$2 dir=$3
  shift 3
  local from=$SECONDS seconds reason=''
  dgv_step_log=$dgv_evidence/logs/$name.log
  last_rc=0
  rm -f "$dgv_work/judge"
  echo "== $name ($checks)"
  echo "   in $dir: $*"
  (cd "$dir" && exec timeout "$step_seconds" bash -c 'unexported "$@"' _ "$@") \
    >"$dgv_step_log" 2>&1 </dev/null &
  step_pid=$!
  wait "$step_pid" || last_rc=$?
  if [ "$last_rc" -eq 124 ]; then
    step_expired=1
    wait_group "$step_pid" "$name expired at ${step_seconds}s"
    step_expired=''
  fi
  step_pid=''
  tail -n 15 "$dgv_step_log" | cut -c1-400 | sed 's/^/   | /'
  seconds=$((SECONDS - from))
  [ ! -s "$dgv_work/judge" ] || reason=$(tail -n 1 "$dgv_work/judge")
  [ -n "$reason" ] || reason=$(awk 'NF { line = $0 } END { print line }' "$dgv_step_log")
  [ -n "$reason" ] || reason='its log holds no line'
  reason=${reason//[$'\t\r']/ }
  printf '%s\t%s\t%s\t0\t%s\t%s\n' "$name" "$checks" "$last_rc" "$seconds" "${reason:0:400}" \
    >>"$dgv_evidence/steps.tsv"
  if [ "$last_rc" -eq 0 ]; then
    echo "ok $name (${seconds}s)"
  else
    echo "FAIL $name: exit $last_rc, wanted 0 (${seconds}s); its log is $dgv_step_log"
  fi
}

report() {
  local missed
  {
    echo "| Step | Checks | Exit | Wanted exit | Seconds |"
    echo "| --- | --- | ---: | ---: | ---: |"
    awk -F'\t' '{ printf "| %s | %s | %s | %s | %s |\n", $1, $2, $3, $4, $5 }' "$dgv_evidence/steps.tsv"
    echo
    awk -F'\t' -v every="$every" '
      BEGIN { n = split(every, order, /, */) }
      {
        k = split($2, own, /, */)
        for (i = 1; i <= k; i++) {
          steps[own[i]]++
          if ($3 != $4) {
            if (missed[own[i]]++) why[own[i]] = why[own[i]] "; "
            why[own[i]] = why[own[i]] $1 " (exit " $3 "): " $6
          }
        }
      }
      END {
        for (i = 1; i <= n; i++) {
          check = order[i]
          if (missed[check]) {
            printf "%s: FAIL, %d of its %d steps missed: %s\n", check, missed[check], steps[check], why[check]
          } else {
            printf "%s: PASS, all %d of its steps met their wanted exit\n", check, steps[check]
          }
        }
      }' "$dgv_evidence/steps.tsv"
  } >"$dgv_evidence/summary.md"
  echo "== summary"
  cat "$dgv_evidence/summary.md"
  missed=$(awk -F'\t' '$3 != $4 { n++ } END { print n + 0 }' "$dgv_evidence/steps.tsv")
  echo "steps that missed their wanted exit: $missed of $(wc -l <"$dgv_evidence/steps.tsv")"
  echo "Dispatch commit $dispatch_commit, listener commit $listener_commit"
  if [ "$merged" != yes ]; then
    echo "this run is no evidence: the driver is not at a merged commit of main ($merged)"
    final_status=3
  elif [ "$missed" -ne 0 ]; then
    final_status=1
  else
    final_status=0
  fi
}

need() {
  step "$@"
  [ "$last_rc" -ne 0 ] || return 0
  echo "every later step needs what $1 makes, so none of them ran: only fetch and dispatch-tree end the run when they fail"
  report
  exit "$final_status"
}

read_provenance() {
  local head main pair path file blob own
  merged=yes
  head=$(repo_git rev-parse --verify -q 'HEAD^{commit}') || head=''
  echo "driver commit: ${head:-none} (HEAD of $dgv_root)"
  [ -n "$head" ] || merged="the checkout's HEAD names no commit"
  case "$(repo_git remote get-url origin)" in
    https://github.com/cybermonklabs/legion | https://github.com/cybermonklabs/legion.git)
      echo "origin: https://github.com/cybermonklabs/legion"
      ;;
    *)
      echo "origin: not https://github.com/cybermonklabs/legion"
      [ "$merged" != yes ] || merged="origin is not https://github.com/cybermonklabs/legion, so its main is not this repository's"
      ;;
  esac
  main=''
  if repo_git fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main; then
    main=$(repo_git rev-parse --verify -q refs/remotes/origin/main) || main=''
  fi
  echo "origin/main: ${main:-not read}"
  if [ -z "$main" ]; then
    [ "$merged" != yes ] || merged="origin's main could not be fetched"
  elif [ -n "$head" ] && repo_git merge-base --is-ancestor "$head" "$main"; then
    echo "the driver commit is an ancestor of origin/main: yes"
  else
    echo "the driver commit is an ancestor of origin/main: no"
    [ "$merged" != yes ] || merged="the driver commit is not an ancestor of origin/main"
  fi
  for pair in "scripts/e2e/dispatch-github-verified.sh=$self" "scripts/e2e/lib/run-verdict.sh=$dgv_root/scripts/e2e/lib/run-verdict.sh"; do
    path=${pair%%=*}
    file=${pair#*=}
    blob=$(repo_git rev-parse --verify -q "${head:-HEAD}:$path") || blob=''
    own=$(repo_git hash-object --path="$path" -- "$file")
    if [ -n "$blob" ] && [ "$blob" = "$own" ]; then
      echo "$file: the driver commit's $path"
    else
      echo "$file: not the driver commit's $path"
      [ "$merged" != yes ] || merged="$file is not the driver commit's $path"
    fi
  done
  if [ "$merged" = yes ]; then
    echo "the driver is at a merged commit of main: yes"
  else
    echo "the driver is at a merged commit of main: no, $merged; the run makes every step and then exits 3"
  fi
}


unexported() {
  local -a names
  mapfile -t names < <(compgen -e dgv_)
  [ "${#names[@]}" -eq 0 ] || export -n "${names[@]}"
  mapfile -t names < <(compgen -A function)
  export -fn "${names[@]}"
  "$@"
}

judge() {
  echo "$1"
  echo "$1" >>"$dgv_work/judge"
}

fetch_commits() {
  set -euo pipefail
  local commit
  repo_git fetch --no-tags origin "$@"
  for commit in "$@"; do
    echo "$commit: $(repo_git log -1 --format='tree %T, parents %P, committed %cI' "$commit")"
  done
}

add_tree() {
  set -euo pipefail
  local checked_out
  repo_git worktree add --detach "$1" "$2"
  checked_out=$(git -C "$1" rev-parse HEAD)
  if [ "$checked_out" != "$2" ]; then
    judge "$1 holds $checked_out, not $2"
    return 1
  fi
  git -C "$1" log -1 --format='%H tree %T parents %P'
}

toolchain() {
  set -uo pipefail
  local status=0 go_version bun_version node_version pin weed_version
  go_version=$(cd packages/envoy && go version) || {
    judge "go version failed in packages/envoy"
    status=1
  }
  echo "go in packages/envoy: $go_version"
  bun_version=$(bun --version) || {
    judge "bun --version failed"
    status=1
  }
  echo "bun: $bun_version"
  if [ -f .bun-version ]; then
    pin=$(tr -d '[:space:]' <.bun-version)
    if [ "$bun_version" != "$pin" ]; then
      judge "bun $bun_version is not the $pin this commit's .bun-version pins, which CI installs and runs"
      status=1
    fi
  fi
  node_version=$(node --version) || {
    judge "node --version failed"
    status=1
  }
  echo "node: $node_version"
  "$dgv_pg_bin/postgres" --version || {
    judge "$dgv_pg_bin/postgres --version failed"
    status=1
  }
  weed_version=$(weed version 2>&1) || {
    judge "weed version failed"
    status=1
  }
  echo "weed: ${weed_version%%$'\n'*}"
  echo "Playwright's browsers: $PLAYWRIGHT_BROWSERS_PATH"
  return "$status"
}

dashboard() {
  set -euo pipefail
  DISPATCH_TEST_HOOKS=1 bun --bun run build:web
  ls -l web/dist/THIRD_PARTY_NOTICES.txt
}

static_build() {
  CGO_ENABLED=0 go build -ldflags='-s -w' -o "$1" "${@:2}"
}

static_server_build() {
  local stamp
  mapfile -t stamp < <(nats_server_stamp . -s -w)
  CGO_ENABLED=0 go build "${stamp[@]}" -o "$1" "${@:2}"
}

static_dispatch() {
  CGO_ENABLED=0 go build -tags testhooks -ldflags='-s -w' -o "$1" "$dgv_dispatch_package"
}

static_cipher_fake() {
  if [ -d ./cmd/cipher-fake ]; then
    static_build "$1/" ./cmd/cipher-fake
  else
    echo "this commit holds no ./cmd/cipher-fake: none is built"
  fi
}

verified_binaries() {
  set -euo pipefail
  local stamp
  mapfile -t stamp < <(nats_server_stamp . -s -w)
  mkdir -p "$dgv_verified_dir"
  static_dispatch "$dgv_verified_dir/dispatch"
  static_build "$dgv_verified_dir/" ./cmd/dev-oidc-issuer
  static_cipher_fake "$dgv_verified_dir"
  static_server_build "$dgv_verified_dir/" ./internal/testnats/cmd/natsd
  CGO_ENABLED=0 go test -c -tags testhooks "${stamp[@]}" -o "$dgv_verified_dir/dispatch-iap-e2e" "$dgv_dispatch_package"
  if [ -d ./internal/testnats/cmd/fixturebuckets ]; then
    static_server_build "$dgv_verified_dir/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  else
    echo "this commit holds no ./internal/testnats/cmd/fixturebuckets: none is built"
  fi
  (cd "$dgv_verified_dir" && sha256sum ./*)
}

listener_build() {
  set -euo pipefail
  local dispatch_tree=$1 dispatch_commit=$2 dir=${dgv_listener_bin%/*}
  mkdir -p "$dir"
  static_build "$dgv_listener_bin" ./cmd/listener
  sha256sum "$dgv_listener_bin"
  if ! grep -qs fixturebuckets "$dispatch_tree/packages/dispatch/e2e/run-github-listener.sh"; then
    echo "the Dispatch commit's e2e/run-github-listener.sh provisions no bus: no fixturebuckets is placed"
    return 0
  fi
  if [ -d ./internal/testnats/cmd/fixturebuckets ]; then
    static_server_build "$dir/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
    echo "fixturebuckets: built from the listener commit"
  elif [ -x "$dgv_verified_dir/fixturebuckets" ]; then
    cp "$dgv_verified_dir/fixturebuckets" "$dir/fixturebuckets"
    echo "fixturebuckets: copied from the verified binaries of the Dispatch commit $dispatch_commit, since the listener commit holds no ./internal/testnats/cmd/fixturebuckets"
  else
    judge "the Dispatch commit's e2e/run-github-listener.sh provisions the bus with fixturebuckets, but neither the listener commit holds ./internal/testnats/cmd/fixturebuckets nor the verified-binaries step built one"
    return 1
  fi
  sha256sum "$dir/fixturebuckets"
}

static_binaries() {
  set -euo pipefail
  mkdir -p "$dgv_static_dir"
  static_dispatch "$dgv_static_dir/dispatch"
  static_build "$dgv_static_dir/" ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed
  static_cipher_fake "$dgv_static_dir"
  static_server_build "$dgv_static_dir/" ./internal/testnats/cmd/natsd
  static_build "$dgv_static_dir/broker" ./cmd/cipherd
  (cd "$dgv_static_dir" && sha256sum ./*)
}

read_connections() {
  set -euo pipefail
  local connections
  connections=$(go run ./internal/dispatch/store/cmd/connections)
  [[ "$connections" =~ ^[1-9][0-9]*$ ]] || {
    judge "go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"
    return 1
  }
  echo "$connections" >"$dgv_work/connections"
  echo "connections=$connections"
}

postgres_start() {
  set -euo pipefail
  local script=.github/scripts/postgres-service-settings.sh settings
  local shape='^postgres( -c [A-Za-z_][A-Za-z0-9_.]*=[^[:space:]]+)+$'
  if [ -f "$script" ]; then
    settings=$(bash "$script" --command)
    if ! [[ "$settings" =~ $shape ]]; then
      judge "$script --command printed '$settings', not postgres and its -c <name>=<value> settings"
      return 1
    fi
    settings=${settings#postgres }
    echo "the server's settings, from this commit's $script --command: $settings"
  else
    settings='-c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1030 -c max_prepared_transactions=10'
    echo "this commit holds no $script: the server's settings are the five that file holds at main 8d2eb382: $settings"
  fi
  mkdir -p "$dgv_work/locale"
  localedef -i en_US -f UTF-8 "$dgv_work/locale/en_US.utf8" || [ -f "$dgv_work/locale/en_US.utf8/LC_COLLATE" ]
  export LOCPATH="$dgv_work/locale:/usr/lib/locale"
  "$dgv_pg_bin/initdb" -D "$dgv_work/pg" -U postgres --auth=trust -E UTF8
  "$dgv_pg_bin/pg_ctl" -D "$dgv_work/pg" -l "$dgv_evidence/logs/postgres-server.log" -w -t 60 start \
    -o "-c listen_addresses=127.0.0.1 -c port=$dgv_pg_port -c unix_socket_directories='$dgv_pg_socket_dir' $settings"
  "$dgv_pg_bin/psql" -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$dgv_pg_port" -U postgres -d postgres -At \
    -c 'select version()' \
    -c "create database locale_probe encoding 'UTF8' locale 'en_US.utf8' template template0" \
    -c 'drop database locale_probe'
  echo "the Go tests' DISPATCH_TEST_DATABASE_URL: postgres://postgres@127.0.0.1:$dgv_pg_port/postgres?sslmode=disable"
}

chromium_launch() {
  bun -e 'import("@playwright/test").then(({ chromium }) => chromium.launch()).then(async (b) => { console.log("chromium", b.version()); await b.close(); })'
}

go_tests() {
  set -uo pipefail
  local status=0
  DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:$dgv_pg_port/postgres?sslmode=disable" go test $(nats_server_stamp .) -tags testhooks "$@" || status=$?
  awk -v judge="$dgv_work/judge" '
    /^--- PASS: / { passed++ }
    /^--- FAIL: / { failed++ }
    /^--- SKIP: / { skipped++; names = names " " $3 }
    /^[ \t]+--- PASS: / { sub_passed++ }
    /^[ \t]+--- FAIL: / { sub_failed++ }
    /^[ \t]+--- SKIP: / { sub_skipped++ }
    /\[no tests to run\]|\[no test files\]/ { empty = empty " " $2 }
    /^FAIL[ \t]+[^ \t]+[ \t]+\[(build|setup) failed\]/ { broken = broken " " $2 }
    END {
      line = sprintf("go tests: top level %d passed, %d failed, %d skipped; subtests %d passed, %d failed, %d skipped", passed, failed, skipped, sub_passed, sub_failed, sub_skipped)
      if (broken != "") line = line "; not built or set up:" broken
      if (empty != "") line = line "; no test ran in" empty
      if (skipped) line = line "; skipped:" names
      print line
      print line >>judge
      exit !(passed > 0 && failed == 0 && sub_failed == 0 && empty == "" && broken == "")
    }
  ' "$dgv_step_log" || [ "$status" -ne 0 ] || status=1
  return "$status"
}

profile_env() {
  echo "DISPATCH_E2E_PG_BIN=$dgv_pg_bin"
  if [ -s "$dgv_work/connections" ]; then
    echo "DISPATCH_E2E_PG_CONNECTIONS=$(cat "$dgv_work/connections")"
  fi
  case "$1" in
    verified | cache)
      echo DISPATCH_E2E_PROCESSES=2
      echo DISPATCH_E2E_SIGNIN=oidc
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$dgv_verified_dir"
      echo "DISPATCH_E2E_SERVER_BIN=$dgv_verified_dir/dispatch"
      echo "DISPATCH_E2E_IAP_SERVER_BIN=$dgv_verified_dir/dispatch-iap-e2e"
      echo "DISPATCH_E2E_ISSUER_BIN=$dgv_verified_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_LISTENER_BIN=$dgv_listener_bin"
      if [ "$1" = cache ]; then echo DISPATCH_E2E_GITHUB_EVENTS=1; fi
      ;;
    ordinary)
      echo "DISPATCH_E2E_SERVER_BIN=$dgv_static_dir/dispatch"
      echo "DISPATCH_E2E_ISSUER_BIN=$dgv_static_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$dgv_static_dir"
      echo "DISPATCH_E2E_FILE_STORE_ENDPOINT=$(file_store_endpoint)"
      echo DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
      ;;
  esac
}

playwright_test() {
  local cli
  local -a assignments
  cli=$(node -p 'require.resolve("@playwright/test/cli")') || {
    judge "node finds no @playwright/test/cli from packages/dispatch, which the install step installs"
    return 127
  }
  mapfile -t assignments < <(profile_env "$1")
  printf 'environment: %s\n' "${assignments[@]}"
  echo "Playwright's CLI: $cli"
  env "${assignments[@]}" node "$cli" test --config e2e/playwright.config.ts --project=chromium \
    --workers=1 --retries=0 "${@:3}" "$2"
}

pw_list() {
  set -uo pipefail
  local status=0 listed
  playwright_test "$2" "$3" --list || status=$?
  listed=$(sed -nE 's/^Total: ([0-9]+) tests? in .*/\1/p' "$dgv_step_log" | tail -n 1)
  echo "${listed:-0}" >"$dgv_evidence/playwright/$1.listed"
  [ "$status" -eq 0 ] || return "$status"
  if [ "${listed:-0}" -eq 0 ]; then
    judge "the list selects no row of $3 under the $2 profile"
    return 1
  fi
  judge "listed $listed rows"
}

pw_run() {
  set -uo pipefail
  local status=0 listed rows report="$dgv_evidence/playwright/$1.json" harness_tmp
  listed=$(cat "$dgv_evidence/playwright/$1.listed" 2>/dev/null) || listed=0
  harness_tmp=$(mktemp -d "$dgv_pw_root/$1.XXXX") || {
    judge "could not make the browser harness's TMPDIR under $dgv_pw_root"
    return 1
  }
  TMPDIR=$harness_tmp PLAYWRIGHT_JSON_OUTPUT_NAME=$report playwright_test "$2" "$3" \
    --reporter=list,json --output "$dgv_evidence/playwright/$1" || status=$?
  rm -rf "$harness_tmp"
  [ "$status" -ne 127 ] || return "$status"
  if [ ! -s "$report" ]; then
    judge "Playwright wrote no JSON report to $report"
    return 1
  fi
  jq -r '.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? |
    "row \(.status) (\(.results[-1].status // "not run")): \($title)"' "$report"
  rows=$(jq -r --argjson listed "${listed:-0}" '.stats |
    "rows: \(.expected) expected, \(.unexpected) unexpected, \(.flaky) flaky, \(.skipped) skipped; \($listed) listed"' "$report")
  judge "$rows"
  jq -e --argjson listed "${listed:-0}" '.stats |
    $listed > 0 and .expected == $listed and .unexpected == 0 and .flaky == 0 and .skipped == 0' \
    "$report" >/dev/null || [ "$status" -ne 0 ] || status=1
  return "$status"
}

dgv_filer_collection=dispatch-e2e-objects

export dgv_root dgv_caller_home dgv_evidence dgv_work dgv_pg_bin dgv_pg_port dgv_verified_dir
export dgv_static_dir dgv_listener_bin dgv_store_dir dgv_filer_collection dgv_step_log
export dgv_pg_socket_dir dgv_pw_root
export dgv_s3_port dgv_s3_grpc_port dgv_master_port dgv_master_grpc_port dgv_filer_port
export dgv_filer_grpc_port dgv_volume_port dgv_volume_grpc_port
export -f unexported judge repo_git fetch_commits add_tree toolchain dashboard static_build static_server_build static_dispatch
export -f static_cipher_fake nats_server_stamp
export -f verified_binaries listener_build static_binaries read_connections postgres_start
export -f file_store_start file_store_ready file_store_endpoint chromium_launch go_tests profile_env
export -f playwright_test pw_list pw_run

echo "== driver"
read_provenance >"$dgv_evidence/provenance.txt"
sed 's/^/   /' "$dgv_evidence/provenance.txt"
echo "   evidence: $dgv_evidence"

every='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes, c-sublist-editor'
verified='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes'
cache='c-snippet, c-snippet-events, c-snippet-lifetimes'
ordinary='c-snippet, c-sublist-editor'
envoy=$dispatch_tree/packages/envoy
web=$dispatch_tree/packages/dispatch

spec() {
  step "$1-list" "$3" "$web" pw_list "$1" "$2" "$4"
  step "$1" "$3" "$web" pw_run "$1" "$2" "$4"
}

if [ "$listener_tree" = "$dispatch_tree" ]; then
  need fetch "$every" "$dgv_root" fetch_commits "$dispatch_commit"
else
  need fetch "$every" "$dgv_root" fetch_commits "$dispatch_commit" "$listener_commit"
fi
trees+=("$dispatch_tree")
need dispatch-tree "$every" "$dgv_work" add_tree "$dispatch_tree" "$dispatch_commit"
dgv_dispatch_package=./cmd/dispatchd
[ -d "$envoy/cmd/dispatchd" ] || dgv_dispatch_package=./cmd/dispatch
export dgv_dispatch_package
if [ "$listener_tree" != "$dispatch_tree" ]; then
  trees+=("$listener_tree")
  step listener-tree "$cache" "$dgv_work" add_tree "$listener_tree" "$listener_commit"
fi

step toolchain "$every" "$dispatch_tree" toolchain
step install "$every" "$dispatch_tree" bun install --frozen-lockfile --ignore-scripts
step contracts "$every" "$dispatch_tree/packages/contracts" bun run build:dispatch
step dashboard "$every" "$web" dashboard
step verified-binaries "$verified" "$envoy" verified_binaries
step listener "$cache" "$listener_tree/packages/envoy" listener_build "$dispatch_tree" "$dispatch_commit"
step static-binaries "$ordinary" "$envoy" static_binaries
step connections "$every" "$envoy" read_connections
step postgres 'c-snippet, c-github-account, c-snippet-lifetimes' "$dispatch_tree" postgres_start
step file-store "$ordinary" "$dgv_work" file_store_start
step file-store-ready "$ordinary" "$dgv_root" file_store_ready
step chromium "$every" "$web" chromium_launch

# $dispatch_tree is the serving commit, which may be from before store/integration and github.
store_tests=(./internal/dispatch/store/)
[ ! -d "$envoy/internal/dispatch/store/integration" ] || store_tests+=(./internal/dispatch/store/integration/)
github_tests=(./internal/dispatch/githubapp/)
[ ! -d "$envoy/internal/dispatch/github" ] || github_tests+=(./internal/dispatch/github/)
step go-store 'c-snippet, c-github-account' "$envoy" go_tests -count=1 -v -timeout 300s \
  -run 'GitHub|Refresh|Link|Migration|^TestTheCheckRowsAgreeWithTheirGoCode$|^TestEveryPredicateCheckAgreesWithItsGoCode$' \
  "${store_tests[@]}"
step go-api-github c-snippet "$envoy" go_tests -count=1 -v -run GitHub \
  ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/delivery/ \
  ./internal/dispatch/api/tests/github/ \
  ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/closes/ ./internal/dispatch/api/tests/issuestate/ \
  ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/tests/workflow/ \
  ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/
step go-api-read-class c-snippet "$envoy" go_tests -count=1 -v -run 'EveryRead|ReadClass' \
  ./internal/dispatch/api/tests/asks/ ./internal/dispatch/api/tests/checks/ \
  ./internal/dispatch/api/tests/conversations/ ./internal/dispatch/api/tests/artifacts/ \
  ./internal/dispatch/api/tests/issuelists/ ./internal/dispatch/api/tests/issues/ \
  ./internal/dispatch/api/tests/projects/ ./internal/dispatch/api/tests/rest/ \
  ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/
step go-githuboauth c-github-account "$envoy" go_tests -count=1 -v ./internal/dispatch/githuboauth/
step go-routes c-github-account "$envoy" go_tests -count=1 -v -run 'GitHubLink|BrowserPrincipal' ./internal/dispatch/routes/
step go-cmd-dispatch c-github-account "$envoy" go_tests -count=1 -v -run 'Settings|README|GitHub' \
  -skip '^TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository$' "$dgv_dispatch_package/"
step go-github 'c-snippet, c-github-account, c-snippet-lifetimes' "$envoy" go_tests -count=1 -v "${github_tests[@]}"

spec ui verified c-snippet e2e/github-line-snippets.e2e.ts
spec account verified c-github-account e2e/github-account-link.multiprocess.e2e.ts
spec cache cache "$cache" e2e/github-snippet-cache.multiprocess.e2e.ts
spec places ordinary c-snippet e2e/github-snippet-places.e2e.ts
spec sublist ordinary c-sublist-editor e2e/sublist-kept.e2e.ts

report
[ "$final_status" -eq 0 ] || exit "$final_status"
run_end
