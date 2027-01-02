#!/bin/bash
export LEGION_REMOTE_TEST_SRC_BUNDLE=off; cd /legion/scratch/tmp/infra9913-rev-clean2/j46renew; i=0; e=70
while [ $e = 70 ] && [ $i -lt 4 ]; do i=$((i+1)); rm -f all.log
"$LEGION_REMOTE_TEST" --ref 0788b130d2c4ba887e43e17cebe77468db7cb811 --title "INFRA-9913 review: a refused and renewed session gives its role back" --cpus 20 --mem 40Gi --tail 260 --out /legion/scratch/tmp/infra9913-rev-clean2/j46renew/all.log --sh "$(cat job.sh)" > all.out 2>&1; e=$?; [ $e != 70 ] || sleep 15; done
echo "tries $i exit $e $(date -u +%T)" > all.done
