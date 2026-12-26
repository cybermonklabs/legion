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
}

runner_checks() {
  local layout verdict
  module_job_runner_tools
  daemon_go_psql
  jq -n '{
    steps: [
      {dir: "packages/envoy", packages: ["./internal/jobfixture"], tests: ["TestPass", "TestAllowed", "TestOptIn", "TestUnexpected"]},
      {dir: "packages/daemon", packages: ["./internal/jobfixture"], tests: ["TestPass"]}
    ],
    postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
    nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null, env: {}
  }' >"$scratch/runner.json"
  verdict=$'1\tTestAllowed\tSKIP\t./internal/jobfixture\n1\tTestOptIn\tSKIP\t./internal/jobfixture\n1\tTestPass\tPASS\t./internal/jobfixture\n1\tTestUnexpected\tSKIP\t./internal/jobfixture\n2\tTestPass\tPASS\t./internal/jobfixture'
  for layout in old root; do
    module_job_runner_tree "$scratch/tree-$layout" "$layout"
    runner "$layout" "$scratch/runner.json" "$scratch/tree-$layout"
    expect "the $layout layout: the runner finishes" "$runner_status" 0
    [ "$runner_status" = 0 ] || cat "$scratch/$layout.log" >&2
    expect "the $layout layout: each result names its package under its step's directory" \
      "$(if [ -f "$scratch/$layout-dest/verdict.tsv" ]; then cut -f 1-4 "$scratch/$layout-dest/verdict.tsv" | LC_ALL=C sort; else echo missing; fi)" \
      "$verdict"
    expect "the $layout layout: the Envoy skip check distinguishes allowances, opt-in targets and unexpected skips" \
      "$(jq -c '.database_skip_checks[0] | {status, tests: ([.tests[] | [.test, .disposition, .target]] | sort)}' "$scratch/$layout-dest/run.json" 2>/dev/null || echo unreadable)" \
      '{"status":0,"tests":[["TestAllowed","allowed",null],["TestOptIn","opt-in-skip","//packages/envoy/internal/jobfixture:fixture_opt_in_test"],["TestUnexpected","rejected",null]]}'
  done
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

case ${1:-all} in
  client) client_checks ;;
  runner) runner_checks ;;
  nats) nats_checks ;;
  all) client_checks; runner_checks; nats_checks ;;
  *) echo "usage: daemon-go-job-modules.test.sh [client|runner|nats]" >&2; exit 2 ;;
esac

exit "$failed"
