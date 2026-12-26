#!/usr/bin/env bash
# tests/new-run-judge-test.sh [tools dir]: c-shaped's split judge in a run that new-run.sh of <tools
# dir> (default: this script's parent) makes from params-frozen.conf, with CSHAPED_HARNESS a commit of
# a repository made here whose packages/envoy/loadtest is one small program (REPO_GIT):
#   built     run.conf names LOADGEN, an absolute path under the run, and it is that commit's program,
#             in the environment submitter.sh gives an analyzer (run.conf read under set -a);
#   broken    a harness commit that does not compile stops new-run.sh, naming the commit;
#   given     a LOADGEN of the caller's is taken as it is, and nothing is built;
#   smoke     a smoke's run.conf names none.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
unset LOADGEN
export COPY_BUCKET=example-frozen-bucket
R=$T/repo
g() { /usr/bin/git -C "$R" -c user.name=t -c user.email=t "$@"; }
mkdir -p "$R/packages/envoy/loadtest"
g init -q
printf 'module example.com/envoy\n\ngo 1.24\n' > "$R/packages/envoy/go.mod"
printf 'package main\n\nfunc main() { println("the judge of the harness commit") }\n' > "$R/packages/envoy/loadtest/main.go"
g add -A && g commit -qm good
good=$(g rev-parse HEAD)
printf 'package main\n\nfunc main() { undefined() }\n' > "$R/packages/envoy/loadtest/main.go"
g commit -qam bad
bad=$(g rev-parse HEAD)
params() { # params <harness commit>: the frozen params at it, with a head
  { cat "$tools/params-frozen.conf"; printf 'HEAD=%040d\nCSHAPED_HARNESS=%s\n' 0 "$1"; } > "$T/params.conf"
}
new_run() { REPO_GIT=$R/.git bash "$tools/new-run.sh" "$@" > "$T/new-run.out" 2>&1; }
loadgen_of() { (export FROZEN=$tools && set -a && . "$1/run.conf" && bash -c 'echo "${LOADGEN:-}"'); }

params "$good"
new_run "$T/built" "$T/params.conf" || f "built: new-run.sh fails: $(tail -1 "$T/new-run.out")"
judge=$(loadgen_of "$T/built")
[[ $judge == "$T"/built/bin/* ]] && [ "$("$judge" 2>&1)" = "the judge of the harness commit" ] || f "built: LOADGEN is '$judge', which says '$("$judge" 2>&1 | head -1)'"
params "$bad"
new_run "$T/broken" "$T/params.conf" && f "broken: new-run.sh takes a harness whose judge does not build"
grep -q "split judge does not build at CSHAPED_HARNESS $bad" "$T/new-run.out" || f "broken: it says $(tail -1 "$T/new-run.out")"
LOADGEN=/bin/true new_run "$T/given" "$T/params.conf" || f "given: new-run.sh fails: $(tail -1 "$T/new-run.out")"
[ "$(loadgen_of "$T/given")" = /bin/true ] && [ ! -e "$T/given/bin" ] || f "given: LOADGEN is '$(loadgen_of "$T/given")'"
new_run "$T/smoke" "$T/params.conf" --smoke || f "smoke: new-run.sh fails: $(tail -1 "$T/new-run.out")"
[ -z "$(loadgen_of "$T/smoke")" ] || f "smoke: LOADGEN is '$(loadgen_of "$T/smoke")'"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS new-run-judge-test: built, broken, given, smoke"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
