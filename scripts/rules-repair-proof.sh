#!/usr/bin/env bash
# Scratch proof of the review repair: RED on the pre-repair production source, GREEN on the repair,
# then the real commands. Not part of the pull request.
set -euo pipefail
out=/work/rules-repair
mkdir -p "$out/bin" "$out/saved"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$out/bin/bazel"
chmod 755 "$out/bin/bazel"
bazel=("$out/bin/bazel" --host_jvm_args=-Xmx1536m)
flags=(--config=ci --jobs=4 --local_test_jobs=1 --local_resources=cpu=4 --local_resources=memory=6144)
trap '"${bazel[@]}" shutdown >/dev/null 2>&1 || true' EXIT
owner_unit=//packages/envoy/internal/pgmigrate/cmd/edited-migrations:edited-migrations_test
contract_unit=//packages/envoy/internal/dispatch/tables/contractstore:contractstore_test
checker_label=//packages/envoy/internal/pgmigrate/cmd/edited-migrations:edited-migrations
contract_label=//packages/envoy/internal/dispatch/tables/cmd/contractcheck:contractcheck
old=b929144866da61e09d277e386f93e4b8d541874d
export LEGION_BASE_SHA=1ea46dc51e839b846ed66dab3f4fd26d7ca43bd0
export LEGION_PULL_REQUESTS=6883 GOMAXPROCS=4 GOGC=40
unset CI_COMPARISON_KIND
python3 bazel/stage-change-base.py "$LEGION_BASE_SHA" /work/rules-repair-bases --fetch-missing-blobs
export LEGION_BASE_SNAPSHOTS=/work/rules-repair-bases
[[ $(git rev-parse HEAD^) == "$old" ]]
mapfile -t production < <(git diff --name-only "$old" HEAD -- 'packages/envoy/*.go' | grep -v '_test\.go$')
printf 'PRODUCTION %s\n' "${production[@]}"
for path in "${production[@]}"; do
  mkdir -p "$out/saved/$(dirname "$path")"
  cp "$path" "$out/saved/$path"
  git show "$old:$path" > "$path"
done
set +e
"${bazel[@]}" test "${flags[@]}" --nocache_test_results --test_output=all --build_event_json_file="$out/red.bep.json" --nobuild_event_json_file_path_conversion "$owner_unit" "$contract_unit" > "$out/red.log" 2>&1
red=$?
set -e
grep -E '^(\s*--- FAIL|FAIL|ok|//packages|ERROR)' "$out/red.log" || true
for path in "${production[@]}"; do cp "$out/saved/$path" "$path"; done
git diff --exit-code --stat
if [[ "$red" != 3 ]]; then printf 'RED expected test failure exit 3, got %s\n' "$red" >&2; tail -80 "$out/red.log" >&2; exit 1; fi
python3 - "$out/red.bep.json" "$out/red.log" <<'PY'
import json, re, sys
summaries = {x['id']['testSummary']['label']: x['testSummary']['overallStatus'] for x in map(json.loads, open(sys.argv[1])) if 'testSummary' in x}
assert len(summaries) == 2 and set(summaries.values()) == {'FAILED'}, summaries
failed = sorted(set(re.findall(r'^\s*--- FAIL: (\S+)', open(sys.argv[2]).read(), re.M)))
allowed = re.compile(r'^(TestRuntimeOwnership(/cascade_.*)?|TestRefusedShapeDropBehavior(/.*)?|TestSourcesRefuseUnreadableOperationalSQL(/.*)?|TestSourcesRefuseUnreadableEmbeddedOperationalSQL(/.*)?|TestContractReportRefusesUnreadablePriorSource(/.*)?)$')
stray = [name for name in failed if not allowed.match(name)]
assert failed and not stray, stray
for needle in ('TestRuntimeOwnership/cascade_', 'TestRefusedShapeDropBehavior/', 'TestSourcesRefuseUnreadableOperationalSQL/'):
    assert any(needle in name for name in failed), needle
print('RED: %d failing cases, all of them the new regressions:' % len(failed))
print('\n'.join(failed))
PY
"${bazel[@]}" run "${flags[@]}" //:gazelle > "$out/gazelle.log" 2>&1
git diff --exit-code -- '**/BUILD.bazel'
"${bazel[@]}" test "${flags[@]}" --nocache_test_results --test_output=all --build_event_json_file="$out/green.bep.json" --nobuild_event_json_file_path_conversion \
  "$owner_unit" "$contract_unit" \
  //packages/envoy/internal/dispatch/tables/catalogstore:catalogstore_test \
  //packages/envoy/internal/dispatch/tables:tables_test \
  //packages/envoy/internal/dispatch/tables/sqllint:sqllint_test \
  //packages/envoy:edited_migrations //packages/envoy:contract_migrations \
  //packages/envoy/cmd/dispatch:dispatch_previous_schema_test \
  //:gazelle_test > "$out/green.log" 2>&1 || { tail -200 "$out/green.log"; exit 1; }
grep -E '^(//|INFO: Build completed|Executed)' "$out/green.log"
python3 - "$out/green.bep.json" <<'PY'
import json, sys
summaries = {x['id']['testSummary']['label']: x['testSummary']['overallStatus'] for x in map(json.loads, open(sys.argv[1])) if 'testSummary' in x}
assert len(summaries) == 9 and set(summaries.values()) == {'PASSED'}, summaries
print('GREEN: 9 labels passed')
PY
"${bazel[@]}" build "${flags[@]}" "$checker_label" "$contract_label" //bazel/postgres:postgres > "$out/build.log" 2>&1 || { tail -80 "$out/build.log"; exit 1; }
execution_root=$("${bazel[@]}" info --config=ci execution_root)
checker=$("${bazel[@]}" cquery --config=ci --output=files "$checker_label")
contracts=$("${bazel[@]}" cquery --config=ci --output=files "$contract_label")
postgres=$("${bazel[@]}" cquery --config=ci --output=files //bazel/postgres:bin_postgres)
python3 scripts/repair-owner-cli.py "$execution_root/$checker" "$execution_root/$postgres" > "$out/owner-cli.log" 2>&1 || { grep -E '"passed": false|cases=' "$out/owner-cli.log"; exit 1; }
grep -E 'cases=' "$out/owner-cli.log"
REPAIR_CONTRACT_OUT="$out/contract" python3 scripts/repair-contract-cli.py "$execution_root/$checker" "$execution_root/$contracts" "$execution_root/$postgres" > "$out/contract-cli.log" 2>&1 || { tail -60 "$out/contract-cli.log"; exit 1; }
tail -1 "$out/contract-cli.log"
set +e
"$execution_root/$checker" --history-after fd466c8e --postgres "$execution_root/$postgres" > "$out/history.log" 2>&1
history=$?
set -e
grep -E '^(REFUSED|history after)' "$out/history.log"
python3 - "$out/history.log" "$history" <<'PY'
from pathlib import Path
import re, sys
s = Path(sys.argv[1]).read_text()
m = re.search(r'history after fd466c8e: (\d+) migrations checked, (\d+) passed, (\d+) refused', s)
assert m and tuple(map(int, m.groups())) == (249, 243, 6), (sys.argv[2], m.groups() if m else s[-4000:])
print('HISTORY: 249 checked, 243 pass, the same 6 refusals')
PY
mkdir -p packages/envoy/internal/dispatch/tables/cmd/repair-smoke
cp scripts/repair-smoke.go packages/envoy/internal/dispatch/tables/cmd/repair-smoke/main.go
go -C packages/envoy run ./internal/dispatch/tables/cmd/repair-smoke "$PWD" > "$out/source-smoke.log" 2>&1 || { cat "$out/source-smoke.log"; exit 1; }
cat "$out/source-smoke.log"
rm -rf packages/envoy/internal/dispatch/tables/cmd/repair-smoke
printf 'RULES_REPAIR_PROOF=PASS\n'
