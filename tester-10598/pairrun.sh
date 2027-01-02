# pairrun.sh <timing|default> [<commit> <name>] : the two-build target at the base (without 5e645c737c) and at the head, two runs each at one time, and their artifacts
H=$TMPDIR/tester10598; k=$1; T=//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
O=(); [ $k = timing ] && O=(--class build-timing-c4d --request-limits --cpus 16 --mem 48Gi --work-disk 96Gi)
OLD=77da914969b86e07455346ef46d4f9982261bbdb; NEW=7b9197f781719db06f6e66b681cab0bff1f91c5f
one() { # name commit
  "$LEGION_REMOTE_TEST" --ref $2 "${O[@]}" --bazel $T --out $H/runs/$1.log > $H/runs/$1.out 2>&1; e=$?
  u=$(grep -aoh 'gs://[^ ,]*artifacts.tar.gz' $H/runs/$1.out $H/runs/$1.log | head -1)
  mkdir -p $H/runs/art-$1; [ -n "$u" ] && gcloud storage cp "$u" $H/runs/art-$1/a.tgz >/dev/null 2>&1 && tar -xzf $H/runs/art-$1/a.tgz -C $H/runs/art-$1
  echo "$1 exit $e $(grep -aohE 'run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*' $H/runs/$1.out | head -1) node $(grep -aoE 'on node [^ ]*' $H/runs/$1.out | head -1) | $(grep -aE "^$T" $H/runs/$1.log | head -1 | cut -c50-)"
  [ $e -gt 3 ] && tail -4 $H/runs/$1.out | cut -c1-300; }
if [ -n "$2" ]; then for i in 1 2; do one two-$k-$3$i $2 & done; wait; exit; fi
for i in 1 2; do one two-$k-old$i $OLD & one two-$k-new$i $NEW & done; wait
