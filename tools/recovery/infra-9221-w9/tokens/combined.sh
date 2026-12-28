#!/usr/bin/env bash
set -euo pipefail
mode=$1
stage=$2
source "$stage/common.sh" "$stage"

bazel_setup() {
  source .github/scripts/ci-tools.sh
  ci_tools_fetch bazel "$stage/bazel"
  chmod +x "$stage/bazel"
  bazel=("$stage/bazel" --output_user_root="$stage/bazel-root")
}

bazel_test() {
  env -u DISPATCH_TEST_HOOKS -u DISPATCH_E2E_PG_IMAGE -u DISPATCH_E2E_PG_BIN -u PLAYWRIGHT_BROWSERS_PATH \
    CI=true LANG=C.UTF-8 LC_ALL=C.UTF-8 LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$stage/base" \
    "${bazel[@]}" test --config=ci --jobs=5 --local_resources=cpu=5 --keep_going \
    --nocache_test_results --nozip_undeclared_test_outputs --test_env=LANG --test_env=LC_ALL \
    --test_output=all "$@"
}

python3 bazel/stage-change-base.py "$base" "$stage/base"
apply_candidate
bazel_setup
case "$mode" in
  capture)
    /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
    script=packages/dispatch/e2e/visual-sandbox.sh
    cp "$script" "$stage/original-visual-sandbox.sh"
    python3 - "$script" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
call = 'e2e/visual-run.sh --bazel --output'
assert source.count(call) == 1
path.write_text(source.replace(call, 'e2e/visual-run.sh --bazel --update-snapshots=all --output'))
PY
    printf '%s\n' 'W9_CAPTURE_ONLY screenshots updated in the scratch checkout'
    status=0
    bazel_test //packages/dispatch:e2e_visual 2>&1 | tee "$out/capture.log" || status=$?
    logs=$("${bazel[@]}" info --config=ci bazel-testlogs)/packages/dispatch/e2e_visual
    cp "$logs/test.xml" "$out/visual.xml"
    cp -R "$logs/test.outputs" "$out/visual"
    cp "$stage/original-visual-sandbox.sh" "$script"
    check_candidate_unchanged
    find "$out/visual" -path '*/__screenshots__/*.png' -print | sort | tee "$out/capture-files.tsv"
    test -s "$out/capture-files.tsv"
    exit "$status"
    ;;
  native)
    /work/bin/rt-npm-cache bun install --frozen-lockfile
    rc=0
    (
      cd packages/dispatch
      css=../design/src/theme.css
      cp "$css" "$stage/theme.css"
      trap 'cp "$stage/theme.css" "$css"' EXIT
      python3 - "$css" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
old = '--color-rail-needs-you: var(--color-attention);'
new = '--color-rail-needs-you: var(--color-amber-400);'
text = path.read_text()
assert text.count(old) == 1
path.write_text(text.replace(old, new))
PY
      status=0
      bun run test:web web/src/theme/theme-colours.test.ts > "$out/colour-alias-fault.log" 2>&1 || status=$?
      printf 'COLOUR_ALIAS_CONTROL_EXIT %s\n' "$status"
      test "$status" -ne 0
      grep -F -m 1 -- '--color-rail-needs-you: CSS resolves to amber-400/amber-400, THEME_COLORS has amber-500/amber-500' "$out/colour-alias-fault.log"
    ) || rc=1
    (cd packages/dispatch && bun run test:web web/src/theme) 2>&1 | tee "$out/theme-tests.log" || rc=1
    (cd packages/dispatch && bun run lint) 2>&1 | tee "$out/lint.log" || rc=1
    bazel_test //:gazelle_test //scripts:check_biome_design //packages/design:typecheck \
      //packages/design:bun_test //packages/dispatch:typecheck_app //packages/dispatch:typecheck_e2e \
      //packages/dispatch:route_budget_test 2>&1 | tee "$out/native.log" || rc=1
    check_candidate_unchanged
    exit "$rc"
    ;;
  larger)
    /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
    shards=(2017 2061 2062 2076 2077 2078 2079 2080 2081 2082 2083 2084 2085)
    targets=()
    for shard in "${shards[@]}"; do
      targets+=("//packages/dispatch:e2e_full_shard_$shard")
    done
    printf '%s\n' "${targets[@]}" //docs/site:build | tee "$out/larger-targets"
    browser_status=0
    bazel_test "${targets[@]}" 2>&1 | tee "$out/larger-browser.log" || browser_status=$?
    printf '%s\n' "$browser_status" > "$out/larger-browser.exit"
    logs=$("${bazel[@]}" info --config=ci bazel-testlogs)/packages/dispatch
    for shard in "${shards[@]}"; do
      if [[ -f "$logs/e2e_full_shard_$shard/test.xml" ]]; then
        cp "$logs/e2e_full_shard_$shard/test.xml" "$out/shard-$shard.xml"
      fi
    done
    docs_status=0
    env CI=true LANG=C.UTF-8 LC_ALL=C.UTF-8 "${bazel[@]}" build --config=ci \
      --jobs=5 --local_resources=cpu=5 //docs/site:build 2>&1 | tee "$out/larger-docs.log" || docs_status=$?
    printf '%s\n' "$docs_status" > "$out/larger-docs.exit"
    check_candidate_unchanged
    if ((browser_status || docs_status)); then exit 1; fi
    for shard in "${shards[@]}"; do test -s "$out/shard-$shard.xml"; done
    ;;
  *) exit 64 ;;
esac
