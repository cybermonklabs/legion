#!/usr/bin/env bash
# Says whether a program may be traced where this runs: strace on `true`, then the recorder on `true`.
# Always ends with 0, so that what it saw comes back.
set -u
strace=$(realpath -- "$1") engine=$(realpath -- "$2") plugin=$(realpath -- "$3")

echo "host $(hostname), kernel $(uname -r), user $(id -u):$(id -g), in $PWD"
echo "boot $(cat /proc/sys/kernel/random/boot_id), $(nproc) processors, ptrace_scope $(cat /proc/sys/kernel/yama/ptrace_scope 2>&1)"
grep -E '^(Seccomp|NoNewPrivs|CapEff|CapBnd)' /proc/self/status

echo "== strace -f true"
"$strace" -f true
echo "== ended with $?"

work=$(mktemp -d)
mkdir "$work/project"
echo one > "$work/project/input"
cd "$work" || exit 0
run() {
  echo "== recorder: $1"
  timeout 60 "$engine" run --watch --store store --root project -- python3 "$plugin"
  echo "== ended with $?"
}
run "first run, both units have to run"
run "again, both have to be kept"
echo two > project/input
run "after an edit of the file, only 'reads' has to run"
echo "== what the record of 'true' holds"
"$engine" show --store store true
exit 0
