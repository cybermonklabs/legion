# shellcheck shell=bash
# lib.sh: what the tooling scripts share. A script sets `tool` to its own name and sources this
# file, which defines functions and the four API endpoints and runs nothing else.
#
# - need and need_*: each required input, checked before the script makes a network call or
#   writes anything. A missing or malformed input refuses with exit 2 and names the variable
#   (README.md, "Inputs"). No deployment value has a default here or in any script.
# - token, gcs, uri, gcs_items: the storage and metadata APIs, with the caller's metadata-server
#   access token read fresh for each call and handed to curl on fd 3, so no process's arguments,
#   no file and no log hold it.
#
# The endpoints are Google's public APIs. A test points each one at a loopback stand-in with
# SKILL_TOOL_STORAGE_ENDPOINT, SKILL_TOOL_LOGGING_ENDPOINT, SKILL_TOOL_METADATA_ENDPOINT and
# SKILL_TOOL_IAM_ENDPOINT.

storage_api=${SKILL_TOOL_STORAGE_ENDPOINT:-https://storage.googleapis.com}
logging_api=${SKILL_TOOL_LOGGING_ENDPOINT:-https://logging.googleapis.com}
metadata_api=${SKILL_TOOL_METADATA_ENDPOINT:-http://metadata.google.internal}
iam_api=${SKILL_TOOL_IAM_ENDPOINT:-https://iamcredentials.googleapis.com}
export SKILL_TOOL_STORAGE_ENDPOINT=$storage_api SKILL_TOOL_LOGGING_ENDPOINT=$logging_api
export SKILL_TOOL_METADATA_ENDPOINT=$metadata_api SKILL_TOOL_IAM_ENDPOINT=$iam_api

# A Kubernetes label or annotation name: an optional DNS-subdomain prefix and a slash, then a name.
k8s_key='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$'
# A Kubernetes object name of the kinds these inputs name (namespace, class, storage class).
k8s_name='^[a-z0-9]([-a-z0-9.]{0,61}[a-z0-9])?$'

die() {
  printf '%s: %s\n' "$tool" "$*" >&2
  exit 2
}

# need NAME...: each NAME is a required input; the first one unset or empty refuses.
need() {
  local name
  for name in "$@"; do
    [ -n "${!name:-}" ] || die "$name is unset: it is a required input (tooling/README.md, \"Inputs\")"
  done
}

# need_match NAME REGEX WHAT: NAME is set and matches REGEX, else the refusal says it is no WHAT.
need_match() {
  need "$1"
  [[ ${!1} =~ $2 ]] || die "$1 '${!1}' is no $3"
}

need_file() {
  need "$1"
  [ -f "${!1}" ] && [ -r "${!1}" ] || die "$1 '${!1}' is no readable file"
}

need_dir() {
  need "$1"
  [ -d "${!1}" ] || die "$1 '${!1}' is no directory"
}

# need_gs NAME: a gs://<bucket>/<path>/ prefix, ending in a slash, with no `..`.
need_gs() {
  need_match "$1" '^gs://[a-z0-9][a-z0-9._-]*[a-z0-9]/([A-Za-z0-9._-]+/)*$' "gs://<bucket>/<path>/ prefix ending in /"
  [[ ${!1} != *..* ]] || die "$1 '${!1}' holds '..'"
}

# need_segment WHAT NAME: NAME is exactly one path segment of [A-Za-z0-9_.-], other than `.` and
# `..`: path-segment.ts's rule, for a name a script makes a path of under the work directory (a
# store key). Else the refusal names WHAT, NAME and the rule, in path-segment.ts's words.
need_segment() {
  [[ $2 =~ ^[A-Za-z0-9_.-]+$ ]] && [ "$2" != . ] && [ "$2" != .. ] ||
    die "$1 '$2', which is not one path segment of [A-Za-z0-9_.-] other than . and .."
}

# need_map NAME: a JSON object of label or annotation names to string values ({} for none).
need_map() {
  need "$1"
  jq -e --arg re "$k8s_key" 'type == "object" and all(to_entries[]; (.key | test($re)) and (.value | type == "string"))' \
    <<<"${!1}" >/dev/null 2>&1 || die "$1 is no JSON object of label or annotation names to string values: ${!1}"
}

# need_work: SKILL_TOOL_WORK, the caller's work directory, outside every checkout: it holds the
# rendered Jobs, the case files and held lists, the logs, the downloaded stores and the reports,
# and some of those hold the text of real sessions, which git or jj must never record. Sets `work`.
need_work() {
  need_dir SKILL_TOOL_WORK
  work=$(cd "$SKILL_TOOL_WORK" && pwd -P) || die "SKILL_TOOL_WORK '$SKILL_TOOL_WORK' cannot be entered"
  local dir=$work
  while :; do
    [ ! -e "$dir/.git" ] && [ ! -e "$dir/.jj" ] ||
      die "SKILL_TOOL_WORK '$work' is inside the checkout $dir: name a directory outside every checkout"
    [ "$dir" != / ] || break
    dir=$(dirname -- "$dir")
  done
}

# gs_bucket URI and gs_path URI: the bucket and the object name (or name prefix) of a gs:// URI.
gs_bucket() {
  local rest=${1#gs://}
  printf '%s' "${rest%%/*}"
}
gs_path() {
  local rest=${1#gs://}
  printf '%s' "${rest#*/}"
}

# need_job_inputs MODE: the inputs job.sh renders into a Job, for each script that creates one.
# MODE scored is a case Job on the model gateway; MODE standin is every other Job (the plain
# stand-in, a path check, a script), whose manifest names no gateway.
need_job_inputs() {
  need_file SKILL_TOOL_MANAGER_KUBECONFIG
  need_match SKILL_TOOL_NAMESPACE "$k8s_name" "namespace name"
  need_match SKILL_TOOL_IMAGE '^[a-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$' "image named by its sha256 digest"
  need_match SKILL_TOOL_CLASS "$k8s_name" "compute class name"
  need_match SKILL_TOOL_RUNTIME_CLASS "$k8s_name" "runtime class name (or none)"
  need_match SKILL_TOOL_MEMORY '^[1-9][0-9]*(Mi|Gi)$' "memory size of the form <n>Mi or <n>Gi"
  need_match SKILL_TOOL_CPU_LIMIT '^[1-9][0-9]*m?$' "CPU quantity of the form <n> or <n>m"
  need_match SKILL_TOOL_EPHEMERAL_STORAGE '^[1-9][0-9]*(Mi|Gi)$' "ephemeral storage size of the form <n>Mi or <n>Gi"
  need_match SKILL_TOOL_SCRATCH_CLASS "$k8s_name" "storage class name"
  need_match SKILL_TOOL_SCRATCH_SIZE '^[1-9][0-9]*Gi$' "scratch claim size of the form <n>Gi"
  need_match SKILL_TOOL_DEADLINE_MAX '^[1-9][0-9]{3,5}$' "number of seconds from 1000 to 999999"
  need_match SKILL_TOOL_PG_BOUND '^[1-9][0-9]*(Mi|Gi)$' "database size of the form <n>Mi or <n>Gi"
  need_match SKILL_TOOL_SESSION_LABEL "$k8s_key" "label name"
  need_map SKILL_TOOL_JOB_LABELS
  need_map SKILL_TOOL_JOB_ANNOTATIONS
  need_map SKILL_TOOL_POD_LABELS
  need_map SKILL_TOOL_POD_ANNOTATIONS
  need_gs SKILL_TOOL_STORE_PREFIX
  # The session that submits the Job, which the Job's session label names.
  session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
  [[ $session =~ ^[A-Za-z0-9-]{36}$ ]] ||
    die "OMP_SESSION_ID (or DISPATCH_SESSION_ID or PI_SESSION_ID) '$session' is no 36-character session id: it is a required input"
  if [ "$1" = scored ]; then
    need_match SKILL_TOOL_GATEWAY_URL '^https?://[^[:space:]"]+$' "http(s) URL of the model gateway's root"
    need_match SKILL_TOOL_GATEWAY_AUDIENCE '^[A-Za-z0-9._:/-]+$' "identity-token audience of letters, digits and ._:/-"
    need_map SKILL_TOOL_GATEWAY_POD_LABELS
    [ "$SKILL_TOOL_GATEWAY_POD_LABELS" != '{}' ] ||
      die "SKILL_TOOL_GATEWAY_POD_LABELS is {}: a scored Job needs the pod labels that open the gateway to it"
  fi
}

# need_collect_inputs: the inputs that read a batch's Jobs back: their state on the manager, and
# their store and their logs.
need_collect_inputs() {
  need_file SKILL_TOOL_MANAGER_KUBECONFIG
  need_match SKILL_TOOL_NAMESPACE "$k8s_name" "namespace name"
  need_gs SKILL_TOOL_STORE_PREFIX
  need_match SKILL_TOOL_LOG_PROJECT '^[a-z][a-z0-9-]{4,28}[a-z0-9]$' "cloud project id"
}

# token: the caller's access token from the metadata server, on stdout, for a variable alone.
token() {
  local answer
  answer=$(curl -sSf -H 'Metadata-Flavor: Google' "$metadata_api/computeMetadata/v1/instance/service-accounts/default/token") &&
    jq -r '.access_token // empty' <<<"$answer"
}

# gcs CURL-ARGUMENT...: curl with a fresh access token, given on fd 3 so no argument holds it.
gcs() {
  local tok
  tok=$(token) && [ -n "$tok" ] || {
    echo "$tool: no access token from the metadata server" >&2
    return 1
  }
  curl -sS --retry 3 -H @/dev/fd/3 "$@" 3<<END
Authorization: Bearer $tok
END
}

uri() { jq -rn --arg s "$1" '$s|@uri'; }

# gcs_items BUCKET PREFIX: every object under PREFIX, one JSON object a line (name, generation,
# md5Hash, crc32c, size), every page of the list read. A failed page fails the whole read, which
# then prints nothing.
gcs_items() {
  local bucket=$1 prefix=$2 page='' body items=''
  while :; do
    body=$(gcs -f "$storage_api/storage/v1/b/$bucket/o?prefix=$(uri "$prefix")&fields=items(name,generation,md5Hash,crc32c,size),nextPageToken${page:+&pageToken=$(uri "$page")}") ||
      return 1
    items+=$(jq -c '.items[]?' <<<"$body") || return 1
    items+=$'\n'
    page=$(jq -r '.nextPageToken // empty' <<<"$body") || return 1
    [ -n "$page" ] || break
  done
  sed '/^$/d' <<<"$items"
}

# publish_held FILE SUMMARY: the held list onto the Dispatch issue SKILL_TOOL_DISPATCH_ISSUE, as its
# artifact held-bundles.jsonl. The publication is mandatory: a failure returns 1 for the caller to
# stop on. The dispatch command's output goes to held-upload.log beside FILE.
publish_held() {
  dispatch artifact --issue "$SKILL_TOOL_DISPATCH_ISSUE" --name held-bundles.jsonl --path "$1" --force \
    --summary "$2" >>"$(dirname -- "$1")/held-upload.log" 2>&1
}
