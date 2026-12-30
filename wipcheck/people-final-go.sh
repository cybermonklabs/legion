#!/usr/bin/env bash
# people-final-go.sh BASE HEAD: vet in both modes of the packages that HEAD changes against BASE and of their importers, the tests of those packages, cmd/cipherd whole, the e2e driver's build and judge
set -uo pipefail
export GOMAXPROCS=8 PYTHONDONTWRITEBYTECODE=1
M=github.com/sjawhar/envoy base=$1 head=$2 bad=0
for c in "$base" "$head"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$c"; done
report() { printf 'FINAL_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
echo "FINAL_HEAD $head"; git diff --stat "$head" HEAD -- . ':!wipcheck'; git diff --quiet "$head" HEAD -- . ':!wipcheck'; report SAME_AS_HEAD $?
mapfile -t D < <(git diff --name-only "$base" "$head" -- 'packages/envoy/*.go' 'packages/envoy/*/testdata/*' ':!packages/envoy/infra' | sed -E 's#/testdata/.*#/x#; s#/[^/]*$##; s#^packages/envoy#.#' | sort -u)
echo "FINAL_CHANGED ${#D[@]}: ${D[*]}"; echo "FINAL_CHANGED_ELSEWHERE $(git diff --name-only "$base" "$head" -- '*.go' '*.ts' ':!packages/envoy/cmd' ':!packages/envoy/internal' | xargs -r -n1 dirname | sort -u | paste -sd' ')"
mapfile -t P < <(go -C packages/envoy list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
  awk -v want="$(printf '%s\n' "${D[@]/#./$M}")" 'BEGIN{n=split(want,w,"\n"); for(i=1;i<=n;i++) k[w[i]]=1} {for(i=1;i<=NF;i++) if($i in k){print $1; break}}')
echo "FINAL_VETTED ${#P[@]}"; [ "${#P[@]}" -gt 0 ] || { report NO_PACKAGES 1; exit 1; }
go -C packages/envoy vet "${P[@]}" 2>&1 | grep -v '^go: downloading' | cut -c1-300; report VET_none "${PIPESTATUS[0]}"
go -C packages/envoy vet -tags testhooks "${P[@]}" 2>&1 | grep -v '^go: downloading' | cut -c1-300; report VET_testhooks "${PIPESTATUS[0]}"
tested() { # NAME PACKAGE...: every test by name, and for each failed one what it said without the calls it made
  local name=$1 log rc t; shift; log=/tmp/final-$name.log
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 2400s "$@" >"$log" 2>&1; rc=$?
  grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' "$log" | cut -c1-300
  echo "FINAL_$name passed $(grep -c '^--- PASS' "$log") failed $(grep -c '^--- FAIL' "$log") skipped $(grep -c -- '--- SKIP' "$log")"
  grep -qE '^--- FAIL' "$log" && grep -E -A9 '_test\.go:[0-9]+: *$' "$log" | cut -c1-400 | head -60
  for t in $(grep -oE '^--- FAIL: [^ ]+' "$log" | cut -d' ' -f3 | sort -u); do echo "FINAL_FAILED $t"; go -C packages/envoy test -tags testhooks -count=1 -v -timeout 600s -run "^$t\$" "$@" 2>&1 | grep -E '^ *--- (FAIL|PASS)|_test\.go:[0-9]+: |^panic' | grep -vE ': > (POST|GET|CONNECT|PUT|DELETE) |testnats: ' | cut -c1-600 | tail -n 15; done
  report "$name" "$rc"
}
mapfile -t T < <(printf '%s\n' "${D[@]}" | grep -vx ./cmd/cipherd)
tested PACKAGES "${T[@]}"
tested CIPHERD ./cmd/cipherd/
grep -E '^--- [A-Z]+: (TestHeldPersonCutsWithoutAnotherTokenRequest|TestDispatchContactBoundsDependentLogins|TestARestoredListLetsNobodyInBeforeDispatchHasAnswered|TestAConnectionFromBeforeTheFindEndsInTimeHoweverLateItsServerAnswers|TestOneLostProjectGetsNewAuthority|TestOnlyOneCopyReadsAShorterList|TestASessionHasOneListOfProjectsAtATime)|was cut [0-9]' /tmp/final-PACKAGES.log /tmp/final-CIPHERD.log | sed 's#^/tmp/final-##' | cut -c1-260
for form in 'dispatch-outage' "wave --baseline $base" "distance --baseline $base"; do
  read -r -a words <<<"$form"; d=$(mktemp -d); bash scripts/e2e/login-dispatch-follower.sh --case "${words[@]}" --compile-only --evidence-dir "$d" >"$d.log" 2>&1; rc=$?; tail -n 1 "$d.log" | cut -c1-300; report "DRIVER_${words[0]}" $rc
done
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py 2>&1 | tail -4; report JUDGE "${PIPESTATUS[0]}"
python3 -I - <<'P'
import pathlib, re
packages = re.compile(r"^NATS_MUTANT_PACKAGES=\(\n.*?^\)\n", re.M | re.S)
ours = packages.search(pathlib.Path("packages/envoy/scripts/airlock-mutants.sh").read_text())[0]
runner = pathlib.Path("wipcheck/people-rejoin-applyrunner.sh").read_text()
pathlib.Path("packages/envoy/scripts/airlock-mutants-apply.sh").write_text(packages.sub(lambda _: ours, runner))
P
bash packages/envoy/scripts/airlock-mutants-apply.sh --apply-only >/tmp/final-apply.log 2>&1; rc=$?
grep -vE '^APPLIES: ' /tmp/final-apply.log | cut -c1-400 | tail -20; echo "FINAL_APPLIES $(grep -c '^APPLIES: ' /tmp/final-apply.log) of $(git ls-files 'packages/envoy/**/testdata/mutants/*.patch' | wc -l)"; report APPLY $rc
printf 'FINAL_GO_EXIT %d\n' "$bad"; exit "$bad"
