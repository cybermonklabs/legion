#!/usr/bin/env bash
# answers-check.sh: check an implement-handoff answer table against an issue's findings and
# proposals documents and against the specs its answers name.
#
#   answers-check.sh -h | --help
#   answers-check.sh --issue <KEY> [--table <file> | [--handoff-issue <KEY>] [--table-key <key>]]
#                    [--findings-version <n>] [--proposals-version <n> | --no-proposals]
#
# The docs_answers form checks the `docs_answers` table of PARENT's implement handoff against the
# findings document of FOLDED, an issue folded into PARENT that has no proposals document:
#   answers-check.sh --issue <FOLDED> --handoff-issue <PARENT> --table-key docs_answers
#                    --findings-version <n> --no-proposals
#
# The table is one JSON array of rows, each
#   {"entry", "parent_answer", "answer", "evidence", "holders": [<link>...],
#    "rejected_by": <link or null>}.
# By default it is the `answers` array of the newest `implement` handoff of the issue
# (`dispatch handoff-read --issue <KEY> --phase implement` prints a header line and then the JSON
# body; the body's `answers` array is the table). --handoff-issue <KEY> reads that issue's handoff
# instead, and --table-key <key> the body's `<key>` array instead. With --table <file> the array
# is read from that file, which is the array itself; --table takes neither --handoff-issue nor
# --table-key.
# Each flag that takes a value also accepts the form --flag=value.
#
# The ids are every entry id of the issue's findings document at version 3 and proposals document
# at version 2 (`dispatch doc-read --issue <KEY> --artifact findings-md --version 3`, and
# `--artifact proposals-md --version 2`): each heading line `### <id>: ...` whose id starts `F-` or
# `P-`. --findings-version <n> and --proposals-version <n> (each a positive whole number) read
# other versions; --no-proposals reads the findings document alone, for an issue that has no
# proposals document, and takes no --proposals-version. Each id must have exactly one row; a row
# whose entry is in neither document is refused.
#
# Each row: `answer` and `evidence` are not empty, and neither holds the word PENDING (a row that
# waits for a run is not answered; its fault is `pending: ` and the first 80 characters of its
# evidence); a rejected answer (its `answer` or `parent_answer` begins "reject") must carry
# `rejected_by`, a `dispatch://<KEY>/comment/<uuid>` link, KEY an issue's key (a project's key, `-`
# and the issue's number), its uuid lowercase hex in groups of 8, 4, 4, 4 and 12 digits joined by
# `-`, as Dispatch writes one. Each Go test name the evidence holds (`Test`, an upper-case letter,
# then letters, digits and `_`) must be declared as a top-level function by a `_test.go` file that
# the current directory's git repository tracks (an untracked file is in no commit), outside any
# directory named `testdata` (the go command builds no test there), as the working copy holds it,
# so run it at the head: a line of that file begins `func <Name>(` outside a comment and a string
# literal, raw strings included. A name that no such file declares is the fault `evidence names
# <Name>, which no test of the tree declares`. The repository is read once, and only when a row
# names a test: `git grep -z` lists each such file that has a line beginning `func <Name>(` for a
# named test, its names delimited by NUL, so a name may hold a newline, and awk reads those files.
# `holders` is an array of strings, each string one holder: a string that holds a quote, a
# backslash or a control character, a newline included, is a holder of no known form, named by its
# JSON. Any other value, an array that holds a null included, is the fault `holders is not an array
# of strings: ` and its JSON. With --no-proposals (the docs_answers form, whose rows answer a
# folded issue's findings) a row may omit `holders`; otherwise an absent `holders` is that fault,
# with the JSON `null`.
# Each holder names the version the row read as the last part of its link, `@v<n>`; a holder
# with no version is wrong. A holder has one of two forms:
#   dispatch://<KEY>/spec#b-<block>@v<n>
#     Version n of KEY's spec (`dispatch doc-read --issue <KEY> --artifact spec --version <n>`)
#     must hold the opener line `:::<type>{#<block>}`. When `dispatch read --issue <KEY> --artifact
#     spec` prints an `Approval: approved v<k>` line, an n above k is wrong: nobody approved
#     version n when the row read it. With no such line, any version that holds the block passes.
#   dispatch://<KEY>/artifact/<slug>#<id>@v<n>
#     Version n of KEY's artifact SLUG (`dispatch doc-read --issue <KEY> --artifact <slug>
#     --version <n>`) must hold a heading line `### <id>: ...` whose id, the longest run of
#     letters, digits, `_` and `-` after `### `, is the fragment character for character: a
#     fragment that carries the heading's delimiter, as `#F-1:`, names no entry.
# Each read is made once per key, artifact and version.
#
# It prints one line per id (`<id>: ok` or `<id>: <what is wrong>`), then any extra-row line, then
# `answers-check: <n> ids, <m> wrong`. It exits 0 only when nothing is wrong, 1 when a row is
# wrong, and 2 on a usage error or a failed read (which it names), such as a run outside a git
# repository when a row names a test. It reads Dispatch only through the `dispatch` command and the
# repository only through `git grep` and awk, writes nothing, and puts nothing a credential holds on
# a command line.
set -uo pipefail

prog=answers-check

# usage MSG: a usage error. It names the fault and the command line, and exits 2.
usage() {
  printf '%s: %s\n' "$prog" "$1" >&2
  printf 'Usage: %s --issue <KEY> [--table <file> | [--handoff-issue <KEY>] [--table-key <key>]] [--findings-version <n>] [--proposals-version <n> | --no-proposals]\n' "$prog" >&2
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
read_proposals=true
unset handoff_issue table_key proposals_version
while [ $# -gt 0 ]; do
  case $1 in
    --issue) [ $# -ge 2 ] || usage "--issue needs a value"; issue=$2; shift 2 ;;
    --issue=*) issue=${1#--issue=}; shift ;;
    --table) [ $# -ge 2 ] || usage "--table needs a value"; table_file=$2; have_table=true; shift 2 ;;
    --table=*) table_file=${1#--table=}; have_table=true; shift ;;
    --handoff-issue) [ $# -ge 2 ] || usage "--handoff-issue needs a value"; handoff_issue=$2; shift 2 ;;
    --handoff-issue=*) handoff_issue=${1#--handoff-issue=}; shift ;;
    --table-key) [ $# -ge 2 ] || usage "--table-key needs a value"; table_key=$2; shift 2 ;;
    --table-key=*) table_key=${1#--table-key=}; shift ;;
    --findings-version) [ $# -ge 2 ] || usage "--findings-version needs a value"; findings_version=$2; shift 2 ;;
    --findings-version=*) findings_version=${1#--findings-version=}; shift ;;
    --proposals-version) [ $# -ge 2 ] || usage "--proposals-version needs a value"; proposals_version=$2; shift 2 ;;
    --proposals-version=*) proposals_version=${1#--proposals-version=}; shift ;;
    --no-proposals) read_proposals=false; shift ;;
    -h | --help)
      sed -n '2,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//'
      exit 0
      ;;
    *) usage "unknown argument '$1'" ;;
  esac
done
[ -n "$issue" ] || usage "--issue <KEY> is required"
if "$have_table" && [ -n "${handoff_issue+set}${table_key+set}" ]; then
  usage "--table reads the table from a file, so it takes neither --handoff-issue nor --table-key"
fi
handoff_issue=${handoff_issue-$issue}
table_key=${table_key-answers}
[[ $findings_version =~ ^[1-9][0-9]*$ ]] ||
  usage "--findings-version must be a positive whole number, not '$findings_version'"
if "$read_proposals"; then
  proposals_version=${proposals_version-2}
  [[ $proposals_version =~ ^[1-9][0-9]*$ ]] ||
    usage "--proposals-version must be a positive whole number, not '$proposals_version'"
elif [ -n "${proposals_version+set}" ]; then
  usage "--no-proposals reads no proposals document, so it takes no --proposals-version"
fi

# ---- the table ------------------------------------------------------------------------------

# The table JSON array, from the file or from the newest implement handoff's body.
if "$have_table"; then
  [ -n "$table_file" ] || usage "--table needs a value"
  [ -f "$table_file" ] || die_read "table file not found: $table_file"
  if ! table_json=$(jq -ce '.' -- "$table_file" 2>&1); then
    die_read "table file is not readable JSON: $table_file: $table_json"
  fi
else
  if ! handoff=$(dispatch handoff-read --issue "$handoff_issue" --phase implement 2>&1); then
    die_read "dispatch handoff-read --issue $handoff_issue --phase implement failed: $handoff"
  fi
  # The command prints a header line and then the JSON body; the body is the rest.
  body=${handoff#*$'\n'}
  if ! table_json=$(jq -ce --arg key "$table_key" '.[$key]' <<<"$body" 2>&1); then
    die_read "the implement handoff of $handoff_issue has no readable JSON $table_key array: $table_json"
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
if "$read_proposals"; then
  doc_ids_of proposals-md "$proposals_version"
fi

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

# doc_has_heading ID: succeed when the id of a heading line of DOC, the longest run of letters,
# digits, `_` and `-` after `### `, is ID character for character.
doc_has_heading() {
  grep -qxF -e "### $1" <<<"$(grep -oE '^### [A-Za-z0-9_-]+' <<<"$DOC")"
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
    if doc_has_heading "$entry"; then
      return 0
    fi
    REASON="holder $holder names no entry that v$ver of the $key/$slug document holds"
    return 0
  fi
  REASON="holder $holder is of no known form"
}

# ---- the tree's Go tests --------------------------------------------------------------------

test_re='(^|[^A-Za-z0-9_])(Test[A-Z][A-Za-z0-9_]*)(.*)$'
declare -A tree_test=()

# evidence_tests TEXT: set TESTS to the distinct Go test names TEXT holds, in order.
evidence_tests() {
  local rest=$1 name
  local -A seen=()
  TESTS=()
  while [[ $rest =~ $test_re ]]; do
    name=${BASH_REMATCH[2]}
    rest=${BASH_REMATCH[3]}
    [ -z "${seen[$name]+set}" ] || continue
    seen[$name]=1
    TESTS+=("$name")
  done
}

# go_test_decls FILE...: print the name of each Go test FILE declares: each line that begins
# `func Test<X>(` outside a comment and a string literal, raw strings included.
go_test_decls() {
  awk -v sq="'" '
    FNR == 1 { state = "code" }
    state == "code" && match($0, /^func[[:space:]]+Test[A-Z][A-Za-z0-9_]*[[:space:]]*\(/) {
      name = substr($0, 1, RLENGTH - 1)
      sub(/^func[[:space:]]+/, "", name)
      sub(/[[:space:]]+$/, "", name)
      print name
    }
    {
      rest = $0
      while (rest != "") {
        if (state == "raw") {
          if (!(i = index(rest, "`"))) next
          rest = substr(rest, i + 1)
          state = "code"
        } else if (state == "comment") {
          if (!(i = index(rest, "*/"))) next
          rest = substr(rest, i + 2)
          state = "code"
        } else if (!match(rest, "[`\"/" sq "]")) {
          next
        } else {
          c = substr(rest, RSTART, 1)
          rest = substr(rest, RSTART + 1)
          if (c == "`") {
            state = "raw"
          } else if (c != "/") {
            rest = after_quote(rest, c)
          } else if (substr(rest, 1, 1) == "/") {
            next
          } else if (substr(rest, 1, 1) == "*") {
            state = "comment"
            rest = substr(rest, 2)
          }
        }
      }
    }
    function after_quote(s, q,    i, c) {
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c == "\\") i++
        else if (c == q) return substr(s, i + 1)
      }
      return ""
    }
  ' "$@"
}

# read_tree_tests NAME...: fill tree_test with each Go test that a `_test.go` file the current
# directory's repository tracks, outside any `testdata` directory, declares in the working copy
# (go_test_decls), reading only the files that have a line beginning `func <NAME>(` for a NAME. A
# failed read (as outside a repository) exits 2.
read_tree_tests() {
  local names out name rc
  local -a files=()
  printf -v names '%s|' "$@"
  mapfile -d '' -t files < <(git grep --no-color --no-full-name -l -z \
    -E "^func[[:space:]]+(${names%|})[[:space:]]*\\(" \
    -- ':(top)*_test.go' ':(top,exclude,glob)**/testdata/**')
  wait "$!"
  rc=$?
  [ "$rc" -le 1 ] || die_read "git grep for the Go tests of the repository at $PWD failed (exit $rc)"
  [ "${#files[@]}" -gt 0 ] || return 0
  out=$(go_test_decls "${files[@]/#/./}" 2>&1) ||
    die_read "awk could not read the Go tests of the repository at $PWD: $out"
  while IFS= read -r name; do
    [ -z "$name" ] || tree_test[$name]=1
  done <<<"$out"
}

evidence_tests "$(jq -r '.[] | .evidence // ""' <<<"$table_json")"
[ "${#TESTS[@]}" -eq 0 ] || read_tree_tests "${TESTS[@]}"

# ---- per-id checks --------------------------------------------------------------------------

# row_problems ID: append the faults of the single row of ID to the global problems array (none
# means the row is good).
row_problems() {
  local idx=${row_index[$1]} answer evidence parent rejected_by holder name flat
  local pending_re='(^|[^A-Za-z0-9_])PENDING([^A-Za-z0-9_]|$)'
  local comment_re='^dispatch://[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*/comment/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  local json_plain_re='^"([^"\\]*)"$'
  answer=$(jq -r ".[$idx].answer // \"\"" <<<"$table_json")
  evidence=$(jq -r ".[$idx].evidence // \"\"" <<<"$table_json")
  parent=$(jq -r ".[$idx].parent_answer // \"\"" <<<"$table_json")
  rejected_by=$(jq -r ".[$idx].rejected_by // \"\"" <<<"$table_json")
  if [[ $answer$'\n'$evidence =~ $pending_re ]]; then
    flat=${evidence//$'\n'/ }
    problems+=("pending: ${flat:0:80}")
  fi
  [ -n "${answer//[[:space:]]/}" ] || problems+=("answer is empty")
  [ -n "${evidence//[[:space:]]/}" ] || problems+=("evidence is empty")
  evidence_tests "$evidence"
  for name in "${TESTS[@]}"; do
    [ -n "${tree_test[$name]+set}" ] || problems+=("evidence names $name, which no test of the tree declares")
  done
  case ${answer,,}$'\n'${parent,,} in
    reject* | *$'\n'reject*)
      if [ -z "${rejected_by//[[:space:]]/}" ]; then
        problems+=("rejected answer has no rejected_by")
      elif ! [[ $rejected_by =~ $comment_re ]]; then
        problems+=("rejected_by is not a dispatch://<KEY>/comment/<uuid> link: $rejected_by")
      fi
      ;;
  esac
  if ! "$read_proposals" && [ "$(jq ".[$idx] | has(\"holders\")" <<<"$table_json")" = false ]; then
    return 0
  fi
  if [ "$(jq ".[$idx].holders | type == \"array\" and all(.[]; type == \"string\")" <<<"$table_json")" != true ]; then
    problems+=("holders is not an array of strings: $(jq -c ".[$idx].holders" <<<"$table_json")")
    return 0
  fi
  while IFS= read -r holder; do
    if [[ $holder =~ $json_plain_re ]]; then
      check_holder "${BASH_REMATCH[1]}"
    else
      REASON="holder $holder is of no known form"
    fi
    [ -z "$REASON" ] || problems+=("$REASON")
  done < <(jq -c ".[$idx].holders[]" <<<"$table_json")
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
