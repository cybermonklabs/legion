#!/bin/sh
# Every collection a SeaweedFS server's writes go into, each grown before anything is written, and
# the checks that say it held. This is the one implementation of that rule, and each place that
# starts this store runs it: the real-stack browser groups (.github/scripts/dispatch-browser-shard-suite.sh,
# through .github/scripts/dispatch-browser-wait-for-store.sh), for the browser suite's file store,
# and tests3.Start (seaweedfs.go beside this file, which embeds it), for the Go tests' SeaweedFS
# server. So the order of its steps, its waits and its checks cannot drift apart between them.
#
#   one-collection.sh prepare <collections> <server log> [<master> [<filer>]]
#       once the S3 port answers, before any write
#   one-collection.sh check <collections> <server log> [<master> [<filer>]]
#       after writes
#   one-collection.sh check-log <collections> <server log> [<master> [<filer>]]
#       after writes, when a stop signal that also reached the store ended the run: check's read of
#       the log alone, which asks the store nothing
#
# <collections> is a list joined by commas, which no bucket's name holds. The first is the
# collection the caller started the server with as its -filer.collection, which the script refuses
# as a bucket's name; the rest are the buckets the run writes into, which prepare makes. Those are
# every collection a write of the store goes into (steps 2 to 4 say why), so the list a caller
# passes is the list grown and held, and the script names no collection of its own.
#
# It drives the `weed server` whose master and filer are at the addresses given. Without positional
# addresses, SEAWEED_MASTER_PORT and SEAWEED_FILER_PORT select their loopback HTTP ports and the
# corresponding SEAWEED_*_GRPC_PORT variables select gRPC ports; unset variables retain the defaults
# master 127.0.0.1:9333 and filer 127.0.0.1:8888. Positional addresses take precedence.
# An address is weed's own form, <host>:<port> or <host>:<port>.<gRPC port>: a `weed shell` reaches
# an unnamed gRPC port at its HTTP port plus 10000, which can pass 65535 for an assigned port.
# It runs `weed shell`, the first `weed` on PATH (tests3 puts its runfiles' first), and `wget`,
# and reads the server's log from the file named. It stays POSIX: SeaweedFS's image runs it with
# busybox's sh. On a failure it prints a `::error::` line naming what failed, what it read, and
# the end of the server's log, and exits 1.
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
# and every collection a write can go into is grown before the first one. Nothing here waits on an
# event of the filer's metadata subscription, which SeaweedFS 3.97 can leave unread.
#
# EVERY WAIT HAS A BOUND, AND EVERY BOUND AND CHECK FAILS BY NAME. The script asks the store
# things in two helpers only, shell and master, each under a bound of its own, and it waits in
# one only, within, which ends by its seconds; every check and every wait fails by a message of
# its own, and TestOneCollectionFailsWhenTheRuleDoesNotHold (one_collection_test.go) has a case
# that ends in each.
#
# The log lines this reads, and the source lines it cites (at SeaweedFS's tag 3.97), are SeaweedFS
# 3.97's: the images .github/ci-images.yaml pins by digest, and the release archives MODULE.bazel
# pins for opted-in Go tests; whoever moves either reads them again.
set -eu

# This script is also embedded and extracted alone into a SeaweedFS container.
ci_log_error() {
  if [ -z "${CI_LOG_STEP_TOKEN_FILE-}" ]; then
    printf '::error::%s\n' "$1" >&"$2"
    return "$?"
  fi
  case ${CI_LOG_STEP_WRITER-} in
    /*) ;;
    *)
      printf '%s\n' 'one-collection.sh: CI_LOG_STEP_WRITER must name an absolute executable' >&2
      return 1
      ;;
  esac
  if [ ! -f "$CI_LOG_STEP_WRITER" ] || [ ! -x "$CI_LOG_STEP_WRITER" ]; then
    printf 'one-collection.sh: CI_LOG_STEP_WRITER=%s is not executable\n' "$CI_LOG_STEP_WRITER" >&2
    return 1
  fi
  printf '%s' "$1" | "$CI_LOG_STEP_WRITER" error
}

usage() {
  ci_log_error "usage: one-collection.sh prepare|check|check-log <filer collection>[,<bucket>...] <server log> [<master> [<filer>]]; it was given: $*" 2 || exit "$?"
  exit 1
}
[ $# -ge 3 ] && [ $# -le 5 ] || usage "$@"
step=$1
collections=$2
log=$3
# bad_list <what is wrong>: the refusal of the collection list, which names it.
bad_list() {
  ci_log_error "the collection list \"$collections\" $1" 2 || exit "$?"
  exit 1
}
# Each name is in S3's bucket-name alphabet, lowercase letters, digits, dots and hyphens, so the
# list splits into words safely.
case $collections in
  '' | ,* | *, | *,,*) bad_list "names an empty collection: it is empty, or a comma begins it, ends it or follows another" ;;
  *[!a-z0-9.,-]*) bad_list "holds a character other than a lowercase letter, a digit, a dot, a hyphen or a comma" ;;
esac
filer_collection=${collections%%,*}
buckets=
case $collections in *,*) buckets=$(printf '%s' "${collections#*,}" | tr , ' ') ;; esac
count=1
for bucket in $buckets; do
  [ "$bucket" != "$filer_collection" ] ||
    bad_list "names the server's own collection, $filer_collection, as a bucket too"
  count=$((count + 1))
done
master_default=127.0.0.1:${SEAWEED_MASTER_PORT:-9333}
filer_default=127.0.0.1:${SEAWEED_FILER_PORT:-8888}
[ -z "${SEAWEED_MASTER_GRPC_PORT:-}" ] || master_default=$master_default.$SEAWEED_MASTER_GRPC_PORT
[ -z "${SEAWEED_FILER_GRPC_PORT:-}" ] || filer_default=$filer_default.$SEAWEED_FILER_GRPC_PORT
master=${4:-$master_default}
filer=${5:-$filer_default}
# The master's HTTP address, which wget asks: the address without a .<gRPC port> after its port.
case $master in
  *:*.*) master_http=${master%.*} ;;
  *) master_http=$master ;;
esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
  ci_log_error "$1" 1 || exit "$?"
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
# at the caller's own bound or go test's -timeout. It is ended by KILL: weed shell catches
# TERM and exits 0, and busybox's timeout answers its program's own exit, so a shell ended by TERM
# read as one that succeeded in the SeaweedFS image.
shell() {
  out=$1
  shift
  printf '%s\n' "$@" | timeout -s KILL 60 weed shell -master="$master" -filer="$filer" > "$out" 2>&1 ||
    fail "weed shell could not run" "$out"
}

# master <path> <file>: one request to the master's HTTP port, its answer and any error into file.
# The master answers each of these within a second or so. A grow is the slowest: it
# answered within 0.012 s in CI's four shard legs, within 1.011 s in 75 server logs of this
# script's runs on a dev box at loads up to 665, and within 0.4 s with the store held to a tenth of
# a CPU. So 10 s ends a request to a master that took the connection and does not answer, by KILL
# as for a shell, and the file says so; the wait that sent it tries again until its own seconds
# run out.
master() {
  timeout -s KILL 10 wget -q -O - "http://$master_http$1" > "$2" 2>&1 || {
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

# grow <collection>: the collection's one volume, made by `/vol/grow`, which names the collection
# itself and so needs no rule of the filer's. One volume is enough: a write's assign asks for
# growth only where its layout has no writable volume (volume_layout.go:303-313,
# master_grpc_server_assign.go:91-101), and the master's own pass every five minutes grows a
# layout only toward a volume count an assign last asked it for, which a write with no rule of the
# filer's asks as none (assign_file_id.go:264, filer_notify_append.go:58,
# master_grpc_server_assign.go:82, volume_layout.go:353-357, master_grpc_server_volume.go:61-78;
# `/vol/grow` sets no such count, master_server_handlers_admin.go:75-104), or where a rack holds no
# writable volume short of 90 per cent full (master_grpc_server_volume.go:83-98,
# volume_layout.go:262-263 and :368-379). Every volume preallocates the master's 1 GiB volume size
# (-master.volumePreallocate), so one is what each collection costs of the disk. It is retried
# because a volume server started with `-volume.max=0`, as each caller starts it, registers with
# room for no volume: it learns the volume size limit from the master's first answer, works out
# its room from it, and only then reports it (store.go's MaybeAdjustVolumeMax), and until then the
# master answers 406. It reports it at once, or failing that in its next heartbeat, 5 s later
# (constants.VolumePulseSeconds): 10 s of tries, a second apart, cover two of those. In the 33
# server logs of the first runs of this script, the first grow after step 1 succeeded every time.
grow() {
  within 10 "the master grew no volume for $1" "$work/grow.txt" master "/vol/grow?collection=$1&count=1" "$work/grow.txt"
}

# 2. The filer's own collection, grown before anything is stored in the filer. A stored entry, a
# bucket's directory among them, makes the filer write a file of its own log at its next minute,
# into its -filer.collection (filer.go:75, filer_notify_append.go:56), so that collection holds its
# volume before step 3 stores the first entry.
grow_filer() {
  grow "$filer_collection"
}

# 3. Every bucket, made in one `weed shell` and then listed. s3.bucket.create stores the same
# /buckets/<name> directory entry an anonymous S3 PutBucket stores (command_s3_bucket_create.go),
# and no S3 request has named the bucket yet, so the S3 gateway holds no answer that it is absent
# and reads it from the filer at its first request (s3api_bucket_config.go:322-339,
# bucket_metadata.go:145-167): nothing waits for the gateway to hear of it. weed shell exits 0
# when a command inside it fails, and s3.bucket.create answers success on a flag it cannot parse,
# so the shell's s3.bucket.list, not its exit, says each bucket was made.
make_buckets() {
  [ -n "$buckets" ] || return 0
  set --
  for bucket in $buckets; do set -- "$@" "s3.bucket.create -name $bucket"; done
  shell "$work/buckets.txt" "$@" s3.bucket.list
  for bucket in $buckets; do
    grep -qF "$(printf '  %s\tsize:' "$bucket")" "$work/buckets.txt" ||
      fail "the filer lists no bucket $bucket, so s3.bucket.create did not make it" "$work/buckets.txt"
  done
}

# 4. Each bucket's collection, grown once its bucket is made. The filer writes a bucket's objects
# into the collection of the bucket's name (filer_server_handlers_write.go:257-261 and :273). The
# bucket comes first, as S3 orders the two: its PutBucket refuses a bucket whose collection exists
# and leaves the collection to the bucket's first write (s3api_bucket_handlers.go:111-137 and
# :150-151).
grow_buckets() {
  for bucket in $buckets; do grow "$bucket"; done
}

# collection.list into collections.txt: one line per collection, `collection:"<name>"` and then
# its counts, after the shell's prompt.
list() {
  shell "$work/collections.txt" collection.list
}

# alone <pattern>: collections.txt lists as many collections as the list holds, and the line that
# names each one of the list, by the fixed string `collection:"<name>"`, in which a dot is a dot
# and not any character, matches pattern.
alone() {
  [ "$(grep -c 'collection:"' "$work/collections.txt")" = "$count" ] || return 1
  for name in $filer_collection $buckets; do
    grep -F "collection:\"$name\"" "$work/collections.txt" | grep -q -- "$1" || return 1
  done
}

# 5. The collections alone, each with its volume, before any write. Before anything is written a
# collection can exist only because a grow made it, so a grow that is missing, aimed at another
# collection or made nothing fails here, on the plain store, and not only on the rare run where
# the race comes.
alone_before_writes() {
  list
  alone "volumeCount:[1-9]" ||
    fail "before the first write the store does not hold $collections alone, each with its volume" "$work/collections.txt"
}

# After writes: no write grew storage, and the collections of the list are still the store's only
# ones. The master logs `volume grow &{...}` (master_grpc_server_volume.go:141) only for a growth
# that an assign asked for because the layout had no writable volume, which is a write waiting on
# storage being made; a grow of prepare's logs `volumeGrowHandler received` instead
# (master_server_handlers_admin.go:82). A log that is missing or empty is a failure, not a pass:
# nothing could be read from it. The log is read before the store is asked anything, so a growth
# is named even when the store has stopped since.
#
# check-log is that read of the log alone, for a run that a stop signal ended and that reached the
# store as well. A signal to the process group that holds the store, as Bazel's timeout sends to a
# test's, stops the store too: SeaweedFS 3.97's master then drops its volume server at once
# ("remove volume server ..., online volume server: map[]") while the volume server waits 10 s
# before it exits, so a master asked then lists no volume server, and check would name a stopped
# store for what was the run's own stop. A growth written before the signal is in the log all the
# same.
check_log() {
  [ -s "$log" ] || fail "the server's log $log is missing or empty, so no growth can be read from it"
  if grep 'volume grow &' "$log" > "$work/growths.txt"; then
    fail "a write grew the store's storage: the master grew a collection for a write that found no writable volume" "$work/growths.txt"
  fi
}

check() {
  check_log
  registered 0
  list
  alone "" ||
    fail "the store holds a collection outside $collections, so a write grew one" "$work/collections.txt"
}

prepare() {
  registered 60
  grow_filer
  make_buckets
  grow_buckets
  alone_before_writes
}

case $step in
  prepare) prepare ;;
  check) check ;;
  check-log) check_log ;;
  *) usage "$@" ;;
esac
