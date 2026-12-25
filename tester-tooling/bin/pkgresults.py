#!/usr/bin/env python3
"""pkgresults.py TAG...: for each package Job TAG, each label's status from Bazel's summary lines in logs/TAG.log
(PASSED, FAILED, TIMEOUT, FAILED TO BUILD, NO STATUS, or NONE where the log names no status for it, as after an
eviction or a kill). Prints "status label tag"."""
import re
import sys
from pathlib import Path

d = Path('/legion/scratch/tmp/tester9444/logs')
rows = {l.split()[2]: l.split(None, 4)[4] for l in (d / 'exits').read_text().splitlines() if len(l.split()) > 4}
for tag in sys.argv[1:]:
    labels = rows.get(tag, 'pkg:').split(':', 1)[1].split() if rows.get(tag, '').startswith('pkg:') else []
    text = (d / (tag + '.log')).read_text(errors='replace') if (d / (tag + '.log')).exists() else ''
    for label in labels:
        m = re.findall(r'^%s\s+(PASSED|FAILED TO BUILD|FAILED|TIMEOUT|NO STATUS|FLAKY)' % re.escape(label), text, re.M)
        print(m[-1] if m else 'NONE', label, tag)
