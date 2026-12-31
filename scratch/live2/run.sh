#!/bin/bash
# run.sh <archive number> <commit on GitHub> <program> <name of the log> [cases]: one program's live run as a Job.
P=$(awk '1' /work/infra-8609/dispatch-acp/live2/pin-$1)
c=${5:-rejoin,away,stopped2,setting}
/opt/legion-remote-test/legion-remote-test.sh --owner engineering --project infra --title "INFRA-8609 the live view over the relay with the real $3" \
  --ref "$2" --out /work/infra-8609/dispatch-acp/live2/runs/$4.log --cpus ${CPUS:-4} --mem ${MEM:-12Gi} --omp --model-gateway --model-audience model-gateway-gce --expected-tokens 1500000 \
  --artifacts /work/tmp/live2-art \
  --input "ep-live.tgz=infra-8609-da-live2-$1.tgz#$P" \
  --sh "d=\$(mktemp -d) && tar -xzf \$RT_INPUTS/ep-live.tgz -C \$d && bash \$d/job.sh $3:$c" > /work/infra-8609/dispatch-acp/live2/runs/$4.said 2>&1
echo "exit $?"
awk '/^MEMORY|^PAGES|^measure:|^AT | PASS | FAIL |==|TRACE|^ +[0-9.]+ .*(hub|file|kind)|passed,|UNKNOWN|ends:|what ended/ {print substr($0,1,420)}' /work/infra-8609/dispatch-acp/live2/runs/$4.log | awk 'NR<=130'
date -u +%H:%MZ
