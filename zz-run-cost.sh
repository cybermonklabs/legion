set -u
O=/work/tmp/cost; mkdir -p $O; export GOFLAGS=-buildvcs=false
(cd packages/envoy && go test -c -o $O/ours ./internal/cipher/natscallout) || exit 70
(cd zz-main/packages/envoy && go test -c -o $O/main ./internal/cipher/natscallout) || exit 70
nproc
for i in $(seq 1 30); do
  a=main b=ours; [ $((i % 2)) = 0 ] && { a=ours; b=main; }
  for s in $a $b; do d=packages/envoy; [ $s = main ] && d=zz-main/packages/envoy
    (cd $d/internal/cipher/natscallout && SIDE_NAME=$s $O/$s -test.run '^TestZZStartCost$' 2>&1 | grep -a '^COST\|FAIL\|panic\|_test.go' | sed "s/^COST/COST $i/")
  done
done
