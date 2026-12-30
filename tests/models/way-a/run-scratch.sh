#!/usr/bin/env bash
# Scratch runner: typecheck, literal cases, planted faults, then short searches. Never merged.
set -uo pipefail
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/quint.XXXXXX")
get() { curl -fsSL --retry 3 --max-time 180 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
get https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 "$work/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
get https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz "$work/ev.tgz" 774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51
chmod +x "$work/quint"
export QUINT_HOME="$work/home"
mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" && tar -xzf "$work/ev.tgz" -C "$QUINT_HOME/rust-evaluator-v0.8.0" || exit 70
export q="$work/quint" work d=tests/models/way-a
m=$d/way_a.qnt; rc=0
sha256sum "$m" "$d"/*.tsv 2>/dev/null
"$q" --version

# step NAME COMMAND...: the whole log stays in $work/NAME.log, and its head goes out.
step() { local name=$1; shift; local t=$SECONDS; echo "=== $name"; "$@" > "$work/$name.log" 2>&1; local e=$?; cut -c1-600 "$work/$name.log" | head -${HEAD:-400}; echo "=== $name exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$work/$name.log")"; return $e; }
# variant NAME SED FILE: a copy in which the edit changes exactly one line.
variant() { mkdir -p "$work/v/$1" && sed "$2" "$3" > "$work/v/$1/way_a.qnt"; [ "$(diff "$3" "$work/v/$1/way_a.qnt" | grep -c '^>')" = 1 ] || { echo "variant $1 changed another number of lines"; return 1; }; }
export -f variant
fault() { variant "$1" "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$1\"/" "$2"; }
export -f fault
# one FILE MODULE NAMES-REGEX: passed and failed runs by name, in one line each.
# The runner gives the output out only at the end, so each command has a limit below the job's own.
export LIMIT=${LIMIT:-1500}
one() { timeout -k 10 "$LIMIT" "$q" test "$1" --main "$2" --match "$3" --seed 0x91 --max-samples "${N:-1}" 2>&1 || { local e=$?; [ $e -lt 124 ] || echo "STOPPED after $LIMIT seconds"; return $e; }; }
export -f one

# Each line of a table: fault, run, "red" or "green", module. The run must be red or green on the fault's copy.
# One call takes all runs of a fault and module, since each call reads and checks the whole file again.
group() {
  IFS=$'\t' read -r f mod <<< "$1"
  fault "$f" "$M" || { echo "BAD $f no copy"; return; }
  rows=$(awk -F'\t' -v f="$f" -v m="$mod" '$1 == f && ($4 == "" ? "wayAReadService" : $4) == m {print $2 "\t" $3}' "$R")
  out=$(one "$work/v/$f/way_a.qnt" "$mod" "^($(cut -f1 <<< "$rows" | paste -sd '|'))\$")
  while IFS=$'\t' read -r run want; do
    if grep -qE "^ *[0-9]+\) $run failed" <<< "$out"; then got=red
    elif grep -qE "ok $run passed" <<< "$out"; then got=green
    else got=none; fi
    [ "$got" = "$want" ] && echo "OK $f $run $got" || echo "WRONG $f $run want=$want got=$got"
  done <<< "$rows"
  grep -oE '(QNT[0-9]+).{0,110}' <<< "$out" | sort | uniq -c | sed "s/^/ERRORS $f /" | head -4
}
export -f group
table() { export M=$1 R=$2; awk -F'\t' '{print $1 "\t" ($4 == "" ? "wayAReadService" : $4)}' "$2" | sort -u | xargs -d '\n' -P "${P:-6}" -I{} bash -c 'group "$1"' _ {} > "$work/table.out" 2>&1; sort "$work/table.out"; echo "rows=$(wc -l < "$2") ok=$(grep -c '^OK' "$work/table.out") wrong=$(grep -cE '^(WRONG|BAD)' "$work/table.out")"; [ "$(grep -c '^OK' "$work/table.out")" = "$(wc -l < "$2")" ]; }

rig() { # FILE: the other modules' literal cases
  local bad=0 mod
  for mod in $(awk '/^module /{m=$2} /^ +run /{print m}' "$1" | uniq | grep -vE 'wayAReadService|wayATiny'); do
    echo "--- $mod"; one "$1" "$mod" '(CaseTest|Case(Behind|Row|Stays|Rec))$' || bad=1
  done; return $bad; }
tiny() { # FILE: cases that need one session
  local bad=0 mod; variant one 's/^  pure val SESSIONS = Set("s1", "s2")$/  pure val SESSIONS = Set("s1")/' "$1" || return 1
  for mod in wayATinyLossRuns wayATinyLostRuns; do echo "--- $mod"; one "$work/v/one/way_a.qnt" $mod 'CaseTest$' || bad=1; done; return $bad; }
single() { # FILE: cases of the two modes of single writes
  local bad=0 mode
  for mode in single single-own; do variant $mode "s/^  pure val MODE = \"batch\"\$/  pure val MODE = \"$mode\"/" "$1" || return 1
    echo "--- $mode"; one "$work/v/$mode/way_a.qnt" wayARuns 'CaseSingle$' || bad=1; done; return $bad; }
search() { local main=$1 inv=$2; shift 2; timeout -k 10 "$LIMIT" "$q" run "$m" --main "$main" --invariant "$inv" --max-steps "${STEPS:-40}" --max-samples "${SAMPLES:-10000}" --seed "${SEED:-0x91}" "$@"; }

step typecheck timeout -k 10 "$LIMIT" "$q" typecheck "$m" || exit 1
new='^rs(SignInPresenceFirst|SignInStored|SignInChangedNoPresence|LateSignInAfterEnd|ListBetweenPresence|PresenceNotConfirmed|EndNotRenewed)CaseTest$'
seen=(--witnesses 'rsg.signed != Set()' 'log.first.to(log.last).exists(q => rsOwnEnd(ent(q)))' 'rsg.signed.exists(x => rs.presence.keys().exists(s => rs.presence.get(s) == x._1 and rs.last.request.requestId == x._1 and Set("changed", "no_list").contains(rs.last.answer.status)))')
for want in "$@"; do
  [ $SECONDS -lt "${TOTAL:-5400}" ] || { echo "=== $want exit=not-started seconds=0"; rc=1; continue; }
  case $want in
    new) step new one "$m" wayAReadService "$new" || rc=1 ;;
    cases) step cases one "$m" wayAReadService '^rs.*CaseTest$' || rc=1 ;;
    rig) step rig rig "$m" || rc=1; step tiny tiny "$m" || rc=1; step single single "$m" || rc=1 ;;
    rigbase) step rigbase rig $d/base.qnt; step tinybase tiny $d/base.qnt; step singlebase single $d/base.qnt ;;
    controls) step controls one "$m" wayAReadService '^rs(ListBeforePresence|PresenceAtEachStart|PresenceWithdrawn|UnconfirmedPresence|OwnEndRenewed)FaultControl$' ;;
    faults) step faults table "$m" $d/faults-new.tsv || rc=1 ;;
    oldfaults) step oldfaults table "$m" $d/faults-old.tsv || rc=1 ;;
    list) step list search wayAListSim checks "${seen[@]}" || rc=1 ;;
    service) step service search wayAReadServiceSim checks "${seen[@]}" || rc=1 ;;
    joined) step joined search wayASim wayAChecks || rc=1 ;;
    *) step extra-"${want%%=*}" bash -c "${want#*=}" || rc=1 ;;
  esac
done
exit $rc
