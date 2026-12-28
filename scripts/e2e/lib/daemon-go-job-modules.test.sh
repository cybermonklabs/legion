#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-module-fakes.sh
. "$lib/daemon-go-job-module-fakes.sh"
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
module_job_setup daemon-go-job-modules

declare -A modules_keys=() nats_keys=()
module_steps=(--step packages/envoy:./internal/jobfixture:TestPass --step packages/daemon:./internal/jobfixture:TestPass)

module_case() {
  local label=$1 ref=$2 selected=$3 nats=$4 archive object zips=none got_nats='no nats-server' selected_bytes=none toolchain=none
  shift 4
  module_job_run "$label" "$ref" "$@"
  expect "$label: the client reports a pass" "$status" 0
  [ "$status" = 0 ] || cat "$scratch/$label.log" >&2
  if [[ " $* " != *' script:'* ]]; then
    expect "$label: each step names its package under its own directory" \
      "$(jq -c '[.steps[] | [.dir, .packages]]' "$scratch/$label/config.json" 2>/dev/null || echo unreadable)" \
      '[["packages/envoy",["./internal/jobfixture"]],["packages/daemon",["./internal/jobfixture"]]]'
  fi
  archive=$(compgen -G "$FAKE_GCS/example-west/out/builds/p/gomodcache/*.tar" || true)
  if [ -f "$archive" ]; then
    zips=$(tar -tf "$archive" | grep -E '^download/example.test/selected/@v/.*[.]zip$' | tr '\n' ' ' || true)
    selected_bytes=$(tar -xOf "$archive" "download/example.test/selected/@v/$selected.zip" 2>/dev/null |
      python3 -c 'import io, sys, zipfile
with zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read())) as archive:
    print(archive.read(sys.argv[1]).decode(), end="")' "example.test/selected@$selected/selected.go" 2>/dev/null || echo unreadable)
    toolchain=$(tar -tf "$archive" | grep -Fx "download/golang.org/toolchain/@v/v0.0.1-go$MODULE_JOB_GO_VERSION.linux-amd64.zip" || true)
  fi
  expect "$label: the staged Go modules hold the selected tree's requirement and no other" \
    "$zips" "download/example.test/selected/@v/$selected.zip "
  expect "$label: the selected dependency zip holds that revision's source" "$selected_bytes" \
    $'package selected\n\nconst Name = "'"$selected"$'"'
  expect "$label: real module staging includes the host-aligned toolchain archive" "$toolchain" \
    "download/golang.org/toolchain/@v/v0.0.1-go$MODULE_JOB_GO_VERSION.linux-amd64.zip"
  object=$(compgen -G "$FAKE_GCS/example-west/out/builds/p/nats-server/*/nats-server" || true)
  if [ -x "$object" ]; then
    got_nats=$("$object" --version 2>&1 || true)
  fi
  expect "$label: the nats-server is built from the selected tree's requirement" "$got_nats" "nats-server: $nats"
  modules_keys[$label]=no-archive-$label
  [ ! -f "$archive" ] || modules_keys[$label]=$(basename "$archive")
  nats_keys[$label]=no-nats-server-$label
  [ ! -x "$object" ] || nats_keys[$label]=$(basename "$(dirname "$object")")
}

apart() { expect "$1" "$([ "$2" != "$3" ] && echo apart || echo same)" apart; }

client_checks() {
  module_job_history
  daemon_go_settings "$scratch/settings.json"
  module_job_force_module_cache_miss
  module_job_git diff --no-color --no-renames "$old_sha" "$root_sha" >"$scratch/fold.patch"

  module_job_git checkout -q --detach "$old_sha"
  module_case old-at-head HEAD v1.0.0 v2.15.4 "${module_steps[@]}"
  module_case root-from-old-checkout "$root_sha" v1.2.0 v2.16.0 "${module_steps[@]}"
  module_case fold-patch "$old_sha" v1.2.0 v2.16.0 --patch "$scratch/fold.patch" "${module_steps[@]}"

  module_job_git checkout -q --detach "$root_sha"
  module_case root-at-head HEAD v1.2.0 v2.16.0 "${module_steps[@]}"
  module_case old-from-root-checkout "$old_sha" v1.0.0 v2.15.4 "${module_steps[@]}"
  module_case root-script-only HEAD v1.2.0 v2.16.0 --step script:scripts/e2e/probe.sh
  mkdir "$scratch/tmp/foreign"
  printf 'module example.test/foreign\n\ngo 1.21.0\n' >"$scratch/tmp/foreign/go.mod"
  printf 'go 1.21.0\n\nuse ./foreign\n' >"$scratch/tmp/go.work"
  module_case root-below-a-foreign-workspace HEAD v1.2.0 v2.16.0 "${module_steps[@]}"
  rm -f "$scratch/tmp/go.work" "$scratch/tmp/foreign/go.mod"
  rmdir "$scratch/tmp/foreign"

  expect 'the old layout through a ref and through the checkout: one Go module archive' \
    "${modules_keys[old-from-root-checkout]}" "${modules_keys[old-at-head]}"
  expect 'the old layout through a ref and through the checkout: one nats-server' \
    "${nats_keys[old-from-root-checkout]}" "${nats_keys[old-at-head]}"
  expect 'the root layout through the checkout and through a ref: one Go module archive' \
    "${modules_keys[root-from-old-checkout]}" "${modules_keys[root-at-head]}"
  expect 'the root layout through the checkout and through a ref: one nats-server' \
    "${nats_keys[root-from-old-checkout]}" "${nats_keys[root-at-head]}"
  expect 'the root layout through a patch and through the checkout: one Go module archive' \
    "${modules_keys[fold-patch]}" "${modules_keys[root-at-head]}"
  expect 'the root layout through a patch and through the checkout: one nats-server' \
    "${nats_keys[fold-patch]}" "${nats_keys[root-at-head]}"
  expect 'a root-owned script step beside the Go steps: one nats-server' \
    "${nats_keys[root-script-only]}" "${nats_keys[root-at-head]}"
  apart 'the two selected module requirements: different Go module archives' "${modules_keys[old-at-head]}" "${modules_keys[root-at-head]}"
  apart 'the two selected NATS requirements: different nats-server keys' "${nats_keys[old-at-head]}" "${nats_keys[root-at-head]}"

  printf 'module example.test/foreign\n\ngo 1.21.0\n' >"$scratch/go.mod"
  cp "$scratch/go.sum.fixture" "$scratch/go.sum"
  refused 'existing packages without an owning go.mod, under a checkout whose parent holds one' packages/envoy \
    --ref "$bare_sha" --step packages/envoy:./internal/jobfixture:TestPass
  rm -f "$scratch/go.mod" "$scratch/go.sum"
  refused 'a directory the root go.mod would own that the tree does not hold' packages/missing \
    --ref "$root_sha" --step packages/missing:.:TestPass
  module_job_git checkout -q --detach "$root_sha"
  ln -s envoy "$repo/packages/link"
  link_sha=$(module_job_commit 'a linked package directory')
  module_job_git checkout -q --detach "$root_sha"
  refused 'a step directory that is a symbolic link' 'passes through packages/link, a symbolic link' \
    --ref "$link_sha" --step packages/link:./internal/jobfixture:TestPass
  refused 'a step directory below a symbolic link' 'passes through packages/link, a symbolic link' \
    --ref "$link_sha" --step packages/link/internal/jobfixture:.:TestPass
  refused 'a step directory below a file' 'passes through packages/envoy/internal/jobfixture/fixture.go, a file' \
    --ref "$root_sha" --step packages/envoy/internal/jobfixture/fixture.go/x:.:TestPass
}

runner_checks() {
  local layout verdict envoy daemon
  module_job_runner_tools
  daemon_go_psql
  verdict=$'1\tTestAllowed\tSKIP\t./internal/jobfixture\n1\tTestOptIn\tSKIP\t./internal/jobfixture\n1\tTestPass\tPASS\t./internal/jobfixture\n1\tTestUnexpected\tSKIP\t./internal/jobfixture\n2\tTestPass\tPASS\t./internal/jobfixture'
  for layout in old root; do
    envoy=github.com/cybermonklabs/legion/packages/envoy daemon=github.com/cybermonklabs/legion/packages/daemon
    [ "$layout" != old ] || envoy=github.com/sjawhar/envoy daemon=github.com/sjawhar/legion/daemon
    jq -n --arg envoy "$envoy/internal/jobfixture" --arg daemon "$daemon/internal/jobfixture" '{
      steps: [
        {dir: "packages/envoy", packages: ["./internal/jobfixture"], tests: ["TestPass", "TestAllowed", "TestOptIn", "TestUnexpected"],
          product: "envoy", package_metadata: {"./internal/jobfixture": {dir: "packages/envoy/internal/jobfixture", import_path: $envoy}}},
        {dir: "packages/daemon", packages: ["./internal/jobfixture"], tests: ["TestPass"],
          product: "daemon", package_metadata: {"./internal/jobfixture": {dir: "packages/daemon/internal/jobfixture", import_path: $daemon}}}
      ],
      postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
      nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null, env: {}
    }' >"$scratch/runner-$layout.json"
    module_job_runner_tree "$scratch/tree-$layout" "$layout"
    runner "$layout" "$scratch/runner-$layout.json" "$scratch/tree-$layout"
    expect "the $layout layout: the runner finishes" "$runner_status" 0
    [ "$runner_status" = 0 ] || cat "$scratch/$layout.log" >&2
    expect "the $layout layout: each result names its package under its step's directory" \
      "$(if [ -f "$scratch/$layout-dest/verdict.tsv" ]; then cut -f 1-4 "$scratch/$layout-dest/verdict.tsv" | LC_ALL=C sort; else echo missing; fi)" \
      "$verdict"
    expect "the $layout layout: the Envoy skip check distinguishes allowances, opt-in targets and unexpected skips" \
      "$(jq -c '.database_skip_checks[0] | {status, tests: ([.tests[] | [.test, .disposition, .target]] | sort)}' "$scratch/$layout-dest/run.json" 2>/dev/null || echo unreadable)" \
      '{"status":0,"tests":[["TestAllowed","allowed",null],["TestOptIn","opt-in-skip","//packages/envoy/internal/jobfixture:fixture_opt_in_test"],["TestUnexpected","rejected",null]]}'
  done
  policy_checks
  workspace_checks
  helper_checks
}

nats_checks() {
  local name layout version replacement want tree
  while IFS='|' read -r name layout version replacement want; do
    tree=$scratch/nats-$name
    mkdir -p "$tree"
    module_job_metadata "$tree" "$layout" '' "$version" "$replacement"
    module_job_nats_build "nats-$name" "$tree" </dev/null
    expect "nats-server of $name: the build succeeds" "$nats_status" 0
    [ "$nats_status" = 0 ] || cat "$scratch/nats-$name.log" >&2
    expect "nats-server of $name: the binary honors the minimum version and replacement" "$nats_version" "$want"
  done <<'TABLE'
old-older|old|v2.14.0||nats-server: v2.15.4
old-replaced|old|v2.14.0|example.test/nats-fork/v2 v2.13.0|nats-server: fork-v2.13.0
root-older|root|v2.14.0||nats-server: v2.15.4
root-newer|root|v2.16.0||nats-server: v2.16.0
root-replaced|root|v2.14.0|example.test/nats-fork/v2 v2.13.0|nats-server: fork-v2.13.0
root-absent|root|||nats-server: v2.15.4
TABLE

  mkdir -p "$scratch/nats-none/packages/envoy"
  printf 'package envoy\n' >"$scratch/nats-none/packages/envoy/envoy.go"
  printf 'module example.test/foreign\n\ngo 1.21.0\n\nrequire github.com/nats-io/nats-server/v2 v2.16.0\n' >"$scratch/go.mod"
  cp "$scratch/go.sum.fixture" "$scratch/go.sum"
  module_job_nats_build nats-none "$scratch/nats-none"
  rm -f "$scratch/go.mod" "$scratch/go.sum"
  expect 'NATS metadata outside the tested tree: the build fails' \
    "$([ "$nats_status" -ne 0 ] && echo failed || echo built)" failed
  expect 'NATS metadata outside the tested tree: no binary' "$nats_version" none
}

policy_checks() {
  local layout mode name tree package expected_status expected_count
  local -a layouts=(old root nested-envoy) modes=(named whole unexpected named-unexpected)
  [ "$#" -lt 1 ] || layouts=("$1")
  [ "$#" -lt 2 ] || modes=("$2")
  module_job_history
  daemon_go_settings "$scratch/settings.json"
  module_job_runner_tools
  daemon_go_psql
  for layout in "${layouts[@]}"; do
    tree=$scratch/policy-$layout
    module_job_runner_tree "$tree" "$layout"
    case $layout in
      old) package=github.com/sjawhar/envoy/internal/jobpolicy ;;
      root) package=github.com/cybermonklabs/legion/packages/envoy/internal/jobpolicy ;;
      nested-envoy) package=example.test/jobpolicy ;;
    esac
    for mode in "${modes[@]}"; do
      name=policy-$layout-$mode
      expected_status=4 expected_count=1
      [ "$mode" != named ] || expected_count=0
      [ "$mode" != whole ] || expected_status=0
      [ "$mode" != unexpected ] || expected_count=2
      jq -n --arg mode "$mode" --arg package "$package" '{
        steps: [{dir: "packages/envoy/internal/jobpolicy", packages: ["."],
          tests: (if $mode == "named" then ["TestParent", "TestAllowed", "TestOptIn"]
            elif $mode == "named-unexpected" then ["TestParent"] else [] end),
          whole_package: ($mode == "whole" or $mode == "unexpected"), pg_stat_tests: [],
          product: "envoy", package_metadata: {".": {dir: "packages/envoy/internal/jobpolicy", import_path: $package}}}],
        postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
        nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null,
        env: {
          MODULE_JOB_UNEXPECTED_SKIP: (if $mode == "unexpected" or $mode == "named-unexpected" then "1" else "0" end),
          MODULE_JOB_ALLOWED_SUBTEST: (if $mode == "named" or $mode == "named-unexpected" then "0" else "1" end)
        }
      }' >"$scratch/$name.json"
      runner "$name" "$scratch/$name.json" "$tree"
      expect "$name: the runner finishes" "$runner_status" 0
      [ "$runner_status" = 0 ] || cat "$scratch/$name.log" >&2
      if [ "$mode" = named ]; then
        expect "$name: a named allowance and opt-in target retain their classifications" \
          "$(jq -c '[.database_skip_checks[0].tests[] | [.test, .disposition, .target]] | sort' \
            "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
          '[["TestAllowed","allowed",null],["TestOptIn","opt-in-skip","//packages/envoy/internal/jobpolicy:fixture_opt_in_test"]]'
      elif [ "$mode" != named-unexpected ]; then
        expect "$name: the allowance and opt-in target retain their classifications" \
          "$(jq -c '[.database_skip_checks[0].tests[] |
            select(.test == "TestParent/allowed" or .test == "TestOptIn") |
            [.test, .disposition, .target]] | sort' "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
          '[["TestOptIn","opt-in-skip","//packages/envoy/internal/jobpolicy:fixture_opt_in_test"],["TestParent/allowed","allowed",null]]'
      fi
      expect "$name: the parent retains a passing Go result" \
        "$(awk -F '\t' '$2 == "TestParent" { print $3 "\t" $4 }' "$scratch/$name-dest/verdict.tsv" 2>/dev/null || true)" \
        $'PASS\t.'
      if [ "$mode" = named ]; then
        expect "$name: top-level skips do not count as skipped subtests" \
          "$(jq -c '.skipped_subtests' "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" '[]'
      elif [ "$mode" = whole ]; then
        expect "$name: allowed subtest skips count once" \
          "$(jq -c '.skipped_subtests' "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
          '[{"step":1,"test":"TestParent","count":1}]'
      else
        expect "$name: the unexpected subtest is rejected" \
          "$(jq -c '.database_skip_checks[0].tests[] | select(.test == "TestParent/unexpected") |
            [.package, .disposition]' "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
          "[\"$package\",\"rejected\"]"
        expect "$name: each skipped subtest counts once" \
          "$(jq -c '.skipped_subtests' "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
          "[{\"step\":1,\"test\":\"TestParent\",\"count\":$expected_count}]"
      fi
      if [ "$layout" != nested-envoy ]; then
        module_job_git checkout -q --detach "$(if [ "$layout" = old ]; then echo "$old_sha"; else echo "$root_sha"; fi)"
        module_job_policy_result "$name" "$scratch/$name-dest" "$mode"
        expect "$name: the client applies the skip policy" "$status" "$expected_status"
        if [ "$mode" = named ]; then
          expect "$name: a named opt-in skip remains blocking" \
            "$(grep '^VERDICT ' "$scratch/$name-client.log" || true)" 'VERDICT skip tests=TestOptIn'
        elif [ "$mode" = whole ]; then
          expect "$name: an allowance and a whole-package opt-in skip preserve a pass" \
            "$(grep '^VERDICT ' "$scratch/$name-client.log" || true)" 'VERDICT pass'
        else
          expect "$name: an unexpected subtest remains blocking under a passing parent" \
            "$(grep '^VERDICT ' "$scratch/$name-client.log" || true)" 'VERDICT skip tests=TestParent/unexpected'
        fi
        expect "$name: the client prints the parent's exact skip count" \
          "$(grep '^RESULT TestParent ' "$scratch/$name-client.log" || true)" \
          "RESULT TestParent pass packages=. skipped_subtests=$expected_count"
      fi
    done
  done
}

workspace_checks() {
  local layout tree
  local -a layouts=(old root)
  [ "$#" -eq 0 ] || layouts=("$1")
  mkdir -p "$scratch/foreign" "$scratch/workspaces"
  printf 'module example.test/foreign\n\ngo %s\n' "$MODULE_JOB_GO_VERSION" >"$scratch/foreign/go.mod"
  printf 'go %s\n\nuse ./foreign\n' "$MODULE_JOB_GO_VERSION" >"$scratch/go.work"
  for layout in "${layouts[@]}"; do
    tree=$scratch/workspaces/$layout
    module_job_runner_tree "$tree" "$layout"
    jq -n '[{dir: "packages/envoy", packages: ["./internal/jobfixture", "./internal/jobpolicy"],
      tests: ["TestPass", "TestParent"]}]' >"$scratch/workspace-$layout-request.json"
    status=0
    python3 "$lib/daemon-go-job-bazel.py" query "$tree" "$scratch/workspace-$layout-request.json" \
      "$scratch/workspace-$layout-resolved.json" "$tree" unused false \
      >"$scratch/workspace-$layout-query.log" 2>&1 || status=$?
    expect "$layout workspace: the query ignores an enclosing foreign workspace" "$status" 0
    [ "$status" = 0 ] || cat "$scratch/workspace-$layout-query.log" >&2
    status=0
    if [ -f "$scratch/workspace-$layout-resolved.json" ]; then
      python3 "$lib/daemon-go-job-bazel.py" route "$tree" "$scratch/workspace-$layout-resolved.json" \
        "$MODULE_JOB_RULES" 'postgres -c fsync=off' false >"$scratch/workspace-$layout-route.json" \
        2>"$scratch/workspace-$layout-route.log" || status=$?
    else
      printf 'query did not resolve the selected packages\n' >"$scratch/workspace-$layout-route.log"
      status=1
    fi
    expect "$layout workspace: the test census uses the same selected workspace" "$status" 0
    [ "$status" = 0 ] || cat "$scratch/workspace-$layout-route.log" >&2
    expect "$layout workspace: each named test runs only in its owning package" \
      "$(jq -c '.steps | map([.packages, .tests])' "$scratch/workspace-$layout-route.json" 2>/dev/null || echo unreadable)" \
      '[[["./internal/jobfixture"],["TestPass"]],[["./internal/jobpolicy"],["TestParent"]]]'
  done
  rm -f "$scratch/go.work" "$scratch/foreign/go.mod"
  rmdir "$scratch/foreign"
}

helper_checks() {
  local enabled name
  module_job_runner_tree "$scratch/helper-tree" root
  for enabled in true false; do
    name=helpers-$enabled
    jq -n --argjson enabled "$enabled" '{
      steps: [
        {dir: "packages/envoy/internal/jobpolicy", packages: ["."], tests: ["TestNATSHelper"], product: "envoy",
          package_metadata: {".": {dir: "packages/envoy/internal/jobpolicy",
            import_path: "github.com/cybermonklabs/legion/packages/envoy/internal/jobpolicy"}}},
        {dir: "packages/daemon/internal/jobpolicy", packages: ["."], tests: ["TestNATSHelper"], product: "daemon",
          package_metadata: {".": {dir: "packages/daemon/internal/jobpolicy",
            import_path: "github.com/cybermonklabs/legion/packages/daemon/internal/jobpolicy"}}}
      ],
      postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
      nats: $enabled, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null,
      env: {MODULE_JOB_WANT_HELPER: (if $enabled then "by-package" else "absent" end)}
    }' >"$scratch/$name.json"
    runner "$name" "$scratch/$name.json" "$scratch/helper-tree"
    expect "$name: the runner finishes" "$runner_status" 0
    [ "$runner_status" = 0 ] || cat "$scratch/$name.log" >&2
    expect "$name: Envoy and daemon subdirectories use their own helper policy" \
      "$(cut -f 1-4 "$scratch/$name-dest/verdict.tsv" 2>/dev/null || echo missing)" \
      $'1\tTestNATSHelper\tPASS\t.\n2\tTestNATSHelper\tPASS\t.'
    expect "$name: the shared root module does not give daemon steps the Envoy skip policy" \
      "$(jq -c '.database_skip_checks | map(if . == null then "unchecked" else "checked" end)' \
        "$scratch/$name-dest/run.json" 2>/dev/null || echo unreadable)" \
      '["checked","unchecked"]'
  done
}

routed_case() {
  local name=$1 step=$2 pair
  local -a envs=()
  shift 2
  for pair; do envs+=(--env "$pair"); done
  module_job_client_config "$name" --step "$step" "${envs[@]}"
  expect "$name: the client routes the step" "$status" 0
  [ "$status" = 0 ] || cat "$scratch/$name-config.log" >&2
  jq '{steps, env, nats: true, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null,
    postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"]}' \
    "$scratch/$name-config/config.json" >"$scratch/$name.json" 2>/dev/null || : >"$scratch/$name.json"
  runner "$name" "$scratch/$name.json" "$scratch/routed-tree"
  expect "$name: the runner finishes" "$runner_status" 0
  status=none
  if [ "$runner_status" = 0 ]; then
    module_job_client_result "$name" "$scratch/$name-dest" --step "$step"
  else
    cat "$scratch/$name.log" >&2
  fi
}

product_checks() {
  local name config dest
  local envoy_policy=github.com/cybermonklabs/legion/packages/envoy/internal/jobpolicy
  [ -n "${root_sha:-}" ] || module_job_history
  daemon_go_settings "$scratch/settings.json"
  module_job_runner_tools
  daemon_go_psql
  module_job_git checkout -q --detach "$root_sha"
  module_job_runner_tree "$scratch/routed-tree" root

  name=routed-root-envoy config=$scratch/routed-root-envoy-config/config.json dest=$scratch/routed-root-envoy-dest
  routed_case "$name" '.:./packages/envoy/internal/jobpolicy:TestParent,TestNATSHelper,TestAllowed' \
    MODULE_JOB_UNEXPECTED_SKIP=1 MODULE_JOB_ALLOWED_SUBTEST=0 MODULE_JOB_WANT_HELPER=by-package
  expect "$name: the client records the root step's package as Envoy's, with its directory and import path" \
    "$(jq -c '[.steps[] | [.dir, .product, .packages, .package_metadata]]' "$config" 2>/dev/null || echo unreadable)" \
    "[[\".\",\"envoy\",[\"./packages/envoy/internal/jobpolicy\"],{\"./packages/envoy/internal/jobpolicy\":{\"dir\":\"packages/envoy/internal/jobpolicy\",\"import_path\":\"$envoy_policy\"}}]]"
  expect "$name: the step run from the root gets the Envoy helper" \
    "$(cut -f 1-4 "$dest/verdict.tsv" 2>/dev/null || echo missing)" \
    $'1\tTestParent\tPASS\t./packages/envoy/internal/jobpolicy\n1\tTestNATSHelper\tPASS\t./packages/envoy/internal/jobpolicy\n1\tTestAllowed\tSKIP\t./packages/envoy/internal/jobpolicy'
  expect "$name: the Envoy check keeps the named allowance and rejects the unexpected subtest" \
    "$(jq -c '[.database_skip_checks[0].tests[] | [.package, .test, .disposition]] | sort' "$dest/run.json" 2>/dev/null || echo unreadable)" \
    "[[\"$envoy_policy\",\"TestAllowed\",\"allowed\"],[\"$envoy_policy\",\"TestParent/unexpected\",\"rejected\"]]"
  expect "$name: the client exits with the skip verdict" "$status" 4
  expect "$name: an unexpected subtest under a passing parent makes the verdict skip" \
    "$(grep '^VERDICT ' "$scratch/$name-client.log" 2>/dev/null || true)" 'VERDICT skip tests=TestParent/unexpected'

  name=routed-parent-operand config=$scratch/routed-parent-operand-config/config.json dest=$scratch/routed-parent-operand-dest
  routed_case "$name" 'packages/daemon:../envoy/internal/jobpolicy:TestParent,TestAllowed,TestOptIn' \
    MODULE_JOB_ALLOWED_SUBTEST=0
  expect "$name: the client records a parent-directory operand as the Envoy package it resolves to" \
    "$(jq -c '[.steps[] | [.dir, .product, .packages, (.package_metadata[] | [.dir, .import_path])]]' "$config" 2>/dev/null || echo unreadable)" \
    "[[\"packages/daemon\",\"envoy\",[\"../envoy/internal/jobpolicy\"],[\"packages/envoy/internal/jobpolicy\",\"$envoy_policy\"]]]"
  expect "$name: the Envoy check reads the allowance and the opt-in target of the package's own directory" \
    "$(jq -c '[.database_skip_checks[0].tests[] | [.package, .test, .disposition, .target]] | sort' "$dest/run.json" 2>/dev/null || echo unreadable)" \
    "[[\"$envoy_policy\",\"TestAllowed\",\"allowed\",null],[\"$envoy_policy\",\"TestOptIn\",\"opt-in-skip\",\"//packages/envoy/internal/jobpolicy:fixture_opt_in_test\"]]"
  expect "$name: each result names the package as the step names it" \
    "$(cut -f 1-4 "$dest/verdict.tsv" 2>/dev/null || echo missing)" \
    $'1\tTestParent\tPASS\t../envoy/internal/jobpolicy\n1\tTestAllowed\tSKIP\t../envoy/internal/jobpolicy\n1\tTestOptIn\tSKIP\t../envoy/internal/jobpolicy'
  expect "$name: the client exits with the skip verdict" "$status" 4
  expect "$name: a named opt-in skip remains blocking" \
    "$(grep '^VERDICT ' "$scratch/$name-client.log" 2>/dev/null || true)" 'VERDICT skip tests=TestOptIn'

  name=routed-mixed config=$scratch/routed-mixed-config/config.json dest=$scratch/routed-mixed-dest
  routed_case "$name" ".:./packages/envoy/internal/jobpolicy,./packages/daemon/internal/jobpolicy,./internal/jobordinary,github.com/cybermonklabs/legion/packages/envoy/internal/jobfixture:TestParent,TestNATSHelper,TestPass,TestOrdinary" \
    MODULE_JOB_UNEXPECTED_SKIP=1 MODULE_JOB_ALLOWED_SUBTEST=0 MODULE_JOB_WANT_HELPER=by-package
  expect "$name: the client splits the step by product, each with only the requested tests its packages hold" \
    "$(jq -c '[.steps[] | [.product, .packages, .tests]]' "$config" 2>/dev/null || echo unreadable)" \
    '[["envoy",["./packages/envoy/internal/jobpolicy"],["TestParent","TestNATSHelper"]],["envoy",["./packages/envoy/internal/jobfixture"],["TestPass"]],["daemon",["./packages/daemon/internal/jobpolicy"],["TestParent","TestNATSHelper"]],["ordinary",["./internal/jobordinary"],["TestNATSHelper","TestOrdinary"]]]'
  expect "$name: each test runs only in its own packages, with its product's helper" \
    "$(cut -f 1-4 "$dest/verdict.tsv" 2>/dev/null || echo missing)" \
    $'1\tTestParent\tPASS\t./packages/envoy/internal/jobpolicy\n1\tTestNATSHelper\tPASS\t./packages/envoy/internal/jobpolicy\n2\tTestPass\tPASS\t./packages/envoy/internal/jobfixture\n3\tTestParent\tPASS\t./packages/daemon/internal/jobpolicy\n3\tTestNATSHelper\tPASS\t./packages/daemon/internal/jobpolicy\n4\tTestNATSHelper\tPASS\t./internal/jobordinary\n4\tTestOrdinary\tPASS\t./internal/jobordinary'
  expect "$name: only the Envoy steps get the Envoy skip check" \
    "$(jq -c '.database_skip_checks | map(if . == null then "unchecked" else "checked" end)' "$dest/run.json" 2>/dev/null || echo unreadable)" \
    '["checked","checked","unchecked","unchecked"]'
  expect "$name: the Envoy step rejects its unexpected subtest" \
    "$(jq -c '[.database_skip_checks[0].tests[] | select(.test == "TestParent/unexpected") | [.package, .disposition]]' "$dest/run.json" 2>/dev/null || echo unreadable)" \
    "[[\"$envoy_policy\",\"rejected\"]]"
  expect "$name: the client exits with the skip verdict" "$status" 4
  expect "$name: only the Envoy step's unexpected subtest makes the verdict skip" \
    "$(grep '^VERDICT ' "$scratch/$name-client.log" 2>/dev/null || true)" 'VERDICT skip tests=TestParent/unexpected'
}

case ${1:-all} in
  client) client_checks ;;
  runner) runner_checks ;;
  policy) policy_checks "${@:2}" ;;
  workspace) workspace_checks "${@:2}" ;;
  helpers) module_job_runner_tools; daemon_go_psql; helper_checks ;;
  product) product_checks ;;
  nats) nats_checks ;;
  all) client_checks; runner_checks; product_checks; nats_checks ;;
  *) echo "usage: daemon-go-job-modules.test.sh [client|runner|policy [LAYOUT [MODE]]|workspace|helpers|product|nats]" >&2; exit 2 ;;
esac

exit "$failed"
