#!/usr/bin/env bash
# answers-check.sh: check this issue's implement-handoff answer table against its findings and
# proposals documents and against the specs its answers name (the Verification document's check
# c-answers of dispatch://INFRA-7159).
#
#   answers-check.sh -h | --help
#   answers-check.sh --issue <KEY> [--table <file>] [--version <n>] [--findings-version <n>]
#                    [--proposals-version <n>]
#
# The table is one JSON array of rows, each
#   {"entry", "parent_answer", "answer", "evidence", "holders": [<link>...],
#    "rejected_by": <link or null>, "why_different": <text, read under --version>}.
# By default it is the `answers` array of the newest `implement` handoff of the issue
# (`dispatch handoff-read --issue <KEY> --phase implement` prints a header line and then the JSON
# body; the body's `answers` array is the table). With --table <file> the array is read from that
# file instead, which is the array itself.
# Both flags also accept --issue=KEY and --table=FILE.
#
# The ids are every entry id of the issue's findings document at version 3 and proposals document
# at version 2 (`dispatch doc-read --issue <KEY> --artifact findings-md --version 3`, and
# `--artifact proposals-md --version 2`): each heading line `### <id>: ...` whose id starts `F-` or
# `P-`. --version <n> reads version n of both, and --findings-version <n> and --proposals-version
# <n> read another version of their one document, over --version; each is a positive whole number.
# Each id must have exactly one row; a row whose entry is in neither document is refused.
#
# Each row: `answer` and `evidence` are not empty; a rejected answer (its `answer` or
# `parent_answer` begins "reject") must carry `rejected_by`, a `dispatch://<KEY>/comment/<uuid>`
# link. Each holder names the version the row read as the last part of its link, `@v<n>`; a holder
# with no version is wrong. A holder has one of two forms:
#   dispatch://<KEY>/spec#b-<block>@v<n>
#     Version n of KEY's spec (`dispatch doc-read --issue <KEY> --artifact spec --version <n>`)
#     must hold the opener line `:::<type>{#<block>}`. When `dispatch read --issue <KEY> --artifact
#     spec` prints an `Approval: approved v<k>` line, an n above k is wrong: nobody approved
#     version n when the row read it. With no such line, any version that holds the block passes.
#   dispatch://<KEY>/artifact/<slug>#<id>@v<n>
#     Version n of KEY's artifact SLUG (`dispatch doc-read --issue <KEY> --artifact <slug>
#     --version <n>`) must hold a heading `### <id>: ...`.
# Each read is made once per key, artifact and version.
#
# With --version given, a row says why it differs: one whose `answer` does not start with the word
# its `parent_answer` starts with (compared without case), or one with a holder that names an issue
# other than KEY, must carry a non-empty `why_different`. Without --version that rule is off, so a
# table written before the column existed is checked as it was. The rule reads words, not proofs:
# an answer that keeps its parent's first word and drops part of what the parent promises passes
# it. So with --version it also names, on one line before its summary, each row it passed that has
# no `why_different`: a reader checks each such row against its parent's whole proof.
#
# It prints one line per id (`<id>: ok` or `<id>: <what is wrong>`), then any extra-row line, then
# with --version the rows to read (`answers-check: no why_different, so read each against its
# parent's whole proof: <id>...`), then `answers-check: <n> ids, <m> wrong`. It exits 0 only when
# nothing is wrong, 1 when a row is wrong, and 2 on a usage error or a failed read (which it
# names). It reads Dispatch only through the `dispatch` command, writes nothing, and puts nothing
# a credential holds on a command line.
set -uo pipefail

prog=answers-check

# usage MSG: a usage error. It names the fault and the command line, and exits 2.
usage() {
  printf '%s: %s\n' "$prog" "$1" >&2
  printf 'Usage: %s --issue <KEY> [--table <file>] [--version <n>] [--findings-version <n>] [--proposals-version <n>]\n' "$prog" >&2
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
findings_version=3
proposals_version=2
version=
version_given=false
findings_given=false
proposals_given=false
while [ $# -gt 0 ]; do
  case $1 in
    --issue) [ $# -ge 2 ] || usage "--issue needs a value"; issue=$2; shift 2 ;;
    --issue=*) issue=${1#--issue=}; shift ;;
    --table) [ $# -ge 2 ] || usage "--table needs a value"; table_file=$2; have_table=true; shift 2 ;;
    --table=*) table_file=${1#--table=}; have_table=true; shift ;;
    --version) [ $# -ge 2 ] || usage "--version needs a value"; version=$2; version_given=true; shift 2 ;;
    --version=*) version=${1#--version=}; version_given=true; shift ;;
    --findings-version) [ $# -ge 2 ] || usage "--findings-version needs a value"; findings_version=$2; findings_given=true; shift 2 ;;
    --findings-version=*) findings_version=${1#--findings-version=}; findings_given=true; shift ;;
    --proposals-version) [ $# -ge 2 ] || usage "--proposals-version needs a value"; proposals_version=$2; proposals_given=true; shift 2 ;;
    --proposals-version=*) proposals_version=${1#--proposals-version=}; proposals_given=true; shift ;;
    -h | --help)
      sed -n '2,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//'
      exit 0
      ;;
    *) usage "unknown argument '$1'" ;;
  esac
done
[ -n "$issue" ] || usage "--issue <KEY> is required"
if "$version_given"; then
  [[ $version =~ ^[1-9][0-9]*$ ]] || usage "--version must be a positive whole number, not '$version'"
  "$findings_given" || findings_version=$version
  "$proposals_given" || proposals_version=$version
fi
[[ $findings_version =~ ^[1-9][0-9]*$ ]] ||
  usage "--findings-version must be a positive whole number, not '$findings_version'"
[[ $proposals_version =~ ^[1-9][0-9]*$ ]] ||
  usage "--proposals-version must be a positive whole number, not '$proposals_version'"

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

# ---- the document reads ---------------------------------------------------------------------

declare -A doc_cache=()

# doc_at KEY ARTIFACT VERSION: set DOC to the markdown of version VERSION of KEY's artifact
# ARTIFACT, cached per key, artifact and version. A failed read exits 2 and names the command.
doc_at() {
  local key=$1 artifact=$2 ver=$3 ck=$1$'\x1f'$2$'\x1f'$3
  if [ -n "${doc_cache[$ck]+set}" ]; then
    DOC=${doc_cache[$ck]}
    return 0
  fi
  if ! DOC=$(dispatch doc-read --issue "$key" --artifact "$artifact" --version "$ver" 2>&1); then
    die_read "dispatch doc-read --issue $key --artifact $artifact --version $ver failed: $DOC"
  fi
  doc_cache[$ck]=$DOC
}

# ---- the ids --------------------------------------------------------------------------------

# doc_ids_of ARTIFACT VERSION: append the F-/P- entry ids of version VERSION of this issue's
# ARTIFACT to doc_ids and is_doc_id, in document order. The read is at the top level, so a failed
# read exits 2 (not a quiet empty list).
doc_ids_of() {
  local id
  doc_at "$issue" "$1" "$2"
  while IFS= read -r id; do
    [ -n "$id" ] || continue
    doc_ids+=("$id")
    is_doc_id[$id]=1
  done < <(grep -oE '^### [FP]-[A-Za-z0-9_-]+' <<<"$DOC" | sed 's/^### //')
}

declare -a doc_ids=()
declare -A is_doc_id=()
doc_ids_of findings-md "$findings_version"
doc_ids_of proposals-md "$proposals_version"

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

declare -A approved_cache=()

# approved_version KEY: set APPROVED to the k of the `Approval: approved v<k>` line that `dispatch
# read --issue KEY --artifact spec` prints (empty when it prints none), cached per key. A failed
# read exits 2.
approved_version() {
  local key=$1 read_out
  if [ -n "${approved_cache[$key]+set}" ]; then
    APPROVED=${approved_cache[$key]}
    return 0
  fi
  if ! read_out=$(dispatch read --issue "$key" --artifact spec 2>&1); then
    die_read "dispatch read --issue $key --artifact spec failed: $read_out"
  fi
  APPROVED=$(grep -oE 'Approval: approved v[0-9]+' <<<"$read_out" | head -1 | grep -oE '[0-9]+$' || true)
  approved_cache[$key]=$APPROVED
}

# check_holder HOLDER: set REASON empty when the holder names its version and that version holds
# the block or entry it names (for a spec, a version no newer than the approved one), else to the
# reason.
check_holder() {
  local holder=$1 link=$1 ver='' key block slug entry
  REASON=
  if [[ $holder =~ ^(.+)@v([1-9][0-9]*)$ ]]; then
    link=${BASH_REMATCH[1]}; ver=${BASH_REMATCH[2]}
  fi
  if [[ $link =~ ^dispatch://([A-Z0-9][A-Z0-9-]*)/spec#b-(.+)$ ]]; then
    key=${BASH_REMATCH[1]}; block=${BASH_REMATCH[2]}
    [ -n "$ver" ] || { REASON="holder $holder names no version"; return 0; }
    approved_version "$key"
    if [ -n "$APPROVED" ] && [ "$ver" -gt "$APPROVED" ]; then
      REASON="holder $holder names v$ver, newer than the approved v$APPROVED"
      return 0
    fi
    doc_at "$key" spec "$ver"
    if grep '^:' <<<"$DOC" | grep -qF -e "{#${block}}" -e "{#${block} "; then
      return 0
    fi
    REASON="holder $holder names no block that v$ver of the $key spec holds"
    return 0
  fi
  if [[ $link =~ ^dispatch://([A-Z0-9][A-Z0-9-]*)/artifact/([^#]+)#(.+)$ ]]; then
    key=${BASH_REMATCH[1]}; slug=${BASH_REMATCH[2]}; entry=${BASH_REMATCH[3]}
    [ -n "$ver" ] || { REASON="holder $holder names no version"; return 0; }
    doc_at "$key" "$slug" "$ver"
    if grep -qE "^### ${entry}([^A-Za-z0-9_-]|\$)" <<<"$DOC"; then
      return 0
    fi
    REASON="holder $holder names no entry that v$ver of the $key/$slug document holds"
    return 0
  fi
  REASON="holder $holder is of no known form"
}

# first_word TEXT: set WORD to TEXT's first run of letters and digits, lowercased (empty for none).
first_word() {
  WORD=
  if [[ ${1,,} =~ ^[^[:alnum:]]*([[:alnum:]]+) ]]; then
    WORD=${BASH_REMATCH[1]}
  fi
}

# ---- per-id checks --------------------------------------------------------------------------

# row_problems ID: append the faults of the single row of ID to the global problems array (none
# means the row is good).
row_problems() {
  local idx=${row_index[$1]} answer evidence parent rejected_by holder why answer_word key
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
  if "$version_given"; then
    why=$(jq -r ".[$idx].why_different // \"\"" <<<"$table_json")
    if [ -z "${why//[[:space:]]/}" ]; then
      NO_WHY=true
      first_word "$answer"
      answer_word=$WORD
      first_word "$parent"
      if [ -n "$WORD" ] && [ "$answer_word" != "$WORD" ]; then
        problems+=("answer '$answer_word' does not start with its parent_answer's '$WORD', and the row has no why_different")
      fi
      while IFS= read -r holder; do
        [[ $holder =~ ^dispatch://([A-Z0-9][A-Z0-9-]*)/ ]] || continue
        key=${BASH_REMATCH[1]}
        [ "$key" = "$issue" ] || problems+=("holder $holder names $key, not $issue, and the row has no why_different")
      done < <(jq -r ".[$idx].holders[]? // empty" <<<"$table_json")
    fi
  fi
}

n=${#doc_ids[@]}
wrong=0
unread=()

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
  NO_WHY=false
  row_problems "$id"
  if [ "${#problems[@]}" -eq 0 ]; then
    printf '%s: ok\n' "$id"
    ! "$NO_WHY" || unread+=("$id")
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

if [ "${#unread[@]}" -ne 0 ]; then
  printf "%s: no why_different, so read each against its parent's whole proof: %s\n" "$prog" "${unread[*]}"
fi
printf '%s: %d ids, %d wrong\n' "$prog" "$n" "$wrong"
[ "$wrong" -eq 0 ] || exit 1
exit 0
