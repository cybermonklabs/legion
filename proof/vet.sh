#!/usr/bin/env bash
# What the vets of one tree report and cost with and without the change. RT_SECOND_ROOT is the base's tree; this tree has the change.
set -uo pipefail
new=$(git rev-parse --show-toplevel); old=$RT_SECOND_ROOT
work=$(mktemp -d "${RUNNER_TEMP:-/work}/copies.XXXXXX"); out=$work/out; mkdir -p "$out"
curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
bazel --output_user_root="$work/root-new" version | grep 'Build label' || { echo "RESULT Bazel does not start"; exit 1; }
echo "FACT cpus=$(nproc) cpu=$(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1) new=$(git rev-parse HEAD) old=$(git -C "$old" rev-parse HEAD) bazel=$(command -v bazel)"
arm() { [[ $1 == "$new" ]] && echo new || echo old; }
bz() { # tree command args
  local tree=$1 cmd=$2 a; a=$(arm "$tree"); shift 2
  (cd "$tree" && bazel --output_user_root="$work/root-$a" "$cmd" --config=ci "$@")
}
build() { # tree log args
  local tree=$1 log=$out/$2-$(arm "$1").log start=$SECONDS code; shift 2
  bz "$tree" build --disk_cache="$work/disk-$(arm "$tree")" --remote_download_regex='.*[.]facts$' "$@" >"$log" 2>&1; code=$?
  echo "RESULT $(basename "$log" .log) exit=$code seconds=$((SECONDS - start)) $(grep -E 'INFO: [0-9]+ process|Critical Path' "$log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -E '^ERROR|error:|nogo:' "$log" | cut -c1-400 | sort -u | head -30
}

faults=//packages/envoy/internal/lint/zz_vet/testdata/src/github.com/sjawhar/envoy/internal/faults/
add_vet() { # the arguments of a go_vet_test, added to packages/envoy in both trees
  local t; for t in "$old" "$new"; do
    { echo 'load("//bazel/go:vet.bzl", "go_vet_test")'; cat "$t/packages/envoy/BUILD.bazel"; printf '\ngo_vet_test(name = %s)\n' "$1"; } >"$out/BUILD" && cp "$out/BUILD" "$t/packages/envoy/BUILD.bazel"
  done
}
if [[ $1 == faults ]]; then
for t in "$old" "$new"; do
  # Each rule's own fixtures, in a directory of their own: a package inside a rule's testdata would leave its glob empty.
  for r in "$t"/packages/envoy/internal/lint/*/testdata/src; do n=${r%/testdata/src}; mkdir -p "${n%/*}/zz_rule_${n##*/}/testdata" && cp -r "$r" "${n%/*}/zz_rule_${n##*/}/testdata/"; done
  cp -r "$new/proof/fixture/." "$t/"; python3 "$new/proof/fixtures.py" "$t" >"$out/targets-$(arm "$t")"
done
echo "RESULT fixtures $(wc -l <"$out/targets-new") targets, same list: $(cmp -s "$out/targets-old" "$out/targets-new" && echo yes || echo no)"

add_vet '"proof_faults", size = "small", input_labels = ["'$faults'lib:lib", "'$faults'lib:t_vet"], variants = {"host": [""], "darwin_arm64": ["e2e"]}'

echo "== planted faults"
for t in "$old" "$new"; do
  build "$t" faults --keep_going --norun_validations --output_groups=nogo_fix --target_pattern_file="$out/targets-new"
  bz "$t" cquery --output=files --output_groups=nogo_fix "set($(tr '\n' ' ' <"$out/targets-new"))" 2>/dev/null | sort -u >"$out/dirs-$(arm "$t")"
  root=$(bz "$t" info execution_root 2>/dev/null)
  while read -r d; do [[ ! -s $root/$d/nogo.log ]] || grep -vE '^$|^errors found by nogo|^nogo: errors' "$root/$d/nogo.log"; done <"$out/dirs-$(arm "$t")" | sort >"$out/findings-$(arm "$t")"
done
[[ -s $out/findings-old && -s $out/findings-new ]] || { echo "RESULT no finding was read"; grep -E "^ERROR" "$out/faults-new.log" | cut -c1-1500 | tail -15; exit 1; }
python3 "$new/proof/findings.py" "$out/findings-old" "$out/findings-new" "$new/bazel/go/vet.bzl" "$new/packages/envoy/internal/lint/analyzers.bzl"
for t in "$old" "$new"; do
  a=$(arm "$t"); bz "$t" test --norun_validations --test_output=errors --disk_cache="$work/disk-$a" //packages/envoy:proof_faults >"$out/proof_faults-$a.log" 2>&1; code=$?
  python3 - "$out/proof_faults-$a.log" >"$out/test-$a" <<'P'
import collections, re, sys
variant = None; found = collections.defaultdict(set)
for line in open(sys.argv[1], errors="replace"):
    v = re.match(r"((?:host|darwin_arm64):\S*):$", line.strip()); variant = v[1] if v else variant
    m = re.search(r"/([\w.]+\.(?:go|s)):\d+(?::\d+)?: .*\((\w+)\)$", line.rstrip())
    if m: found[variant, m[1]].add(m[2])
for k in sorted(found, key=str): print("VETTEST", *k, len(found[k]), "analyzers:", *sorted(found[k]))
P
  echo "RESULT the vet test of the vet faults $a exit=$code, $(wc -l <"$out/test-$a") files with findings"; grep -E '^//packages/envoy:proof_faults' "$out/proof_faults-$a.log"
done
cat "$out/test-new"; [[ -s $out/test-new ]] || tail -20 "$out/proof_faults-new.log" | cut -c1-600
echo "RESULT the vet test prints the same findings: $([[ -s $out/test-old ]] && cmp -s "$out/test-old" "$out/test-new" && echo yes || echo no)"

fi
if [[ $1 == reach ]]; then
echo "== facts that reach a package only through another one"
for t in "$old" "$new"; do cp -r "$new/proof/fixture/." "$t/"; python3 "$new/proof/fixtures.py" "$t" >"$out/targets-$(arm "$t")"; done
far=("${faults}far:lib" "${faults}viatwo:lib" "${faults}via:lib")
far_findings() { # tree log
  local log; build "$1" "$2" --norun_validations --output_groups=nogo_fix "${far[@]}"
  log=$(bz "$1" info execution_root 2>/dev/null)/$(bz "$1" cquery --output=files --output_groups=nogo_fix "${far[0]}" 2>/dev/null | head -1)/nogo.log
  grep -o '"far [^"]*"' "$log" 2>/dev/null | sort >"$out/$2"; echo "RESULT $2: $(wc -l <"$out/$2") of 11 far faults reported: $(tr '\n' ' ' <"$out/$2")"
}
far_findings "$old" far-base; far_findings "$new" far-change
# The control: a nogo that finds the facts of direct imports alone.
decoder=$new/patches/rules_go-nogo-facts-decoder.patch; cp "$decoder" "$out/decoder"
sed -i 's/^+\treturn i\.packageCache\[path\]$/+\tif i.factMap[path] == "" { return nil }; return i.packageCache[path]/' "$decoder"; cmp -s "$decoder" "$out/decoder" && echo "RESULT the control changed nothing"
far_findings "$new" far-control; cp "$out/decoder" "$decoder"
far_findings "$new" far-again # The facts files that the checker reads are the change's again.
fi
[[ $1 == edit || $1 == reach ]] || exit 0
echo "== one edit of api"
api=//packages/envoy/internal/dispatch/api
(cd "$new" && bazel --output_user_root="$work/root-new" query --keep_going "filter(':vet_inputs\$', rdeps(//packages/envoy/..., $api:api))" 2>"$out/query.log" | sort >"$out/reached")
echo "RESULT an edit of $api reaches the vet inputs of $(wc -l <"$out/reached") packages"
[[ -s $out/reached ]] || { echo "RESULT the query found nothing"; tail -20 "$out/query.log"; exit 1; }
add_vet '"proof_reached", size = "small", input_labels = ['"$(sed 's/.*/"&",/' "$out/reached" | tr '\n' ' ')"'], variants = {"host": [""] + _VET_TAG_SETS, "darwin_arm64": _VET_TAG_SETS}'
for t in "$old" "$new"; do build "$t" warm //packages/envoy:proof_reached; done
python3 "$new/proof/facts.py" "$work"
if [[ $1 == reach ]]; then
  mkdir -p "$new/packages/envoy/internal/zzfacts" && cp "$new/proof/reach.go.txt" "$new/packages/envoy/internal/zzfacts/main.go"
  (cd "$new/packages/envoy" && go build -o "$work/reach" ./internal/zzfacts) 2>&1 | grep -v 'downloading' | tail -20
  for mode in "" unrepaired drop; do "$work/reach" "$work" $mode >"$out/reach-$mode" 2>&1; code=$?; cat "$out/reach-$mode" | cut -c1-420; echo "RESULT the checker ${mode:-on the change} exit=$code"; done
  exit 0
fi
edit() {
  case $1 in
  test) printf '\nfunc proofAdded(n int) int { return n + 1 }\n\nvar _ = proofAdded\n' >>packages/envoy/internal/dispatch/api/issue_list_stream_test.go ;;
  exported) printf '\n// ProofExported is a new exported function.\nfunc ProofExported(n int) int { return n + 1 }\n' >>"$(git ls-files 'packages/envoy/internal/dispatch/api/*.go' | grep -v _test.go | xargs grep -L '^//go:build' | head -1)" ;;
  esac
}
for e in test exported; do for t in "$old" "$new"; do
  a=$(arm "$t"); (cd "$t" && edit "$e" && git diff --stat -- packages/envoy/internal/dispatch/api | tail -1)
  build "$t" "edit-$e" --jobs=4 --local_resources=cpu=4 --profile="$out/$e-$a.gz" //packages/envoy:proof_reached
  python3 "$new/proof/steps.py" "$out/$e-$a.gz" "$e $a"
  (cd "$t" && git checkout -q -- packages/envoy/internal/dispatch/api); build "$t" "back-$e" //packages/envoy:proof_reached | grep -v 'exit=0'
done; done
