#!/bin/bash
# zz.sh <sql file>: runs it on a fresh copy of the newest migrated template
D=$(psql "$LEGION_TEST_PG_DSN" -Atc "select datname from pg_database where datname like 'dispatch_store_v1%' order by oid desc limit 1")
psql "$LEGION_TEST_PG_DSN" -qAtc "drop database if exists zz_talks" -c "create database zz_talks template \"$D\"" 
U=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit((p.scheme,p.netloc,"/zz_talks",p.query,"")))' "$LEGION_TEST_PG_DSN")
echo "template $D"; psql "$U" -v ON_ERROR_STOP=0 -At -f "$1" 2>&1
