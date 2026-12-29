#!/usr/bin/env bash
# m4.sh <full head>: #15475's M4, the groups that main's change since M3 reaches for certain: the scripts (their shell library is the joined file), the two deciding vets, the API with the rules that read every Go file, cmd/dispatch, then outbox's real tests; the other 15 vets last.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane; H=$1; E=$L/${1:0:8}; mkdir -p $E/parts $E/logs
grep -h '^//packages/envoy/scripts:' $L/ff0fdc2e/parts/0b.txt | sort -u > $E/parts/s1.txt; printf '%s\n' //packages/envoy:go_vet_linux //packages/envoy:code_rules_vet > $E/parts/v1.txt; cp $L/129c3d98/parts/a1.txt $E/parts/a1.txt; grep '^//packages/envoy/cmd/dispatch:' $L/7ad9d627/parts/g1.txt > $E/parts/c1.txt; cp $L/7ad9d627/parts/o1.txt $E/parts/o1.txt; cp $L/129c3d98/parts/v3.txt $E/parts/v3.txt
wc -l $E/parts/*.txt
for x in "v1 16" "o1 16" "s1 16" "a1 16" "c1 16" "v3 16"; do set -- $x; bash $L/again.sh $H 15475 $1 $2 & sleep 12; done; wait; echo "$(date -u +%T) all ended"
