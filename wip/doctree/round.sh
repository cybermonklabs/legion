set -uo pipefail
T=$1; O=/work/moved; ROOT=$PWD
git config user.email t@t; git config user.name t
cd packages/envoy
( export GOWORK=off GOFLAGS=-mod=mod
  mkdir -p internal/zza internal/zzm internal/zzp && cp $T/tool/analyse.go internal/zza/main.go && cp $T/tool/move.go internal/zzm/main.go && cp $T/tool/prove.go internal/zzp/main.go && go build -o $O/../tmp/prove ./internal/zzp
  go build -o $O/../tmp/analyse ./internal/zza && go build -o $O/../tmp/move ./internal/zzm ) 2>&1 | tail -20
rm -r internal/zza internal/zzm internal/zzp; git checkout -q go.mod go.sum; git -C $ROOT status --short | head -40 > $O/status.txt
D=./internal/dispatch
echo "== analysis"; /work/tmp/analyse $T/decl.tsv $O $T/config.json 2>&1 | tee $O/analyse.log | tail -40
git add -A; git commit -qm before --allow-empty; cp -r $D/pmdoc /work/tmp/pmdoc-before
echo "== move"; /work/tmp/move $T/config.json $O 2>&1 | tee $O/move.log | tail -60
python3 -I $T/after.py 2>&1 | tee -a $O/move.log
echo "== prove"; /work/tmp/prove /work/tmp/pmdoc-before $D/pmdoc $D/doctree $O/renamed.json $O; head -60 $O/prove-changed.txt; echo "-- lost"; head -40 $O/prove-lost.txt
cd $ROOT; git add -A; git diff --cached --stat HEAD | tail -5; git diff --cached --binary HEAD > $O/move.patch; cd packages/envoy
failed=0
step() { local name=$1; shift; echo "== $name"; "$@" > $O/$name.txt 2>&1; local code=$?; echo "$name exits $code"; grep -v '^go: downloading' $O/$name.txt | head -150; [ $code = 0 ] || failed=1; }
step build-doctree go build -gcflags=-e $D/doctree
step build-pmdoc go build -gcflags=-e $D/pmdoc
step vet-tag go vet -tags testhooks $D/doctree $D/pmdoc
step vet-untagged go vet $D/doctree $D/pmdoc
[ $failed = 0 ] || exit 1
step build-all go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/...
step tests go test -tags testhooks -count=1 -timeout 25m $D/doctree $D/pmdoc/...
step untagged go test -count=1 -timeout 5m -v $D/pmdoc -run '^TestTheProductionBuildRefusesToCreateAStagedElement$'
exit $failed
