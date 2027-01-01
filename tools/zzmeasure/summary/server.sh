#!/usr/bin/env bash
# d/server.sh start|stop: a PostgreSQL server of this issue's own, on a socket under $ZZ_HOME and port 55784, whose superuser is this user
B=${ZZ_HOME:?}; P=/usr/lib/postgresql/18/bin; D=$B/pg
case $1 in
start) [ -d $D ] || $P/initdb -D $D -U postgres -A trust -E UTF8 --locale-provider=libc --locale=C.UTF-8 > $B/initdb.log 2>&1 || { tail -5 $B/initdb.log; exit 1; }
  $P/pg_ctl -D $D -w -t 60 -l $B/pg.log -o "-c listen_addresses=127.0.0.1 -c port=55784 -c unix_socket_directories=$B -c shared_buffers=512MB -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_wal_size=4GB -c max_connections=60 -c max_parallel_workers_per_gather=0" start | tail -1;;
stop) $P/pg_ctl -D $D -m fast stop | tail -1;;
esac
