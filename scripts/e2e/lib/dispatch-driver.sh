# shellcheck shell=bash
# Shared checkout evidence, work isolation and commands for the task-form and witness drivers.
# Sourced, never run: defines the dispatch_driver_* functions below.
# Callers supply root, out, allow_dirty and pg_bin. dispatch_driver_record PATH resolves out and
# sets commit; dispatch_driver_isolate_work sets work and pg_bin and exports the environment, and
# reads root only to source lib/host-tools.sh where host_tools is not yet defined.
# Each caller keeps its failure-status policy; dispatch_driver_log_check returns the step's status.

# PREFIX is the calling driver's name, so a provenance refusal names that driver.
dispatch_driver_refuse() { local prefix=$1; shift; printf '%s: %s\n' "$prefix" "$*" >&2; exit 2; }

dispatch_driver_record() {
  local path=$1 dirty file_hash blob_hash prefix
  prefix=${path##*/}
  prefix=${prefix%.sh}
  commit=$(git -C "$root" rev-parse HEAD)
  dirty=$(git -C "$root" status --porcelain --untracked-files=all)
  file_hash=$(git -C "$root" hash-object "$root/$path")
  blob_hash=$(git -C "$root" rev-parse --verify "HEAD:$path" 2>/dev/null || printf missing)
  mkdir -p -- "$out"
  out=$(cd -- "$out" && pwd -P)
  [[ ! -e $out/statuses ]] || dispatch_driver_refuse "$prefix" "$out already holds statuses; use a new output directory"
  printf 'repository=cybermonklabs/legion\npath=%s\ncommit=%s\nblob_hash=%s\nfile_hash=%s\nallow_dirty=%s\n' \
    "$path" "$commit" "$blob_hash" "$file_hash" "$allow_dirty" > "$out/driver.txt"
  printf '%s\n' "$dirty" > "$out/checkout-status.log"
  if [[ -n $dirty || $blob_hash != "$file_hash" ]]; then
    printf 'modified_checkout=1\n' >> "$out/driver.txt"
    ((allow_dirty)) || dispatch_driver_refuse "$prefix" 'checkout or driver differs from HEAD; use --allow-dirty for a recorded pre-push run'
  else
    printf 'modified_checkout=0\n' >> "$out/driver.txt"
  fi
}

dispatch_driver_isolate_work() {
  work=$out/work
  mkdir -p "$work"/{home,tmp,cache,config,state,data,go-build,go-mod,bun-cache,ms-playwright}
  # Every step below runs under the run's own HOME and starts bun, bunx and python3 by name, the
  # builds, Playwright and the harness's port keepers among them; so those go first on PATH, each
  # by its own path, read while HOME is still the caller's (lib/host-tools.sh).
  local host_bin
  # A Job of structural-witness-job.sh has no checkout to source it from: the Job's script holds
  # the text of lib/host-tools.sh ahead of this library's.
  # shellcheck source-path=SCRIPTDIR source=host-tools.sh
  declare -F host_tools > /dev/null || . "$root/scripts/e2e/lib/host-tools.sh"
  host_bin=$(host_tools "$work/host-bin" bun bunx python3) ||
    dispatch_driver_refuse dispatch-driver 'bun, bunx or python3 has no path of its own; host_tool said why above'
  export PATH="$host_bin:$PATH"
  export HOME="$work/home" TMPDIR="$work/tmp" XDG_CACHE_HOME="$work/cache"
  export XDG_CONFIG_HOME="$work/config" XDG_STATE_HOME="$work/state" XDG_DATA_HOME="$work/data"
  export GOCACHE="$work/go-build" GOMODCACHE="$work/go-mod" BUN_INSTALL_CACHE_DIR="$work/bun-cache"
  export PLAYWRIGHT_BROWSERS_PATH="$work/ms-playwright"
  export GOMAXPROCS=${GOMAXPROCS:-6} GOGC=${GOGC:-60} GOFLAGS=${GOFLAGS:--p=6}
  unset DATABASE_URL DISPATCH_TEST_DATABASE_URL PLAYWRIGHT_BASE_URL DISPATCH_E2E_REUSE_SERVERS
  unset DISPATCH_E2E_PROCESSES DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_SERVER_BIN
  if [[ -z $pg_bin ]]; then pg_bin=$(pg_config --bindir); fi
  export DISPATCH_E2E_PG_BIN="$pg_bin"
}

dispatch_driver_log_check() {
  local name=$1 rc=0; shift
  "$@" > "$out/$name.log" 2>&1 || rc=$?
  printf '%s=%s\n' "$name" "$rc" | tee -a "$out/statuses"
  return "$rc"
}

dispatch_driver_in_dir() { local dir=$1; shift; (cd -- "$dir" && "$@"); }

# dispatch_driver_playwright DIR REPORT PROJECT SPEC PATTERN runs SPEC from DIR, the dispatch
# package, in Playwright project PROJECT with one worker, --max-failures=0 and the list and JSON
# reporters, writing the JSON report to REPORT. A nonempty PATTERN narrows the rows (--grep).
dispatch_driver_playwright() {
  local dir=$1 report=$2 project=$3 spec=$4 narrow=$5
  local extra=()
  if [[ -n $narrow ]]; then extra+=(--grep "$narrow"); fi
  dispatch_driver_in_dir "$dir" env PLAYWRIGHT_JSON_OUTPUT_NAME="$report" \
    bunx playwright test --config=e2e/playwright.config.ts --project="$project" --workers=1 \
    --max-failures=0 --reporter=list,json "$spec" "${extra[@]}"
}

# dispatch_driver_keep_results DIR DEST copies the JSON results, error contexts and traces under
# DIR/e2e/test-results, DIR being the dispatch package, into DEST with their paths. It returns
# nonzero when DEST cannot be created or a file cannot be copied: its caller runs it on the left
# of ||, where set -e does not act, so the steps are chained with &&, and find's -exec ... + exits
# with cp's failure where -exec ... \; reads it as a false test and exits 0.
dispatch_driver_keep_results() {
  local dir=$1 dest=$2
  mkdir -p "$dest" && (cd -- "$dir" && find e2e/test-results \
    \( -name '*.json' -o -name error-context.md -o -name trace.zip \) \
    -exec cp --parents -t "$dest/" -- {} +)
}

dispatch_driver_fetch_history() {
  local shallow=()
  if [[ $(git -C "$root" rev-parse --is-shallow-repository) == true ]]; then shallow+=(--unshallow); fi
  git -C "$root" fetch --quiet --filter=blob:none "${shallow[@]}" origin \
    '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
}
