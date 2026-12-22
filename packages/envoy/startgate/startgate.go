// Package startgate holds the start gate of a server of the clustered NATS hub: the shell script
// that runs before nats-server, in the server's pod, and holds a server whose JetStream store holds
// no data until a release file names a recovery id.
package startgate

// Script is the start gate: one POSIX sh script, for the hub image's /bin/sh (BusyBox ash) and any
// other sh, run as
//
//	/bin/sh -c "$Script" start-gate <store_dir> <server_name> <pod_release_file> <bootstrap_release_file>
//
// Its own header says what each argument is, why a store holds data when a file is under
// <store_dir>/jetstream, and when it passes. This constant is the script's one copy: every place
// that runs the gate runs it.
const Script = `#!/bin/sh
# The start gate of a NATS hub server. It runs before nats-server: a server whose JetStream store
# holds data passes at once, and one whose store holds none waits until a release file names a
# recovery id.
#
#   start-gate <store_dir> <server_name> <pod_release_file> <bootstrap_release_file>
#
#   store_dir               the server's store_dir; JetStream keeps its data under
#                           <store_dir>/jetstream
#   server_name             the server's name, for the log (its pod's, envoy-nats-0)
#   pod_release_file        the pod's own release: its envoy-start-gate-release annotation,
#                           through the downward API
#   bootstrap_release_file  the hub's bootstrap release: the bootstrap-release key of its
#                           ConfigMap
#
# nats-server 2.15.3 keeps JetStream under <store_dir>/jetstream: server/jetstream.go:2797 names
# the directory (JetStreamStoreDir = "jetstream"), and jetstream.go:233 and 2810 join it to the
# store_dir (filepath.Join(storeDir, JetStreamStoreDir)). It keeps each account's streams under
# <store_dir>/jetstream/<account>/streams (jetstream.go:1249 and 1255, with server/filestore.go:310,
# streamsDir = "streams"), and the Raft state of the meta group and of each stream under
# <store_dir>/jetstream/$SYS/_js_ (server/jetstream_cluster_1_test.go:190 reads
# <store_dir>/jetstream/$SYS/_js_/<raftGroup>/meta.inf). So a store holds data when a regular file
# is anywhere under <store_dir>/jetstream, and a store with no jetstream directory, with an empty
# one or with one that holds only empty directories holds none.
#
# A store that holds data passes at once. A store that holds none passes once a release file holds
# a recovery id: the pod's file first, then the bootstrap's, each read with every CR and LF removed
# and the blanks at both ends trimmed. Until then the gate logs that it waits, at once and every 60
# seconds, and reads both files every second. The gate reads the store and writes nothing, to the
# store or anywhere else.

set -u

usage() {
	printf 'start-gate: %s\nusage: start-gate <store_dir> <server_name> <pod_release_file> <bootstrap_release_file>\n' "$1" >&2
	exit 2
}

[ -n "${1-}" ] || usage 'missing <store_dir>'
[ -n "${2-}" ] || usage 'missing <server_name>'
[ -n "${3-}" ] || usage 'missing <pod_release_file>'
[ -n "${4-}" ] || usage 'missing <bootstrap_release_file>'
[ "$#" -eq 4 ] || usage "takes 4 arguments, was given $#"
store_dir=$1
server_name=$2
pod_release_file=$3
bootstrap_release_file=$4

data_file=
if [ -d "$store_dir/jetstream" ]; then
	data_file=$(find "$store_dir/jetstream" -type f 2>/dev/null | head -n 1)
fi
if [ -n "$data_file" ]; then
	printf 'nats-server passes the start gate: its store holds JetStream data server=%s store_dir=%s data_file=%s\n' \
		"$server_name" "$store_dir" "$data_file"
	exit 0
fi

# recovery_id FILE prints the recovery id FILE holds, or nothing where there is no FILE.
recovery_id() {
	if [ -f "$1" ]; then
		tr -d '\r\n' <"$1" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//'
	fi
}

# released_by SOURCE FILE logs the release FILE gives and succeeds where FILE holds a recovery id.
released_by() {
	id=$(recovery_id "$2")
	[ -n "$id" ] || return 1
	printf 'nats-server passes the start gate on a recovery release source=%s file=%s recovery_id=%s server=%s store_dir=%s\n' \
		"$1" "$2" "$id" "$server_name" "$store_dir"
}

# released succeeds where a release file holds a recovery id, the pod's first.
released() {
	released_by pod "$pod_release_file" || released_by bootstrap "$bootstrap_release_file"
}

released && exit 0
waited=0
while :; do
	if [ "$((waited % 60))" -eq 0 ]; then
		printf 'nats-server waits at the start gate server=%s store_dir=%s\n' "$server_name" "$store_dir"
	fi
	sleep 1
	waited=$((waited + 1))
	released && exit 0
done
`
