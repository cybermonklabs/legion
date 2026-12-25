#!/usr/bin/env bash
# await-job.sh <job> <out file>: as INFRA-6776's, waits until the manager reports the Job Complete or
# Failed (at most 26 h: the deadline's ceiling, 86400 s, counts from admission, plus a queue's wait),
# then reads its newest pod's whole log from Cloud Logging into the out file (cloudlog.sh). A
# suspended Job is queued, not stuck: this never deletes one.
job=${1:?usage: await-job.sh <job> <out file>} out=${2:?usage: await-job.sh <job> <out file>}
c=''
until [ "$SECONDS" -ge 93600 ]; do
  c=$(KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds get job/"$job" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2>/dev/null)
  case " $c " in *" Complete "* | *" Failed "*) break ;; esac
  sleep 60
done
echo "conditions: $c"
sleep 45
bash "$(dirname "$0")/cloudlog.sh" "$job" "$out"
