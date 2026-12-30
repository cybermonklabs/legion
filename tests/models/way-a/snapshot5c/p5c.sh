#!/bin/bash
# Runs on the build service, one search after the other: the searches of the table, and after the seven from rowRestored the runs of GapOnce.
set -u
export QUINT_HOME=/tmp/qh; mkdir -p $QUINT_HOME/rust-evaluator-v0.8.0 /tmp/x
curl -fsSL -o /tmp/quint https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 && chmod +x /tmp/quint
curl -fsSL 'https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz' | tar xz -C $QUINT_HOME/rust-evaluator-v0.8.0
cp -r tests/models/way-a /tmp/m; cp /tmp/p/gap.qnt /tmp/m/gap_once_5c_test.qnt; sha256sum /tmp/m/way_a.qnt
runs() { # <fault or none> <file> <match>
  local d; d=$(mktemp -d /tmp/x/d.XXXXXX); cp /tmp/m/*.qnt $d; cd $d
  [ $1 = none ] || sed -i -E "s/(pure val FAULT[^=]*= )\"[^\"]*\"/\1\"$1\"/" way_a_fault.qnt
  timeout 150 /tmp/quint test $2 --backend=rust --match="$3" --max-samples=20 < /dev/null > out 2>&1; echo "RUN $1 $2 exit=$?"; grep -E '^ +(ok|[0-9]+\)) |QNT[0-9]+|error' out | cut -c1-200 | sed "s/^/RUN $1 | /"
}
search() { # <label> <threads> <file> <steps> <samples> <seed> <init or -> <property>...
  local label=$1 threads=$2 file=$3 steps=$4 samples=$5 seed=$6 change=$7 d c n s; shift 7; d=$(mktemp -d /tmp/x/d.XXXXXX)
  cp /tmp/m/*.qnt $d; cd $d
  [ "$change" = - ] || CHANGE=$change perl -0pi -e 's/  action init: bool = .*?(?=\n  action step)/  action init: bool = $ENV{CHANGE}/s' $file
  while [ $# -gt 0 ]; do
    s=$(date +%s); timeout 1500 /tmp/quint run $file --backend=rust --n-threads=$threads --max-steps=$steps --max-samples=$samples --seed=$seed --invariants "$@" < /dev/null > out 2>&1; c=$?
    echo "SEARCH $label seed=$seed threads=$threads samples=$samples steps=$steps props=$# exit=$c $(( $(date +%s)-s )) s $(grep -oE 'Found an issue \([^)]*\)|❌ \w+|No violation found \([^)]*\)|error: .{0,80}' out | tr '\n' ' ') states=$(grep -c '^\[State' out)"
    [ $c = 0 ] && break
    n=$(grep -oE '❌ \w+' out | head -1 | cut -c5-); [ -n "$n" ] || { tail -5 out | cut -c1-300; break; }
    echo "KEEP $label-$seed-$n $(gzip -9c out | base64 -w0)"
    a=(); for p in "$@"; do [ "$p" = "$n" ] || a+=("$p"); done; [ ${#a[@]} -lt $# ] || break; set -- "${a[@]}"
  done
  cd /; rm -rf $d
}
n_done=0
more() {
for r in allowedEndedAndGapBetween brokenCopyStands brokenNoGapBetween brokenGapOfOtherSession brokenGapBeforeCopy brokenGapThatNamesTheLog seenOnlyBeforeTheCopyEnds secondGapWhileCopyStandsTest secondGapWhileCopyStandsShape; do runs none gap_once_5c_test.qnt "^$r"; done
for f in gap-all-again row-lost-keeps-mark gap-not-in-row; do runs $f gap_once_5c_test.qnt '^secondGap'; done
runs none way_a_row_loss_3_test.qnt '^agedBefore'; runs none way_a_open_both_1_test.qnt '^(pageAt|lookAfter)'
runs none way_a_open_both_2_test.qnt '^(pageAt|lookAfter)'
runs gap-not-in-row way_a_gap_2_test.qnt '^gapNotInRow'; runs gap-all-again way_a_gap_4_test.qnt '^gapServedAgain'
}
while IFS=$'\t' read -r -a a <&3; do search "${a[@]}"; [ $((++n_done)) = 7 ] && more; done 3< /tmp/p/table; echo "ALL DONE"
