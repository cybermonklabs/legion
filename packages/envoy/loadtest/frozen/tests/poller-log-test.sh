#!/usr/bin/env bash
# tests/poller-log-test.sh [tools dir]: how the poller keeps a log it reads from Cloud Logging, in
# <tools dir> (default: this script's parent), on files alone.
# poller.sh's keep_log over a reader that answers a list of reads in turn, the settle time past:
#   kept     1,722 lines, then no line at exit 0 twice: the log keeps its 1,722 lines and neither
#            empty read is whole; the next whole read of 1,722 lines settles it;
#   failed   1,722 lines, then 100 lines at exit 3: the log keeps its 1,722 lines, partial;
#   zero     no line at exit 0 three times: never whole;
#   grown    1,000 lines, then 1,722 twice: the longer read replaces the log, which then settles.
# inputs/fill-jobs/cloudlog.sh over a stub of Cloud Logging's API (curl):
#   pages    two pages of 2 lines and 1: 3 lines, exit 0;
#   quota    a first page of 2 lines, then a 429 answer: exit 3, the answer on stderr;
#   no-pod   no entry of the Job: exit 1.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
export T RUN=$T/run LOG_SETTLE_SECONDS=0 CLOUDLOG=$T/reader.sh
# reader.sh answers the next "<lines> <exit>" of $T/reads.
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' 'read -r n code < "$T/reads"; sed -i 1d "$T/reads"' \
  'if [ "$n" = 0 ]; then : > "$2"; else seq "$n" > "$2"; fi' 'exit "$code"' > "$CLOUDLOG"
chmod +x "$CLOUDLOG"
say() { echo "$*" >> "$T/say.log"; }
eval "$(sed -n '/^keep_log() {/,/^}/p' "$tools/poller.sh")"
reads() { # reads <row> <want> <read>...: the answers of keep_log over the reads, joined by |, then the lines kept
  local row=$1 want=$2 got=() log=$RUN/keep/$1/pod.log
  shift 2
  mkdir -p "$RUN/keep/$row"
  jq -nc --argjson e "$(date -u +%s)" '{ended_epoch: $e}' > "$RUN/keep/$row/ended.json"
  printf '%s\n' "$@" > "$T/reads"
  for _ in "$@"; do got+=("$(keep_log "$row" '{"log": "cloudlog", "end_re": "^no such line$"}')"); done
  got+=("$(cat "$log" 2> /dev/null | wc -l)")
  [ "$(IFS='|'; echo "${got[*]}")" = "$want" ] || f "$row: $(IFS='|'; echo "${got[*]}"), want $want"
}
P='partial cloud-logging 1722' W='whole cloud-logging-settled 1722'
reads kept "$P|$P|$P|$W|1722" '1722 0' '0 0' '0 0' '1722 0'
reads failed "$P|partial cloud-logging-unread 1722|1722" '1722 0' '100 3'
reads zero 'partial cloud-logging 0|partial cloud-logging 0|partial cloud-logging 0|0' '0 0' '0 0' '0 0'
reads grown "partial cloud-logging 1000|$P|$W|1722" '1000 0' '1722 0' '1722 0'

# ---- cloudlog.sh
mkdir -p "$T/bin"
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' \
  '[[ "$*" != *metadata.google.internal* ]] || { echo "{\"access_token\": \"stub\"}"; exit; }' \
  'body=$(cat)' \
  'entry() { jq -nc --arg t "$1" "{resource: {labels: {pod_name: \"p-1\"}}, textPayload: \$t}"; }' \
  'case "$CLOUD $(jq -r "\"\(.pageSize) \(.pageToken // \"-\")\"" <<< "$body")" in' \
  '  none*) echo "{}" ;;' \
  '  *" 1 -") jq -nc --argjson e "$(entry x)" "{entries: [\$e]}" ;;' \
  '  *" 1000 -") jq -nc --argjson a "$(entry one)" --argjson b "$(entry two)" "{entries: [\$a, \$b], nextPageToken: \"n\"}" ;;' \
  '  pages*) jq -nc --argjson a "$(entry three)" "{entries: [\$a]}" ;;' \
  '  *) echo "{\"error\": {\"code\": 429, \"status\": \"RESOURCE_EXHAUSTED\"}}" ;;' 'esac' > "$T/bin/curl"
chmod +x "$T/bin/curl"
cloud() { PATH=$T/bin:$PATH CLOUD=$1 GKE_PROJECT=example-project-alpha bash "$tools/inputs/fill-jobs/cloudlog.sh" job "$T/$1.log" > "$T/$1.out" 2> "$T/$1.err"; }
cloud pages
rc=$?
[ "$rc" = 0 ] && [ "$(paste -sd' ' "$T/pages.log")" = "one two three" ] || f "pages: exit $rc, the lines [$(paste -sd' ' "$T/pages.log")], want one two three at exit 0"
cloud quota
rc=$?
[ "$rc" = 3 ] && grep -q RESOURCE_EXHAUSTED "$T/quota.err" || f "quota: exit $rc with [$(head -c 80 "$T/quota.err")] on stderr, want 3 and the 429 answer"
cloud none
rc=$?
[ "$rc" = 1 ] || f "no-pod: exit $rc, want 1"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS poller-log-test"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
