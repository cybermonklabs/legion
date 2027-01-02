#!/bin/bash
# why.sh <log> : for each failed test, the lines of its own before the FAIL that say what was wrong
tr '\r' '\n' < "$1" | grep -avE 'storetest: |cloned from|level=(INFO|WARN)|NOT REACHED|^ROW | ROW |sends judged|goroutine|^\s+/|^\s+packages/|created by|store_tuples_test|the page of' > /tmp/why.$$
grep -anE '^ *--- FAIL|^panic:' /tmp/why.$$ | cut -d: -f1 | sed -n '1,14p' | while read -r L; do echo "-----"; sed -n "$((L>7?L-7:1)),$((L+2))p" /tmp/why.$$ | cut -c1-520; done; rm -f /tmp/why.$$
