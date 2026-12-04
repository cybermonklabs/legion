#!/usr/bin/env bash
# answers-check.sh: check this issue's implement-handoff answer table against its findings and
# proposals documents and against the specs its answers name (the Verification document's check
# c-answers of dispatch://INFRA-7159).
#
#   answers-check.sh -h | --help
#   answers-check.sh --issue <KEY> [--table <file>]
#
# The table is one JSON array of rows, each
#   {"entry", "parent_answer", "answer", "evidence", "holders": [<link>...],
#    "rejected_by": <link or null>}.
# By default it is the `answers` array of the newest `implement` handoff of the issue
# (`dispatch handoff-read --issue <KEY> --phase implement` prints a header line and then the JSON
# body; the body's `answers` array is the table). With --table <file> the array is read from that
# file instead, which is the array itself.
# Both flags also accept --issue=KEY and --table=FILE.
#
# The ids are every entry id of the issue's findings and proposals documents at version 2
# (`dispatch doc-read --issue <KEY> --artifact findings-md --version 2`, the same for proposals-md):
# each heading line `### <id>: ...` whose id starts `F-` or `P-`. Each id must have exactly one row;
# a row whose entry is in neither document is refused.
#
# Each row: `answer` and `evidence` are not empty; a rejected answer (its `answer` or
# `parent_answer` begins "reject") must carry `rejected_by`, a `dispatch://<KEY>/comment/<uuid>`
# link. Each holder of the form
# `dispatch://<KEY>/spec#b-<block>` must name a block that that spec holds: the spec's approved
# version is read from its `Approval: approved v<n>` line (`dispatch read --issue <KEY> --artifact
# spec`), the newest version when there is no such line, and that version must hold the opener line
# `:::<type>{#<block>}`. A holder of the form `dispatch://<KEY>/artifact/<slug>#<id>` must name an
# entry the same way: the artifact's newest version must hold a heading `### <id>: ...`.
#
# It prints one line per id (`<id>: ok` or `<id>: <what is wrong>`), then any extra-row line, then
# `answers-check: <n> ids, <m> wrong`. It exits 0 only when nothing is wrong, 1 when a row is
# wrong, and 2 on a usage error or a failed read (which it names). It reads Dispatch only through
# the `dispatch` command, writes nothing, and puts nothing a credential holds on a command line.
set -uo pipefail

prog=answers-check

# usage MSG: a usage error. It names the fault and the command line, and exits 2.
usage() {
  printf '%s: %s\n' "$prog" "$1" >&2
  printf 'Usage: %s --issue <KEY> [--table <file>]\n' "$prog" >&2
  exit 2
}

# die_read MSG: a failed read of Dispatch (or of the table file). It names what failed and exits 2.
die_read() {
  printf '%s: %s\n' "$prog" "$1" >&2
  exit 2
}

issue=
table_file=
have_table=false
while [ $# -gt 0 ]; do
  case $1 in
    --issue) [ $# -ge 2 ] || usage "--issue needs a value"; issue=$2; shift 2 ;;
    --issue=*) issue=${1#--issue=}; shift ;;
    --table) [ $# -ge 2 ] || usage "--table needs a value"; table_file=$2; have_table=true; shift 2 ;;
    --table=*) table_file=${1#--table=}; have_table=true; shift ;;
    -h | --help)
      sed -n '2,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//'
      exit 0
      ;;
    *) usage "unknown argument '$1'" ;;
  esac
done
[ -n "$issue" ] || usage "--issue <KEY> is required"

# ---- the table ------------------------------------------------------------------------------

# The table JSON array, from the file or from the newest implement handoff's body.
if "$have_table"; then
  [ -n "$table_file" ] || usage "--table needs a value"
  [ -f "$table_file" ] || die_read "table file not found: $table_file"
  if ! table_json=$(jq -ce '.' -- "$table_file" 2>&1); then
    die_read "table file is not readable JSON: $table_file: $table_json"
  fi
else
  if ! handoff=$(dispatch handoff-read --issue "$issue" --phase implement 2>&1); then
    die_read "dispatch handoff-read --issue $issue --phase implement failed: $handoff"
  fi
  # The command prints a header line and then the JSON body; the body is the rest.
  body=${handoff#*$'\n'}
  if ! table_json=$(jq -ce '.answers' <<<"$body" 2>&1); then
    die_read "the implement handoff of $issue has no readable JSON answers array: $table_json"
  fi
fi
if [ "$(jq -r 'type' <<<"$table_json" 2>/dev/null)" != array ]; then
  die_read "the table is not a JSON array"
fi

# ---- the ids --------------------------------------------------------------------------------

# doc_ids_of ARTIFACT: append ARTIFACT's F-/P- entry ids (version 2) to doc_ids and is_doc_id, in
# document order. The read is at the top level, so a failed read exits 2 (not a quiet empty list).
doc_ids_of() {
  local artifact=$1 out id
  if ! out=$(dispatch doc-read --issue "$issue" --artifact "$artifact" --version 2 2>&1); then
    die_read "dispatch doc-read --issue $issue --artifact $artifact --version 2 failed: $out"
  fi
  while IFS= read -r id; do
    [ -n "$id" ] || continue
    doc_ids+=("$id")
    is_doc_id[$id]=1
  done < <(grep -oE '^### [FP]-[A-Za-z0-9_-]+' <<<"$out" | sed 's/^### //')
}

declare -a doc_ids=()
declare -A is_doc_id=()
doc_ids_of findings-md
doc_ids_of proposals-md

# ---- the rows -------------------------------------------------------------------------------

declare -A row_count=() row_index=()
declare -a row_entries=() noentry=()
mapfile -t row_entries < <(jq -r '.[] | .entry // ""' <<<"$table_json")
i=0
for entry in "${row_entries[@]}"; do
  if [ -z "$entry" ]; then
    noentry+=("$i")
  else
    row_count[$entry]=$(( ${row_count[$entry]:-0} + 1 ))
    row_index[$entry]=$i
  fi
  i=$(( i + 1 ))
done

# ---- holder checks --------------------------------------------------------------------------

declare -A spec_doc_cache=() artifact_doc_cache=()

# spec_doc KEY: set DOC to the markdown of KEY's approved spec version (its newest when no approval
# line), cached per key. A failed read exits 2.
spec_doc() {
  local key=$1 read_out ver
  if [ -n "${spec_doc_cache[$key]+set}" ]; then
    DOC=${spec_doc_cache[$key]}
    return 0
  fi
  if ! read_out=$(dispatch read --issue "$key" --artifact spec 2>&1); then
    die_read "dispatch read --issue $key --artifact spec failed: $read_out"
  fi
  ver=$(grep -oE 'Approval: approved v[0-9]+' <<<"$read_out" | head -1 | grep -oE '[0-9]+$' || true)
  if [ -n "$ver" ]; then
    if ! DOC=$(dispatch doc-read --issue "$key" --artifact spec --version "$ver" 2>&1); then
      die_read "dispatch doc-read --issue $key --artifact spec --version $ver failed: $DOC"
    fi
  else
    if ! DOC=$(dispatch doc-read --issue "$key" --artifact spec 2>&1); then
      die_read "dispatch doc-read --issue $key --artifact spec failed: $DOC"
    fi
  fi
  spec_doc_cache[$key]=$DOC
}

# artifact_doc KEY SLUG: set DOC to the markdown of KEY's newest version of artifact SLUG, cached
# per pair. A failed read exits 2.
artifact_doc() {
  local key=$1 slug=$2 ck=$1$'\x1f'$2
  if [ -n "${artifact_doc_cache[$ck]+set}" ]; then
    DOC=${artifact_doc_cache[$ck]}
    return 0
  fi
  if ! DOC=$(dispatch doc-read --issue "$key" --artifact "$slug" 2>&1); then
    die_read "dispatch doc-read --issue $key --artifact $slug failed: $DOC"
  fi
  artifact_doc_cache[$ck]=$DOC
}

# check_holder HOLDER: set REASON empty when the holder names a block or entry that is held, else
# to the reason.
check_holder() {
  local holder=$1 key block slug entry
  REASON=
  if [[ $holder =~ ^dispatch://([A-Z0-9][A-Z0-9-]*)/spec#b-(.+)$ ]]; then
    key=${BASH_REMATCH[1]}; block=${BASH_REMATCH[2]}
    spec_doc "$key"
    if grep '^:' <<<"$DOC" | grep -qF -e "{#${block}}" -e "{#${block} "; then
      return 0
    fi
    REASON="holder $holder names no block the $key spec holds"
    return 0
  fi
  if [[ $holder =~ ^dispatch://([A-Z0-9][A-Z0-9-]*)/artifact/([^#]+)#(.+)$ ]]; then
    key=${BASH_REMATCH[1]}; slug=${BASH_REMATCH[2]}; entry=${BASH_REMATCH[3]}
    artifact_doc "$key" "$slug"
    if grep -qE "^### ${entry}([^A-Za-z0-9_-]|\$)" <<<"$DOC"; then
      return 0
    fi
    REASON="holder $holder names no entry the $key/$slug document holds"
    return 0
  fi
  REASON="holder $holder is of no known form"
}

# ---- per-id checks --------------------------------------------------------------------------

# row_problems ID: append the faults of the single row of ID to the global problems array (none
# means the row is good).
row_problems() {
  local idx=${row_index[$1]} answer evidence parent rejected_by holder
  answer=$(jq -r ".[$idx].answer // \"\"" <<<"$table_json")
  evidence=$(jq -r ".[$idx].evidence // \"\"" <<<"$table_json")
  parent=$(jq -r ".[$idx].parent_answer // \"\"" <<<"$table_json")
  rejected_by=$(jq -r ".[$idx].rejected_by // \"\"" <<<"$table_json")
  [ -n "${answer//[[:space:]]/}" ] || problems+=("answer is empty")
  [ -n "${evidence//[[:space:]]/}" ] || problems+=("evidence is empty")
  case ${answer,,}$'\n'${parent,,} in
    reject* | *$'\n'reject*)
      if [ -z "${rejected_by//[[:space:]]/}" ]; then
        problems+=("rejected answer has no rejected_by")
      elif ! [[ $rejected_by =~ ^dispatch://[A-Z0-9][A-Z0-9-]*/comment/[0-9a-fA-F-]+$ ]]; then
        problems+=("rejected_by is not a dispatch://<KEY>/comment/<uuid> link: $rejected_by")
      fi
      ;;
  esac
  while IFS= read -r holder; do
    [ -n "$holder" ] || continue
    check_holder "$holder"
    [ -z "$REASON" ] || problems+=("$REASON")
  done < <(jq -r ".[$idx].holders[]? // empty" <<<"$table_json")
}

n=${#doc_ids[@]}
wrong=0

for id in "${doc_ids[@]}"; do
  count=${row_count[$id]:-0}
  if [ "$count" -eq 0 ]; then
    printf '%s: no row in the table\n' "$id"
    wrong=$(( wrong + 1 ))
    continue
  fi
  if [ "$count" -gt 1 ]; then
    printf '%s: %d rows in the table, one expected\n' "$id" "$count"
    wrong=$(( wrong + 1 ))
    continue
  fi
  problems=()
  row_problems "$id"
  if [ "${#problems[@]}" -eq 0 ]; then
    printf '%s: ok\n' "$id"
  else
    printf -v joined '%s; ' "${problems[@]}"
    printf '%s: %s\n' "$id" "${joined%; }"
    wrong=$(( wrong + 1 ))
  fi
done

# A row whose entry is in neither document is refused; a row with no entry is reported by its index.
for entry in "${!row_count[@]}"; do
  [ -z "${is_doc_id[$entry]+set}" ] || continue
  printf '%s: row entry is in neither findings nor proposals\n' "$entry"
  wrong=$(( wrong + 1 ))
done
for idx in "${noentry[@]}"; do
  printf 'row %d: has no entry\n' "$idx"
  wrong=$(( wrong + 1 ))
done

printf '%s: %d ids, %d wrong\n' "$prog" "$n" "$wrong"
[ "$wrong" -eq 0 ] || exit 1
exit 0
