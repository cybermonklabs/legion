# abr-vet-all.sh <ref> <branch> <vet name>: pushes the commit and vets all of packages/envoy in five tag sets, with the API files' check.
R=${1:?}; BR=${2:?}; V=${3:?}; I=/legion/scratch/tmp/impl-9354; C=/legion/scratch/tmp/clones/presence-write
H=$(git -C $C rev-parse "$R^{commit}") || exit 1
git -C $C push --force origin "$H:refs/heads/$BR"; echo "push $?"
S='cd packages/envoy; go version; r=0; for t in testhooks testhooks,multiprocess testhooks,twobuild,upkeepbuild testhooks,natslive ""; do go vet ${t:+-tags $t} ./... > /tmp/v 2>&1; e=$?; echo "VET tags ${t:-none} exit $e"; grep -vE "^#|^go: downloading|build constraints exclude all" /tmp/v | head -60; [ $e = 0 ] || r=1; done; go run -tags testhooks ./cmd/dispatch openapi --check; e=$?; echo "OPENAPI check exit $e"; [ $e = 0 ] || r=1; exit $r'
"$LEGION_REMOTE_TEST" --ref "$H" --sh "$S" --cpus 16 --mem 48Gi --title "INFRA-9354 vet $V over all of packages/envoy" --out $I/runs/$V.log > $I/runs/$V.out 2>&1; echo "$V exit $?"
grep -aE '^VET |^OPENAPI|\.go:[0-9]+:[0-9]+|^vet:' $I/runs/$V.log | cut -c1-260 | head -80; grep -aoE 'run 202[0-9][0-9TZ]+-[0-9a-f]{12}-[0-9a-f]+' $I/runs/$V.out | sort -u | head -1; tail -2 $I/runs/$V.out | cut -c1-300
echo "vetted $H"
