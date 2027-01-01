#!/usr/bin/env bash
# people-rejoin-bazel.sh BASE HEAD: whether Gazelle would write another build file; every test of cmd/cipherd in CI's form on four processors, with each part's time beside its deadline; the Bazel tests of the other changed packages and the changelog; the test inventory's findings
set -uo pipefail
base=$1 head=$2 bad=0
for c in "$base" "$head"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$c"; done
report() { printf 'REJOIN_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
echo "REJOIN_BAZEL_HEAD $(git rev-parse HEAD)"; git diff --quiet "$head" HEAD -- . ':!wipcheck'; report SAME_AS_HEAD $?
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx2g)
"${B[@]}" run --jobs=6 --local_resources=cpu=6 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; rc=$?; [ $rc = 0 ] || tail -20 /tmp/gz.log | cut -c1-300; report GAZELLE $rc
git diff --stat; git diff | head -60; git diff --quiet; report BUILD_FILES_CURRENT $?
shown() { stdbuf -oL tr '\r' '\n' | grep --line-buffered -E '^\[[0-9,]+ / [0-9,]+\]|^ERROR|^FAIL|^//|Analyz|^Loading|^    (Fetch|Testing|GoCompile|GoLink)|Fetching|^INFO: (Elapsed|[0-9]+ proc|Build)|Stats over|cap [0-9]+ s' | cut -c1-260; }
C=//packages/envoy/cmd/cipherd
O=(//:changelog_fragments_test //packages/envoy/internal/login/... //packages/envoy/internal/cipher/{closer,dispatchread,ends,natscallout,oauth,oauthwire,projectaccess,sessionlist,sessionpath}:all)
form=(--config=ci --flaky_test_attempts=1 --jobs=8 --build_tests_only --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 --spawn_strategy=local --local_resources=memory=7168 --color=no --curses=no --show_progress_rate_limit=45)
for t in "$C:all" "${O[*]}"; do
  read -r -a targets <<<"$t"
  timeout -k 30 1500 "${B[@]}" build "${form[@]}" --config=test-env --config=ci-test-env --local_resources=cpu=8 "${targets[@]}" 2>&1 | tee /tmp/bb.log | shown; rc=${PIPESTATUS[0]}; [ "$rc" = 0 ] || tail -n 25 /tmp/bb.log | cut -c1-400; report TEST_BUILD "$rc"
done
"${B[@]}" query --output=xml "kind('.*_test rule', $C:all)" 2>/dev/null | python3 -I -c '
import sys,xml.etree.ElementTree as E
for r in E.fromstring(sys.stdin.buffer.read()).iter("rule"):
    t=[s.get("value") for l in r.findall("list") if l.get("name")=="tags" for s in l]
    if "manual" in t: continue
    d=[x[9:] for x in t if x.startswith("deadline:")]; s={i.get("name"):i.get("value") for i in list(r.findall("string"))+list(r.findall("int"))}
    print("REJOIN_LIMIT",r.get("name").split(":")[1],"deadline",d[0] if d else "-","timeout",s.get("timeout"),"size",s.get("size"),"shards",s.get("shard_count"))' | sort
"${B[@]}" shutdown
four=$(taskset -cp $$ | sed 's/.*: //' | tr ',' '\n' | awk -F- '{for(i=$1;i<=(NF>1?$2:$1);i++) print i}' | head -n 4 | paste -sd,); echo "REJOIN_PROCESSORS $four"
timed() { # NAME TARGET...
  local name=$1; shift
  timeout -k 30 1800 taskset -c "$four" "${B[@]}" test "${form[@]}" --local_resources=cpu=4 --test_output=errors --test_summary=detailed "$@" 2>&1 | tee /tmp/bt.log | shown; report "$name" "${PIPESTATUS[0]}"
  grep -oE '^.*; cap [0-9]+ s.*' /tmp/bt.log | cut -c1-240 | sort -u | head -40
  sed -n 's/^FAIL: .*(see \(.*\/test.log\)).*/\1/p' /tmp/bt.log | sort -u | while read -r log; do echo "REJOIN_LOG $log"; grep -nE '_test\.go:[0-9]+: |--- FAIL|^panic|deadline|cap' "$log" | grep -vE ': > (POST|GET|CONNECT|PUT|DELETE) | INFO ' | cut -c1-500 | tail -40; done
}
timed CIPHERD_PARTS "$C:all"
logs=$("${B[@]}" info --config=ci bazel-testlogs 2>/dev/null)
for x in $(find -L "$logs/packages/envoy/cmd/cipherd" -name test.xml | sort -V); do printf 'REJOIN_TIME %s %s\n' "${x#*cmd/cipherd/}" "$(grep -oE '<testsuite[^>]* time="[0-9.]+"' "$x" | grep -oE 'time="[0-9.]+"' | sort -u | paste -sd' ')"; done
for x in $(find -L "$logs/packages/envoy/cmd/cipherd" -name test.log | grep -E 'people_test|dispatch_(cut|return)_test|connection_cut|frozen|list_look' | sort); do echo "REJOIN_CASES ${x#*cmd/cipherd/}"; grep -E '^--- ' "$x"; done
"${B[@]}" shutdown
timed OTHER_TARGETS "${O[@]}"
same=$(mktemp -d)/bazel; printf '#!/bin/sh\nexec "%s" --output_user_root="%s" --host_jvm_args=-Xmx2g "$@"\n' "$(command -v bazel)" "$TMPDIR/bazel" >"$same"; chmod +x "$same"
timeout 1500 env BAZEL="$same" bash bazel/test-inventory.sh >/tmp/inventory.log 2>&1; echo "REJOIN_INVENTORY_STATUS $?"; grep -E 'cipherd|login/people|cipher/(closer|ends|dispatchread|projectaccess|sessionlist)' /tmp/inventory.log | cut -c1-400 | head -20; tail -4 /tmp/inventory.log | cut -c1-300
"${B[@]}" shutdown
printf 'REJOIN_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
