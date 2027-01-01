#!/usr/bin/env bash
# people-clones-each.sh BASE LABEL...: people-timed-losscipher-each.sh, then for each target the storetest clones line, the number and the sum of its top-level tests, and the processors it saw
set -uo pipefail
bash wipcheck/people-timed-losscipher-each.sh "$@"; e=$?
echo "NPROC $(nproc)"
find -L "$TMPDIR/bazel" -path '*testlogs*' -name test.log 2>/dev/null | while read -r l; do echo "CLONES ${l##*testlogs/} $(tr -d '\026' <"$l" | grep -a 'storetest clones:' | tail -1)"; done
find -L "$TMPDIR/bazel" -path '*testlogs*' -name test.xml 2>/dev/null >/tmp/xmls; python3 -I - <<'PY'
import re
for x in open('/tmp/xmls').read().split():
    t = open(x, errors='replace').read(); r = [(float(re.search(r'\btime="([0-9.]+)"', m).group(1)), re.search(r'\bname="([^"]*)"', m).group(1)) for m in re.findall(r'<testcase [^>]*>', t) if 'time="' in m]
    top = sorted((s for s, n in r if '/' not in n), reverse=True); print('SUM', x.split('testlogs/')[-1][:-9], len(top), 'top-level tests', round(sum(top), 1), 's; over 5 s', len([s for s in top if s > 5]), 'with', round(sum(s for s in top if s > 5), 1), 's')
PY
exit "$e"
