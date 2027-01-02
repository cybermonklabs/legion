#!/bin/bash
# usage: miss.sh <pushed commit> <tag> <group...>: runs the labels of miss.<group>.txt, each group in a Job; starts a group once the one before has its Job
cd "$(dirname "$0")"; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; C=$1 tag=$2; shift 2
for g in "$@"; do f=rt-miss-$tag-$g; rm -f $f.log.client
  ( for try in 1 2; do LINES_MAX=90 ./rt.sh $C $f.log - $(cat miss.$g.txt) > $f.sum 2>&1; grep -qE '^exit (0|3|78)' $f.sum && break; sleep 45; done
    echo "$(date -u +%H:%M:%S) $g ended: $(head -1 $f.sum), passed $(tr -d '\026' < $f.log | grep -acE '^//.*PASSED in') of $(wc -l < miss.$g.txt)$(tr -d '\026' < $f.log | grep -aE '^//.*(FAILED|TIMEOUT)' | sort -u | cut -c1-140 | sed 's/^/ RED /' | tr '\n' ';')" >> miss-$tag.log ) &
  for n in $(seq 1 60); do sleep 3; grep -aqE 'job builds/|^exit|refus' $f.log.client 2>/dev/null && break; done
  echo "$(date -u +%H:%M:%S) $g started: $(grep -aoE 'job builds/[a-z0-9-]+' $f.log.client | head -1)" >> miss-$tag.log
done; wait; cat miss-$tag.log
