#!/bin/bash
# reds.sh <log>... : the failing tests and what they say, without the database lines
for f in "$@"; do echo "=== $(basename "$f")"; tr '\r' '\n' < "$f" | LC_ALL=C grep -aE -- '--- FAIL|^ +[a-z_0-9]+\.go:[0-9]+:|^panic:|^[0-9T:Z. -]*FAIL: //|fatal error|DATA RACE' | LC_ALL=C grep -avE 'storetest: |cloned from' | cut -c1-360 | awk '!s[$0]++' | sed -n '1,40p'; done
