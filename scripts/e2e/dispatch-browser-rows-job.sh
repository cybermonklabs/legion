#!/usr/bin/env bash
# Dispatch's browser rows in one Kubernetes Job: the list-key checks c-tab-each-box and
# c-list-continue, before a merge and again as the production check c-tab-production at the commit
# production serves. One Job, on the worker image the caller names by digest, fetches one commit of
# a public GitHub repository, merges a second commit into it where --merge-with names one, builds
# Dispatch's web client, its contracts and the dispatch-e2e server from that tree, and builds the
# web client of --control-commit where one is named. It starts a PostgreSQL of its own, installs
# Playwright's Chromium, and runs each row of the row list, one spec file at a time with
# --workers=1 and --retries=0, each on a database of its own. A row holds when Playwright's exit
# status matches the row's `expect`: `pass` for a row of the tested tree, `fail` for a negative
# control served the control commit's client.
#
# It is two files: this harness, which renders the Job, creates it and reads its verdict, and
# `lib/dispatch-browser-rows-job.py`, the program the Job runs inside the image, whose header says
# what it reads and writes. A Job holds no checkout, so this harness writes the program into the
# Job's command; neither file is changed without the other.
#
# The Job writes its results to Cloud Storage, because the pod of a Job that a MultiKueue manager
# placed on a worker cluster is gone with its log once the Job ends: <bucket>/<prefix>/<job>/
# results.json after every step, and <bucket>/<prefix>/<job>/logs.tar.gz, every step's log, at its
# end. The Job's pod writes with the token its own metadata server gives it, and this harness reads
# with the token of the pod that runs it, so both identities must reach the bucket.
#
# Inputs. Every value private to a deployment is an input and never a literal here: this
# repository is public, and its deployment's namespace, credentials, compute class, bucket and the
# labels and annotations its admission requires are in that deployment's own declaration.
#
#   --commit <40 hex>               required: the commit to build and test.
#   --merge-with <40 hex>           a commit merged into --commit before the build, such as the tip
#                                   of the base branch, for a check made on the head merged with
#                                   its base. The Job prints the merge commit and its tree.
#   --control-commit <40 hex>       a commit whose web client the rows with "client": "control"
#                                   are served, for a negative control.
#   --repo <owner>/<name>           the public repository the commits are in (default
#                                   cybermonklabs/legion).
#   --rows <file>                   a JSON array of rows, each {"label", "spec", "project", "grep",
#                                   "client", "expect"}; "spec" is a file under
#                                   packages/dispatch/e2e/, "project" a Playwright project of
#                                   e2e/playwright.config.ts (default chromium), "grep" a --grep
#                                   pattern or null, "client" head or control (default head) and
#                                   "expect" pass or fail (default pass). The default list is the
#                                   reviewed rows of c-tab-each-box and c-list-continue, printed by
#                                   --print-rows.
#   --image <ref>@sha256:<64 hex>   required: the worker image the Job runs, by digest, never by
#                                   tag. It must hold git, bun, go, python3 and PostgreSQL under
#                                   /usr/lib/postgresql/<version>/bin.
#   --bucket <name>                 required: the Cloud Storage bucket the Job writes its results
#                                   to.
#   --object-prefix <prefix>        required: the object prefix under that bucket.
#   --kubeconfig <path>             the kubeconfig kubectl creates and reads the Job with (default:
#                                   kubectl's own).
#   --namespace <namespace>         the namespace to run in. The default is the one the pod's own
#                                   credential names (/var/run/secrets/kubernetes.io/
#                                   serviceaccount/namespace).
#   --node-selector <key=value>[,…] the compute class the Job's pod selects.
#   --label <key=value>             repeatable: a label on the Job's metadata and on its pod
#                                   template's, as the namespace's admission requires.
#   --annotation <key=value>        repeatable: an annotation on both, the same way.
#   --cpu <quantity>                the container's CPU, request and limit (default 2).
#   --memory <quantity>             its memory, request and limit (default 6Gi): one run of the
#                                   build and the rows peaked at 3.8 GiB.
#   --disk <quantity>               the Job's emptyDir and ephemeral storage (default 20Gi).
#   --deadline <seconds>            activeDeadlineSeconds on the Job and on its pod template
#                                   (default 9000; at most 43200, which docs/kubernetes.md allows).
#   --prefix <generateName prefix>  the Job's metadata.generateName, ending in a hyphen (default
#                                   dispatch-browser-rows-).
#   --out <directory>               where this harness writes results.json and logs.tar.gz (default:
#                                   a new directory under ${TMPDIR:-/tmp}).
#   --print-rows                    print the default row list and exit.
#   --dry-run                       render the manifest, validate it with kubectl (the namespace's
#                                   admission where this credential may create a Job, else
#                                   kubectl's own schema), create nothing, and exit.
#
# Fixed here: gVisor; both deadlines; ttlSecondsAfterFinished; backoffLimit 2 with
# podReplacementPolicy Failed and a pod failure policy that counts a disruption as an attempt and
# fails the Job on any other non-zero exit; no service account token; the container's security
# context (fsGroup 1000, no privilege escalation, every capability dropped, the RuntimeDefault
# seccomp profile); and requests equal to limits.
#
# Exit statuses:
#
#   0  every row held: results.json says `verdict: pass`.
#   1  the Job ran and a row did not hold: results.json says `verdict: fail`, and each row's
#      `held`, `exit` and `totals` say which.
#   2  the harness could not run: a usage error, a missing input, no Kubernetes credential or a
#      namespace that refuses the Job, results that could not be read, or a Job that reached no
#      verdict (results.json names its `failure`). Nothing is proved either way.
#   3  the Job reached no verdict inside its deadline. Nothing is proved either way.
#
# Read the verdict from results.json and never from the Job's phase: the program exits 0 on a
# failed verdict as well, so the Job does not start another attempt to reach the same one.
#
# This script is synchronous and runs for as long as the Job does, an hour and more for the default
# rows; its clean-up is a trap, so a role that runs it from its own bash tool runs it detached, the
# way docs/kubernetes.md, "Running a workload in the cluster from a role", sets out:
#
#   log=$(mktemp "${TMPDIR:-/tmp}/dispatch-browser-rows.XXXXXX")
#   flock "$log" setsid -f bash scripts/e2e/dispatch-browser-rows-job.sh \
#     --commit <sha> --image <digest> --bucket <bucket> --object-prefix <prefix> \
#     --kubeconfig <path> --namespace <namespace> --node-selector <key=value> \
#     --label <key=value> … --annotation <key=value> … > "$log" 2>&1 < /dev/null
#   flock "$log" cat "$log"     # waits for the run to end, then prints everything it printed
set -euo pipefail

job_ttl=86400            # after it finishes; docs/kubernetes.md allows 86400
pod_wait=1800            # for the Job to start: a queue can hold it, and a compute class makes a machine first
poll=30                  # how often the wait reads the Job and its results

namespace_file=/var/run/secrets/kubernetes.io/serviceaccount/namespace

commit=""
merge_with=""
control_commit=""
repo=cybermonklabs/legion
rows_file=""
image=""
bucket=""
object_prefix=""
kubeconfig=""
namespace=""
node_selector=""
labels=()
annotations=()
cpu=2
memory=6Gi
disk=20Gi
deadline=9000
prefix=dispatch-browser-rows-
out=""
dry_run=0
print_rows=0

default_rows='[
  {"label": "textarea-list-tab", "spec": "textarea-list-tab.e2e.ts"},
  {"label": "textarea-list-continue", "spec": "textarea-list-continue.e2e.ts"},
  {"label": "textarea-list-typing", "spec": "textarea-list-typing.e2e.ts"},
  {"label": "textarea-list-controls", "spec": "textarea-list-controls.e2e.ts"},
  {"label": "list-tab", "spec": "list-tab.e2e.ts"},
  {"label": "rich-list-tab", "spec": "rich-list-tab.e2e.ts"},
  {"label": "keyboard-stub", "spec": "keyboard.stub.e2e.ts", "project": "stub"},
  {"label": "agent-skill-completion", "spec": "agent-skill-completion.e2e.ts"},
  {"label": "btw-empty", "spec": "btw.e2e.ts", "grep": "/btw with nothing after it"},
  {"label": "agents-mode", "spec": "agents.e2e.ts", "grep": "a mode no selected agent advertises leaves Send dead"}
]'

usage() {
  cat << 'USAGE'
usage: scripts/e2e/dispatch-browser-rows-job.sh --commit <40 hex> --image <ref>@sha256:<64 hex>
                                                --bucket <name> --object-prefix <prefix>
                                                [--merge-with <40 hex>] [--control-commit <40 hex>]
                                                [--repo <owner>/<name>] [--rows <file>]
                                                [--kubeconfig <path>] [--namespace <namespace>]
                                                [--node-selector <key=value>[,<key=value>…]]
                                                [--label <key=value>]… [--annotation <key=value>]…
                                                [--cpu <quantity>] [--memory <quantity>]
                                                [--disk <quantity>] [--deadline <seconds>]
                                                [--prefix <name->] [--out <directory>]
                                                [--print-rows] [--dry-run]

  --commit          the commit to build and test.
  --merge-with      a commit merged into --commit before the build, such as the base branch's tip.
  --control-commit  a commit whose web client the rows with "client": "control" are served.
  --repo            the public GitHub repository of the commits (default cybermonklabs/legion).
  --rows            a JSON array of rows {label, spec, project, grep, client, expect}; the default
                    is the reviewed rows of c-tab-each-box and c-list-continue (--print-rows).
  --image           the worker image the Job runs, by digest.
  --bucket          the Cloud Storage bucket the Job writes its results to.
  --object-prefix   the object prefix under that bucket.
  --kubeconfig      the kubeconfig kubectl creates and reads the Job with.
  --namespace       the namespace to run in; the default is the one the pod's credential names.
  --node-selector   the compute class the pod selects.
  --label           a label on the Job and on its pod template; repeatable.
  --annotation      an annotation on the Job and on its pod template; repeatable.
  --cpu             CPU, request and limit (default 2).
  --memory          memory, request and limit (default 6Gi).
  --disk            the emptyDir and ephemeral storage (default 20Gi).
  --deadline        activeDeadlineSeconds of the Job and its pod, at most 43200 (default 9000).
  --prefix          the Job's metadata.generateName, ending in a hyphen.
  --out             where results.json and logs.tar.gz are written (default: a new directory).
  --print-rows      print the default row list and exit.
  --dry-run         render the manifest, validate it with kubectl, create nothing, and exit.

The values of --image, --bucket, --object-prefix, --kubeconfig, --namespace, --node-selector and
of the labels and annotations are the deployment's own; this public repository carries none of
them.

exit statuses: 0 every row held; 1 the Job ran and a row did not hold; 2 the harness could not run
and nothing is proved; 3 the Job reached no verdict inside its deadline.
USAGE
}

refuse() {
  echo "dispatch-browser-rows-job: $*" >&2
  echo >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    --print-rows) print_rows=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --*=*) option=${1%%=*}; value=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || refuse "$1 takes a value"; option=$1; value=$2; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
  case "$option" in
    --commit) commit=$value ;;
    --merge-with) merge_with=$value ;;
    --control-commit) control_commit=$value ;;
    --repo) repo=$value ;;
    --rows) rows_file=$value ;;
    --image) image=$value ;;
    --bucket) bucket=$value ;;
    --object-prefix) object_prefix=$value ;;
    --kubeconfig) kubeconfig=$value ;;
    --namespace) namespace=$value ;;
    --node-selector) node_selector=$value ;;
    --label) labels+=("$value") ;;
    --annotation) annotations+=("$value") ;;
    --cpu) cpu=$value ;;
    --memory) memory=$value ;;
    --disk) disk=$value ;;
    --deadline) deadline=$value ;;
    --prefix) prefix=$value ;;
    --out) out=$value ;;
    *) refuse "unknown option $option" ;;
  esac
done

command -v python3 > /dev/null 2>&1 || refuse "no python3 on PATH: it renders the manifest and reads the results"

if [ "$print_rows" = 1 ]; then
  printf '%s\n' "$default_rows"
  exit 0
fi

sha_shape='^[0-9a-f]{40}$'
[[ $commit =~ $sha_shape ]] || refuse "--commit ${commit:-<none>} is no 40-character lower-case commit"
[ -z "$merge_with" ] || [[ $merge_with =~ $sha_shape ]] || refuse "--merge-with $merge_with is no 40-character lower-case commit"
[ -z "$control_commit" ] || [[ $control_commit =~ $sha_shape ]] || refuse "--control-commit $control_commit is no 40-character lower-case commit"
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || refuse "--repo $repo is no <owner>/<name>"
digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
[ -n "$image" ] || refuse "no --image: name the worker image, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
[ -n "$bucket" ] || refuse "no --bucket: the Job writes its results to a Cloud Storage bucket"
[[ $bucket =~ ^[a-z0-9][-a-z0-9_.]{1,220}[a-z0-9]$ ]] || refuse "--bucket $bucket is no bucket name"
[ -n "$object_prefix" ] || refuse "no --object-prefix: name the prefix the results go under"
[[ $object_prefix =~ ^[A-Za-z0-9][-A-Za-z0-9_./]*$ ]] || refuse "--object-prefix $object_prefix holds a character this harness does not pass to an object name"
[[ $cpu =~ ^([0-9]+(\.[0-9]+)?|[0-9]+m)$ ]] || refuse "--cpu $cpu is no CPU quantity"
quantity='^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|k|M|G|T|P)?$'
[[ $memory =~ $quantity ]] || refuse "--memory $memory is no quantity"
[[ $disk =~ $quantity ]] || refuse "--disk $disk is no quantity"
[[ $deadline =~ ^[1-9][0-9]*$ ]] || refuse "--deadline $deadline is no whole number of seconds"
[ "$deadline" -le 43200 ] || refuse "--deadline $deadline is over 43200, the longest docs/kubernetes.md allows a workload"
case "$prefix" in
  *-) ;;
  *) refuse "the prefix $prefix does not end in a hyphen; the API server appends five characters to it" ;;
esac
[[ $prefix =~ ^[a-z0-9][-a-z0-9]{0,51}-$ ]] || refuse "the prefix $prefix is no Job name prefix of at most 53 lower-case letters, digits and hyphens"
if [ -n "$kubeconfig" ]; then
  [ -r "$kubeconfig" ] || refuse "the kubeconfig $kubeconfig is not readable"
  export KUBECONFIG=$kubeconfig
fi
if [ -z "$namespace" ]; then
  [ -r "$namespace_file" ] || refuse "no --namespace and no $namespace_file: this pod holds no projected Kubernetes credential, so it can start no workload"
  namespace=$(cat "$namespace_file")
fi
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "the namespace $namespace is no Kubernetes name"
if [ -n "$rows_file" ]; then
  [ -r "$rows_file" ] || refuse "the rows file $rows_file is not readable"
  rows=$(cat "$rows_file")
else
  rows=$default_rows
fi
for pair in "${labels[@]}" "${annotations[@]}"; do
  [[ $pair == *=* ]] || refuse "the label or annotation $pair is no key=value pair"
done
if [ -n "$node_selector" ]; then
  IFS=, read -r -a selector_pairs <<< "$node_selector"
  for pair in "${selector_pairs[@]}"; do
    [[ $pair == *=* ]] || refuse "the node selector entry $pair is no key=value pair"
  done
fi

command -v kubectl > /dev/null 2>&1 || refuse "no kubectl on PATH"
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
program=$here/lib/dispatch-browser-rows-job.py
[ -r "$program" ] || refuse "the program is not at $program; it is part of this recipe"
python3 -c 'import ast, sys; ast.parse(open(sys.argv[1]).read(), sys.argv[1])' "$program" ||
  refuse "the program $program is not valid Python"

if [ -z "$out" ]; then
  out=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-browser-rows.XXXXXX")
fi
mkdir -p -- "$out"
manifest=$out/job.json

# The manifest, as JSON. Python renders it from the inputs, so no value is pasted into a document
# whose quoting a value could change, and it refuses a row list, a label, an annotation or a
# node selector that is not what Kubernetes and the program accept.
labels_text=$(printf '%s\n' "${labels[@]}")
annotations_text=$(printf '%s\n' "${annotations[@]}")
DBR_IN_ROWS=$rows DBR_IN_LABELS=$labels_text DBR_IN_ANNOTATIONS=$annotations_text \
  DBR_IN_NODE_SELECTOR=$node_selector DBR_IN_REPO=$repo DBR_IN_COMMIT=$commit DBR_IN_MERGE_WITH=$merge_with \
  DBR_IN_CONTROL_COMMIT=$control_commit DBR_IN_BUCKET=$bucket DBR_IN_OBJECT_PREFIX=$object_prefix \
  DBR_IN_IMAGE=$image DBR_IN_CPU=$cpu DBR_IN_MEMORY=$memory DBR_IN_DISK=$disk DBR_IN_DEADLINE=$deadline \
  DBR_IN_JOB_TTL=$job_ttl DBR_IN_PREFIX=$prefix DBR_IN_NAMESPACE=$namespace \
  python3 - "$program" "$manifest" << 'PYTHON' || refuse "the inputs above did not render a manifest"
import json, os, re, sys

program, manifest = sys.argv[1], sys.argv[2]
get = lambda name: os.environ['DBR_IN_' + name]
qualified = re.compile(r'^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$')
label_value = re.compile(r'^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$')

def fail(message):
    print('dispatch-browser-rows-job: ' + message, file=sys.stderr)
    sys.exit(1)

def pairs(text, kind, values):
    found = {}
    for pair in [line for line in text.split('\n') if line]:
        key, value = pair.split('=', 1)
        if not qualified.match(key):
            fail('the %s key %s is no Kubernetes key' % (kind, key))
        if values is not None and (not values.match(value) or len(value) > 63):
            fail('the %s value of %s is no label value: at most 63 letters, digits, -, _ and .' % (kind, key))
        if key in found:
            fail('the %s %s is given twice' % (kind, key))
        found[key] = value
    return found

labels = pairs(get('LABELS'), 'label', label_value)
annotations = pairs(get('ANNOTATIONS'), 'annotation', None)
selector = pairs(get('NODE_SELECTOR').replace(',', '\n'), 'node selector', label_value)
try:
    rows = json.loads(get('ROWS'))
except ValueError as error:
    fail('the row list is no JSON: %s' % error)
if not isinstance(rows, list) or not rows:
    fail('the row list is no non-empty JSON array')
seen = set()
for row in rows:
    if not isinstance(row, dict) or set(row) - {'label', 'spec', 'project', 'grep', 'client', 'expect'}:
        fail('a row is no object of label, spec, project, grep, client and expect: %s' % json.dumps(row))
    row.setdefault('project', 'chromium')
    row.setdefault('grep', None)
    row.setdefault('client', 'head')
    row.setdefault('expect', 'pass')
    if not isinstance(row.get('label'), str) or not re.match(r'^[a-z0-9][-a-z0-9]{0,50}$', row['label']) or row['label'] in seen:
        fail('the row label %r is no unique lower-case name of letters, digits and hyphens' % row.get('label'))
    seen.add(row['label'])
    if not isinstance(row.get('spec'), str) or not re.match(r'^[A-Za-z0-9][-A-Za-z0-9_.]*\.e2e\.ts$', row['spec']):
        fail('the row %s names no spec file of packages/dispatch/e2e/: %r' % (row['label'], row.get('spec')))
    if not re.match(r'^[a-z0-9][-a-z0-9]*$', row['project']):
        fail('the row %s names no Playwright project: %r' % (row['label'], row['project']))
    if row['grep'] is not None and (not isinstance(row['grep'], str) or not row['grep']):
        fail('the row %s has a grep that is no pattern' % row['label'])
    if row['client'] not in ('head', 'control'):
        fail('the row %s has client %r, not head or control' % (row['label'], row['client']))
    if row['client'] == 'control' and not get('CONTROL_COMMIT'):
        fail('the row %s is served the control client, and no --control-commit names one' % row['label'])
    if row['expect'] not in ('pass', 'fail'):
        fail('the row %s expects %r, not pass or fail' % (row['label'], row['expect']))

env = {
    'DBR_REPO': get('REPO'), 'DBR_COMMIT': get('COMMIT'), 'DBR_MERGE_WITH': get('MERGE_WITH'),
    'DBR_CONTROL_COMMIT': get('CONTROL_COMMIT'), 'DBR_ROWS': json.dumps(rows), 'DBR_BUCKET': get('BUCKET'),
    'DBR_OBJECT_PREFIX': get('OBJECT_PREFIX'),
}
container = {
    'name': 'rows',
    'image': get('IMAGE'),
    'command': ['python3', '-u', '-c', open(program).read()],
    'env': [{'name': key, 'value': value} for key, value in env.items()]
           + [{'name': 'DBR_JOB', 'valueFrom': {'fieldRef': {'fieldPath': "metadata.labels['job-name']"}}}],
    'resources': {
        'requests': {'cpu': get('CPU'), 'memory': get('MEMORY'), 'ephemeral-storage': get('DISK')},
        'limits': {'cpu': get('CPU'), 'memory': get('MEMORY'), 'ephemeral-storage': get('DISK')},
    },
    'volumeMounts': [{'name': 'work', 'mountPath': '/work'}],
    'securityContext': {'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']}},
}
pod = {
    'restartPolicy': 'Never',
    'runtimeClassName': 'gvisor',
    'automountServiceAccountToken': False,
    'activeDeadlineSeconds': int(get('DEADLINE')),
    'securityContext': {'fsGroup': 1000, 'runAsNonRoot': True, 'seccompProfile': {'type': 'RuntimeDefault'}},
    'volumes': [{'name': 'work', 'emptyDir': {'sizeLimit': get('DISK')}}],
    'containers': [container],
}
if selector:
    pod['nodeSelector'] = selector
job = {
    'apiVersion': 'batch/v1',
    'kind': 'Job',
    'metadata': {'generateName': get('PREFIX'), 'namespace': get('NAMESPACE'), 'labels': labels, 'annotations': annotations},
    'spec': {
        'backoffLimit': 2,
        'podReplacementPolicy': 'Failed',
        'ttlSecondsAfterFinished': int(get('JOB_TTL')),
        'activeDeadlineSeconds': int(get('DEADLINE')),
        'podFailurePolicy': {'rules': [
            {'action': 'Count', 'onPodConditions': [{'type': 'DisruptionTarget', 'status': 'True'}]},
            {'action': 'FailJob', 'onExitCodes': {'containerName': 'rows', 'operator': 'NotIn', 'values': [0]}},
        ]},
        'template': {'metadata': {'labels': labels, 'annotations': annotations}, 'spec': pod},
    },
}
with open(manifest, 'w') as target:
    json.dump(job, target, indent=1)
print('rows: ' + ', '.join(row['label'] + (' (' + row['client'] + ', expect ' + row['expect'] + ')' if row['client'] != 'head' or row['expect'] != 'pass' else '') for row in rows))
PYTHON

if [ "$dry_run" = 1 ]; then
  echo "== the manifest: $manifest"
  python3 -c 'import json, sys; job = json.load(open(sys.argv[1])); job["spec"]["template"]["spec"]["containers"][0]["command"][3] = "<lib/dispatch-browser-rows-job.py>"; print(json.dumps(job, indent=1))' "$manifest"
  if [ "$(kubectl -n "$namespace" auth can-i create jobs 2> /dev/null || true)" = yes ]; then
    echo "== kubectl -n $namespace create --dry-run=server -f <the manifest above>"
    kubectl -n "$namespace" create --dry-run=server -f "$manifest" || refuse "the namespace refused the manifest"
  else
    echo "== kubectl create --dry-run=client -f <the manifest above> (this credential may not create a Job in $namespace)"
    kubectl create --dry-run=client -f "$manifest" || refuse "kubectl refused the manifest"
  fi
  exit 0
fi

# gcs_get <object> <file>: one object of the bucket, read with this pod's own token. Exit 0 when it
# was read, 4 when it does not exist yet, 1 on any other failure.
gcs_get() {
  python3 - "$bucket" "$1" "$2" << 'PYTHON'
import json, os, sys, urllib.error, urllib.parse, urllib.request

bucket, name, target = sys.argv[1], sys.argv[2], sys.argv[3]
metadata = 'http://' + os.environ.get('GCE_METADATA_HOST', 'metadata.google.internal')
request = urllib.request.Request(metadata + '/computeMetadata/v1/instance/service-accounts/default/token',
                                 headers={'Metadata-Flavor': 'Google'})
with urllib.request.urlopen(request, timeout=20) as response:
    token = json.load(response)['access_token']
url = ('https://storage.googleapis.com/storage/v1/b/' + bucket + '/o/' + urllib.parse.quote(name, safe='')
       + '?alt=media')
try:
    with urllib.request.urlopen(urllib.request.Request(url, headers={'Authorization': 'Bearer ' + token}), timeout=300) as response:
        data = response.read()
except urllib.error.HTTPError as error:
    sys.exit(4 if error.code == 404 else 1)
with open(target, 'wb') as out:
    out.write(data)
PYTHON
}

created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name}' -f "$manifest") || refuse "kubectl did not create the Job"
workload=$created
echo "== created Job $namespace/$workload"
echo "   results: gs://$bucket/${object_prefix%/}/$workload/results.json and logs.tar.gz"

finished=0
cleanup() {
  if [ "$finished" = 0 ]; then
    echo "== interrupted: deleting Job $namespace/$workload"
    kubectl -n "$namespace" delete job "$workload" --ignore-not-found --wait=false || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

results=$out/results.json
wait_until=$((SECONDS + deadline + pod_wait))
status=""
while :; do
  if gcs_get "${object_prefix%/}/$workload/results.json" "$results.part"; then
    mv -f "$results.part" "$results"
    if python3 -c 'import json, sys; sys.exit(0 if json.load(open(sys.argv[1])).get("complete") else 1)' "$results"; then
      break
    fi
  else
    code=$?
    rm -f "$results.part"
    [ "$code" = 4 ] || echo "   the results could not be read this time (exit $code); reading them again"
  fi
  status=$(kubectl -n "$namespace" get job "$workload" -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}' 2> /dev/null || true)
  case " $status " in
    *" Failed "*)
      # The Job failed with no complete results: read them once more, since the last write and
      # the condition can cross.
      sleep "$poll"
      if gcs_get "${object_prefix%/}/$workload/results.json" "$results"; then break; fi
      finished=1
      echo "the Job failed and left no complete results: $status"
      exit 2
      ;;
  esac
  if [ "$SECONDS" -ge "$wait_until" ]; then
    finished=1
    echo "the Job reached no verdict inside $((deadline + pod_wait)) s"
    exit 3
  fi
  sleep "$poll"
done
finished=1

if gcs_get "${object_prefix%/}/$workload/logs.tar.gz" "$out/logs.tar.gz"; then
  python3 - "$results" "$out/logs.tar.gz" << 'PYTHON' || echo "the logs archive does not match results.json's digest"
import hashlib, json, sys

expected = json.load(open(sys.argv[1])).get('artifact', {}).get('sha256')
actual = hashlib.sha256(open(sys.argv[2], 'rb').read()).hexdigest()
sys.exit(0 if expected == actual else 1)
PYTHON
else
  echo "the logs archive could not be read"
fi

echo "======== the verdict ($results)"
python3 - "$results" << 'PYTHON'
import json, sys

results = json.load(open(sys.argv[1]))
print('tested:  %s (tree %s), %s merged with %s' % (results.get('tested_commit'), results.get('tested_tree'), results.get('commit'), results.get('merge_with') or 'nothing'))
print('clients: %s' % json.dumps(results.get('entries')))
for label, row in results.get('rows', {}).items():
    print('%-28s exit=%-3s expect=%-4s held=%-5s %s' % (label, row['exit'], row['expect'], str(row['held']).lower(), ' '.join(count + ' ' + kind for count, kind in row['totals'])))
if results.get('failure'):
    print('failure: ' + results['failure'])
print('verdict: %s' % results.get('verdict', 'none'))
PYTHON
case "$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("verdict", ""))' "$results")" in
  pass) exit 0 ;;
  fail) exit 1 ;;
  *) exit 2 ;;
esac
