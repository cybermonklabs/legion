set -u
O=/work/tmp/sides; mkdir -p $O; export GOFLAGS=-buildvcs=false
(cd packages/envoy && go build -tags cipher_test_time_unit -o $O/ours ./cmd/cipherd) || exit 70
(cd zz-main/packages/envoy && go build -tags cipher_test_time_unit -o $O/main ./cmd/cipherd) || exit 70
ls -l $O; nproc
for s in main ours; do for i in 1 2 3; do GODEBUG=inittrace=1 $O/$s policy-head --against /nonexistent 2>&1 | grep '^init ' | awk -v s=$s '{t+=$5; a+=$8; n++} END{printf "INIT %s packages %d, %.2f ms, %d bytes\n",s,n,t,a}'; done; GODEBUG=inittrace=1 $O/$s policy-head --against /nonexistent 2>&1 | grep '^init ' | sort -k5 -n -r | head -12 | sed "s/^/INITTOP $s /"; done
(cd packages/envoy && go test -c -o $O/t-ours ./cmd/cipherd) && (cd zz-main/packages/envoy && go test -c -o $O/t-main ./cmd/cipherd) || exit 70
cd packages/envoy/cmd/cipherd
export SIDE_MAIN=$O/main SIDE_OURS=$O/ours SIDE_ROUNDS=${SIDE_ROUNDS:-60} SIDE_TRADES=${SIDE_TRADES:-41}
$O/t-ours -test.run '^TestZZSides$' -test.timeout 40m -test.v 2>&1 | grep -a '^ROW\|^--- \|FAIL\|panic\|_test.go:' | cut -c1-400
