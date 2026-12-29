#!/bin/bash
# compare.sh <base name> <head name> <cases> <seed>: runs both, prints every changed kind
r=$(cat "$TMPDIR/rev14615r3.path"); d=$r/diff2; b=$1; h=$2
run() { (cd "$d/$1/packages/envoy/cmd/listener" && timeout 400 "$d/$1.test" -test.run '^TestZZVerdicts$' -test.v -zz.cases="$3" -zz.seed="$4" -zz.out="$d/$1-$4.out" $5 > "$d/$1-$4.log" 2>&1); echo "$1 exit $?"; }
[ -f "$d/$b-$4.out" ] && [ "$d/$b-$4.out" -nt "$d/$b.test" ] || run "$b" x "$3" "$4"
run "$h" x "$3" "$4" "-zz.against=$d/$b-$4.out"
echo "== reach"; grep -E 'REACH' "$d/$h-$4.log" | sed 's/^ *zz_diff_test.go:[0-9]*: //' | sort
echo "== changed"; grep CHANGED "$d/$h-$4.log" | sed 's/^ *zz_diff_test.go:[0-9]*: //' | cut -c1-900
echo "== recorded"; grep MISSES "$d/$h-$4.log" | cut -c1-900; grep -c 'recorded {' "$d/$h-$4.log"; grep 'recorded {' -A2 "$d/$h-$4.log" | cut -c1-700 | head -12
