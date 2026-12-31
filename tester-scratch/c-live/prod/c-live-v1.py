#!/usr/bin/env python3
"""INFRA-9586, check c-live: read production's outbox. Reads only.

  c-live.py --since 2026-12-30T01:30:00Z [--until <RFC 3339, default now>] [--metric <name>_count] [--json out.json]
            [--project theorem-agent-staging]

It needs gcloud, signed in as the pod's own account, and curl. It prints
(1) the 5-minute counts of answered sends, with each point at 0 or missing,
(2) each take of the publisher hold with its delay after the release before it,
(3) the pods that wrote the lines.
Part 3 of the check, the comment that reaches this session, is done by hand: see README.md.
"""
import argparse, datetime as dt, json, re, subprocess, sys, urllib.parse

PROJECT = 'theorem-agent-infra'

def prom():
    return f'https://monitoring.googleapis.com/v1/projects/{PROJECT}/location/global/prometheus/api/v1/'

LINES = '("took the publisher hold" OR "released the publisher hold" OR "lost the publisher hold")'
WHERE = 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch"'

def when(text):
    text = text.replace('Z', '+00:00')
    text = re.sub(r'\.(\d{6})\d*', r'.\1', text)
    return dt.datetime.fromisoformat(text)

def stamp(moment):
    return moment.astimezone(dt.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')

def logs(match, since, until, limit=5000, order='asc'):
    query = f'{WHERE} AND {match} AND timestamp>="{stamp(since)}" AND timestamp<="{stamp(until)}"'
    run = subprocess.run(['gcloud', 'logging', 'read', query, '--project', PROJECT, f'--limit={limit}', f'--order={order}', '--format=json'], capture_output=True, text=True, timeout=300)
    if run.returncode:
        sys.exit('gcloud logging read failed: ' + run.stderr[-800:])
    rows = json.loads(run.stdout or '[]')
    if len(rows) == limit and order == 'asc':
        sys.exit(f'{limit} rows came back, so the list may be cut: shorten the span')
    return rows

def fields(row):
    text = row.get('textPayload') or json.dumps(row.get('jsonPayload') or {})
    found = dict(re.findall(r'(\w+)=("(?:[^"\\]|\\.)*"|\S+)', text))
    found = {key: value.strip('"') for key, value in found.items()}
    if row.get('jsonPayload'):
        found.update({key: str(value) for key, value in row['jsonPayload'].items()})
    found['pod'] = row['resource']['labels'].get('pod_name')
    found['logged'] = row['timestamp']
    return found

def series(expression, since, until, step=60):
    url = prom() + 'query_range?' + urllib.parse.urlencode({'query': expression, 'start': since.timestamp(), 'end': until.timestamp(), 'step': step})
    run = subprocess.run(['sh', '-c', 'printf "Authorization: Bearer %s" "$(gcloud auth print-access-token 2>/dev/null)" | curl -sS -m 90 -H @- "$1"', 'x', url], capture_output=True, text=True, timeout=120)
    answer = json.loads(run.stdout)
    if answer.get('status') != 'success':
        sys.exit('the metric query failed: ' + run.stdout[:800])
    return {int(at): float(value) for result in answer['data']['result'] for at, value in result['values']}

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--since', required=True)
    parser.add_argument('--until')
    parser.add_argument('--metric', default='envoy_dispatch_outbox_publish_round_trip_seconds_count')
    parser.add_argument('--json')
    parser.add_argument('--project', default=PROJECT, help='theorem-agent-staging for staging')
    args = parser.parse_args()
    globals()['PROJECT'] = args.project
    since = when(args.since)
    until = when(args.until) if args.until else dt.datetime.now(dt.timezone.utc)

    points = series(f'sum(increase({args.metric}[5m]))', since, until)
    expected = range(int(since.timestamp()), int(until.timestamp()) + 1, 60)
    missing = [at for at in expected if at not in points]
    zero = [at for at, value in points.items() if value <= 0]
    show = lambda at: dt.datetime.fromtimestamp(at, dt.timezone.utc).strftime('%H:%M:%SZ')
    print(f'(1) sum(increase({args.metric}[5m])), one point a minute, {stamp(since)} to {stamp(until)}')
    print(f'    points {len(points)}, smallest {min(points.values()) if points else None}, at 0: {[show(a) for a in zero]}, without a value: {[show(a) for a in missing]}')
    print('    A point at 0 or without a value counts against the check only if its five minutes hold a committed event: look for one in Dispatch.')

    rows = [fields(row) for row in logs(LINES, since - dt.timedelta(hours=6), until)]
    takes = sorted((r for r in rows if 'took the publisher hold' in r.get('msg', '') and 'started' in r), key=lambda r: when(r['started']))
    ends = [r for r in rows if 'took the publisher hold' not in r.get('msg', '')]
    out, worst = [], None
    for index, take in enumerate(takes):
        if index == 0:
            continue
        earlier = takes[index - 1]
        began = when(take['started'])
        own = [e for e in ends if e.get('instance') == earlier.get('instance') and 'stopped_by' in e and when(earlier['started']) <= when(e['stopped_by'])]
        own = min(own, key=lambda e: when(e['stopped_by'])) if own else None
        row = {'started': take['started'], 'pod': take['pod'], 'earlier_pod': earlier['pod']}
        if own:
            row.update(stopped_by=own['stopped_by'], reason=own.get('reason'), line=own.get('msg'), delay_s=round((began - when(own['stopped_by'])).total_seconds(), 3))
        else:
            row.update(stopped_by=None, note='the earlier holder wrote no end line: read its last sent-batch line', delay_s=None)
            last = logs(f'resource.labels.pod_name="{earlier["pod"]}" AND "sent batch"', when(earlier['started']), began + dt.timedelta(seconds=30), limit=1, order='desc')
            if last:
                row['last_sent_batch'] = last[0]['timestamp']
                row['after_last_batch_s'] = round((began - when(last[0]['timestamp'])).total_seconds(), 3)
        if began >= since:
            out.append(row)
            if row['delay_s'] is not None:
                worst = max(worst or 0, row['delay_s'])
    print(f'(2) takes since {stamp(since)}: {len(out)}; longest delay after a stated stop: {worst} s; over 10 s: {[r for r in out if r["delay_s"] is not None and r["delay_s"] > 10]}')
    for row in out:
        print('    ' + json.dumps(row))
    late = [e for e in ends if when(e['logged']) >= since and 'lost the publisher hold' in e.get('msg', '')]
    print(f'    lines "lost the publisher hold": {len(late)}')
    for row in late[:20]:
        print('    ' + json.dumps({k: row.get(k) for k in ('logged', 'pod', 'reason', 'err', 'error', 'stopped_by')}))

    pods = sorted({r['pod'] for r in rows if when(r['logged']) >= since})
    print(f'(3) pods that wrote these lines: {pods}')
    if args.json:
        json.dump({'since': stamp(since), 'until': stamp(until), 'metric': args.metric, 'points': points, 'takes': out, 'lost': late, 'pods': pods}, open(args.json, 'w'), indent=1)

main()
