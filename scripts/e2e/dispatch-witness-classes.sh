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
dispatch_witness_refuse() { printf 'dispatch-witness-classes: %s\n' "$*" >&2; exit 2; }
out= processes=1 pattern= file= build_b= source_commit= harness_commit=
pg_bin=${DISPATCH_E2E_PG_BIN:-} allow_dirty=0
while (($#)); do
  case "$1" in
    --out|--processes|--grep|--file|--build-b|--source-commit|--harness-commit|--pg-bin)
      (($# >= 2)) || dispatch_witness_refuse "$1 needs a value"
      case "$1" in
        --out) out=$2 ;; --processes) processes=$2 ;; --grep) pattern=$2 ;; --file) file=$2 ;;
        --build-b) build_b=$2 ;; --source-commit) source_commit=$2 ;;
        --harness-commit) harness_commit=$2 ;; --pg-bin) pg_bin=$2 ;;
      esac
      shift 2 ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --help|-h) dispatch_witness_usage; exit 0 ;;
    *) dispatch_witness_usage >&2; dispatch_witness_refuse "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || dispatch_witness_refuse '--out is required'
[[ $processes == 1 || $processes == 2 ]] || dispatch_witness_refuse '--processes must be 1 or 2'
[[ -z $build_b || $processes == 2 ]] || dispatch_witness_refuse '--build-b needs --processes 2'
if [[ -z $file ]]; then
  if [[ $processes == 1 ]]; then file=e2e/concurrent-witness.e2e.ts
  else file=e2e/concurrent-witness.multiprocess.e2e.ts; fi
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-driver.sh
. "$root/scripts/e2e/lib/dispatch-driver.sh"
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
dispatch_witness_ensure_commit() {
  git -C "$root" cat-file -e "$1^{commit}" 2>/dev/null || git -C "$root" fetch --quiet --filter=blob:none --depth=1 origin "$1"
}
dispatch_witness_resolve_overlay() {
  local path pattern
  local globs=(
    'packages/dispatch/e2e/witness/*'
    'packages/dispatch/e2e/concurrent-witness*.e2e.ts'
    'packages/dispatch/e2e/__tests__/witness-*.test.ts'
    'packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-*.md'
  )
  local explicit=(
    packages/dispatch/e2e/api.ts
    packages/dispatch/e2e/seed.ts
    packages/dispatch/e2e/unread-caret.ts
    packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts
    packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json
  )
  git -C "$root" ls-tree -r --name-only "$harness_commit" > "$work/harness-files.txt" || return
  for path in "${explicit[@]}"; do
    grep -qxF -- "$path" "$work/harness-files.txt" || {
      (dispatch_witness_refuse "--harness-commit lacks required overlay file $path")
      return 2
    }
  done
  # Resolve the approved globs from the harness tree, never from the checkout's files.
  {
    while IFS= read -r path; do
      for pattern in "${globs[@]}"; do
        if [[ $path == $pattern ]]; then printf '%s\n' "$path"; break; fi
      done
    done < "$work/harness-files.txt"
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
dispatch_witness_overlay_closure() {
  bun run - "$root" "$src" "$harness_commit" "$out" <<'TS'
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

const [root, src, harness, out] = process.argv.slice(2);
const git = (...args: string[]) =>
  Bun.spawnSync(["git", "-C", root, ...args], { stdout: "pipe", stderr: "pipe" });
const tree = git("ls-tree", "-r", "--name-only", harness);
if (tree.exitCode !== 0) throw new Error(tree.stderr.toString());
const harnessFiles = new Set(tree.stdout.toString().trim().split("\n"));
const isFile = (path: string) => existsSync(path) && statSync(path).isFile();
const candidates = (path: string) =>
  [path, `${path}.ts`, `${path}.tsx`, `${path}.js`, `${path}.mjs`, `${path}/index.ts`];
const pending = [
  "packages/dispatch/e2e/concurrent-witness.e2e.ts",
  "packages/dispatch/e2e/concurrent-witness.multiprocess.e2e.ts",
  ...readdirSync(join(src, "packages/dispatch/e2e/__tests__"))
    .filter((name) => /^witness-.*\.test\.ts$/.test(name))
    .map((name) => `packages/dispatch/e2e/__tests__/${name}`),
  ...readFileSync(join(out, "overlay-files.txt"), "utf8").trim().split("\n")
    .filter((path) => path.includes("/testdata/")),
];
const closure = new Set<string>();
const failures: string[] = [];
const transpilers = {
  ts: new Bun.Transpiler({ loader: "ts" }),
  tsx: new Bun.Transpiler({ loader: "tsx" }),
};
function follow(file: string, specifier: string) {
  const paths = candidates(relative(src, resolve(src, dirname(file), specifier)));
  const path = paths.find((candidate) => isFile(join(src, candidate))) ??
    paths.find((candidate) => harnessFiles.has(candidate));
  if (path === undefined) {
    failures.push(`${file}: cannot resolve relative import ${specifier}`);
  } else {
    pending.push(path);
  }
}
while (pending.length > 0) {
  const file = pending.pop()!;
  if (closure.has(file)) continue;
  closure.add(file);
  const expected = git("show", `${harness}:${file}`);
  const present = isFile(join(src, file));
  const actual = present ? readFileSync(join(src, file)) : undefined;
  if (expected.exitCode !== 0) {
    failures.push(`${file}: the harness commit lacks this file`);
  } else if (actual === undefined || !actual.equals(expected.stdout)) {
    failures.push(`${file}: differs from the harness commit and is not in the overlay list`);
  }
  // A missing source file can still expose further missing harness dependencies.
  const bytes = actual ?? (expected.exitCode === 0 ? expected.stdout : undefined);
  if (bytes === undefined || !/\.(?:tsx?|m?js)$/.test(file)) continue;
  const code = bytes.toString();
  const scanner = file.endsWith(".tsx") ? transpilers.tsx : transpilers.ts;
  for (const { path } of scanner.scanImports(code)) {
    if (path.startsWith(".")) follow(file, path);
  }
  // The fixture loader reads testdata through literal URLs relative to its module.
  // These are data dependencies, not package imports or URL requests to a server.
  for (const match of code.matchAll(/new\s+URL\(\s*(["'])([^"']+)\1\s*,\s*import\.meta\.url\s*\)/g)) {
    const specifier = match[2];
    if (!specifier.startsWith(".")) continue;
    const path = relative(src, resolve(src, dirname(file), specifier));
    if (path.includes("/testdata/") && (isFile(join(src, path)) || harnessFiles.has(path))) {
      pending.push(path);
    }
  }
  for (const match of code.matchAll(/readFileSync\(\s*(["'])(\.[^"']+)\1/g)) {
    if (match[2].includes("/testdata/")) follow(file, match[2]);
  }
}
writeFileSync(join(out, "harness-closure.txt"), `${[...closure].sort().join("\n")}\n`);
console.log(`overlay-closure: ${closure.size} files`);
if (failures.length > 0) {
  for (const failure of failures.sort()) console.error(failure);
  process.exit(1);
}
console.log("overlay-closure: every file of the witness specs' import closure is the harness commit's");
TS
}
src=$work/source
dispatch_witness_check source dispatch_witness_prepare_source
# A failed source reconstruction cannot produce a correctly labelled build.
if ((failed != 0)); then exit "$failed"; fi
dispatch_witness_check overlay-closure dispatch_witness_overlay_closure
if ((failed != 0)); then exit "$failed"; fi
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$source_commit"
export DISPATCH_E2E_WITNESS_HARNESS_COMMIT="$harness_commit"
dispatch_witness_check install dispatch_driver_in_dir "$src" bun install --frozen-lockfile
dispatch_witness_check build-contracts dispatch_driver_in_dir "$src/packages/dispatch" bun run build:contracts
dispatch_witness_check build-web dispatch_driver_in_dir "$src/packages/dispatch" env DISPATCH_BUILD="$source_commit" bun run build:web
dispatch_witness_check build-server dispatch_driver_in_dir "$src/packages/envoy" go build -ldflags "-X main.buildCommit=$source_commit" -o "$work/envoy-dispatch" ./cmd/dispatch
export DISPATCH_E2E_SERVER_BIN="$work/envoy-dispatch"
dispatch_witness_check browsers dispatch_driver_in_dir "$src/packages/dispatch" bunx playwright install chromium
if [[ -n $build_b ]]; then
  dispatch_witness_check history dispatch_driver_fetch_history
  dispatch_witness_check build-b bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$build_b" --out "$work/build-b"
  dispatch_witness_check build-b-commit cp -- "$work/build-b/COMMIT" "$out/build-b-commit.txt"
  export DISPATCH_E2E_BINARY_B="$work/build-b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/build-b/web"
fi
extra=()
if [[ -n $pattern ]]; then extra+=(--grep "$pattern"); fi
export DISPATCH_E2E_PROCESSES="$processes" DISPATCH_E2E_WITNESS=1
dispatch_witness_check witness dispatch_driver_in_dir "$src/packages/dispatch" env PLAYWRIGHT_JSON_OUTPUT_NAME="$out/witness-report.json" \
  bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 \
  --max-failures=0 --reporter=list,json "$file" "${extra[@]}"
dispatch_witness_keep_results() {
  mkdir -p "$out/results"
  (cd -- "$src/packages/dispatch" && find e2e/test-results \
    \( -name '*.json' -o -name error-context.md -o -name trace.zip \) \
    -exec cp --parents -- {} "$out/results/" \;)
}
dispatch_witness_check results dispatch_witness_keep_results
cat "$out/statuses"
if ((failed != 0)); then
  printf 'A measured loss fails its row by design; read the attached records and witness.log.\n' >&2
fi
exit "$failed"
