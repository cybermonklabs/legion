#!/usr/bin/env bash



set -euo pipefail

job_ttl=3600
workload_wait=600
pod_wait=900
terminated_wait=300
poll=10
script_limit=120000
ephemeral_storage=2Gi
cache_cpu=1
cache_memory=4Gi

namespace_file=/var/run/secrets/kubernetes.io/serviceaccount/namespace
run_label_key=repository-cache-burst-run

image=""
namespace=""
node_selector=""
storage_class=""
service_account=""
settings_file=""
labels=()
annotations=()
disk=120Gi
fetch_cpu=16
fetch_memory=32Gi
double_cpu=4
double_memory=4Gi
deadline=21600
prefix=infra-5789-cache-burst-
repo=nodejs/node
dry_run=0

usage() {
  cat << 'USAGE'
usage: scripts/e2e/repository-cache-burst-job.sh --image <ref>@sha256:<64 hex>
                                                 --node-selector <key=value>[,<key=value>…]
                                                 --storage-class <name>
                                                 [--namespace <namespace>] [--job-settings <file>]
                                                 [--label <key=value>]… [--annotation <key=value>]…
                                                 [--service-account <name>] [--disk <quantity>]
                                                 [--fetch-cpu <quantity>] [--fetch-memory <quantity>]
                                                 [--double-cpu <quantity>] [--double-memory <quantity>]
                                                 [--deadline <seconds>] [--prefix <name->]
                                                 [--repo <owner>/<name>] [--dry-run]

  --image            the worker image to test, by digest.
  --node-selector    the compute class the pod selects; it must admit runtimeClassName: gvisor.
  --storage-class    the storage class of the disk volume the clone and the issue roots go on.
  --namespace        the namespace to run in; the default is the one the pod's credential names.
  --job-settings     a file of `<name>=<value>` lines holding the deployment's node-selector,
                     storage-class, namespace, service-account, label and annotation values.
  --label            a label on the Job and on its pod template; repeatable.
  --annotation       an annotation on the Job and on its pod template; repeatable.
  --service-account  the pod's ServiceAccount (default none: the namespace's default account).
  --disk             the disk volume's size (default 120Gi).
  --fetch-cpu        the fetchers container's CPU, request and limit (default 16).
  --fetch-memory     its memory, request and limit (default 32Gi).
  --double-cpu       the double's CPU, request and limit (default 4).
  --double-memory    its memory, request and limit (default 4Gi).
  --deadline         activeDeadlineSeconds of the Job and its pod, at most 43200 (default 21600).
  --prefix           the Job's metadata.generateName, ending in a hyphen.
  --repo             the public repository the cache clones (default nodejs/node).
  --dry-run          render the manifest, validate it with kubectl (the namespace's admission where
                     this pod may create a Job, else kubectl's own schema), create nothing, and exit.

The values of the first three, of --namespace, of --service-account and of the labels and
annotations are the deployment's own; this public repository carries none of them.

exit statuses: 0 every check held; 1 the Job ran and a check did not hold; 2 the harness could not
run, or the run proved nothing; 3 the Job reached no verdict inside its deadline.
USAGE
}

refuse() {
  echo "repository-cache-burst-job: $*" >&2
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
    --service-account) service_account=$value ;;
    --job-settings) settings_file=$value ;;
    --label) labels+=("$value") ;;
    --annotation) annotations+=("$value") ;;
    --disk) disk=$value ;;
    --fetch-cpu) fetch_cpu=$value ;;
    --fetch-memory) fetch_memory=$value ;;
    --double-cpu) double_cpu=$value ;;
    --double-memory) double_memory=$value ;;
    --deadline) deadline=$value ;;
    --prefix) prefix=$value ;;
    --repo) repo=$value ;;
    *) refuse "unknown option $option" ;;
  esac
done

if [ -n "$settings_file" ]; then
  [ -r "$settings_file" ] || refuse "--job-settings $settings_file is not a readable file"
  line_number=0
  service_account_flag=0
  [ -z "$service_account" ] || service_account_flag=1
  while IFS= read -r line || [ -n "$line" ]; do
    line_number=$((line_number + 1))
    line=${line%$'\r'}
    [[ $line =~ ^[[:space:]]*(#|$) ]] && continue
    [[ $line == *=* ]] || refuse "$settings_file line $line_number is no <name>=<value> line"
    name=${line%%=*}
    value=${line#*=}
    case "$name" in
      node-selector) [ -n "$node_selector" ] || node_selector=$value ;;
      storage-class) [ -n "$storage_class" ] || storage_class=$value ;;
      namespace) [ -n "$namespace" ] || namespace=$value ;;
      service-account) [ "$service_account_flag" -eq 1 ] || service_account=$value ;;
      label) labels+=("$value") ;;
      annotation) annotations+=("$value") ;;
      *) refuse "$settings_file line $line_number names $name: the names are node-selector, storage-class, namespace, service-account, label and annotation" ;;
    esac
  done < "$settings_file"
fi

yaml_quote() {
  local text=$1
  [[ ! $text =~ [[:cntrl:]] ]] || return 1
  text=${text//\\/\\\\}
  text=${text//\"/\\\"}
  printf '"%s"' "$text"
}

digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
[ -n "$image" ] || refuse "no --image: name the worker image to test, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
[ -n "$node_selector" ] || refuse "no --node-selector: the namespace's admission requires the deployment's compute class"
[ -n "$storage_class" ] || refuse "no --storage-class: the clone goes on a disk volume of the deployment's storage class"
[[ $storage_class =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || refuse "the storage class $storage_class is no Kubernetes name"
[ -z "$service_account" ] || [[ $service_account =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || refuse "the service account $service_account is no Kubernetes name"
service_account_yaml=""
[ -z "$service_account" ] || service_account_yaml="      serviceAccountName: ${service_account}  # the deployment's account that holds no grant: the cache signs with the double"$'\n'
cpu_shape='^([0-9]+(\.[0-9]+)?|[0-9]+m)$'
quantity='^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|k|M|G|T|P)?$'
[[ $fetch_cpu =~ $cpu_shape ]] || refuse "--fetch-cpu $fetch_cpu is no CPU quantity"
[[ $double_cpu =~ $cpu_shape ]] || refuse "--double-cpu $double_cpu is no CPU quantity"
[[ $fetch_memory =~ $quantity ]] || refuse "--fetch-memory $fetch_memory is no quantity"
[[ $double_memory =~ $quantity ]] || refuse "--double-memory $double_memory is no quantity"
[[ $disk =~ $quantity ]] || refuse "--disk $disk is no quantity"
[[ $deadline =~ ^[1-9][0-9]*$ ]] || refuse "--deadline $deadline is no whole number of seconds"
[ "$deadline" -le 43200 ] || refuse "--deadline $deadline is over 43200, the longest docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md allows a workload"
case "$prefix" in
  *-) ;;
  *) refuse "the prefix $prefix does not end in a hyphen; the API server appends five characters to it" ;;
esac
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || refuse "--repo $repo is no <owner>/<name>"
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
command -v jq > /dev/null 2>&1 || refuse "no jq on PATH: the cache container's admitted CPU request is read back with it"

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd -- "$here/../.." && pwd)
probe=$here/repository-cache-burst-probe.sh
probe_name=repository-cache-burst-probe.sh
[ -r "$probe" ] || refuse "the probe is not beside this script at $probe; it is part of this recipe"
bash -n "$probe" || refuse "the probe $probe is not valid bash"
# shellcheck source-path=SCRIPTDIR source=lib/job-worker-capture.sh
. "$here/lib/job-worker-capture.sh" || refuse "the worker capture helper at $here/lib/job-worker-capture.sh could not be loaded"

double_pkg=packages/daemon/internal/repocache/fakegcs
double_files=()
for f in "$repo_root/$double_pkg"/*.go "$repo_root/$double_pkg"/cmd/fakegcs/*.go; do
  [ -e "$f" ] || continue
  case "$f" in *_test.go) continue ;; esac
  double_files+=("$f")
done
[ "${#double_files[@]}" -gt 0 ] || refuse "no Go source of the double under $double_pkg: the burst runs the double the cache's tests use"
[ -e "$repo_root/$double_pkg/cmd/fakegcs/main.go" ] || refuse "$double_pkg/cmd/fakegcs/main.go is missing: the Job builds the double from its command"
for f in "${double_files[@]}"; do
  outside=$(awk '
    /^import \(/ { block = 1; next }
    block && /^\)/ { block = 0 }
    block || /^import "/ { if (match($0, /"[^"]+"/)) print substr($0, RSTART + 1, RLENGTH - 2) }' "$f" |
    grep -E '^[^/]*\.' | grep -v '^github.com/sjawhar/legion/daemon/internal/repocache/fakegcs$' || true)
  [ -z "$outside" ] || refuse "${f#"$repo_root"/} imports $outside, which the Job's scratch module cannot fetch: the double is standard-library only"
done
go_directive=$(grep -m 1 -E '^go [0-9]' "$repo_root/packages/daemon/go.mod" || true)
[[ $go_directive =~ ^go\ [0-9]+\.[0-9]+(\.[0-9]+)?$ ]] || refuse "packages/daemon/go.mod holds no go line the scratch module can repeat"

checkout_head=$(git -C "$repo_root" rev-parse HEAD 2> /dev/null || echo unread)
checkout_state=$(git -C "$repo_root" status --porcelain -- "$double_pkg" "scripts/e2e/$probe_name" 2> /dev/null | wc -l || true)
if [ "$checkout_head" = unread ]; then
  tested_revision="unread: $repo_root is no git checkout"
elif [ "${checkout_state// /}" != 0 ]; then
  tested_revision="$checkout_head, with ${checkout_state// /} changed file(s) of the double or the probe in the working copy"
else
  tested_revision=$checkout_head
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

work=""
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
  [ -z "$work" ] || rm -rf "$work"
  echo "repository-cache-burst-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

work=$(mktemp -d "${TMPDIR:-/tmp}/repository-cache-burst-job.XXXXXX")

for index in "${!double_files[@]}"; do
  ! grep -qx "BURST_SRC_$index" "${double_files[$index]}" || refuse "a line of ${double_files[$index]#"$repo_root"/} is BURST_SRC_$index, the heredoc terminator the manifest writes it with"
done
! grep -qx BURST_PROBE_SH "$probe" || refuse "a line of the probe is BURST_PROBE_SH, the heredoc terminator the manifest writes it with"

write_file() {
  printf "cat > %s << '%s'\n" "$1" "$2"
  cat "$3"
  if [ -n "$(tail -c 1 "$3")" ]; then printf '\n'; fi
  printf '%s\n' "$2"
}

stage_double_script() {
  local index rel
  printf 'set -eu\n'
  printf 'mkdir -p /scratch/burst/module/internal/repocache/fakegcs/cmd/fakegcs\n'
  printf "cat > /scratch/burst/module/go.mod << 'BURST_GOMOD'\nmodule github.com/sjawhar/legion/daemon\n\n%s\nBURST_GOMOD\n" "$go_directive"
  for index in "${!double_files[@]}"; do
    rel=${double_files[$index]#"$repo_root"/packages/daemon/}
    write_file "/scratch/burst/module/$rel" "BURST_SRC_$index" "${double_files[$index]}"
  done
  printf 'echo "staged the double: %s Go files"\n' "${#double_files[@]}"
}

stage_probe_script() {
  printf 'set -eu\n'
  printf 'mkdir -p /scratch/burst /scratch/run/secrets\n'
  write_file "/scratch/burst/$probe_name" BURST_PROBE_SH "$probe"
  cat << 'SCRIPT'
umask 077
od -An -N16 -tx1 /dev/urandom | tr -d ' \n' > /scratch/run/secrets/provision-token
od -An -N16 -tx1 /dev/urandom | tr -d ' \n' > /scratch/run/secrets/cache-token
printf 'Authorization: Bearer %s\n' "$(cat /scratch/run/secrets/cache-token)" > /scratch/run/secrets/auth-header
echo "staged the probe and two throwaway tokens"
SCRIPT
}

stage_double_script > "$work/stage-double.sh"
stage_probe_script > "$work/stage-probe.sh"
for script in "$work/stage-double.sh" "$work/stage-probe.sh"; do
  size=$(wc -c < "$script")
  [ "$size" -lt "$script_limit" ] || refuse "$(basename "$script") is $size bytes, over $script_limit: a container argument over 131072 bytes is not executed"
done

indent_script() {
  awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }' "$1"
}

container_env() {
  cat << YAML
          env:
            - name: BURST_REPO
              value: $(yaml_quote "$repo")
            - name: BURST_IMAGE
              value: $(yaml_quote "$image")
            - name: BURST_IMAGE_REVISION
              value: $(yaml_quote "${image_revision//$'\n'/ }")
            - name: BURST_REVISION
              value: $(yaml_quote "$tested_revision")
            - name: BURST_DEADLINE
              value: "${deadline}"
YAML
}

container() {
  cat << YAML
        - name: $1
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
              cpu: "$2"
              memory: "$3"
              ephemeral-storage: "${ephemeral_storage}"
            limits:
              cpu: "$2"
              memory: "$3"
              ephemeral-storage: "${ephemeral_storage}"
YAML
  container_env
  cat << YAML
          volumeMounts:
            - name: scratch
              mountPath: /scratch
          # The image's ENTRYPOINT is \`legion\`; the probe's role is run instead.
          command: ["/bin/bash", "/scratch/burst/${probe_name}", "$4"]
YAML
}

init_container() {
  cat << YAML
        - name: $1
          image: ${image}
          imagePullPolicy: IfNotPresent
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
            seccompProfile:
              type: RuntimeDefault
          resources:
            requests:
              cpu: "250m"
              memory: "256Mi"
              ephemeral-storage: "${ephemeral_storage}"
            limits:
              cpu: "250m"
              memory: "256Mi"
              ephemeral-storage: "${ephemeral_storage}"
          volumeMounts:
            - name: scratch
              mountPath: /scratch
          command: ["/bin/bash", "-c"]
          args:
            - |
YAML
  indent_script "$2"
}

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
  backoffLimit: 2                          # a pod lost with its machine starts the run again elsewhere, once or twice
  podReplacementPolicy: Failed             # and only once the lost pod has ended
  template:
    metadata:
$(map_yaml "      " labels "${labels[@]}")
$(map_yaml "      " annotations "${annotations[@]}")
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: ${deadline} # on the pod template too; a manifest with one alone is refused
      terminationGracePeriodSeconds: 60
${service_account_yaml}      automountServiceAccountToken: false    # it carries no Kubernetes identity either, and needs none
      runtimeClassName: gvisor               # the cause measured is gVisor's
      nodeSelector:
${selector_yaml}      securityContext:
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
        fsGroup: 1000                        # the disk volume's root is writable by every container
      initContainers:
YAML
    init_container stage-double "$work/stage-double.sh"
    init_container stage-probe "$work/stage-probe.sh"
    echo "      containers:"
    container double "$double_cpu" "$double_memory" double
    container cache "$cache_cpu" "$cache_memory" cache
    container fetchers "$fetch_cpu" "$fetch_memory" fetchers
    cat << YAML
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

print_manifest() {
  awk '
    skipping {
      t = $0; sub(/^ +/, "", t)
      if (t == terminator) { printf "              # … %d lines of the file above\n", skipped; skipping = 0; print; next }
      skipped++; next
    }
    match($0, /<< .BURST_[A-Z0-9_]+.$/) {
      terminator = substr($0, RSTART + 4, RLENGTH - 5); skipping = 1; skipped = 0
    }
    { print }' "$1"
}

cpu_milli() {
  if [[ $1 == *m ]]; then echo "${1%m}"; else awk -v q="$1" 'BEGIN { printf "%d", q * 1000 + 0.5 }'; fi
}
mem_mib() {
  awk -v q="$1" 'BEGIN {
    n = q + 0; u = q; sub(/^[0-9.]+/, "", u)
    f["Ki"] = 1 / 1024; f["Mi"] = 1; f["Gi"] = 1024; f["Ti"] = 1048576; f["Pi"] = 1073741824
    f["k"] = 1000 / 1048576; f["M"] = 1e6 / 1048576; f["G"] = 1e9 / 1048576; f["T"] = 1e12 / 1048576; f["P"] = 1e15 / 1048576
    printf "%d", n * ((u == "") ? 1 / 1048576 : f[u]) + 0.5 }'
}

cache_cpu_read() {
  jq -r '.spec.template.spec.containers[] | select(.name == "cache") | "\(.resources.requests.cpu // "none") \(.resources.limits.cpu // "none")"' "$1"
}

cache_cpu_holds() {
  [ "$(cpu_milli "$1")" = "$(cpu_milli "$cache_cpu")" ] && [ "$(cpu_milli "$2")" = "$(cpu_milli "$cache_cpu")" ]
}

echo "== repository-cache-burst-job"
echo "namespace:     $namespace"
echo "image:         $image"
echo "revision:      $image_revision"
echo "checkout:      $repo_root"
echo "tested:        $tested_revision"
if [ "$image_revision" != "${image_revision#unread}" ]; then
  revision_note="the image's revision label is unread, so the image and the checkout are not compared"
elif [ "$image_revision" = "$checkout_head" ]; then
  revision_note="the image's revision label is the checkout's commit"
else
  revision_note="the image's revision label $image_revision is not the checkout's commit $checkout_head: the double and the image's cache are two heads"
fi
echo "comparison:    $revision_note"
echo "repository:    $repo"
echo "double:        $(printf '%s ' "${double_files[@]#"$repo_root"/}")"
echo "go directive:  $go_directive, as packages/daemon/go.mod holds it"
echo "init scripts:  stage-double $(wc -c < "$work/stage-double.sh") bytes, stage-probe $(wc -c < "$work/stage-probe.sh") bytes (a container argument is at most 131072)"
echo "service acct:  ${service_account:-namespace default}, no token mounted"
echo "disk:          $disk of class $storage_class, deadline $deadline s"
total_milli=$(($(cpu_milli "$cache_cpu") + $(cpu_milli "$double_cpu") + $(cpu_milli "$fetch_cpu")))
total_mib=$(($(mem_mib "$cache_memory") + $(mem_mib "$double_memory") + $(mem_mib "$fetch_memory")))
echo "requests:      cache $cache_cpu CPU $cache_memory (the production default), double $double_cpu CPU $double_memory, fetchers $fetch_cpu CPU $fetch_memory, each request = limit"
echo "pod requests:  $((total_milli / 1000)).$(printf '%03d' $((total_milli % 1000))) CPU, $((total_mib / 1024)) GiB memory, $disk disk (the init containers' 250m each run before the others and add nothing)"
echo "selector:"
printf '%s' "$selector_yaml"

if [ "$dry_run" -eq 1 ]; then
  manifest=$work/job-dry-run.yaml
  render_manifest "$(run_id)" "$manifest"
  echo
  echo "== the manifest, rendered and not created ($(wc -l < "$manifest") lines, $(wc -c < "$manifest") bytes; the embedded files' lines left out below)"
  print_manifest "$manifest"
  echo
  if [ "$(kubectl -n "$namespace" auth can-i create jobs 2> /dev/null || true)" = yes ]; then
    echo "== kubectl -n $namespace create --dry-run=server -o json -f <the manifest above>"
    kubectl -n "$namespace" create --dry-run=server -o json -f "$manifest" > "$work/admitted.json" || {
      echo "repository-cache-burst-job: the namespace's admission refused the manifest" >&2
      exit 2
    }
    echo "job.batch/$(jq -r '.metadata.name // .metadata.generateName' "$work/admitted.json") created (server dry run)"
    read -r cache_request cache_limit <<< "$(cache_cpu_read "$work/admitted.json")"
    echo "== the cache container as admitted: CPU request $cache_request, limit $cache_limit"
    if ! cache_cpu_holds "$cache_request" "$cache_limit"; then
      echo "repository-cache-burst-job: admission left the cache container a CPU request of $cache_request and a limit of $cache_limit, not $cache_cpu and $cache_cpu: pass the deployment's pod-template label that keeps a CPU request (--label), and run it again" >&2
      exit 2
    fi
    echo "== the other containers as admitted (a lowered request there costs the measurement nothing, since only the cache's counter is read):"
    jq -r '.spec.template.spec.containers[] | "   \(.name): request \(.resources.requests.cpu) limit \(.resources.limits.cpu)"' "$work/admitted.json"
    echo "== the pod template's securityContext as admitted: $(jq -c '.spec.template.spec.securityContext' "$work/admitted.json")"
  else
    echo "== this pod may not create a Job here, so the manifest is validated client-side only"
    echo "== kubectl create --dry-run=client -f <the manifest above>"
    kubectl create --dry-run=client -f "$manifest" || {
      echo "repository-cache-burst-job: kubectl refused the manifest" >&2
      exit 2
    }
  fi
  exit 0
fi

case "$revision_note" in
  *"are two heads"*)
    echo "repository-cache-burst-job: $revision_note" >&2
    exit 2
    ;;
esac

echo
echo "== what this pod may do in $namespace"
can_create=$(kubectl -n "$namespace" auth can-i create jobs 2>&1 || true)
echo "create jobs:   $can_create"
echo "get pods:      $(kubectl -n "$namespace" auth can-i get pods 2>&1 || true)"
echo "get pods/log:  $(kubectl -n "$namespace" auth can-i get pods/log 2>&1 || true)"
echo "delete jobs:   $(kubectl -n "$namespace" auth can-i delete jobs 2>&1 || true)"
if [ "$can_create" != yes ]; then
  echo "repository-cache-burst-job: this pod may not create a Job in $namespace, so nothing is run here" >&2
  exit 2
fi

run_label=$(run_id)
manifest=$work/job.yaml
render_manifest "$run_label" "$manifest"
echo
echo "== creating the Job ($run_label_key=$run_label)"
kubectl -n "$namespace" create -o json -f "$manifest" > "$work/created.json" || {
  echo "repository-cache-burst-job: the create was refused; nothing of this run is left" >&2
  exit 2
}
workload=$(jq -r .metadata.name "$work/created.json")
uid=$(jq -r .metadata.uid "$work/created.json")
managed_by=$(jq -r '.spec.managedBy // ""' "$work/created.json")
echo "workload: $workload (uid $uid)"
read -r cache_request cache_limit <<< "$(cache_cpu_read "$work/created.json")"
echo "the cache container as admitted: CPU request $cache_request, limit $cache_limit"
if ! cache_cpu_holds "$cache_request" "$cache_limit"; then
  echo "repository-cache-burst-job: admission left the cache container a CPU request of $cache_request and a limit of $cache_limit, not $cache_cpu and $cache_cpu, so the run is deleted: pass the deployment's pod-template label that keeps a CPU request (--label)" >&2
  exit 2
fi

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
  capture_start "$work/capture" "$worker_context" "$namespace" "$workload" "$poll" "$terminated_wait" \
    cache "$manager_workload" double fetchers image:stage-double image:stage-probe image:double image:cache image:fetchers || exit 2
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
    -o jsonpath='{range .items[*]}{.metadata.name}={.status.phase}/{.status.containerStatuses[?(@.name=="cache")].state.terminated.reason}{" "}{end}' 2> /dev/null || true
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

digest=${image#*@}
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
  ran=$(cat "$capture_dir/images")
  attempts_line=$(cat "$capture_dir/attempts")
  echo "the newest attempt: $pod (uid $pod_uid)"
  echo "  its cache container: ${terminated:-unreadable}"
  echo "  imageIDs:"
  while IFS= read -r line; do echo "    $line"; done <<< "${ran:-unreadable}"
  for container in double fetchers cache; do
    echo
    echo "== the log of $pod, container $container"
    log=$capture_dir/$container.log
    if [ "$(cat "$capture_dir/$container.status")" != 0 ]; then
      echo "the $container container's log could not be read"
      cat "$log" || true
      [ "$container" != cache ] || exit 2
      continue
    fi
    if [ "$container" = cache ]; then
      cat "$log"
    elif [ "$(wc -l < "$log")" -gt 120 ]; then
      head -n 50 "$log"
      echo "… $(($(wc -l < "$log") - 100)) lines left out …"
      tail -n 50 "$log"
    else
      cat "$log"
    fi
  done
  cache_log=$capture_dir/cache.log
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
    terminated=$("${pods_on[@]}" get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="cache")].state.terminated.reason}' 2> /dev/null || true)
    [ -z "$terminated" ] || break
    sleep 5
  done
  echo "  its cache container: ${terminated:-not terminated after $terminated_wait s}"

  ran=$("${pods_on[@]}" get pod "$pod" -o jsonpath='{range .status.initContainerStatuses[*]}{.name}={.imageID}{"\n"}{end}{range .status.containerStatuses[*]}{.name}={.imageID}{"\n"}{end}' 2> /dev/null || true)
  echo "  imageIDs:"
  while IFS= read -r line; do echo "    $line"; done <<< "${ran:-unreadable}"

  for container in double fetchers cache; do
    echo
    echo "== the log of $pod, container $container"
    log=$work/$container.log
    if ! "${pods_on[@]}" logs "pod/$pod" -c "$container" --tail=-1 > "$log" 2>&1; then
      echo "the $container container's log could not be read"
      cat "$log" || true
      [ "$container" != cache ] || exit 2
      continue
    fi
    if [ "$container" = cache ]; then
      cat "$log"
    elif [ "$(wc -l < "$log")" -gt 120 ]; then
      head -n 50 "$log"
      echo "… $(($(wc -l < "$log") - 100)) lines left out …"
      tail -n 50 "$log"
    else
      cat "$log"
    fi
  done
  attempts_line=$(pods_line)
  cache_log=$work/cache.log
fi

while IFS= read -r line; do
  [ -n "$line" ] || continue
  case "$line" in
    *"$digest"*) ;;
    *)
      echo
      echo "a container of $pod ran imageID [$line], which does not name the digest $digest"
      exit 2
      ;;
  esac
done <<< "$ran"
[ -n "$ran" ] || {
  echo
  echo "the image ids of $pod could not be read, so what it ran is unknown"
  exit 2
}

echo
echo "======== the verdict"
echo "image: $image"
echo "tested revision: $tested_revision"
echo "attempts: $attempts_line"
result=$(grep -x 'JOB-RESULT \(pass\|fail\|void\)' "$cache_log" | tail -n 1 || true)
case "$result" in
  "JOB-RESULT pass")
    echo "pass: every check held"
    exit 0
    ;;
  "JOB-RESULT fail")
    echo "fail: the log's CHECK lines say which did not hold"
    exit 1
    ;;
  "JOB-RESULT void")
    echo "void: the run proved nothing; the log says why (the attribution check, the control arm or the double)"
    exit 2
    ;;
esac
echo "the cache container's log carries no JOB-RESULT line, so it decided nothing"
case " $conditions " in
  *" Failed:DeadlineExceeded "*) exit 3 ;;
esac
exit 2
