# shellcheck shell=bash
# Sourced by run-writers.sh and run-readers.sh. copy_in puts one probe file into the scratch copy,
# and the EXIT trap removes each file copy_in put there and each directory it made, so a run
# leaves the copy as it found it, whether it passes, fails or is interrupted. copy_in refuses a
# path that already exists: that file is another run's, or one a killed run left behind, and this
# run must neither overwrite it nor remove it.

copied=()
made=()

# copy_in <file> <absolute path in the copy>
copy_in() {
  local dir=${2%/*} missing=() d
  if [ -e "$2" ]; then
    echo "$2 already exists: another run's, or left by a run that was killed; remove it first" >&2
    return 1
  fi
  while [ -n "$dir" ] && [ ! -e "$dir" ]; do
    missing=("$dir" ${missing[@]+"${missing[@]}"})
    dir=${dir%/*}
  done
  for d in ${missing[@]+"${missing[@]}"}; do
    mkdir -- "$d" || return 1
    made=("$d" ${made[@]+"${made[@]}"})
  done
  copied+=("$2")
  cp -- "$1" "$2"
}

remove_copied() {
  local f d
  for f in ${copied[@]+"${copied[@]}"}; do
    rm -f -- "$f"
  done
  for d in ${made[@]+"${made[@]}"}; do
    rmdir -- "$d"
  done
}

trap remove_copied EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
