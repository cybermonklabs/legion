#!/usr/bin/env bash
# Scratch (INFRA-8856 c-declared): remove one declared input of the targets at a time, run them, and
# keep what each run said; each removal is undone before the next.
#   scratch/removals.sh host|container
set -uo pipefail
surface=$1
out=$RUNNER_TEMP/removals
mkdir -p "$out"
build=packages/dispatch/BUILD.bazel
cp "$build" "$out/BUILD.saved"
summary=$out/summary.txt
: > "$summary"
if [ "$surface" = host ]; then
  targets=(//packages/dispatch:e2e_embedder //packages/dispatch:e2e_ask_card)
else
  targets=(//packages/dispatch:e2e_chromium_alone //packages/dispatch:e2e_chromium_bus //packages/dispatch:e2e_firefox_alone //packages/dispatch:e2e_webkit_alone)
fi
logs=$(bazel info --config=ci bazel-testlogs)/packages/dispatch

# removal <name> <sed program>: edit the BUILD file, run each target, keep its log, undo.
removal() {
  local name=$1 program=$2 target status
  sed -i "$program" "$build"
  if cmp -s "$build" "$out/BUILD.saved"; then
    echo "FAIL $name: the edit changed nothing" | tee -a "$summary"
    return
  fi
  diff -u "$out/BUILD.saved" "$build" > "$out/$name.diff"
  for target in "${targets[@]}"; do
    local short=${target#*:}
    bazel test --config=ci --nocache_test_results --nozip_undeclared_test_outputs --test_env=LC_ALL --test_env=LANG \
      --test_timeout=900 "$target" > "$out/$name-$short.bazel.log" 2>&1
    status=$?
    cp "$logs/$short/test.log" "$out/$name-$short.test.log" 2>/dev/null || true
    if [ "$status" -eq 0 ]; then
      echo "FAIL $name $short: passed with the input removed" | tee -a "$summary"
    else
      echo "ok $name $short: bazel exited $status" | tee -a "$summary"
    fi
    grep -m 6 -E 'ENOENT|No such file|not found|does not exist|Executable doesn|missing|cannot find|is not set|command not found|error:' \
      "$out/$name-$short.test.log" "$out/$name-$short.bazel.log" 2>/dev/null | cut -c1-400 | sed 's/^/    /' | tee -a "$summary"
  done
  cp "$out/BUILD.saved" "$build"
}

if [ "$surface" = host ]; then
  removal playwright_chromium '/^_HOST_BROWSER_TOOLS = \[/,/^\]/{/"playwright_chromium",/d;}'
  removal postgresql_server '/^_HOST_BROWSER_TOOLS = \[/,/^\]/{/"postgresql_server",/d;}'
else
  removal PLAYWRIGHT_BROWSERS_PATH '/^_ALONE_ENV_INHERIT = /,/^\]/{/"PLAYWRIGHT_BROWSERS_PATH",/d;}'
  removal postgresql_server '/^_ALONE_TOOLS = \[/,/^\]/{/"postgresql_server",/d;}'
fi
removal migrations '/"\/\/packages\/envoy\/internal\/dispatch\/store:files_migrations_any",/d'
cat "$summary"
! grep -q '^FAIL' "$summary"
