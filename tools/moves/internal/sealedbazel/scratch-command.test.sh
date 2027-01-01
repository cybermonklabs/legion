#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/scratch-command.XXXXXX")
trap 'chmod -R u+rwX "$work"; rm -rf "$work"' EXIT
root=$work/root
scratch=out/pkg/carried.tar.tmp
mkdir -p "$root/out/pkg" "$work/inherited" "$work/seen" "$work/bin"
: > "$root/keep"
cat > "$root/program" << 'PROGRAM'
#!/usr/bin/env bash
printf '%s\n' "$TMPDIR" > "$1/tmpdir"
ls -A "$TMPDIR" > "$1/found"
mkdir -p "$TMPDIR/output-base/external/locked" "$TMPDIR/output-base/sealed"
: > "$TMPDIR/output-base/external/locked/file"
: > "$TMPDIR/output-base/sealed/file"
chmod 0555 "$TMPDIR/output-base/external/locked" "$TMPDIR/output-base/external"
chmod 0000 "$TMPDIR/output-base/sealed"
if [ -n "${RM_FAILS-}" ]; then : > "$RM_FAILS"; fi
exit "$2"
PROGRAM
chmod +x "$root/program"
real_rm=$(command -v rm)
cat > "$work/bin/rm" << RM
#!/usr/bin/env bash
if [ -e "$work/rm-fails" ]; then echo "rm: refused for the test" >&2; exit 1; fi
exec "$real_rm" "\$@"
RM
chmod +x "$work/bin/rm"

failed=0
check() {
  if [ "$2" != "$3" ]; then
    printf '%s: got %q, want %q\n' "$1" "$2" "$3" >&2
    failed=1
  fi
}

action() {
  (cd "$root" && PATH=$work/bin:$PATH TMPDIR=$work/inherited bash "$command" "$@")
}

scratch_state() {
  test -e "$root/$scratch" && echo present || echo gone
}

run() {
  local name="$1 ($label)" want=$2 got=0
  "$real_rm" -f "$work/seen/tmpdir" "$work/seen/found"
  action "$scratch" ./program "$work/seen" "$want" || got=$?
  check "$name: exit status" "$got" "$want"
  check "$name: the program's TMPDIR" "$(cat "$work/seen/tmpdir" 2> /dev/null)" "$root/$scratch"
  check "$name: what the program found in its TMPDIR" "$(cat "$work/seen/found" 2> /dev/null)" ""
  check "$name: the action's TMPDIR after the program" "$(scratch_state)" gone
  check "$name: the inherited TMPDIR" "$(ls -A "$work/inherited")" ""
}

leave_killed_run() {
  mkdir -p "$root/$scratch/TestLeft123/001/output-base/external/locked"
  : > "$root/$scratch/TestLeft123/001/output-base/external/locked/file"
  chmod 0555 "$root/$scratch/TestLeft123/001/output-base/external/locked" "$root/$scratch/TestLeft123/001/output-base/external"
}

unremovable() {
  local name="$1 ($label)" want=$2 status=$3 got=0
  "$real_rm" -f "$work/seen/tmpdir" "$work/rm-fails"
  RM_FAILS=$work/rm-fails action "$scratch" ./program "$work/seen" "$status" 2> /dev/null || got=$?
  check "$name: exit status" "$got" "$want"
  check "$name: the program ran" "$(test -e "$work/seen/tmpdir" && echo yes || echo no)" yes
  "$real_rm" -f "$work/rm-fails"
  chmod -R u+rwX "$root/$scratch"
  "$real_rm" -rf "$root/$scratch"
}

for command in "$@"; do
  label=${command##*/}
  run "a program that passes" 0
  run "a program that fails" 7
  leave_killed_run
  run "a run after a killed run" 0

  unremovable "a program that passes, with a TMPDIR that cannot be removed" 1 0
  unremovable "a program that fails, with a TMPDIR that cannot be removed" 7 7

  leave_killed_run
  : > "$work/rm-fails"
  "$real_rm" -f "$work/seen/tmpdir"
  got=0
  action "$scratch" ./program "$work/seen" 0 2> /dev/null || got=$?
  check "what a killed run left cannot be removed ($label): exit status" "$got" 1
  check "what a killed run left cannot be removed ($label): the program ran" "$(test -e "$work/seen/tmpdir" && echo yes || echo no)" no
  "$real_rm" -f "$work/rm-fails"
  chmod -R u+rwX "$root/$scratch"
  "$real_rm" -rf "$root/$scratch"

  for first in none empty; do
    got=0
    if [ "$first" = none ]; then
      action 2> /dev/null || got=$?
    else
      action "" ./program "$work/seen" 0 2> /dev/null || got=$?
    fi
    check "no TMPDIR path, $first ($label): exit status" "$([ "$got" -ne 0 ] && echo nonzero || echo 0)" nonzero
    check "no TMPDIR path, $first ($label): the working directory" "$(find "$root" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ')" "keep out program "
  done
done

exit "$failed"
