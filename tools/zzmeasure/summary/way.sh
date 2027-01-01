#!/usr/bin/env bash
# way.sh <name> <database> [replacements.json]: links in of SHAPE-1 cold and warm; pages by table and index
B=${ZZ_HOME:?}; mkdir -p $B/ways
ZZ_DSN="postgres://postgres@127.0.0.1:55784/$2?sslmode=disable" ZZ_OUT=$B/ways/$1 ZZ_REPLACE=${3:-} $B/refs.test -test.run '^TestZZCold2$' -test.v 2>&1 | grep -E 'ANSWER|FAIL|_test.go' | cut -c1-300
for p in cold warm; do [ -f $B/ways/$1.$p.json ] && { echo "== $1 $p"; python3 -I $B/explain.py $B/ways/$1.$p.json; }; done
