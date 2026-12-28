#!/usr/bin/env bash
# measures the verifier's tests before and after the scan's change on one CPU and compares what the scan finds
W=$PWD/wipcheck; O=$(mktemp -d); cd packages/envoy/natslayout/verify; cp scan_test.go $O/a1; cp native_buckets_test.go $O/a2
go test -count=1 ../../internal/bus -run "Subject|Reduce|Reconcil|Retention" ../../natsgrant ../../natslayout/... ../../natscensus 2>&1 | grep -E "^(ok|FAIL|---)"
go vet . ../../internal/bus ; echo "=== vet rc=$?"
build() { cp $W/dump.txt zz_dump_test.go; go test -c -o $O/$1.test . || exit 1; go test -c -race -o $O/$1.race . 2>/dev/null; rm zz_dump_test.go; }
build after; for f in stream filter_subject session_consumers; do cp ../../internal/bus/$f.go $O/$f.go; cp $W/${f}_before.txt ../../internal/bus/$f.go; done; cp $W/scan_before.txt scan_test.go; cp $W/buckets_before.txt native_buckets_test.go; build before
cp $O/a1 scan_test.go; cp $O/a2 native_buckets_test.go; for f in stream filter_subject session_consumers; do cp $O/$f.go ../../internal/bus/$f.go; done
export GOMAXPROCS=1
for k in before after; do SCAN_DUMP=$O/$k.dump $O/$k.test -test.run TestZZDump -test.v 2>&1 | grep judged; done
cmp $O/before.dump $O/after.dump && echo "=== SAME scan result ($(wc -l < $O/after.dump) lines)"
for i in 1 2 3; do for k in before after; do
  s=$(date +%s.%N); $O/$k.test -test.v -test.skip TestZZDump > $O/$k.txt 2>&1; rc=$?; e=$(date +%s.%N)
  echo "=== $k run $i rc=$rc wall $(awk "BEGIN{print $e - $s}") s"; [ $i = 3 ] && grep -E '^--- ' $O/$k.txt | sort -t'(' -k2 -rn | head -12
done; done
grep -E 'subject-of-a-functions' $O/after.txt
for k in before after; do
  for t in 'TestEveryConstantSubject' 'TestTheVerifierRefuses$|TestTheDeclaredStepsPass|TestTheVerifierRefusesEach'; do
    $O/$k.test -test.run "$t" -test.cpuprofile $O/cpu > /dev/null 2>&1; echo "=== profile $k $t"; go tool pprof -top -cum $O/$k.test $O/cpu 2>/dev/null | head -45 | cut -c1-140
  done
done
