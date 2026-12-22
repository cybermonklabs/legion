#!/usr/bin/env bash
# The hard outer deadline of a test target: the src of the public test of each macro given a
# `deadline` (bazel/go/defs.bzl, bazel/sh/defs.bzl, bazel/bun/defs.bzl). Bazel's own timeout takes
# only its four categories, and Go's -test.timeout starts inside (*M).Run, so it bounds neither a
# TestMain's setup nor its cleanup. This runs the target's whole work, setup and cleanup included,
# under coreutils timeout --signal=TERM --kill-after=30s <seconds>: at the deadline the work gets
# TERM, and KILL 30 s later if it still runs. A rules_go test binary ignores the TERM (its test
# main does when TEST_TIMEOUT is set) and prints every goroutine's stack at its own -test.timeout
# alarm instead, which rules_go sets from TEST_TIMEOUT below.
#
# It exits with the work's status. When the deadline stopped the work, it first prints one line
# naming the deadline it hit, and exits with timeout's status: 124 after TERM, 137 after KILL.
#
# timeout puts itself and the work in a process group of their own and signals the whole group,
# so a process the work started (a server its TestMain runs, a client of a container) stops with
# it. That group is not the one Bazel signals when its own timeout comes first or the run is
# cancelled, so this script passes TERM, INT and HUP on to timeout, which passes each on to the
# group and kills the group 30 s later.
#
# The work runs with TEST_TIMEOUT set to the deadline, so a runner that budgets its waits from
# Bazel's timeout (harness.sh --deadline) budgets them from the deadline that stops it, which is
# never longer than the target's Bazel timeout, and a Go test's alarm and t.Deadline() have the
# whole deadline. It also runs with LEGION_DEADLINE_END, the deadline's end in epoch seconds,
# rounded down so that it is never after the TERM: a runner that spends some of the deadline
# before it starts a Go test gives the test what is left from it (bazel/go/wrapper.sh).
#
# Usage (the target's args):
#   deadline.sh <seconds> <command> [<argument>...]
# A relative command is found from the test's working directory, the runfiles root of the main
# repository, which is where a $(rootpath) in the target's args points.
set -uo pipefail

usage='usage: deadline.sh <seconds> <command> [<argument>...]'
if [ "$#" -lt 2 ]; then
  echo "$usage" >&2
  exit 2
fi
seconds=$1
shift
if ! [[ $seconds =~ ^[1-9][0-9]*$ ]]; then
  echo "deadline.sh: the deadline '$seconds' is not a whole number of seconds above 0; $usage" >&2
  exit 2
fi
export TEST_TIMEOUT=$seconds
LEGION_DEADLINE_END=$(($(date +%s) + seconds))
export LEGION_DEADLINE_END

start=$SECONDS
# A command run in the background reads /dev/null unless its input is named, so it is.
timeout --signal=TERM --kill-after=30s "$seconds" "$@" <&0 &
pid=$!
for signal in TERM INT HUP; do
  # shellcheck disable=SC2064 # each trap sends its own signal, expanded now
  trap "kill -$signal $pid 2>/dev/null" "$signal"
done

status=0
wait "$pid" || status=$?
# A trapped signal ends wait early, with 128 + its number, while timeout still runs: wait again,
# for timeout's own status.
while [ "$status" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
  status=0
  wait "$pid" || status=$?
done

# timeout's 124 and 137 are also statuses the work may return itself, so the line is printed only
# when the deadline has passed.
if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ $((SECONDS - start)) -ge "$seconds" ]; then
  echo "deadline.sh: $1 ran past its deadline of $seconds s (setup and cleanup included): it was sent TERM at $seconds s, and KILL 30 s later if it still ran" >&2
fi
exit "$status"
