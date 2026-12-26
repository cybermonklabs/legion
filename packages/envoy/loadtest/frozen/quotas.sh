#!/usr/bin/env bash
# quotas.sh [out dir]: reads every limit that bounds the frozen run's timed Jobs at once, into
# <out dir> (default quotas/<UTC time>), and prints one summary line a limit. The manager is the
# MultiKueue cluster ($TMPDIR/multikueue-kubeconfig); the worker is the cluster this pod runs in
# (env -u KUBECONFIG), which is MultiKueue cluster "dispatch", the one worker of the timed Jobs'
# queue. The timed Jobs' LocalQueue is the one the manager's server dry run fills in:
# build-on-demand-dispatch.
set -uo pipefail
: "${GKE_PROJECT:?quotas.sh: GKE_PROJECT must name the private cloud project}"
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/quotas/$(date -u +%Y%m%dT%H%M%SZ)}
mkdir -p "$out"
manager=(env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl)
worker=(env -u KUBECONFIG kubectl)
lq=build-on-demand-dispatch
project=$GKE_PROJECT region=us-west1 cluster=dispatch

"${manager[@]}" -n builds get localqueue "$lq" -o json > "$out/manager-localqueue.json"
cq=$(jq -r .spec.clusterQueue "$out/manager-localqueue.json")
"${manager[@]}" get clusterqueue "$cq" -o json > "$out/manager-clusterqueue.json"
cohort=$(jq -r .spec.cohortName "$out/manager-clusterqueue.json")
"${manager[@]}" get cohort "$cohort" -o json > "$out/manager-cohort.json"
"${manager[@]}" get clusterqueues -o json > "$out/manager-clusterqueues.json"
check=$(jq -r '.spec.admissionChecksStrategy.admissionChecks[0].name' "$out/manager-clusterqueue.json")
"${manager[@]}" get admissioncheck "$check" -o json > "$out/manager-admissioncheck.json"
"${manager[@]}" get multikueueconfig "$(jq -r .spec.parameters.name "$out/manager-admissioncheck.json")" -o json > "$out/manager-multikueueconfig.json"
"${manager[@]}" -n builds get resourcequota -o json > "$out/manager-resourcequota.json"
"${manager[@]}" -n builds get limitrange -o json > "$out/manager-limitrange.json"
"${worker[@]}" -n builds describe resourcequota > "$out/worker-resourcequota.txt"
"${worker[@]}" -n builds get limitrange -o json > "$out/worker-limitrange.json"
"${worker[@]}" -n builds get localqueue "$lq" -o json > "$out/worker-localqueue.json"
config=$("${worker[@]}" -n kueue-system get configmaps -o json | jq -r '[.items[] | select(.metadata.name | startswith("kueue-manager-config"))] | sort_by(.metadata.creationTimestamp) | last | .metadata.name')
"${worker[@]}" -n kueue-system get configmap "$config" -o json | jq -r '.data | to_entries[0].value' > "$out/worker-kueue-config.yaml"
"${worker[@]}" get computeclass default -o json > "$out/worker-computeclass-default.json"
"${worker[@]}" get nodes -L node.kubernetes.io/instance-type,cloud.google.com/gke-nodepool,topology.kubernetes.io/zone --no-headers > "$out/worker-nodes.txt"
gcloud container clusters describe "$cluster" --location "$region" --project "$project" --format=json > "$out/gke-cluster.json"
gcloud compute regions describe "$region" --project "$project" --format=json > "$out/gce-region.json"
tok=$(curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
curl -sS -H @- "https://cloudquotas.googleapis.com/v1/projects/$project/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region" > "$out/cloudquotas-cpus-per-vm-family.json" <<< "Authorization: Bearer $tok"
curl -sS -G -H @- "https://monitoring.googleapis.com/v3/projects/$project/timeSeries" \
  --data-urlencode "filter=metric.type=\"compute.googleapis.com/quota/cpus_per_vm_family/usage\" AND resource.labels.location=\"$region\"" \
  --data-urlencode "interval.startTime=$(date -u -d '-30 min' +%FT%TZ)" --data-urlencode "interval.endTime=$(date -u +%FT%TZ)" \
  --data-urlencode 'aggregation.alignmentPeriod=1800s' --data-urlencode 'aggregation.perSeriesAligner=ALIGN_MAX' \
  > "$out/monitoring-cpus-per-vm-family.json" <<< "Authorization: Bearer $tok"

cpu() { jq -r --arg f "$2" '[.status.flavorsUsage[]? | select(.name == $f) | .resources[] | select(.name == "cpu") | .total][0] // "0"' "$1"; }
cores() { awk -v q="$1" 'BEGIN { if (q ~ /m$/) print substr(q, 1, length(q) - 1) / 1000; else print q + 0 }'; }
flavor=$(jq -r '.spec.resourceGroups[0].flavors[0].name' "$out/manager-clusterqueue.json")
used=$(jq -r --arg c "$cohort" --arg f "$flavor" '[.items[] | select(.spec.cohortName == $c) | .status.flavorsUsage[]? | select(.name == $f)
  | .resources[] | select(.name == "cpu") | .total] | .[]' "$out/manager-clusterqueues.json" | while read -r q; do cores "$q"; done | awk '{s += $1} END {print s + 0}')
echo "READ at $(date -u +%FT%TZ) into $out"
echo "MANAGER localqueue=$lq clusterqueue=$cq nominal_cpu=$(jq -r '.spec.resourceGroups[0].flavors[0].resources[] | select(.name == "cpu") | .nominalQuota' "$out/manager-clusterqueue.json") flavor=$flavor used_cpu=$(cores "$(cpu "$out/manager-clusterqueue.json" "$flavor")") borrowing=$(jq -r '.spec.preemption | tojson' "$out/manager-clusterqueue.json") strategy=$(jq -r .spec.queueingStrategy "$out/manager-clusterqueue.json")"
echo "MANAGER cohort=$cohort $flavor nominal_cpu=$(jq -r --arg f "$flavor" '.spec.resourceGroups[0].flavors[] | select(.name == $f) | .resources[] | select(.name == "cpu") | .nominalQuota' "$out/manager-cohort.json") used_by_its_clusterqueues_cpu=$used"
echo "MANAGER admissioncheck=$check workers=$(jq -r '.spec.clusters | join(",")' "$out/manager-multikueueconfig.json") resourcequota_items=$(jq '.items | length' "$out/manager-resourcequota.json") limitrange_items=$(jq '.items | length' "$out/manager-limitrange.json")"
echo "WORKER resourcequota: $(awk 'NR > 4 && NF == 3 {printf "%s %s/%s; ", $1, $2, $3}' "$out/worker-resourcequota.txt")"
echo "WORKER limitrange: $(jq -c '[.items[].spec.limits[]]' "$out/worker-limitrange.json")"
echo "WORKER kueue $config waitForPodsReady: $(sed -n '/^waitForPodsReady:/,/^[a-zA-Z]/p' "$out/worker-kueue-config.yaml" | grep -E 'timeout|blockAdmission|backoff' | tr -s ' ' | paste -sd' ')"
echo "GKE $cluster autopilot=$(jq -r .autopilot.enabled "$out/gke-cluster.json") nap_limits=$(jq -c '[.autoscaling.resourceLimits[]? | select(.resourceType == "cpu" or .resourceType == "memory") | {(.resourceType): .maximum}] | add' "$out/gke-cluster.json") c4d-highmem-96_pools=$(jq -r '[.nodePools[] | select(.config.machineType == "c4d-highmem-96") | "\(.name) max_nodes=\(.autoscaling.maxNodeCount)"] | join(",")' "$out/gke-cluster.json")"
jq -r --arg r "$region" '.dimensionsInfos[] | select(.dimensions.region == $r and .dimensions.vm_family != null) | [.dimensions.vm_family, .details.value] | @tsv' "$out/cloudquotas-cpus-per-vm-family.json" | sort > "$out/family-limits.tsv"
jq -r --arg p "$project" '.timeSeries[]? | select(.resource.labels.project_id == $p) | [.metric.labels.vm_family, (.points[0].value.int64Value), .points[0].interval.endTime] | @tsv' "$out/monitoring-cpus-per-vm-family.json" | sort > "$out/family-usage.tsv"
join -t $'\t' -a 1 "$out/family-limits.tsv" "$out/family-usage.tsv" | awk -F'\t' '{printf "GCE %s cpus_per_vm_family %s limit=%s used=%s free=%s\n", "'"$region"'", $1, $2, ($3 == "" ? "unread" : $3), ($3 == "" ? "unread" : $2 - $3)}'
jq -r '.quotas[] | select(.metric | test("^(CPUS|N2_CPUS|N2D_CPUS|C2_CPUS|C2D_CPUS|C3_CPUS|E2_CPUS|T2D_CPUS|INSTANCES|SSD_TOTAL_GB)$")) | "GCE region \(.metric) limit=\(.limit) used=\(.usage) free=\(.limit - .usage)"' "$out/gce-region.json"
echo "NODES c4d-highmem-96 now: $(awk '$6 == "c4d-highmem-96" {printf "%s(%s) ", $1, $8}' "$out/worker-nodes.txt")"
echo "COMPUTECLASS default whenUnsatisfiable=$(jq -r .spec.whenUnsatisfiable "$out/worker-computeclass-default.json") families_in_order=$(jq -r '[.spec.priorities[] | (.machineType // .machineFamily) | split("-")[0]] | reduce .[] as $f ([]; if index($f) then . else . + [$f] end) | join(",")' "$out/worker-computeclass-default.json") first=$(jq -r '.spec.priorities[0].machineType' "$out/worker-computeclass-default.json") boot_disk_gb=$(jq -r '.spec.priorities[0].storage.bootDiskSize' "$out/worker-computeclass-default.json")"
