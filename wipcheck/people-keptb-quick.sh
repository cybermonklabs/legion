#!/usr/bin/env bash
# people-keptb-quick.sh: vet of login's packages, the plan tests, every clean-up test, and each statement that reads whole tables under the planted fault
cd packages/envoy || exit 1
P="./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/"
a=0; go vet $P || a=1; go vet -tags testhooks $P ./cmd/cipherd/ || a=1; echo "KEPTB_VET_EXIT $a"
go test -tags testhooks -count=3 -timeout 10m -v -run '^(TestASignInFindsItsRows|TestATokenOfACopy|TestACleanUpOf)' ./internal/cipher/logindb/ 2>&1 | grep -E '^ *--- |_test.go:|Error|^ok|FAIL|panic|reads [0-9]+ rows|refused|undefined|cannot'; b=${PIPESTATUS[0]}; echo "KEPTB_PLANS_EXIT $b"
go test -tags testhooks -count=1 -timeout 10m -run 'Sweep|CleanUp' ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/; c=$?; echo "KEPTB_SWEEPS_EXIT $c"
F=internal/cipher/sessionpath/testdata/mutants/nats-session-path-full-reads-allowed.patch
(cd ../.. && patch -p1 -s -i "packages/envoy/$F") && go test -tags testhooks -count=1 -timeout 10m -run '^TestASignInFindsItsRows' ./internal/cipher/logindb/ 2>&1 | grep -oE '[a-z].* reads [0-9]+ rows|plans_kept.*'; d=${PIPESTATUS[0]}; (cd ../.. && patch -R -p1 -s -i "packages/envoy/$F"); echo "KEPTB_FULL_READS_EXIT $d (want 1)"; [ "$d" = 1 ] && d=0 || d=1
echo "KEPTB_QUICK_EXIT $((a+b+c+d))"; exit $((a+b+c+d))
