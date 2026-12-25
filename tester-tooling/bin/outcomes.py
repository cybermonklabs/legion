#!/usr/bin/env python3
"""outcomes.py PREFIX...: one line per Job of logs/exits whose tag starts with a PREFIX followed by '-':
its outcome (PASSED, FAILED, REFUSED, TIMEOUT, NO-RESULT, or SH_EXIT=N for an --sh Job), the runner's exit,
the tag, the label, and 'record-not-stored' where the runner could not store its run record (exit 70
after a test that ran). The last line of a tag wins."""
import re
import sys
from pathlib import Path

d = Path('/legion/scratch/tmp/tester9444/logs')
prefixes = tuple(p + '-' for p in sys.argv[1:])
last = {}
for line in (d / 'exits').read_text().splitlines():
    f = line.split(None, 4)
    if len(f) >= 5 and f[2].startswith(prefixes):
        last[f[2]] = f
for tag in sorted(last):
    rc, _, _, _, label = last[tag]
    log = d / (tag + '.log')
    text = log.read_text(errors='replace') if log.exists() else ''
    client = d / (tag + '.log.client')
    ctext = client.read_text(errors='replace') if client.exists() else ''
    note = 'record-not-stored' if 'was not stored' in text else ''
    if label.startswith('sh:'):
        m = re.findall(r'the test command exited (\d+)', text)
        out = 'SH_EXIT=%s' % (m[-1] if m else '?')
    elif 'refused the Job' in text + ctext or 'nothing was submitted' in text + ctext:
        out = 'REFUSED'
    elif re.search(r' PASSED in ', text):
        out = 'PASSED'
    elif re.search(r'FAILED TO BUILD| FAILED in |NO STATUS', text):
        out = 'FAILED'
    elif ' TIMEOUT in ' in text:
        out = 'TIMEOUT'
    else:
        out = 'NO-RESULT'
    print(out, rc, tag, label, note)
