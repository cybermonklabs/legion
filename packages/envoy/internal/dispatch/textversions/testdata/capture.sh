#!/usr/bin/env bash
# Captures, from a Dispatch deployment's event log (GET /api/v1/events/log), what the inventory
# tests of package textversions read, into this directory:
#
#   capture.sh types
#     pages the whole log from its first event, 1,000 events a request, one request at a time,
#     and writes production_event_types.txt: one line per event type the log holds,
#     `<type><TAB><count>`, sorted by type, under a comment line naming the date and the last
#     event id read.
#
#   capture.sh shapes INVENTORY
#     reads INVENTORY, a TSV of payload shapes with the columns type, first_id, first_at, events
#     and payload_keys, one row per event type and top-level key set of its payload, first_id the
#     id of the first event of that shape. Of the rows of the types the keyword fill reads
#     (fill_types below), it fetches each shape's first event and writes it, redacted, as
#     payloads/<type>-<n>.json, n counting from 1 per type in first_id order, and beside it
#     payloads/<type>-<n>.expected.json, the version that event starts as the first event of its
#     item, which jq reads from the redacted event alone (expected below). A line whose first_id
#     is not a number, such as the header, is skipped. The directory payloads/ is replaced whole.
#     The log answers an event of a post deleted since without its body (the API's
#     attachPostMarks, which writes the post's deleted_at into it), so a fixture of it would hold
#     no body to test: where a shape's first event is a comment's or a message's other than its
#     delete, and carries a deleted_at, the first later event of the same type and key set whose
#     post stands is captured in its place (first_standing), and a shape with none is left out,
#     each with a line saying so. A comment.deleted or message.deleted is captured as it is: its
#     version holds no body.
#
# The request, its token and the redaction are described in ../../testdata/event-log-capture.sh.
set -euo pipefail

# The event types that can start a version of an item's searchable text (rules version 2).
fill_types="issue.created issue.updated issue.closed artifact.version comment.created comment.answered comment.edited comment.deleted message.created message.answered message.edited message.deleted ask.opened ask.edited ask.answered"

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=../../testdata/event-log-capture.sh
source -- "$here/../../testdata/event-log-capture.sh"

# expected reads the version a redacted event starts as the first event of its item: its kind
# and id, its issue, its text (an issue's title, a post's body, an ask's question), an ask's
# options and answer, the issue's primary document and its version, and whether the event cut
# the body, each as the event carries it and null where it carries none. A message's event starts
# a version of kind comment: every stored message is a comment with the same id, so its version is
# its comment's. An issue event's empty primary_artifact_id, which the API writes for an issue with
# no primary document, names none, as an absent one does. An issue.created's version holds version
# 1 of the issue's primary document, which the create writes and which gets no event of its own;
# an artifact.version's is the version it names, of the issue its envelope names. A
# comment.deleted's or a message.deleted's holds the empty body whatever the payload carries, which
# Go reads as null too. Read in Go, a body_truncated of null is false. It is null for an event that
# starts no version: an artifact.version of no issue (a project's document, never an issue's
# primary one) and an event of a post of no issue and no document, a direct one, which the keyword
# table leaves out.
read -r -d '' expected <<'JQ' || true
.type as $type | .payload as $p
| if $type == "issue.created" or $type == "issue.updated" or $type == "issue.closed" then
    ($p.primary_artifact_id | if . == "" then null else . end) as $primary
    | {kind: "issue", id: $p.key, issue_key: $p.key, title_or_body: $p.title, options: null,
       answer: null, spec_artifact_id: $primary,
       spec_version: (if $type == "issue.created" and $primary != null then 1 else null end),
       body_truncated: null}
  elif $type == "artifact.version" and .issue_key == null then
    null
  elif ($type | test("^(comment|message)\\.")) and .issue_key == null and .artifact_id == null then
    null
  elif $type == "artifact.version" then
    {kind: "issue", id: .issue_key, issue_key: .issue_key, title_or_body: null, options: null,
     answer: null, spec_artifact_id: $p.artifact_id, spec_version: $p.version.number,
     body_truncated: null}
  elif $type == "comment.deleted" or $type == "message.deleted" then
    {kind: "comment", id: $p.id, issue_key: $p.issue_key, title_or_body: null,
     options: null, answer: null, spec_artifact_id: null, spec_version: null,
     body_truncated: null}
  elif ($type | startswith("comment.")) or ($type | startswith("message.")) then
    {kind: "comment", id: $p.id, issue_key: $p.issue_key, title_or_body: $p.body,
     options: null, answer: null, spec_artifact_id: null, spec_version: null,
     body_truncated: $p.body_truncated}
  elif ($type | startswith("ask.")) then
    {kind: "ask", id: $p.id, issue_key: $p.issue_key, title_or_body: $p.question,
     options: $p.options, answer: $p.answer, spec_artifact_id: null, spec_version: null,
     body_truncated: null}
  else error("no version is expected of an event of type \($type)") end
JQ

capture_types() {
  local after=0 seen=0 rows=$work/rows types=$work/types out=$work/types.txt n
  : >"$types"
  while :; do
    fetch "$after" 1000 "$work/page.json"
    jq -r '.[] | [.id, .type] | @tsv' "$work/page.json" >"$rows"
    n=$(wc -l <"$rows")
    ((n > 0)) || break
    cut -f2 "$rows" >>"$types"
    after=$(tail -n 1 "$rows" | cut -f1)
    seen=$((seen + n))
    if ((seen % 50000 < n)); then
      echo "capture.sh: $seen events read, through event $after" >&2
    fi
  done
  {
    printf '# read %s through event id %s: %s events of %s types, <type><TAB><count> per line\n' \
      "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$after" "$seen" "$(LC_ALL=C sort -u "$types" | wc -l)"
    LC_ALL=C sort "$types" | uniq -c | awk '{ printf "%s\t%s\n", $2, $1 }'
  } >"$out"
  mv -- "$out" "$here/production_event_types.txt"
  echo "capture.sh: wrote production_event_types.txt, $seen events through event $after" >&2
}

# withdrawn is whether the one event of a page is a comment's or a message's event other than its
# delete whose post is deleted since: the log answers it with its post's deleted_at and no body.
read -r -d '' withdrawn <<'JQ' || true
.[0] | (.type | test("^(comment|message)\\.") and (test("\\.deleted$") | not)) and .payload.deleted_at != null
JQ

# first_standing TYPE FIRST_ID KEYS OUT writes to OUT, as a page of one event, the first event
# after event FIRST_ID of TYPE whose payload's keys, but edited_at, which the log adds to an edited
# post's events, are KEYS's, and whose post stands; it fails if no such event exists. It reads
# the log 1,000 events a request from FIRST_ID on.
first_standing() {
  local type=$1 after=$2 keys=$3 out=$4 found
  while :; do
    fetch "$after" 1000 "$work/page.json"
    jq -e 'length > 0' "$work/page.json" >/dev/null || return 1
    found=$(jq -c --arg type "$type" --arg keys "$keys" '
      ($keys | split(",") - ["edited_at"]) as $want
      | [.[] | select(.type == $type and .payload.deleted_at == null
                      and (.payload | del(.edited_at) | keys) == $want)]
      | first // empty' "$work/page.json")
    if [[ -n $found ]]; then
      printf '[%s]\n' "$found" >"$out"
      return 0
    fi
    after=$(jq '.[-1].id' "$work/page.json")
  done
}

capture_shapes() {
  local inventory=$1 out=$work/payloads shapes=$work/shapes.tsv type first_id keys n=0 previous="" name
  shape_rows "$inventory" "$fill_types" >"$shapes"
  [[ -s $shapes ]] || {
    echo "capture.sh: the inventory names no shape of the types the fill reads" >&2
    exit 1
  }
  mkdir -- "$out"
  while IFS=$'\t' read -r type first_id keys <&3; do
    fetch_event "$type" "$first_id"
    if jq -e "$withdrawn" "$work/event.json" >/dev/null; then
      if ! first_standing "$type" "$first_id" "$keys" "$work/event.json"; then
        echo "capture.sh: the $type shape of event $first_id has no event whose post stands, so it is left out: the log answers a deleted post's events without its body" >&2
        continue
      fi
      echo "capture.sh: $type event $first_id is of a post deleted since; event $(jq '.[0].id' "$work/event.json"), of a post that stands, is captured for its shape" >&2
    fi
    if [[ $type != "$previous" ]]; then
      n=0
      previous=$type
    fi
    n=$((n + 1))
    name=$type-$n
    write_redacted "$keys" "$name" "$out/$name.json"
    jq "$expected" "$out/$name.json" >"$out/$name.expected.json"
  done 3<"$shapes"
  rm -rf -- "$here/payloads"
  mv -- "$out" "$here/payloads"
  echo "capture.sh: wrote $(wc -l <"$shapes") shapes of $(cut -f1 "$shapes" | sort -u | wc -l) types into payloads/" >&2
}

main() {
  case ${1:-} in
  types) capture_types ;;
  shapes) capture_shapes "${2:?usage: capture.sh shapes INVENTORY}" ;;
  *)
    echo "usage: capture.sh types | capture.sh shapes INVENTORY" >&2
    exit 2
    ;;
  esac
}

# One line, so bash has read all of it before main runs: an edit of this file while a capture
# runs cannot change what the run does next.
main "$@"; exit
