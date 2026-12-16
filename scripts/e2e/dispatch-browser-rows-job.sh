#!/usr/bin/env bash
# Dispatch's browser rows in one Kubernetes Job, before a merge or at the commit production serves.
# One Job, on the worker image the caller names by digest, fetches one commit of
# a public GitHub repository, merges a second commit into it where --merge-with names one, builds
# Dispatch's web client, its contracts and the dispatch-e2e server from that tree, and builds the
# web client of --control-commit where one is named. It starts a PostgreSQL of its own, installs
# Playwright's Chromium, and runs each row of the row list, one spec file at a time with
# --workers=1 and --retries=0, each on a database of its own. A row of `expect: pass`, a row of the
# tested tree, holds when Playwright exits 0 with at least one test passed and none failed. A row
# of `expect: fail`, a negative control served the control commit's client, must name a grep and a
# fail_at, and holds only when Playwright exits 1 with at least one test failed, the first error of
# each failed test an assertion's (`expect(`) at the place fail_at names, and no test interrupted,
# skipped or unrun: a spec or grep that matches no test, a server start that fails, a fixture or
# hook that throws rather than asserts, and an assertion of the test's setup before the one
# fail_at names hold no row. Each row's result names its failed tests.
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
# with the token of the pod that runs it, so both identities must reach the bucket. The Job's pod
# runs the install scripts and the tests of the commits it is given, and it can be given any commit
# the public repository serves, a fork's pull request head among them. That code can read the
# metadata server's token as the program does, which automountServiceAccountToken: false does not
# prevent, so the Job's identity must hold no permission beyond writing objects under the one
# object prefix. Both read the metadata server at GCE_METADATA_HOST where that is set. This harness
# reads Cloud Storage at STORAGE_EMULATOR_HOST where it is set, the variable Google's own clients
# read for a Storage emulator, as lib/dispatch-browser-rows-job.test.ts sets it, and sends the
# emulator no token, as those clients send it no credential; the manifest gives the Job no such
# variable, so the program writes to https://storage.googleapis.com.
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
#   --rows <file>                   required: a JSON array of rows, each {"label", "spec",
#                                   "project", "grep", "client", "expect", "fail_at"}; "spec" is a
#                                   file under packages/dispatch/e2e/, "project" a Playwright
#                                   project of e2e/playwright.config.ts (default chromium), "grep" a
#                                   --grep pattern or null, "client" head or control (default head),
#                                   "expect" pass or fail (default pass), and "fail_at" null, or,
#                                   for a row that expects fail, which names a grep too, a Python
#                                   regular expression that the first error of each failed test
#                                   must match by its message's first line, such as `Error:
#                                   expect(received).toBe(expected) // Object.is equality`, or by
#                                   its stack's first frame under e2e/, such as
#                                   `e2e/textarea-list-tab.e2e.ts:23:36`.
#                                   packages/dispatch/e2e/textarea-list.rows.json holds the rows of
#                                   the textareas' list keys.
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
#   --dry-run                       render the manifest, validate it with kubectl (the namespace's
#                                   admission where this credential may create a Job, else
#                                   kubectl's own schema), create nothing, and exit; it needs no
#                                   setsid.
#
# DISPATCH_BROWSER_ROWS_POLL_SECONDS, in the environment, sets how often the wait reads the Job and
# its results (default 30).
#
# Fixed here: gVisor; both deadlines; ttlSecondsAfterFinished; backoffLimit 2 with
# podReplacementPolicy Failed and a pod failure policy that counts a disruption as an attempt and
# fails the Job on any other non-zero exit; no service account token; the container's security
# context (fsGroup 1000, no privilege escalation, every capability dropped, the RuntimeDefault
# seccomp profile); requests equal to limits; and the label dispatch-browser-rows-run on the Job's
# own metadata, a value drawn for each run, by which the clean-up finds a Job whose name it never
# read.
#
# Exit statuses:
#
#   0  every row held: results.json is complete, says `verdict: pass`, `exit: 0` and no
#      `failure`, names this run's commit, --merge-with, --control-commit and rows, and
#      logs.tar.gz matches its `artifact.sha256`.
#   1  the Job ran and a row did not hold: the same checks held, results.json says
#      `verdict: fail`, and each row's `held`, `exit`, `totals` and `failed_tests` say which.
#   2  the harness could not run or the Job proved nothing: a usage error, a missing input, no
#      Kubernetes credential or a namespace that refuses the Job, results that could not be read,
#      a Job that failed short of its deadline without complete results, results.json that names
#      a `failure` or a non-zero `exit`, a logs archive that could not be read or does not match
#      results.json's digest, or results.json whose commit, merge_with, control_commit or rows are
#      not this run's inputs. Nothing is proved either way.
#   3  the Job reached no verdict inside its deadline: it failed at its activeDeadlineSeconds
#      without complete results, or it had not ended when the wait passed that deadline and the
#      time a Job may wait to start. Nothing is proved either way.
#
# Read the verdict from results.json and never from the Job's phase: the program exits 0 on a
# failed verdict as well, and the Job completes. On any other exit of the program the pod failure
# policy fails the Job, and no attempt follows. A pod that a disruption ended (its DisruptionTarget
# condition), or that failed before the program exited, counts toward backoffLimit 2 instead, and
# the Job starts another attempt, which runs the program from its start under the same Job name
# and so writes the same objects.
#
# This script is synchronous and runs for as long as the Job does, an hour and more for the
# textareas' list-key rows. Its clean-up is an EXIT trap set before the create: on every exit that
# read no complete results.json (an INT, TERM or HUP, a Job that failed without them, the
# deadline, a refused create) it deletes the Job, by its name, or by this run's label where the
# create's answer never came, so no Job runs on to its deadline unread; a Job whose complete
# results were read is left to ttlSecondsAfterFinished. Once the trap runs, its shell ignores
# further INT, TERM and HUP and runs each kubectl in a session of its own, and it prints
# `dispatch-browser-rows-job: exit <status>` last. Since its clean-up is a trap, a role that runs
# it from its own bash tool runs it detached, the way docs/kubernetes.md, "Running a workload in
# the cluster from a role", sets out:
#
#   log=$(mktemp "${TMPDIR:-/tmp}/dispatch-browser-rows.XXXXXX")
#   flock "$log" setsid -f bash scripts/e2e/dispatch-browser-rows-job.sh \
#     --commit <sha> --rows <file> --image <digest> --bucket <bucket> --object-prefix <prefix> \
#     --kubeconfig <path> --namespace <namespace> --node-selector <key=value> \
#     --label <key=value> … --annotation <key=value> … > "$log" 2>&1 < /dev/null
#   flock "$log" cat "$log"     # waits for the run to end, then prints everything it printed
set -euo pipefail

job_ttl=86400            # after it finishes; docs/kubernetes.md allows 86400
pod_wait=1800            # for the Job to start: a queue can hold it, and a compute class makes a machine first
poll=${DISPATCH_BROWSER_ROWS_POLL_SECONDS:-30} # how often the wait reads the Job and its results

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

usage() {
  cat << 'USAGE'
usage: scripts/e2e/dispatch-browser-rows-job.sh --commit <40 hex> --rows <file>
                                                --image <ref>@sha256:<64 hex>
                                                --bucket <name> --object-prefix <prefix>
                                                [--merge-with <40 hex>] [--control-commit <40 hex>]
                                                [--repo <owner>/<name>]
                                                [--kubeconfig <path>] [--namespace <namespace>]
                                                [--node-selector <key=value>[,<key=value>…]]
                                                [--label <key=value>]… [--annotation <key=value>]…
                                                [--cpu <quantity>] [--memory <quantity>]
                                                [--disk <quantity>] [--deadline <seconds>]
                                                [--prefix <name->] [--out <directory>]
                                                [--dry-run]

  --commit          the commit to build and test.
  --merge-with      a commit merged into --commit before the build, such as the base branch's tip.
  --control-commit  a commit whose web client the rows with "client": "control" are served.
  --repo            the public GitHub repository of the commits (default cybermonklabs/legion).
  --rows            a JSON array of rows {label, spec, project, grep, client, expect, fail_at},
                    such as packages/dispatch/e2e/textarea-list.rows.json. A row that expects fail
                    names a grep, and a fail_at: a Python regular expression for the place each of
                    its failed tests must fail first.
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
  --dry-run         render the manifest, validate it with kubectl, create nothing, and exit.

The values of --image, --bucket, --object-prefix, --kubeconfig, --namespace, --node-selector and
of the labels and annotations are the deployment's own; this public repository carries none of
them. DISPATCH_BROWSER_ROWS_POLL_SECONDS, in the environment, sets how often the wait reads the
Job and its results (default 30).

exit statuses: 0 every row held; 1 the Job ran and a row did not hold; 2 the harness could not run
or the Job's results, logs or inputs did not check out, and nothing is proved; 3 the Job reached no
verdict inside its deadline. Every exit that read no complete results deletes the Job.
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
[[ $poll =~ ^[1-9][0-9]*$ ]] || refuse "DISPATCH_BROWSER_ROWS_POLL_SECONDS=$poll is no whole number of seconds"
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
[ -n "$rows_file" ] || refuse "no --rows: name the file of the rows to run"
[ -r "$rows_file" ] || refuse "the rows file $rows_file is not readable"
rows=$(cat "$rows_file")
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

# This run's own label value, on the Job's metadata alone: what the clean-up finds the Job by when
# it never read the name the create answered.
run_label=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')

# The manifest, as JSON. Python renders it from the inputs, so no value is pasted into a document
# whose quoting a value could change, and it refuses a row list, a label, an annotation or a
# node selector that is not what Kubernetes and the program accept.
labels_text=$(printf '%s\n' "${labels[@]}")
annotations_text=$(printf '%s\n' "${annotations[@]}")
DBR_IN_ROWS=$rows DBR_IN_LABELS=$labels_text DBR_IN_ANNOTATIONS=$annotations_text \
  DBR_IN_NODE_SELECTOR=$node_selector DBR_IN_REPO=$repo DBR_IN_COMMIT=$commit DBR_IN_MERGE_WITH=$merge_with \
  DBR_IN_CONTROL_COMMIT=$control_commit DBR_IN_BUCKET=$bucket DBR_IN_OBJECT_PREFIX=$object_prefix \
  DBR_IN_IMAGE=$image DBR_IN_CPU=$cpu DBR_IN_MEMORY=$memory DBR_IN_DISK=$disk DBR_IN_DEADLINE=$deadline \
  DBR_IN_JOB_TTL=$job_ttl DBR_IN_PREFIX=$prefix DBR_IN_NAMESPACE=$namespace DBR_IN_RUN_LABEL=dispatch-browser-rows-run=$run_label \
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
run_key, run_value = get('RUN_LABEL').split('=', 1)
if run_key in labels:
    fail('the label %s is this harness\'s own: the clean-up finds the Job by it' % run_key)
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
    if not isinstance(row, dict) or set(row) - {'label', 'spec', 'project', 'grep', 'client', 'expect', 'fail_at'}:
        fail('a row is no object of label, spec, project, grep, client, expect and fail_at: %s' % json.dumps(row))
    row.setdefault('project', 'chromium')
    row.setdefault('grep', None)
    row.setdefault('client', 'head')
    row.setdefault('expect', 'pass')
    row.setdefault('fail_at', None)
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
    if row['expect'] == 'fail' and row['grep'] is None:
        fail('the row %s expects fail and names no grep: a negative control holds only on the failure of the tests its grep names' % row['label'])
    if row['expect'] == 'fail':
        if not isinstance(row['fail_at'], str) or not row['fail_at']:
            fail('the row %s expects fail and names no fail_at: a negative control holds only on the assertion its fail_at names' % row['label'])
        try:
            re.compile(row['fail_at'])
        except re.error as error:
            fail('the fail_at of the row %s is no Python regular expression: %s' % (row['label'], error))
    elif row['fail_at'] is not None:
        fail('the row %s expects pass and names a fail_at, which only a row that expects fail has' % row['label'])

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
    'metadata': {'generateName': get('PREFIX'), 'namespace': get('NAMESPACE'), 'labels': {**labels, run_key: run_value},
                 'annotations': annotations},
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

# Checked here and not above: a dry run creates no Job, so it has no clean-up and needs no setsid.
command -v setsid > /dev/null 2>&1 || refuse "no setsid on PATH: the clean-up runs each kubectl under setsid -w, in a session of its own"

# gcs_get <object> <file>: one object of the bucket, read with this pod's own token, or with no
# credential from an emulator at STORAGE_EMULATOR_HOST, as Google's own clients read one. Exit 0
# when it was read, 4 when it does not exist yet, 1 on any other failure.
gcs_get() {
  python3 - "$bucket" "$1" "$2" << 'PYTHON'
import json, os, sys, urllib.error, urllib.parse, urllib.request

bucket, name, target = sys.argv[1], sys.argv[2], sys.argv[3]
emulator = os.environ.get('STORAGE_EMULATOR_HOST')
headers = {}
if emulator:
    storage = emulator if '://' in emulator else 'http://' + emulator
else:
    metadata = 'http://' + os.environ.get('GCE_METADATA_HOST', 'metadata.google.internal')
    request = urllib.request.Request(metadata + '/computeMetadata/v1/instance/service-accounts/default/token',
                                     headers={'Metadata-Flavor': 'Google'})
    with urllib.request.urlopen(request, timeout=20) as response:
        headers['Authorization'] = 'Bearer ' + json.load(response)['access_token']
    storage = 'https://storage.googleapis.com'
url = storage.rstrip('/') + '/storage/v1/b/' + bucket + '/o/' + urllib.parse.quote(name, safe='') + '?alt=media'
try:
    with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=300) as response:
        data = response.read()
except urllib.error.HTTPError as error:
    sys.exit(4 if error.code == 404 else 1)
with open(target, 'wb') as out:
    out.write(data)
PYTHON
}

workload=""     # the create's answer sets it; the trap reads it
results_read=0  # set once a complete results.json is read: the Job is then left to its TTL

# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP                        # this shell ignores any further stop
  set +e
  # Each kubectl runs under `setsid -w`, in a session of its own, out of this group: kubectl dies
  # of a SIGTERM it inherited ignored, and its waits catch SIGINT and SIGHUP too.
  if [ "$results_read" = 1 ]; then
    :                                         # the Job ended and was read; its TTL removes it
  elif [ -n "$workload" ]; then
    echo "== cleanup: no complete results were read; deleting Job $namespace/$workload"
    setsid -w kubectl -n "$namespace" delete job "$workload" --cascade=foreground --ignore-not-found ||
      echo "cleanup: the Job's delete failed"
    setsid -w kubectl -n "$namespace" get job "$workload" --ignore-not-found
  else
    echo "== cleanup: no Job name was read; deleting by label dispatch-browser-rows-run=$run_label"
    setsid -w kubectl -n "$namespace" delete job -l "dispatch-browser-rows-run=$run_label" --cascade=foreground --ignore-not-found ||
      echo "cleanup: the Job's delete failed"
    # An empty listing is no proof that none is left: a create the API server stored after this
    # listing leaves a Job this never saw. List it again once this script has ended, and delete it
    # with `kubectl -n <namespace> delete job -l dispatch-browser-rows-run=<the printed value>
    # --cascade=foreground`.
    setsid -w kubectl -n "$namespace" get jobs -l "dispatch-browser-rows-run=$run_label"
  fi
  echo "dispatch-browser-rows-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

echo "== creating the Job (dispatch-browser-rows-run=$run_label)"
created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name}' -f "$manifest") || refuse "kubectl did not create the Job"
workload=$created
echo "== created Job $namespace/$workload"
echo "   results: gs://$bucket/${object_prefix%/}/$workload/results.json and logs.tar.gz"

results=$out/results.json

# complete_results: read results.json into $results. Exit 0 when it says `complete`.
complete_results() {
  local code
  if gcs_get "${object_prefix%/}/$workload/results.json" "$results.part"; then
    mv -f "$results.part" "$results"
    python3 -c 'import json, sys; sys.exit(0 if json.load(open(sys.argv[1])).get("complete") else 1)' "$results"
  else
    code=$?
    rm -f "$results.part"
    [ "$code" = 4 ] || echo "   the results could not be read this time (exit $code)"
    return 1
  fi
}

wait_until=$((SECONDS + deadline + pod_wait))
conditions=""
while :; do
  if complete_results; then break; fi
  # Each true condition as <type>:<reason>, since the type alone does not tell a Job that reached
  # its deadline from one that failed short of it: a Job past its activeDeadlineSeconds becomes
  # `type: Failed` with `reason: DeadlineExceeded` (JobReasonDeadlineExceeded in k8s.io/api/batch/v1;
  # https://kubernetes.io/docs/concepts/workloads/controllers/job/#job-termination-and-cleanup).
  conditions=$(kubectl -n "$namespace" get job "$workload" -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type}:{.reason} {end}' 2> /dev/null || true)
  case " $conditions " in
    *" Failed:"*)
      # The Job failed with no complete results: read them once more, since the last write and
      # the condition can cross.
      sleep "$poll"
      if complete_results; then break; fi
      case " $conditions " in
        *" Failed:DeadlineExceeded "*)
          echo "the Job reached its deadline and left no complete results: $conditions"
          exit 3
          ;;
      esac
      echo "the Job failed and left no complete results: $conditions"
      exit 2
      ;;
  esac
  if [ "$SECONDS" -ge "$wait_until" ]; then
    echo "the Job reached no verdict inside $((deadline + pod_wait)) s"
    exit 3
  fi
  sleep "$poll"
done
results_read=1

logs_archive=$out/logs.tar.gz
if ! gcs_get "${object_prefix%/}/$workload/logs.tar.gz" "$logs_archive"; then
  logs_archive=""
fi

echo "======== the verdict ($results)"
# One read of results.json prints the verdict and checks it. A verdict counts only when the Job ran
# to its end and published its logs, and ran this run's inputs: results.json names no failure and
# exit 0, logs.tar.gz is the archive whose digest it names, and its commit, merge_with,
# control_commit and rows are this harness's own, the rows as the manifest carries them with their
# defaults filled in. Anything else proved nothing, and so does results.json this read cannot
# parse: it exits 2 then, never the 1 of a row that did not hold. The tested commit's code can
# write results.json, so each value printed from it goes through the program's escape, with a line
# feed printed as a space.
verdict_exit=0
python3 -B - "$results" "$manifest" "$commit" "$merge_with" "$control_commit" "$logs_archive" "$program" << 'PYTHON' || verdict_exit=$?
import hashlib, importlib.util, json, sys

results_file, manifest, commit, merge_with, control_commit, logs_archive, program_file = sys.argv[1:8]
try:
    spec = importlib.util.spec_from_file_location('dispatch_browser_rows_job', program_file)
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
except Exception as error:
    print('not proved: the program %s could not be loaded: %s' % (program_file, error))
    sys.exit(2)
shown = lambda value: program.escape.sub('', str(value)).replace('\n', ' ')
try:
    results = json.load(open(results_file))
    print('tested:  %s (tree %s), %s merged with %s' % tuple(map(shown, (results.get('tested_commit'), results.get('tested_tree'), results.get('commit'), results.get('merge_with') or 'nothing'))))
    print('clients: %s' % json.dumps(results.get('entries')))
    for label, row in results.get('rows', {}).items():
        print('%-28s exit=%-3s expect=%-4s held=%-5s %s' % (shown(label), shown(row['exit']), shown(row['expect']), shown(row['held']).lower(), shown(' '.join(count + ' ' + kind for count, kind in row['totals']))))
        for title in row.get('failed_tests', []):
            print('    failed: ' + shown(title))
    if results.get('failure'):
        print('failure: ' + shown(results['failure']))
    print('verdict: %s' % shown(results.get('verdict', 'none')))

    container = json.load(open(manifest))['spec']['template']['spec']['containers'][0]
    rows = json.loads(next(item['value'] for item in container['env'] if item['name'] == 'DBR_ROWS'))
    problems = []
    if results.get('failure') or results.get('exit') != 0:
        problems.append('the Job reached no verdict: exit %s, failure: %s' % (results.get('exit'), results.get('failure') or 'none'))
    if not logs_archive:
        problems.append('the logs archive could not be read')
    elif hashlib.sha256(open(logs_archive, 'rb').read()).hexdigest() != (results.get('artifact') or {}).get('sha256'):
        problems.append("the logs archive does not match results.json's artifact.sha256")
    if results.get('commit') != commit or (results.get('merge_with') or '') != merge_with:
        problems.append("results.json is of %s merged with %s, not of this run's %s merged with %s"
                        % (results.get('commit'), results.get('merge_with') or 'nothing', commit, merge_with or 'nothing'))
    if (results.get('control_commit') or '') != control_commit:
        problems.append("results.json names the control commit %s, not this run's %s"
                        % (results.get('control_commit') or 'none', control_commit or 'none'))
    found = results.get('rows') or {}
    if list(found) != [row['label'] for row in rows] or any(
            not isinstance(found[row['label']], dict) or any(found[row['label']].get(key) != value for key, value in row.items())
            for row in rows):
        problems.append("results.json's rows are not this run's rows")
    for problem in problems:
        print('not proved: ' + shown(problem))
    code = 2 if problems else {'pass': 0, 'fail': 1}.get(results.get('verdict'), 2)
except Exception as error:
    print('not proved: the results could not be read: %s' % shown(error))
    code = 2
sys.exit(code)
PYTHON
exit "$verdict_exit"
