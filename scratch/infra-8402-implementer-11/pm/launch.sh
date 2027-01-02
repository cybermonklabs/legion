#!/usr/bin/env bash
. /legion/scratch/tmp/mirror.env
set -u
which=$1; H=$(cat $TMPDIR/pm/head.sha); D=$(cat $TMPDIR/pm/r2.dir); J=$TMPDIR/pm/job
case $which in
  random) set -- --second-ref 18b283ff099cdb06a54104cfc7af10721701e17c --sh "$(cat $J/random.sh)" --cpus 8 --mem 24Gi ;;
  rev) set -- --second-ref 18b283ff099cdb06a54104cfc7af10721701e17c --sh "$(sed "s/in SEEDS;/in ${SEEDS:-700};/" $J/rev.sh)" --cpus 8 --mem 24Gi ;;
  checks) set -- --sh "$(cat $J/checks.sh)" --cpus 8 --mem 24Gi ;;
  controls) set -- --second-ref adf5137f5edc1de53893cfc0420a3f244cc883d7 --sh "$(cat $J/controls.sh)" --cpus 8 --mem 24Gi ;;
  page) set -- --second-ref 18b283ff099cdb06a54104cfc7af10721701e17c --sh "$(cat $J/page.sh)" --cpus 16 --cpu-request 8 --mem 40Gi --deadline 7200 ;;
  count2) set -- --second-ref 18b283ff099cdb06a54104cfc7af10721701e17c --sh "$(cat $J/count2.sh)" --cpus 8 --mem 16Gi ;;
  browser) set -- --second-ref 4618bd6750d1afd9fcc2fdac0892adec4104a80e --browser --sh "$(cat $J/browser.sh)" --cpus 8 --mem 24Gi ;;
  all) set -- --second-ref 4618bd6750d1afd9fcc2fdac0892adec4104a80e --input proof=infra-8402-writer-proof-1.tgz#1798866610290019@8f7725eeb8dc1275884342cc56ffe170dcdeb498021a726980b196e534e9086d --sh "$(cat $J/all.sh)" --cpus 16 --cpu-request 8 --mem 48Gi --deadline 10800 ;;
esac
"$LEGION_REMOTE_TEST" --ref $H "$@" --artifacts /work/rows --out $D/$which-${H:0:8}.log > $D/$which-${H:0:8}.out 2>&1
echo "$which at $H exit $?"
grep -aE '^SEEN|✓|✘|^== |typecheck exit|gen exit|^[-+] |three files exit|^\(fail\)|^ *[0-9]+ (pass|fail)|^ "|^## |^SERVER|^FOUR|^tests exit|^checks exit|^COUNT|^count built' $D/$which-${H:0:8}.log | cut -c1-240 | head -150
[ $which = all ] && tail -45 $D/all-${H:0:8}.log | cut -c1-240
grep -aoE 'run [0-9]{8}T[0-9]{6}Z-[0-9a-f]+-[0-9a-f]+|results/legion/[^ ]*' $D/$which-${H:0:8}.out $D/$which-${H:0:8}.log | sort -u | head -4
tail -3 $D/$which-${H:0:8}.out | cut -c1-300
