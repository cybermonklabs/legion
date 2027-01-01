#!/usr/bin/env bash
set -euo pipefail

command=$(< "$1")
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/scratch-command.XXXXXX")
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
root=$work/root
scratch=out/pkg/carried.tar.tmp
mkdir -p "$root/out/pkg" "$work/inherited" "$work/seen"
cat > "$root/program" << 'PROGRAM'
#!/usr/bin/env bash
printf '%s\n' "$TMPDIR" > "$1/tmpdir"
ls -A "$TMPDIR" > "$1/found"
mkdir -p "$TMPDIR/output-base/external/locked"
: > "$TMPDIR/output-base/external/locked/file"
chmod 0555 "$TMPDIR/output-base/external/locked" "$TMPDIR/output-base/external"
exit "$2"
PROGRAM
chmod +x "$root/program"

failed=0
check() {
  if [ "$2" != "$3" ]; then
    printf '%s: got %q, want %q\n' "$1" "$2" "$3" >&2
    failed=1
  fi
}

run() {
  local name=$1 want=$2 got=0
  rm -f "$work/seen/tmpdir" "$work/seen/found"
  (cd "$root" && TMPDIR=$work/inherited bash -c "$command" "" "$scratch" program "$work/seen" "$want") || got=$?
  check "$name: exit status" "$got" "$want"
  check "$name: the program's TMPDIR" "$(cat "$work/seen/tmpdir" 2> /dev/null)" "$root/$scratch"
  check "$name: what the program found in its TMPDIR" "$(cat "$work/seen/found" 2> /dev/null)" ""
  check "$name: the action's TMPDIR after the program" "$(test -e "$root/$scratch" && echo present || echo gone)" gone
  check "$name: the inherited TMPDIR" "$(ls -A "$work/inherited")" ""
}

run "a program that passes" 0
run "a program that fails" 7

mkdir -p "$root/$scratch/TestLeft123/001/output-base/external/locked"
: > "$root/$scratch/TestLeft123/001/output-base/external/locked/file"
chmod 0555 "$root/$scratch/TestLeft123/001/output-base/external/locked" "$root/$scratch/TestLeft123/001/output-base/external"
run "a run after a killed run" 0

exit "$failed"
