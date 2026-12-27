#!/usr/bin/env bash




set -euo pipefail

job_ttl=3600
workload_wait=600
pod_wait=900
terminated_wait=300
poll=10
ephemeral_storage=10Gi

namespace_file=/var/run/secrets/kubernetes.io/serviceaccount/namespace
run_label_key=pack-memory-run

image=""
namespace=""
node_selector=""
storage_class=""
labels=()
annotations=()
cpu=8
memory=32Gi
disk=300Gi
deadline=28800
prefix=infra-4036-pack-memory-
repo=mozilla-firefox/firefox
walk_file=config/milestone.txt
dry_run=0

usage() {
  cat << 'USAGE'
usage: scripts/e2e/pack-memory-job.sh --image <ref>@sha256:<64 hex>
                                      --node-selector <key=value>[,<key=value>…]
                                      --storage-class <name>
                                      [--namespace <namespace>]
                                      [--label <key=value>]… [--annotation <key=value>]…
                                      [--cpu <quantity>] [--memory <quantity>] [--disk <quantity>]
                                      [--deadline <seconds>] [--prefix <name->]
                                      [--repo <owner>/<name>] [--walk-file <path>] [--dry-run]

  --image          the worker image to measure, by digest.
  --node-selector  the compute class the pod selects; it must admit runtimeClassName: gvisor.
  --storage-class  the storage class of the disk volume the clone goes on.
  --namespace      the namespace to run in; the default is the one the pod's credential names.
  --label          a label on the Job and on its pod template; repeatable.
  --annotation     an annotation on the Job and on its pod template; repeatable.
  --cpu            CPU, request and limit (default 8).
  --memory         memory, request and limit (default 32Gi).
  --disk           the disk volume's size (default 300Gi).
  --deadline       activeDeadlineSeconds of the Job and its pod, at most 43200 (default 28800).
  --prefix         the Job's metadata.generateName, ending in a hyphen.
  --repo           the public repository to measure (default mozilla-firefox/firefox).
  --walk-file      the file git log walks and the jj rows edit (default config/milestone.txt).
  --dry-run        render the manifest, validate it with kubectl (the namespace's admission where
                   this pod may create a Job, else kubectl's own schema), create nothing, and exit.

The values of the first three, of --namespace and of the labels and annotations are the
deployment's own; this public repository carries none of them.

exit statuses: 0 every verdict held; 1 the Job ran and a verdict did not hold; 2 the harness could
not run and nothing is proved; 3 the Job reached no verdict inside its deadline.
USAGE
}

refuse() {
  echo "pack-memory-job: $*" >&2
  echo >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --*=*) option=${1%%=*}; value=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || refuse "$1 takes a value"; option=$1; value=$2; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
  case "$option" in
    --image) image=$value ;;
    --namespace) namespace=$value ;;
    --node-selector) node_selector=$value ;;
    --storage-class) storage_class=$value ;;
    --label) labels+=("$value") ;;
    --annotation) annotations+=("$value") ;;
    --cpu) cpu=$value ;;
    --memory) memory=$value ;;
    --disk) disk=$value ;;
    --deadline) deadline=$value ;;
    --prefix) prefix=$value ;;
    --repo) repo=$value ;;
    --walk-file) walk_file=$value ;;
    *) refuse "unknown option $option" ;;
  esac
done

yaml_quote() {
  local text=$1
  [[ ! $text =~ [[:cntrl:]] ]] || return 1
  text=${text//\\/\\\\}
  text=${text//\"/\\\"}
  printf '"%s"' "$text"
}

digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
[ -n "$image" ] || refuse "no --image: name the worker image to measure, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
[ -n "$node_selector" ] || refuse "no --node-selector: the namespace's admission requires the deployment's compute class"
[ -n "$storage_class" ] || refuse "no --storage-class: the clone goes on a disk volume of the deployment's storage class"
[[ $storage_class =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || refuse "the storage class $storage_class is no Kubernetes name"
[[ $cpu =~ ^([0-9]+(\.[0-9]+)?|[0-9]+m)$ ]] || refuse "--cpu $cpu is no CPU quantity"
quantity='^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|k|M|G|T|P)?$'
[[ $memory =~ $quantity ]] || refuse "--memory $memory is no quantity"
[[ $disk =~ $quantity ]] || refuse "--disk $disk is no quantity"
[[ $deadline =~ ^[1-9][0-9]*$ ]] || refuse "--deadline $deadline is no whole number of seconds"
[ "$deadline" -le 43200 ] || refuse "--deadline $deadline is over 43200, the longest docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md allows a workload"
case "$prefix" in
  *-) ;;
  *) refuse "the prefix $prefix does not end in a hyphen; the API server appends five characters to it" ;;
esac
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || refuse "--repo $repo is no <owner>/<name>"
case "/$walk_file/" in
  //* | */../* | */./* | *//*) refuse "--walk-file $walk_file is no relative path inside the repository" ;;
esac
yaml_quote "$walk_file" > /dev/null || refuse "--walk-file holds a control character"
if [ -z "$namespace" ]; then
  [ -r "$namespace_file" ] || refuse "no --namespace and no $namespace_file: this pod holds no projected Kubernetes credential, so it can start no workload"
  namespace=$(cat "$namespace_file")
fi
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "the namespace $namespace is no Kubernetes name"

qualified='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$'
label_value='^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$'
selector_yaml=""
IFS=, read -r -a selector_pairs <<< "$node_selector"
for pair in "${selector_pairs[@]}"; do
  [[ $pair == *=* ]] || refuse "the node selector entry $pair is no key=value pair"
  [[ ${pair%%=*} =~ $qualified ]] || refuse "the node selector key ${pair%%=*} is no label key"
  [[ ${pair#*=} =~ $label_value ]] || refuse "the node selector value ${pair#*=} is no label value"
  selector_yaml+="        ${pair%%=*}: $(yaml_quote "${pair#*=}")"$'\n'
done
[ -n "$selector_yaml" ] || refuse "the node selector named no pair"

map_yaml() {
  local indent=$1 field=$2 pair
  shift 2
  if [ $# -eq 0 ]; then
    printf '%s%s: {}\n' "$indent" "$field"
    return
  fi
  printf '%s%s:\n' "$indent" "$field"
  for pair; do
    printf '%s  %s: %s\n' "$indent" "${pair%%=*}" "$(yaml_quote "${pair#*=}")"
  done
}
declare -A seen=()
for pair in "${labels[@]}"; do
  [[ $pair == *=* ]] || refuse "the label $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || refuse "the label key $key is no label key"
  [ "$key" != "$run_label_key" ] || refuse "the label $run_label_key is this harness's own"
  if ! [[ ${pair#*=} =~ $label_value ]] || [ "${#pair}" -gt $((${#key} + 64)) ]; then
    refuse "the label value of $key is no label value: at most 63 letters, digits, -, _ and ."
  fi
  [ -z "${seen["label:$key"]:-}" ] || refuse "the label $key is given twice"
  seen["label:$key"]=1
done
for pair in "${annotations[@]}"; do
  [[ $pair == *=* ]] || refuse "the annotation $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || refuse "the annotation key $key is no annotation key"
  yaml_quote "${pair#*=}" > /dev/null || refuse "the annotation value of $key holds a control character"
  [ -z "${seen["annotation:$key"]:-}" ] || refuse "the annotation $key is given twice"
  seen["annotation:$key"]=1
done

command -v kubectl > /dev/null 2>&1 || refuse "no kubectl on PATH"
command -v go > /dev/null 2>&1 || refuse "no go on PATH: the role's git block is built from this checkout with go run"

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd -- "$here/../.." && pwd)
probe=$here/pack-memory-probe.sh
sampler=$here/lib/pack-memory-peak.py
[ -r "$probe" ] || refuse "the probe is not beside this script at $probe; it is part of this recipe"
[ -r "$sampler" ] || refuse "the sampler is not at $sampler; it is part of this recipe"
bash -n "$probe" || refuse "the probe $probe is not valid bash"
python3 -c 'import ast, sys; ast.parse(open(sys.argv[1]).read(), sys.argv[1])' "$sampler" ||
  refuse "the sampler $sampler is not valid Python"
# shellcheck source-path=SCRIPTDIR source=lib/job-worker-capture.sh
. "$here/lib/job-worker-capture.sh" || refuse "the worker capture helper at $here/lib/job-worker-capture.sh could not be loaded"

holds_line() {
  grep -qxF -- "$2" "$repo_root/$1" || refuse "$1 no longer holds the line the probe copies: [${2#"${2%%[![:space:]]*}"}]; change the probe with it"
}
holds_line packages/pi-shared/src/handoff-record.ts \
  'const STANDING = ["log", "-r", "@-", "--no-graph", "-T", "commit_id"] as const;'

dockerfile=packages/daemon/docker/worker.Dockerfile
mapfile -t jj_tool < <(grep -E '^ARG JJ_TOOL=' "$repo_root/$dockerfile" || true)
[ "${#jj_tool[@]}" -eq 1 ] || refuse "$dockerfile holds ${#jj_tool[@]} lines ARG JJ_TOOL=…, not one; the probe checks the image's jj --version against it"
jj_tool_version=${jj_tool[0]##*@}
[[ $jj_tool_version =~ ^[0-9A-Za-z][0-9A-Za-z.+-]*$ ]] || refuse "$dockerfile's [${jj_tool[0]}] names no version after its @"

block=$(cd "$repo_root/packages/daemon" && go run ./internal/runtime/sandbox/rolegitconfig) ||
  refuse "go run ./internal/runtime/sandbox/rolegitconfig failed in $repo_root/packages/daemon"
git_env_yaml=""
line_number=0
count=""
while IFS= read -r line; do
  variable=${line%%=*}
  value=${line#*=}
  [[ $line == *=* ]] || refuse "rolegitconfig printed [$line], which is no NAME=value line"
  if [ "$line_number" -eq 0 ]; then
    if [ "$variable" != GIT_CONFIG_COUNT ] || ! [[ $value =~ ^[0-9]+$ ]]; then
      refuse "rolegitconfig's first line is [$line], not GIT_CONFIG_COUNT=<n>"
    fi
    count=$value
  else
    pair=$(((line_number - 1) / 2))
    if [ $(((line_number - 1) % 2)) -eq 0 ]; then want=GIT_CONFIG_KEY_$pair; else want=GIT_CONFIG_VALUE_$pair; fi
    [ "$variable" = "$want" ] || refuse "rolegitconfig's line $((line_number + 1)) names $variable, not $want"
  fi
  quoted=$(yaml_quote "$value") || refuse "rolegitconfig's $variable holds a control character"
  git_env_yaml+="            - name: $variable"$'\n'"              value: $quoted"$'\n'
  line_number=$((line_number + 1))
done <<< "$block"
if [ -z "$count" ] || [ "$line_number" -ne $((1 + 2 * count)) ]; then
  refuse "rolegitconfig printed $line_number lines for GIT_CONFIG_COUNT=$count"
fi

image_revision="unread: no crane on this pod's PATH"
if command -v crane > /dev/null 2>&1; then
  if config=$(crane config "$image" 2>&1); then
    image_revision=$(jq -r '.config.Labels["org.opencontainers.image.revision"] // "unread: the image carries no such label"' <<< "$config" 2>&1) ||
      image_revision="unread: its configuration could not be parsed"
  else
    image_revision="unread: crane config failed: $(head -n 1 <<< "$config")"
  fi
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/pack-memory-job.XXXXXX")

for terminator in PACK_MEMORY_PEAK_PY PACK_MEMORY_PROBE_SH; do
  ! grep -qx "$terminator" "$probe" "$sampler" || refuse "a line of the probe or the sampler is $terminator, the heredoc terminator the manifest writes them with"
done

workload=""
run_label=""
worker_context=""

# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP
  set +e
  capture_stop || {
    echo "reader settlement is unproved; keeping Job and $work" >&2
    [ "$status" -ne 0 ] || status=2
    exit "$status"
  }
  if [ -n "$workload" ]; then
    echo "== cleanup: deleting Job $workload"
    setsid -w kubectl -n "$namespace" delete job "$workload" --cascade=foreground --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    setsid -w kubectl -n "$namespace" get job "$workload" --ignore-not-found
  elif [ -n "$run_label" ]; then
    echo "== cleanup: no Job name was read; deleting by label $run_label_key=$run_label"
    setsid -w kubectl -n "$namespace" delete job -l "$run_label_key=$run_label" --cascade=foreground --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    setsid -w kubectl -n "$namespace" get jobs -l "$run_label_key=$run_label"
  fi
  rm -rf "$work"
  echo "pack-memory-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

render_manifest() {
  {
    cat << YAML
apiVersion: batch/v1
kind: Job
metadata:
  # The API server names the run: five characters it appends at the create, so no name this script
  # picks can be one another workload of the namespace already holds. The label ${run_label_key}
  # is this run's own, on the Job alone: what the clean-up finds a Job by whose name it never read.
  generateName: ${prefix}
$(map_yaml "  " labels "$run_label_key=$1" "${labels[@]}")
$(map_yaml "  " annotations "${annotations[@]}")
spec:
  activeDeadlineSeconds: ${deadline}   # on the Job; at most 43200
  ttlSecondsAfterFinished: ${job_ttl}      # at most 86400
  backoffLimit: 6                          # a pod lost with its machine starts the run again elsewhere
  podReplacementPolicy: Failed             # and only once the lost pod has ended
  template:
    metadata:
$(map_yaml "      " labels "${labels[@]}")
$(map_yaml "      " annotations "${annotations[@]}")
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: ${deadline} # on the pod template too; a manifest with one alone is refused
      terminationGracePeriodSeconds: 60
      automountServiceAccountToken: false    # it carries no identity, and needs none
      runtimeClassName: gvisor               # the cause measured is gVisor's
      nodeSelector:
${selector_yaml}      securityContext:
        # The worker container's own, as leak-guard-image-job.sh's Job on this image has it.
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
        fsGroup: 1000                        # the disk volume's root is writable by the probe
      containers:
        - name: probe
          image: ${image}
          imagePullPolicy: IfNotPresent      # a digest names one image; a re-pull would fetch the same bytes
          terminationMessagePolicy: FallbackToLogsOnError
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            seccompProfile:
              type: RuntimeDefault
          resources:
            requests:
              cpu: "${cpu}"
              memory: "${memory}"
              ephemeral-storage: "${ephemeral_storage}"
            limits:
              cpu: "${cpu}"
              memory: "${memory}"
              ephemeral-storage: "${ephemeral_storage}"
          env:
            - name: PACK_MEMORY_IMAGE
              value: $(yaml_quote "$image")
            - name: PACK_MEMORY_IMAGE_REVISION
              value: $(yaml_quote "${image_revision//$'\n'/ }")
            - name: PACK_MEMORY_JJ_TOOL_VERSION
              value: $(yaml_quote "$jj_tool_version")
            # The role's GIT_CONFIG block, built from this checkout (rolegitconfig).
${git_env_yaml}          volumeMounts:
            - name: scratch
              mountPath: /scratch
          # The image's ENTRYPOINT is \`legion\`; this Job writes the sampler and the probe onto its
          # volume and runs the probe instead.
          command: ["/bin/bash"]
          args:
            - "-c"
            - |
              set -eu
              mkdir -p /scratch/pack-memory
              cat > /scratch/pack-memory/pack-memory-peak.py << 'PACK_MEMORY_PEAK_PY'
YAML
    awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }' "$sampler"
    cat << 'YAML'
              PACK_MEMORY_PEAK_PY
              cat > /scratch/pack-memory/pack-memory-probe.sh << 'PACK_MEMORY_PROBE_SH'
YAML
    awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }' "$probe"
    cat << YAML
              PACK_MEMORY_PROBE_SH
              exec bash /scratch/pack-memory/pack-memory-probe.sh "\$@"
            - "pack-memory-probe"
            - "--repo"
            - $(yaml_quote "$repo")
            - "--walk-file"
            - $(yaml_quote "$walk_file")
      volumes:
        - name: scratch
          ephemeral:                         # the disk is made with the pod and deleted with it
            volumeClaimTemplate:
              spec:
                accessModes: ["ReadWriteOnce"]
                storageClassName: $(yaml_quote "$storage_class")
                resources:
                  requests:
                    storage: "${disk}"
YAML
  } > "$2"
}

run_id() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }

echo "== pack-memory-job"
echo "namespace:     $namespace"
echo "image:         $image"
echo "revision:      $image_revision"
echo "checkout:      $repo_root (git HEAD $(git -C "$repo_root" rev-parse HEAD 2> /dev/null || echo unread))"
echo "repository:    $repo, walking $walk_file"
echo "jj release:    $jj_tool_version, as $dockerfile's ARG JJ_TOOL names it"
echo "resources:     $cpu CPU, $memory memory, $disk disk of class $storage_class, deadline $deadline s"
echo "selector:"
printf '%s' "$selector_yaml"
echo "the role's git block, from this checkout:"
printf '  %s\n' "${block//$'\n'/$'\n'  }"

if [ "$dry_run" -eq 1 ]; then
  manifest=$work/job-dry-run.yaml
  render_manifest "$(run_id)" "$manifest"
  echo
  echo "== the manifest, rendered and not created"
  cat "$manifest"
  echo
  if [ "$(kubectl -n "$namespace" auth can-i create jobs 2> /dev/null || true)" = yes ]; then
    echo "== kubectl -n $namespace create --dry-run=server -f <the manifest above>"
    kubectl -n "$namespace" create --dry-run=server -f "$manifest" || {
      echo "pack-memory-job: the namespace's admission refused the manifest" >&2
      exit 2
    }
  else
    echo "== this pod may not create a Job here, so the manifest is validated client-side only"
    echo "== kubectl create --dry-run=client -f <the manifest above>"
    kubectl create --dry-run=client -f "$manifest" || {
      echo "pack-memory-job: kubectl refused the manifest" >&2
      exit 2
    }
  fi
  exit 0
fi

echo
echo "== what this pod may do in $namespace"
can_create=$(kubectl -n "$namespace" auth can-i create jobs 2>&1 || true)
echo "create jobs:   $can_create"
echo "get pods:      $(kubectl -n "$namespace" auth can-i get pods 2>&1 || true)"
echo "get pods/log:  $(kubectl -n "$namespace" auth can-i get pods/log 2>&1 || true)"
echo "delete jobs:   $(kubectl -n "$namespace" auth can-i delete jobs 2>&1 || true)"
if [ "$can_create" != yes ]; then
  echo "pack-memory-job: this pod may not create a Job in $namespace, so nothing is measured here" >&2
  exit 2
fi

run_label=$(run_id)
manifest=$work/job.yaml
render_manifest "$run_label" "$manifest"
echo
echo "== creating the Job ($run_label_key=$run_label)"
created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name} {.metadata.uid} {.spec.managedBy}' -f "$manifest") || {
  echo "pack-memory-job: the create was refused; nothing of this run is left" >&2
  exit 2
}
read -r workload uid managed_by <<< "$created"
echo "workload: $workload (uid $uid)"

pods_on=(kubectl -n "$namespace")
place_pods() {
  local selector="kueue.x-k8s.io/job-uid=$1" all_contexts placed contexts current
  pods_on=(kubectl -n "$namespace")
  all_contexts=$(kubectl config get-contexts -o name 2> /dev/null) || all_contexts=""
  [ -n "$all_contexts" ] || return 0
  if ! kubectl -n "$namespace" wait --for=create workloads.kueue.x-k8s.io -l "$selector" \
    --timeout="${workload_wait}s" > /dev/null; then
    echo "the manager made no Workload of $workload inside ${workload_wait}s"
    return 1
  fi
  if ! kubectl -n "$namespace" wait --for=jsonpath='{.status.clusterName}' workloads.kueue.x-k8s.io \
    -l "$selector" --timeout=-1s > /dev/null; then
    echo "no worker took $workload"
    return 1
  fi
  placed=$(kubectl -n "$namespace" get workloads.kueue.x-k8s.io -l "$selector" \
    -o jsonpath='{range .items[*]}{.status.clusterName}{"\n"}{end}') || placed=""
  if ! [[ $placed =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
    echo "the manager's Workloads of $workload name the workers [$placed], which is not one worker"
    return 1
  fi
  worker_cluster=$placed
  contexts=$(printf '%s\n' "$all_contexts" |
    awk -v c="$worker_cluster" '$0 == c { exact = $0; next }
      substr($0, length($0) - length(c)) == "_" c { suffix = suffix $0 "\n" }
      END { if (exact != "") print exact; else printf "%s", suffix }') || contexts=""
  case "$contexts" in
    "") return 0 ;;
    *$'\n'*)
      echo "the manager placed $workload on the worker $worker_cluster, which more than one context of KUBECONFIG names: $(printf '%s' "$contexts" | tr '\n' ' ')"
      return 1
      ;;
  esac
  current=$(kubectl config current-context 2> /dev/null) || current=""
  if [ "$contexts" = "$current" ]; then
    echo "the context that names the worker $worker_cluster, $contexts, is the current one, the manager's own, where $workload holds no pod"
    return 1
  fi
  worker_context=$contexts
  pods_on=(kubectl --context "$worker_context" -n "$namespace")
  echo "worker: $worker_cluster, read in the context $worker_context"
}
if [ "$managed_by" = kueue.x-k8s.io/multikueue ]; then
  place_pods "$uid" || exit 2
fi
if [ -n "$worker_context" ]; then
  manager_workload=$(kubectl -n "$namespace" get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}') || exit 2
  [[ $manager_workload =~ ^[a-z0-9][a-z0-9.-]*$ ]] || {
    echo "the manager Job has no unique Workload name for worker association" >&2
    exit 2
  }
  capture_start "$work/capture" "$worker_context" "$namespace" "$workload" "$poll" "$terminated_wait" probe "$manager_workload" || exit 2
fi

if ! "${pods_on[@]}" wait --for=create pod -l "job-name=$workload" --timeout="${pod_wait}s"; then
  echo "no pod of $workload exists after ${pod_wait}s"
  kubectl -n "$namespace" get job "$workload" -o wide || true
  kubectl -n "$namespace" describe job "$workload" | tail -n 20 || true
  exit 2
fi

echo
echo "== the pod's labels"
"${pods_on[@]}" get pods -l "job-name=$workload" --show-labels || true

pods_line() {
  "${pods_on[@]}" get pods -l "job-name=$workload" --sort-by=.metadata.creationTimestamp \
    -o jsonpath='{range .items[*]}{.metadata.name}={.status.phase}/{.status.containerStatuses[0].state.terminated.reason}{" "}{end}' 2> /dev/null || true
}

echo
echo "== waiting for the Job to end (at most $deadline s, its deadline, and $pod_wait s more)"
wait_until=$((SECONDS + deadline + pod_wait))
seen_pods=""
conditions=""
while :; do
  conditions=$(kubectl -n "$namespace" get job "$workload" \
    -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type}:{.reason} {end}' 2> /dev/null || true)
  now=$(pods_line)
  if [ "$now" != "$seen_pods" ]; then
    echo "  [$(date -u +%FT%TZ)] pods: [${now:-none}] job conditions: [${conditions:-none}]"
    seen_pods=$now
  fi
  case " $conditions " in
    *" Complete:"* | *" Failed:"*) break ;;
  esac
  if [ "$SECONDS" -ge "$wait_until" ]; then
    echo "the Job reached no condition inside $((deadline + pod_wait)) s"
    exit 3
  fi
  if [ -n "$worker_context" ] && ! capture_running; then
    echo "the worker evidence collector ended before the Job finished"
    exit 2
  fi
  sleep "$poll"
done
echo "  job conditions: [$conditions]"

if [ -n "$worker_context" ]; then
  counts=$(kubectl -n "$namespace" get job "$workload" \
    -o jsonpath='succeeded={.status.succeeded} failed={.status.failed} active={.status.active} uncounted_s={.status.uncountedTerminatedPods.succeeded} uncounted_f={.status.uncountedTerminatedPods.failed}' 2> /dev/null) || {
    echo "the manager Job's final attempt counts could not be read"
    exit 2
  }
  if ! capture_finish "$conditions" "$counts"; then
    echo "the worker evidence for $workload could not be captured before retirement"
    case " $conditions " in
      *" Failed:DeadlineExceeded "*) exit 3 ;;
    esac
    exit 2
  fi
  pod=$(cat "$capture_dir/pod")
  pod_uid=$(cat "$capture_dir/uid")
  terminated=$(cat "$capture_dir/terminated")
  ran=$(while IFS= read -r image_line; do
    case "$image_line" in probe=*) printf '%s\n' "${image_line#probe=}";; esac
  done < "$capture_dir/images")
  attempts_line=$(cat "$capture_dir/attempts")
  echo "the newest attempt: $pod (uid $pod_uid)"
  echo "  its container: ${terminated:-unreadable}"
  echo "  imageID: ${ran:-unreadable}"
  echo
  echo "== the log of $pod"
  log=$capture_dir/probe.log
  if [ "$(cat "$capture_dir/probe.status")" != 0 ]; then
    echo "the pod's log could not be read"
    cat "$log" || true
    exit 2
  fi
  cat "$log"
else
  pod=$("${pods_on[@]}" get pods -l "job-name=$workload" --sort-by=.metadata.creationTimestamp \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2> /dev/null | tail -n 1)
  [ -n "$pod" ] || {
    echo "the Job $workload ended with no pod left to read"
    exit 2
  }
  echo "the newest attempt: $pod"
  terminated=""
  terminated_until=$((SECONDS + terminated_wait))
  while [ "$SECONDS" -lt "$terminated_until" ]; do
    terminated=$("${pods_on[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].state.terminated.reason}' 2> /dev/null || true)
    [ -z "$terminated" ] || break
    sleep 5
  done
  echo "  its container: ${terminated:-not terminated after $terminated_wait s}"

  ran=$("${pods_on[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].imageID}' 2> /dev/null || true)
  echo "  imageID: ${ran:-unreadable}"

  echo
  echo "== the log of $pod"
  log=$work/probe.log
  if ! "${pods_on[@]}" logs "pod/$pod" --tail=-1 > "$log" 2>&1; then
    echo "the pod's log could not be read"
    cat "$log" || true
    exit 2
  fi
  cat "$log"
  attempts_line=$(pods_line)
fi

digest=${image#*@}
case "$ran" in
  *"$digest"*) ;;
  *)
    echo
    echo "the pod ran imageID [${ran:-unreadable}], which does not name the digest $digest"
    exit 2
    ;;
esac

echo
echo "======== the verdict"
echo "image: $image"
echo "attempts: $attempts_line"
if grep -qx 'JOB-RESULT pass' "$log"; then
  echo "pass: every verdict held"
  exit 0
elif grep -qx 'JOB-RESULT fail' "$log"; then
  echo "fail: the log's MISMATCH lines say which verdicts did not hold"
  exit 1
fi
echo "the log carries no JOB-RESULT line, so it decided nothing"
case " $conditions " in
  *" Failed:DeadlineExceeded "*) exit 3 ;;
esac
exit 2
