#!/usr/bin/env python3
"""reports.py TAG...: for each Job TAG with a fetched archive under art/TAG, the storeaudit test.log's
top-level test results with their times (cases over 45 s marked), the failing assertion lines, and one line per
report: process, build, hub, grant, writes, stores named, failed readiness reads, unrecorded requests,
observation and account problems, took. Ends with the shard's wall time from the Bazel line."""
import json
import re
import sys
from pathlib import Path

d = Path('/legion/scratch/tmp/tester9444')
for tag in sys.argv[1:]:
    logs = list((d / 'art' / tag).rglob('test.log'))
    if not logs:
        print('=====', tag, 'no test.log')
        continue
    text = logs[0].read_text(errors='replace')
    job = (d / 'logs' / (tag + '.log')).read_text(errors='replace') if (d / 'logs' / (tag + '.log')).exists() else ''
    wall = re.findall(r'(PASSED|FAILED|TIMEOUT) in ([0-9.]+)s', job)
    print('=====', tag, 'bazel', wall[-1] if wall else '?')
    for m in re.finditer(r'^[\x00-\x1f]*--- (PASS|FAIL|SKIP): (Test\w+) \(([0-9.]+)s\)', text, re.M):
        s = float(m.group(3))
        print('  %s %6.1fs %s%s' % (m.group(1), s, m.group(2), '  >45s' if s > 45 else ''))
    for m in re.finditer(r'report (\{.*\})$', text, re.M):
        try:
            r = json.loads(m.group(1))
        except ValueError:
            continue
        writes = sum(len(v) for v in (r.get('writes') or {}).values())
        print('  report %s/%s hub=%s grant=%s writes=%d named=%s readiness_fail=%d unrecorded=%d obs=%s acct=%s took=%s' % (
            r.get('process'), r.get('build'), r.get('hub'), r.get('grant'), writes,
            ','.join(r.get('stores_named') or [])[:120], len(r.get('failed_readiness_reads') or []),
            len(r.get('unrecorded') or []), (r.get('observation_problems') or [''])[0][:120],
            (r.get('account_problems') or [''])[0][:80], r.get('took')))
