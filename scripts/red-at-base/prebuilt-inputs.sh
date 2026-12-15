#!/usr/bin/env bash
# prebuilt-inputs.sh: the staging of an e2e line's prebuilt inputs. scripts/red-at-base.sh sources
# it and calls stage_prebuilt_inputs for an e2e line when LEGION_E2E_PREBUILT_INPUTS is set and not
# empty; that script's header, under "What a run reads", says what the staging does and why. It
# reads red-at-base.sh's variables tmp, repo, base_commit, wt and wt_real and its functions
# parent_directory and inside, and LEGION_E2E_PREBUILT_INPUTS and LEGION_E2E_PREBUILT_FIXTURE_REF
# from the environment. It sets prebuilt_dir, which red-at-base.sh removes as each line ends;
# prebuilt_environment; and result, the line's verdict as red-at-base.sh reads it.
#
# prebuilt_dir: the tool's own directory for an e2e line with prebuilt inputs: the copy of the
# record that the line's script reads, outside the worktree, and the lists the copies are checked
# with. It is removed as the line ends.
readonly prebuilt_dir="${tmp}/prebuilt"
# The words a line's script runs with beside the tool's own: the copy of the record, for a line
# whose prebuilt inputs are staged, and none for any other line.
prebuilt_environment=()

# prebuilt_refusal <why>: result set to NO-TEST, and the why on stderr: the line's prebuilt inputs
# are refused, nothing more is staged, and its script does not run.
prebuilt_refusal() {
  result="NO-TEST"$'\t'"prebuilt inputs: $1"
  echo "   prebuilt inputs: $1" >&2
}

# stage_prebuilt_inputs <file>...: for an e2e line with LEGION_E2E_PREBUILT_INPUTS set and not
# empty, in place of the mirror, each untracked ignored file and directory of the installed
# checkout the record names, copied into the worktree, and a copy of the record that names the
# worktree, in prebuilt_environment; or result set to NO-TEST at the first refusal
# (red-at-base.sh's header, "What a run reads"). The files given are the line's own, which no copy
# may replace.
stage_prebuilt_inputs() {
  local given=$LEGION_E2E_PREBUILT_INPUTS fixture_ref=${LEGION_E2E_PREBUILT_FIXTURE_REF:-}
  local derived="${prebuilt_dir}/inputs.json"
  local record fixture_commit revision dependencies_path dependencies_digest origin origin_head
  local tmp_real entry holder file at record_digest derived_digest
  local -a entries=() staged=() links=() texts=() resolved=()
  if ! command -v jq >/dev/null; then
    prebuilt_refusal 'jq is not on PATH, and the tool reads the record with it'
    return 0
  fi
  # The record: one JSON object of schema 1, of the fixture commit the caller names and of the base.
  if ! record="$(realpath -e -- "$given" 2>/dev/null)" || [[ ! -f $record ]]; then
    prebuilt_refusal "LEGION_E2E_PREBUILT_INPUTS names $given, which is no file"
    return 0
  fi
  if ! jq -e -s 'length == 1 and (.[0] | type == "object" and .schema == 1)' "$record" >/dev/null 2>&1; then
    prebuilt_refusal "$record is no JSON record of schema 1"
    return 0
  fi
  if [[ -z $fixture_ref ]]; then
    prebuilt_refusal 'LEGION_E2E_PREBUILT_FIXTURE_REF is empty, and it names the fixture commit the record must name'
    return 0
  fi
  if [[ $fixture_ref == -* ]] ||
    ! fixture_commit="$(git -C "$repo" rev-parse --verify --quiet "${fixture_ref}^{commit}")"; then
    prebuilt_refusal "LEGION_E2E_PREBUILT_FIXTURE_REF $fixture_ref names no commit of this checkout"
    return 0
  fi
  revision="$(jq -r '.fixture_revision' "$record" 2>/dev/null)" || revision=''
  if [[ $revision != "$fixture_commit" ]]; then
    prebuilt_refusal "the record's fixture_revision $revision is not $fixture_commit, the commit LEGION_E2E_PREBUILT_FIXTURE_REF ($fixture_ref) names"
    return 0
  fi
  revision="$(jq -r '.production_revision' "$record" 2>/dev/null)" || revision=''
  if [[ $revision != "$base_commit" ]]; then
    prebuilt_refusal "the record's production_revision $revision is not the base $base_commit: it is the record of another arm"
    return 0
  fi
  if ! dependencies_path="$(jq -er '.outputs.dependencies.path | strings | select(startswith("/"))' "$record" 2>/dev/null)"; then
    prebuilt_refusal "the record's outputs.dependencies.path is no absolute path"
    return 0
  fi
  dependencies_digest="$(jq -er '.outputs.dependencies.sha256 | strings' "$record" 2>/dev/null)" || dependencies_digest=''
  if [[ ! $dependencies_digest =~ ^[0-9a-f]{64}$ ]]; then
    prebuilt_refusal "the record's outputs.dependencies.sha256 '$dependencies_digest' is no sha256 of 64 lower-case hex digits"
    return 0
  fi
  # The installed checkout the record names: a directory of the base's install, apart from the
  # tool's own directory.
  if ! origin="$(realpath -e -- "$dependencies_path" 2>/dev/null)" || [[ ! -d $origin ]]; then
    prebuilt_refusal "the record's outputs.dependencies.path $dependencies_path is no directory"
    return 0
  fi
  if [[ ! -d ${origin}/node_modules ]]; then
    prebuilt_refusal "the installed checkout $origin holds no node_modules directory"
    return 0
  fi
  if [[ $origin == "$wt_real" ]]; then
    prebuilt_refusal "the installed checkout $origin is the worktree of this line itself"
    return 0
  fi
  tmp_real="$(realpath -e -- "$tmp")" || tmp_real=$tmp
  if [[ $origin == "$tmp_real" || $origin == "$tmp_real"/* ]]; then
    prebuilt_refusal "the installed checkout $origin lies in the tool's own directory $tmp_real"
    return 0
  fi
  origin_head="$(git -C "$origin" rev-parse --verify --quiet HEAD 2>/dev/null)" || origin_head=''
  if [[ $origin_head != "$base_commit" ]]; then
    prebuilt_refusal "the installed checkout $origin is at ${origin_head:-no commit}, not the base $base_commit: its install is another arm's"
    return 0
  fi
  # Its untracked files and directories that the repository's own ignore rules ignore: what its
  # install wrote, its node_modules trees and the files it generates among them, which the
  # dependencies digest holds with the rest of the checkout. A directory git lists whole is one
  # entry. A .git or .jj at the top is none, since the digest leaves both out. Each entry goes where
  # the worktree holds its parent directory and nothing at its path.
  if ! mkdir -p -- "$prebuilt_dir" ||
    ! (git -c core.excludesFile=/dev/null -C "$origin" ls-files -z --others --ignored --exclude-standard --directory |
      LC_ALL=C sort -z) >"${prebuilt_dir}/ignored"; then
    prebuilt_refusal "git could not list the untracked ignored files of $origin"
    return 0
  fi
  mapfile -d '' -t entries <"${prebuilt_dir}/ignored"
  for entry in "${entries[@]}"; do
    entry=${entry%/}
    case $entry in
    .git | .git/* | .jj | .jj/*) continue ;;
    esac
    if [[ ! -d ${wt}/$(parent_directory "$entry") ]]; then
      prebuilt_refusal "the worktree has no directory $(parent_directory "$entry") for $entry, an ignored entry of $origin"
      return 0
    fi
    if [[ -e ${wt}/${entry} || -L ${wt}/${entry} ]]; then
      holder='a tracked file of the base'
      [[ -L ${wt}/${entry} || ! -d ${wt}/${entry} ]] || holder='a directory of the base'
      for file in "$@"; do
        if [[ $file == "$entry" ]]; then
          holder='a file the line copied'
          break
        elif [[ $file == "$entry"/* ]]; then
          holder="the directory of $file, a file the line copied"
          break
        fi
      done
      prebuilt_refusal "the staged path $entry, an ignored entry of $origin, would replace $holder"
      return 0
    fi
    if ! inside "${wt}/${entry}"; then
      prebuilt_refusal "$entry leads out of the worktree of the base, through a symlink of the base"
      return 0
    fi
    staged+=("$entry")
  done
  if ((${#staged[@]} == 0)); then
    prebuilt_refusal "git lists no untracked ignored file in $origin"
    return 0
  fi
  # Each entry, copied as files of its own: links stay links with their text, and modes and the
  # hard links within a copy are kept. Nothing is linked to the installed checkout.
  for entry in "${staged[@]}"; do
    if ! cp -a -- "${origin}/${entry}" "${wt}/${entry}"; then
      prebuilt_refusal "cp -a could not copy ${origin}/${entry} into the worktree"
      return 0
    fi
    echo "   prebuilt inputs: copied $entry from $origin" >&2
  done
  # The link rule: each link of the copies, an entry that is a link among them, holds a relative
  # target that resolves in the worktree. The links are resolved in one batch, since a store holds
  # many.
  if ! (cd -- "$wt" && find "${staged[@]/#/./}" -type l -printf '%p\0%l\0') >"${prebuilt_dir}/links"; then
    prebuilt_refusal "find could not list the links of the entries copied into the worktree"
    return 0
  fi
  mapfile -d '' -t entries <"${prebuilt_dir}/links"
  for ((at = 0; at + 1 < ${#entries[@]}; at += 2)); do
    links+=("${entries[at]}")
    texts+=("${entries[at + 1]}")
  done
  if ((${#links[@]} > 0)); then
    if ! (cd -- "$wt" && printf '%s\0' "${links[@]}" | xargs -0 realpath -m -z --) >"${prebuilt_dir}/resolved"; then
      prebuilt_refusal "realpath could not resolve each link of the entries copied into the worktree"
      return 0
    fi
    mapfile -d '' -t resolved <"${prebuilt_dir}/resolved"
  fi
  if ((${#resolved[@]} != ${#links[@]})); then
    prebuilt_refusal "realpath resolved ${#resolved[@]} of the ${#links[@]} links of the entries copied into the worktree"
    return 0
  fi
  for ((at = 0; at < ${#links[@]}; at++)); do
    if [[ ${texts[at]} == /* ]]; then
      prebuilt_refusal "the link ${links[at]#./} of the copies holds an absolute target, ${texts[at]}"
      return 0
    fi
    if [[ ${resolved[at]} != "$wt_real" && ${resolved[at]} != "$wt_real"/* ]]; then
      prebuilt_refusal "the link ${links[at]#./} of the copies, to ${texts[at]}, leads out of the worktree to ${resolved[at]}"
      return 0
    fi
  done
  # The copy of the record the script reads: outputs.dependencies.path is the worktree, and all
  # else is the record's own, with no field added.
  if ! jq --arg path "$wt_real" '.outputs.dependencies.path = $path' "$record" >"$derived" 2>/dev/null ||
    ! jq -e -n --slurpfile original "$record" --slurpfile derived "$derived" --arg path "$wt_real" '
      ($derived | length) == 1 and $derived[0].outputs.dependencies.path == $path and
      ($original[0] | del(.outputs.dependencies.path)) == ($derived[0] | del(.outputs.dependencies.path))' \
      >/dev/null 2>&1; then
    prebuilt_refusal "the copy of the record differs from the record in more than outputs.dependencies.path"
    return 0
  fi
  if ! record_digest="$(sha256sum <"$record")" || ! derived_digest="$(sha256sum <"$derived")"; then
    prebuilt_refusal "sha256sum could not read the record or its copy"
    return 0
  fi
  {
    echo "   prebuilt inputs: the record $record, sha256 ${record_digest%% *}"
    echo "   prebuilt inputs: its copy for this line $derived, sha256 ${derived_digest%% *}"
    echo "   prebuilt inputs: the installed checkout $origin, staged at the worktree $wt_real"
    echo "   prebuilt inputs: the recorded dependencies sha256 $dependencies_digest"
    echo "   prebuilt inputs: ignored entries staged, ${#staged[@]}: ${staged[*]}"
  } >&2
  prebuilt_environment=("LEGION_E2E_PREBUILT_INPUTS=$derived")
}
