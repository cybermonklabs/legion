set -eu
d=$TMPDIR/test10507-small-rows; out=$1
ZZ=$(gzip -9 < $d/zz_kept_test.go | base64 -w0); ZT=$(gzip -9 < $d/zz_tester_test.go | base64 -w0)
exec "$LEGION_REMOTE_TEST" --ref e93c0266227e880ba6f694cf7ea99151b5568107 --cpus 12 --cpu-request 6 --mem 32Gi --work-disk 96Gi --deadline 7200 --out "$out" --tail 6 --sh "ZZ='$ZZ'
ZT='$ZT'
NEWEST='legion-envoy-v87.0.0'
$(cat $d/remote-tester.sh)"
