#!/usr/bin/env bash
# Experiment load, as same-table-load.sh, but each reader first evicts embeddings from shared
# buffers (pg_buffercache_evict_relation) and then scans it, so each scan reads its blocks from
# outside shared buffers, as a sibling search does on a server whose buffers other tests churn.
# It creates the pg_buffercache extension in each test database it attaches to, which only the
# named test binary uses (its connections carry the application_name).
#
#   same-table-evict-load.sh <application_name> <readers per database>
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
		psql "$server/$db?sslmode=disable" -qAtc "create extension if not exists pg_buffercache" >/dev/null 2>&1
		echo "$(date -u +%H:%M:%S) evicting and reading $db's embeddings ($pages pages) with $readers readers"
		for _ in $(seq "$readers"); do
			(
				while psql "$server/$db?sslmode=disable&application_name=zz-same-table-load" -qAtc "set max_parallel_workers_per_gather = 0; select pg_buffercache_evict_relation('public.embeddings'::regclass); select count(*) from public.embeddings" >/dev/null 2>&1; do :; done
			) &
		done
	done
	sleep 1
done
