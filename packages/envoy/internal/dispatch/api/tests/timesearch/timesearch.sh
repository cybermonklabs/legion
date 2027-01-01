#!/bin/bash
# timesearch.sh <author|saved> <end, RFC 3339>: the time of a search, read only twice over: by the login and by the sessions.
#   author: the saved searches by an author, the one keyword list against the list for each kind, on the newer build.
#   saved:  the 251 saved searches, before and after #20201, with the list for each kind and with the one list.
# It starts its servers on sockets of this pod, asks them in turn, and stops by itself at the end given. What leaves is
# /copy/results/timesearch-<group>.jsonl: ids of searches, times, counts and hashes. What a program prints stays in
# /copy/compare-stay/timesearch.
set -u
C=${TIMED_ROOT:-/copy}
S=$C/compare-stay/timesearch
group=${1:?author or saved}
end=${2:?the end, as 2027-01-01T15:05:00Z}
case "$group" in
author) arms="after-kinds after-one" ;;
saved) arms="before-kinds after-kinds before-one after-one" ;;
*) echo "the first word is author or saved"; exit 4 ;;
esac
umask 077
mkdir -p "$S"
for need in "$C/bin/timesearch-before" "$C/bin/timesearch-after" "$C/searches/searches.jsonl" "$C/searches/args.jsonl" "$C/search-vectors/vectors.jsonl"; do
	[ -s "$need" ] || { echo "missing: $need"; exit 4; }
done
authors=${TIMED_AUTHORS:-$C/authorfilter/author-searches-all.jsonl}
[ "$group" = saved ] && authors=
[ "$group" = saved ] || [ -s "$authors" ] || { echo "missing: $authors"; exit 4; }
T=$(mktemp -d /tmp/ts.XXXXXX)
cd "$T" || exit 4
mkdir "$T/s"
case "$DATABASE_URL" in *\?*) j='&' ;; *) j='?' ;; esac
base=(PATH=/usr/bin:/bin HOME="$T" TMPDIR="$T")
pids=()
# shellcheck disable=SC2329
stop_all() {
	for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null; done
	for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null; done
	rm -rf "$T"
}
trap stop_all EXIT
for name in $arms; do
	env -i "${base[@]}" TIMED_ROLE=serve TIMED_LIST="${name#*-}" TIMED_SOCKET="$T/s/$name" \
		TIMED_DSN="${DATABASE_URL}${j}options=-c%20default_transaction_read_only%3Don" \
		"$C/bin/timesearch-${name%-*}" -test.run '^TestTimedServer$' -test.count 1 -test.timeout 0 >"$S/server-$name.std" 2>&1 &
	pids+=($!)
done
for name in $arms; do
	for ((n = 0; n < 240; n++)); do [ -S "$T/s/$name" ] && break; sleep 0.5; done
	[ -S "$T/s/$name" ] || { echo "the server $name did not start: read $S/server-$name.std"; exit 5; }
done
echo "$(date -u +%H:%M:%SZ) ${#pids[@]} servers answer"
env -i "${base[@]}" TIMED_ROLE=drive TIMED_GROUP="$group" TIMED_ARMS="${arms// /,}" TIMED_SEARCHES="$C/searches" TIMED_VECTORS="$C/search-vectors/vectors.jsonl" TIMED_AUTHORS="$authors" \
	TIMED_SOCKETS="$T/s" TIMED_OUT="$S/timesearch-$group.jsonl" TIMED_END="$end" TIMED_ROUNDS="${TIMED_ROUNDS:-40}" \
	"$C/bin/timesearch-after" -test.run '^TestTimedDriver$' -test.count 1 -test.timeout 0 >"$S/driver-$group.std" 2>&1
rc=$?
cp "$S/timesearch-$group.jsonl" "$C/results/timesearch-$group.jsonl"
echo "$(date -u +%H:%M:%SZ) the driver ended, exit $rc; $(wc -l <"$C/results/timesearch-$group.jsonl") lines in $C/results/timesearch-$group.jsonl"
exit "$rc"
