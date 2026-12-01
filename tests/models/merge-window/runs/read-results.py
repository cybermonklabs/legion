#!/usr/bin/env python3
"""Decodes runner.sh pod logs and reads each run with the pipeline's own quint_verdict.

Usage: decode.py <models.py dir> <README.md> <pod log>...
"""
import base64
import gzip
import json
import re
import sys
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import models  # noqa: E402

entry = json.loads(re.findall(r'```json\n(.*?)\n```', Path(sys.argv[2]).read_text(), re.S)[-1])
props = {p['name']: p for p in entry['properties']}
faults = {f['name']: f['violates'] for f in entry['faults']}
holds = [p for p in entry['properties'] if p['kind'] == 'hold' and not p.get('temporal')]

for path in sys.argv[3:]:
    text = Path(path).read_text(errors='replace')
    for m in re.finditer(r'^=== BEGIN (\S+) (\S+) workers=(\d+).*?fault=(\S+) flags=(.*)$', text, re.M):
        label, began, workers, fault, flags = m.groups()
        end = re.search(rf'^=== END {re.escape(label)} exit=(\d+) seconds=(\d+)', text[m.end():], re.M)
        blob = re.search(rf'^=== LOG {re.escape(label)} gzip-base64 \d+ bytes\n(\S*)\n', text[m.end():], re.M)
        if not end or not blob:
            print(f'{label}: running or cut ({began})')
            continue
        log = gzip.decompress(base64.b64decode(blob.group(1))).decode(errors='replace')
        Path(path).with_name(f'{label}.tlc.log').write_text(log)
        out = models.Output(log, int(end.group(1)), '')
        if '--invariants' in flags:
            verdicts = models.quint_hold_verdicts(out, holds)
            verdict = ', '.join(sorted({v.status for v in verdicts.values()})) or 'combined violated'
        else:
            name = re.search(r'--(?:invariant|temporal|observation)=(\w+)', flags).group(1)
            prop = props.get(name, {'name': name, 'kind': 'hold', 'temporal': '--temporal' in flags})
            v = models.quint_verdict(out, prop, tlc=True)
            verdict = models.fault_verdict(v).status + ' (fault caught)' if fault != 'none' and v.counterexample \
                else v.status
            if fault != 'none' and not v.counterexample:
                verdict = 'NOT CAUGHT: ' + v.status
        states = re.findall(r'([0-9,]+) distinct states found', log)
        depth = re.findall(r'The depth of the complete state graph search is (\d+)', log)
        print(f'{label}: exit={end.group(1)} seconds={end.group(2)} workers={workers} '
              f'distinct={states[-1] if states else "?"} depth={depth[-1] if depth else "?"} verdict={verdict}')
