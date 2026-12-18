#!/usr/bin/env bash
# One Playwright spec file of packages/dispatch, run alone with --workers=1 in one Playwright
# project (chromium unless --project names another), or the rows of it whose titles --grep matches,
# against a Dispatch that the repository's e2e harness (packages/dispatch/e2e/playwright.config.ts
# and its global setup) builds from one commit, as one Kubernetes Job under gVisor on the browser CI
# image.
# A check that runs a spec this way before a merge runs it again after the merge with this script
# at the merged commit, so both results come from the same bytes of it.
#
# The Job checks out one commit of this repository from GitHub, in one of three ways:
#
#   --commit <c>                the commit as it is;
#   --commit <c> --merge-main   the commit with the tip of main merged into it in the Job's own
#                               clone (git merge --no-edit), which pushes nothing;
#   --commit <c> --base <b>     the commit b, with every file under packages/dispatch/e2e/ that c
#                               adds or changes against b copied from c over it, so the spec runs
#                               against b's code: a negative control. A c that deletes or renames
#                               a file there is refused, since the copy would leave it in place.
#
# With --client <k>, a negative control of the client alone, the Job also checks out the commit k
# into a tree of its own, builds its web client there (`bun install --frozen-lockfile
# --ignore-scripts`, `build:contracts` and `build:web`) and hands that dist to the harness as
# DISPATCH_E2E_SERVER_WEB_DIST, which e2e/run-server.sh serves in place of the tree's own: the
# tree's server and specs run against k's client. It goes with --commit alone or with --merge-main,
# never with --base, and with no stub project (stub, stub-…), whose file server
# (e2e/stub/static-server.ts) serves the tree's own dist and reads no such variable.
#
# It downloads Go and Bun at the versions that tree pins and checks each against the SHA-256 the
# tree pins beside it (below), then runs `bun install --frozen-lockfile --ignore-scripts`, the Go
# build of the server, `build:contracts` and `build:web`, and then, from packages/dispatch, with
# the image's PostgreSQL 18:
#
#   DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bunx playwright test \
#     --config e2e/playwright.config.ts --project=<the project> --workers=1 \
#     --reporter=list,json,html,./e2e/failure-reporter.ts [--grep <regex>] e2e/<the spec>
#
# The pod's environment sets no CI, so the configuration gives each row no retry. The Job prints
# each row with its errors and attachments, read from the JSON report, and writes its report
# directory as one tarball, <prefix>/<run>/report.tgz under --out, with the pod's own credential:
# the JSON report, the HTML report, the list reporter's output, the test results, each row's errors
# and attachments (rows.txt), the Job's whole log (job.log) and run.txt, which names the tree it
# ran at, the command and Playwright's exit status. This script reads that object back with its
# own credential and prints it: the worker deletes the Job's pods seconds after the Job ends, and
# the cluster that takes the Job may let this pod read neither its pods nor their logs. A Job holds
# no checkout, so the shell its container runs is written into the manifest here.
#
# The toolchain is the checked-out tree's own, so a run after the merge builds with what the merged
# commit pins and no value of the caller's can drift from it. Go is `ARG GO_VERSION` of
# packages/daemon/docker/worker.Dockerfile, its go.dev tarball held to `ARG GO_SHA256` beside it;
# Bun is .bun-version, its release binary held to the digest of the bun-linux-x64 row of
# .github/ci-tools.yaml, whose version must be .bun-version's, both read through the tree's
# .github/scripts/ci-tools.sh, as .github/actions/setup-bun reads them. Each file pins a version
# and its digest together.
#
# Inputs. Every value private to a deployment is an input and never a literal here: this
# repository is public, and its deployment's namespace, compute class, storage class, bucket and
# the labels and annotations its admission requires are in that deployment's own declaration.
#
#   --image <ref>@sha256:<64 hex>   required: the browser CI image, by digest, never by tag
#                                   (docs/kubernetes.md, "Pin by digest, never by tag"): the one
#                                   .github/workflows/dispatch-browser.yaml's `alone` job runs, built
#                                   from .github/docker/browser.Dockerfile, with Playwright's
#                                   browsers, PostgreSQL 18, node, git, curl, unzip, jq and python3
#                                   with PyYAML.
#   --spec <path>                   required: the spec file, packages/dispatch/e2e/<file>.e2e.ts,
#                                   from the repository's root; the tree the Job builds must hold it.
#   --project <name>                the Playwright project of e2e/playwright.config.ts the spec runs
#                                   in (default chromium), such as stub for a *.stub.e2e.ts.
#   --grep <regex>                  Playwright's --grep: only the rows of the spec whose titles this
#                                   JavaScript regular expression matches run.
#   --commit <commit>               required: the full commit the Job checks out, or with --base
#                                   the commit whose e2e files it copies.
#   --merge-main                    merge the tip of main into --commit in the Job's clone.
#   --base <commit>                 check out this full commit and copy --commit's e2e files over it.
#   --client <commit>               build this full commit's web client in the Job and serve it in
#                                   place of the tree's: a negative control of the client alone
#                                   (above); not with --base, --commit's own commit or a stub
#                                   project.
#   --expect-fail <regex>           read the run as a negative control (Exit statuses, below): the
#                                   regular expression, as jq's test reads it, that the first line
#                                   of each failed row's first error must match.
#   --namespace <namespace>         required: the namespace the Job is created in.
#   --kubeconfig <path>             the kubeconfig of the cluster the Job is created on, set as
#                                   KUBECONFIG for every kubectl; the default is kubectl's own.
#   --node-selector <key=value>[,…] required: the compute class the Job's pod selects, a class that
#                                   admits `runtimeClassName: gvisor`, which this Job always sets.
#   --storage-class <name>          required: the storage class of the Job's disk, an ephemeral
#                                   volume claim at /scratch, where the tree, the caches and the
#                                   report go.
#   --label <key=value>             repeatable: a label on the Job's metadata and on its pod
#                                   template's, as the namespace's admission requires.
#   --annotation <key=value>        repeatable: an annotation on both, the same way.
#   --out gs://<bucket>/<prefix>    required: where the Job writes <prefix>/<run>/report.tgz, <run>
#                                   being this run's own id.
#   --prefix <generateName prefix>  the Job's metadata.generateName, ending in a hyphen (default
#                                   dispatch-spec-).
#   --dry-run                       render the manifest, validate it with kubectl (a server dry run
#                                   where this pod may create a Job in the namespace, which prints
#                                   the Job's spec.managedBy, else kubectl's own schema, and no
#                                   validation where kubectl reaches no cluster), print it, create
#                                   nothing, and exit.
#
# Needs: a pod whose Kubernetes credential may create and delete a Job on the cluster that takes it
# (`kubectl -n <namespace> auth can-i create jobs` and `auth can-i delete jobs` answer yes, with
# --kubeconfig where that cluster is not the pod's own), kubectl, curl, jq, tar and gzip, and a
# Cloud Storage prefix that pod and the Job's pod may both write and read with their own
# credentials. It starts one Job and nothing of its own; a spec of ten rows takes about seven
# minutes from the Job's start to its end, five of them before Playwright starts, and --client's
# build of its client about two minutes more.
#
# Fixed here: gVisor; uid and gid 1001, the browser image's pwuser, since initdb refuses root and a
# uid with no passwd entry, with fsGroup 1001 so that user may write the disk, runAsNonRoot, no
# privilege escalation, every capability dropped and the RuntimeDefault seccomp profile;
# activeDeadlineSeconds 5400 on the Job and its pod; ttlSecondsAfterFinished; backoffLimit 2 with
# podReplacementPolicy Failed, so a pod lost with its machine is followed by a whole new attempt;
# no service account token; 4 CPU requested and 12 allowed, 12Gi of memory, a 19Gi disk and a 1Gi
# /dev/shm in memory.
#
# Exit statuses:
#
#   0      Playwright exited 0 and every row of its report passed.
#   1      a row did not pass: Playwright exited 1 with a row in its report, or it exited 0 with a
#          row that did not pass (a skipped one).
#   2      the harness could not run: a usage error, a missing input, no Kubernetes credential or
#          one that may not delete the Job, a namespace that refuses the Job, a report that could
#          not be read, a report larger than its cap, as stored, served or expanded, a file of the
#          report larger than its bound, a Job that stopped before Playwright ran, whose report
#          then holds its log, or a report that holds no row, whatever Playwright exited with.
#          Nothing is proved.
#   3      the Job reached no report inside its deadline. Nothing is proved.
#   other  Playwright's own exit status, passed on.
#
# With --expect-fail the run is a negative control. Its verdict, read from the JSON report, takes
# the place of 0, 1 and Playwright's own status, and 2 and 3 keep their meanings:
#
#   0      the control held: Playwright exited 1, the report holds at least one failed row, the
#          last result of each failed row ended failed and its first error is an assertion whose
#          message's first line the regex matches, an assertion of a locator or a page having
#          waited out its timeout (a `Timeout:` line) and ended on no error (no `Error: ` line
#          after the matcher's line), and no row was interrupted, skipped, flaky or not run.
#   1      the control did not hold; the script prints why, for each row and for the run.
#
# The line `PLAYWRIGHT EXIT STATUS: <n>` tells Playwright's own status apart from this script's.
#
# This script is synchronous and runs for as long as the Job does, and its clean-up is a trap, so
# a role that runs it from its own bash tool runs it detached (docs/kubernetes.md, "Running a
# workload in the cluster from a role"). Run it with `--dry-run` first:
#
#   log=$(mktemp "${TMPDIR:-/tmp}/dispatch-spec-job.XXXXXX")
#   flock "$log" setsid -f bash scripts/e2e/dispatch-spec-job.sh \
#     --image <ref>@sha256:<digest> --commit <head> --merge-main \
#     --spec packages/dispatch/e2e/<file>.e2e.ts \
#     --namespace <namespace> --kubeconfig <path> --node-selector <key=value> \
#     --storage-class <class> --label <key=value> … --annotation <key=value> … \
#     --out gs://<bucket>/<prefix> > "$log" 2>&1 < /dev/null
#   flock "$log" cat "$log"     # waits for the run to end, then prints everything it printed
set -euo pipefail

repo_url=https://github.com/cybermonklabs/legion
deadline=5400            # activeDeadlineSeconds of the Job and its pod
job_ttl=3600             # after it finishes
wait_grace=900           # past the deadline from the Job's start, for its end to be recorded
poll=15                  # how often the wait reads the Job
cpu_request=4            # the least a workload's largest container may request
cpu_limit=12             # what the cold Go, Bun and Vite builds may burst to
memory=12Gi
ephemeral_storage=2Gi    # the container's log and writable layer: everything else is on the disk
disk=19Gi                # the tree, the caches and the report; a run uses about 5.2G of it
shm=1Gi                  # Chromium's shared memory, more than the runtime's 64Mi /dev/shm
# The most of the report this script reads back, as stored, served and expanded: about fifty times
# the largest report measured (a failing run's, 5.0 MB expanded with its test results). The
# tarball is held to it, and each of the four files the script reads out of it to a quarter of it
# (report_file_max_bytes). Each is read through head one byte past its bound, to tell one that is
# too long, and a tarball longer than the cap is refused before any file is read. The tarball and
# the files lie side by side in $work, so the report takes at most twice the cap, and one byte, of
# $TMPDIR, which may be a volume that other roles share or a /tmp that is memory in a gVisor pod.
report_max_bytes=$((256 * 1024 * 1024))
report_file_max_bytes=$((report_max_bytes / 4))

image=""
spec=""
project=chromium
grep_regex=""
commit=""
merge_main=0
base=""
client=""
expect_fail=""
namespace=""
kubeconfig=""
node_selector=""
storage_class=""
labels=()
annotations=()
out=""
prefix=dispatch-spec-
dry_run=0

usage() {
  cat << 'USAGE'
usage: scripts/e2e/dispatch-spec-job.sh --image <ref>@sha256:<64 hex>
                                        --spec packages/dispatch/e2e/<file>.e2e.ts
                                        --commit <commit> [--merge-main | --base <commit>]
                                        [--project <name>] [--grep <regex>]
                                        [--client <commit>] [--expect-fail <regex>]
                                        --namespace <namespace> [--kubeconfig <path>]
                                        --node-selector <key=value>[,<key=value>…]
                                        --storage-class <name>
                                        [--label <key=value>]… [--annotation <key=value>]…
                                        --out gs://<bucket>/<prefix>
                                        [--prefix <name->] [--dry-run]

  --image          the browser CI image, by digest.
  --spec           the spec file, from the repository's root.
  --project        the Playwright project the spec runs in (default chromium).
  --grep           Playwright's --grep: run only the rows whose titles this regular expression
                   matches.
  --commit         the full commit the Job checks out, or with --base the one whose e2e files it
                   copies.
  --merge-main     merge the tip of main into --commit in the Job's clone.
  --base           check out this full commit and copy --commit's files under
                   packages/dispatch/e2e/ over it: a negative control.
  --client         build this full commit's web client in the Job and serve it in place of the
                   tree's: a negative control of the client alone; not with --base, with
                   --commit's own commit or with a stub project, whose file server serves the
                   tree's dist.
  --expect-fail    read the run as a negative control, whose failed rows' first errors are
                   assertions whose first lines this regular expression (jq's) matches.
  --namespace      the namespace the Job is created in.
  --kubeconfig     the kubeconfig of the cluster the Job is created on.
  --node-selector  the compute class the pod selects; it must admit runtimeClassName: gvisor.
  --storage-class  the storage class of the disk volume at /scratch.
  --label          a label on the Job and on its pod template; repeatable.
  --annotation     an annotation on the Job and on its pod template; repeatable.
  --out            the Cloud Storage prefix the report is written under.
  --prefix         the Job's metadata.generateName, ending in a hyphen.
  --dry-run        render and validate the manifest, print it, create nothing, and exit.

The values of --namespace, --node-selector, --storage-class, --out and of the labels and
annotations are the deployment's own; this public repository carries none of them.

exit statuses: 0 Playwright exited 0 and every row passed; otherwise Playwright's own status, or 1
where it exited 0 with a row that did not pass; 2 the harness could not run, or the report holds
no row, and nothing is proved; 3 the Job reached no report inside its deadline. With
--expect-fail: 0 the negative control held, 1 it did not, and 2 and 3 as above.
USAGE
}

refuse() {
  echo "dispatch-spec-job: $*" >&2
  echo >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    --merge-main) merge_main=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --*=*) option=${1%%=*}; value=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || refuse "$1 takes a value"; option=$1; value=$2; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
  case "$option" in
    --image) image=$value ;;
    --spec) spec=$value ;;
    --project) project=$value ;;
    --grep) [ -n "$value" ] || refuse "--grep takes a regular expression, and an empty one matches every row"; grep_regex=$value ;;
    --commit) commit=$value ;;
    --base) base=$value ;;
    --client) client=$value ;;
    --expect-fail) [ -n "$value" ] || refuse "--expect-fail takes a regular expression, and an empty one matches every error"; expect_fail=$value ;;
    --namespace) namespace=$value ;;
    --kubeconfig) kubeconfig=$value ;;
    --node-selector) node_selector=$value ;;
    --storage-class) storage_class=$value ;;
    --label) labels+=("$value") ;;
    --annotation) annotations+=("$value") ;;
    --out) out=$value ;;
    --prefix) prefix=$value ;;
    *) refuse "unknown option $option" ;;
  esac
done

# yaml_quote <text>: the text as one YAML double-quoted scalar. A control character could change
# what the manifest says, so it is refused rather than escaped.
yaml_quote() {
  local text=$1
  [[ ! $text =~ [[:cntrl:]] ]] || return 1
  text=${text//\\/\\\\}
  text=${text//\"/\\\"}
  printf '"%s"' "$text"
}

# A digest and nothing else. A tag is mutable, and a run on an image nobody can name again proves
# nothing (docs/kubernetes.md, "Pin by digest").
digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
commit_shape='^[0-9a-f]{40}$'
[ -n "$image" ] || refuse "no --image: name the browser CI image, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
[ -n "$spec" ] || refuse "no --spec: name the spec file, packages/dispatch/e2e/<file>.e2e.ts"
[[ $spec =~ ^packages/dispatch/e2e/([A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.e2e\.ts$ ]] ||
  refuse "--spec [$spec] is no packages/dispatch/e2e/<file>.e2e.ts of letters, digits, ., _, - and /"
case "/$spec/" in
  */../* | */./*) refuse "--spec [$spec] holds a . or .. segment" ;;
esac
[[ $project =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] ||
  refuse "--project [$project] is no Playwright project name of letters, digits, ., _ and -"
[[ ! $grep_regex =~ [[:cntrl:]] ]] || refuse "--grep holds a control character, which the manifest does not carry"
[[ $commit =~ $commit_shape ]] || refuse "--commit [$commit] is no full commit id of 40 lower-case hex digits"
mode=commit
if [ -n "$base" ]; then
  [[ $base =~ $commit_shape ]] || refuse "--base [$base] is no full commit id of 40 lower-case hex digits"
  [ "$base" != "$commit" ] || refuse "--base is --commit: the negative control needs a commit whose e2e files differ"
  [ "$merge_main" -eq 0 ] || refuse "--merge-main and --base name two different trees: pass one of them"
  mode=base
elif [ "$merge_main" -eq 1 ]; then
  mode=merge-main
fi
if [ -n "$client" ]; then
  [[ $client =~ $commit_shape ]] || refuse "--client [$client] is no full commit id of 40 lower-case hex digits"
  [ -z "$base" ] || refuse "--client and --base are two negative controls: pass one of them"
  [ "$client" != "$commit" ] || refuse "--client is --commit: the negative control needs another commit's client"
  case "$project" in
    stub | stub-*) refuse "--client with the project $project, whose file server serves the tree's own client, never --client's" ;;
  esac
fi
if [ -n "$expect_fail" ]; then
  command -v jq > /dev/null 2>&1 || refuse "no jq on PATH: it reads --expect-fail's regular expression and the report"
  jq -n --arg re "$expect_fail" '"" | test($re)' > /dev/null 2>&1 ||
    refuse "--expect-fail [$expect_fail] is no regular expression that jq's test reads"
fi
[[ $prefix =~ ^[a-z0-9][-a-z0-9]*-$ ]] ||
  refuse "the prefix $prefix is no lower-case name ending in a hyphen; the API server appends five characters to it"
[ -n "$namespace" ] || refuse "no --namespace: name the namespace the Job is created in"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "the namespace $namespace is no Kubernetes name"
if [ -n "$kubeconfig" ]; then
  [ -r "$kubeconfig" ] || refuse "the kubeconfig $kubeconfig cannot be read"
  export KUBECONFIG=$kubeconfig
fi
[ -n "$storage_class" ] || refuse "no --storage-class: the tree goes on a disk volume of the deployment's storage class"
[[ $storage_class =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || refuse "the storage class $storage_class is no Kubernetes name"
[[ $out =~ ^gs://([a-z0-9][-a-z0-9_.]*[a-z0-9])/([A-Za-z0-9._/-]+)$ ]] ||
  refuse "--out [$out] is no gs://<bucket>/<prefix>, the prefix of letters, digits, ., _, - and /"
out_bucket=${out#gs://}
out_bucket=${out_bucket%%/*}
out_prefix=${out#gs://"$out_bucket"/}
out_prefix=${out_prefix%/}
case "/$out_prefix/" in
  *//* | */../* | */./*) refuse "--out's prefix $out_prefix holds an empty, . or .. segment" ;;
esac

# The compute class, as the YAML lines a nodeSelector takes. Each pair is checked rather than
# pasted, so a mistyped input is a refusal here and not a Job the scheduler never places. A key
# given twice is refused, as a label's is: which of the two the manifest kept would be a guess.
qualified='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$'
label_value='^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$'
[ -n "$node_selector" ] || refuse "no --node-selector: the namespace's admission requires the deployment's compute class"
selector_yaml=""
declare -A seen=()
IFS=, read -r -a selector_pairs <<< "$node_selector"
for pair in "${selector_pairs[@]}"; do
  [[ $pair == *=* ]] || refuse "the node selector entry $pair is no key=value pair"
  [[ ${pair%%=*} =~ $qualified ]] || refuse "the node selector key ${pair%%=*} is no label key"
  [[ ${pair#*=} =~ $label_value ]] || refuse "the node selector value ${pair#*=} is no label value"
  [ -z "${seen["selector:${pair%%=*}"]:-}" ] || refuse "the node selector key ${pair%%=*} is given twice"
  seen["selector:${pair%%=*}"]=1
  selector_yaml+="        ${pair%%=*}: $(yaml_quote "${pair#*=}")"$'\n'
done
[ -n "$selector_yaml" ] || refuse "the node selector named no pair"

# The labels and annotations, each on the Job and on its pod template. A key given twice is
# refused: which of the two the manifest kept would be a guess.
map_yaml() { # map_yaml <indent> <field> [<key=value>…]: one map field's YAML, `{}` when it is empty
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
for pair in "${labels[@]}"; do
  [[ $pair == *=* ]] || refuse "the label $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || refuse "the label key $key is no label key"
  [ "$key" != dispatch-spec-run ] || refuse "the label dispatch-spec-run is this harness's own"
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

# ---------------------------------------------------------------------------------------------
# What the Job's container runs. Every value comes from its environment (DSJ_*), which the
# manifest sets. `steps` runs the Job's steps up to and with Playwright, stopping at the first
# that fails (its own errexit), and records the stage it reached; whatever happened, the container
# then uploads the report directory with the Job's whole log and exits 0, so a failed row or a
# failed step does not make the Job run again. Only a failed upload exits non-zero: then nothing
# came back, and the Job's next attempt starts from the beginning.
# ---------------------------------------------------------------------------------------------
read -r -d '' job_body << 'SH' || true
set -uo pipefail
S=/scratch
OUT=$S/out
mkdir -p "$OUT"
printf '%s\n' "run=$DSJ_RUN" "pod=${HOSTNAME:-}" "mode=$DSJ_MODE" "commit=$DSJ_COMMIT" \
  "base=$DSJ_BASE" "spec=$DSJ_SPEC" > "$OUT/run.txt"
[ -z "$DSJ_GREP" ] || printf 'grep=%s\n' "$DSJ_GREP" >> "$OUT/run.txt"
[ -z "$DSJ_CLIENT" ] || printf 'client=%s\n' "$DSJ_CLIENT" >> "$OUT/run.txt"

steps() {
  set -euo pipefail
  export HOME=$S/home TMPDIR=$S/tmp
  export GOPATH=$S/gopath GOCACHE=$S/gocache GOTOOLCHAIN=local
  export BUN_INSTALL_CACHE_DIR=$S/bun-cache
  mkdir -p "$HOME" "$TMPDIR" "$S/tools/bin"
  export PATH="$S/tools/bin:$S/tools/go/bin:$PATH"
  # phase <stage> <text>: a heading in the log, and the stage the run has reached.
  phase() { echo "$1" > "$OUT/stage"; printf '\n=== %s %s\n' "$(date -u +%FT%TZ)" "$2"; }
  disk() { df -h "$S" | sed 's/^/disk: /'; }

  phase start "run $DSJ_RUN, pod ${HOSTNAME:-}: mode $DSJ_MODE, commit $DSJ_COMMIT${DSJ_BASE:+, base $DSJ_BASE}, spec $DSJ_SPEC${DSJ_GREP:+, grep $DSJ_GREP}${DSJ_CLIENT:+, client $DSJ_CLIENT}"
  id
  nproc
  free -g || true
  disk

  # 1. The tree, from GitHub.
  phase checkout "checkout ($DSJ_MODE)"
  git init -q "$S/src"
  cd "$S/src"
  git remote add origin "$DSJ_REPO_URL"
  git config advice.detachedHead false
  case "$DSJ_MODE" in
    commit)
      git fetch -q --depth 1 origin "$DSJ_COMMIT"
      git checkout -q --detach "$DSJ_COMMIT"
      ;;
    merge-main)
      # main's whole history, without its blobs, so the merge finds its base.
      git fetch -q --filter=blob:none origin "$DSJ_COMMIT" +refs/heads/main:refs/remotes/origin/main
      git checkout -q --detach "$DSJ_COMMIT"
      echo "tip of main: $(git rev-parse origin/main)"
      echo "main=$(git rev-parse origin/main)" >> "$OUT/run.txt"
      git -c user.name=dispatch-spec-job -c user.email=dispatch-spec-job@invalid merge --no-edit origin/main
      for parent in $(git log -1 --format=%P HEAD); do
        echo "--- git log -1 $parent (a parent of the merge)"
        git log -1 --format=fuller "$parent"
      done
      ;;
    base)
      git fetch -q --depth 1 origin "$DSJ_BASE" "$DSJ_COMMIT"
      git checkout -q --detach "$DSJ_BASE"
      deleted=$(git diff --no-renames --name-only --diff-filter=D "$DSJ_BASE" "$DSJ_COMMIT" -- packages/dispatch/e2e/)
      if [ -n "$deleted" ]; then
        echo "$DSJ_COMMIT deletes files under packages/dispatch/e2e/ that the copy would leave in place: $deleted"
        return 1
      fi
      mapfile -t copied < <(git diff --no-renames --name-only --diff-filter=AMT "$DSJ_BASE" "$DSJ_COMMIT" -- packages/dispatch/e2e/)
      if [ "${#copied[@]}" -eq 0 ]; then
        echo "$DSJ_COMMIT adds and changes no file under packages/dispatch/e2e/ against $DSJ_BASE"
        return 1
      fi
      git checkout "$DSJ_COMMIT" -- "${copied[@]}"
      echo "copied from $DSJ_COMMIT: ${copied[*]}"
      echo "copied=${copied[*]}" >> "$OUT/run.txt"
      echo "--- git log -1 $DSJ_COMMIT (the commit the e2e files are copied from)"
      git log -1 --format=fuller "$DSJ_COMMIT"
      ;;
    *)
      echo "DSJ_MODE is $DSJ_MODE, which is none of commit, merge-main and base"
      return 1
      ;;
  esac
  ran_at=$(git rev-parse HEAD)
  echo "--- git log -1 HEAD (the tree the spec runs at)"
  git log -1 --format=fuller HEAD
  echo "--- git status --short"
  git status --short
  echo "ran_at=$ran_at" >> "$OUT/run.txt"
  if [ ! -f "$DSJ_SPEC" ]; then
    echo "the tree at $ran_at holds no $DSJ_SPEC"
    return 1
  fi
  sha256sum "$DSJ_SPEC" | tee -a "$OUT/run.txt"

  # 2. Go and Bun, at the versions the tree pins, each held to the digest it pins beside it.
  phase tools "Go and Bun, as the tree pins them"
  dockerfile=packages/daemon/docker/worker.Dockerfile
  go_version=$(awk -F= '$1 == "ARG GO_VERSION" { print $2; exit }' "$dockerfile")
  go_sha256=$(awk -F= '$1 == "ARG GO_SHA256" { print $2; exit }' "$dockerfile")
  if ! [[ $go_version =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ && $go_sha256 =~ ^[0-9a-f]{64}$ ]]; then
    echo "$dockerfile pins no ARG GO_VERSION and ARG GO_SHA256 this run reads: [$go_version] [$go_sha256]"
    return 1
  fi
  bun_version=$(tr -d '[:space:]' < .bun-version)
  # The tree's one reader of .github/ci-tools.yaml, as .github/actions/setup-bun reads it. It reads
  # the manifest with python3's yaml, which the image carries.
  . .github/scripts/ci-tools.sh
  bun_row_version=$(ci_tools_field bun-linux-x64 version)
  bun_sha256=$(ci_tools_digest bun-linux-x64)
  if [ "$bun_row_version" != "$bun_version" ]; then
    echo ".github/ci-tools.yaml's bun-linux-x64 row pins Bun [$bun_row_version], not .bun-version's $bun_version"
    return 1
  fi
  echo "go=$go_version sha256 $go_sha256 (the tarball)" | tee -a "$OUT/run.txt"
  echo "bun=$bun_version sha256 $bun_sha256 (the binary)" | tee -a "$OUT/run.txt"
  curl -fsSL --retry 3 -o "$S/tools/go.tgz" "https://go.dev/dl/go${go_version}.linux-amd64.tar.gz"
  echo "$go_sha256  $S/tools/go.tgz" | sha256sum -c -
  tar -C "$S/tools" -xzf "$S/tools/go.tgz"
  rm -f "$S/tools/go.tgz"
  go version
  curl -fsSL --retry 3 -o "$S/tools/bun.zip" "https://github.com/oven-sh/bun/releases/download/bun-v${bun_version}/bun-linux-x64.zip"
  unzip -q -o "$S/tools/bun.zip" -d "$S/tools"
  ci_tools_verify bun-linux-x64 "$S/tools/bun-linux-x64/bun" "$(ci_tools_source_name bun-linux-x64 primary)"
  mv "$S/tools/bun-linux-x64/bun" "$S/tools/bin/bun"
  ln -sf bun "$S/tools/bin/bunx"
  rm -rf "$S/tools/bun.zip" "$S/tools/bun-linux-x64"
  bun --version
  node --version
  ls /ms-playwright

  # 3. The builds the harness reads: the JavaScript workspace, the server, the contracts and the
  #    web app. run-server.sh builds ./dispatch-e2e again and the harness runs the connections
  #    command with `go run`; building both here first leaves their packages in the cache.
  phase install "bun install"
  bun install --frozen-lockfile --ignore-scripts
  phase server "go build (packages/envoy)"
  (cd packages/envoy && go build -o ./dispatch-e2e ./cmd/dispatch && go build -o /dev/null ./internal/dispatch/store/cmd/connections)
  cd packages/dispatch
  phase contracts "build:contracts"
  bun run build:contracts
  phase web "build:web"
  bun run build:web
  disk

  # With --client, that commit's web client too, built in a tree of its own from that tree's own
  # install, which the harness then serves in place of this tree's: e2e/run-server.sh reads
  # DISPATCH_E2E_SERVER_WEB_DIST before DISPATCH_E2E_WEB_DIST.
  client_dist=""
  if [ -n "$DSJ_CLIENT" ]; then
    phase client-checkout "checkout of the client, $DSJ_CLIENT"
    git init -q "$S/client"
    git -C "$S/client" remote add origin "$DSJ_REPO_URL"
    git -C "$S/client" fetch -q --depth 1 origin "$DSJ_CLIENT"
    git -C "$S/client" checkout -q --detach "$DSJ_CLIENT"
    echo "--- git log -1 $DSJ_CLIENT (the commit whose web client the harness serves)"
    git -C "$S/client" log -1 --format=fuller HEAD
    phase client-install "bun install (the client's tree)"
    (cd "$S/client" && bun install --frozen-lockfile --ignore-scripts)
    phase client-contracts "build:contracts (the client's tree)"
    (cd "$S/client/packages/dispatch" && bun run build:contracts)
    phase client-web "build:web (the client's tree)"
    (cd "$S/client/packages/dispatch" && bun run build:web)
    client_dist=$S/client/packages/dispatch/web/dist
    if [ ! -f "$client_dist/index.html" ]; then
      echo "the client's build:web wrote no $client_dist/index.html"
      return 1
    fi
    disk
  fi

  # 4. The spec, alone.
  phase playwright "playwright"
  export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
  export PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/report.json"
  export PLAYWRIGHT_HTML_OUTPUT_DIR="$OUT/playwright-report"
  export PLAYWRIGHT_HTML_OPEN=never
  [ -z "$client_dist" ] || export DISPATCH_E2E_SERVER_WEB_DIST=$client_dist
  # shellcheck disable=SC2054 # the commas separate the reporters of one --reporter option
  cmd=(bunx playwright test --config e2e/playwright.config.ts "--project=$DSJ_PROJECT" --workers=1
    --reporter=list,json,html,./e2e/failure-reporter.ts)
  [ -z "$DSJ_GREP" ] || cmd+=(--grep "$DSJ_GREP")
  cmd+=("${DSJ_SPEC#packages/dispatch/}")
  echo "cwd: $PWD"
  echo "command=DISPATCH_E2E_PG_BIN=$DISPATCH_E2E_PG_BIN ${client_dist:+DISPATCH_E2E_SERVER_WEB_DIST=$client_dist }${cmd[*]}" | tee -a "$OUT/run.txt"
  set +e
  "${cmd[@]}" 2>&1 | tee "$OUT/playwright-output.txt"
  status=${PIPESTATUS[0]}
  set -e
  echo "playwright_status=$status" >> "$OUT/run.txt"
  echo "PLAYWRIGHT EXIT STATUS: $status"
  mv e2e/test-results "$OUT/test-results" 2> /dev/null || true
  disk

  # 5. Each row, with its errors and every attachment, read from the JSON report.
  phase rows "rows"
  if [ ! -s "$OUT/report.json" ]; then
    echo "Playwright wrote no JSON report"
    return 0
  fi
  python3 - "$OUT/report.json" << 'PY' | tee "$OUT/rows.txt" || echo "the rows could not be read from report.json"
import base64, json, re, sys
report = json.load(open(sys.argv[1]))
ansi = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]")
def walk(suite):
    for child in suite.get("suites", []) or []:
        yield from walk(child)
    for spec in suite.get("specs", []) or []:
        for test in spec.get("tests", []):
            yield spec, test
print("STATS", json.dumps(report.get("stats", {})))
for top in report.get("suites", []):
    for spec, test in walk(top):
        for result in test.get("results", []):
            print(f"\n##### ROW [{test.get('projectName')}] {spec['title']}")
            print(f"##### status={result.get('status')} outcome={test.get('status')} retry={result.get('retry')} duration_ms={result.get('duration')}")
            for error in result.get("errors", []) or []:
                print("##### ERROR:\n" + ansi.sub("", error.get("message") or error.get("value") or json.dumps(error)))
            for att in result.get("attachments", []) or []:
                body = att.get("body")
                text = base64.b64decode(body).decode("utf-8", "replace") if body is not None else f"(file {att.get('path')})"
                print(f"----- attachment: {att.get('name')} ({att.get('contentType')})")
                print(text)
for error in report.get("errors", []) or []:
    print("REPORT ERROR:\n" + ansi.sub("", error.get("message") or json.dumps(error)))
PY
}

steps 2>&1 | tee "$OUT/job.log"
worked=${PIPESTATUS[0]}
if [ "$worked" -ne 0 ]; then
  stage=$(cat "$OUT/stage" 2> /dev/null || echo start)
  echo "stopped=$stage, exit $worked" >> "$OUT/run.txt"
  echo "THE RUN STOPPED IN STAGE $stage, EXIT $worked"
fi

# 6. The report directory, as one tarball, with the pod's own credential, which no process's
#    arguments carry.
token() {
  curl -sS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    jq -r .access_token
}
object="$DSJ_OUT_PREFIX/$DSJ_RUN/report.tgz"
if tar -C "$OUT" -czf "$S/report.tgz" . &&
  name=$(jq -rn --arg n "$object" '$n|@uri') &&
  stored=$(curl -sS -f --retry 3 -X POST --data-binary @"$S/report.tgz" -H 'Content-Type: application/gzip' \
    -H @/dev/fd/3 "https://storage.googleapis.com/upload/storage/v1/b/$DSJ_OUT_BUCKET/o?uploadType=media&name=$name" \
    3< <(printf 'Authorization: Bearer %s\n' "$(token)")); then
  echo "UPLOADED: gs://$DSJ_OUT_BUCKET/$object#$(jq -r .generation <<< "$stored")"
  exit 0
fi
echo "the upload of gs://$DSJ_OUT_BUCKET/$object failed"
exit 1
SH

# ---------------------------------------------------------------------------------------------
# The manifest. Every field below is one of the rules of docs/kubernetes.md, "Running a workload
# in the cluster from a role", or one the namespace's admission requires; the comments say which.
# ---------------------------------------------------------------------------------------------
render_manifest() { # render_manifest <file>: the Job of the run $run
  local pair value
  {
    cat << YAML
apiVersion: batch/v1
kind: Job
metadata:
  # The API server names the Job: five characters it appends at the create. The label
  # dispatch-spec-run is this run's own, on the Job alone: what the clean-up finds a Job by whose
  # name it never read.
  generateName: ${prefix}
$(map_yaml "  " labels "dispatch-spec-run=$run" "${labels[@]}")
$(map_yaml "  " annotations "${annotations[@]}")
spec:
  activeDeadlineSeconds: ${deadline}
  ttlSecondsAfterFinished: ${job_ttl}
  backoffLimit: 2                          # a pod lost with its machine starts the run again elsewhere
  podReplacementPolicy: Failed             # and only once the lost pod has ended
  template:
    metadata:
$(map_yaml "      " labels "${labels[@]}")
$(map_yaml "      " annotations "${annotations[@]}")
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: ${deadline}   # on the pod template too; a manifest with one alone is refused
      terminationGracePeriodSeconds: 30
      automountServiceAccountToken: false  # it reaches no Kubernetes API; the upload uses the pod's own identity
      runtimeClassName: gvisor
      nodeSelector:
${selector_yaml}      securityContext:
        # pwuser in the browser image: initdb refuses root and a uid with no passwd entry. fsGroup
        # lets that user write the disk volume.
        runAsNonRoot: true
        runAsUser: 1001
        runAsGroup: 1001
        fsGroup: 1001
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: e2e
          image: ${image}
          imagePullPolicy: IfNotPresent    # a digest names one image; a re-pull would fetch the same bytes
          securityContext:
            allowPrivilegeEscalation: false
            capabilities:
              drop: ["ALL"]
          resources:
            requests:
              cpu: "${cpu_request}"
              memory: "${memory}"
              ephemeral-storage: "${ephemeral_storage}"
            limits:
              cpu: "${cpu_limit}"
              memory: "${memory}"
              ephemeral-storage: "${ephemeral_storage}"
          env:
YAML
    # Kubernetes expands $(NAME) in an env value and reduces $$ to $, so each $ is doubled to reach
    # the container as written, such as the end anchor of a --grep.
    for pair in "DSJ_RUN=$run" "DSJ_REPO_URL=$repo_url" "DSJ_MODE=$mode" "DSJ_COMMIT=$commit" \
      "DSJ_BASE=$base" "DSJ_SPEC=$spec" "DSJ_PROJECT=$project" "DSJ_GREP=$grep_regex" \
      "DSJ_CLIENT=$client" "DSJ_OUT_BUCKET=$out_bucket" "DSJ_OUT_PREFIX=$out_prefix"; do
      value=${pair#*=}
      printf '            - name: %s\n              value: %s\n' "${pair%%=*}" "$(yaml_quote "${value//\$/\$\$}")"
    done
    cat << 'YAML'
          volumeMounts:
            - name: scratch
              mountPath: /scratch
            - name: shm                    # CI runs this image with --ipc=host
              mountPath: /dev/shm
          command: ["/bin/bash", "-c"]
          args:
            - |
YAML
    printf '%s\n' "$job_body" | awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }'
    cat << YAML
      volumes:
        - name: scratch
          ephemeral:                       # the disk is made with the pod and deleted with it
            volumeClaimTemplate:
              spec:
                accessModes: ["ReadWriteOnce"]
                storageClassName: $(yaml_quote "$storage_class")
                resources:
                  requests:
                    storage: "${disk}"
        - name: shm
          emptyDir:
            medium: Memory
            sizeLimit: "${shm}"
YAML
  } > "$1"
}

run_id() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }

echo "== dispatch-spec-job"
echo "namespace:     $namespace${kubeconfig:+ (KUBECONFIG=$kubeconfig)}"
echo "image:         $image"
echo "spec:          $spec"
[ "$project" = chromium ] || echo "project:       $project"
[ -z "$grep_regex" ] || echo "grep:          $grep_regex"
case "$mode" in
  commit) echo "tree:          $commit, from $repo_url" ;;
  merge-main) echo "tree:          $commit with the tip of main merged in, from $repo_url" ;;
  base) echo "tree:          $base with $commit's files under packages/dispatch/e2e/ copied over it, from $repo_url" ;;
esac
[ -z "$client" ] || echo "client:        the web client of $client, built in the Job and served in place of the tree's"
[ -z "$expect_fail" ] || echo "expect fail:   $expect_fail, the first line of each failed row's first error"
echo "out:           gs://$out_bucket/$out_prefix/<run>/report.tgz"
echo "storage class: $storage_class"
echo "selector:"
printf '%s' "$selector_yaml"

# The tools a run that creates a Job calls, checked before the scratch directory exists, so a
# refusal leaves no empty directory under $TMPDIR, which other processes share. A dry run calls
# none of them but kubectl, and without kubectl it prints the manifest unvalidated.
if [ "$dry_run" -eq 0 ]; then
  for tool in kubectl curl jq tar gzip; do
    command -v "$tool" > /dev/null 2>&1 || refuse "no $tool on PATH"
  done
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-spec-job.XXXXXX")
# Outside the checkout on purpose: a workspace is a jj working copy of this public repository, so
# a manifest written there would be snapshotted into the role's own commit.

if [ "$dry_run" -eq 1 ]; then
  manifest=$work/job-dry-run.yaml
  run=$(run_id)
  render_manifest "$manifest"
  echo
  echo "== the manifest, rendered and not created"
  cat "$manifest"
  echo
  # A server dry run runs the namespace's own admission and creates nothing, which is what says
  # whether this manifest would be admitted; on a MultiKueue manager the Job it answers carries
  # spec.managedBy kueue.x-k8s.io/multikueue. Where this pod may not create a Job, the client dry
  # run is what is left: it validates the manifest against kubectl's own schema. Where kubectl
  # reaches no cluster at all, nothing validates it.
  if ! command -v kubectl > /dev/null 2>&1; then
    echo "== no kubectl on this pod's PATH, so the manifest is not validated"
    rm -rf "$work"
    exit 0
  fi
  answer=$(kubectl -n "$namespace" auth can-i create jobs 2>&1 || true)
  case "$answer" in
    yes)
      echo "== kubectl -n $namespace create --dry-run=server -f <the manifest above>"
      kubectl -n "$namespace" create --dry-run=server -f "$manifest" \
        -o jsonpath='{"admitted: job.batch/"}{.metadata.name}{"\nspec.managedBy: "}{.spec.managedBy}{"\n"}' || {
        echo "dispatch-spec-job: the namespace's admission refused the manifest" >&2
        rm -rf "$work"
        exit 2
      }
      ;;
    no*)
      echo "== this pod may not create a Job in $namespace, so the manifest is validated client-side only"
      echo "== kubectl create --dry-run=client -f <the manifest above>"
      kubectl create --dry-run=client -f "$manifest" || {
        echo "dispatch-spec-job: kubectl refused the manifest" >&2
        rm -rf "$work"
        exit 2
      }
      ;;
    *)
      echo "== kubectl reaches no cluster ($(head -n 1 <<< "$answer")), so the manifest is not validated"
      ;;
  esac
  rm -rf "$work"
  exit 0
fi

workload=""
run=""

# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP                        # this shell ignores any further stop
  set +e
  # Each kubectl runs under `setsid -w`, in a session of its own, out of this group: kubectl dies
  # of a SIGTERM it inherited ignored, and its waits catch SIGINT and SIGHUP too.
  if [ -n "$workload" ]; then
    echo "== cleanup: deleting Job $workload"
    setsid -w kubectl -n "$namespace" delete job "$workload" --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
  elif [ -n "$run" ]; then
    echo "== cleanup: no Job name was read; deleting by label dispatch-spec-run=$run"
    setsid -w kubectl -n "$namespace" delete job -l "dispatch-spec-run=$run" --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    # An empty listing is no proof that none is left: a create the API server stored after this
    # listing leaves a Job this never saw. List it again once this script has ended, and delete it
    # with `kubectl -n <namespace> delete job -l dispatch-spec-run=<the printed value>`.
    setsid -w kubectl -n "$namespace" get jobs -l "dispatch-spec-run=$run"
  fi
  rm -rf "$work"
  echo "dispatch-spec-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# The gate: this run creates a Job, and reads nothing else of the cluster but that Job. The
# clean-up deletes that Job on every exit, and a delete that fails turns a run that passed into
# exit 2, so a pod that may not delete a Job creates none.
echo
echo "== what this pod may do in $namespace"
can_create=$(kubectl -n "$namespace" auth can-i create jobs 2>&1 || true)
can_delete=$(kubectl -n "$namespace" auth can-i delete jobs 2>&1 || true)
echo "create jobs:   $can_create"
echo "delete jobs:   $can_delete"
if [ "$can_create" != yes ]; then
  echo "dispatch-spec-job: this pod may not create a Job in $namespace, so nothing runs" >&2
  exit 2
fi
if [ "$can_delete" != yes ]; then
  echo "dispatch-spec-job: this pod may not delete a Job in $namespace, so the clean-up could not delete the Job this run would create, and nothing runs" >&2
  exit 2
fi

run=$(run_id)
report_object=$out_prefix/$run/report.tgz
manifest=$work/job.yaml
render_manifest "$manifest"
echo
echo "== creating the Job (dispatch-spec-run=$run)"
created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name} {.metadata.uid}' -f "$manifest") || {
  echo "dispatch-spec-job: the create was refused; nothing of this run is left" >&2
  exit 2
}
workload=${created% *}
echo "workload: $workload (uid ${created#* })"
echo "its report: gs://$out_bucket/$report_object"

echo
echo "== waiting for the Job to end (its deadline, $deadline s, counts from its start)"
# A Job that waits in a queue for a worker is suspended, and no clock runs on it: it is not a
# failure. Once it has started, it ends within its deadline, and this wait gives its end
# $wait_grace s more to be recorded.
last_state=""
conditions=""
unread=0
while :; do
  if ! state=$(kubectl -n "$namespace" get job "$workload" \
    -o jsonpath='{.spec.suspend}|{.status.startTime}|{range .status.conditions[?(@.status=="True")]}{.type}:{.reason} {end}' 2>&1); then
    unread=$((unread + 1))
    echo "  [$(date -u +%FT%TZ)] the Job could not be read: $state"
    [ "$unread" -lt 20 ] || { echo "the Job could not be read twenty times in a row"; exit 2; }
    sleep "$poll"
    continue
  fi
  unread=0
  IFS='|' read -r suspended started conditions <<< "$state"
  if [ "$state" != "$last_state" ]; then
    echo "  [$(date -u +%FT%TZ)] suspended: [${suspended:-false}] started: [${started:-not yet}] conditions: [${conditions:-none}]"
    last_state=$state
  fi
  case " $conditions " in
    *" Complete:"* | *" Failed:"*) break ;;
  esac
  if [ -n "$started" ] && [ "$(date -u +%s)" -gt $(($(date -u -d "$started" +%s) + deadline + wait_grace)) ]; then
    echo "the Job started at $started and reached no end inside $((deadline + wait_grace)) s"
    exit 3
  fi
  sleep "$poll"
done

token() {
  curl -sS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    jq -r .access_token
}
# gcs_get <object name> <file> [<generation>]: the object's metadata into file, curl given
# --max-filesize at report_max_bytes; or, with a generation, the bytes of that generation, written
# through head one byte past report_max_bytes, so the file holds at most that many. The media read
# returns 0 where curl and head both succeed, and where the file holds more than report_max_bytes,
# whatever curl exited with, since the caller refuses that file by its size; it returns non-zero
# on any other failure of curl or head.
gcs_get() {
  local name url statuses=(0 0)
  name=$(jq -rn --arg n "$1" '$n|@uri')
  url="https://storage.googleapis.com/storage/v1/b/$out_bucket/o/$name"
  if [ -z "${3:-}" ]; then
    curl -sS -f --max-filesize "$report_max_bytes" -o "$2" -H @/dev/fd/3 "$url" \
      3< <(printf 'Authorization: Bearer %s\n' "$(token)")
    return
  fi
  curl -sS -f -o - -H @/dev/fd/3 "$url?alt=media&generation=$3" \
    3< <(printf 'Authorization: Bearer %s\n' "$(token)") |
    head -c "$((report_max_bytes + 1))" > "$2" || statuses=("${PIPESTATUS[@]}")
  [ "${statuses[1]}" -eq 0 ] || return 1
  [ "${statuses[0]}" -eq 0 ] || [ "$(wc -c < "$2")" -gt "$report_max_bytes" ]
}

echo
echo "== the Job's report"
report=$work/report
mkdir "$report"
# The tarball comes from a pod that runs the code of --commit, which may be anyone's, and $work is
# on a volume that other roles share or in a /tmp that is memory, so the report is held to
# report_max_bytes: the object's size, read from its metadata; its bytes, of that same generation,
# written through head one byte past the cap, and refused past the cap before any file is read; and
# its gzip stream expanded, read through head one byte past the cap into no file, and refused past
# the cap. Nothing is extracted. The script reads four files of the report, run.txt, job.log,
# rows.txt and report.json, each through tar -xzO and head one byte past report_file_max_bytes
# into $report/<name>, and refuses a file longer than its bound, never cut short; the HTML report
# and the test results stay in the object. tar -O writes only the data of the regular members that
# the name matches, every copy of it and every member under a directory of that name, and head
# counts their total. A name for which tar exits non-zero leaves no file, and a report with no
# run.txt, or an empty one, is a report that could not be read.
read_back=0
generation=""
size=""
if gcs_get "$report_object" "$work/meta.json"; then
  read -r generation size < <(jq -r '"\(.generation) \(.size)"' "$work/meta.json" 2> /dev/null) || true
fi
if [[ $size =~ ^[0-9]+$ ]] && [ "$size" -gt "$report_max_bytes" ]; then
  echo "the report gs://$out_bucket/$report_object#$generation is $size bytes, larger than its cap of $report_max_bytes bytes, so none of it is read"
  exit 2
fi
if [[ $generation =~ ^[0-9]+$ ]] && gcs_get "$report_object" "$work/report.tgz" "$generation"; then
  if [ "$(wc -c < "$work/report.tgz")" -gt "$report_max_bytes" ]; then
    echo "the report gs://$out_bucket/$report_object#$generation is more than its cap of $report_max_bytes bytes as served, so none of it is read"
    exit 2
  fi
  expanded=$({ gzip -dc < "$work/report.tgz" 2> /dev/null || true; } | head -c "$((report_max_bytes + 1))" | wc -c)
  if [ "$expanded" -gt "$report_max_bytes" ]; then
    echo "the report gs://$out_bucket/$report_object#$generation expands to more than its cap of $report_max_bytes bytes, so none of it is read"
    exit 2
  fi
  read_back=1
  for file in run.txt job.log rows.txt report.json; do
    # The statuses of tar and head, read from PIPESTATUS, so that a failure of either does not
    # end this script. A head that could not write the file leaves a report that could not be
    # read.
    statuses=(0 0)
    tar -xzOf "$work/report.tgz" "./$file" 2> /dev/null |
      head -c "$((report_file_max_bytes + 1))" > "$report/$file" || statuses=("${PIPESTATUS[@]}")
    if [ "${statuses[1]}" -ne 0 ]; then
      read_back=0
      break
    fi
    if [ "$(wc -c < "$report/$file")" -gt "$report_file_max_bytes" ]; then
      echo "the report gs://$out_bucket/$report_object#$generation holds a $file larger than its bound of $report_file_max_bytes bytes, so none of it is read"
      exit 2
    fi
    [ "${statuses[0]}" -eq 0 ] || rm "$report/$file"
  done
fi
if [ "$read_back" -eq 0 ] || [ ! -s "$report/run.txt" ]; then
  echo "the report gs://$out_bucket/$report_object could not be read"
  case " $conditions " in
    *" Failed:DeadlineExceeded "*) exit 3 ;;
  esac
  exit 2
fi
echo "gs://$out_bucket/$report_object#$generation"
cat "$report/run.txt"
playwright_status=$(sed -n 's/^playwright_status=//p' "$report/run.txt")
if ! [[ $playwright_status =~ ^[0-9]+$ ]]; then
  echo
  echo "== the Job stopped before Playwright ran; the last 100 lines of its log"
  tail -n 100 "$report/job.log" 2> /dev/null || echo "(the report holds no job.log)"
  exit 2
fi

echo
echo "======== each row, with its errors and attachments"
cat "$report/rows.txt" 2> /dev/null || echo "(the report holds no rows.txt)"

# One line for each row of the JSON report: a row passed where Playwright's outcome for it is
# `expected`; a skipped row did not pass.
read -r -d '' rows_program << 'JQ' || true
def rows($path):
  ((.specs // [])[] as $s | ($s.tests // [])[] as $t
    | {title: ($path + [$s.title] | join(" › ")), at: "\($s.file):\($s.line)",
       project: ($t.projectName // ""), outcome: ($t.status // "none"),
       status: ((($t.results // []) | last | .status?) // "none"),
       ran: (($t.results // []) | length),
       interrupted: any(($t.results // [])[]; .status? == "interrupted"),
       error: (($t.results // []) | last | .errors?[0]? | (.message? // .value?))}),
  ((.suites // [])[] as $c | $c | rows($path + [$c.title]));
[(.suites // [])[] | rows([])]
JQ
echo
echo "======== the rows"
if ! rows=$(jq -c "$rows_program" "$report/report.json" 2> /dev/null); then
  rows=""
  echo "the report holds no JSON report that could be read"
fi
total=0
passed=0
if [ -n "$rows" ]; then
  jq -r '.[] | "\(if .outcome == "expected" then "PASS" else "FAIL" end) [\(.project)] \(.at) \(.title) (outcome \(.outcome), last result \(.status))"' <<< "$rows"
  total=$(jq length <<< "$rows")
  passed=$(jq '[.[] | select(.outcome == "expected")] | length' <<< "$rows")
fi
echo "rows: $total, passed: $passed"
echo "PLAYWRIGHT EXIT STATUS: $playwright_status"
# A report with no row proves nothing either way: a spec the chromium project ignores, or one that
# fails to load at a --base commit, exits 1 with no row, which would read as a negative control
# that held.
if [ "$total" -eq 0 ]; then
  echo "Playwright exited $playwright_status with no row in its report: nothing ran, so this run exits 2"
  exit 2
fi
if [ -n "$expect_fail" ]; then
  # Each row's verdict in the negative control, from its outcome, the status of its last result
  # and that result's first error. The error is matched and printed without CSI sequences or any
  # other control character but a tab and a line feed: the tested commit writes the report. An
  # assertion's message opens with the matcher's line, `expect(<receiver>)…`, after `Error: `, or,
  # where the assertion names a message of its own, with `Error: <that message>`, a blank line and
  # the matcher's line; `expect.poll` puts that message in front a second time, so it may stand
  # again, alone, before the matcher's line. An assertion of a locator or a page retries until its
  # timeout, and Playwright reports an error that ends the wait, a crashed or closed page or a box
  # never found, as that assertion failing with the same first lines; it writes `Timeout: <n>ms`
  # after the matcher's line only where the wait ran out, and the error as an `Error: ` line. So
  # such an assertion counts only with that Timeout line and no Error line after the matcher's
  # line. A result that timed out or was interrupted after a soft assertion failed does not count
  # either.
  read -r -d '' control_program << 'JQ' || true
def shown: gsub("\u001b\\[[0-9;?]*[ -/]*[@-~]"; "") | gsub("[\\x00-\\x08\\x0b-\\x1f\\x7f]"; "");
def first_line: split("\n")[0];
def matcher: split("\n") as $l | split("\n\n") as $p
  | if ($l[0] | test("^(Error: )?expect\\(")) then [$l[0], $l[1:]]
    elif ($l[0] | startswith("Error: ")) then
      ($p[0] | ltrimstr("Error: ")) as $named
      | ([range(1; $p | length) | select($p[.] | startswith("expect("))] | first) as $at
      | if $at != null and ($p[1:$at] | all(. == $named)) then
          ($p[$at:] | join("\n\n") | split("\n")) as $m | [$m[0], $m[1:]]
        else null end
    else null end;
[.[] | "[\(.project)] \(.at) \(.title)" as $row | (.error | if . == null then null else shown end) as $e
  | ($e | if . == null then null else matcher end) as $m
  | (($m // [""])[0] | test("^(Error: )?expect\\((locator|page)\\)")) as $waits
  | (($m // [null, []])[1] | map(select(startswith("Error: "))) | first) as $ended
  | (($m // [null, []])[1] | map(select(test("^Timeout: +[0-9]+ms$"))) | first) as $timeout
  | if .ran == 0 then {held: false, why: "did not run"}
    elif .interrupted then {held: false, why: "was interrupted"}
    elif .outcome == "flaky" then {held: false, why: "was flaky"}
    elif .outcome == "skipped" then {held: false, why: "was skipped"}
    elif .outcome == "expected" then {held: true, why: "passed"}
    elif .outcome != "unexpected" then {held: false, why: "has the outcome \(.outcome)"}
    elif .status != "failed" then {held: false, why: "failed, and its last result ended \(.status), not failed"}
    elif $e == null then {held: false, why: "failed with no error in the report"}
    elif $m == null then {held: false, why: "failed first at no assertion: \($e | first_line)"}
    elif ($e | first_line | test($re) | not) then {held: false, why: "failed first at an assertion whose first line the regex does not match: \($e | first_line)"}
    elif $waits and $ended != null then {held: false, why: "failed first at an assertion that ended on an error, not on the value it waited for: \($ended)"}
    elif $waits and $timeout == null then {held: false, why: "failed first at an assertion of a locator or page that ended before its timeout: \($e | first_line)"}
    else {held: true, failed: true, why: "failed first at an assertion the regex matches\(if $waits then ", having waited out its timeout (\($timeout))" else "" end): \($e | first_line)"}
    end
  | {row: $row, held, failed: (.failed // false), why}]
JQ
  echo
  echo "======== the negative control: --expect-fail $expect_fail"
  verdicts=$(jq -c --arg re "$expect_fail" "$control_program" <<< "$rows") || {
    echo "the report's rows could not be judged, so this run exits 2"
    exit 2
  }
  jq -r '.[] | "\(if .held then "ok     " else "AGAINST" end) \(.row): \(.why)"' <<< "$verdicts"
  failed=$(jq '[.[] | select(.failed)] | length' <<< "$verdicts")
  against=$(jq '[.[] | select(.held | not)] | length' <<< "$verdicts")
  held=1
  [ "$against" -eq 0 ] || held=0
  if [ "$playwright_status" -ne 1 ]; then
    echo "AGAINST Playwright exited $playwright_status, not 1"
    held=0
  fi
  if [ "$failed" -eq 0 ]; then
    echo "AGAINST the report holds no row that failed at an assertion the regex matches"
    held=0
  fi
  if [ "$held" -eq 0 ]; then
    echo "the negative control did not hold, so this run exits 1"
    exit 1
  fi
  echo "the negative control held: Playwright exited 1, $failed of $total rows failed, each first at an assertion the regex matches, and no row was interrupted, skipped, flaky or not run, so this run exits 0"
  exit 0
fi
if [ "$playwright_status" -eq 0 ] && [ "$passed" -ne "$total" ]; then
  echo "Playwright exited 0, and $((total - passed)) of $total rows did not pass, so this run exits 1"
  exit 1
fi
exit "$playwright_status"
