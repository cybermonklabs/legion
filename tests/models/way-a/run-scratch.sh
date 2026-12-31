#!/usr/bin/env bash
# Scratch runner: typecheck, literal cases, planted faults, then short searches. Never merged.
set -uo pipefail
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/quint.XXXXXX")
get() { curl -fsSL --retry 3 --max-time 180 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
get https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 "$work/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
get https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz "$work/ev.tgz" 774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51
chmod +x "$work/quint"
export QUINT_HOME="$work/home" DENO_V8_FLAGS=--max-old-space-size=${HEAP:-8000}
mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" && tar -xzf "$work/ev.tgz" -C "$QUINT_HOME/rust-evaluator-v0.8.0" || exit 70
export q="$work/quint" work d=tests/models/way-a
m=$d/way_a.qnt; rc=0
sha256sum "$m" "$d"/*.tsv 2>/dev/null
"$q" --version

# step NAME COMMAND...: the whole log stays in $work/NAME.log, and its head goes out.
step() { local name=$1; shift; local t=$SECONDS; echo "=== $name"; "$@" > "$work/$name.log" 2>&1; local e=$?; cut -c1-600 "$work/$name.log" | head -${HEAD:-6000}; echo "=== $name exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$work/$name.log")"; return $e; }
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

# Work items are lines "FILE<tab>MODULE<tab>TAG<tab>name|name|...". Many runs in one call exhaust the checker's
# memory, and each call reads and checks the whole file again, so a call takes a few names.
item() {
  IFS=$'\t' read -r file mod tag names <<< "$1"
  local out t=$SECONDS; out=$(one "$file" "$mod" "^($names)\$"); local e=$?
  printf '%s\n' "$out" > "$(mktemp "$work/out/$tag.$mod.XXXXXX")"
  tr '|' '\n' <<< "$names" | while read -r run; do
    if grep -qE "^ *[0-9]+\) $run failed" <<< "$out"; then echo "$tag $mod $run red"
    elif grep -qE "ok $run passed" <<< "$out"; then echo "$tag $mod $run green"
    else echo "$tag $mod $run none"; fi
  done
  echo "# $tag $mod exit=$e seconds=$((SECONDS-t))"
}
export -f item
mkdir -p "$work/out"
# items FILE TAG MODULE REGEX: the runs of a module by name, in groups.
items() { awk -v m="$3" -v re="$4" '/^module /{on = ($2 == m)} on && /^ +run /{sub(/=.*/, "", $2); sub(/\(.*/, "", $2); if ($2 ~ re) print $2}' "$1" |
  xargs -n "${B:-20}" | while read -r l; do printf '%s\t%s\t%s\t%s\n' "$1" "$3" "$2" "${l// /|}"; done; }
work_off() { xargs -d '\n' -P "${P:-6}" -I{} bash -c 'item "$1"' _ {}; }
# The errors of the failed runs of a tag.
why() { cat "$work"/out/"$1".* 2>/dev/null | awk '/^ +[0-9]+ (passing|failed)/{next} /^ +[0-9]+\) .*:$/{on = 1} on' | head -"${WHY:-160}"; }

all_green() { # TAG, items on stdin: each run must pass
  work_off > "$work/$1.got" 2>&1; sort "$work/$1.got"
  echo "$1: green=$(grep -c ' green$' "$work/$1.got") red=$(grep -c ' red$' "$work/$1.got") none=$(grep -c ' none$' "$work/$1.got")"
  grep -qE ' (red|none)$' "$work/$1.got" && { why "$1"; return 1; }; return 0; }
export -f items work_off why all_green
items_green() { items "$m" "$1" wayAReadService "$2" | all_green "$1"; }
# The controls of the faults: with no fault planted, each has to fail.
formred() { items "$m" "$1" wayAReadService "$2" | work_off > "$work/$1.got" 2>&1; sort "$work/$1.got"; ! grep -qE ' (green|none)$' "$work/$1.got"; }
cases() { items "$m" cases wayAReadService '^rs.*CaseTest$' | all_green cases; }
rig() { # FILE TAG: the literal cases of the other modules, then those of one session and of the single writes
  local mod mode
  { for mod in $(awk '/^module /{m=$2} /^ +run /{print m}' "$1" | uniq | grep -vE 'wayAReadService|wayATiny'); do items "$1" "$2" "$mod" '(CaseTest|Case(Behind|Row|Stays|Rec))$'; done
    variant "$2-one" 's/^  pure val SESSIONS = Set("s1", "s2")$/  pure val SESSIONS = Set("s1")/' "$1" >&2 &&
      for mod in wayATinyLossRuns wayATinyLostRuns; do items "$work/v/$2-one/way_a.qnt" "$2" $mod 'CaseTest$'; done
    for mode in single single-own; do variant "$2-$mode" "s/^  pure val MODE = \"batch\"\$/  pure val MODE = \"$mode\"/" "$1" >&2 &&
      items "$work/v/$2-$mode/way_a.qnt" "$2.$mode" wayARuns 'CaseSingle$'; done; } | all_green "$2"; }
# Each line of a table: fault, run, "red" or "green", module. The run must be red or green on the fault's copy.
table() { # FILE TABLE
  local f mod; cut -f1 "$2" | sort -u | while read -r f; do fault "$f" "$1" || echo "BAD $f no copy"; done
  awk -F'\t' '{k = $1 "\t" ($4 == "" ? "wayAReadService" : $4); a[k] = a[k] (a[k] == "" ? "" : "|") $2} END {for (k in a) print k "\t" a[k]}' "$2" | sort |
    while IFS=$'\t' read -r f mod names; do printf '%s\t%s\t%s\t%s\n' "$work/v/$f/way_a.qnt" "$mod" "$f" "$names"; done | work_off > "$work/table.got" 2>&1
  awk -F'\t' 'NR == FNR {split($0, g, " "); got[g[1], g[3]] = g[4]; next} {v = got[$1, $2]; w = v == $3; print (w ? "OK" : "WRONG"), $1, $2, "want=" $3, "got=" v; n += w; bad += !w} END {print "rows=" n + bad, "ok=" n, "wrong=" bad; exit bad > 0}' "$work/table.got" "$2"; }
# The form of two files, and that form with three sessions. The faulty copies are of the core file.
split_form() { mkdir -p "$1" && cp $d/split-core.qnt "$1/way_a.qnt" && cp $d/split-read.qnt "$1/way_a_read_service.qnt"; }
splitform() { split_form "$work/split" && timeout -k 10 "$LIMIT" "$q" typecheck "$work/split/way_a.qnt" && timeout -k 10 "$LIMIT" "$q" typecheck "$work/split/way_a_read_service.qnt" &&
  items "$work/split/way_a_read_service.qnt" splitnew wayAReadService "$new" | all_green splitnew; }
three() {
  local t=$work/three f n run want got bad=0
  split_form "$t" && cp $d/way_a_chain_runs.qnt "$t/" && variant three-core 's/^  pure val SESSIONS = Set("s1", "s2")$/  pure val SESSIONS = Set("s1", "s2", "s3")/' "$t/way_a.qnt" && cp "$work/v/three-core/way_a.qnt" "$t/way_a.qnt" || return 1
  timeout -k 10 "$LIMIT" "$q" typecheck "$t/way_a_chain_runs.qnt" || return 1
  items "$t/way_a_chain_runs.qnt" three wayAChainRuns 'CaseTest$' | all_green three || bad=1
  for f in $(cut -f1 $d/faults-three.tsv | sort -u); do
    fault "$f" "$t/way_a.qnt" && cp "$t"/way_a_*.qnt "$work/v/$f/" || { bad=1; continue; }
    printf '%s\t%s\t%s\t%s\n' "$work/v/$f/way_a_chain_runs.qnt" wayAChainRuns "$f" "$(awk -F'\t' -v f="$f" '$1 == f {print $2}' $d/faults-three.tsv | paste -sd '|')"
  done | work_off > "$work/three-faults.got"
  sort "$work/three-faults.got"
  while IFS=$'\t' read -r f run want; do grep -q "^$f wayAChainRuns $run $want\$" "$work/three-faults.got" && echo "OK $f $run $want" || { echo "WRONG $f $run want=$want"; bad=1; }; done < $d/faults-three.tsv
  return $bad; }
# search MAIN STEPS SAMPLES SEED TRACE INVARIANTS...: the text of the run without its trace, which goes to TRACE.
search() { local main=$1 steps=$2 samples=$3 seed=$4 itf=$5; shift 5
  timeout -k 10 "$LIMIT" "$q" run "${file:-$m}" --main "$main" --invariants "$@" --witnesses $seen --max-steps "$steps" --max-samples "$samples" --seed "$seed" --mbt --out-itf "$itf" --verbosity 2 > "$itf.txt" 2>&1; }
export -f search
conjuncts() { awk -v v="$1" '$0 ~ "^  val " v ": bool" {on = 1; sub(/.*bool = */, "")} on && /^ *(val|\/\/)|^$/ {on = 0} on' "$m" | grep -oE '\w+' | grep -vx and; }
export m; core="AtLeastOnce $(conjuncts wayAOtherChecks)"; listcore=${core/AtLeastOnce/AtLeastOnceButHidden}; reader="$(conjuncts rsListChecks) $(conjuncts rsReaderChecks) $(conjuncts rsChecks | grep -vE '^rs')"
# The new steps, each counted by the samples that reached it.
export seen="presenceSeen presenceUnheardSeen presenceBesideSeen ownEndSeen ownEndDueSeen newerCountsSeen oldAnswerSeen noteAfterRestoreSeen openStartSeen beganNewSeen noGapDueSeen placeSignSeen lossDealtSeen lossDealtPageSeen lossHiddenSeen"
# peel MAIN INVARIANTS...: finds each invariant that some trace breaks. A broken one leaves the list, and the search goes on.
peel() { local main=$1 n bad t; shift; local left=" $* "
  for n in $(seq 1 "${PEEL:-10}"); do t=$SECONDS
    search "$main" "${STEPS:-40}" "${SAMPLES:-10000}" "${SEED:-0x91}" "$work/$main.${SEED:-0x91}.$n.itf.json" $left; e=$?
    if [ $e = 0 ]; then echo "$main round $n: no violation, seconds=$((SECONDS-t))"; grep -E '[Ww]itness|Seen|violation|[Tt]race length|seed' "$work/$main.${SEED:-0x91}.$n.itf.json.txt" | grep -v 'firstSeen:\|recordsSeen:' | cut -c1-300; tail -4 "$work/$main.${SEED:-0x91}.$n.itf.json.txt"; return 0; fi
    # The trace may name an invariant nowhere, so what follows the last state tells the broken ones.
    bad=$(tac "$work/$main.${SEED:-0x91}.$n.itf.json.txt" | awk '/^\[State/{exit} 1' | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$left" | grep .)")
    echo "$main round $n: exit=$e broken: $(tr '\n' ' ' <<< "$bad") states=$(grep -c '^\[State' "$work/$main.${SEED:-0x91}.$n.itf.json.txt") seconds=$((SECONDS-t))"
    grep -vE '^ *$' "$work/$main.${SEED:-0x91}.$n.itf.json.txt" | tail -8 | cut -c1-200
    [ -n "$bad" ] || return 1
    for b in $bad; do echo "$main $b" >> "$work/broken"; left=${left/ $b / }; done
  done; return 1; }
export -f peel
# short MAIN INVARIANT: a short trace that breaks it, as its changes.
short() { local steps; for steps in ${SHORT:-5 7 9 11 13 16 20 25 30 40}; do
    search "$1" "$steps" "${SHORTSAMPLES:-20000}" 0x77 "$work/short.$1.$2.itf.json" "$2" && continue
    { echo "##### $1 $2: broken within $steps steps"; node $d/itf.cjs "$work/short.$1.$2.itf.json" "${WIDTH:-260}"; } > "$work/brief.$1.$2"; return; done
  echo "##### $1 $2: no short trace" > "$work/brief.$1.$2"; }
export -f short
peels() { rm -f "$work/broken"; local x p=()
  for x in "$@"; do case $x in joined) peel wayASim $core;; list) peel wayAListSim $listcore $reader;; service) peel wayAReadServiceSim $core $reader;; esac > "$work/peel.$x" 2>&1 & p+=($!); done
  wait "${p[@]}"; for x in "$@"; do cat "$work/peel.$x"; done
  [ -s "$work/broken" ] || return 0
  sort -u "$work/broken" | xargs -P "${P:-6}" -L 1 bash -c 'short "$@"' _; cat "$work"/brief.* | head -"${TRACE:-4000}"; return 1; }

# The search that stays near the calls of `list`, with both seeds.
near() { export file=$d/way_a_near.qnt; "$q" typecheck "$file" || return 1; rm -f "$work/broken"; local s p=()
  for s in 0x91 0x5e1707; do SEED=$s peel wayAListNear $listcore $reader > "$work/near.$s" 2>&1 & p+=($!); done; wait "${p[@]}"
  cat "$work"/near.0x91 "$work"/near.0x5e1707; [ -s "$work/broken" ] || return 0
  sort -u "$work/broken" | xargs -P "${P:-6}" -L 1 bash -c 'short "$@"' _; cat "$work"/brief.* | head -"${TRACE:-4000}"; return 1; }

# The read service's own profiles once more, with every rule, and `AtLeastOnce` only for the numbers below a loss.
below() { export file=$d/way_a_service.qnt; "$q" typecheck "$file" || return 1; rm -f "$work/broken"; local s p=()
  for s in 0x91 0x5e1707 0xc0ffee; do SEED=$s seen="$seen aboveLossSeen" peel wayAServiceBelowLoss ${core/AtLeastOnce/AtLeastOnceBelowLoss} $reader > "$work/below.$s" 2>&1 & p+=($!); done; wait "${p[@]}"
  cat "$work"/below.0x91 "$work"/below.0x5e1707 "$work"/below.0xc0ffee; [ -s "$work/broken" ] || return 0
  sort -u "$work/broken" | xargs -P "${P:-6}" -L 1 bash -c 'short "$@"' _; cat "$work"/brief.* | head -"${TRACE:-4000}"; return 1; }

# The planted faults of the shared part. A fault is caught where its run fails on the form and passes on the copy, in one
# of the modes of its row.
copy_of() { local f=$1 mode=$2 sess=$3 n="$1.$2.$3" x="$m"
  if [ "$f" != none ]; then variant "$n-f" "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$f\"/" "$x" || return 1; x="$work/v/$n-f/way_a.qnt"; fi
  if [ "$mode" != batch ]; then variant "$n-m" "s/^  pure val MODE = \"batch\"\$/  pure val MODE = \"$mode\"/" "$x" || return 1; x="$work/v/$n-m/way_a.qnt"; fi
  if [ "$sess" = one ]; then variant "$n-s" 's/^  pure val SESSIONS = Set("s1", "s2")$/  pure val SESSIONS = Set("s1")/' "$x" || return 1; x="$work/v/$n-s/way_a.qnt"; fi
  echo "$x"; }
export -f copy_of
basefaults() { local f mod mode names
  awk -F'\t' '{n = split($4, ms, ","); for (i = 1; i <= n; i++) {k = $1 "\t" $3 "\t" ms[i]; a[k] = a[k] (a[k] == "" ? "" : "|") $2; b = $3 "\t" ms[i]; if (!((b, $2) in s)) {s[b, $2] = 1; c[b]++; g = "none\t" b "\t" int((c[b] - 1) / 15); d[g] = d[g] (d[g] == "" ? "" : "|") $2}}}
    END {for (k in a) print k "\t" a[k]; for (g in d) {split(g, p, "\t"); print p[1] "\t" p[2] "\t" p[3] "\t" d[g]}}' $d/base-rows.tsv | sort |
    while IFS=$'\t' read -r f mod mode names; do x=$(copy_of "$f" "$mode" two) || { echo "BAD $f" >&2; continue; }; printf '%s\t%s\t%s\t%s\n' "$x" "$mod" "$f.$mode" "$names"; done | P=8 work_off > "$work/base.got"
  awk -F'\t' 'NR == FNR {split($0, g, " "); got[g[1], g[2], g[3]] = g[4]; next} {n = split($4, ms, ","); for (i = 1; i <= n; i++) {o = got["none." ms[i], $3, $2]; v = got[$1 "." ms[i], $3, $2]; w = o == "red" && v == "green"; print (w ? "CAUGHT" : "NOT"), $1, $2, $3, ms[i], "form=" o, "copy=" v; all[$1] = 1; if (w) c[$1] = 1}}
    END {for (f in all) {t++; if (f in c) k++; else print "UNCAUGHT", f}; print "faults=" t, "caught=" k; exit k < t}' "$work/base.got" $d/base-rows.tsv; }
sim_one() { local f main init mode sess inv x t=$SECONDS out e bad; IFS=$'\t' read -r f main init mode sess inv less <<< "$1"
  # A directory for each row: rows with one fault and one mode would write the same file at once.
  x=$(work="$work/simcopy/$f.$main.$init.$mode"; mkdir -p "$work"; copy_of "$f" "$mode" "$sess") || { echo "BAD $f $main $init $mode"; return; }
  case $inv in core) inv=$corenames;; paths) inv="AtLeastOnceP DirectMailPrivate";; marks) inv="MarkedNotFrozenWithMail MarkedWokenForMail NothingMeansHandled";; stranded) inv=NoStranded;; variant) inv="VP1 VP2 VP3";; esac
  # A rule that the form breaks itself hides each later one, so a row can leave it out.
  [ -z "$less" ] || { inv=" $inv "; local z; for z in ${less//,/ }; do [[ $inv == *" $z "* ]] || { echo "BAD $f $main has no $z"; return; }; inv=${inv/ $z / }; done; }
  out="$work/sim.$f.$main.$init.$mode"
  timeout -k 10 "$LIMIT" "$q" run "$x" --main "$main" --init "$init" --invariants $inv --max-samples "${BASESAMPLES:-20000}" --max-steps 60 --seed 0x51a7 --verbosity 2 > "$out" 2>&1; e=$?
  bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$inv" | grep .)" | tr '\n' ' ')
  [ $e = 0 ] && bad=""
  echo "SIM${less:+LESS} $f $main $init $mode $sess ${less:+without=$less }exit=$e broken=[$bad] seconds=$((SECONDS-t))"; [ $e -gt 1 ] && tail -3 "$out" | cut -c1-200; return 0; }
export -f sim_one
basesims() { export corenames="$(echo $core)"; xargs -d '\n' -P 7 -I{} bash -c 'sim_one "$1"' _ {} < $d/base-sims.tsv | sort; }
# The two searches of the form that a run had no copy for, and those that end at a rule which the form breaks, without it.
simform() { export corenames="$(echo $core)"
  { grep -P '^none\twayASim\tinit(TwoOwners|LogRestore)\tsingle-own\t' $d/base-sims.tsv
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' none wayATinyLossTlc init single-own one core GapEntryFirst list-before-place wayATinyLossTlc init single-own one core GapEntryFirst \
      none wayATinyTlc init batch one core NoRepeat none wayAMarksSim initLongStop single-own two marks MarkedNotFrozenWithMail; } | xargs -d '\n' -P 6 -I{} bash -c 'sim_one "$1"' _ {} | sort | tee "$work/simform.out"; [ "$(grep -c '^SIM' "$work/simform.out")" = 6 ]; }


# The files of the shared part's author start from the mode "single-own"; the copies change the mode from "batch".
sed -i 's/^  pure val MODE = "single-own"$/  pure val MODE = "batch"/' $d/base.qnt $d/working.qnt
# The literal probes of a lost end, on three sources, and those of the case and the control.
probes() { local x src prof bad=0
  for x in way_a:listLoss way_a:cutCases v43:listLoss working:cutCases; do src=${x%:*}; prof=${x#*:}
    sed "s/SOURCE/$src/; s/PROFILE/$prof/" $d/probe40.qnt > "$d/probe-$src-$prof.qnt"
    echo "## $src $prof"; one "$d/probe-$src-$prof.qnt" lossProbes '^p[0-9]' | cut -c1-300 | head -70 || bad=1; done
  echo "## cases"; one $d/probe40b.qnt caseProbes '^c[125]' | cut -c1-300 | head -60
  local x; x=$(copy_of restored-mailbox-id-kept batch two) || return 1; sed "s#./way_a#${x%.qnt}#" $d/probe40b.qnt > "$work/p40b.qnt"
  echo "## control on its fault"; one "$work/p40b.qnt" caseProbes '^c[34]' | cut -c1-300 | head -60; return $bad; }
# One rule alone from one profile, by several seeds: how soon it breaks, and the shortest trace of each seed.
alone_one() { local src main init inv seed out steps; IFS=: read -r src main init inv seed <<< "$1"; out="$work/alone.$src.$main.$seed"
  timeout -k 10 "$LIMIT" "$q" run "$d/$src.qnt" --main "$main" --init "$init" --invariants "$inv" --max-steps 40 --max-samples 10000 --seed "$seed" --witnesses lostEndSignSeen --verbosity 1 > "$out" 2>&1; local e=$?
  echo "ALONE $src $main $init $inv seed=$seed steps=40 exit=$e $(grep -oE 'out of [0-9]+ explored' "$out" | head -1) signs: $(grep -oE 'lostEndSignSeen.*' "$out" | head -1 | cut -c1-120)"
  [ "$src" != v43 ] || return 0
  for steps in 7 9 11 13 16 20 25; do
    timeout -k 10 "$LIMIT" "$q" run "$d/$src.qnt" --main "$main" --init "$init" --invariants "$inv" --max-steps "$steps" --max-samples 20000 --seed "$seed" --mbt --out-itf "$out.itf.json" --verbosity 1 > "$out.short" 2>&1 && continue
    echo "SHORT $src $inv seed=$seed breaks within $steps steps"; { echo "##### seed=$seed steps=$steps"; node $d/itf.cjs "$out.itf.json" 200 | grep -vE 'log\.ents\[[0-9]+\]\.(before|built|count|ended|firstWrite|fw|gen|ofSeq|ofWrite|ro|sees|since|stay|topics|write):'; } > "$out.brief"; return 0; done
  echo "SHORT $src $inv seed=$seed no break within 25 steps"; }
export -f alone_one
alone() { local s src; for src in way_a v43; do for s in 0xa1 0xa2 0xa3 0xa4 0xa5 0xa6; do echo "$src:wayAListSim:initProfile(\"listLoss\"):AtLeastOnce:$s"; done; done |
  xargs -d '\n' -P "${P:-6}" -I{} bash -c 'alone_one "$1"' _ {} | sort; cat "$work"/alone.*.brief 2>/dev/null | head -700; }
# The repair of the look by who leads the log. lead_copy LEAD_LOOK LOSS_ONLY_WITH_LEAD_CHANGE MODE: a copy with these.
lead_copy() { local n="lead-$1-$2-$3" s
  s="s/^  pure val LEAD_LOOK = \"off\"\$/  pure val LEAD_LOOK = \"$1\"/; s/^  pure val LOSS_ONLY_WITH_LEAD_CHANGE = false\$/  pure val LOSS_ONLY_WITH_LEAD_CHANGE = $2/; s/^  pure val MODE = \"batch\"\$/  pure val MODE = \"$3\"/"
  sed "$s" "$m" > "$d/$n.qnt"; grep -E '^  pure val (LEAD_LOOK|LOSS_ONLY_WITH_LEAD_CHANGE|MODE) = ' "$d/$n.qnt" | tr '\n' ' '; echo "$n"; }
# Each run of the repair under each setting, with what it has to give.
LEADTABLE='off true batch rsLeadLossUnseenSwitch,rsOldDeliveredUnseenSwitch,rsLateLookUnseenSwitch,rsTakeoverUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
minute true batch rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookUnseenSwitch,rsTakeoverUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
no-minute true batch rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredUnseenSwitch,rsLateLookUnseenSwitch,rsTakeoverUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
old-lead true batch rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
each-copy true batch rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverEachCopySwitch,rsTakeoverOnTheWayUnseenSwitch
own-copy true batch rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch
no-numbers true batch rsLeadLossUnseenSwitch,rsOldDeliveredUnseenSwitch,rsLateLookUnseenSwitch,rsTakeoverUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
minute false batch rsLeadLossUnseenSwitch
minute true single-own rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookUnseenSwitch,rsTakeoverUnseenSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
old-lead true single-own rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverUnseenSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
each-copy true single-own rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverEachCopySwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch
own-copy true single-own rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsTakeoverOwnCopySwitch,rsTakeoverPastMOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch'
leadlook() { local bad=0 l c mo want run a w
  a=$(awk '/^module /{on = ($2 == "wayAReadService")} on && /^ +run rs[A-Za-z]+Switch /{print $2}' "$m" | paste -sd '|')
  while read -r l c mo want; do lead_copy "$l" "$c" "$mo" >&2; printf '%s\t%s\t%s\t%s\n' "$d/lead-$l-$c-$mo.qnt" wayAReadService "lead-$l-$c-$mo" "$a"; done <<< "$LEADTABLE" | work_off > "$work/lead.got" 2>&1
  while read -r l c mo want; do for run in ${a//|/ }; do
    [ "$c" = false ] && [[ $run != rsLeadLoss* ]] && continue
    [[ ",$want," == *",$run,"* ]] && w=green || w=red
    grep -q "^lead-$l-$c-$mo wayAReadService $run $w\$" "$work/lead.got" && echo "OK LEAD_LOOK=$l assumption=$c mode=$mo $run $w" || { echo "WRONG LEAD_LOOK=$l assumption=$c mode=$mo $run want=$w got=$(grep "^lead-$l-$c-$mo .* $run " "$work/lead.got" | grep -oE '\w+$')"; bad=1; }; done; done <<< "$LEADTABLE"
  [ $bad = 0 ] || for l in $(grep -oE '^lead-\S+' "$work/lead.got" | sort -u); do echo "## $l"; WHY=60 why "$l"; done
  return $bad; }
# The lists' free search with the switch on and the assumption, under each rule, AtLeastOnce itself among them.
form_search() { local v s e; IFS=: read -r v s <<< "$1"; local out="$work/fs.$v.$s"
  file="$d/lead-$v-true-batch.qnt" search wayAListSim 40 10000 "$s" "$out.itf.json" $core $reader; e=$?
  local bad=""; [ $e = 1 ] && bad=$(tac "$out.itf.json.txt" | awk '/^\[State/{exit} 1' | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$core $reader" | grep .)" | tr '\n' ' ')
  echo "FORMSEARCH $v seed=$s exit=$e broken=[${bad% }] $(grep -oE '(placeSignSeen|lossDealtSeen|lossHiddenSeen) was observed in [0-9]+' "$out.itf.json.txt" | sort -u | sed 's/ was observed in /=/' | tr '\n' ' ')"
  [ $e = 0 ] || { echo "##### $v $s"; grep -vE '^ *$' "$out.itf.json.txt" | tail -8 | cut -c1-300; node $d/itf.cjs "$out.itf.json" 220; } > "$out.brief"; return 0; }
export -f form_search; export core
# The case of a page before the draw, on a copy whose judge does not wait for it: it must be red there.
startjudge() { variant startjudge 's/^          or (rsSettled and boxes/          or (true and boxes/' "$m" && one "$work/v/startjudge/way_a.qnt" wayAReadService '^rsPageBeforeDrawCaseTest$' | cut -c1-300 | head -30; grep -c 'or (true and boxes' "$work/v/startjudge/way_a.qnt"; [ "${PIPESTATUS[0]}" = 0 ]; }
formsearch() { local v s; for v in old-lead each-copy own-copy; do lead_copy $v true batch; done
  for v in old-lead each-copy own-copy; do for s in 0x91 0x5e1707; do echo "$v:$s"; done; done | xargs -d '\n' -P 6 -I{} bash -c 'form_search "$1"' _ {} | sort | tee "$work/formsearch.out"
  cat "$work"/fs.*.brief 2>/dev/null | head -1200; ! grep -qv 'exit=0 ' "$work/formsearch.out"; }
# AtLeastOnce alone under the repair by a search, and on the form, to show whether such a search reaches the hole.
# Every rule of the list searches from the profiles in which the log loses its end, alone.
loss_one() { local prof seed out e bad; IFS=: read -r prof seed <<< "$1"; out="$work/loss.$prof.$seed"
  timeout -k 10 "$LIMIT" "$q" run "$m" --main wayAListSim --init "initProfile(\"$prof\")" --invariants $listcore $reader --witnesses $seen --max-steps 40 --max-samples 20000 --seed "$seed" --mbt --out-itf "$out.itf.json" --verbosity 2 > "$out" 2>&1; e=$?
  bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$listcore $reader" | grep .)" | tr '\n' ' '); [ $e = 0 ] && bad=""
  echo "LOSS $prof seed=$seed exit=$e broken=[$bad] $(grep -oE '(placeSignSeen|lossDealtSeen|lossDealtPageSeen|lossHiddenSeen) was observed in [0-9]+' "$out" | sort -u | sed 's/ was observed in /=/' | tr '\n' ' ')of 20000"
  [ $e = 0 ] || { echo "##### $prof $seed [$bad]"; node $d/itf.cjs "$out.itf.json" 220; } > "$out.brief"; return 0; }
export -f loss_one; export listcore reader
losssearch() { local prof s; for prof in listLoss listSign; do for s in 0x91 0x5e1707 0xc0ffee; do echo "$prof:$s"; done; done | xargs -d '\n' -P 3 -I{} bash -c 'loss_one "$1"' _ {} | sort | tee "$work/losssearch.out"
  cat "$work"/loss.*.brief 2>/dev/null | head -1500; ! grep -qv 'exit=0 ' "$work/losssearch.out"; }
# The search near one loss: VALUE:MODE:PROFILE:STEP:SEED. The form without the repair shows whether it reaches the order.
nearloss_one() { local v mo prof st seed out e; IFS=: read -r v mo prof st seed <<< "$1"; out="$work/nl/$v.$mo.$prof.$st.$seed"
  timeout -k 10 "$LIMIT" "$q" run "$work/nl/$v-$mo/way_a_loss_near.qnt" --main wayALossNear --init "initProfile(\"$prof\")" --step "$st" --invariants AtLeastOnce SignOnlyAfterLoss --witnesses lossHiddenSeen numbersSignSeen placeSignSeen --max-steps 50 --max-samples 20000 --seed "$seed" --mbt --out-itf "$out.itf.json" --verbosity 2 > "$out" 2>&1; e=$?
  local bad=""; [ $e = 1 ] && bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE 'AtLeastOnce|SignOnlyAfterLoss' | sort -u | tr '\n' ' ')
  echo "NEARLOSS $v $mo $prof $st seed=$seed exit=$e broken=[${bad% }] states=$(grep -c '^\[State' "$out") $(grep -oE '(lossHiddenSeen|numbersSignSeen|placeSignSeen) was observed in [0-9]+' "$out" | sort -u | sed 's/ was observed in /=/' | tr '\n' ' ')"
  [ $e -gt 1 ] && tail -4 "$out" | cut -c1-300
  [ $e = 1 ] && { echo "##### $v $mo $prof $st seed=$seed"; node $d/itf.cjs "$out.itf.json" 200 | grep -vE 'log\.ents\[[0-9]+\]\.(before|built|count|ended|firstWrite|fw|fwr|gen|ofSeq|ofWrite|ro|sees|since|stay|topics|write):|pend\[|^  wire|ghost\.(due|topic)|env\.(wid|stored)'; } > "$out.brief"; return 0; }
export -f nearloss_one
lossnear() { local v mo st s x; mkdir -p "$work/nl"
  for x in off:batch minute:batch no-minute:batch old-lead:batch no-numbers:batch each-copy:batch own-copy:batch old-lead:single-own each-copy:single-own own-copy:single-own; do v=${x%:*}; mo=${x#*:}
    lead_copy "$v" true "$mo"; mkdir -p "$work/nl/$v-$mo"; cp "$d/lead-$v-true-$mo.qnt" "$work/nl/$v-$mo/way_a.qnt"; cp $d/way_a_loss_near.qnt "$work/nl/$v-$mo/"; done
  "$q" typecheck "$work/nl/off-batch/way_a_loss_near.qnt" || return 1
  { for s in 0x91 0x5e1707 0xc0ffee; do
      for v in off minute no-minute old-lead no-numbers each-copy own-copy; do for st in listLoss:step listLoss:stepSoon cutCases:stepTaken; do echo "$v:batch:$st:$s"; done; done
      for v in old-lead each-copy own-copy; do echo "$v:single-own:cutCases:stepTaken:$s"; done; done; } |
    xargs -d '\n' -P "${P:-8}" -I{} bash -c 'nearloss_one "$1"' _ {} | sort | tee "$work/lossnear.out"
  for x in "$work"/nl/*.0x91.brief; do [ -e "$x" ] && { head -1 "$x"; tail -110 "$x"; }; done; ! grep -qE 'exit=([2-9]|[0-9]{2,})' "$work/lossnear.out"; }
# The forms that look at a number of a copy: each run of the repair under each form, with what it has to give.
common=rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsRestoredTakeoverNoStopSwitch
nostop=rsRestoredLookNoStopSwitch,rsClosedOlderListNoStopSwitch
unseen=rsTakeoverOnTheWayUnseenSwitch,rsTakeoverRefusedUnseenSwitch,rsTakeoverNoLostCopyUnseenSwitch
later=rsTakeoverOnTheWayOwnCopySwitch,rsTakeoverRefusedSignedSwitch
TOPTABLE="old-lead batch $common,$nostop,$unseen,rsTakeoverUnseenSwitch,rsTakeoverThenLossUnseenSwitch
each-copy batch $common,$nostop,$unseen,rsTakeoverEachCopySwitch,rsTakeoverThenLossUnseenSwitch
own-copy batch $common,$later,rsTakeoverOwnCopySwitch,rsTakeoverThenLossSignedSwitch,rsTakeoverNoLostCopySignedSwitch,rsRestoredLookStopSwitch,rsClosedOlderListStopSwitch
top-copy batch $common,$nostop,$later,rsTakeoverUnseenSwitch,rsTakeoverThenLossSignedSwitch,rsTakeoverNoLostCopyUnseenSwitch
top-copy-once batch $common,$nostop,$unseen,rsTakeoverUnseenSwitch,rsTakeoverThenLossSignedSwitch
old-lead single-own $common,$nostop,$unseen,rsTakeoverUnseenSwitch,rsTakeoverThenLossUnseenSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverRecordThenLossUnseenSwitch
each-copy single-own $common,$nostop,$unseen,rsTakeoverEachCopySwitch,rsTakeoverThenLossUnseenSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverRecordThenLossUnseenSwitch
own-copy single-own $common,$later,rsTakeoverOwnCopySwitch,rsTakeoverThenLossSignedSwitch,rsTakeoverNoLostCopySignedSwitch,rsRestoredLookStopSwitch,rsClosedOlderListStopSwitch,rsTakeoverPastMOwnCopySwitch,rsTakeoverRecordThenLossSignedSwitch
top-copy single-own $common,$nostop,$later,rsTakeoverUnseenSwitch,rsTakeoverThenLossSignedSwitch,rsTakeoverNoLostCopyUnseenSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverRecordThenLossSignedSwitch
top-copy-once single-own $common,$nostop,$unseen,rsTakeoverUnseenSwitch,rsTakeoverThenLossSignedSwitch,rsTakeoverPastMUnseenSwitch,rsTakeoverRecordThenLossSignedSwitch"
# judge_table GOT: lines "TAG WANT RUN..." on stdin; each run is green if WANT names it, and red else.
judge_table() { local tag want run w bad=0 n=0; while read -r tag want runs; do for run in $runs; do n=$((n+1)); [[ ",$want," == *",$run,"* ]] && w=green || w=red
    grep -qE "^$tag \w+ $run $w\$" "$1" && echo "OK $tag $run $w" || { echo "WRONG $tag $run want=$w got=$(grep -E "^$tag \w+ $run " "$1" | grep -oE '\w+$')"; bad=$((bad+1)); }; done; done
  echo "rows=$n wrong=$bad"; [ $bad = 0 ]; }
switches() { awk '/^module /{on = ($2 == "wayAReadService")} on && /^ +run rs[A-Za-z]+Switch /{print $2}' "$m"; }
toplook() { local v mo want a; a=$(switches | tr '\n' ' ')
  while read -r v mo want; do for run in ${want//,/ }; do [[ " $a " == *" $run "* ]] || { echo "BAD $run stands in no source"; return 1; }; done; done <<< "$TOPTABLE"
  while read -r v mo want; do lead_copy "$v" true "$mo" >&2; switches | xargs -n 15 | while read -r l; do printf '%s\t%s\t%s\t%s\n' "$d/lead-$v-true-$mo.qnt" wayAReadService "$v.$mo" "${l// /|}"; done; done <<< "$TOPTABLE" | work_off > "$work/top.got" 2>&1
  while read -r v mo want; do echo "$v.$mo $want $a"; done <<< "$TOPTABLE" | judge_table "$work/top.got" && return 0
  while read -r v mo want; do echo "## $v.$mo"; WHY=60 why "$v.$mo"; done <<< "$TOPTABLE"; return 1; }
# The look without the kept number, under "top-copy": the orders that the number finds must lose the message again.
FAULTTABLE="kept-batch rsTakeoverThenLossUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch,rsTakeoverRefusedUnseenSwitch
kept-single-own rsTakeoverThenLossUnseenSwitch,rsTakeoverOnTheWayUnseenSwitch,rsTakeoverRefusedUnseenSwitch,rsTakeoverRecordThenLossUnseenSwitch"
topfault() { local mo tag want a="rsTakeoverThenLossUnseenSwitch rsTakeoverThenLossSignedSwitch rsTakeoverOnTheWayUnseenSwitch rsTakeoverOnTheWayOwnCopySwitch rsTakeoverRefusedUnseenSwitch rsTakeoverRefusedSignedSwitch rsTakeoverRecordThenLossUnseenSwitch rsTakeoverRecordThenLossSignedSwitch"
  for mo in batch single-own; do lead_copy top-copy true $mo; variant "kept-$mo" 's/^  pure val FAULT = "none"$/  pure val FAULT = "look-drops-kept"/' "$d/lead-top-copy-true-$mo.qnt" || return 1; grep -n '^  pure val FAULT = ' "$work/v/kept-$mo/way_a.qnt"; done
  for mo in batch single-own; do printf '%s\t%s\t%s\t%s\n' "$work/v/kept-$mo/way_a.qnt" wayAReadService "kept-$mo" "${a// /|}"; done | work_off > "$work/topfault.got" 2>&1
  while read -r tag want; do echo "$tag $want $a"; done <<< "$FAULTTABLE" | judge_table "$work/topfault.got" && return 0
  WHY=60 why kept-batch; WHY=60 why kept-single-own; return 1; }
# The search near one loss under a form of the look: VALUE:MODE:STEP:RULES:SEED, with a comma between two rules.
nearkept_one() { local v mo st inv seed out e bad=""; IFS=: read -r v mo st inv seed <<< "$1"; out="$work/nk/$v.$mo.$st.$inv.$seed"
  timeout -k 10 "$LIMIT" "$q" run "$work/nk/$v-$mo/way_a_loss_near.qnt" --main wayALossNear --init 'initProfile("cutCases")' --step "$st" --invariants ${inv//,/ } --witnesses lossHiddenSeen numbersSignSeen placeSignSeen keptSignSeen restoredSeen restoredLossSeen gapWrittenSeen secondTakeoverSeen copySignSeen --max-steps 50 --max-samples 20000 --seed "$seed" --mbt --out-itf "$out.itf.json" --verbosity 2 > "$out" 2>&1; e=$?
  [ $e = 1 ] && bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE '\b(AtLeastOnce|SignOnlyAfterLoss|GapEntryCaused|GapOnce|NoRepeat)\b' | sort -u | tr '\n' ' ')
  echo "NEARKEPT $v $mo $st rules=$inv seed=$seed exit=$e broken=[${bad% }] states=$(grep -c '^\[State' "$out") $(grep -oE '(lossHidden|numbersSign|placeSign|keptSign|restored|restoredLoss|gapWritten|secondTakeover|copySign)Seen was observed in [0-9]+' "$out" | sort -u | sed 's/ was observed in /=/' | tr '\n' ' ')"
  [ $e -gt 1 ] && tail -4 "$out" | cut -c1-300
  [ $e = 1 ] && { echo "##### $v $mo $st $inv seed=$seed"; node $d/itf.cjs "$out.itf.json" 200 | grep -vE 'log\.ents\[[0-9]+\]\.(before|built|count|ended|firstWrite|fw|fwr|gen|ofSeq|ofWrite|ro|sees|since|stay|topics|write):|pend\[|^  wire|ghost\.(due|topic)|env\.(wid|stored)'; } > "$out.brief"; return 0; }
export -f nearkept_one
near_copies() { local v mo; mkdir -p "$work/nk"; for v in "$@"; do for mo in batch single-own; do lead_copy "$v" true "$mo"; mkdir -p "$work/nk/$v-$mo"; cp "$d/lead-$v-true-$mo.qnt" "$work/nk/$v-$mo/way_a.qnt"; cp $d/way_a_loss_near.qnt "$work/nk/$v-$mo/"; done; done
  "$q" typecheck "$work/nk/$1-batch/way_a_loss_near.qnt"; }
# near_rows NAME: searches on stdin. Only a search that did not run to its end fails the step.
near_rows() { xargs -d '\n' -P "${P:-8}" -I{} bash -c 'nearkept_one "$1"' _ {} | sort | tee "$work/$1.out"; ! grep -qE 'exit=([2-9]|[0-9]{2,})' "$work/$1.out"; }
traces() { local x; for x in "$@"; do [ -e "$x" ] && { head -1 "$x"; tail -110 "$x"; }; done; return 0; }
nearkept() { local mo s r; near_copies top-copy || return 1
  for s in 0x91 0x5e1707 0xc0ffee; do for mo in batch single-own; do echo "top-copy:$mo:stepTaken:AtLeastOnce,SignOnlyAfterLoss:$s"; done; done | near_rows nearkept; r=$?; traces "$work"/nk/*.stepTaken.*.0x91.brief; return $r; }
nearrestored() { local v mo i s r; near_copies top-copy own-copy || return 1
  for s in 0x91 0x5e1707 0xc0ffee; do for v in top-copy own-copy; do for mo in batch single-own; do for i in AtLeastOnce SignOnlyAfterLoss; do echo "$v:$mo:stepRestored:$i:$s"; done; done; done; done | near_rows nearrestored; r=$?; traces "$work"/nk/*.stepRestored.*.0x91.brief; return $r; }
# A session that is behind, its mark and the place: the runs under each rule for the mark, then the free search.
MARKTABLE='as-stored markLosesOne,markLowNotStoredLosesOne,markNoSecondCopy,markCopyShowsLoss
from-place markFromPlaceGivesBoth,markLowNotStoredLosesOne,markStoredGivesBoth,markNoSecondCopy,markCopyShowsLoss
from-place-stored markFromPlaceGivesBoth,markStoredFirst,markStoredGivesBoth,markNoSecondCopy,markCopyShowsLoss'
mark_one() { local rule seed out e bad=""; IFS=: read -r rule seed <<< "$1"; out="$work/mk/$rule.$seed"
  timeout -k 10 "$LIMIT" "$q" run "$work/mk/$rule.qnt" --main wayAMarkPlace --invariants NoMarkLoss NoSecondCopy SignOnlyAfterCut --witnesses markAbovePlaceSeen markAfterCutSeen copiedBelowMarkSeen signSeen --max-steps 40 --max-samples 50000 --seed "$seed" --mbt --out-itf "$out.itf.json" --verbosity 2 > "$out" 2>&1; e=$?
  [ $e = 1 ] && bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE 'NoMarkLoss|NoSecondCopy|SignOnlyAfterCut' | sort -u | tr '\n' ' ')
  echo "MARK $rule seed=$seed exit=$e broken=[${bad% }] states=$(grep -c '^\[State' "$out") $(grep -oE '(markAbovePlace|markAfterCut|copiedBelowMark|sign)Seen was observed in [0-9]+' "$out" | sort -u | sed 's/ was observed in /=/' | tr '\n' ' ')"
  [ $e -gt 1 ] && tail -4 "$out" | cut -c1-300
  [ $e = 1 ] && [ "$seed" = 0x91 ] && { echo "##### $rule seed=$seed"; node $d/itf.cjs "$out.itf.json" 200 | tail -90; } > "$out.brief"; return 0; }
export -f mark_one
markplace() { local rule want s bad=0 a src=$d/way_a_mark_place.qnt; mkdir -p "$work/mk"; "$q" typecheck "$src" || return 1
  a=$(awk '/^ +run mark/{print $2}' "$src" | tr '\n' ' ')
  while read -r rule want; do sed "s/^  pure val MARK_RULE = \"as-stored\"\$/  pure val MARK_RULE = \"$rule\"/" "$src" > "$work/mk/$rule.qnt"; grep -n 'pure val MARK_RULE' "$work/mk/$rule.qnt" >&2; printf '%s\t%s\t%s\t%s\n' "$work/mk/$rule.qnt" wayAMarkPlace "mark.$rule" "$(xargs <<< "$a" | tr ' ' '|')"; done <<< "$MARKTABLE" | work_off > "$work/mark.got" 2>&1
  while read -r rule want; do echo "mark.$rule $want $a"; done <<< "$MARKTABLE" | judge_table "$work/mark.got" || { bad=1; while read -r rule want; do echo "## $rule"; WHY=60 why "mark.$rule"; done <<< "$MARKTABLE"; }
  while read -r rule want; do for s in 0x91 0x5e1707 0xc0ffee; do echo "$rule:$s"; done; done <<< "$MARKTABLE" | xargs -d '\n' -P 6 -I{} bash -c 'mark_one "$1"' _ {} | sort | tee "$work/marksearch.out"
  cat "$work"/mk/*.brief 2>/dev/null; grep -qE 'exit=([2-9]|[0-9]{2,})' "$work/marksearch.out" && bad=1; return $bad; }
# gap-copy stands beside the 290 original rows, whose five variants must keep their old colours.
GAPGREEN="$common,$nostop,rsTakeoverOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch,rsTakeoverRefusedSignedSwitch,rsTakeoverThenLossSignedSwitch"
GAPTOPTABLE="$TOPTABLE
gap-copy batch $GAPGREEN
gap-copy single-own $GAPGREEN"
gaplook() { local old="$TOPTABLE" e; TOPTABLE="$GAPTOPTABLE"; toplook; e=$?; TOPTABLE="$old"; return $e; }
gap_orders() { awk '/^module /{on = ($2 == "wayAReadService")} on && /^ +run rs[A-Za-z]+GapOrder /{print $2}' "$m"; }
GAPTOLD=rsTakeoverToldGapOrder,rsTakeoverNoLostCopyToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsClosedOlderListGapOrder,rsNoLostCopyOnTheWayToldGapOrder,rsGapThenTakeoverGapOrder,rsTwoOwnersGapOrder,rsGapAnswerLostGapOrder,rsGapNeverLandsGapOrder,rsCopyAfterGapOrder,rsCopyBeforeGapOrder
# GAPTABS: variant mode comma-separated green runs. All other new orders must be red.
GAPTABS="old-lead batch rsHalfRoundNoGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsBatchHalfThereTwiceGapOrder
each-copy batch rsHalfRoundNoGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsBatchHalfThereTwiceGapOrder
own-copy batch rsHalfRoundNoGapOrder,rsTakeoverToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWaySignedGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereTwiceGapOrder
top-copy batch rsHalfRoundNoGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereTwiceGapOrder
top-copy-once batch rsHalfRoundNoGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereTwiceGapOrder
gap-copy batch $GAPTOLD,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder
old-lead single-own rsHalfRoundNoGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundUnseenGapOrder,rsBatchHalfThereOnceGapOrder
each-copy single-own rsHalfRoundNoGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundUnseenGapOrder,rsBatchHalfThereOnceGapOrder
own-copy single-own rsHalfRoundNoGapOrder,rsTakeoverToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWaySignedGapOrder,rsHalfRoundThenLossSignedGapOrder,rsPastMBoundSignedGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder
top-copy single-own rsHalfRoundNoGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossSignedGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder
top-copy-once single-own rsHalfRoundNoGapOrder,rsTakeoverThenLossToldGapOrder,rsNoLostCopyOnTheWayUnseenGapOrder,rsHalfRoundThenLossSignedGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder
gap-copy single-own $GAPTOLD,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsPastMBoundSignedGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder"
gaporders() { local v mo want run a; a=$(gap_orders | tr '\n' ' ')
  while read -r v mo want; do for run in ${want//,/ }; do [[ " $a " == *" $run "* ]] || { echo "BAD $run stands in no source"; return 1; }; done; done <<< "$GAPTABS"
  while read -r v mo want; do lead_copy "$v" true "$mo" >&2; gap_orders | xargs -n 15 | while read -r names; do printf '%s\t%s\t%s\t%s\n' "$d/lead-$v-true-$mo.qnt" wayAReadService "$v.$mo" "${names// /|}"; done; done <<< "$GAPTABS" | work_off > "$work/gaporders.got" 2>&1
  while read -r v mo want; do echo "$v.$mo $want $a"; done <<< "$GAPTABS" | judge_table "$work/gaporders.got" && return 0
  while read -r v mo want; do WHY=35 why "$v.$mo"; done <<< "$GAPTABS"; return 1; }
# An order in which the mailbox place never runs ahead keeps its colour under both faults of that place.
GAPSIGNED=rsTakeoverOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch,rsTakeoverRefusedSignedSwitch,rsTakeoverThenLossSignedSwitch
GAPSILENT=rsTakeoverNoLostCopyUnseenSwitch,rsNoLostCopyOnTheWayUnseenGapOrder,rsTakeoverToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,$GAPSIGNED
GAPFAULTS="gap-silent batch $GAPSILENT,rsBatchHalfThereOnceGapOrder
mailbox-ahead batch $GAPTOLD,$GAPSIGNED,rsHalfRoundNeedlessGapOrder,rsHalfRoundThenLossToldGapOrder,rsBatchHalfThereOnceGapOrder
mailbox-ahead-row-trusted batch $GAPTOLD,$GAPSIGNED,rsHalfRoundNoGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsBatchHalfThereOnceGapOrder
gap-silent single-own $GAPSILENT,rsPastMBoundSignedGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder
mailbox-ahead single-own $GAPTOLD,$GAPSIGNED,rsHalfRoundNeedlessGapOrder,rsHalfRoundThenLossToldGapOrder,rsBatchHalfThereOnceGapOrder
mailbox-ahead-row-trusted single-own $GAPTOLD,$GAPSIGNED,rsHalfRoundNoGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundUnseenGapOrder,rsBatchHalfThereOnceGapOrder"
gapfault() { local f mo want a
  a="$(gap_orders | tr '\n' ' ') rsTakeoverNoLostCopyUnseenSwitch rsTakeoverOwnCopySwitch rsTakeoverOnTheWayOwnCopySwitch rsTakeoverRefusedSignedSwitch rsTakeoverThenLossSignedSwitch"
  while read -r f mo want; do lead_copy gap-copy true "$mo" >&2; variant "gap-$f-$mo" "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$f\"/" "$d/lead-gap-copy-true-$mo.qnt" || return 1; done <<< "$GAPFAULTS"
  while read -r f mo want; do xargs -n 15 <<< "$a" | while read -r names; do printf '%s\t%s\t%s\t%s\n' "$work/v/gap-$f-$mo/way_a.qnt" wayAReadService "$f.$mo" "${names// /|}"; done; done <<< "$GAPFAULTS" | work_off > "$work/gapfault.got" 2>&1
  while read -r f mo want; do echo "$f.$mo $want $a"; done <<< "$GAPFAULTS" | judge_table "$work/gapfault.got" && return 0
  while read -r f mo want; do WHY=35 why "$f.$mo"; done <<< "$GAPFAULTS"; return 1; }
# Each joint invariant set stops on its first violation. Exit 0 is a bounded search result, never a proof.
near_gap_copies() { local f mo v; near_copies gap-copy own-copy || return 1
  for f in gap-silent mailbox-ahead; do for mo in batch single-own; do
    v="gap-copy-$f"; mkdir -p "$work/nk/$v-$mo"
    variant "near-$f-$mo" "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$f\"/" "$work/nk/gap-copy-$mo/way_a.qnt" || return 1
    cp "$work/v/near-$f-$mo/way_a.qnt" "$work/nk/$v-$mo/way_a.qnt"; cp "$d/way_a_loss_near.qnt" "$work/nk/$v-$mo/"
  done; done; }
# gap_holds NAME: no search of "gap-copy" broke a rule, and of those with two takeovers at least one reached a second
# takeover, one a gap and one a sign. A search that reached none of an order says nothing about it, so zero fails.
gap_holds() { local bad=0 w n all; grep -E '^NEARKEPT gap-copy .* exit=1 ' "$work/$1.out" && { echo "BROKEN: the rows above"; bad=1; }
  all=$(grep -E '^NEARKEPT gap-copy \S+ step(Restored)?Twice ' "$work/$1.out")
  for w in secondTakeover gapWritten copySign; do n=$(grep -cE " ${w}Seen=[1-9]" <<< "$all"); echo "$w reached by $n of $(grep -c . <<< "$all") searches"; [ "$n" -gt 0 ] || { echo "NOT REACHED: $w"; bad=1; }; done; return $bad; }
gapnearkept() { local mo s r; near_gap_copies || return 1
  { for s in 0x91 0x5e1707 0xc0ffee; do for mo in batch single-own; do
      echo "gap-copy:$mo:stepTaken:AtLeastOnce,SignOnlyAfterLoss,GapEntryCaused,GapOnce,NoRepeat:$s"
      echo "gap-copy:$mo:stepTwice:AtLeastOnce,SignOnlyAfterLoss,GapEntryCaused,GapOnce,NoRepeat:$s"
      echo "own-copy:$mo:stepTwice:AtLeastOnce,NoRepeat:$s"
    done; done; } | near_rows gapnearkept; r=$?; gap_holds gapnearkept || r=1; traces "$work"/nk/gap-copy.*.brief "$work"/nk/own-copy.*.stepTwice.*.0x91.brief; return $r; }
gapnearrestored() { local mo s r; near_copies gap-copy own-copy || return 1
  { for s in 0x91 0x5e1707 0xc0ffee; do for mo in batch single-own; do
      echo "gap-copy:$mo:stepRestoredTwice:AtLeastOnce,SignOnlyAfterLoss,GapEntryCaused,GapOnce:$s"
      echo "own-copy:$mo:stepRestoredTwice:AtLeastOnce:$s"
      echo "own-copy:$mo:stepRestoredTwice:SignOnlyAfterLoss:$s"
    done; done; } | near_rows gapnearrestored; r=$?; gap_holds gapnearrestored || r=1; traces "$work"/nk/gap-copy.*.stepRestoredTwice.*.brief; return $r; }
gapnearcontrols() { local mo s r; near_gap_copies || return 1
  { for s in 0x91 0x5e1707 0xc0ffee; do for mo in batch single-own; do
      echo "gap-copy-gap-silent:$mo:stepTwice:AtLeastOnce:$s"
      echo "gap-copy-mailbox-ahead:$mo:stepTwice:GapEntryCaused:$s"
    done; done; } | near_rows gapnearcontrols; r=$?
  echo "controls that broke their rule: $(grep -cE ' exit=1 broken=\[(AtLeastOnce|GapEntryCaused)\] ' "$work/gapnearcontrols.out") of 12"
  [ "$(grep -cE ' exit=1 broken=\[(AtLeastOnce|GapEntryCaused)\] ' "$work/gapnearcontrols.out")" = 12 ] || r=1
  traces "$work"/nk/gap-copy-*.batch.*.0x91.brief; return $r; }
# The orders with a gap after a restore of the log: VARIANT MODE and the runs that must be green. Each other one must
# be red. "gap-silent" is the control: it has to lose the message, and to write no gap where nothing is lost.
GAPRESTORED="gap-copy batch rsRestoredLostListToldOrder,rsRestoredHeldNeedlessOrder
gap-copy single-own rsRestoredLostListToldOrder,rsRestoredHeldNeedlessOrder
gap-copy-gap-silent batch rsRestoredLostListUnseenOrder,rsRestoredHeldNoGapOrder
gap-copy-gap-silent single-own rsRestoredLostListUnseenOrder,rsRestoredHeldNoGapOrder"
gaprestored() { local v mo want run a
  a=$(awk '/^module /{on = ($2 == "wayALossNearOrders")} on && /^ +run rs[A-Za-z]+Order /{print $2}' $d/way_a_loss_near.qnt | xargs)
  while read -r v mo want; do for run in ${want//,/ }; do [[ " $a " == *" $run "* ]] || { echo "BAD $run stands in no source"; return 1; }; done; done <<< "$GAPRESTORED"
  near_gap_copies || return 1
  while read -r v mo want; do printf '%s\t%s\t%s\t%s\n' "$work/nk/$v-$mo/way_a_loss_near.qnt" wayALossNearOrders "$v.$mo" "${a// /|}"; done <<< "$GAPRESTORED" | work_off > "$work/gaprestored.got" 2>&1
  while read -r v mo want; do echo "$v.$mo $want $a"; done <<< "$GAPRESTORED" | judge_table "$work/gaprestored.got" && return 0
  while read -r v mo want; do WHY=60 why "$v.$mo"; done <<< "$GAPRESTORED"; return 1; }
# The lost message on the form of the shared part's author, in both modes, with the states of one run.
theirs() { local mode bad=0 t
  for mode in single-own batch; do t="$work/theirs-$mode"; mkdir -p "$t" && cp $d/way_a_loss_in_round.qnt "$t/" && sed "s/^  pure val MODE = \"batch\"\$/  pure val MODE = \"$mode\"/" $d/working.qnt > "$t/way_a.qnt"
    grep -E '^  pure val MODE' "$t/way_a.qnt"; one "$t/way_a_loss_in_round.qnt" wayALossInRound '^lossInRound.*Finding$' | cut -c1-300 | head -60; [ "${PIPESTATUS[0]}" = 0 ] || bad=1; done
  t="$work/theirs-single-own"
  timeout -k 10 "$LIMIT" "$q" test "$t/way_a_loss_in_round.qnt" --main wayALossInRound --match '^lossInRoundFinding$' --seed 0x91 --max-samples 1 --out-itf "$t/{test}_{seq}.itf.json" --verbosity 1 > "$t/itf.txt" 2>&1; ls -la "$t"
  local f; f=$(ls "$t"/*.itf.json 2>/dev/null | head -1); [ -n "$f" ] || { tail -5 "$t/itf.txt"; return 1; }
  echo "## states"; node $d/itf.cjs "$f" 300 | head -500; echo "## itf"; gzip -9 < "$f" | base64 -w 500; echo "## end itf"; return $bad; }
# The text of the failed runs of one fault's copy: FAULT FILE MODULE NAME MODE.
fault_why() { local x; x=$(m="$2" copy_of "$1" "$5" two) || return 1; echo "## $1 $2 $4 $5"; one "$x" "$3" "^$4\$" | cut -c1-300 | head -40; }
whys() { fault_why restored-mailbox-id-kept $d/way_a.qnt wayAReadService rsOldMailboxIdKeptFaultControl batch
  local src; for src in way_a base working; do
    fault_why handover-only $d/$src.qnt wayAOpenBothRuns handoverOnlyTest single-own
    fault_why link-before-dead $d/$src.qnt wayAOpenBothRuns linkBeforeDeadTest single-own
    fault_why list-not-kept $d/$src.qnt wayARuns listNotKeptTest single-own; done; return 0; }
# The searches with no fault, on ours, on the snapshot that ours is made from, and on the newest file of its author.
conj_of() { m="$1" conjuncts "$2"; }
form_one() { local src main init mode sess inv seed less z x out e bad names; IFS=$'\t' read -r src main init mode sess inv seed less <<< "$1"
  mkdir -p "$work/form/$src"; x=$(work="$work/form/$src.$main.$mode.$seed"; mkdir -p "$work"; m="$d/$src.qnt" copy_of none "$mode" "$sess") || { echo "BAD $1"; return; }
  case $inv in core) names=$({ conj_of "$d/$src.qnt" wayAChecks | grep -v wayAOtherChecks; conj_of "$d/$src.qnt" wayAOtherChecks; } | tr '\n' ' ');; marks) names="MarkedNotFrozenWithMail MarkedWokenForMail NothingMeansHandled";; esac
  for z in ${less//,/ }; do names=" $names "; [[ $names == *" $z "* ]] || { echo "BAD $1"; return; }; names=${names/ $z / }; done
  out="$work/form/$src.$main.$mode.$seed.out"
  timeout -k 10 "$LIMIT" "$q" run "$x" --main "$main" --init "$init" --invariants $names --max-samples 20000 --max-steps 60 --seed "$seed" --mbt --out-itf "$out.json" --verbosity 2 > "$out" 2>&1; e=$?
  bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$names" | grep .)" | tr '\n' ' '); [ $e = 0 ] && bad=""
  echo "FORM $src $main $init $mode $sess seed=$seed exit=$e broken=[$bad] states=$(grep -c '^\[State' "$out")${less:+ without=$less}"
  [ $e -gt 1 ] && tail -4 "$out" | cut -c1-300
  [ $e = 1 ] && { echo "##### $src $main $mode seed=$seed [$bad]"; node $d/itf.cjs "$out.json" 180 | tail -${TAIL:-60}; } > "$out.brief"; return 0; }
export -f form_one conj_of conjuncts
# The repeat after a restored log, as one order on each of the three sources.
repeatprobe() { local src bad=0
  for src in way_a base working; do variant "rp-$src" 's/^  pure val MODE = "batch"$/  pure val MODE = "single-own"/' "$d/$src.qnt" || { bad=1; continue; }
    cp $d/way_a_repeat.qnt "$work/v/rp-$src/"; echo "## $src $(sha256sum < "$d/$src.qnt" | cut -c1-64)"
    one "$work/v/rp-$src/way_a_repeat.qnt" wayARepeat 'Probe$' > "$work/rp.$src" 2>&1 && echo "REPEAT $src green" || { echo "REPEAT $src red"; bad=1; }; cut -c1-300 "$work/rp.$src" | head -40; done; return $bad; }
# Two more rules that break on the form: each on the three sources by three seeds, then the searches without them.
formmore() { local src s; export corenames="$(echo $core)"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' none wayASim initLogRestore single-own two core NoRepeat resend-only wayASim initLogRestore single-own two core NoRepeat \
    none wayAMarksSim initLongStop single-own two marks MarkedNotFrozenWithMail,NothingMeansHandled | xargs -d '\n' -P 3 -I{} bash -c 'sim_one "$1"' _ {} | sort
  for src in way_a base working; do for s in 0x51a7 0xb1 0xb2; do
    printf '%s\twayASim\tinitLogRestore\tsingle-own\ttwo\tcore\t%s\t\n' $src $s
    printf '%s\twayAMarksSim\tinitLongStop\tsingle-own\ttwo\tmarks\t%s\tMarkedNotFrozenWithMail\n' $src $s; done; done | xargs -d '\n' -P 7 -I{} bash -c 'form_one "$1"' _ {} | sort | tee "$work/formmore.out"
  cat "$work"/form/*.brief 2>/dev/null | head -1500; [ "$(grep -c '^FORM' "$work/formmore.out")" = 18 ]; }
forms() { local src s; for src in way_a base working; do for s in 0x51a7 0xb1 0xb2; do
    printf '%s\twayAMarksSim\tinitLongStop\tsingle-own\ttwo\tmarks\t%s\n' $src $s
    printf '%s\twayATinyLossTlc\tinit\tsingle-own\tone\tcore\t%s\n' $src $s
    printf '%s\twayATinyTlc\tinit\tbatch\tone\tcore\t%s\n' $src $s; done; done | xargs -d '\n' -P "${P:-6}" -I{} bash -c 'form_one "$1"' _ {} | sort
  cat "$work"/form/*.brief 2>/dev/null | head -1200; }

step typecheck timeout -k 10 "$LIMIT" "$q" typecheck "$m" || exit 1
new='^rs(LookAfterBatch|PlaceShowsLoss|LookFindsLoss|NoPlaceBeforeLook|LossDealtToldOnce|LossDealtReadAgain|NewEntryAtThrough|NewEntryBelowThrough|OneLossNewEntry|AnswerBeforeStartLoss|AnswerAfterStartLoss|AnswerBeforeBucketLoss|GapNotedAfterRestore|RoomMadeBeforeRestore|NoListBesideLost|LostListBackFirst|BaseLostAfterLook|BaseLostNextCall|BeganResetEachHour|BeganResetToZero|BeganSetAnewIsCause|EndBackNotNew|EndBesidePresence|EndGoesBack|FirstListBackIsNew|FullRecordPairMakesRoom|HandoverKeepsNumberNewLog|HandoverKeepsNumberSameLog|HandoverNumberTaken|NewLogBesidePresence|NinetyPlaceLost|NoListAfterLogBack|RowAndPlaceLostNextCopy|RowLostBelowList|BucketEmptiedNoGap|NoneBeforeOtherLog|PlaceLostKeepsRows|PlaceLostNoCopyTwice|PlaceLostRunningOwner|RecordNamesNewMailbox|RenewedBackNotNew|RenewedListBack|RowAndPlaceLost|RowAndPlaceLostNew|StopAfterPresence|TakenUpBesidePresence)CaseTest$'
for want in "$@"; do
  [ $SECONDS -lt "${TOTAL:-5400}" ] || { echo "=== $want exit=not-started seconds=0"; rc=1; continue; }
  case $want in
    new) step new items_green new "$new" || rc=1 ;;
    cases) step cases cases || rc=1 ;;
    rig) step rig rig "$m" rig || rc=1 ;;
    rigbase) step rigbase rig $d/base.qnt rigbase ;;
    controls) step controls formred controls '^rs(PlaceWithoutLook|PlaceBeforeLook|SignEndsInSilence|ListBeforePresence|PresenceAtEachStart|PresenceWithdrawn|UnconfirmedPresence|OwnEndRenewed|OneLossNewEntry|TwoLossesLaterStart|OldAnswerCounts|PresentMailboxJudged|ListBesideLost|BaseJudgedAtAnswer|BeganFromNewPlace|BeganResetToPlace|EndCountsAsNew|HandoverLosesNumber|HandoverTakenNumber|ListKeepsFirst|NewDespiteMailbox|CountsAtZero|OldMailboxIdKept|RowGoesBack|WrittenBackIsNew)FaultControl$' || rc=1 ;;
    broken) step broken items_green broken '^rs.*Counterexample$' || rc=1 ;;
    faults) step faults table "$m" $d/faults-new.tsv || rc=1 ;;
    basefaults) step basefaults basefaults || rc=1 ;;
    basesims) step basesims basesims || rc=1 ;;
    simform) step simform simform || rc=1 ;;
    formmore) step formmore formmore || rc=1 ;;
    repeatprobe) step repeatprobe repeatprobe || rc=1 ;;
    oldfaults) step oldfaults table "$m" $d/faults-old.tsv || rc=1 ;;
    peel:*) step peel peels ${want#peel:} || rc=1 ;;
    near) step near near || rc=1 ;;
    below) step below below || rc=1 ;;
    second:*) SEED=0x5e1707 step second peels ${want#second:} || rc=1 ;;
    split) step split splitform || rc=1 ;;
    three) step three three || rc=1 ;;
    probes) step probes probes || rc=1 ;;
    alone) step alone alone || rc=1 ;;
    leadlook) step leadlook leadlook || rc=1 ;;
    markplace) step markplace markplace || rc=1 ;;
    toplook) step toplook toplook || rc=1 ;;
    gaplook) step gaplook gaplook || rc=1 ;;
    gaporders) step gaporders gaporders || rc=1 ;;
    gapfault) step gapfault gapfault || rc=1 ;;
    gapnearkept) step gapnearkept gapnearkept || rc=1 ;;
    gapnearrestored) step gapnearrestored gapnearrestored || rc=1 ;;
    gapnearcontrols) step gapnearcontrols gapnearcontrols || rc=1 ;;
    gaprestored) step gaprestored gaprestored || rc=1 ;;
    topfault) step topfault topfault || rc=1 ;;
    nearkept) step nearkept nearkept || rc=1 ;;
    nearrestored) step nearrestored nearrestored || rc=1 ;;
    losssearch) step losssearch losssearch || rc=1 ;;
    lossnear) step lossnear lossnear || rc=1 ;;
    startjudge) step startjudge startjudge || rc=1 ;;
    formsearch) step formsearch formsearch || rc=1 ;;
    theirs) step theirs theirs || rc=1 ;;
    whys) step whys whys || rc=1 ;;
    forms) step forms forms || rc=1 ;;
    help) step help "$q" test --help ;;
    *) step extra-"${want%%=*}" bash -c "${want#*=}" || rc=1 ;;
  esac
done
exit $rc
