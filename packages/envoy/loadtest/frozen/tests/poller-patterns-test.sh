#!/usr/bin/env bash
# tests/poller-patterns-test.sh [tools dir]: the poller's keep_log and keep_evidence, taken from
# <tools dir>/poller.sh (default: this script's parent), over a stub bucket and a stub Cloud Logging
# reader, once for each distinct end_re and evidence_re of the manifest that make-manifest.sh writes
# from params-frozen.conf. The log of a part holds one line that its end_re matches and, where it
# names an evidence_re, one line that matches it and names an object:
#   end        keep_log answers "whole cloud-logging" at the first read, with no settle wait;
#   evidence   keep_evidence copies the object, and an object named on another line it leaves;
#   hyphen     at least one part has a pattern that starts with a hyphen, so that this case is held.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
export FROZEN=$tools RUN=$T/run STUB_STATE=$T/state LOG_SETTLE_SECONDS=300 CLOUDLOG=$T/cloudlog.sh
export COPY_BUCKET=example-frozen-bucket
mkdir -p "$RUN/keep" "$STUB_STATE/gcs/ev"
PATH=$tools/stub/bin:$PATH
# shellcheck disable=SC2016
printf '#!/usr/bin/env bash\ncp "$T/$1.log" "$2"\n' > "$CLOUDLOG"
chmod +x "$CLOUDLOG"
export T
say() { echo "$*" >> "$T/say.log"; }
eval "$(sed -n '/^keep_log() {/,/^}/p; /^keep_evidence() {/,/^}/p' "$tools/poller.sh")"

(set -a && . "$tools/params-frozen.conf" && HEAD=0000000000000000000000000000000000000000 && bash "$tools/make-manifest.sh") > "$T/manifest.jsonl" 2> "$T/manifest.err" ||
  f "make-manifest.sh failed: $(tail -1 "$T/manifest.err")"
# sample <pattern>: a line that the pattern matches, its first alternative taken and its ^ dropped.
sample() { sed -E 's/^\^//; s/\(([^|)]*)\|[^)]*\)/\1/g' <<< "$1"; }
n=0 hyphens=0
while IFS= read -r entry; do
  n=$((n + 1)) job=job-$n
  end_re=$(jq -r .end_re <<< "$entry") evidence_re=$(jq -r '.evidence_re // empty' <<< "$entry")
  [[ $end_re != -* && $evidence_re != -* ]] || hyphens=$((hyphens + 1))
  mkdir -p "$RUN/keep/$job"
  jq -nc --argjson e "$(date -u +%s)" '{ended_epoch: $e}' > "$RUN/keep/$job/ended.json"
  : > "$STUB_STATE/gcs/ev/$job.tar.gz" && echo "evidence of $job" > "$STUB_STATE/gcs/ev/$job.tar.gz"
  echo other > "$STUB_STATE/gcs/ev/$job.other"
  {
    echo "a line that names gs://$COPY_BUCKET/ev/$job.other and matches nothing"
    if [ -n "$evidence_re" ]; then
      line=$(sample "$evidence_re")
      [[ $line == *gs://* ]] && echo "${line}$COPY_BUCKET/ev/$job.tar.gz" || echo "${line}gs://$COPY_BUCKET/ev/$job.tar.gz"
    fi
    sample "$end_re"
  } > "$T/$job.log"
  got=$(keep_log "$job" '{"log": "cloudlog", "end_re": '"$(jq -c .end_re <<< "$entry")"'}' 2>> "$T/err.log")
  [[ $got == "whole cloud-logging "* ]] || f "end: '$end_re' gives '$got', want whole at the first read"
  [ -n "$evidence_re" ] || continue
  keep_evidence "$job" "$entry" 2>> "$T/err.log"
  kept=$(ls "$RUN/keep/$job/evidence" 2> /dev/null | paste -sd' ')
  [ "$kept" = "$job.tar.gz" ] || f "evidence: '$evidence_re' keeps [$kept], want [$job.tar.gz]"
done < <(jq -c '{end_re, evidence_re}' "$T/manifest.jsonl" | sort -u | grep -v '"end_re":null')
[ "$n" -ge 3 ] || f "only $n distinct patterns read from the manifest"
[ "$hyphens" -ge 1 ] || f "hyphen: no pattern of the manifest starts with a hyphen"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS poller-patterns-test: $n distinct patterns, $hyphens with a leading hyphen"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
sort -u "$T/err.log" 2> /dev/null | head -5
echo "work dir $T"
exit 1
