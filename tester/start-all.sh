set -eu
ref=$1 newest=$2 floor=${4:-legion-envoy-v65.6.0}
d=$TMPDIR/test10507-small-rows; short=${ref:0:8}
[ ${#ref} = 40 ] || { echo "give the full commit"; exit 2; }
z() { gzip -9 < "$d/$1" | base64 -w0; }
go() {
  out=$1 script=$2; shift 2
  "$LEGION_REMOTE_TEST" --ref "$ref" --cpus 12 --cpu-request 6 --mem 32Gi --work-disk 96Gi --deadline 7200 --out "$d/$out-$short${PART:-}.${LOGTAG:-}.log" --tail 6 --sh "$(for v in "$@"; do printf "%s='%s'\n" "${v%%=*}" "$(z "${v#*=}")"; done)
NEWEST='$newest'
FLOOR='$floor'
TAGS='${TAGS:-}'
DIRECT='${DIRECT:-}'
BASE='${BASE:-}'
SKIP_PRUNE='${SKIP_PRUNE:-}'
SKIP_TAIL='${SKIP_TAIL:-}'
NO_HELD='${NO_HELD:-}'
NO_KEPT='${NO_KEPT:-}'
ONLY_KEPT='${ONLY_KEPT:-}'
ONLY_RESTARTS='${ONLY_RESTARTS:-}'
$(cat "$d/$script")"
}
case $3 in
  kept) go kept remote-kept.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ;;
  tester) go tester remote-tester.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ZT=zz_tester_test.go ZC=zz_cutoff_test.go ;;
  all) go all remote-all.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ZT=zz_tester_test.go ZC=zz_cutoff_test.go ZG=zz_going_test.go ZP=zz_prune_test.go ;;
  queue) go queue remote-queue.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ZT=zz_tester_test.go ZC=zz_cutoff_test.go ;;
  readback) go readback remote-readback.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ZT=zz_tester_test.go ZC=zz_cutoff_test.go ;;
  small) go small remote-small.sh ZG=zz_going_test.go ZP=zz_prune_test.go ;;
  reds) go reds remote-reds.sh ZG=zz_going_test.go ;;
  bridge) go bridge remote-bridge.sh ZZ=zz_kept_test.go ZB=zz_bridge_test.go ;;
  *) echo "kept|tester|small"; exit 2 ;;
esac
