#!/bin/bash
H=$1 D=/legion/scratch/tmp/i7055/scratch/$2; mkdir -p "$D"; cd /legion/scratch/tmp/i7055/scratch || exit 2
M=$(for i in 1 2 3 4 5 6 7 8; do echo "//packages/envoy/scripts:airlock_mutants_apply_part_${i}_test"; done)
A=$(grep -E "cipher/natscallout|cmd/cipherd" own.labels); B=$(grep -vE "cipher/natscallout|cmd/cipherd" own.labels)
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/a.log" $A > "$D/a.out" 2>&1 &
/legion/scratch/tmp/i7055/tools/rt.sh "$H" "$D/b.log" $B $M > "$D/b.out" 2>&1 &
wait
for x in a b; do echo "$x: $(LC_ALL=C grep -aoE "[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}" "$D/$x.out" | head -1) passed $(LC_ALL=C grep -ac PASSED "$D/$x.out")"; LC_ALL=C grep -aE "^//.*(FAILED|TIMEOUT|NO STATUS)" "$D/$x.out" | cut -c1-160; done
