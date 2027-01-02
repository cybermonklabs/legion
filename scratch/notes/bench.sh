set -uo pipefail
# run in packages/envoy on a build machine: this branch against the same code without the rule of the places
D=internal/dispatch/docs
cp ../../scratch/notes/bench_places_test.go.txt $D/zz_bench_places_test.go
go test -c -o /tmp/with.test ./$D || exit 9
sed -i 's/places.KeepPlaces(tree.node, next)/next/; s/places.KeepLostPlaces(beforeTree, tree.node)/tree.node/; s/places := pmdoc.PlaceKeeper/_ = pmdoc.PlaceKeeper/' $D/batch_tree.go
go test -c -o /tmp/without.test ./$D || exit 9
git checkout -- $D/batch_tree.go; rm $D/zz_bench_places_test.go
cd $D
unset GOGC
for round in 1 2 3 4 5; do for which in without with; do /tmp/$which.test -test.run '^$' -test.bench "Benchmark(Places|Accept)" -test.benchtime 5x 2>/tmp/err.txt | grep -aE '^Benchmark(Places|Accept)' | sed "s/^/$which /" ; done; done > /tmp/all.txt
tail -3 /tmp/err.txt
cat /tmp/all.txt
