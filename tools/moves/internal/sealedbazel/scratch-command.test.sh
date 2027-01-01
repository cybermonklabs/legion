#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "scratch-command.test.sh: want the three commands of scratch_command_file, got $#" >&2
  exit 2
fi
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/scratch-command.XXXXXX")
holder=
trap '[ -z "$holder" ] || kill "$holder" 2> /dev/null || true; chmod -R u+rwX "$work"; rm -rf "$work"' EXIT
root=$work/root
inherited=$work/inherited
base=$inherited/bazel-action-scratch-$UID
mkdir -p "$root/gitdir" "$root/bin" "$inherited" "$work/seen" "$work/bin"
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
if [ -n "${NESTED-}" ]; then
  (cd "$NESTED_ROOT" && TMPDIR=$NESTED_TMPDIR bash "$NESTED" true)
  if [ -d "$TMPDIR" ]; then echo kept > "$1/kept"; fi
fi
exit "$2"
PROGRAM
printf '#!/usr/bin/env bash\necho fake git\n' > "$root/gitdir/git"
cat > "$root/bin/fake_test" << 'TEST'
#!/usr/bin/env bash
{
  printf 'args=%s\n' "$*"
  printf 'path=%s\n' "${PATH%%:*}"
  printf 'srcdir=%s\n' "$TEST_SRCDIR"
  printf 'out=%s\n' "$FAKE_OUT"
  printf 'git=%s\n' "$(command -v git)"
  printf 'tmpdir=%s\n' "${TMPDIR%/*}"
} > "$SEEN"
TEST
chmod +x "$root/program" "$root/gitdir/git" "$root/bin/fake_test"
real_rm=$(command -v rm)
cat > "$work/bin/rm" << RM
#!/usr/bin/env bash
if [ -e "$work/rm-fails" ] && [ "\$1" = -rf ]; then echo "rm: refused for the test" >&2; exit 1; fi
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
  (cd "$root" && PATH=$work/bin:$PATH TMPDIR=$inherited bash "$command" "$@")
}

leftovers() {
  find "$base" -mindepth 1 -maxdepth 1 -printf '%f\n' 2> /dev/null | sort | tr '\n' ' '
}

clear_base() {
  "$real_rm" -f "$work/rm-fails"
  chmod -R u+rwX "$inherited"
  "$real_rm" -rf "$base"
}

run() {
  local name="$1 ($label)" want=$2 got=0 tmpdir
  "$real_rm" -f "$work/seen/tmpdir" "$work/seen/found"
  action ./program "$work/seen" "$want" || got=$?
  tmpdir=$(cat "$work/seen/tmpdir" 2> /dev/null || true)
  check "$name: exit status" "$got" "$want"
  check "$name: where the program's TMPDIR is" "${tmpdir%/*}" "$base"
  check "$name: the name of the program's TMPDIR" "${tmpdir##*.}" d
  check "$name: what the program found in its TMPDIR" "$(cat "$work/seen/found" 2> /dev/null)" ""
  check "$name: the program's TMPDIR after the program" "$(test -e "$tmpdir" && echo present || echo gone)" gone
}

leave_killed_run() {
  mkdir -p "$base/Killed1234.d/TestLeft123/001/output-base/external/locked"
  : > "$base/Killed1234.d/TestLeft123/001/output-base/external/locked/file"
  chmod 0555 "$base/Killed1234.d/TestLeft123/001/output-base/external/locked" "$base/Killed1234.d/TestLeft123/001/output-base/external"
  : > "$base/Killed1234.lock"
}

unremovable() {
  local name="$1 ($label)" want=$2 status=$3 got=0
  "$real_rm" -f "$work/seen/tmpdir"
  RM_FAILS=$work/rm-fails action ./program "$work/seen" "$status" 2> /dev/null || got=$?
  check "$name: exit status" "$got" "$want"
  check "$name: the program ran" "$(test -e "$work/seen/tmpdir" && echo yes || echo no)" yes
  local kept
  kept=$(basename "$(cat "$work/seen/tmpdir" 2> /dev/null)" .d)
  check "$name: what the action leaves" "$(leftovers)" "$kept.d $kept.lock "
  "$real_rm" -f "$work/rm-fails"
  action true > /dev/null
  check "$name: what a later action leaves" "$(leftovers)" ""
  clear_base
}

for command in "$@"; do
  [[ $command == /* ]] || command=$PWD/$command
  label=${command##*/}
  case $label in
    *-go-test.sh)
      got=0
      (cd "$root" && SEEN=$work/seen/go-test FAKE_OUT=out/pkg/carried.tar TMPDIR=$inherited bash "$command" gitdir bin/fake_test) || got=$?
      check "go_test_command ($label): exit status" "$got" 0
      check "go_test_command ($label): what the test binary saw" "$(cat "$work/seen/go-test" 2> /dev/null)" "args=-test.paniconexit0 -test.run ^TestFake$ -test.v
path=$root/gitdir
srcdir=$root
out=$root/out/pkg/carried.tar
git=$root/gitdir/git
tmpdir=$base"
      check "go_test_command ($label): what the action leaves" "$(leftovers)" ""
      clear_base
      continue
      ;;
  esac

  run "a program that passes" 0
  check "a program that passes ($label): what the action leaves" "$(leftovers)" ""
  run "a program that fails" 7
  check "a program that fails ($label): what the action leaves" "$(leftovers)" ""

  leave_killed_run
  run "a run after a killed run" 0
  check "a run after a killed run ($label): what the action leaves" "$(leftovers)" ""

  mkdir -p "$base/Live1234.d"
  : > "$base/Live1234.lock"
  flock --no-fork "$base/Live1234.lock" bash -c "touch \"$work/held\"; exec sleep 300" &
  holder=$!
  for _ in $(seq 1 100); do [ -e "$work/held" ] && break; sleep 0.1; done
  run "a run beside a live action" 0
  check "a run beside a live action ($label): what the action leaves" "$(leftovers)" "Live1234.d Live1234.lock "
  kill "$holder"
  wait "$holder" 2> /dev/null || true
  holder=
  "$real_rm" -f "$work/held"
  clear_base

  "$real_rm" -f "$work/seen/kept"
  got=0
  NESTED=$command NESTED_ROOT=$root NESTED_TMPDIR=$inherited action ./program "$work/seen" 0 || got=$?
  check "an action that starts while another runs ($label): exit status" "$got" 0
  check "an action that starts while another runs ($label): the running action's TMPDIR" "$(cat "$work/seen/kept" 2> /dev/null)" kept
  check "an action that starts while another runs ($label): what the actions leave" "$(leftovers)" ""
  clear_base

  mkdir -p "$work/victim" "$base"
  : > "$work/victim/file"
  chmod 0444 "$work/victim/file"
  chmod 0555 "$work/victim"
  ln -s "$work/victim" "$base/Planted1234.d"
  : > "$base/Planted1234.lock"
  run "a run beside a planted link" 0
  check "a run beside a planted link ($label): the link's target" "$(stat -c %a "$work/victim" "$work/victim/file" | tr '\n' ' ')" "555 444 "
  check "a run beside a planted link ($label): what the action leaves" "$(leftovers)" ""
  clear_base
  chmod -R u+rwX "$work/victim"
  "$real_rm" -rf "$work/victim"

  mkdir -p "$work/elsewhere"
  ln -s "$work/elsewhere" "$base"
  "$real_rm" -f "$work/seen/tmpdir"
  got=0
  action ./program "$work/seen" 0 2> /dev/null || got=$?
  check "a TMPDIR place that is a link ($label): exit status" "$got" 1
  check "a TMPDIR place that is a link ($label): the program ran" "$(test -e "$work/seen/tmpdir" && echo yes || echo no)" no
  "$real_rm" -f "$base"
  "$real_rm" -rf "$work/elsewhere"

  unremovable "a program that passes, with a TMPDIR that cannot be removed" 1 0
  unremovable "a program that fails, with a TMPDIR that cannot be removed" 7 7
done

exit "$failed"
