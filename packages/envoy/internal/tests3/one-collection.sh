#!/bin/sh
# Every collection a SeaweedFS server's writes go into, grown before anything is written, and the
# checks that say it held. This is the one implementation of that rule, and both places that
# start this store run it: the shard job of .github/workflows/dispatch-browser.yaml, for the
# browser suite's file store, and tests3.Start (seaweedfs.go beside this file, which embeds it),
# inside the Go tests' SeaweedFS container. So the order of its steps, its waits and its checks
# cannot drift apart between the two.
#
#   one-collection.sh prepare <server log> <collection>...   once the S3 port answers and each
#                                                            collection's bucket is made, before
#                                                            any write
#   one-collection.sh check <server log> <collection>...     after writes
#
# The collections are the caller's: the name of each bucket the run writes to, one of them the
# name the caller starts the server with as its -filer.collection. It takes them as arguments and
# names none of its own, so the list a caller makes its buckets from is the list grown and held.
#
# It drives the `weed server` on this machine's default ports (master 127.0.0.1:9333, filer
# 127.0.0.1:8888) with `weed shell` and `wget`, which both images carry (busybox's in the
# SeaweedFS image), and reads that server's log from the file named. It stays POSIX: the
# SeaweedFS image's sh is busybox's, and the shard job runs its steps with `sh -e`. On a failure
# it prints a `::error::` line naming what failed, what it read, and the end of the server's log,
# and exits 1.
#
# WHY. SeaweedFS keeps a bucket's objects in a collection of the bucket's own name and makes that
# collection's seven volumes when the bucket's first object is written. That growth races the
# volume server's heartbeat: the master can read a heartbeat collected before the collection's
# first volume existed, take the volume back and drop the collection's layout while the write
# waits on it. The write then fails after 10 s. When the filer gives up on it before the master
# answers, every later write to the store fails at once ("Connection wait stopped: context
# canceled" in the log) until the store is restarted; when the master answers first, a retry of
# the write can succeed. The race is rare, not absent: 1 of the 1,066 growths of the 265 shard
# legs of 200 ci.yaml runs, read from their record artifacts. A growth that no write waits on
# survives it, since the next heartbeat lists the volume again. So no write may grow a collection,
# and every collection a write can go into is grown before the first one (step 2 says which they
# are, and why that needs no rule of the filer's).
#
# EVERY WAIT HAS A BOUND, AND EVERY BOUND AND CHECK FAILS BY NAME. The script asks the store
# things in two helpers only, shell and master, each under a bound of its own, and it waits in
# one only, within, which ends by its seconds; every check and every wait fails by a message of
# its own, and TestOneCollectionFailsWhenTheRuleDoesNotHold (one_collection_test.go) has a case
# that ends in each.
#
# The log lines this reads, and the source lines it cites, are SeaweedFS 3.97's (at its tag 3.97),
# which .github/ci-images.yaml pins by digest for both images; whoever moves that row reads them
# again.
set -eu

usage() {
  echo "::error::usage: one-collection.sh prepare|check <server log> <collection>...; it was given: $*" >&2
  exit 1
}
[ $# -ge 3 ] || usage "$@"
step=$1
log=$2
shift 2
collections=$*
count=$#
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
  echo "::error::$1"
  shift
  for file in "$@"; do
    echo "--- $(basename "$file")"
    cat "$file"
  done
  echo "--- the last 200 lines of $log"
  tail -n 200 -- "$log" 2>/dev/null || echo "(no log at $log)"
  exit 1
}

# shell <file> <command>...: one `weed shell` running the commands, its output into file. It runs
# under timeout(1), which both images carry (busybox's in the SeaweedFS image), and each one runs
# after registered below has seen a volume server, where it is quick: in each of CI's four shard
# legs every shell took under 0.2 s by the master's log, and with the
# store held to a tenth of a CPU on a dev box the slowest took 1.8 s. A shell still running at 60 s
# is talking to a store that stopped answering, and 60 s fails it by name a minute in, rather than
# at the shard job's timeout-minutes or go test's -timeout. It is ended by KILL: weed shell catches
# TERM and exits 0, and busybox's timeout answers its program's own exit, so a shell ended by TERM
# read as one that succeeded in the SeaweedFS image.
shell() {
  out=$1
  shift
  printf '%s\n' "$@" | timeout -s KILL 60 weed shell -master=127.0.0.1:9333 -filer=127.0.0.1:8888 > "$out" 2>&1 ||
    fail "weed shell could not run" "$out"
}

# master <path> <file>: one request to the master's HTTP port, its answer and any error into file.
# The master answers each of these within a second or so. The grow of step 2 is the slowest: it
# answered within 0.012 s in CI's four shard legs, within 1.011 s in 75 server logs of this
# script's runs on a dev box at loads up to 665, and within 0.4 s with the store held to a tenth of
# a CPU. So 10 s ends a request to a master that took the connection and does not answer, by KILL
# as for a shell, and the file says so; the wait that sent it tries again until its own seconds
# run out.
master() {
  timeout -s KILL 10 wget -q -O - "http://127.0.0.1:9333$1" > "$2" 2>&1 || {
    status=$?
    echo "(no answer: exit $status; 137 is the 10 s bound ending it)" >> "$2"
    return "$status"
  }
}

# within <seconds> <message> <file> <command>...: command, run a second apart until it succeeds,
# and a failure by message, with file read, once that many seconds have passed without a success.
# It counts seconds, not tries, because a try can take as long as its own bound: 60 tries of a
# request bounded at 10 s can take 11 minutes, and on a store that took each connection and never
# answered they held prepare past 330 s with no line. A try under way when the seconds run out
# ends within its own bound after them. `within 0` tries once.
within() {
  seconds=$1 message=$2 seen=$3
  shift 3
  deadline=$(( $(date +%s) + seconds ))
  until "$@"; do
    [ "$(date +%s)" -lt "$deadline" ] || fail "$message" "$seen"
    sleep 1
  done
}

# 1. A volume server registered with the master, which the master's /dir/status names by its
# "Url". A `weed shell` that connects before one has registered waits for ever: the master sends a
# new client one message for each volume server it knows (master_grpc_server.go's KeepConnected),
# so with none it sends nothing, and the shell prints dots until it is killed. So every step that
# runs a shell reads this first: registered <seconds> reads it for up to that many seconds.
# prepare waits 60 s, as a step of its own, which no cut of another step removes. In 1,172 starts
# of this store read on a dev box, none held back on purpose, the volume server registered before
# the S3 port answered or at most 0.52 s after it; held back 10 s after the port, it registered 10
# to 11 s after; held back 30 s, prepare passed in 32 s, and in 36 s with the store held to a tenth
# of a CPU. So a minute without one is a volume server that did not start, and a master that
# answers nothing ends this wait by name 71 s in at most: its minute, a second's pause and one
# request's 10 s, well inside runScript's deadline (seaweedfs.go). check reads it once, since
# prepare saw it: a master that does not answer, or that lists no volume server, is a store that
# stopped during the run, and it fails by name at once.
listed() {
  master /dir/status "$work/status.txt" && grep -q '"Url"' "$work/status.txt"
}
registered() {
  within "$1" "the master lists no volume server, so the store cannot take a write" "$work/status.txt" listed
}

# 2. Each collection of the list, grown by `/vol/grow` to one volume before anything is written.
# These are every collection a write of the store goes into, so no write needs a rule of the
# filer's, and the store's preparation waits on no event of the filer's subscription to put one
# in force. With no rule and no collection asked for, the filer writes a bucket's objects into the
# collection of the bucket's name (filer_server_handlers_write.go:257-261 and :273), and the S3
# gateway asks for a collection only with a filer group, which neither server has
# (s3api_object_handlers_put.go:288-292); it writes its own log files into its -filer.collection
# (filer_notify_append.go:53-56, filer.go:75), which each caller starts the server with as one of
# the list. A collection is grown only once its bucket is made, which is the caller's: S3's
# PutBucket refuses a bucket whose name an existing collection has, and makes the bucket's folder
# alone, leaving the collection to its first write (s3api_bucket_handlers.go:113-138 and
# :150-151). One volume a collection is enough: a write's assign asks for growth only where its
# layout has no writable volume (volume_layout.go:303-313, master_grpc_server_assign.go:91-101),
# and the master's own pass every five minutes grows a layout only toward a volume count an assign
# last asked it for, which a write with no rule asks as none (assign_file_id.go:264,
# master_grpc_server_assign.go:82, volume_layout.go:353-357, master_grpc_server_volume.go:61-78),
# or where a rack holds no writable volume short of 90 per cent full (the same file's :83-98,
# volume_layout.go:263 and :368-379). Every volume preallocates the master's 1 GiB volume size
# (-master.volumePreallocate, the image's flag), so one is what each collection costs of the disk.
# It is retried because a volume server started with `-volume.max=0`, as both are, registers with
# room for no volume: it learns the volume size limit from the master's first answer, works out
# its room from it, and only then reports it (store.go's MaybeAdjustVolumeMax), and until then the
# master answers 406. It reports it at once, or failing that in its next heartbeat, 5 s later
# (constants.VolumePulseSeconds): 10 s of tries, a second apart, cover two of those. In the 33
# server logs of the first runs of this script, the first grow after step 1 succeeded every time.
grow() {
  for c in $collections; do
    within 10 "the master grew no volumes for $c" "$work/grow.txt" master "/vol/grow?collection=$c&count=1" "$work/grow.txt"
  done
}

# collection.list into collections.txt: one line per collection, `collection:"<name>"` and then
# its counts, after the shell's prompt.
list() {
  shell "$work/collections.txt" collection.list
}

# alone <pattern>: collections.txt lists as many collections as the list holds, and the line of
# each one of the list, `collection:"<name>"`, goes on to match pattern.
alone() {
  [ "$(grep -c 'collection:"' "$work/collections.txt")" = "$count" ] || return 1
  for c in $collections; do
    grep -q "collection:\"$c\"$1" "$work/collections.txt" || return 1
  done
}

# 3. The collections alone, each with its volumes, before any write. Before anything is written a
# collection can exist only because step 2 made it, so a grow that is missing, aimed at another
# collection or made nothing fails here, on the plain store, and not only on the rare run where
# the race comes.
alone_before_writes() {
  list
  alone "[[:space:]]*volumeCount:[1-9]" ||
    fail "before the first write the store holds no volumes of $collections alone" "$work/collections.txt"
}

# After writes: no write grew storage, and the collections of the list are still the store's only
# ones. The master logs `volume grow &{...}` (master_grpc_server_volume.go:141) only for a growth
# that an assign asked for because the layout had no writable volume, which is a write waiting on
# storage being made; the grow of step 2 logs `volumeGrowHandler received` instead
# (master_server_handlers_admin.go:82). A log that is missing or empty is a failure, not a pass:
# nothing could be read from it. The log is read before the store is asked anything, so a growth
# is named even when the store has stopped since.
check() {
  [ -s "$log" ] || fail "the server's log $log is missing or empty, so no growth can be read from it"
  if grep 'volume grow &' "$log" > "$work/growths.txt"; then
    fail "a write grew the store's storage: the master grew a collection for a write that found no writable volume" "$work/growths.txt"
  fi
  registered 0
  list
  alone "" ||
    fail "the store holds a collection other than $collections, so a write grew one" "$work/collections.txt"
}

prepare() {
  registered 60
  grow
  alone_before_writes
}

case $step in
  prepare) prepare ;;
  check) check ;;
  *) usage "$step" "$log" "$@" ;;
esac
