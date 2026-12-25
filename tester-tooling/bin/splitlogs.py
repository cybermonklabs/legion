#!/usr/bin/env python3
"""splitlogs.py TAG...: for each group Job TAG (auditjob, or pkgjob with several labels), fetch the stored archive
once (size and sha256 checked), then for each label write art/TAG--<target>/test.log and logs/TAG--<target>.log
(the result line reports.py reads), and print "STATUS seconds label": the status of the label's testSummary in the
build events (NONE where the events hold none), its test attempts' summed time, and EMPTY where its log names no
top-level test result."""
import hashlib
import json
import re
import subprocess
import sys
import tarfile
from pathlib import Path

d = Path('/legion/scratch/tmp/tester9444')
rows = {l.split()[2]: l.split(None, 4)[4] for l in (d / 'logs/exits').read_text().splitlines() if len(l.split()) > 4}
for tag in sys.argv[1:]:
    labels = rows.get(tag, 'pkg:')[4:].split()
    text = (d / 'logs' / (tag + '.log')).read_text(errors='replace') + (d / 'logs' / (tag + '.log.client')).read_text(errors='replace')
    out = d / 'art' / tag
    m = re.findall(r'stored ([a-z]+://\S+artifacts\.tar\.gz)[^,]*, (\d+) bytes, sha256 ([0-9a-f]{64})', text)
    if not m:
        uri = re.findall(r'--artifacts: stored as ([a-z]+://\S+artifacts\.tar\.gz)', text)
        size = re.findall(r'--artifacts: \S+ packed, (\d+) bytes, sha256 ([0-9a-f]{64})', text)
        m = [(uri[-1],) + size[-1]] if uri and size else []
    if m and not (out / '.verified').exists():
        uri, size, digest = m[-1]
        out.mkdir(parents=True, exist_ok=True)
        tgz = out / 'artifacts.tar.gz'
        subprocess.run(['gcloud', 'storage', 'cp', '-q', uri, str(tgz)], check=True, capture_output=True)
        data = tgz.read_bytes()
        assert len(data) == int(size) and hashlib.sha256(data).hexdigest() == digest, 'archive of %s does not match its receipt' % tag
        tarfile.open(tgz).extractall(out, filter='data')
        (out / '.verified').write_text(digest)
    summary, secs = {}, {}
    for bep in out.rglob('bep.json'):
        for line in bep.open():
            ev = json.loads(line) if line.strip() else {}
            eid = ev.get('id', {})
            if 'testSummary' in eid:
                summary[eid['testSummary']['label']] = ev.get('testSummary', {}).get('overallStatus')
            elif 'testResult' in eid:
                r = ev.get('testResult', {})
                dur = r.get('testAttemptDuration') or ''
                s = float(dur[:-1]) if dur.endswith('s') else float(r.get('testAttemptDurationMillis') or 0) / 1000
                secs[eid['testResult']['label']] = secs.get(eid['testResult']['label'], 0) + s
    logs = {}
    for f in list(out.rglob('bazel.log')) or [d / 'logs' / (tag + '.log')]:
        parts = re.split(r'^=+ Test output for (//\S+?)(?: \([^\n]*\))?:\s*$', f.read_text(errors='replace'), flags=re.M)
        for label, body in zip(parts[1::2], parts[2::2]):
            logs[label] = body.split('\n' + '=' * 80, 1)[0]
    for f in out.rglob('test.log'):
        label = '//' + re.sub(r'^.*testlogs/', '', str(f.parent)).rsplit('/', 1)[0] + ':' + f.parent.name
        logs.setdefault(label, f.read_text(errors='replace'))
    for label in labels:
        name = '%s--%s' % (tag, label.rsplit(':', 1)[1])
        body = logs.get(label, '')
        (d / 'art' / name).mkdir(parents=True, exist_ok=True)
        (d / 'art' / name / 'test.log').write_text(body)
        status = summary.get(label) or 'NONE'
        (d / 'logs' / (name + '.log')).write_text('%s %s in %.1fs\n' % (label, status, secs.get(label, 0)))
        tests = re.findall(r'^[\x00-\x1f]*--- (?:PASS|FAIL|SKIP): (Test\w+) ', body, re.M)
        print('%-8s %6.1f %s%s%s' % (status, secs.get(label, 0), label, '' if tests else ' EMPTY',
                                     ' SKIP' if re.search(r'^[\x00-\x1f]*--- SKIP: Test\w+ \(', body, re.M) else ''))
