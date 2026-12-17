#!/usr/bin/env bash
# Experiment load: read a 390 MB table through 128 MB of shared buffers, again and again, so the
# measured database's pages are evicted between and during runs.
set -u
url='postgres://postgres:dispatch@127.0.0.1:43061/zz_cutratio_pressure?sslmode=disable'
while true; do
	psql "$url" -qAtc "select pg_prewarm('big')" >/dev/null 2>&1
done
