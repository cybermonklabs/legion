#!/usr/bin/env python3
# Prints one markdown table row per repeat: F's sequence (each record that names F, the interrupt,
# and the results of N1 and N2), times in seconds from F's first write, then the verdict.
# report_rows.py <results dir>...
import json
import pathlib
import sys


def event(e):
    src = e['src']
    if src == 'stdin':
        line = e['line']
        if line.get('type') == 'control_request':
            return 'interrupt%s written' % (' send_now' if (line.get('request') or {}).get('send_now') else '') if (line.get('request') or {}).get('subtype') == 'interrupt' else None
        return ('F written' if e['names_F'] else None)
    if src == 'hook':
        return ('hook %s%s' % (e['phase'], ' ' + e['answer'] if e.get('answer') == 'block' else '')) if e['names_F'] else None
    if src == 'model':
        return 'model request holding F' if e['names_F'] else None
    if src == 'transcript':
        line = e['line']
        if line.get('type') == 'queue-operation':
            return 'transcript %s %s' % (line.get('operation'), line.get('reason') or '')
        if line.get('type') == 'user':
            return 'transcript F row' if any('RQF_' in c for c in line.get('content') or []) else 'transcript interruption row (droppedPromptUuids F)'
        if line.get('type') == 'attachment':
            return 'transcript attachment'
        if line.get('type') == 'system':
            return 'transcript block notice'
        return None
    if src == 'stdout':
        line = e['line']
        kind = line.get('type')
        if kind == 'control_response' and 'interrupt' in str((line.get('response') or {}).get('request_id')):
            resp = (line.get('response') or {}).get('response') or {}
            return 'interrupt answer %s' % json.dumps(resp, separators=(',', ':'))[:80].replace('|', '/')
        if kind == 'result' and ('N1' in e['others'] or 'N2' in e['others']) and not e['names_F']:
            return '%s result' % ','.join(e['others'])
        if not e['names_F']:
            return None
        if kind == 'command_lifecycle':
            return line.get('state')
        if kind == 'system' and line.get('subtype') == 'init':
            return 'init'
        if kind == 'system':
            return 'block notice'
        if kind == 'result':
            err = (line.get('errors') or [''])[0].split(':')[0]
            return 'result %s/%s%s' % (line.get('subtype'), line.get('num_turns'), '/' + err if err else '')
        if kind == 'user':
            return 'echo isReplay=%s' % line.get('isReplay')
        if kind == 'assistant':
            return None
    return None


def row(r):
    seq = []
    for e in r.get('timeline', []):
        if e['t'] < -0.001:
            continue
        what = event(e)
        if what:
            seq.append('%s %+.3f' % (what, e['t']))
    v = r.get('verdict') or {}
    models = [e for e in r.get('timeline', []) if e['src'] == 'model']
    held = sum(1 for e in models if e['names_F'])
    sign = 'sign %s at %+.3f' % (r['sign']['kind'][0], r['sign_t']) if r.get('sign') else 'no sign (reference %+.3f)' % r['ref_t']
    ran = {True: '**ran later**', False: 'not run later', None: '?'}[v.get('ran_later')]
    return '| %s | r%s | %s | %s | %d of %d | %s |' % (r['version'], r['repeat'], sign, '; '.join(seq), held, len(models), ran)


def main():
    reports = []
    for root in map(pathlib.Path, sys.argv[1:]):
        reports += [('native', json.loads(p.read_text())) for p in sorted(root.glob('native-*/*/report.json'))]
        reports += [('bridge', json.loads(p.read_text())) for p in sorted(root.glob('bridge-*/*-report.json'))]
    for label, case in sorted({(label, r['case']) for label, r in reports}):
        print('\n#### %s %s\n' % (label, case))
        print('| Pin | Repeat | Sign | Sequence (s from F\'s write) | Model requests holding F | Verdict |')
        print('| --- | --- | --- | --- | --- | --- |')
        for _, r in sorted(((l, r) for l, r in reports if l == label and r['case'] == case), key=lambda x: (x[1]['version'], x[1]['repeat'])):
            print(row(r))


if __name__ == '__main__':
    main()
