#!/usr/bin/env python3
"""bep-read.py BEP_JSON [LABEL...]: read a Bazel build event file (one JSON event per line) as c-list reads the
PR's ci attempt. For each LABEL: its testSummary status, and each testResult attempt with its status, duration,
cachedLocally and executionInfo.cachedRemotely. Then the summed duration of the LABELs' executed attempts, and the
count of the other tests whose results executed and whose results came from a cache (local or remote)."""
import json
import sys

path, labels = sys.argv[1], sys.argv[2:]
results, summaries = {}, {}
for line in open(path):
    line = line.strip()
    if not line:
        continue
    ev = json.loads(line)
    eid = ev.get('id', {})
    if 'testResult' in eid:
        label = eid['testResult']['label']
        tr = ev.get('testResult', {})
        info = tr.get('executionInfo', {})
        dur = tr.get('testAttemptDuration') or tr.get('testAttemptDurationMillis')
        if isinstance(dur, str) and dur.endswith('s'):
            secs = float(dur[:-1])
        elif dur is not None:
            secs = float(dur) / 1000
        else:
            secs = 0.0
        results.setdefault(label, []).append({
            'status': tr.get('status'), 'secs': secs, 'cachedLocally': bool(tr.get('cachedLocally')),
            'cachedRemotely': bool(info.get('cachedRemotely')), 'strategy': info.get('strategy')})
    elif 'testSummary' in eid:
        summaries[eid['testSummary']['label']] = ev.get('testSummary', {}).get('overallStatus')
total = 0.0
for label in labels:
    rs = results.get(label, [])
    executed = [r for r in rs if not r['cachedLocally'] and not r['cachedRemotely']]
    total += sum(r['secs'] for r in executed)
    print(label, 'summary=%s' % summaries.get(label), 'attempts=%s' % rs)
others = [l for l in results if l not in labels]
ran = [l for l in others if any(not r['cachedLocally'] and not r['cachedRemotely'] for r in results[l])]
cached = [l for l in others if all(r['cachedLocally'] or r['cachedRemotely'] for r in results[l])]
print('labels executed time %.1f s; other tests: %d executed, %d from the cache' % (total, len(ran), len(cached)))
