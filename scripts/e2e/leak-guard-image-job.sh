#!/usr/bin/env bash





set -euo pipefail

job_deadline=1800
job_ttl=3600
workload_wait=600
pod_wait=600
verdict_wait=1800
log_reads=6
follow_tries=20

namespace_file=/var/run/secrets/kubernetes.io/serviceaccount/namespace

image=""
control=""
namespace=""
node_selector=${LEAK_GUARD_NODE_SELECTOR:-}
log_project=${LEAK_GUARD_LOG_PROJECT:-}
prefix=infra-1527-leak-guard-
dry_run=0
positional=0

usage() {
  cat <<'USAGE'
usage: scripts/e2e/leak-guard-image-job.sh --image <ref>@sha256:<64 hex>
                                           [--control <ref>@sha256:<64 hex>]
                                           [--node-selector <key=value>[,<key=value>…]]
                                           [--namespace <namespace>] [--prefix <name->]
                                           [--log-project <project>] [--dry-run]

  --image         the worker image to prove, by digest; the first positional argument too.
  --control       main's image of the base the change merges onto, by digest: the image of the
                  newest commit at or below the base that has one, where no commit after it
                  changes a file the worker image's build reads (its Bazel target's data),
                  whose digest that commit's Release Packages run logs in its `worker_image /
                  build` job (`pushing manifest for <image>:sha-<12 hex>@sha256:<digest>`). It is
                  driven as the negative control: every case gets the head's verdict on it but
                  local-path, a refusable push to a local bare repository, which the head's hook
                  clears and the control's rules refuse; the second positional argument too. A run
                  without it proves only the head: it says nothing about whether local-path would
                  have gone otherwise without the change.
  --node-selector the deployment's compute class, which the namespace's admission requires. Read
                  it from the deployment's own declaration; this public repository carries no
                  value of it. LEAK_GUARD_NODE_SELECTOR sets it too.
  --namespace     the namespace to run in; the default is the one the pod's credential names.
  --prefix        the Job's metadata.generateName, ending in a hyphen.
  --log-project   the Google Cloud project whose Cloud Logging holds the workers' logs, for a Job
                  on a worker that no context names. LEAK_GUARD_LOG_PROJECT sets it too.
  --dry-run       render the manifest, validate it with kubectl, create nothing, and exit.

The Job is created, read and deleted in kubectl's current context. Where that is a MultiKueue
manager, KUBECONFIG names after the manager's kubeconfig one that holds a context for each worker,
named for the worker or ending in _<worker>, and the Job's pod and log are read there. With
--log-project, a worker without a context is not read: the Job's end comes from the manager, and
its log from Cloud Logging. A log without its JOB-RESULT line decides nothing.

exit statuses: 0 every check held; 1 the Job ran and a check did not hold; 2 the harness could not
run and nothing is proved, or a Job's delete failed; 3 the Job's container did not end inside its
wait.
USAGE
}

refuse() {
  echo "leak-guard-image-job: $*" >&2
  echo >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --image) [ $# -ge 2 ] || refuse "--image takes a value"; image=$2; shift 2 ;;
    --image=*) image=${1#--image=}; shift ;;
    --control) [ $# -ge 2 ] || refuse "--control takes a value"; control=$2; shift 2 ;;
    --control=*) control=${1#--control=}; shift ;;
    --namespace) [ $# -ge 2 ] || refuse "--namespace takes a value"; namespace=$2; shift 2 ;;
    --namespace=*) namespace=${1#--namespace=}; shift ;;
    --node-selector) [ $# -ge 2 ] || refuse "--node-selector takes a value"; node_selector=$2; shift 2 ;;
    --node-selector=*) node_selector=${1#--node-selector=}; shift ;;
    --log-project) [ $# -ge 2 ] || refuse "--log-project takes a value"; log_project=$2; shift 2 ;;
    --log-project=*) log_project=${1#--log-project=}; shift ;;
    --prefix) [ $# -ge 2 ] || refuse "--prefix takes a value"; prefix=$2; shift 2 ;;
    --prefix=*) prefix=${1#--prefix=}; shift ;;
    --dry-run) dry_run=1; shift ;;
    -h | --help) usage; exit 0 ;;
    -*) refuse "unknown option $1" ;;
    *)
      positional=$((positional + 1))
      case "$positional" in
        1) image=$1 ;;
        2) control=$1 ;;
        *) refuse "too many arguments: $1" ;;
      esac
      shift
      ;;
  esac
done

digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
[ -n "$image" ] || refuse "no image: name the worker image to prove, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
if [ -n "$control" ]; then
  [[ $control =~ $digest_shape ]] || refuse "the control $control is not a digest reference <ref>@sha256:<64 hex>"
  [ "$control" != "$image" ] || refuse "the control is the image under test; the control is main's image of the base the change merges onto"
fi
[ -n "$node_selector" ] || refuse "no --node-selector: the namespace's admission requires the deployment's compute class, which is in the deployment's own declaration"
case "$prefix" in
  *-) ;;
  *) refuse "the prefix $prefix does not end in a hyphen; the API server appends five characters to it" ;;
esac
if [ -z "$namespace" ]; then
  [ -r "$namespace_file" ] || refuse "no --namespace and no $namespace_file: this pod holds no projected Kubernetes credential, so it can start no workload"
  namespace=$(cat "$namespace_file")
fi
[ -n "$namespace" ] || refuse "the namespace is empty"

selector_yaml=""
old_ifs=$IFS
IFS=,
for pair in $node_selector; do
  case "$pair" in
    *=*) ;;
    *) refuse "the node selector entry $pair is no key=value pair" ;;
  esac
  key=${pair%%=*}
  value=${pair#*=}
  [ -n "$key" ] || refuse "the node selector entry $pair has an empty key"
  selector_yaml+=$(printf '        %s: "%s"\n' "$key" "$value")$'\n'
done
IFS=$old_ifs
[ -n "$selector_yaml" ] || refuse "the node selector named no pair"

command -v kubectl > /dev/null 2>&1 || refuse "no kubectl on PATH"

work=$(mktemp -d "${TMPDIR:-/tmp}/leak-guard-image-job.XXXXXX")

probe=$(dirname -- "${BASH_SOURCE[0]}")/leak-guard-image-probe.sh
[ -r "$probe" ] || refuse "the probe is not beside this script at $probe; it is the other half of this recipe"

workload=""
run_label=""
cleanup_status=0
worker_cluster=""
worker_context=""
pods_on=()
wait_pid=""
pod_watch=""
follow_pid=""

stop_reads() {
  local pid
  for pid in "$wait_pid" "$pod_watch" "$follow_pid"; do
    [ -n "$pid" ] || continue
    kill -KILL -- "-$pid" 2> /dev/null || true
    wait "$pid" 2> /dev/null || true
  done
  wait_pid=""
  pod_watch=""
  follow_pid=""
}

waited() {
  local rc=0
  setsid "$@" &
  wait_pid=$!
  wait "$wait_pid" || rc=$?
  wait_pid=""
  return "$rc"
}

# shellcheck disable=SC2317 # the EXIT trap below is what runs it
cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP
  set +e
  stop_reads
  if [ -n "$workload" ]; then
    echo "== cleanup: deleting Job $workload"
    setsid -w kubectl -n "$namespace" delete job "$workload" --cascade=foreground --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    setsid -w kubectl -n "$namespace" get job "$workload" --ignore-not-found
  elif [ -n "$run_label" ]; then
    echo "== cleanup: no Job name was read; deleting by label leak-guard-run=$run_label"
    setsid -w kubectl -n "$namespace" delete job -l "leak-guard-run=$run_label" --cascade=foreground --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    setsid -w kubectl -n "$namespace" get jobs -l "leak-guard-run=$run_label"
  fi
  rm -rf "$work"
  [ "$cleanup_status" -eq 0 ] || status=$cleanup_status
  echo "leak-guard-image-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

bash -n "$probe" || refuse "the probe beside this script, $probe, is not valid bash"

render_manifest() {
  {
    cat <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  # The API server names the run: five characters it appends at the create, so no name this script
  # picks can be one another workload of the namespace already holds.
  generateName: ${prefix}${1}-
  # On the Job's own metadata and never on its pod template, so no pod carries it and it can never
  # be read as the namespace's reachability label.
  labels:
    leak-guard-run: "${3}"
spec:
  activeDeadlineSeconds: ${job_deadline}   # on the Job; at most 43200
  ttlSecondsAfterFinished: ${job_ttl}      # at most 86400
  backoffLimit: 0                          # one attempt: a second run would prove the same thing twice
  template:
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: ${job_deadline} # on the pod template too; a manifest with one alone is refused
      automountServiceAccountToken: false    # it carries no identity, and needs none
      runtimeClassName: gvisor
      nodeSelector:
${selector_yaml}      securityContext:
        # The worker container's own, as dispatch://INFRA-257 prescribes for a Job on this image.
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
        fsGroup: 1000
      containers:
        - name: probe
          image: ${2}
          imagePullPolicy: IfNotPresent          # a digest names one image; a re-pull would fetch the same bytes
          terminationMessagePolicy: FallbackToLogsOnError
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            seccompProfile:
              type: RuntimeDefault
          resources:
            requests:
              cpu: "4"                           # the largest container asks at least four processors
              memory: 4Gi
          volumeMounts:
            - name: scratch
              mountPath: /scratch
          # The image's ENTRYPOINT is \`legion\`; this Job runs the probe instead.
          command: ["/bin/bash"]
          args:
            - "-c"
            - |
YAML
    awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }' "$probe"
    cat <<YAML
            - "leak-guard-probe"
            - "${1}"
      volumes:
        - name: scratch
          emptyDir: {}                           # the only volume: no disk outlives the workload
YAML
  } > "$4"
}

run_id() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }

echo "== leak-guard-image-job"
echo "namespace: $namespace"
echo "image:     $image"
echo "control:   ${control:-none — the head arm runs its own negative control, the push outside the guard}"
echo "selector:"
printf '%s' "$selector_yaml"

if [ "$dry_run" -eq 1 ]; then
  manifest=$work/job-dry-run.yaml
  render_manifest head "$image" "$(run_id)" "$manifest"
  echo
  echo "== the manifest, rendered and not created"
  cat "$manifest"
  echo
  if [ "$(kubectl -n "$namespace" auth can-i create jobs 2> /dev/null || true)" = yes ]; then
    echo "== kubectl -n $namespace create --dry-run=server -f <the manifest above>"
    kubectl -n "$namespace" create --dry-run=server -f "$manifest" || {
      echo "leak-guard-image-job: the namespace's admission refused the manifest" >&2
      exit 2
    }
  else
    echo "== this pod may not create a Job here, so the manifest is validated client-side only"
    echo "== kubectl create --dry-run=client -f <the manifest above>"
    kubectl create --dry-run=client -f "$manifest" || {
      echo "leak-guard-image-job: kubectl refused the manifest" >&2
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
  echo "leak-guard-image-job: this pod may not create a Job in $namespace, so k1 is not run here rather than inferred" >&2
  exit 2
fi

pod_line='pod {.type} phase={.object.status.phase} started={.object.status.containerStatuses[0].state.running.startedAt} exit={.object.status.containerStatuses[0].state.terminated.exitCode} image={.object.status.containerStatuses[0].imageID}{"\n"}'

place_arm() {
  local selector="kueue.x-k8s.io/job-uid=$1" placed contexts current
  echo
  echo "== the manager's placement of $workload"
  if ! waited kubectl -n "$namespace" wait --for=create workloads.kueue.x-k8s.io -l "$selector" \
    --timeout="${workload_wait}s" > /dev/null; then
    echo "the manager made no Workload of $workload inside ${workload_wait}s"
    return 1
  fi
  kubectl -n "$namespace" get workloads.kueue.x-k8s.io -l "$selector" \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{range .status.conditions[*]}  {.type}={.status} {.reason}: {.message}{"\n"}{end}{end}' || true
  if ! waited kubectl -n "$namespace" wait --for=jsonpath='{.status.clusterName}' workloads.kueue.x-k8s.io \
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
  contexts=$(kubectl config get-contexts -o name |
    awk -v c="$worker_cluster" '$0 == c { exact = $0; next }
      substr($0, length($0) - length(c)) == "_" c { suffix = suffix $0 "\n" }
      END { if (exact != "") print exact; else printf "%s", suffix }') || contexts=""
  case "$contexts" in
    "")
      if [ -n "$log_project" ]; then
        echo "worker: $worker_cluster, which no context of KUBECONFIG names: the Job's end comes from the manager, and its log from Cloud Logging"
        return 0
      fi
      echo "the manager placed $workload on the worker $worker_cluster, and no context of KUBECONFIG is named $worker_cluster or ends in _$worker_cluster, so none of its pods is read: name a kubeconfig that holds one in KUBECONFIG, after the manager's, or give --log-project"
      return 1
      ;;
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
  echo "worker: $worker_cluster, read in the context $worker_context"
}

start_follow() {
  follows=$((follows + 1))
  # shellcheck disable=SC2016 # the words the bash it starts expands
  setsid bash -c '"${@:3}" > "$2" 2>&1; echo "follow $1 $?"' leak-guard-follow \
    "$follows" "$work/$arm.follow-$follows" "${on[@]}" logs -f "pod/$pod" \
    > "$events" 2>> "$work/$arm.follow.err" &
  follow_pid=$!
}

log_verdict() {
  if grep -q '^JOB-RESULT pass$' "$1"; then
    arm_verdict=pass
  elif grep -q '^JOB-RESULT fail$' "$1"; then
    arm_verdict=fail
  else
    echo
    echo "the Job's log carries no JOB-RESULT line, so it decided nothing"
  fi
}

logging() {
  waited gcloud logging read "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$namespace\" resource.labels.container_name=\"probe\" $1" \
    --project="$log_project" "${@:2}"
}

read_from_manager() {
  local arm=$1 since=$2 named conditions="" deadline=$((SECONDS + pod_wait + verdict_wait)) pod="" log=$work/$1.cloud-log n
  while :; do
    conditions=$(kubectl -n "$namespace" get job "$workload" \
      -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}') || conditions=""
    case " $conditions" in *" Complete "* | *" Failed "*) break ;; esac
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "the Job did not end inside $((pod_wait + verdict_wait))s"
      arm_verdict=timeout
      return 0
    fi
    waited sleep 15
  done
  echo "  job conditions: [$conditions]"
  : > "$log"
  for ((n = 1; n <= log_reads; n++)); do
    [ "$n" -eq 1 ] || waited sleep 20
    logging "labels.\"k8s-pod/job-name\"=\"$workload\"" --freshness=1d --limit=1 \
      --format='value(resource.labels.pod_name)' > "$work/$arm.cloud-pod" || true
    named=$(< "$work/$arm.cloud-pod")
    pod=${named:-$pod}
    [ -n "$pod" ] || continue
    logging "resource.labels.pod_name=\"$pod\" timestamp>=\"$since\"" --order=asc --format='value(textPayload)' > "$log" || continue
    ! grep -qE '^JOB-RESULT (pass|fail)$' "$log" || break
  done
  echo
  echo "== the Job's log, from Cloud Logging"
  cat "$log"
  log_verdict "$log"
  case "$arm_verdict $conditions" in
    "pass "*Failed*)
      echo "the Job failed, so its log's pass decides nothing"
      arm_verdict=broken
      ;;
  esac
}

arm_verdict=""
run_arm() {
  local arm=$1 image=$2
  local manifest=$work/job-$arm.yaml since created uid managed_by pod conditions ran="" digest
  local events=$work/$arm.events event_fd deadline left line type phase started exit_code id n rc
  local ended="" gone="" log="" follows=0
  local -a on

  arm_verdict=broken
  run_label=$(run_id)
  workload=""
  worker_cluster=""
  worker_context=""
  pods_on=()
  render_manifest "$arm" "$image" "$run_label" "$manifest"

  echo
  echo "======== the $arm arm, on $image"
  echo "run: leak-guard-run=$run_label"
  since=$(date -u -d '1 minute ago' +%Y-%m-%dT%H:%M:%SZ)
  created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name} {.metadata.uid} {.spec.managedBy}' -f "$manifest") || {
    echo "the create was refused; nothing of this arm is left"
    return 0
  }
  read -r workload uid managed_by <<< "$created"
  echo "workload: $workload (uid $uid)"

  on=(kubectl -n "$namespace")
  case "$managed_by" in
    "" | kubernetes.io/job-controller) ;;
    kueue.x-k8s.io/multikueue)
      place_arm "$uid" || return 0
      if [ -z "$worker_context" ]; then
        read_from_manager "$arm" "$since"
        return 0
      fi
      on=(kubectl --context "$worker_context" -n "$namespace")
      ;;
    *)
      echo "$workload is managed by $managed_by, whose pods this harness has no way to find, so it reads none"
      return 0
      ;;
  esac
  pods_on=("${on[@]}")

  if ! waited "${on[@]}" wait --for=create pod -l "job-name=$workload" --timeout="${pod_wait}s"; then
    echo "no pod of $workload exists after ${pod_wait}s"
    kubectl -n "$namespace" get job "$workload" -o wide || true
    "${on[@]}" get pods -l "job-name=$workload" || true
    return 0
  fi
  pod=$("${on[@]}" get pods -l "job-name=$workload" -o jsonpath='{.items[0].metadata.name}') || pod=""
  if [ -z "$pod" ]; then
    echo "the pod of $workload could not be named"
    return 0
  fi

  echo
  echo "== the pod's labels"
  "${on[@]}" get pods -l "job-name=$workload" --show-labels || true

  echo
  echo "== the pod's states as they change, and each follow of its log"
  mkfifo "$events"
  exec {event_fd}<> "$events"
  # shellcheck disable=SC2016 # the words the bash it starts expands
  setsid bash -c '"$@" | while IFS= read -r line; do printf "%s\n" "$line"; done; echo "watch ${PIPESTATUS[0]}"' \
    leak-guard-watch "${on[@]}" get pod "$pod" --watch --output-watch-events -o "jsonpath=$pod_line" \
    > "$events" 2> "$work/$arm.watch.err" &
  pod_watch=$!
  deadline=$((SECONDS + verdict_wait))
  while :; do
    left=$((deadline - SECONDS))
    if [ "$left" -le 0 ] || ! IFS= read -r -t "$left" -u "$event_fd" line; then
      echo "its container did not end inside ${verdict_wait}s"
      arm_verdict=timeout
      break
    fi
    case "$line" in
      "pod "*)
        echo "  $line"
        read -r type phase started exit_code id <<< "${line#pod }"
        phase=${phase#phase=}
        started=${started#started=}
        exit_code=${exit_code#exit=}
        id=${id#image=}
        [ -z "$id" ] || ran=$id
        [ "$type" != DELETED ] || gone=1
        case "$phase" in Succeeded | Failed) ended=1 ;; esac
        [ -z "$exit_code" ] || ended=1
        if [ "$follows" -eq 0 ] && [ -z "$gone" ] && { [ -n "$started" ] || [ -n "$ended" ]; }; then
          start_follow
        fi
        ;;
      "follow "*)
        read -r n rc <<< "${line#follow }"
        wait "$follow_pid" 2> /dev/null || true
        follow_pid=""
        echo "  follow $n of the log ended, exit $rc"
        [ "$rc" != 0 ] || log=$work/$arm.follow-$n
        if [ "$rc" = 0 ] && [ -z "$ended" ] && [ -z "$gone" ] && [ "$follows" -lt "$follow_tries" ]; then
          start_follow
        fi
        ;;
      "watch "*)
        wait "$pod_watch" 2> /dev/null || true
        pod_watch=""
        echo "  the watch of the pod ended, exit ${line#watch }, before its container's end was read"
        break
        ;;
      *) echo "  $line" ;;
    esac
    if [ -z "$follow_pid" ] && { [ -n "$gone" ] || { [ -n "$ended" ] && [ "$follows" -gt 0 ]; }; }; then
      break
    fi
  done
  stop_reads
  exec {event_fd}<&-
  if [ -s "$work/$arm.watch.err" ]; then
    echo "  the watch printed:"
    sed 's/^/    /' "$work/$arm.watch.err"
  fi
  if [ -s "$work/$arm.follow.err" ]; then
    echo "  the follows printed, beside their logs:"
    sed 's/^/    /' "$work/$arm.follow.err"
  fi
  if [ "$arm_verdict" = timeout ]; then
    "${on[@]}" get pods -l "job-name=$workload" -o wide || true
    return 0
  fi
  conditions=$(kubectl -n "$namespace" get job "$workload" \
    -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}' 2> /dev/null || true)
  echo "  job conditions: [${conditions:-none}]"

  echo "  imageID: ${ran:-unreadable}"

  echo
  echo "== the Job's log"
  if [ -z "$log" ]; then
    echo "the Job's log could not be read"
    if [ "$follows" -gt 0 ]; then
      cat "$work/$arm.follow-$follows" || true
    fi
    return 0
  fi
  cat "$log"

  digest=${image#*@}
  case "$ran" in
    *"$digest"*) ;;
    *)
      echo
      echo "the pod ran imageID [${ran:-unreadable}], which does not name the digest $digest"
      return 0
      ;;
  esac

  log_verdict "$log"
}

delete_arm() {
  if [ -n "$workload" ]; then
    echo
    echo "== deleting Job $workload"
    setsid -w kubectl -n "$namespace" delete job "$workload" --cascade=foreground --ignore-not-found ||
      { echo "the Job's delete failed"; cleanup_status=2; }
    setsid -w kubectl -n "$namespace" get job "$workload" --ignore-not-found || true
    if [ "${#pods_on[@]}" -gt 0 ]; then
      setsid -w "${pods_on[@]}" get pods -l "job-name=$workload" --ignore-not-found || true
    else
      echo "its pods were not read, so they are not listed"
    fi
  elif [ -n "$run_label" ]; then
    echo
    echo "== no Job name was read; deleting by label leak-guard-run=$run_label"
    setsid -w kubectl -n "$namespace" delete job -l "leak-guard-run=$run_label" --cascade=foreground --ignore-not-found ||
      { echo "the Job's delete failed"; cleanup_status=2; }
    setsid -w kubectl -n "$namespace" get jobs -l "leak-guard-run=$run_label" || true
  fi
  workload=""
  run_label=""
  pods_on=()
}

head_verdict=""
control_verdict=""

run_arm head "$image"
head_verdict=$arm_verdict
delete_arm

if [ -n "$control" ]; then
  case "$head_verdict" in
    pass | fail)
      run_arm control "$control"
      control_verdict=$arm_verdict
      delete_arm
      ;;
    *) control_verdict="not run: the head arm reached no verdict" ;;
  esac
fi

echo
echo "======== the verdict"
echo "head ($image): $head_verdict"
if [ -n "$control" ]; then
  echo "control ($control): $control_verdict"
else
  echo "control: none was given, so this run proves only what the head's image does; its Job carries its own negative control, the push outside the guard"
fi

verdict_status() {
  case "$1" in
    pass) echo 0 ;;
    fail) echo 1 ;;
    timeout) echo 3 ;;
    *) echo 2 ;;
  esac
}

status=$(verdict_status "$head_verdict")
if [ -n "$control" ]; then
  control_status=$(verdict_status "$control_verdict")
  [ "$control_status" -eq 0 ] || status=$control_status
fi
exit "$status"
