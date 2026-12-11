#!/usr/bin/env bash
# Runs the witness classes on one process, two processes, or two exact builds, keeping loss
# records even when their preservation assertion fails. This is a Job's command, not a Job
# launcher. Needs a Linux build Job (or Linux host), go, bun/bunx, git, tar, GNU coreutils/findutils,
# PostgreSQL 18 binaries with vector and pg_textsearch, Chromium's system libraries, network
# access to the public origin and package/browser downloads, and disk for two builds.
# --source-commit selects the actual runtime source. Only the fixed harness/fixture allow-list
# below is overlaid from --harness-commit. See docs/dispatch-witness-classes.md.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: dispatch-witness-classes.sh --out <dir> [--processes 1|2] [--grep <pattern>]
       [--file <spec>] [--build-b <commit>] [--source-commit <commit>]
       [--harness-commit <commit>] [--pg-bin <dir>] [--allow-dirty]
Source and harness default to the checkout's commit; build B requires two processes.
EOF
}
refuse() { printf 'dispatch-witness-classes: %s\n' "$*" >&2; exit 2; }
out= processes=1 pattern= file= build_b= source_commit= harness_commit=
pg_bin=${DISPATCH_E2E_PG_BIN:-} allow_dirty=0
while (($#)); do
  case "$1" in
    --out|--processes|--grep|--file|--build-b|--source-commit|--harness-commit|--pg-bin)
      (($# >= 2)) || refuse "$1 needs a value"
      case "$1" in
        --out) out=$2 ;; --processes) processes=$2 ;; --grep) pattern=$2 ;; --file) file=$2 ;;
        --build-b) build_b=$2 ;; --source-commit) source_commit=$2 ;;
        --harness-commit) harness_commit=$2 ;; --pg-bin) pg_bin=$2 ;;
      esac
      shift 2 ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) usage >&2; refuse "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || refuse '--out is required'
[[ $processes == 1 || $processes == 2 ]] || refuse '--processes must be 1 or 2'
[[ -z $build_b || $processes == 2 ]] || refuse '--build-b needs --processes 2'
if [[ -z $file ]]; then
  if [[ $processes == 1 ]]; then file=e2e/concurrent-witness.e2e.ts
  else file=e2e/concurrent-witness.multiprocess.e2e.ts; fi
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
path=scripts/e2e/dispatch-witness-classes.sh
commit=$(git -C "$root" rev-parse HEAD)
dirty=$(git -C "$root" status --porcelain --untracked-files=all)
file_hash=$(git -C "$root" hash-object "$root/$path")
blob_hash=$(git -C "$root" rev-parse --verify "HEAD:$path" 2>/dev/null || printf missing)
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
[[ ! -e $out/statuses ]] || refuse "$out already holds statuses; use a new output directory"
printf 'repository=cybermonklabs/legion\npath=%s\ncommit=%s\nblob_hash=%s\nfile_hash=%s\nallow_dirty=%s\n' \
  "$path" "$commit" "$blob_hash" "$file_hash" "$allow_dirty" > "$out/driver.txt"
printf '%s\n' "$dirty" > "$out/checkout-status.log"
if [[ -n $dirty || $blob_hash != "$file_hash" ]]; then
  printf 'modified_checkout=1\n' >> "$out/driver.txt"
  ((allow_dirty)) || refuse 'checkout or driver differs from HEAD; use --allow-dirty for a recorded pre-push run'
else
  printf 'modified_checkout=0\n' >> "$out/driver.txt"
fi
work=$out/work
mkdir -p "$work"/{home,tmp,cache,config,state,data,go-build,go-mod,bun-cache,ms-playwright}
export HOME="$work/home" TMPDIR="$work/tmp" XDG_CACHE_HOME="$work/cache"
export XDG_CONFIG_HOME="$work/config" XDG_STATE_HOME="$work/state" XDG_DATA_HOME="$work/data"
export GOCACHE="$work/go-build" GOMODCACHE="$work/go-mod" BUN_INSTALL_CACHE_DIR="$work/bun-cache"
export PLAYWRIGHT_BROWSERS_PATH="$work/ms-playwright"
export GOMAXPROCS=${GOMAXPROCS:-6} GOGC=${GOGC:-60} GOFLAGS=${GOFLAGS:--p=6}
unset DATABASE_URL DISPATCH_TEST_DATABASE_URL PLAYWRIGHT_BASE_URL DISPATCH_E2E_REUSE_SERVERS
unset DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_SERVER_BIN DISPATCH_E2E_PROCESSES
if [[ -z $pg_bin ]]; then pg_bin=$(pg_config --bindir); fi
export DISPATCH_E2E_PG_BIN="$pg_bin"
source_commit=${source_commit:-$commit}
harness_commit=${harness_commit:-$commit}
# One allow-list for source reconstruction and its evidence; no runtime source is selected.
mapfile -t overlay <<'EOF'
packages/dispatch/e2e/__tests__/witness-cases.test.ts
packages/dispatch/e2e/__tests__/witness-gate.test.ts
packages/dispatch/e2e/__tests__/witness-judge.test.ts
packages/dispatch/e2e/__tests__/witness-record.test.ts
packages/dispatch/e2e/__tests__/witness-step-edits.test.ts
packages/dispatch/e2e/__tests__/witness-updates.test.ts
packages/dispatch/e2e/api.ts
packages/dispatch/e2e/concurrent-witness.e2e.ts
packages/dispatch/e2e/concurrent-witness.multiprocess.e2e.ts
packages/dispatch/e2e/seed.ts
packages/dispatch/e2e/unread-caret.ts
packages/dispatch/e2e/witness/cases.ts
packages/dispatch/e2e/witness/doc-wire.ts
packages/dispatch/e2e/witness/gestures.ts
packages/dispatch/e2e/witness/judge.ts
packages/dispatch/e2e/witness/known-losses.ts
packages/dispatch/e2e/witness/markdown-tree.ts
packages/dispatch/e2e/witness/record.ts
packages/dispatch/e2e/witness/report.ts
packages/dispatch/e2e/witness/room-probe.ts
packages/dispatch/e2e/witness/rows.ts
packages/dispatch/e2e/witness/run-plan.ts
packages/dispatch/e2e/witness/run.ts
packages/dispatch/e2e/witness/shadow.ts
packages/dispatch/e2e/witness/stack-controls.ts
packages/dispatch/e2e/witness/step-edits.ts
packages/dispatch/e2e/witness/store-gate.ts
packages/dispatch/e2e/witness/surfaces.ts
packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-K-bullet.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-K-nested.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-K-ordered.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-bullet-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-bullet-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-callout-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-callout-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-code-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-code-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-heading-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-heading-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-none-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-none-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-ordered-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-ordered-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-quote-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-quote-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-rule-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-rule-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-table-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-checked-table-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-bullet-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-bullet-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-callout-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-callout-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-code-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-code-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-heading-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-heading-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-none-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-none-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-ordered-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-ordered-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-quote-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-quote-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-rule-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-rule-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-table-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-plain-table-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-bullet-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-bullet-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-callout-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-callout-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-code-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-code-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-heading-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-heading-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-none-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-none-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-ordered-list-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-ordered-list-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-quote-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-quote-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-rule-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-rule-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-table-only.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-L-unchecked-table-siblings.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-T-header-delete-type.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-control-observer.md
packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-control-store-gate.md
packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json
EOF
printf '%s\n' "${overlay[@]}" > "$out/overlay-files.txt"
failed=0
: > "$out/statuses"
run_check() {
  local name=$1 rc=0; shift
  "$@" > "$out/$name.log" 2>&1 || rc=$?
  printf '%s=%s\n' "$name" "$rc" | tee -a "$out/statuses"
  if ((rc != 0 && failed == 0)); then failed=$rc; fi
  return 0
}
in_dir() { local dir=$1; shift; (cd -- "$dir" && "$@"); }
ensure_commit() {
  git -C "$root" cat-file -e "$1^{commit}" 2>/dev/null || git -C "$root" fetch --quiet --filter=blob:none --depth=1 origin "$1"
}
prepare_source() {
  ensure_commit "$source_commit" && ensure_commit "$harness_commit" || return
  source_commit=$(git -C "$root" rev-parse "$source_commit^{commit}") || return
  harness_commit=$(git -C "$root" rev-parse "$harness_commit^{commit}") || return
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
fetch_history() {
  local shallow=()
  if [[ $(git -C "$root" rev-parse --is-shallow-repository) == true ]]; then shallow+=(--unshallow); fi
  git -C "$root" fetch --quiet --filter=blob:none "${shallow[@]}" origin \
    '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
}
src=$work/source
run_check source prepare_source
# A failed source reconstruction cannot produce a correctly labelled build.
if ((failed != 0)); then exit "$failed"; fi
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$source_commit"
export DISPATCH_E2E_WITNESS_HARNESS_COMMIT="$harness_commit"
run_check install in_dir "$src" bun install --frozen-lockfile
run_check build-contracts in_dir "$src/packages/dispatch" bun run build:contracts
run_check build-web in_dir "$src/packages/dispatch" env DISPATCH_BUILD="$source_commit" bun run build:web
run_check build-server in_dir "$src/packages/envoy" go build -ldflags "-X main.buildCommit=$source_commit" -o "$work/envoy-dispatch" ./cmd/dispatch
export DISPATCH_E2E_SERVER_BIN="$work/envoy-dispatch"
run_check browsers in_dir "$src/packages/dispatch" bunx playwright install chromium
if [[ -n $build_b ]]; then
  run_check history fetch_history
  run_check build-b bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$build_b" --out "$work/build-b"
  run_check build-b-commit cp -- "$work/build-b/COMMIT" "$out/build-b-commit.txt"
  export DISPATCH_E2E_BINARY_B="$work/build-b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/build-b/web"
fi
extra=()
if [[ -n $pattern ]]; then extra+=(--grep "$pattern"); fi
export DISPATCH_E2E_PROCESSES="$processes" DISPATCH_E2E_WITNESS=1
run_check witness in_dir "$src/packages/dispatch" env PLAYWRIGHT_JSON_OUTPUT_NAME="$out/witness-report.json" \
  bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 \
  --max-failures=0 --reporter=list,json "$file" "${extra[@]}"
keep_results() {
  mkdir -p "$out/results"
  (cd -- "$src/packages/dispatch" && find e2e/test-results \
    \( -name '*.json' -o -name error-context.md -o -name trace.zip \) \
    -exec cp --parents -- {} "$out/results/" \;)
}
run_check results keep_results
cat "$out/statuses"
if ((failed != 0)); then
  printf 'A measured loss fails its row by design; read the attached records and witness.log.\n' >&2
fi
exit "$failed"
