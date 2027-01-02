#!/usr/bin/env bash
set -euo pipefail

script=$PWD/packages/envoy/scripts/dispatch-build-test.sh
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/dispatch-build-test
rm -rf "$work"
mkdir -p "$work/srcdir" "$work/tmpdir"
record=$work/record
failed=0
passed=0

cat > "$work/wrapper" <<'EOF'
#!/usr/bin/env bash
{
  echo "total=${TEST_TOTAL_SHARDS-unset} index=${TEST_SHARD_INDEX-unset}"
  printf '%s\n' "$@"
} > "$RECORD"
printf '%s\n' "${LEGION_GO_TARGET_ARG_COUNT-unset}" > "$RECORD.count"
printf '%s\n' "${LEGION_GO_SHARD_INVENTORIES-unset}" > "$RECORD.inventories"
EOF
cat > "$work/inner" <<'EOF'
#!/usr/bin/env bash
[[ $1 == -test.list && $# == 2 ]] || exit 3
[[ -z ${TEST_TOTAL_SHARDS+set}${TEST_SHARD_INDEX+set}${TEST_SHARD_STATUS_FILE+set} ]] || exit 4
for name in TestDedicated TestPartner TestOther; do
  [[ ! $name =~ $2 ]] || echo "$name"
done
EOF
cat > "$work/tagged-tests" <<'EOF'
#!/usr/bin/env bash
if [[ $# == 3 && $1 == --tag && $2 == twobuild && $3 == packages/envoy/cmd/dispatch ]]; then
  [[ -z ${TAGGED_REFUSED-} ]] || exit 1
  echo "^(TestDedicated|TestLoneA|TestOther|TestPartner|TestSkipped)\$"
  exit 0
fi
[[ $# == 4 && $1 == --tag && $2 == twobuild && $3 == --sequential && $4 == packages/envoy/cmd/dispatch ]] || exit 3
[[ -z ${SEQUENTIAL_REFUSED-} ]] || exit 1
printf '%s\n' ${SEQUENTIAL-}
EOF
chmod +x "$work/wrapper" "$work/inner" "$work/tagged-tests"

tagged=(--tagged "$work/tagged-tests" twobuild packages/envoy/cmd/dispatch)
inner_args=()
caller_args=()
run() {
  local -a environment=()
  while [[ $1 == *=* ]]; do
    environment+=("$1")
    shift
  done
  rm -f "$record" "$record.count" "$record.inventories"
  env -i PATH="$PATH" RECORD="$record" TEST_SRCDIR="$work/srcdir" TEST_TMPDIR="$work/tmpdir" \
    LEGION_GO_TARGET_ARG_COUNT="${#inner_args[@]}" ${environment[@]+"${environment[@]}"} \
    bash "$script" --wrapper "$work/wrapper" "$@" "$work/inner" "${inner_args[@]}" "${caller_args[@]}" -test.v > "$work/out" 2>&1
}

sharded() {
  local dedicated=$1 index=$2 total=$3
  shift 3
  run DISPATCH_TWOBUILD_DEDICATED_TESTS="$dedicated" TEST_TOTAL_SHARDS="$total" TEST_SHARD_INDEX="$index" \
    TEST_SHARD_STATUS_FILE="$work/status" "$@" "${tagged[@]}"
}

fail() {
  echo "FAIL $1: $2" >&2
  sed 's/^/  | /' "$work/out" >&2
  failed=1
}

expect_run() {
  local name=$1 shards=$2 status=$3 actual index differ
  shift 3
  local -a want=(--tagged "$work/tagged-tests" twobuild packages/envoy/cmd/dispatch "$work/inner" "$@" -test.v) got=()
  if ((status != 0)); then
    fail "$name" "exit $status, want 0"
    return
  fi
  actual=$(sed -n 1p "$record")
  if [[ $actual != "$shards" ]]; then
    fail "$name" "the wrapper saw $actual, want $shards"
    return
  fi
  mapfile -t got < <(sed 1d "$record")
  differ=$((${#got[@]} != ${#want[@]}))
  for index in "${!want[@]}"; do
    [[ ${got[index]-} == "${want[index]}" ]] || differ=1
  done
  if ((differ)); then
    fail "$name" "the wrapper's arguments, each in brackets, are $(printf '[%s] ' ${got[@]+"${got[@]}"})want $(printf '[%s] ' "${want[@]}")"
    return
  fi
  if (($(grep -cx -- -test.skip "$record") > 1)); then
    fail "$name" "the wrapper got more than one -test.skip, and Go keeps only the last"
    return
  fi
  echo "ok $name"
  passed=$((passed + 1))
}

expect_refusal() {
  local name=$1 status=$2 message=$3 code=$4
  if ((code != status)); then
    fail "$name" "exit $code, want $status"
  elif ! grep -qF -- "$message" "$work/out"; then
    fail "$name" "the output does not say: $message"
  elif [[ -e $record ]]; then
    fail "$name" "the wrapper ran"
  else
    echo "ok $name"
    passed=$((passed + 1))
  fi
}

expect_status_file() {
  local name=$1
  if [[ -e $work/status ]]; then
    echo "ok $name"
    passed=$((passed + 1))
  else
    fail "$name" "the run wrote no shard status file, so Bazel reads it as a run that ignored the shard variables"
  fi
}

code=0
inner_args=(-test.skip '^(TestOne|TestTwo)$')
run "${tagged[@]}" || code=$?
expect_run an-unsharded-run-passes-the-inners-skip-on "total=unset index=unset" "$code" -test.skip '^(TestOne|TestTwo)$'

code=0
inner_args=(-test.skip '^(TestSkipped)$')
run DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated "${tagged[@]}" || code=$?
expect_run an-unsharded-run-ignores-the-dedicated-tests "total=unset index=unset" "$code" -test.skip '^(TestSkipped)$'

inner_args=(-test.skip '^(TestSkipped)$')
for filter in '-test.run=^(TestDedicated|TestOther)$' '--test.run ^(TestDedicated|TestOther)$' '-test.skip=^TestOther$'; do
  read -r -a caller_args <<< "$filter"
  code=0
  sharded TestDedicated 0 3 || code=$?
  expect_run "a-caller-filter-preserves-the-dedicated-shard $filter" "total=unset index=unset" "$code" \
    -test.run '^(TestDedicated)$' "${caller_args[@]}"
  if [[ ! -f $record.count || $(<"$record.count") != 2 ]]; then
    fail "a-caller-filter-preserves-the-dedicated-shard $filter" "the wrapper did not receive a count of two owned arguments"
  fi
  code=0
  sharded TestDedicated 2 3 || code=$?
  expect_run "a-caller-filter-preserves-the-pool-shard $filter" "total=2 index=1" "$code" \
    -test.skip '^(TestDedicated|TestSkipped)$' "${caller_args[@]}"
done
caller_args=()
code=0
sharded TestDedicated 2 3 DISPATCH_RELEASE_ONE_BASE_BUILD="$work/release-one" || code=$?
expect_run release-one-pool-preserves-its-inventory "total=2 index=1" "$code" -test.skip '^(TestDedicated|TestSkipped)$'
if [[ ! -f $record.inventories || $(<"$record.inventories") != 1 ]]; then
  fail release-one-pool-preserves-its-inventory "the wrapper did not receive a request for the two shard inventories"
fi
code=0
sharded TestDedicated 0 3 DISPATCH_RELEASE_ONE_BASE_BUILD="$work/release-one" || code=$?
expect_run release-one-dedicated-shard-needs-no-inventory "total=unset index=unset" "$code" -test.run '^(TestDedicated)$'
if [[ ! -f $record.inventories || $(<"$record.inventories") != unset ]]; then
  fail release-one-dedicated-shard-needs-no-inventory "the dedicated shard requested an inventory"
fi

code=0
inner_args=()
run "${tagged[@]}" || code=$?
expect_run a-run-without-a-skip-skips-nothing "total=unset index=unset" "$code"

inner_args=(-test.skip '^(TestSkipped)$')
code=0
sharded TestDedicated 2 3 || code=$?
expect_run an-undedicated-shard-skips-the-dedicated-and-the-inners-skipped-tests "total=2 index=1" "$code" \
  -test.skip '^(TestDedicated|TestSkipped)$'

inner_args=(--test.skip '^(TestSkipped)$')
code=0
sharded TestDedicated 2 3 || code=$?
expect_run an-undedicated-shard-merges-a-two-dash-skip-too "total=2 index=1" "$code" \
  -test.skip '^(TestDedicated|TestSkipped)$'

inner_args=(-test.v -test.skip '^(TestSkipped)$')
code=0
sharded TestDedicated 2 3 || code=$?
expect_run an-undedicated-shard-merges-a-skip-after-another-argument "total=2 index=1" "$code" \
  -test.skip '^(TestDedicated|TestSkipped)$' -test.v
inner_args=(-test.skip '^(TestSkipped)$')

code=0
sharded TestDedicated 1 3 || code=$?
expect_run the-first-undedicated-shard-is-the-pools-first "total=2 index=0" "$code" \
  -test.skip '^(TestDedicated|TestSkipped)$'

code=0
rm -f "$work/status"
sharded TestDedicated,TestPartner 2 3 || code=$?
expect_run a-layout-with-one-pool-shard-runs-the-pool-in-it "total=1 index=0" "$code" \
  -test.skip '^(TestDedicated|TestPartner|TestSkipped)$'
expect_status_file an-undedicated-shard-writes-the-shard-status-file

code=0
rm -f "$work/status"
sharded TestDedicated 0 3 || code=$?
expect_run a-dedicated-shard-runs-its-test-alone "total=unset index=unset" "$code" -test.run '^(TestDedicated)$'
expect_status_file a-dedicated-shard-writes-the-shard-status-file

code=0
sharded TestOther,TestDedicated+TestPartner 1 4 || code=$?
expect_run a-dedicated-group-runs-each-of-its-tests-in-one-shard "total=unset index=unset" "$code" \
  -test.run '^(TestDedicated|TestPartner)$'

code=0
sharded TestDedicated+TestPartner,TestOther 3 4 || code=$?
expect_run an-undedicated-shard-skips-every-test-of-every-group "total=2 index=1" "$code" \
  -test.skip '^(TestDedicated|TestPartner|TestOther|TestSkipped)$'

code=0
sharded TestDedicated+TestMissing 0 4 || code=$?
expect_refusal a-group-naming-a-test-the-inner-lacks-runs-nothing 1 \
  "declares no dedicated test named TestMissing" "$code"

code=0
sharded TestDedicated+TestPartner 1 3 SEQUENTIAL="TestDedicated TestPartner TestSkipped" || code=$?
expect_run a-sequential-test-in-a-group-or-the-inners-skip-runs "total=2 index=0" "$code" \
  -test.skip '^(TestDedicated|TestPartner|TestSkipped)$'

for index in 0 2; do
  code=0
  rm -f "$work/status"
  sharded TestDedicated "$index" 3 SEQUENTIAL="TestDedicated TestLoneA TestLoneB" || code=$?
  expect_refusal "a-sequential-test-in-no-group-runs-nothing-in-shard-$index" 1 \
    "TestLoneA TestLoneB of packages/envoy/cmd/dispatch tagged twobuild do not begin with t.Parallel" "$code"
  expect_status_file "a-refusal-of-an-ungrouped-sequential-test-writes-the-shard-status-file-in-shard-$index"
done

code=0
rm -f "$work/status"
sharded TestDedicated 2 3 SEQUENTIAL_REFUSED=1 || code=$?
expect_refusal a-refusal-of-tagged-tests-runs-nothing 1 "tagged-tests could not name the tests" "$code"
expect_status_file a-refusal-of-tagged-tests-writes-the-shard-status-file

for unset_or_empty in "" DISPATCH_TWOBUILD_DEDICATED_TESTS=; do
  label=${unset_or_empty:+an-empty}
  label=${label:-no}
  code=0
  rm -f "$work/status"
  run ${unset_or_empty:+"$unset_or_empty"} TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=1 TEST_SHARD_STATUS_FILE="$work/status" \
    SEQUENTIAL="TestLoneA" "${tagged[@]}" || code=$?
  expect_refusal "a-sharded-run-with-$label-group-list-refuses-a-sequential-test" 1 \
    "TestLoneA of packages/envoy/cmd/dispatch tagged twobuild do not begin with t.Parallel" "$code"
  expect_status_file "a-sharded-run-with-$label-group-list-writes-the-shard-status-file"

  code=0
  run ${unset_or_empty:+"$unset_or_empty"} TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=1 TEST_SHARD_STATUS_FILE="$work/status" \
    "${tagged[@]}" || code=$?
  expect_run "a-sharded-run-with-$label-group-list-shards-every-test-with-the-inners-skip" "total=3 index=1" "$code" \
    -test.skip '^(TestSkipped)$'
done
inner_args=()
code=0
run TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=1 TEST_SHARD_STATUS_FILE="$work/status" "${tagged[@]}" || code=$?
expect_run a-sharded-run-without-groups-or-a-skip-skips-nothing "total=3 index=1" "$code"
inner_args=(-test.skip '^(TestSkipped)$')

guard() {
  local -a environment=()
  while [[ $1 == *=* ]]; do
    environment+=("$1")
    shift
  done
  rm -f "$record" "$work/status"
  env -i PATH="$PATH" RECORD="$record" TEST_SRCDIR="$work/srcdir" TEST_TMPDIR="$work/tmpdir" ${environment[@]+"${environment[@]}"} \
    bash "$script" "$@" > "$work/out" 2>&1
}

guard_passes() {
  local name=$1 message=$2 code=0
  shift 2
  guard "$@" || code=$?
  if ((code != 0)); then
    fail "$name" "exit $code, want 0"
  elif [[ -e $record || -e $work/status ]]; then
    fail "$name" "it ran the wrapper or wrote a shard status file"
  elif ! grep -qF "$message" "$work/out"; then
    fail "$name" "the output does not say: $message"
  else
    echo "ok $name"
    passed=$((passed + 1))
  fi
}

guard_passes a-guard-passes-when-each-sequential-test-is-in-a-group-or-the-skip \
  "is in a group or the skip, each grouped name is one of its tests, and 3 shards leave 2 to the pool" \
  DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated+TestPartner SEQUENTIAL="TestDedicated TestPartner TestSkipped" \
  --guard 3 "${tagged[@]}" -- --test.skip '^(TestSkipped)$'
guard_passes a-guard-passes-over-the-tests-that-a-run-chooses \
  "is in a group or the skip, each grouped name is one of its tests, and 3 shards leave 2 to the pool" \
  DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated+TestPartner SEQUENTIAL="TestDedicated TestPartner TestSkipped" \
  --guard 3 "${tagged[@]}" -- --test.skip '^(TestSkipped)$' '-test.run=^(TestOther)$'

code=0
guard DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated SEQUENTIAL="TestDedicated TestLoneA" \
  --guard 3 "${tagged[@]}" -- -test.skip '^(TestSkipped)$' || code=$?
expect_refusal a-guard-refuses-a-sequential-test-in-no-group 1 \
  "TestLoneA of packages/envoy/cmd/dispatch tagged twobuild do not begin with t.Parallel" "$code"

code=0
guard DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated --guard 1 "${tagged[@]}" -- || code=$?
expect_refusal a-guard-refuses-a-layout-with-no-pool-shard 2 "usage: dispatch-build-test.sh" "$code"

for unset_or_empty in "" DISPATCH_TWOBUILD_DEDICATED_TESTS=; do
  label=${unset_or_empty:+an-empty}
  label=${label:-no}
  code=0
  guard ${unset_or_empty:+"$unset_or_empty"} SEQUENTIAL="TestLoneA" --guard 3 "${tagged[@]}" -- || code=$?
  expect_refusal "a-guard-with-$label-group-list-refuses-a-sequential-test" 1 \
    "TestLoneA of packages/envoy/cmd/dispatch tagged twobuild do not begin with t.Parallel" "$code"
  guard_passes "a-guard-with-$label-group-list-passes-when-no-test-is-sequential" "and 3 shards leave 3 to the pool" \
    ${unset_or_empty:+"$unset_or_empty"} --guard 3 "${tagged[@]}" --
done

code=0
guard DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated,TestNeverBuilt SEQUENTIAL="TestDedicated" \
  --guard 3 "${tagged[@]}" -- || code=$?
expect_refusal a-guard-refuses-a-group-name-the-tag-does-not-declare 1 \
  "DISPATCH_TWOBUILD_DEDICATED_TESTS names TestNeverBuilt, which no test of packages/envoy/cmd/dispatch tagged twobuild declares" "$code"

code=0
guard DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated TAGGED_REFUSED=1 --guard 3 "${tagged[@]}" -- || code=$?
expect_refusal a-guard-refuses-when-tagged-tests-cannot-list-the-tag 1 \
  "tagged-tests could not name the tests of packages/envoy/cmd/dispatch tagged twobuild" "$code"

usage="usage: dispatch-build-test.sh"
refuse() {
  local name=$1 code=0
  shift
  run "$@" || code=$?
  expect_refusal "$name" 2 "$usage" "$code"
}
shard=(TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=2 TEST_SHARD_STATUS_FILE="$work/status")
inner_args=(-test.skip '^(TestDedicated)$')
refuse a-name-both-dedicated-and-skipped "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated "${tagged[@]}"
inner_args=(-test.skip '^(TestSkipped)$')
refuse a-skipped-name-in-a-group "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated+TestSkipped "${tagged[@]}"
inner_args=()
refuse a-name-in-two-groups "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated,TestPartner+TestDedicated "${tagged[@]}"
refuse an-empty-name-in-a-group "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated++TestPartner "${tagged[@]}"
refuse no-shard-left-for-the-other-tests "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated,TestPartner,TestOther "${tagged[@]}"
refuse an-index-past-the-last-shard TEST_TOTAL_SHARDS=3 TEST_SHARD_INDEX=3 TEST_SHARD_STATUS_FILE="$work/status" \
  DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated "${tagged[@]}"
refuse a-sharded-run-of-one-named-test "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated --check check --test TestOne
refuse a-sharded-run-without-a-tag "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated --check check
for skip in "-test.skip ^(TestOne)\$ -test.skip ^(TestTwo)\$" "-test.skip ^(TestOne)\$ --test.skip ^(TestTwo)\$" "-test.skip=^(TestOne)\$" "--test.skip=^(TestOne)\$" "-test.skip TestOne" "-test.skip ^(TestOne|)\$" "-test.skip"; do
  read -r -a inner_args <<< "$skip"
  refuse "a-sharded-run-refuses-the-inner-skip:$skip" "${shard[@]}" DISPATCH_TWOBUILD_DEDICATED_TESTS=TestDedicated "${tagged[@]}"
done

echo "$passed checks passed"
exit "$failed"
