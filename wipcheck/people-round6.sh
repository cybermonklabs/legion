#!/usr/bin/env bash
# people-round6.sh: vet, the packages and the live tests of both sets, then the rows of the set's own layout on the condition from before
set -uo pipefail; export GOMAXPROCS=12
bash wipcheck/people-cut2-short.sh; a=$?
f=packages/envoy/internal/cipher/natscallout/placement.go
sed -i 's/	if d.NeedsLayout != (step == natslayout.StepNative) {/	if d.NeedsLayout \&\& step == natslayout.StepNone {/' $f; grep -c 'd.NeedsLayout && step == natslayout.StepNone' $f
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestAServerThatHasToNameItsLayoutLetsNobodyInWithoutIt$' ./internal/cipher/natscallout >/tmp/old.log 2>&1; o=$?
echo "R6_OLD_CONDITION_EXIT $o (1 is right)"; grep -aE '^ *--- (PASS|FAIL)' /tmp/old.log | cut -c1-160
[ $a = 0 ] && [ $o = 1 ]; r=$?; echo "R6_EXIT $r"; exit $r
