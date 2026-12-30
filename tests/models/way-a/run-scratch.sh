#!/usr/bin/env bash
# Scratch runner: typecheck, literal cases, then short searches. Never merged.
set -uo pipefail
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/quint.XXXXXX")
get() { curl -fsSL --retry 3 --max-time 180 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
get https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 "$work/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
get https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz "$work/ev.tgz" 774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51
chmod +x "$work/quint"
export QUINT_HOME="$work/home"
mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" && tar -xzf "$work/ev.tgz" -C "$QUINT_HOME/rust-evaluator-v0.8.0" || exit 70
ls -R "$QUINT_HOME" | head -20
q="$work/quint"; m=tests/models/way-a/way_a.qnt; rc=0
step() { local name=$1; shift; local t=$SECONDS; echo "=== $name"; "$@" > "$work/$name.log" 2>&1; local e=$?; cut -c1-600 "$work/$name.log" | head -400; echo "=== $name exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$work/$name.log")"; return $e; }
"$q" --version
step typecheck "$q" typecheck "$m" || exit 1
for want in "$@"; do
  case $want in
    cases) step cases "$q" test "$m" --main wayAReadService --match '^rs.*CaseTest$' || rc=1 ;;
    all) step all "$q" test "$m" --main wayAReadService || rc=1 ;;
    list) step list "$q" run "$m" --main wayAListSim --invariant checks --max-steps 40 --max-samples 10000 --seed 0x91 || rc=1 ;;
    service) step service "$q" run "$m" --main wayAReadServiceSim --invariant checks --max-steps 40 --max-samples 10000 --seed 0x91 || rc=1 ;;
    joined) step joined "$q" run "$m" --main wayASim --invariant wayAChecks --max-steps 40 --max-samples 10000 --seed 0x91 || rc=1 ;;
  esac
done
exit $rc
