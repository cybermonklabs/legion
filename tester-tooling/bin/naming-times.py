#!/usr/bin/env python3
"""naming-times.py TAG...: for each empty-hub report, how long after each start began its first line naming a store came, and how long the start ran."""
import json, re, sys
from pathlib import Path
from datetime import datetime
D = Path('/legion/scratch/tmp/tester9444/art')
def ts(x):
    m = re.search(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z', x)
    return datetime.fromisoformat(m.group(1)).timestamp() + float(m.group(2) or 0) if m else None
for tag in sys.argv[1:]:
    for f in sorted(D.glob(tag + '--*/test.log')):
        for m in re.finditer(r'report (\{.*\})$', f.read_text(errors='replace'), re.M):
            r = json.loads(m.group(1))
            if r['hub'] != 'empty':
                continue
            out = []
            for s in r['starts']:
                b, e = ts(s['began']), ts(s['ended'])
                at = [t for t in (ts(l) for l in r['stores_named'] or []) if t and b <= t <= e + 1]
                out.append('named %s ran %.2fs exited %s' % ('%.2fs' % (min(at) - b) if at else '-', e - b, s['exited_before_stop']))
            print(r['process'], r['build'], r['grant'][:14], '|', ' ; '.join(out))
