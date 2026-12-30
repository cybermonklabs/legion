# slow.sh ORDERS SEED...: the search with slow saves, many orders. KEEP=1 keeps the binary.
R=/legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy; O=/legion/scratch/tmp/core62/topics/r2; n=$1; shift; cd $R
if [ -z "$KEEP" ]; then rm -f $O/slow.test; ( flock 8; GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB go test -c -vet=off -o $O/slow.test ./nativeclient 8>&- 2>&1 | head -30 ) 8>/legion/scratch/tmp/infra9024-compile6.lock; fi
cd nativeclient; for s in "$@"; do echo "== seed $s"; $O/slow.test -test.run TestFollows_RandomOrders -slow-follow-orders $n -slow-follow-seed $s -test.timeout 30m -test.v 2>&1 | grep -E '^--- |_test.go' | cut -c1-900; done
