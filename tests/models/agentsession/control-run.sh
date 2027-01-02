#!/usr/bin/env bash
set -euo pipefail

usage='usage: control-run.sh proof <part> <models binary> | summary-drifts'
model=tests/models/agentsession
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the test must provide an output directory}
[[ $PWD == "${LEGION_TEST_CHECKOUT:?apply controls only in a private checkout}" ]]
export LC_ALL=C NO_COLOR=1 FORCE_COLOR=0
# apply_patch PATCH applies PATCH as proof-controls-applies.sh checked it: to copies of the model
# files it names, outside any git repository, with whitespace matched exactly, so neither git's
# settings nor the checkout's attributes (such as `text` or core.autocrlf) can change where a hunk
# lands. PATCH may name only regular model files, reached through real directories, before anything
# is copied. Each result replaces its file by a rename, as git does, so a hard link to the file keeps
# its content, and all results are staged before the first rename. The first original of each file is
# kept, and restore_files, which also runs on exit, puts it back the same way: the check places PATCH
# only going forward, and a reverse apply could match another module.
tmp=${TEST_TMPDIR:-${TMPDIR:-/tmp}}
saved=$(mktemp -d "$tmp/control-saved.XXXXXXXX")
saved_files=()
staged=()
refuse() {
  printf 'control: %s\n' "$1" >&2
  exit 1
}
apply_patch() {
  local work file dir files=()
  dir=.
  for file in ${model//\// }; do
    dir=$dir/$file
    [[ -d $dir && ! -L $dir ]] || refuse "$dir is not a directory"
  done
  while IFS=$'\t' read -r _ _ file; do
    [[ $file == "$model"/* && ${file#"$model"/} =~ ^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.qnt$ ]] ||
      refuse "$1 names $file, which is not a model file"
    [[ -f $file && ! -L $file ]] || refuse "$1 patches $file, which is not a regular file"
    files+=("$file")
  done < <(git apply --numstat -- "$1")
  (( ${#files[@]} > 0 )) || refuse "$1 names no file"
  work=$(mktemp -d "$tmp/control-apply.XXXXXXXX")
  mkdir -p -- "$work/$model" "$saved/$model"
  for file in "${files[@]}"; do
    cp -p -- "$file" "$work/$file"
    if [[ ! -e $saved/$file ]]; then
      cp -p -- "$file" "$saved/$file"
      saved_files+=("$file")
    fi
  done
  GIT_CEILING_DIRECTORIES=${work%/*} git -C "$work" -c apply.ignoreWhitespace=no -c apply.whitespace=nowarn \
    apply -- "$PWD/$1"
  replace "$work" "${files[@]}"
}
# replace FROM FILE... stages FROM/FILE beside each FILE, then renames each over its FILE.
replace() {
  local from=$1 file
  shift
  for file in "$@"; do
    staged+=("$file.control-run")
    cp -p -- "$from/$file" "$file.control-run"
  done
  for file in "$@"; do
    mv -f -- "$file.control-run" "$file"
  done
  staged=()
}
restore_files() {
  (( ${#saved_files[@]} == 0 )) || replace "$saved" "${saved_files[@]}"
}
cleanup() {
  local status=$? file
  for file in "${staged[@]}"; do
    rm -f -- "$file"
  done
  staged=()
  restore_files || status=1
  exit "$status"
}
trap cleanup EXIT

case ${1:-} in
  proof)
    [[ $# -eq 3 && $2 =~ ^inductive-[a-z-]+$ ]] || { echo "$usage" >&2; exit 2; }
    part=$2
    models=$3
    entry=$(jq -ce '[.models[] | select(.id == "agentsession")] | if length == 1 then .[0].depths.ci else error("expected one agentsession CI plan") end' tests/models/manifest.json)
    invariant=$(jq -er '.inductive.invariant | strings | select(length > 0)' <<<"$entry")
    leg=$(jq -ce --arg part "$part" '[.legs[] | select(.name == $part and .part == "inductive")] | if length == 1 then .[0] else error("expected one inductive leg") end' <<<"$entry")
    obligation=$(jq -er .obligation <<<"$leg")
    case $obligation in
      preserve) reason="$(jq -er '.step | strings | select(length > 0)' <<<"$leg") preserves $invariant" ;;
      implies) reason="implication from $invariant to $part's holds" ;;
      *) printf 'control %s: unsupported obligation %s\n' "$part" "$obligation" >&2; exit 2 ;;
    esac

    apply_patch "$model/proof-controls/$part.patch"
    log=$out/$part.log
    rc=0
    bash tests/models/matrix-leg.sh part "$models" "agentsession/$part" >"$log" 2>&1 || rc=$?
    counterexample=$out/inductive-agentsession-$part.out
    mapfile -t verdicts < <(grep -E '^(PASS|FAIL|NOTRUN|NORESULT) ' "$log")
    expected="FAIL agentsession inductive: refuted: $reason"
    if [[ $rc == 1 && ${#verdicts[@]} == 1 && ${verdicts[0]} == "$expected; output: "* ]] &&
       grep -Fxq 'error: found a counterexample' "$counterexample" &&
       grep -Fxq '[State 0]' "$counterexample" &&
       { [[ $obligation != preserve ]] || grep -Fxq '[State 1]' "$counterexample"; }; then
      printf 'control %s: caught: %s\n' "$part" "$reason"
    else
      cat "$log" >&2
      printf 'control %s: expected only a completed counterexample for %s (models exit %d)\n' "$part" "$reason" "$rc" >&2
      exit 1
    fi
    ;;
  summary-drifts)
    [[ $# -eq 1 ]] || { echo "$usage" >&2; exit 2; }
    simulation=("${QUINT:?the test must provide pinned Quint}" run "$model/agentsession.qnt" --main=agentsession --invariant=Agrees
      --seed=0x51a7 --max-samples=100 --max-steps=60 --n-threads=1 --backend=rust)
    log=$out/summary-drifts.log
    apply_patch "$model/faults/summary-drifts.patch"
    rc=0
    "${simulation[@]}" --step=summaryWitness >"$log" 2>&1 || rc=$?
    mapfile -t violated < <(sed -nE 's/^[[:space:]]*❌ (.*)$/\1/p' "$log")
    if [[ $rc != 1 || ${#violated[@]} != 1 || ${violated[0]} != Agrees ]] ||
       ! grep -Eq '^\[violation\] Found an issue\b' "$log" ||
       ! grep -Fxq '[State 1]' "$log" ||
       ! grep -Fxq 'error: Invariant violated' "$log"; then
      cat "$log" >&2
      printf 'control summary-drifts: expected only an Agrees counterexample (Quint exit %d)\n' "$rc" >&2
      exit 1
    fi

    restore_files
    clean=$out/summary-drifts.clean.log
    rc=0
    "${simulation[@]}" >"$clean" 2>&1 || rc=$?
    if [[ $rc != 0 ]] || ! grep -Eq '^\[ok\] No violation found\b' "$clean" ||
       ! grep -Fxq 'Checked invariants: Agrees' "$clean" ||
       ! grep -Eq '^Trace length statistics: max=[1-9][0-9]*,' "$clean"; then
      cat "$clean" >&2
      printf 'control summary-drifts: clean Agrees simulation did not complete (Quint exit %d)\n' "$rc" >&2
      exit 1
    fi
    printf 'control summary-drifts: caught: Agrees violated, clean run completed\n'
    ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
