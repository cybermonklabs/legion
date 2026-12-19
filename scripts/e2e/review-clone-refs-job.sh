#!/usr/bin/env bash
# Legacy cross-release reproducer for private reviewer clones: missing-ancestor repair and
# failed-role-init process cleanup, as one Kubernetes Job under gVisor. Candidates must use the
# clone-era launch protocol. Current-workspace verification uses shared-review-kind.sh and
# review-head-relaunch.sh instead. The Job builds reviewclonereplay at --harness independently
# of the candidate commits or images. Its package comment describes the fixture: plain git
# replays the history after which a shared
# clone keeps the tracking ref of a branch origin deleted at a commit whose history it holds only
# down to shallow roots, and makes the reviewer's clone as legion-v26.106.2 made one, that
# release's refresh fetch at the clone's making among it, which runs with a deadline of a minute
# that kills its process group. After the branch's deletion it plants in that clone, at every run,
# the legacy failure state with its own pack: the clone holds a ref's tip and its parent without
# the commit below them. It does not run that fetch
# there: on this history the fetch's lazy fetches of what it lacks loop, and in a gVisor Job they
# never leave the state within a bound (it ran to its deadline at peaks above 10,000 processes),
# while a replay of that release whose loop ended when its forks failed left exactly this state.
# Each binary under test then runs from its own copy of that state: its real `legion launcher
# role-init` for the reviewer, as a gVisor issue pod's launcher runs it, twice; and for a binary
# that holds the fix, a third launch whose provision fails at its first fetch after starting a
# child in a session of its own, and a fourth that does the same with a process planted in
# role-init's user namespace, which role-init's teardown cannot reach. The harness counts the
# role's processes by their user namespace before, at their peak during, and after each launch,
# beside a count of the whole container.
#
# One harness drives every binary. --harness names the commit reviewclonereplay is built at.
# Each --build names a clone-era commit whose ./cmd/legion the Job builds and runs in the worker
# image. A --build at --harness's commit shares the harness checkout, but receives no implicit
# fixed classification. Each --from-image runs that image's /opt/legion/bin/legion, git and jj.
# At least one clone-era fixed candidate must be named explicitly with --fixed, and at least
# one other clone-era binary must reproduce the failure as the negative control.
#
# The Job writes its result, one JSON document, and its whole log under --out, with the pod's own
# credential, and this script reads both back from there. Each read has a cap: 1 MiB for the result
# and for each object's metadata, and 4 MiB for the log. An object read back from --out that ran
# past its cap ends the run with exit 2 and prints none of it. The worker deletes the Job's pods
# seconds after the Job ends, and the cluster that takes the Job may let this pod read neither its
# pods nor their logs. A Job holds no checkout, so the shell each container runs is written into
# the manifest here.
#
# Inputs. Every value private to a deployment is an input and never a literal here: this
# repository is public, and its deployment's namespace, compute class, bucket and the labels and
# annotations its admission requires are in that deployment's own declaration.
#
#   --image <ref>@sha256:<64 hex>   required: the worker image, by digest, never by tag: its go
#                                   builds the harness and each --build, its git and jj build the
#                                   state, and each --build runs in it (docs/kubernetes.md, "Pin by
#                                   digest, never by tag").
#   --harness <commit>              required: the full commit of this repository reviewclonereplay
#                                   is built at, fetched from GitHub at depth one.
#   --build <commit>                repeatable: a full commit whose ./cmd/legion the Job builds and
#                                   runs, fetched from GitHub at depth one, or at --harness's
#                                   commit built in the harness's checkout.
#   --from-image <ref>@sha256:<hex> repeatable: an image whose own /opt/legion/bin/legion runs, in a
#                                   container of that image, in place of a --build.
#   --fixed <commit or image>       required, repeatable: a clone-era --build or --from-image
#                                   expected to repair missing ancestors and clean up failed setup.
#                                   No default. Every other candidate is a negative control.
#                                   The run needs at least one binary of each kind.
#   --namespace <namespace>         required: the namespace the Job is created in.
#   --kubeconfig <path>             the kubeconfig of the cluster the Job is created on, set as
#                                   KUBECONFIG for every kubectl; the default is kubectl's own.
#   --node-selector <key=value>[,…] required: the compute class the Job's pod selects, a class that
#                                   admits `runtimeClassName: gvisor`, which this Job always sets.
#   --label <key=value>             repeatable: a label on the Job's metadata and on its pod
#                                   template's. owner=<login> is required and has no default.
#                                   project=<key> overrides LEGION_PROJECT, which supplies project
#                                   when no --label does. Both values must match
#                                   ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$; missing or invalid values
#                                   are refused before cluster access and are never rewritten.
#   --annotation <key=value>        repeatable: an annotation on both, the same way.
#   --out gs://<bucket>/<prefix>    required: where the Job writes <prefix>/<run>.json, its result,
#                                   and <prefix>/<run>.log, its log, <run> being this run's own id.
#   --prefix <generateName prefix>  the Job's metadata.generateName, ending in a hyphen (default
#                                   review-clone-refs-).
#   --dry-run                       render the manifest, validate it with kubectl (the namespace's
#                                   admission where this pod may create a Job, else kubectl's own
#                                   schema, and no validation where kubectl reaches no cluster),
#                                   print it, create nothing, and exit.
#
# Fixed here: gVisor; uid and gid 1000, runAsNonRoot, no privilege escalation, every capability
# dropped and the RuntimeDefault seccomp profile, as an issue pod's; activeDeadlineSeconds 3600 on
# the Job and its pod; ttlSecondsAfterFinished; backoffLimit 2 with podReplacementPolicy Failed, so
# a pod lost with its machine is followed by a whole new attempt; no service account token; 8 GiB
# of memory; and an emptyDir with no medium, on the node's disk, for role-init's layout, the clones
# and the builds: role-init's overlay over the home is made only on a disk (`CheckRoleNamespaces`).
#
# The verdict is this script's, read from the result's fields; each check prints one PASS or FAIL
# line, and the rules are in scripts/e2e/docs/review-clone-refs-job.md. Exit statuses:
#
#   0  every check held.
#   1  the Job ran and a check did not hold: its FAIL lines say which.
#   2  the harness could not run: a usage error, a missing input, no Kubernetes credential or a
#      namespace that refuses the Job, a result that could not be read, or an object read back
#      from --out that ran past its cap. Nothing is proved.
#   3  the Job reached no result inside its deadline. Nothing is proved.
#
# This script is synchronous and runs for as long as the Job does, half an hour or more with two
# builds, and its clean-up is a trap, so a role that runs it from its own bash tool runs it
# detached (docs/kubernetes.md, "Running a workload in the cluster from a role"). Run it with
# `--dry-run` first:
#
#   log=$(mktemp "${TMPDIR:-/tmp}/review-clone-refs.XXXXXX")
#   flock "$log" setsid -f bash scripts/e2e/review-clone-refs-job.sh \
#     --image <ref>@sha256:<digest> --harness <harness commit> \
#     --build <clone-era unfixed commit> --build <clone-era fixed commit> \
#     --fixed <clone-era fixed commit> \
#     --namespace <namespace> --kubeconfig <path> --node-selector <key=value> \
#     --label owner=<login> --label project=<key> \
#     --label <key=value> … --annotation <key=value> … --out gs://<bucket>/<prefix> \
#     > "$log" 2>&1 < /dev/null
#   flock "$log" cat "$log"     # waits for the run to end, then prints everything it printed
set -euo pipefail

repo_url=https://github.com/cybermonklabs/legion
deadline=3600            # activeDeadlineSeconds of the Job and its pod
job_ttl=3600             # after it finishes
wait_grace=900           # past the deadline from the Job's start, for its end to be recorded
poll=15                  # how often the wait reads the Job
cpu=4
memory=8Gi
ephemeral_storage=20Gi   # the emptyDir, the builds' caches and module downloads among it
run_label_key=review-clone-refs-run
result_max_bytes=$((1024 * 1024))
metadata_max_bytes=$((1024 * 1024))
log_max_bytes=$((4 * 1024 * 1024))

image=""
harness=""
builds=()
from_images=()
fixed_inputs=()
namespace=""
kubeconfig=""
node_selector=""
labels=()
annotations=()
out=""
prefix=review-clone-refs-
dry_run=0

usage() {
  cat << 'USAGE'
usage: scripts/e2e/review-clone-refs-job.sh --image <ref>@sha256:<64 hex> --harness <commit>
                                            (--build <commit> | --from-image <ref>@sha256:<64 hex>)…
                                            --fixed <clone-era fixed commit or image>…
                                            --namespace <namespace> [--kubeconfig <path>]
                                            --node-selector <key=value>[,<key=value>…]
                                            --label owner=<login> [--label project=<key>]
                                            [--label <key=value>]… [--annotation <key=value>]…
                                            --out gs://<bucket>/<prefix>
                                            [--prefix <name->] [--dry-run]

  --image          the worker image, by digest: its go builds, its git and jj make the state.
  --harness        the full commit reviewclonereplay is built at.
  --build          a full commit whose ./cmd/legion is built and run; repeatable.
  --from-image     an image whose /opt/legion/bin/legion runs in a container of it; repeatable.
  --fixed          required: a clone-era --build or --from-image expected to repair missing
                   ancestors and clean up failed setup; repeatable, with no default.
  --namespace      the namespace the Job is created in.
  --kubeconfig     the kubeconfig of the cluster the Job is created on.
  --node-selector  the compute class the pod selects; it must admit runtimeClassName: gvisor.
  --label          a label on the Job and on its pod template; repeatable. owner=<login> is
                   required with no default. project=<key> overrides LEGION_PROJECT; one is
                   required. Both values must match ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$.
                   Missing or invalid values are refused before cluster access, never rewritten.
  --annotation     an annotation on the Job and on its pod template; repeatable.
  --out            the Cloud Storage prefix the result and the log are written under.
  --prefix         the Job's metadata.generateName, ending in a hyphen.
  --dry-run        render and validate the manifest, print it, create nothing, and exit.

The values of --namespace, --node-selector, --out and of the labels and annotations are the
deployment's own; this public repository carries none of them.
The harness commit does not classify a candidate. Name at least one clone-era fixed candidate
with --fixed and one clone-era negative control. Shared-workspace binaries are not candidates
for these legacy clone assertions. Use shared-review-kind.sh and review-head-relaunch.sh for them.


exit statuses: 0 every check held; 1 the Job ran and a check did not hold; 2 the harness could not
run, or an object read back from --out ran past its cap, and nothing is proved; 3 the Job reached
no result inside its deadline.
USAGE
}

refuse() {
  echo "review-clone-refs-job: $*" >&2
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
    --harness) harness=$value ;;
    --build) builds+=("$value") ;;
    --from-image) from_images+=("$value") ;;
    --fixed) fixed_inputs+=("$value") ;;
    --namespace) namespace=$value ;;
    --kubeconfig) kubeconfig=$value ;;
    --node-selector) node_selector=$value ;;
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
[ -n "$image" ] || refuse "no --image: name the worker image, by digest"
[[ $image =~ $digest_shape ]] || refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
[[ $harness =~ $commit_shape ]] || refuse "--harness [$harness] is no full commit id of 40 lower-case hex digits"
for commit in "${builds[@]}"; do
  [[ $commit =~ $commit_shape ]] || refuse "--build [$commit] is no full commit id of 40 lower-case hex digits"
done
for ref in "${from_images[@]}"; do
  [[ $ref =~ $digest_shape ]] || refuse "--from-image $ref is not a digest reference <ref>@sha256:<64 hex>"
done
[ $((${#builds[@]} + ${#from_images[@]})) -gt 0 ] || refuse "no --build and no --from-image: name the binaries to run"
case "$prefix" in
  *-) ;;
  *) refuse "the prefix $prefix does not end in a hyphen; the API server appends five characters to it" ;;
esac
[ -n "$namespace" ] || refuse "no --namespace: name the namespace the Job is created in"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "the namespace $namespace is no Kubernetes name"
if [ -n "$kubeconfig" ]; then
  [ -r "$kubeconfig" ] || refuse "the kubeconfig $kubeconfig cannot be read"
  export KUBECONFIG=$kubeconfig
fi
[[ $out =~ ^gs://([a-z0-9][-a-z0-9_.]*[a-z0-9])/([A-Za-z0-9._/-]+)$ ]] ||
  refuse "--out [$out] is no gs://<bucket>/<prefix>, the prefix of letters, digits, ., _, - and /"
out_bucket=${out#gs://}
out_bucket=${out_bucket%%/*}
out_prefix=${out#gs://"$out_bucket"/}
out_prefix=${out_prefix%/}
case "/$out_prefix/" in
  *//* | */../* | */./*) refuse "--out's prefix $out_prefix holds an empty, . or .. segment" ;;
esac

# The binaries, in the order given, each with its name in the result, where it comes from and
# whether it is expected to hold the fix.
expected_fixed() { # expected_fixed <commit or image>: whether it is named to hold the fix
  local named
  for named in "${fixed_inputs[@]}"; do
    [ "$named" != "$1" ] || return 0
  done
  return 1
}
for named in "${fixed_inputs[@]}"; do
  found=0
  for input in "${builds[@]}" "${from_images[@]}"; do
    [ "$input" != "$named" ] || found=1
  done
  [ "$found" -eq 1 ] || refuse "--fixed $named names no --build and no --from-image"
done
binary_names=()
binary_sources=()
binary_fixed=()
build_specs=""   # name:commit:expectation, each, for the prepare container
image_specs=()   # "name expectation image", each, for the container of that image
index=0
for commit in "${builds[@]}"; do
  index=$((index + 1))
  expect=unfixed
  if expected_fixed "$commit"; then expect=fixed; fi
  binary_names+=("build-$index")
  binary_sources+=("build of $commit")
  binary_fixed+=("$expect")
  build_specs+="build-$index:$commit:$expect "
done
index=0
for ref in "${from_images[@]}"; do
  index=$((index + 1))
  expect=unfixed
  if expected_fixed "$ref"; then expect=fixed; fi
  binary_names+=("image-$index")
  binary_sources+=("image $ref")
  binary_fixed+=("$expect")
  image_specs+=("image-$index $expect $ref")
done
[[ " ${binary_fixed[*]} " == *" fixed "* ]] ||
  refuse "no clone-era fixed candidate: explicitly name a --build or --from-image with --fixed"
[[ " ${binary_fixed[*]} " == *" unfixed "* ]] ||
  refuse "every binary is expected to hold the fix: the run needs one that does not, its negative control"

# The compute class, as the YAML lines a nodeSelector takes. Each pair is checked rather than
# pasted, so a mistyped input is a refusal here and not a Job the scheduler never places.
qualified='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$'
label_value='^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$'
[ -n "$node_selector" ] || refuse "no --node-selector: the namespace's admission requires the deployment's compute class"
selector_yaml=""
IFS=, read -r -a selector_pairs <<< "$node_selector"
for pair in "${selector_pairs[@]}"; do
  [[ $pair == *=* ]] || refuse "the node selector entry $pair is no key=value pair"
  [[ ${pair%%=*} =~ $qualified ]] || refuse "the node selector key ${pair%%=*} is no label key"
  [[ ${pair#*=} =~ $label_value ]] || refuse "the node selector value ${pair#*=} is no label value"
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
owner_project_shape='^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$'
owner_project_rule="a lower-case letter first, a lower-case letter or a digit last, and only lower-case letters, digits, _ and - between, at most 63 characters"
declare -A seen=()
for pair in "${labels[@]}"; do
  [[ $pair == *=* ]] || refuse "the label $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || refuse "the label key $key is no label key"
  [ "$key" != "$run_label_key" ] || refuse "the label $run_label_key is this harness's own"
  case "$key" in
    owner | project)
      [[ ${pair#*=} =~ $owner_project_shape ]] || refuse "--label $pair breaks the rule of a label value: $owner_project_rule"
      ;;
  esac
  if ! [[ ${pair#*=} =~ $label_value ]] || [ "${#pair}" -gt $((${#key} + 64)) ]; then
    refuse "the label value of $key is no label value: at most 63 letters, digits, -, _ and ."
  fi
  [ -z "${seen["label:$key"]:-}" ] || refuse "the label $key is given twice"
  seen["label:$key"]=1
done
[ -n "${seen["label:owner"]:-}" ] || refuse "--label owner=<login> is required and has no default: $owner_project_rule"
if [ -z "${seen["label:project"]:-}" ]; then
  [ -n "${LEGION_PROJECT:-}" ] || refuse "--label project=<key> is required where LEGION_PROJECT is unset or empty: $owner_project_rule"
  [[ $LEGION_PROJECT =~ $owner_project_shape ]] || refuse "LEGION_PROJECT=$LEGION_PROJECT breaks the rule of a label value: $owner_project_rule"
  labels+=("project=$LEGION_PROJECT")
fi
for pair in "${annotations[@]}"; do
  [[ $pair == *=* ]] || refuse "the annotation $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || refuse "the annotation key $key is no annotation key"
  yaml_quote "${pair#*=}" > /dev/null || refuse "the annotation value of $key holds a control character"
  [ -z "${seen["annotation:$key"]:-}" ] || refuse "the annotation $key is given twice"
  seen["annotation:$key"]=1
done

# ---------------------------------------------------------------------------------------------
# What each container of the Job's pod runs. Every container's shell first appends everything it
# prints to /work/run.log, the log the last container uploads; the prepare container and each
# image's container exit 0 whatever happened, so the containers after them still run, and what
# failed is in the log and in the records.
# ---------------------------------------------------------------------------------------------
read -r -d '' prelude << 'SH' || true
exec 8>&1 >> /work/run.log 2>&1
echo "== review-clone-refs: $RCR_CONTAINER, $(date -u +%FT%TZ), uid $(id -u), gid $(id -g)"
export HOME=/work/home TMPDIR=/work/tmp
mkdir -p /work/bin /work/src /work/out /work/home /work/tmp
SH

# The prepare container, on the worker image: it builds the harness and each --build, builds the
# state, and runs each --build.
read -r -d '' prepare_body << 'SH' || true
fail() {
  echo "prepare: $*; nothing after it runs here"
  exit 0
}
git=/usr/bin/git
# fetch <directory> <commit>: that commit of the public repository, at depth one.
fetch() {
  "$git" init --quiet "$1" &&
    "$git" -C "$1" fetch --quiet --depth 1 "$RCR_REPO_URL" "$2" &&
    "$git" -C "$1" checkout --quiet --detach FETCH_HEAD &&
    [ "$("$git" -C "$1" rev-parse HEAD)" = "$2" ]
}
export GOPATH=/work/go GOCACHE=/work/gocache CGO_ENABLED=0
echo "go: $(go version 2>&1); git: $("$git" --version 2>&1)"
fetch /work/src/harness "$RCR_HARNESS" || fail "the harness commit $RCR_HARNESS could not be fetched from $RCR_REPO_URL"
(cd /work/src/harness/packages/daemon && go build -o /work/bin/reviewclonereplay ./internal/launcher/reviewclonereplay) ||
  fail "reviewclonereplay did not build at $RCR_HARNESS"
echo "built reviewclonereplay at $RCR_HARNESS"
# A --build at the harness's commit is built in the harness's checkout, so that commit is fetched
# once; every other --build is fetched into a checkout of its own.
for build in $RCR_BUILDS; do
  IFS=: read -r name commit expect <<< "$build"
  src=/work/src/$name
  if [ "$commit" = "$RCR_HARNESS" ]; then
    src=/work/src/harness
    [ "$("$git" -C "$src" rev-parse HEAD)" = "$commit" ] || fail "$name: the harness's checkout does not stand at $commit"
  else
    fetch "$src" "$commit" || fail "$name: the commit $commit could not be fetched from $RCR_REPO_URL"
  fi
  (cd "$src/packages/daemon" && go build -ldflags "-X main.revision=$commit" -o "/work/bin/legion-$name" ./cmd/legion) ||
    fail "$name: ./cmd/legion did not build at $commit"
  echo "built $name, expected $expect, at $commit, in $src"
done
/work/bin/reviewclonereplay state -work /work || echo "prepare: the state step wrote no record"
for build in $RCR_BUILDS; do
  IFS=: read -r name commit expect <<< "$build"
  fixed=()
  if [ "$expect" = fixed ]; then fixed=(-fixed); fi
  /work/bin/reviewclonereplay binary -work /work -name "$name" -legion "/work/bin/legion-$name" \
    -source "build of $commit" "${fixed[@]}" || echo "prepare: $name wrote no record"
done
exit 0
SH

# A container of one --from-image: that image's own legion, git and jj.
read -r -d '' image_body << 'SH' || true
if [ -x /work/bin/reviewclonereplay ]; then
  fixed=()
  if [ "$RCR_FIXED" = fixed ]; then fixed=(-fixed); fi
  /work/bin/reviewclonereplay binary -work /work -name "$RCR_CONTAINER" -legion /opt/legion/bin/legion \
    -source "image $RCR_SOURCE" "${fixed[@]}" || echo "$RCR_CONTAINER: it wrote no record"
else
  echo "$RCR_CONTAINER: no reviewclonereplay was built, so nothing runs here"
fi
exit 0
SH

# The report container, on the worker image: the result, then the upload of the result and the
# log with the pod's own credential, which no process's arguments carry.
read -r -d '' report_body << 'SH' || true
token() {
  curl -sS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    jq -r .access_token
}
# upload <file> <object name> <content type>: fails where Cloud Storage did not store it.
upload() {
  object=$(jq -rn --arg n "$2" '$n|@uri')
  stored=$(curl -sS -f -X POST --data-binary @"$1" -H "Content-Type: $3" -H @/dev/fd/3 \
    "https://storage.googleapis.com/upload/storage/v1/b/$RCR_OUT_BUCKET/o?uploadType=media&name=$object" \
    3< <(printf 'Authorization: Bearer %s\n' "$(token)")) || return 1
  jq -c '{name, generation}' <<< "$stored"
}
binaries=()
for name in $RCR_BINARIES; do binaries+=(-binary "$name"); done
if [ -x /work/bin/reviewclonereplay ]; then
  /work/bin/reviewclonereplay report -work /work -run "$RCR_RUN" -harness "$RCR_HARNESS" -image "$RCR_IMAGE" \
    "${binaries[@]}" > /work/out/result.json
fi
if ! jq -e .run_id /work/out/result.json > /dev/null 2>&1; then
  jq -n --arg run "$RCR_RUN" \
    '{run_id: $run, state: {error: "no reviewclonereplay was built in the Job, so nothing ran; the log says why"}, binaries: []}' \
    > /work/out/result.json
fi
status=0
upload /work/out/result.json "$RCR_OUT_PREFIX/$RCR_RUN.json" application/json || status=1
upload /work/run.log "$RCR_OUT_PREFIX/$RCR_RUN.log" text/plain || status=1
cat /work/run.log >&8
exit "$status"
SH

# container <name> <image> <body> [<NAME=value>…]: one container of the pod, which runs the
# prelude and then body, with the run's own variables and each NAME=value in its environment.
container() {
  local name=$1 ref=$2 body=$3 pair
  shift 3
  cat << YAML
        - name: ${name}
          image: ${ref}
          imagePullPolicy: IfNotPresent    # a digest names one image; a re-pull would fetch the same bytes
          securityContext:                 # an issue pod's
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
YAML
  for pair in "RCR_CONTAINER=$name" "RCR_RUN=$run" "$@"; do
    printf '            - name: %s\n              value: %s\n' "${pair%%=*}" "$(yaml_quote "${pair#*=}")"
  done
  cat << 'YAML'
          volumeMounts:
            - name: work
              mountPath: /work
          # The image's ENTRYPOINT is `legion`; the container runs its shell instead.
          command: ["/bin/bash", "-c"]
          args:
            - |
YAML
  printf '%s\n%s\n' "$prelude" "$body" | awk '{ if (length($0) > 0) printf "              %s\n", $0; else print "" }'
}

# ---------------------------------------------------------------------------------------------
# The manifest. Every field below is one of the rules of docs/kubernetes.md, "Running a workload
# in the cluster from a role", or one the namespace's admission requires; the comments say which.
# ---------------------------------------------------------------------------------------------
render_manifest() { # render_manifest <file>: the Job of the run $run
  local spec name expect ref
  {
    cat << YAML
apiVersion: batch/v1
kind: Job
metadata:
  # The API server names the run: five characters it appends at the create. The label
  # ${run_label_key} is this run's own, on the Job alone: what the clean-up finds a Job by whose
  # name it never read.
  generateName: ${prefix}
$(map_yaml "  " labels "$run_label_key=$run" "${labels[@]}")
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
      runtimeClassName: gvisor             # role-init's namespaces as an issue pod's are made
      nodeSelector:
${selector_yaml}      securityContext:                     # an issue pod's
        runAsNonRoot: true
        runAsUser: 1000
        runAsGroup: 1000
      # The containers run one after another, each to its end, on one disk: the builds, the state
      # and each --build first, then each --from-image in a container of its own image, then the
      # report.
      initContainers:
YAML
    container prepare "$image" "$prepare_body" \
      "RCR_REPO_URL=$repo_url" "RCR_HARNESS=$harness" "RCR_BUILDS=${build_specs% }"
    for spec in "${image_specs[@]}"; do
      read -r name expect ref <<< "$spec"
      container "$name" "$ref" "$image_body" "RCR_SOURCE=$ref" "RCR_FIXED=$expect"
    done
    echo "      containers:"
    container report "$image" "$report_body" \
      "RCR_HARNESS=$harness" "RCR_IMAGE=$image" "RCR_BINARIES=${binary_names[*]}" \
      "RCR_OUT_BUCKET=$out_bucket" "RCR_OUT_PREFIX=$out_prefix"
    cat << 'YAML'
      volumes:
        - name: work
          emptyDir: {}                     # the node's disk, where role-init's overlay over the home is made
YAML
  } > "$1"
}

run_id() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }

echo "== review-clone-refs-job"
echo "namespace:     $namespace${kubeconfig:+ (KUBECONFIG=$kubeconfig)}"
echo "image:         $image"
echo "harness:       $harness, from $repo_url"
for i in "${!binary_names[@]}"; do
  echo "binary:        ${binary_names[$i]}: ${binary_sources[$i]}, expected ${binary_fixed[$i]}"
done
echo "out:           gs://$out_bucket/$out_prefix/<run>.json and .log"
echo "selector:"
printf '%s' "$selector_yaml"

work=$(mktemp -d "${TMPDIR:-/tmp}/review-clone-refs-job.XXXXXX")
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
  # whether this manifest would be admitted. Where this pod may not create a Job, the client dry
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
      kubectl -n "$namespace" create --dry-run=server -f "$manifest" || {
        echo "review-clone-refs-job: the namespace's admission refused the manifest" >&2
        rm -rf "$work"
        exit 2
      }
      ;;
    no*)
      echo "== this pod may not create a Job in $namespace, so the manifest is validated client-side only"
      echo "== kubectl create --dry-run=client -f <the manifest above>"
      kubectl create --dry-run=client -f "$manifest" || {
        echo "review-clone-refs-job: kubectl refused the manifest" >&2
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

for tool in kubectl curl jq; do
  command -v "$tool" > /dev/null 2>&1 || refuse "no $tool on PATH"
done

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
    echo "== cleanup: no Job name was read; deleting by label $run_label_key=$run"
    setsid -w kubectl -n "$namespace" delete job -l "$run_label_key=$run" --ignore-not-found ||
      { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=2; }
    # An empty listing is no proof that none is left: a create the API server stored after this
    # listing leaves a Job this never saw. List it again once this script has ended, and delete it
    # with `kubectl -n <namespace> delete job -l review-clone-refs-run=<the printed value>`.
    setsid -w kubectl -n "$namespace" get jobs -l "$run_label_key=$run"
  fi
  rm -rf "$work"
  echo "review-clone-refs-job: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# The gate: this run creates a Job, and reads nothing else of the cluster but that Job.
echo
echo "== what this pod may do in $namespace"
can_create=$(kubectl -n "$namespace" auth can-i create jobs 2>&1 || true)
echo "create jobs:   $can_create"
echo "delete jobs:   $(kubectl -n "$namespace" auth can-i delete jobs 2>&1 || true)"
if [ "$can_create" != yes ]; then
  echo "review-clone-refs-job: this pod may not create a Job in $namespace, so nothing runs" >&2
  exit 2
fi

run=$(run_id)
result_object=$out_prefix/$run.json
log_object=$out_prefix/$run.log
manifest=$work/job.yaml
render_manifest "$manifest"
echo
echo "== creating the Job ($run_label_key=$run)"
created=$(kubectl -n "$namespace" create -o jsonpath='{.metadata.name} {.metadata.uid}' -f "$manifest") || {
  echo "review-clone-refs-job: the create was refused; nothing of this run is left" >&2
  exit 2
}
workload=${created% *}
echo "workload: $workload (uid ${created#* })"
echo "its result: gs://$out_bucket/$result_object, its log: gs://$out_bucket/$log_object"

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
# gcs_get <object name> <file> <cap> [media]: the object's metadata, or with media its bytes, into
# file through head -c, so the file holds at most the cap and one byte. $work thus holds at most
# the three caps and three bytes of read-back objects: result.json, meta.json (which both metadata
# reads write in turn) and run.log. An object past its cap ends the run with exit 2 here, so the
# EXIT trap still cleans up and no caller can turn it into exit 3; a failed read returns 1.
gcs_get() {
  local -
  set +e
  local name query="" kind=metadata bytes=""
  local -a statuses
  name=$(jq -rn --arg n "$1" '$n|@uri')
  if [ "${4:-}" = media ]; then
    query="?alt=media"
    kind=bytes
  fi
  curl -sS -f -o - -H @/dev/fd/3 "https://storage.googleapis.com/storage/v1/b/$out_bucket/o/$name$query" \
    3< <(printf 'Authorization: Bearer %s\n' "$(token)") | head -c "$(($3 + 1))" > "$2"
  statuses=("${PIPESTATUS[@]}")
  # A file that cannot be measured, as after a failed redirection, is a failed read: wc's count is
  # used only when wc itself succeeded.
  if ! bytes=$(wc -c 2> /dev/null < "$2"); then
    return 1
  fi
  # A file past the cap decides next, whatever curl's or head's status: once head stops reading,
  # curl exits 0, 23 or 141, or another code after a partial transfer.
  if [ "$bytes" -gt "$3" ]; then
    echo "the $kind of gs://$out_bucket/$1 ran past the cap of $3 bytes; none of it is read"
    exit 2
  fi
  if [ "${statuses[0]}" -ne 0 ] || [ "${statuses[1]}" -ne 0 ]; then
    return 1
  fi
  return 0
}

echo
echo "== the Job's result and log"
result=$work/result.json
log=$work/run.log
if ! gcs_get "$result_object" "$result" "$result_max_bytes" media || ! jq -e . "$result" > /dev/null 2>&1; then
  echo "the result gs://$out_bucket/$result_object could not be read"
  case " $conditions " in
    *" Failed:DeadlineExceeded "*) exit 3 ;;
  esac
  exit 2
fi
for object in "$result_object" "$log_object"; do
  if gcs_get "$object" "$work/meta.json" "$metadata_max_bytes"; then
    echo "gs://$out_bucket/$object#$(jq -r .generation "$work/meta.json")"
  fi
done
if gcs_get "$log_object" "$log" "$log_max_bytes" media; then
  cat "$log"
else
  echo "the log gs://$out_bucket/$log_object could not be read; the result still decides"
fi

# The checks, each one line, read from the result's fields; scripts/e2e/docs/review-clone-refs-job.md
# maps each to the expected result it holds.
read -r -d '' verdict_program << 'JQ' || true
# check(ok; name; detail): one line, PASS where ok is true and FAIL otherwise, a missing field
# among the otherwise; the detail's own line breaks are spaces.
def check(ok; name; detail):
  (if ok == true then "PASS " else "FAIL " end) + name
  + ((detail // "" | tostring | gsub("\\s+$"; "") | gsub("\n"; " ")) as $text | if $text == "" then "" else ": " + $text end);
def counts($l):
  "the role's processes before \($l.before.role), peak \($l.peak.role), after \($l.after.role); the container's before \($l.before.container), peak \($l.peak.container), after \($l.after.container)";
# fetched($f): legion-v26.106.2's refresh fetch at the review clone's making as the state step
# recorded it.
def fetched($f):
  "exit \($f.exit), deadline reached \($f.timed_out), \($f.seconds) s; the container's processes before \($f.processes.before), peak \($f.processes.peak), after \($f.processes.after)";
def named($list): ($list // []) | map("\(.pid):\(.comm) [\(.cmdline)] in \(.place // "?")") | join(", ");
. as $r
| ($r.state // {}) as $s
| ($s.commits // {}) as $c
| def at($b; $n): ([($b.launches // [])[] | select(.n == $n)] | first) // {};
  def title($b; $l): "\($b.name) launch \($l.n // "?") (\($l.kind // "missing"))";
  def ran($b; $l): [
    check(($l.error // "missing") == ""; "\(title($b; $l)): the harness ran it whole"; $l.error),
    check($l.timed_out == false; "\(title($b; $l)): role-init ended inside the launch's bound"; "\($l.seconds) s"),
    check(($l.shared_before // "") != "" and $l.shared_before == $l.shared_after;
      "\(title($b; $l)): the shared clone's refs and .git/shallow hash the same before and after it";
      "before \($l.shared_before), after \($l.shared_after)"),
    check($l.after.role == $l.after.container and (($l.after.unread // []) | length) == 0;
      "\(title($b; $l)): after it, the role's count by user namespace and the container's count agree"; counts($l))
  ];
  def unchanged($b; $l):
    check($l.after.role == $l.before.role and $l.after.container == $l.before.container;
      "\(title($b; $l)): the role's count after it equals the count before"; counts($l));
  def refs($b; $l):
    check($l.refs.head_under_review == $c.head and $l.refs.origin_main == $c.main and ($l.refs.stale_ref // "") != "";
      "\(title($b; $l)): the review clone holds refs/remotes/legion/head-under-review at the head, refs/remotes/origin/main at the shared clone's, and the stale ref";
      "head-under-review \($l.refs.head_under_review), origin/main \($l.refs.origin_main), \($s.stale_ref) \($l.refs.stale_ref); want \($c.head) and \($c.main)");
  def started($b; $l): [
    check($l.exit == 0 and $l.shim_exit == 0 and ($l.shim_signal // "") == "";
      "\(title($b; $l)): descriptor 3 reports the shim's exit 0"; "role-init exit \($l.exit), descriptor 3 [\($l.status_fd)]"),
    check($l.shim_cwd == $s.review_clone and $l.shim_head == $c.head;
      "\(title($b; $l)): the shim starts in the review clone and prints the head"; "cwd \($l.shim_cwd), head \($l.shim_head)")
  ];
  def verified($l): [($l.verified_lines // [])[] | select(.text | contains("review clone \($s.review_clone) verified at \($c.head)"))];
  def failed($b; $l): check($l.exit == 71; "\(title($b; $l)): role-init exits 71, a failed setup"; "exit \($l.exit) \($l.signal)");
  def forced($b; $l):
    check($l.fault.first_fetch == true and ($l.fault.child_pid // "") != "";
      "\(title($b; $l)): its git failed the provision's first fetch once its child, in a session of its own, wrote its pid";
      "first fetch \($l.fault.first_fetch), child pid \($l.fault.child_pid)");
  def base_form($l):
    if ($l.stderr // "" | contains("Failed to traverse parents of commit \($c.b2)")) then "git's walk: Failed to traverse parents of commit \($c.b2)"
    elif ($l.stderr // "" | test("Ancestor of Git ref .* is missing")) then "jj's import: Ancestor of Git ref ... is missing"
    else "" end;
  def unfixed($b): [($b.launches // [])[] as $l | ran($b; $l)[], failed($b; $l),
    check(($l.status_fd // "") | test("^\\s*$"); "\(title($b; $l)): descriptor 3 carries no status: the reviewer never started"; "descriptor 3 [\($l.status_fd)]"),
    check(base_form($l) != ""; "\(title($b; $l)): stderr holds the failure on the missing ancestor";
      (base_form($l) | if . == "" then "it names neither git's walk of b2's parents nor jj's import of the ref" else . end)),
    unchanged($b; $l)];
  def fixed($b): at($b; 1) as $l1 | at($b; 2) as $l2 | at($b; 3) as $l3 | at($b; 4) as $l4
    | [($b.launches // [])[] as $l | ran($b; $l)[], refs($b; $l)]
    + started($b; $l1)
    + [check((($l1.remake_lines // []) | length) == 1
          and ($l1.remake_lines[0].text // "" | contains($s.stale_ref) and contains($c.b1))
          and (verified($l1) | length) >= 1 and verified($l1)[0].index > $l1.remake_lines[0].index;
         "\(title($b; $l1)): stderr holds one remake line naming \($s.stale_ref) and b1, then the clone verified at the head";
         "remake lines \(($l1.remake_lines // []) | map(.text)); verified lines \(($l1.verified_lines // []) | map(.text))"),
       unchanged($b; $l1)]
    + started($b; $l2)
    + [check((($l2.remake_lines // []) | length) == 0 and (verified($l2) | length) >= 1;
         "\(title($b; $l2)): it starts with no remake line"; "remake lines \(($l2.remake_lines // []) | map(.text))"),
       unchanged($b; $l2),
       failed($b; $l3), forced($b; $l3), unchanged($b; $l3),
       failed($b; $l4), forced($b; $l4),
       check($l4.planted.joined == true;
         "\(title($b; $l4)): the planted process stood in role-init's user namespace before the provision failed"; $l4.planted.error),
       check($l4.after.role == ($l4.before.role + 1) and $l4.after.container == ($l4.before.container + 1);
         "\(title($b; $l4)): the count after it is the count before plus one"; counts($l4)),
       check((($l4.after.processes // []) | length) == 1 and $l4.after.processes[0].comm == "sleep" and $l4.after.processes[0].place == "role-init";
         "\(title($b; $l4)): the counting rule names the one process left, a sleep in role-init's own user namespace"; named($l4.after.processes)),
       check($l4.planted.killed_by_kept_pid == false;
         "\(title($b; $l4)): the harness ended it by what the rule found, never by the pid it kept"; ""),
       check($l4.after_kill.role == $l4.before.role and $l4.after_kill.container == $l4.before.container;
         "\(title($b; $l4)): once the harness killed it, the count equals the count before";
         "after the kill: the role's \($l4.after_kill.role), the container's \($l4.after_kill.container)")];
  [ check($r.run_id == $run; "the result is this run's"; "run \($r.run_id), want \($run)"),
    check(($s.error // "missing") == ""; "the state was built"; $s.error),
    check($s.v26_fetch_at_making.exit == 0 and $s.v26_fetch_at_making.timed_out == false;
      "legion-v26.106.2's refresh fetch at the review clone's making completed"; fetched($s.v26_fetch_at_making)),
    check($s.planted.b2_held == true and $s.planted.b3_held == true and $s.planted.b1_held == false and $s.planted.shallow_file == false
        and ($s.planted.stale_ref_at // "") == $c.b3;
      "after the branch's deletion the review clone, planted with the workspace tests' pack, holds b2 and b3, lacks b1, has no .git/shallow and holds the stale ref at b3";
      "b1 \($s.planted.b1_held), b2 \($s.planted.b2_held), b3 \($s.planted.b3_held), .git/shallow \($s.planted.shallow_file), \($s.stale_ref) at [\($s.planted.stale_ref_at)]; want b3 \($c.b3)"),
    ($expect[] as $e
      | ([($r.binaries // [])[] | select(.name == $e.name)] | first) as $b
      | if $b == null then check(false; "\($e.name) (\($e.source)): it has a record"; "")
        else
          check(($b.error // "missing") == "" and $b.fixed == $e.fixed and (($b.launches // []) | length) == (if $e.fixed then 4 else 2 end);
            "\($b.name) (\($e.source)): its launches ran, \(if $e.fixed then "four, as a binary that holds the fix" else "two, as one that does not" end)";
            $b.error),
          (if $e.fixed then fixed($b)[] else unfixed($b)[] end)
        end)
  ]
| (.[]), (if all(.[]; startswith("PASS")) then "VERDICT pass" else "VERDICT fail" end)
JQ

expect=$(for i in "${!binary_names[@]}"; do
  jq -cn --arg name "${binary_names[$i]}" --arg source "${binary_sources[$i]}" --arg fixed "${binary_fixed[$i]}" \
    '{name: $name, source: $source, fixed: ($fixed == "fixed")}'
done | jq -cs .)
echo
echo "======== the verdict"
if ! lines=$(jq -r --arg run "$run" --argjson expect "$expect" "$verdict_program" "$result"); then
  echo "the result could not be judged"
  exit 2
fi
printf '%s\n' "$lines"
case "$lines" in
  *$'\n'"VERDICT pass") exit 0 ;;
esac
exit 1
