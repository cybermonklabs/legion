run whole-pmdoc "$P" pmdoc.test -test.timeout=20m
grep -aE '_test.go:[0-9]+:' "$OUT/whole-pmdoc.log" | grep -av storetest | cut -c1-240 | sed -n 1,10p
run whole-docs "$D" docs.test -test.timeout=55m
grep -aE '^docs: an edit' "$OUT/whole-docs.log" | head -20
for name in $(grep -aoE '^--- FAIL: [A-Za-z0-9_]+' "$OUT/whole-docs.log" | cut -d' ' -f3); do echo "RED $name"; grep -a -A12 "^=== \(NAME\|RUN\|CONT\) *$name" "$OUT/whole-docs.log" | grep -aE '_test.go:[0-9]+:' | grep -av storetest | cut -c1-400 | sed -n 1,5p; done
