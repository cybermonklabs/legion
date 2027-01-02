#!/bin/bash
H=$1 D=/legion/scratch/tmp/i7055/scratch/$2; mkdir -p "$D"; cd /legion/scratch/tmp/i7055/scratch || exit 2
L=$(cat lib.labels lib.extra | grep '^//' | sort -u)
S=$(echo "$L" | grep -E "tests/(sight|conversations)"); A=$(echo "$L" | grep "internal/dispatch/" | grep -vE "tests/(sight|conversations)"); N=$(echo "$L" | grep "/nativeclient"); B=$(echo "$L" | grep -v "internal/dispatch/" | grep -v "/nativeclient")
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/a.log" $A > "$D/a.out" 2>&1 &
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/s.log" $S > "$D/s.out" 2>&1 &
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/b.log" $B > "$D/b.out" 2>&1 &
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/n.log" $N > "$D/n.out" 2>&1 &
wait
for x in a s b n; do echo "$x: $(LC_ALL=C grep -aoE "[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}" "$D/$x.out" | head -1) passed $(LC_ALL=C grep -ac PASSED "$D/$x.out")"; LC_ALL=C grep -aE "^//.*(FAILED|TIMEOUT|NO STATUS)" "$D/$x.out" | cut -c1-160; done
