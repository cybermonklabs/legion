#!/bin/bash
export LEGION_REMOTE_TEST_SRC_BUNDLE=off; cd /legion/scratch/tmp/infra9913-rev-clean2/jab_b1; i=0; e=70
while [ $e = 70 ] && [ $i -lt 4 ]; do i=$((i+1)); rm -f all.log
"$LEGION_REMOTE_TEST" --ref 0d9200258ee959a2f3a9b8f602de0b053e7144e7 --title "INFRA-9913 review: clean-up joined with main, kept messages" --cpus 20 --mem 40Gi --tail 400 --out /legion/scratch/tmp/infra9913-rev-clean2/jab_b1/all.log --sh "$(cat job.sh)" > all.out 2>&1; e=$?; [ $e != 70 ] || sleep 15; done
echo "tries $i exit $e $(date -u +%T)" > all.done
