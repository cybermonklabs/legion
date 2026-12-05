# shellcheck shell=bash
# The variables this file reads (workdir, id, ref, number, at) are its caller's, and those it sets
# for its caller (cut_how, cut_hidden, cut_unverified, cut_none, refused_code) are read there.
# shellcheck disable=SC2154,SC2034
# How packages/envoy/scripts/ask-repeat-scan-cost.sh and packages/envoy/scripts/ask-repeat-replay.sh
# check an item's node and cut a document version before either reads a word of it, so the
# decisions scan and the replay's export cut a version the same way (dispatch://INFRA-7188, plan
# Step 5). Its Python half is dispatch_blocks.py beside it.
#
# Sourced, never run. The caller sources lib/dispatch-export.sh first and has called
# dispatch_export_open (get, uri, workdir), and defines `fail MESSAGE`, which ends the run. Only
# GET requests are made here, one at a time.
#
# A node is read through GET /api/v1/references?to=, which applies the item rule (refs.VisibleKind)
# and answers 404 for a node the token may not read. A version's blocks are those the block index's
# record of that version establishes (GET /api/v1/artifacts/{id}/text?as_of=<the version's
# time>&blocks=true), each distinct id read through GET /api/v1/references?to=<document>#b-<block>@v<n>,
# which answers 404 `no block` for a block the item rule hides and a 404 of its own, `has no record of
# its blocks`, for a version the block index never recorded. Where the version has no record, the id
# is read at another version that holds it (GET /api/v1/artifacts/{id}/versions/{n}?blocks=true names
# the typed blocks a version holds) and that the index recorded, newest first; an id no recorded
# version holds is unverified. A block is withheld where its id is hidden or unverified, or where no
# id is established for it and its text is the text of no block whose established id is visible, in
# that version, in another version or in the live document. A version from which nothing is withheld
# is kept as stored; one from which something is withheld is kept as the text route renders it with
# each withheld block cut out, and a withheld heading cut out with every block under it to the next
# heading of its level or higher, as the view's walk cuts a section.
#
# The document being read is named by four variables the caller sets before blocks_document: id
# (its artifact id), ref (its dispatch:// reference, without a block), number and at (the version
# being cut and its time, the later of the version's and the document's), and the file
# "$workdir/others.tsv", each other version of the document that holds markdown as "<number>\t<at>",
# newest first.

blocks_lib_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly blocks_lib_dir

# blocks runs the Python half.
blocks() { python3 "${blocks_lib_dir}/dispatch_blocks.py" "$@"; }

# node_visible REF [ENCODED_REF]: 0 where the token may read the node, 4 for a 404 (hidden or
# gone); any other answer stops the run. The export's event index already escaped some refs.
node_visible() {
  local status=0
  get "/references?to=${2:-$(uri "$1")}" >/dev/null 2>"$workdir/get.err" || status=$?
  case $status in
    0 | 4) return "$status" ;;
    *) cat "$workdir/get.err" >&2; fail "reading the node of $1 failed" ;;
  esac
}

# probe REF: what the block reference REF answers: visible (the route reads it), unrecorded (404:
# the version it is pinned to has no record of its blocks) or absent (404 `no block`: a block the
# item rule hides, or one the version does not hold). A failed read stops the run; a caller that
# assigns what it prints adds `|| exit 1` where it runs in a subshell of its own.
probe() {
  local status=0
  get "/references?to=$(uri "$1")" >/dev/null 2>"$workdir/get.err" || status=$?
  case $status in
    0) printf 'visible' ;;
    4)
      if jq -e '(.error // "") | contains("has no record of its blocks")' "$workdir/body" >/dev/null 2>&1; then
        printf 'unrecorded'
      else
        printf 'absent'
      fi
      ;;
    *) cat "$workdir/get.err" >&2; fail "reading the block $1 failed" ;;
  esac
}

# holds NUMBER BLOCK: whether version NUMBER of the document being read holds the typed block
# BLOCK, as its own text names it (the version read with ?blocks=true lists a version's typed
# blocks, the only blocks whose id a version's text names).
holds() {
  get "/artifacts/$(uri "$id")/versions/$1?blocks=true" >"$workdir/held.json" ||
    fail "reading version $1 of $ref failed"
  jq -e --arg block "$2" 'any(.blocks[]?; .id == $block)' "$workdir/held.json" >/dev/null
}

# blocks_document starts the reading of one document: the states of its block ids, which belong to
# each block's node and not to the version it is read at, are read once for the whole document.
blocks_document() {
  : >"$workdir/states.cache"
}

# block_state BLOCK: visible, hidden or unverified, for the id BLOCK the record of version $number
# establishes. The id is read at version $number where the block index recorded it: there a 404 `no
# block` is a block the item rule hides, since the record established the id. Where that version
# has no record of its blocks (only a typed block, whose id its own text names, then has an id),
# the id is read at another version that holds it and that the index recorded, newest first
# ($workdir/others.tsv), and with none it is unverified. Every version of the document is tried
# whichever is read first, so the answer is the id's own and is read once per document
# (blocks_document). Its caller assigns what it prints, so a failed read stops the run.
block_state() {
  local encoded state probed other _
  state="$(awk -F'\t' -v block="$1" '$1 == block { print $2; exit }' "$workdir/states.cache")"
  if [[ -n "$state" ]]; then
    printf '%s' "$state"
    return
  fi
  encoded="$(block_id_ref "$1")" || exit 1
  state="$(probe "$ref#b-$encoded@v$number")" || exit 1
  case $state in
    visible) state=visible ;;
    absent) state=hidden ;;
    *)
      state=unverified
      while IFS=$'\t' read -r other _; do
        probed="$(probe "$ref#b-$encoded@v$other")" || exit 1
        case $probed in
          visible) state=visible; break ;;
          absent) if holds "$other" "$1"; then state=hidden; break; fi ;;
        esac
      done <"$workdir/others.tsv"
      ;;
  esac
  printf '%s\t%s\n' "$1" "$state" >>"$workdir/states.cache"
  printf '%s' "$state"
}

# add_visible_texts PIN: the texts of the blocks of $workdir/other.json, the live document or
# another version, whose established id is visible (read at PIN, "" for the live document or
# @v<n>) and whose text a block of the version being cut with no established id holds, added to
# $workdir/visible.hex, and $workdir/wanted.hex made again from them.
add_visible_texts() {
  local block state
  blocks candidates "$workdir/other.json" "$workdir/wanted.hex" >"$workdir/candidates"
  : >"$workdir/twins.ids"
  while read -r block; do
    [[ -n "$block" ]] || continue
    state="$(probe "$ref#b-$(block_id_ref "$block")$1")"
    [[ "$state" != visible ]] || printf '%s\n' "$block" >>"$workdir/twins.ids"
  done <"$workdir/candidates"
  blocks texts "$workdir/other.json" "$workdir/twins.ids" >>"$workdir/visible.hex"
  blocks wanted "$workdir/text.json" "$workdir/visible.hex" >"$workdir/wanted.hex"
}

# block_id_ref ID writes a block id as a reference writes it (text.EncodeBlockID): letters, digits
# and `-` as they are, every other byte %XX.
block_id_ref() {
  jq -rn --arg id "$1" '$id | explode | map(
    if (. >= 97 and . <= 122) or (. >= 65 and . <= 90) or (. >= 48 and . <= 57) or . == 45 then [.] | implode
    elif . < 128 then "%" + ("0123456789ABCDEF"[(. / 16 | floor):(. / 16 | floor) + 1]) + ("0123456789ABCDEF"[(. % 16):(. % 16) + 1])
    else [.] | implode | @uri end) | join("")'
}

# A schema refusal of a stored version gives no blocks. The HTTP status matters as well as the
# code: /api/v1 also uses DOC_SCHEMA for internal server errors.
get_version_text() {
  local path http_status
  path="/artifacts/$(uri "$id")/text?as_of=$(uri "$1")&blocks=true"
  if get "$path" http_status >"$2" 2>"$workdir/get.err"; then
    return 0
  fi
  if [[ "$http_status" == 409 ]] &&
    jq -e '.code == "DOC_SCHEMA" or .code == "DOC_NEWER_CONTENT"' "$workdir/body" >/dev/null 2>&1; then
    return 1
  fi
  cat "$workdir/get.err" >&2
  fail "reading GET $path failed"
}

# read_version_text writes version $number's blocks, as the text route answers them at $at, to
# $workdir/text.json and returns 0; where the route will not read that version (no parser of this
# build reads it) it returns 1 and sets refused_code to the code the route refused it with, and
# the version is withheld whole.
read_version_text() {
  refused_code=""
  if get_version_text "$at" "$workdir/text.json"; then
    return 0
  fi
  refused_code="$(jq -r '.code' "$workdir/body")"
  return 1
}

# stored_version OUT writes version $number of the document being read to OUT as stored, the bytes
# of the version read checked against its own digest (its sha256), and leaves that read in
# $workdir/version.json.
stored_version() {
  local sum
  get "/artifacts/$(uri "$id")/versions/$number" >"$workdir/version.json"
  jq -ej '.markdown | select(type == "string")' "$workdir/version.json" >"$1" ||
    fail "version $number of $ref does not hold a markdown string"
  sum="$(sha256sum <"$1")"
  [[ "${sum%% *}" == "$(jq -r .sha256 "$workdir/version.json")" ]] ||
    fail "version $number of $ref does not match its own sha256"
}

# cut_version OUT cuts version $number, whose blocks read_version_text wrote, into OUT, and sets
# cut_how (stored or cut), cut_hidden, cut_unverified and cut_none (the blocks withheld for each
# reason). The stored bytes are those stored_version reads: the text route's blocks index the
# rendering that route answered, which an older renderer's stored text can differ from in its
# blank lines, so they are applied to that rendering alone and the stored bytes are kept where
# nothing is withheld.
cut_version() {
  local block state other other_at live_path cut_result
  blocks ids "$workdir/text.json" >"$workdir/ids"
  : >"$workdir/states.tsv"
  while read -r block; do
    [[ -n "$block" ]] || continue
    state="$(block_state "$block")"
    printf '%s\t%s\n' "$block" "$state" >>"$workdir/states.tsv"
  done <"$workdir/ids"
  # The texts of the visible established blocks: of this version, then, while a block of it with
  # no established id has a text none of them holds, of the live document and of each other
  # version, newest first. A version the text route will not read gives none.
  awk -F'\t' '$2 == "visible" { print $1 }' "$workdir/states.tsv" >"$workdir/visible.ids"
  blocks texts "$workdir/text.json" "$workdir/visible.ids" >"$workdir/visible.hex"
  blocks wanted "$workdir/text.json" "$workdir/visible.hex" >"$workdir/wanted.hex"
  if [[ -s "$workdir/wanted.hex" ]]; then
    live_path="/artifacts/$(uri "$id")/text?blocks=true"
    get "$live_path" >"$workdir/other.json" || fail "reading GET $live_path failed"
    add_visible_texts ""
  fi
  while [[ -s "$workdir/wanted.hex" ]] && IFS=$'\t' read -r other other_at; do
    if get_version_text "$other_at" "$workdir/other.json"; then
      add_visible_texts "@v$other"
    fi
  done <"$workdir/others.tsv"
  stored_version "$workdir/stored.md"
  cut_result="$(blocks cut "$workdir/version.json" "$workdir/text.json" \
    "$workdir/states.tsv" "$workdir/visible.hex" "$1")"
  read -r cut_how cut_hidden cut_unverified cut_none <<<"$cut_result"
}
