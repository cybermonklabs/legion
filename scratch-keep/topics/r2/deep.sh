R=/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy; O=/legion/scratch/tmp/core62/topics/r2; F=${1:-deep_two_test.go}
echo "{\"Replace\":{\"$R/nativeclient/zz_$F\":\"$O/$F\"}}" > $O/deep.json; cd $R; rm -f $O/deep.test
( flock 8; GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -c -vet=off -overlay $O/deep.json -o $O/deep.test ./nativeclient 8>&- 2>&1 | head -30 ) 8>/legion/scratch/tmp/infra9024-compile6.lock
cd nativeclient; $O/deep.test -test.run "${2:-TestDeepTwo}" -test.v 2>&1 | grep -v '^=== ' | sed -E 's/^ *zz_[a-z_]*_test.go:[0-9]+: //' | cut -c1-520
