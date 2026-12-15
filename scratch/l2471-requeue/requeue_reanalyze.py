#!/usr/bin/env python3
# Recomputes each repeat's sign, reference, verdict and timeline from the raw records an unpacked
# artifacts directory holds, with requeue_common.py as it is now, and writes them back into each
# report: requeue_reanalyze.py <results dir>. The drivers compute the same at the end of each run.
import json
import os
import pathlib
import sys

os.environ.setdefault('E6_ROOT', os.environ.get('TMPDIR', '/tmp'))
os.environ.setdefault('E6_TOOLS', os.environ.get('TMPDIR', '/tmp'))
import experiments as e6  # noqa: E402
import requeue_common as rq  # noqa: E402


def driver_events(report):
    zero = report.get('zero') or (report.get('F') or {}).get('zero')
    return [(zero + entry['t'], entry['what']) for entry in report.get('timeline', []) if entry['src'] == 'driver'] if zero else []


def transcript(d):
    return e6.rows(d / 'transcript.timed.jsonl')


def native(path):
    report = json.loads(path.read_text())
    d, f = path.parent, report.get('F')
    if not f:
        return
    markers = report['markers']
    stdout = [(row['mono'], row['line']) for row in e6.rows(d / 'stdout.timed.jsonl')]
    stdin = [(row['mono'], row['frame']) for row in e6.rows(d / 'stdin.jsonl')]
    requests = e6.rows(d / 'model-requests.jsonl')
    rows, hooks = transcript(d), e6.rows(d / 'hooks.jsonl')
    events = driver_events(report)
    sign = rq.sign_a(stdout, f) if report['case'].startswith('a') else rq.sign_b(rows, f)
    ref = sign or rq.reference(report['case'], stdout, f)
    zero = report['zero']
    others = {name: (report.get(name), markers[name]) for name in ('W', 'A', 'S', 'N1', 'N2')}
    report.update(sign=sign, sign_t=None if sign is None else round(sign['mono'] - zero, 3), ref_t=None if ref is None else round(ref['mono'] - zero, 3),
                  timeline=rq.timeline(zero, (f, markers['F']), stdout, stdin, requests, rows, hooks, others, events),
                  verdict=rq.verdict(ref, sign is not None, f, markers['F'], stdout, requests, rows, hooks, stdin))
    path.write_text(json.dumps(report, indent=2) + '\n')


def bridge(path):
    report = json.loads(path.read_text())
    d = path.parent / path.name[:-len('-report.json')]
    item = report.get('F')
    if not item:
        return
    f, markers = item['uuid'], report['markers']
    stdout = []
    for row in e6.rows(d / 'owned-stdout.jsonl'):
        try:
            stdout.append((row['mono'], json.loads(row['native_line'])))
        except (KeyError, ValueError):
            pass
    stdin = [(row['mono'], row['frame']) for row in e6.rows(d / 'controls.jsonl') if row.get('event') == 'write']
    requests = []
    for row in e6.rows(d / 'requests.jsonl'):
        r = rq.request_row(row.get('path', ''), row.get('body') or {}, markers)
        r['mono'] = row['mono']
        requests.append(r)
    rows, hooks = transcript(d), e6.rows(d / 'hooks.jsonl')
    case = report['case']
    sign = rq.sign_a(stdout, f) if case == 'a' else rq.sign_b(rows, f)
    ref = sign or rq.reference(case, stdout, f)
    zero = item['zero']
    others = {key: ((report.get(key) or {}).get('uuid'), markers[key]) for key in ('A', 'N1', 'N2')}
    events = [(zero + entry['t'], entry['what']) for entry in report.get('timeline', []) if entry['src'] == 'driver']
    report.update(sign=sign, sign_t=None if sign is None else round(sign['mono'] - zero, 3), ref_t=None if ref is None else round(ref['mono'] - zero, 3),
                  timeline=rq.timeline(zero, (f, markers['F']), stdout, stdin, requests, rows, hooks, others, events),
                  verdict=rq.verdict(ref, sign is not None, f, markers['F'], stdout, requests, rows, hooks, stdin))
    path.write_text(json.dumps(report, indent=2) + '\n')


def main():
    root = pathlib.Path(sys.argv[1])
    for path in sorted(root.glob('native-*/*/report.json')):
        native(path)
    for path in sorted(root.glob('bridge-*/*-report.json')):
        bridge(path)


if __name__ == '__main__':
    main()
