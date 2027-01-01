#!/usr/bin/env bash
# people-judge-clock.sh OLD: the control of the judge's client with its repaired test, with both texts of the error counted, with the test of commit OLD, and with two mutants that it must not take
set -uo pipefail
old=$1 P=packages/envoy/cmd/cipherd; T=$P/judge_serving_s1_test.go C=$P/controls/entry16-serving/lose-judge-client-clock.patch
control=control_entry16_serving_judge_client_clock_run
git cat-file -e "$old" 2>/dev/null || git fetch -q --depth=1 origin "$old"
if ! command -v bazel >/dev/null; then . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"; fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); keep=$(mktemp -d); cp "$T" "$keep/test.go"; cp "$C" "$keep/control.patch"; cp "$P/main.go" "$keep/main.go"; bad=0
round() { # NAME WANTED-EXIT ARGS...
  local name=$1 want=$2 got; shift 2
  "${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --flaky_test_attempts=1 --nocache_test_results --spawn_strategy=local --test_output=errors --test_summary=detailed "$@" >"$keep/$name.log" 2>&1; got=$?
  printf 'JUDGE_%s_EXIT %d WANTED %s\n' "$name" "$got" "$want"; [[ $want == any || $got == "$want" ]] || bad=1
  grep -E '^//|^ERROR|Stats over|^  +(PASSED|FAILED)|^Executed' "$keep/$name.log" | cut -c1-300 | sort | uniq -c
  grep -hoE "judge_serving_s1_test.go:[0-9]+: (the serving judge's issue|entry16|the held).*|control [^ ]*: (caught|the test|UNKNOWN).*" "$keep/$name.log" | sed -E 's/127.0.0.1:[0-9]+/ADDRESS/g;s/ended 20[^ ]*/ended TIME/;s/ [0-9.]+s after/ N after/' | sort | uniq -c | cut -c1-420
}
logs() { "${B[@]}" info --config=ci bazel-testlogs 2>/dev/null; }
round REPAIRED 0 --runs_per_test="$control@30" --runs_per_test=cipherd_judge_serving_s1_test@10 //$P:$control //$P:cipherd_judge_serving_s1_test

sed -i 's/^\t\ttext, _ := warnings\[0\]\["error"\]\.(string)$/&\n\t\tt.Logf("JUDGE_TEXT %q", text)/' "$T"; git diff --stat -- "$T"
round COUNTED 0 --runs_per_test="$control@30" //$P:$control
said=$(find -L "$(logs)" -path "*$control*" -name test.log -exec grep -hoE 'JUDGE_TEXT .*' {} +)
printf 'JUDGE_TEXTS with the word: %d, without it: %d\n' "$(grep -c 'Client\.Timeout' <<<"$said")" "$(grep -vc 'Client\.Timeout' <<<"$said")"; sed -E 's/127.0.0.1:[0-9]+/ADDRESS/g' <<<"$said" | sort | uniq -c | cut -c1-300

git show "$old:$T" >"$T"
round OLD any --runs_per_test="$control@30" //$P:$control
cp "$keep/test.go" "$T"

mutant() { # NAME GO-STATEMENTS GO-DECLARATIONS
  sed -i "s/^\(\tdispatch, err := judgeDispatch(.*\), apiClock)\$/\1, nil)\n\tif dispatch.reader != nil {\n\t\t$2\n\t}/" "$P/main.go"; printf '%b' "$3" >>"$P/main.go"
  git diff -- "$P/main.go" | grep -vE '^(diff|index) ' >"$C"; cp "$keep/main.go" "$P/main.go"; sed -n '/^[+-]/p' "$C"
  round "$1" 3 //$P:$control; cp "$keep/control.patch" "$C"
}
mutant NO_CLOCK 'dispatch.reader.HTTP.Timeout = 0' ''
mutant CUT_BY_NO_CLOCK 'dispatch.reader.HTTP.Timeout, dispatch.reader.HTTP.Transport = 0, cutAfterFive{dispatch.reader.HTTP.Transport}' '\ntype cutAfterFive struct{ base http.RoundTripper }\n\nfunc (c cutAfterFive) RoundTrip(r *http.Request) (*http.Response, error) {\n\tctx, stop := context.WithCancel(r.Context())\n\ttime.AfterFunc(5*time.Second, stop)\n\treturn c.base.RoundTrip(r.WithContext(ctx))\n}\n'
git diff --stat; "${B[@]}" shutdown; printf 'JUDGE_ALL_EXIT %d\n' "$bad"; exit "$bad"
