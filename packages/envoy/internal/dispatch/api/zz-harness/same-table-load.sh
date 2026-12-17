#!/usr/bin/env bash
# Experiment load: for each test database the named test binary's connections are in, read its
# embeddings table again and again with a sequential scan, as a sibling search of the same
# database reads it, so that the measured backend's reads of those blocks meet another backend's.
# Plain reads only: it changes nothing in the test's databases. Pair it with evict-load.sh, which
# pushes the pages out of shared buffers between reads.
#
# The test binary is found by its connections' application_name: run it with
# DISPATCH_TEST_DATABASE_URL='...?sslmode=disable&application_name=<name>' (storetest keeps the
# URL's query for every database it opens). The server sees connections through the container's
# port proxy, so client ports do not identify them.
#
#   same-table-load.sh <application_name> <readers per database>
set -u
application=$1
readers=${2:-4}
server='postgres://postgres:dispatch@127.0.0.1:43061'
declare -A started=()
while true; do
	for db in $(psql "$server/postgres?sslmode=disable" -Atc "select distinct datname from pg_stat_activity where application_name = '$application' and datname like 'dispatch_test_%'"); do
		[ -z "${started[$db]:-}" ] || continue
		pages=$(psql "$server/$db?sslmode=disable" -Atc "select coalesce(pg_relation_size(to_regclass('public.embeddings')), 0) / 8192" 2>/dev/null || echo 0)
		[ "${pages:-0}" -gt 100 ] || continue
		started[$db]=1
		echo "$(date -u +%H:%M:%S) reading $db's embeddings ($pages pages) with $readers readers"
		for _ in $(seq "$readers"); do
			(
				while psql "$server/$db?sslmode=disable&application_name=zz-same-table-load" -qAtc "set max_parallel_workers_per_gather = 0; select count(*) from public.embeddings" >/dev/null 2>&1; do :; done
			) &
		done
	done
	sleep 1
done
