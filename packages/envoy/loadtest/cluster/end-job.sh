#!/usr/bin/env bash
# end-job.sh --campaign ID --at TIME --namespace NS --image REF@sha256:DIGEST --instance-prefix P --tool-configmap NAME --tool-key KEY
#            [--after-lead SECONDS] [--after-wait SECONDS] [--keep-copy d<dump>-c<copy>] [--context CONTEXT] [--create]
# The Job clean-<ID>, which deletes everything of the campaign with no process outside the cluster: at TIME at the latest, and before that where no
# leading Job runs, --after-lead (7200) after the last one ended or failed, or --after-wait (43200) after it stopped to wait or went away. A leading Job
# is one of the campaign's Jobs with the label dispatch-loadtest/role=campaign-lead, on its pod too, whose podFailurePolicy fails it on the end codes that
# wait. Start this BEFORE the leading Job. Without --create it prints the Job and makes nothing. With it, it returns once the Job's pod has read the
# namespace. The prefix, the ConfigMap and the key are those of cluster.sh instance. --keep-copy, the campaign's own -keep-copy, leaves that prepared copy's
# instance and its Secret, where the copy is finished: who clones it deletes them, and the deployment's sweeper at the copy's delete time.
# To end the campaign at once: kubectl annotate job clean-<ID> campaign-end/started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# To move the end: delete the Job clean-<ID> and start this again.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
refuse() { echo "end-job.sh: $*; nothing was made" >&2; exit 2; }
declare -A given=([after-lead]=7200 [after-wait]=43200 [context]="" [keep-copy]="")
required=(campaign at namespace image instance-prefix tool-configmap tool-key)
create=""
while (($#)); do
  option=${1#--}
  if [ "$1" = --create ]; then create=1; shift; continue; fi
  [[ $1 == --* && " ${required[*]} after-lead after-wait context keep-copy " == *" $option "* ]] || refuse "$1 is not an option"
  (($# > 1)) || refuse "$1 has no value"
  given[$option]=$2
  shift 2
done
for option in "${required[@]}"; do [ -n "${given[$option]:-}" ] || refuse "--$option is required"; done
keep=${given[keep-copy]} id=${given[campaign]} at=${given[at]} after=${given[after-lead]} wait=${given[after-wait]} ns=${given[namespace]}
[[ $id =~ ^c[0-9a-f]{4}$ ]] || refuse "--campaign '$id' is not c and 4 hex digits"
[[ $at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && end=$(date -u -d "$at" +%s 2>/dev/null) || refuse "--at '$at' is no time YYYY-MM-DDTHH:MM:SSZ"
[[ $after =~ ^[0-9]{1,6}$ && $wait =~ ^[0-9]{1,6}$ ]] || refuse "--after-lead '$after' or --after-wait '$wait' is no number of seconds"
[[ $keep =~ ^(d[1-9][0-9]*-c[1-9][0-9]*)?$ ]] || refuse "--keep-copy '$keep' is not d<dump>-c<copy>"
[[ ${given[image]} =~ ^[^@]+@sha256:[0-9a-f]{64}$ ]] || refuse "--image '${given[image]}' is no image by digest"
[[ ${given[instance-prefix]} =~ ^[a-z][a-z0-9-]*-$ ]] || refuse "--instance-prefix '${given[instance-prefix]}' is no instance-name prefix that ends with '-'"
((end > $(date +%s))) || refuse "--at $at has passed"
sql_image=$(sed -n 's/^SCRATCH_SQL_IMAGE_DEFAULT=//p' "$here/cluster.sh")
[ -n "$sql_image" ] || refuse "cluster.sh beside this names no SCRATCH_SQL_IMAGE_DEFAULT"
K() { kubectl ${given[context]:+--context "${given[context]}"} -n "$ns" "$@"; }

ready_tier=db-custom-2-7680 # campaign.go's campaignReadyTier, on which a ready copy waits for its clones
# job: prints the Job. It has no podFailurePolicy: with one, Kubernetes would make the next pod only once the one on a lost node is known to have failed.
job() {
  jq -n --arg id "$id" --arg ns "$ns" --arg at "$at" --arg after "$after" --arg wait "$wait" --arg image "${given[image]}" --arg sql "$sql_image" \
    --arg prefix "${given[instance-prefix]}" --arg configmap "${given[tool-configmap]}" --arg key "${given[tool-key]}" \
    --arg keep "$keep" --arg ready "$ready_tier" --argjson deadline "$((end - $(date +%s) + 4 * 3600))" --rawfile code "$here/campaign-end.sh" --rawfile clear "$here/clear-instances.py" '
    def amounts($memory): {cpu: "500m", memory: $memory, "ephemeral-storage": "128Mi"} | {requests: ., limits: .};
    def environment: to_entries | map({name: .key, value: .value});
    {labels: {"dispatch-loadtest/role": "campaign-end", "dispatch-loadtest/run": ("clean-" + $id)},
      annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}} as $meta
    | def made($name; $spec; $pod): {apiVersion: "batch/v1", kind: "Job", metadata: ($meta + {namespace: $ns} + $name),
        spec: ({ttlSecondsAfterFinished: 604800, podReplacementPolicy: "TerminatingOrFailed"} + $spec
          + {template: {metadata: $meta, spec: ({restartPolicy: "Never", automountServiceAccountToken: true, enableServiceLinks: false, terminationGracePeriodSeconds: 5} + $pod)}})};
      made({generateName: ("clean-" + $id + "-sql-")}; {backoffLimit: 3, activeDeadlineSeconds: 3000}; {
        serviceAccountName: "dispatch-copy-restore", hostAliases: [{ip: "199.36.153.8", hostnames: ["sqladmin.googleapis.com"]}],
        containers: [{name: "scratch-sql", image: $sql, command: ["python3", "-c", $clear, $id, $prefix, $keep, $ready, ("/opt/dispatch-scratch-sql/" + $key)],
          env: ({DISPATCH_SCRATCH_WAIT: "2700"} | environment), resources: amounts("512Mi"), volumeMounts: [{name: "tool", mountPath: "/opt/dispatch-scratch-sql", readOnly: true}]}],
        volumes: [{name: "tool", configMap: {name: $configmap}}]}) as $tool
    | made({name: ("clean-" + $id)}; {backoffLimit: 20, activeDeadlineSeconds: $deadline}; {
        serviceAccountName: "dispatch-scratch-runner",
        containers: [{name: "cluster", image: $image, command: ["bash", "-c", $code, "campaign-end"], resources: amounts("768Mi"),
          env: ({CAMPAIGN: $id, AT: $at, AFTER_LEAD: $after, AFTER_WAIT: $wait, NAMESPACE: $ns, KEEP: $keep, SELF: ("clean-" + $id), TOOL_JOB: ($tool | tojson)} | environment)}]})'
}
made=$(job)
[ -n "$create" ] || { printf '%s\n' "$made"; exit; }

names=$(K get jobs.batch,statefulsets.apps,deployments.apps,pods,services,configmaps,secrets,persistentvolumeclaims,volumesnapshots.snapshot.storage.k8s.io -o name |
  { grep -E "^[^/]+/(migrate-|dispatch-copy-|dispatch-copy-prepared-|word-|data-)?$id[^-]" || (($? == 1)); }) || refuse "the namespace could not be listed"
[ -z "$names" ] || refuse "$id is the beginning of another name: $(tr '\n' ' ' <<<"$names")"
K create -f - <<<"$made"
K wait --for=jsonpath='{.status.ready}'=1 "job/clean-$id" --timeout=600s >/dev/null ||
  { echo "end-job.sh: clean-$id was made, but its pod does not run after 10 minutes; do not start the leading Job" >&2; exit 1; }
for _ in {1..60}; do
  [[ $(K logs "job/clean-$id" 2>/dev/null) == *"READS the namespace"* ]] || { sleep 5; continue; }
  echo "end-job.sh: clean-$id runs and reads the namespace; it deletes campaign $id at $at at the latest, $after s after its leading Job ended, $wait s after it stopped to wait; the leading Job may start now"
  exit
done
echo "end-job.sh: clean-$id runs, but it has not read the namespace after 5 minutes; do not start the leading Job" >&2
exit 1
