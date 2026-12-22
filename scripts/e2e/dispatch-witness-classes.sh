#!/usr/bin/env bash
# Runs the witness classes on one process, two processes, or two exact builds, keeping loss
# records even when their preservation assertion fails. This is a Job's command, not a Job
# launcher. Needs a Linux build Job or Linux host with go, bun/bunx, git, tar, GNU
# coreutils/findutils, PostgreSQL 18 binaries with vector and pg_textsearch, Chromium's system
# libraries, network access to the public origin and package/browser downloads, and disk for the
# reconstructed source, caches and both builds; the caller selects source, harness and optional
# build-B commits. --source-commit selects the actual runtime source. Only the approved
# harness/fixture set is overlaid from --harness-commit. See docs/dispatch-witness-classes.md.
set -euo pipefail

dispatch_witness_usage() {
  cat <<'EOF'
Usage: dispatch-witness-classes.sh --out <dir> [--processes 1|2] [--grep <pattern>]
       [--file <spec>] [--build-b <commit>] [--source-commit <commit>]
       [--harness-commit <commit>] [--pg-bin <dir>] [--allow-dirty]
Source and harness default to the checkout's commit; build B requires two processes.
EOF
}
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-driver.sh
. "$root/scripts/e2e/lib/dispatch-driver.sh"
out= processes=1 pattern= file= build_b= source_commit= harness_commit=
pg_bin=${DISPATCH_E2E_PG_BIN:-} allow_dirty=0
while (($#)); do
  case "$1" in
    --out|--processes|--grep|--file|--build-b|--source-commit|--harness-commit|--pg-bin)
      (($# >= 2)) || dispatch_driver_refuse dispatch-witness-classes "$1 needs a value"
      case "$1" in
        --out) out=$2 ;; --processes) processes=$2 ;; --grep) pattern=$2 ;; --file) file=$2 ;;
        --build-b) build_b=$2 ;; --source-commit) source_commit=$2 ;;
        --harness-commit) harness_commit=$2 ;; --pg-bin) pg_bin=$2 ;;
      esac
      shift 2 ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --help|-h) dispatch_witness_usage; exit 0 ;;
    *) dispatch_witness_usage >&2; dispatch_driver_refuse dispatch-witness-classes "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || dispatch_driver_refuse dispatch-witness-classes '--out is required'
[[ $processes == 1 || $processes == 2 ]] || dispatch_driver_refuse dispatch-witness-classes '--processes must be 1 or 2'
[[ -z $build_b || $processes == 2 ]] || dispatch_driver_refuse dispatch-witness-classes '--build-b needs --processes 2'
if [[ -z $file ]]; then
  if [[ $processes == 1 ]]; then file=e2e/concurrent-witness.e2e.ts
  else file=e2e/concurrent-witness.multiprocess.e2e.ts; fi
fi
dispatch_driver_record scripts/e2e/dispatch-witness-classes.sh
dispatch_driver_isolate_work
source_commit=${source_commit:-$commit}
harness_commit=${harness_commit:-$commit}
failed=0
: > "$out/statuses"
dispatch_witness_check() {
  local rc=0
  dispatch_driver_log_check "$@" || rc=$?
  if ((rc != 0 && failed == 0)); then failed=$rc; fi
  return 0
}
# dispatch_witness_ensure_commit <commit>: fetches the commit from origin when the checkout lacks
# it. The fetch takes no depth, since a depth would make a developer's whole clone shallow, and
# leaves file contents out; git fetches each file from origin as a later read names it.
dispatch_witness_ensure_commit() {
  git -C "$root" cat-file -e "$1^{commit}" 2>/dev/null || git -C "$root" fetch --quiet --filter=blob:none origin "$1"
}
dispatch_witness_resolve_overlay() {
  local path
  # The proxy holds the request log that the report rows read; the harness starts it by path
  # (`script()` in harness-listeners.ts), which the closure does not follow, so the proxy is an
  # entry of its own, and the closure holds its imports to the harness commit's bytes.
  entry_patterns=(
    'packages/dispatch/e2e/concurrent-witness.*\.e2e\.ts'
    'packages/dispatch/e2e/__tests__/witness-.*\.test\.ts'
    'packages/dispatch/e2e/round-robin-proxy\.ts'
  )
  local patterns=(
    'packages/dispatch/e2e/witness/.*'
    "${entry_patterns[@]}"
    'packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-.*\.md'
  )
  local explicit=(
    packages/dispatch/e2e/api.ts
    packages/dispatch/e2e/reset.ts
    packages/dispatch/e2e/seed.ts
    packages/dispatch/e2e/unread-caret.ts
    packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts
    packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json
  )
  git -C "$root" ls-tree -r --name-only "$harness_commit" > "$work/harness-files.txt" || return
  for path in "${explicit[@]}"; do
    grep -qxF -- "$path" "$work/harness-files.txt" || {
      printf 'dispatch-witness-classes: %s\n' "--harness-commit lacks required overlay file $path" >&2
      return 2
    }
  done
  # Match the approved patterns against the harness tree, never the checkout's files.
  {
    LC_ALL=C grep -xE "$(IFS='|'; printf '%s' "${patterns[*]}")" "$work/harness-files.txt" || (($? == 1))
    printf '%s\n' "${explicit[@]}"
  } | LC_ALL=C sort -u > "$out/overlay-files.txt" || return
  mapfile -t overlay < "$out/overlay-files.txt"
}
dispatch_witness_prepare_source() {
  dispatch_witness_ensure_commit "$source_commit" && dispatch_witness_ensure_commit "$harness_commit" || return
  source_commit=$(git -C "$root" rev-parse "$source_commit^{commit}") || return
  harness_commit=$(git -C "$root" rev-parse "$harness_commit^{commit}") || return
  dispatch_witness_resolve_overlay || return
  git -C "$root" diff --binary "$source_commit" "$harness_commit" -- "${overlay[@]}" > "$out/overlay.patch" || return
  if [[ $source_commit == "$commit" && $harness_commit == "$commit" ]]; then
    src=$root
  else
    src=$work/source
    mkdir -p "$src"
    git -C "$root" archive "$source_commit" | tar -x -C "$src" || return
    git -C "$root" archive "$harness_commit" -- "${overlay[@]}" | tar -x -C "$src" || return
  fi
  printf 'source=%s\nharness=%s\nfile=%s\nprocesses=%s\ngrep=%s\nbuild_b=%s\n' \
    "$source_commit" "$harness_commit" "$file" "$processes" "$pattern" "$build_b" > "$out/shard.txt"
}
src=$work/source
dispatch_witness_check source dispatch_witness_prepare_source
# A failed source reconstruction cannot produce a correctly labelled build.
if ((failed != 0)); then exit "$failed"; fi
# The argument `packages/dispatch` is the directory under $src that dispatch_driver_playwright runs
# the witness spec in, against which the harness's relative file reads resolve.
dispatch_witness_check overlay-closure env DISPATCH_E2E_WITNESS_HARNESS_COMMIT="$harness_commit" \
  bun "$root/scripts/e2e/lib/witness-closure.ts" "$src" "$work/harness-files.txt" "$out/overlay-files.txt" "$out" \
  packages/dispatch "${entry_patterns[@]}"
if ((failed != 0)); then exit "$failed"; fi
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$source_commit"
export DISPATCH_E2E_WITNESS_HARNESS_COMMIT="$harness_commit"
dispatch_witness_check install dispatch_driver_in_dir "$src" bun install --frozen-lockfile
dispatch_witness_check build-contracts dispatch_driver_in_dir "$src/packages/dispatch" bun run build:contracts
dispatch_witness_check build-web dispatch_driver_in_dir "$src/packages/dispatch" env DISPATCH_BUILD="$source_commit" bun run build:web
dispatch_witness_check build-server dispatch_driver_in_dir "$src/packages/envoy" go build -tags testhooks -ldflags "-X main.buildCommit=$source_commit" -o "$work/envoy-dispatch" ./cmd/dispatch
export DISPATCH_E2E_SERVER_BIN="$work/envoy-dispatch"
dispatch_witness_check browsers dispatch_driver_in_dir "$src/packages/dispatch" bunx playwright install chromium
if [[ -n $build_b ]]; then
  dispatch_witness_check history dispatch_driver_fetch_history
  dispatch_witness_check build-b bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$build_b" --out "$work/build-b"
  dispatch_witness_check build-b-commit cp -- "$work/build-b/COMMIT" "$out/build-b-commit.txt"
  export DISPATCH_E2E_BINARY_B="$work/build-b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/build-b/web"
fi
export DISPATCH_E2E_PROCESSES="$processes" DISPATCH_E2E_WITNESS=1
dispatch_witness_check witness dispatch_driver_playwright "$src/packages/dispatch" "$out/witness-report.json" chromium "$file" "$pattern"
dispatch_witness_check results dispatch_driver_keep_results "$src/packages/dispatch" "$out/results"
cat "$out/statuses"
if ((failed != 0)); then
  printf 'A measured loss fails its row by design; read the attached records and witness.log.\n' >&2
fi
exit "$failed"
