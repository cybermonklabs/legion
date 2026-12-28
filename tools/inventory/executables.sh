#!/usr/bin/env bash
# The file Bazel runs for each test target, asked of the configured graph.
#
# A rule declares that file in its implementation, so no `bazel query` answer holds it: only the
# configured graph does, and only with the flags of the run it serves, since another configuration
# can build another file. One query over every test target of this repository ran Bazel out of
# heap (run 20261226T221333Z-7dc547fd6413-5823, exit 33 after 369 s; again in batches of 300, run
# 20261226T223923Z-035b564bcc12-d510, where 2 of 15 batches ended in java.lang.OutOfMemoryError),
# so the targets are asked for in batches, and a batch Bazel refuses is split in half and asked
# again, down to one target. Only a target whose own query fails stays unanswered, and this names
# it. The batch below is therefore a speed knob and not a correctness one: the split answers
# whatever heap the machine gives Bazel, so no number here is a number of one machine.
set -euo pipefail

BATCH=300
EXECUTABLE_OF='str(target.label) + "\t" + (target.files_to_run.executable.short_path if target.files_to_run and target.files_to_run.executable else "")'

usage() {
  cat >&2 <<'TXT'
usage: tools/inventory/executables.sh --out <file> [--unknown <file>] [--log <file>]
                                      [--flag <bazel flag>]... [--labels <file>]
                                      <public test label>...
TXT
  exit 64
}

out=''
unknown=/dev/stderr
log=/dev/stderr
flags=()
labels=()
while (( $# > 0 )); do
  case $1 in
    --out) [[ $# -ge 2 ]] || usage; out=$2; shift 2 ;;
    --out=*) out=${1#*=}; shift ;;
    --unknown) [[ $# -ge 2 ]] || usage; unknown=$2; shift 2 ;;
    --unknown=*) unknown=${1#*=}; shift ;;
    --log) [[ $# -ge 2 ]] || usage; log=$2; shift 2 ;;
    --log=*) log=${1#*=}; shift ;;
    --flag) [[ $# -ge 2 ]] || usage; flags+=("$2"); shift 2 ;;
    --flag=*) flags+=("${1#*=}"); shift ;;
    --labels) [[ $# -ge 2 ]] || usage; mapfile -t -O "${#labels[@]}" labels < "$2"; shift 2 ;;
    --labels=*) mapfile -t -O "${#labels[@]}" labels < "${1#*=}"; shift ;;
    --) shift; labels+=("$@"); break ;;
    -*) usage ;;
    *) labels+=("$1"); shift ;;
  esac
done
[[ -n $out ]] || usage
(( ${#labels[@]} > 0 )) || usage

bazel=${BAZEL:-bazel}
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

refused=0

# The rows of one batch, or, where Bazel refuses the batch, the rows of each half of it. A batch
# of one target that Bazel refuses is named here and nowhere else: a reader of the answer below
# sees the targets it holds, never the targets it is missing.
ask() {
  local status=0 half
  printf 'set(%s)\n' "$*" > "$scratch/query"
  "$bazel" cquery "${flags[@]+"${flags[@]}"}" --output=starlark \
    "--starlark:expr=$EXECUTABLE_OF" "--query_file=$scratch/query" \
    > "$scratch/rows" 2>> "$log" || status=$?
  if (( status == 0 )); then
    cat "$scratch/rows" >> "$out"
    return 0
  fi
  if (( $# == 1 )); then
    refused=$(( refused + 1 ))
    printf '%s\n' "bazel cquery of $1 exited $status, as $log says: nothing names the file Bazel runs for it, so a report Bazel writes for it is UNKNOWN" >> "$unknown"
    return 0
  fi
  half=$(( $# / 2 ))
  ask "${@:1:half}"
  ask "${@:half + 1}"
}

: > "$out"
batch=()
for label in "${labels[@]}"; do
  batch+=("$label")
  if (( ${#batch[@]} == BATCH )); then
    ask "${batch[@]}"
    batch=()
  fi
done
(( ${#batch[@]} == 0 )) || ask "${batch[@]}"

echo "executables.sh: $(wc -l < "$out") rows for ${#labels[@]} targets, $refused refused" >&2
(( refused == 0 )) || exit 2
