#!/usr/bin/env bash
# packages/envoy/scripts/embed-timing.sh
#
# The query timing of dispatch://INFRA-5538 (RC6, the check cc-query-time): each query of the set
# embedded as a query three times with each candidate and with Cohere Embed v4, the models in
# turn, the calls spread over at least an hour, timed from a builds Job as the evaluation identity.
# A copy run of dispatch://INFRA-5535 runs it as a named script, in its Job
# (scripts/search-measure/README.md, "The copy run"). It runs internal/dispatch/embedharness's
# TestQueryEmbeddingTimes by name, which prints each model's call count, its 50th and 95th
# percentile and its share of calls past 3 s, and fails unless the negative control counts every
# call of Cohere Embed v4 past 1 ms.
#
#   embed-timing.sh --set SET.jsonl.gz --candidate SPEC... [options]
#
# Options:
#   --set FILE              the frozen set, gzipped, as the copy Job decodes it (<work>/set.jsonl.gz).
#   --set-issue KEY         the issue the set is frozen on (default INFRA-4896), which the set reader
#                           holds a frozen reference set to its size by.
#   --candidate SPEC        one candidate, in embed-harness.sh's --candidate form; current=true marks
#                           the one that is Cohere Embed v4 on its evaluation deployment, the
#                           control's model. Give it once for each candidate. steps is not read.
#   --span DURATION         how long the calls are spread over, in Go's form (1h, 90m, 1h30m;
#                           default 1h). Less than an hour is refused: RC6 times over at least one.
#   --timeout DURATION      go test's -timeout (default 0: the Job's own deadline bounds the run).
#   --azure-tenant-id ID, --azure-client-id ID, --azure-token-file FILE
#                           the keyless Azure sign-in of an azure candidate (the copy Job's
#                           ${profile.azure.tenant_id}, ${profile.azure.client_id}, {azure_token_file}).
#
# The set is read by embed-harness.sh dump-set, score_set.py's own set reader. Its dump holds query
# text: it is written into a directory of its own with mode 600, removed when the script ends, and
# never printed, and the test prints no query text.
set -euo pipefail
set +x
umask 077

fail() { printf 'embed-timing: %s\n' "$*" >&2; exit 1; }
usage_error() { printf 'embed-timing: %s\nSee the usage in embed-timing.sh.\n' "$*" >&2; exit 2; }

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(cd -- "$here/.." && pwd)
readonly here envoy
readonly package=./internal/dispatch/embedharness/

set_file='' set_issue=INFRA-4896 span=1h timeout=0 tenant='' client='' token_file=''
candidates=()
while (($#)); do
  case $1 in
    --set|--set-issue|--candidate|--span|--timeout|--azure-tenant-id|--azure-client-id|--azure-token-file)
      [[ -n ${2:-} && $2 != --* ]] || usage_error "missing value for $1" ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --set) set_file=$2 ;;
    --set-issue) set_issue=$2 ;;
    --candidate) candidates+=("$2") ;;
    --span) span=$2 ;;
    --timeout) timeout=$2 ;;
    --azure-tenant-id) tenant=$2 ;;
    --azure-client-id) client=$2 ;;
    --azure-token-file) token_file=$2 ;;
  esac
  shift 2
done

[[ -n $set_file ]] || usage_error '--set is required'
[[ -f $set_file && -r $set_file ]] || usage_error "--set is not a readable file: $set_file"
((${#candidates[@]})) || usage_error '--candidate is required'
for spec in "${candidates[@]}"; do
  [[ $spec != *$'\n'* ]] || usage_error 'a --candidate holds a line break'
done
# A span in Go's form of hours, minutes and seconds, at least an hour in all. The argument loop
# refuses --span with no value, and the check below refuses a span of no hours, minutes or
# seconds, which is what an empty one adds up to.
[[ $span =~ ^([0-9]+h)?([0-9]+m)?([0-9]+s)?$ ]] || usage_error "--span $span: expected a duration such as 1h, 90m or 1h30m"
seconds=0
[[ -z ${BASH_REMATCH[1]} ]] || seconds=$((seconds + 10#${BASH_REMATCH[1]%h} * 3600))
[[ -z ${BASH_REMATCH[2]} ]] || seconds=$((seconds + 10#${BASH_REMATCH[2]%m} * 60))
[[ -z ${BASH_REMATCH[3]} ]] || seconds=$((seconds + 10#${BASH_REMATCH[3]%s}))
((seconds >= 3600)) || usage_error "--span $span is less than an hour, which RC6 times over"
if [[ -n $token_file ]]; then
  [[ -f $token_file && -r $token_file ]] || usage_error "--azure-token-file is not a readable file: $token_file"
  # go test runs the package's tests in the package's own directory.
  token_file="$(cd -- "$(dirname -- "$token_file")" && pwd)/$(basename -- "$token_file")"
fi
command -v go >/dev/null || fail 'go is required'

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
bash "$here/embed-harness.sh" dump-set --set "$set_file" --set-issue "$set_issue" --out "$work/set-dump.jsonl"

export DISPATCH_EMBED_TIMING=1
export DISPATCH_EMBED_TIMING_SET="$work/set-dump.jsonl"
joined=$(printf '%s\n' "${candidates[@]}")
export DISPATCH_EMBED_TIMING_CANDIDATES="$joined"
export DISPATCH_EMBED_TIMING_SPAN="$span"
export DISPATCH_AZURE_TENANT_ID="$tenant"
export DISPATCH_AZURE_CLIENT_ID="$client"
export DISPATCH_AZURE_FEDERATED_TOKEN_FILE="$token_file"
status=0
(cd -- "$envoy" && go test -count=1 -timeout "$timeout" -run '^TestQueryEmbeddingTimes$' -v "$package") || status=$?
((status == 0)) || fail "the timing failed (go test exited $status)"
