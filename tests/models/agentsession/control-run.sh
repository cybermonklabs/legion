#!/usr/bin/env bash
set -euo pipefail

usage='usage: control-run.sh proof <part> <models binary> | typecheck <model file> | summary-drifts | summary-clean <seed>'
model=tests/models/agentsession
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the test must provide an output directory}
[[ $PWD == "${LEGION_TEST_CHECKOUT:?apply controls only in a private checkout}" ]]
export LC_ALL=C NO_COLOR=1 FORCE_COLOR=0
# apply_patch PATCH applies PATCH as proof-controls-applies.sh checked it: to private copies of the
# model files it names, with no inherited GIT_ variable, no git repository (a GIT_DIR under /dev/null,
# which cannot exist, wherever the copies are), no user or system git config, no attributes file and whitespace
# matched exactly, so neither git's settings nor the checkout's attributes can change where a hunk
# lands. PATCH may name only regular model files reached through real directories, checked before
# anything is copied. Every result is staged in a new file beside its target, then renamed over it,
# as git does, so a hard link keeps its content. The first original of each file is kept, and
# restore_files, which also runs on exit, puts it back the same way: the check places PATCH only
# going forward, and a reverse apply could match another module.
tmp=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
saved=$tmp/saved
saved_files=()
staged=()
refuse() {
  printf 'control: %s\n' "$1" >&2
  exit 1
}
git_apply() (
  unset "${!GIT_@}"
  GIT_DIR=/dev/null/no-git-repository GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c core.attributesFile=/dev/null \
    -c apply.ignoreWhitespace=no -c apply.whitespace=nowarn apply "$@"
)
# put FROM FILE... checks that each FILE is still a regular model file, copies each FROM/FILE to a new
# file beside FILE, then renames each over its FILE. It returns nonzero on the first failure; the
# caller removes whatever it staged.
put() {
  local from=$1 file stage stages=() i
  shift
  for file in "$@"; do
    model_file "$file" >&2 || return 1
  done
  for file in "$@"; do
    stage=$(mktemp "${file%/*}/.control-run.XXXXXXXX") || return 1
    staged+=("$stage")
    stages+=("$stage")
    cp -p -- "$from/$file" "$stage" || return 1
  done
  for i in "${!stages[@]}"; do
    mv -f -- "${stages[i]}" "${@:i+1:1}" || return 1
  done
  staged=()
}
# model_file FILE prints why FILE is not a regular model file reached through real directories, and
# fails, or succeeds silently. put checks it again, since a run between apply and restore could
# change what the path names.
model_file() {
  local dir=. part
  [[ $1 == "$model"/* && ${1#"$model"/} =~ ^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.qnt$ ]] || {
    printf '%s is not a model file\n' "$1"
    return 1
  }
  for part in ${model//\// }; do
    dir=$dir/$part
    [[ -d $dir && ! -L $dir ]] || {
      printf '%s is not a directory\n' "$dir"
      return 1
    }
  done
  [[ -f $1 && ! -L $1 ]] || {
    printf '%s is not a regular file\n' "$1"
    return 1
  }
}
patched_files() {
  local file why
  files=()
  while IFS=$'\t' read -r _ _ file; do
    why=$(model_file "$file") || refuse "$1: $why"
    files+=("$file")
  done < <(git_apply --numstat -- "$1")
  (( ${#files[@]} > 0 )) || refuse "$1 names no file"
}
apply_patch() {
  local work file files
  patched_files "$1"
  work=$(mktemp -d "$tmp/apply.XXXXXXXX")
  mkdir -p -- "$work/$model" "$saved/$model"
  for file in "${files[@]}"; do
    cp -p -- "$file" "$work/$file"
    if [[ ! -e $saved/$file ]]; then
      cp -p -- "$file" "$saved/$file"
      saved_files+=("$file")
    fi
  done
  (cd "$work" && git_apply -- "$OLDPWD/$1")
  put "$work" "${files[@]}" || refuse "could not replace the files $1 patches"
}
apply_to_copies() {
  local files
  patched_files "$2"
  mkdir -p -- "$1/$model"
  cp -p -- "$model"/*.qnt "$1/$model/"
  (cd "$1" && git_apply -- "$OLDPWD/$2")
}
restore_files() {
  (( ${#saved_files[@]} == 0 )) || put "$saved" "${saved_files[@]}"
}
remove_stages() {
  local stage
  for stage in "${staged[@]}"; do
    rm -rf -- "$stage" || :
  done
  staged=()
}
cleanup() {
  local status=$?
  remove_stages
  if ! restore_files; then
    remove_stages
    printf 'control: could not restore the model files; their originals are in %s\n' "$saved" >&2
    exit 1
  fi
  rm -rf -- "$tmp"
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
  typecheck)
    [[ $# -eq 2 && ( $2 == agentsession.qnt || $2 == agentsession_ind.qnt || $2 == agentsession_sim.qnt ) ]] || {
      echo "$usage" >&2
      exit 2
    }
    result=$out/$2.typecheck.json
    "${QUINT:?the test must provide pinned Quint}" typecheck "$model/$2" --out "$result"
    if ! jq -e '.stage == "typechecking" and (.modules | length > 0) and .types != null and (.errors | length == 0)' "$result" >/dev/null; then
      printf 'typecheck %s: Quint did not report complete types and effects\n' "$2" >&2
      exit 1
    fi
    printf 'typecheck %s: Quint checked types and effects\n' "$2"
    ;;
  summary-drifts|summary-clean)
    simulation=("${QUINT:?the test must provide pinned Quint}" run "$model/agentsession.qnt"
      --main=agentsession --invariant=Agrees --max-steps=60 --n-threads=1 --backend=rust)
    samples=25
    seed=0x51a7
    if [[ $1 == summary-drifts ]]; then
      [[ $# -eq 1 ]] || { echo "$usage" >&2; exit 2; }
      scratch=$(mktemp -d "$tmp/summary-drifts.XXXXXXXX")
      apply_to_copies "$scratch" "$model/faults/summary-drifts.patch"
      log=$out/summary-drifts.log
      (
        cd "$scratch"
        exec "${simulation[@]}" --seed="$seed" --max-samples=100 --step=summaryWitness
      ) >"$log" 2>&1 &
      mutated_pid=$!
    else
      [[ $# -eq 2 && $2 =~ ^0x[[:xdigit:]]+$ ]] || { echo "$usage" >&2; exit 2; }
      seed=$2
    fi

    clean=$out/summary-drifts.clean.log
    clean_rc=0
    "${simulation[@]}" --seed="$seed" --max-samples="$samples" --witnesses true >"$clean" 2>&1 || clean_rc=$?
    if [[ $1 == summary-drifts ]]; then
      rc=0
      wait "$mutated_pid" || rc=$?
      mapfile -t violated < <(sed -nE 's/^[[:space:]]*❌ (.*)$/\1/p' "$log")
      if [[ $rc != 1 || ${#violated[@]} != 1 || ${violated[0]} != Agrees ]] ||
         ! grep -Eq '^\[violation\] Found an issue\b' "$log" ||
         ! grep -Fxq '[State 1]' "$log" ||
         ! grep -Fxq 'error: Invariant violated' "$log"; then
        cat "$log" >&2
        printf 'control summary-drifts: expected only an Agrees counterexample (Quint exit %d)\n' "$rc" >&2
        exit 1
      fi
    fi

    if [[ $clean_rc != 0 ]] || ! grep -Eq '^\[ok\] No violation found\b' "$clean" ||
       ! grep -Fxq 'Checked invariants: Agrees' "$clean" ||
       ! grep -Eq '^Trace length statistics: max=[1-9][0-9]*,' "$clean" ||
       ! grep -Fq "true was observed in $samples trace(s) out of $samples explored" "$clean"; then
      cat "$clean" >&2
      printf 'control %s: clean Agrees simulation did not complete (Quint exit %d)\n' "$1" "$clean_rc" >&2
      exit 1
    fi
    if [[ $1 == summary-drifts ]]; then
      printf 'control summary-drifts: caught: Agrees violated, clean run completed\n'
    else
      printf 'control summary-clean: %d Agrees samples completed from %s\n' "$samples" "$seed"
    fi
    ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
