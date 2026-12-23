#!/usr/bin/env bash
# census.sh: runs census.sql over a targets file, part by part and batch by batch, one psql at a
# time (the read-only login's connection limit is 2), and prints one JSON object per line.
#
#   CENSUS_DSN='<read-only login URL>' ./census.sh targets.json > census.jsonl
#
# CENSUS_DSN unset uses psql's PG* environment. targets.json (no key of production is in this
# file; they are all in targets.json):
#   {"issues":   ["<issue key>", ...],
#    "artifacts": [{"owner_kind": "issue"|"project"|"session", "owner": "<key or session id>",
#                   "ref": "<slug or filename, as the line spelled it>", "versions": [<numbers>]},
#                  {"id": "<artifact uuid>", "versions": [<numbers>]}, ...],
#    "projects": ["<project key>", ...],
#    "sessions": ["<session id>", ...],
#    "largest":  true}
# Every member is optional; "largest" false skips the scan of every issue (part largest).
#
# Each psql run is one read-only transaction and one statement of a part (census.sql). A batch
# whose run fails, by the login's 30 s statement_timeout among other causes, is split in two and
# each half is run; a batch of one that fails prints {"part": ..., "error": ...} and the script
# ends non-zero after the rest. Batch sizes: ISSUE_BATCH (10 issue keys), ARTIFACT_BATCH (100
# targets), PAGE (500 members of a project or a session), BYTES_BATCH (200 artifact ids),
# LARGEST_BATCH (500 issues). Each line gains run_ms, the psql run's wall time.
#
# After the parts it prints {"part":"bytes_total"}: the bytes of every version the seed writes
# for the targets, each artifact once (every issue's artifacts, every resolved artifact target,
# every member of each project and session), and {"part":"largest_total"}: the three largest
# issues of each dimension over every batch.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
targets=${1:?usage: CENSUS_DSN=... census.sh targets.json}
ISSUE_BATCH=${ISSUE_BATCH:-10}
ARTIFACT_BATCH=${ARTIFACT_BATCH:-100}
PAGE=${PAGE:-500}
BYTES_BATCH=${BYTES_BATCH:-200}
LARGEST_BATCH=${LARGEST_BATCH:-500}

connection=()
if [[ -n ${CENSUS_DSN:-} ]]; then connection=("$CENSUS_DSN"); fi
lines=$(mktemp)
errors=$(mktemp)
trap 'rm -f "$lines" "$errors"' EXIT
failed=0

# census PART [-v NAME=VALUE ...]: one psql run of census.sql; its lines, each with run_ms, go to
# stdout and to $lines. It answers psql's exit status and leaves psql's stderr in $errors.
census() {
	local part=$1 started ended out status
	shift
	started=$(date +%s%N)
	set +e
	out=$(psql "${connection[@]}" -X -q -At -v ON_ERROR_STOP=1 -v part="$part" "$@" -f "$here/census.sql" 2>"$errors")
	status=$?
	set -e
	ended=$(date +%s%N)
	if ((status != 0)); then return "$status"; fi
	if [[ -n $out ]]; then
		jq -c --argjson ms $(((ended - started) / 1000000)) '. + {run_ms: $ms}' <<<"$out" | tee -a "$lines"
	fi
}

# refuse PART BATCH: the line of a batch of one whose run failed.
refuse() {
	jq -cn --arg part "$1" --argjson batch "$2" --arg error "$(tr '\n' ' ' <"$errors")" \
		'{part: $part, error: $error, batch: $batch}' | tee -a "$lines"
	failed=1
}

# batched PART VARIABLE ARRAY: runs PART on ARRAY (a JSON array) bound to VARIABLE, halving a
# batch whose run fails.
batched() {
	local part=$1 variable=$2 array=$3 length half
	length=$(jq length <<<"$array")
	((length > 0)) || return 0
	if census "$part" -v "$variable=$array"; then return 0; fi
	if ((length == 1)); then
		refuse "$part" "$array"
		return 0
	fi
	half=$((length / 2))
	batched "$part" "$variable" "$(jq -c ".[:$half]" <<<"$array")"
	batched "$part" "$variable" "$(jq -c ".[$half:]" <<<"$array")"
}

# chunks ARRAY SIZE: ARRAY's members SIZE at a time, one JSON array a line.
chunks() {
	jq -c --argjson n "$2" '. as $all | range(0; length; $n) | $all[.:. + $n]' <<<"$1"
}

# paged PART VARIABLE OWNER: every page of OWNER's membership, PAGE members a page, a page whose
# run fails retried at half its size.
paged() {
	local part=$1 variable=$2 owner=$3 page=$PAGE after_created_at='' after_id='' next
	while :; do
		if census "$part" -v "$variable=$owner" -v after_created_at="$after_created_at" -v after_id="$after_id" -v page="$page" >/dev/null; then
			next=$(tail -n 1 "$lines" | jq -c '.next')
			tail -n 1 "$lines"
			[[ $next == null ]] && return 0
			after_created_at=$(jq -r '.created_at' <<<"$next")
			after_id=$(jq -r '.id' <<<"$next")
		elif ((page > 1)); then
			page=$((page / 2))
		else
			refuse "$part" "$(jq -cn --arg o "$owner" --arg a "$after_id" '[{owner: $o, after_id: $a}]')"
			return 0
		fi
	done
}

while read -r batch; do batched issues keys "$batch"; done < <(chunks "$(jq -c '.issues // []' "$targets")" "$ISSUE_BATCH")
while read -r batch; do batched artifacts targets "$batch"; done < <(chunks "$(jq -c '.artifacts // []' "$targets")" "$ARTIFACT_BATCH")
while read -r project; do paged project project "$project"; done < <(jq -r '.projects // [] | .[]' "$targets")
while read -r session; do paged session session "$session"; done < <(jq -r '.sessions // [] | .[]' "$targets")

# Every artifact the seed writes, each once: the bytes of their versions.
ids=$(jq -cs '[.[] | (.artifact_ids // [])[], (.artifact.id // empty), ((.members // [])[] | .id)] | unique' "$lines")
bytes_from=$(wc -l <"$lines")
while read -r batch; do batched bytes ids "$batch"; done < <(chunks "$ids" "$BYTES_BATCH")
tail -n +"$((bytes_from + 1))" "$lines" | jq -cs '[.[] | select(.part == "bytes")] | {
	part: "bytes_total", artifacts: (map(.artifacts_found) | add // 0), versions: (map(.versions) | add // 0),
	bytes: (map(.bytes) | add // 0),
	markdown: {versions: (map(.markdown.versions) | add // 0), bytes: (map(.markdown.bytes) | add // 0)},
	bytes_in_row: {versions: (map(.bytes_in_row.versions) | add // 0), bytes: (map(.bytes_in_row.bytes) | add // 0)},
	bytes_in_object: {versions: (map(.bytes_in_object.versions) | add // 0), bytes: (map(.bytes_in_object.bytes) | add // 0)}}'

# The largest issue of each dimension over every issue: batches in key order.
if [[ $(jq -r '.largest != false' "$targets") == true ]]; then
	after='' batch=$LARGEST_BATCH
	largest_from=$(wc -l <"$lines")
	while :; do
		if census largest -v after="$after" -v batch="$batch" >/dev/null; then
			tail -n 1 "$lines"
			read -r issues last <<<"$(tail -n 1 "$lines" | jq -r '"\(.issues) \(.last_key)"')"
			((issues < batch)) && break
			after=$last
		elif ((batch > 1)); then
			batch=$((batch / 2))
		else
			refuse largest "$(jq -cn --arg a "$after" '[{after: $a}]')"
			break
		fi
	done
	tail -n +"$((largest_from + 1))" "$lines" | jq -cs '[.[] | select(.part == "largest")] as $batches | {part: "largest_total",
		issues: ($batches | map(.issues) | add // 0)} + (["documents", "artifacts", "versions", "comments", "asks", "children", "backlinks"]
		| map({key: ., value: ([$batches[][.] // [] | .[]] | sort_by(-.count, .key) | .[:3])}) | from_entries)'
fi

exit "$failed"
