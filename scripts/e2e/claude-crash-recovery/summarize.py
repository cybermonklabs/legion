#!/usr/bin/env python3
"""Prints the facts of a claude-crash-recovery evidence directory, per pin and per row: each row's
outcome and failing assertion, the helper's seams it used, each bridge generation's binary,
processes, capture and restart lines, its journal restore, the row's facts and each negative
control's outcome."""
import json
import sys
from pathlib import Path


def short(value, limit=400):
    text = json.dumps(value, sort_keys=True)
    return text if len(text) <= limit else text[:limit] + '...'


def main(root):
    for pin in sorted(root.glob('native-*')):
        print(f'## {pin.name}')
        inputs = json.loads((pin / 'inputs.json').read_text())
        print('inputs', short({k: inputs[k] for k in ('head', 'version', 'native_sha256', 'bridge_sha256', 'controls')}, 1200))
        summary = pin / 'summary.json'
        results = json.loads(summary.read_text()) if summary.exists() else [
            json.loads(p.read_text()) for p in sorted(pin.glob('*/result.json'))]
        for r in results:
            print(f"### {r['name']}: {r['outcome']}")
            if r.get('error'):
                print('error', r['error'].strip().splitlines()[-1])
            print('  seams', ', '.join(r.get('seams') or []) or 'none')
            for g in r.get('generations', []):
                print('  gen', g['generation'], g.get('binary'),
                      'bridge', (g.get('bridge') or {}).get('pid'), 'native', g['native']['pid'], g['native']['start'],
                      'capture', g.get('capture_id'), 'gone', g.get('native_gone_before_next'))
                for line in g.get('restart_log', []):
                    print('    restart:', line[-220:])
                if g.get('journal_restore'):
                    print('    restore', short(g['journal_restore']))
            for key, value in r.get('facts', {}).items():
                print('  fact', key, short(value))
            for control in r.get('controls', []):
                print('  control', short(control, 900))


if __name__ == '__main__':
    if len(sys.argv) != 2:
        raise SystemExit('usage: summarize.py <evidence directory>')
    main(Path(sys.argv[1]))
