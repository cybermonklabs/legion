#!/usr/bin/env python3
"""Count the listener's stored GitHub envelopes over one 24-hour log window."""

import argparse
import collections
import datetime as dt
import json
import re
import subprocess
import sys
import time

# An issue's branch or a task branch of its plan (packages/daemon/internal/claim/branch.go,
# BranchTask) as a push subject spells it: the subject segment turns each dot into an underscore,
# so legion/<KEY>.<slug>.<give> arrives as legion/<KEY>_<slug>_<give>.
ISSUE_BRANCH = re.compile(r'legion/[A-Z][A-Z0-9]*-[0-9]+(?:_[a-z0-9][a-z0-9-]{0,39}(?:_(?:[2-9]|[1-9][0-9]+))?)?')
# The words of a slug's shape that are no task's slug (claim.notSlugs).
NOT_TASK_BRANCH = re.compile(r'_(?:lock|removing|join)(?:_|$)')


def parse_time(value):
    if not isinstance(value, str):
        raise ValueError(f'invalid UTC timestamp: {value!r}')
    match = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z', value)
    if match is None:
        raise ValueError(f'invalid UTC timestamp: {value!r}')
    whole = dt.datetime.strptime(match.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=dt.timezone.utc)
    return int(whole.timestamp()) * 1_000_000_000 + int((match.group(2) or '').ljust(9, '0'))


def format_time(value):
    seconds, nanos = divmod(value, 1_000_000_000)
    return dt.datetime.fromtimestamp(seconds, dt.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S') + f'.{nanos:09d}Z'


def category(subject):
    parts = subject.split('.')
    if len(parts) < 5 or parts[:2] != ['notifications', 'github']:
        raise ValueError(f'invalid GitHub subject: {subject!r}')
    kind = parts[4]
    if kind == 'default_branch' and len(parts) > 5 and parts[5] == 'workflow':
        return 'default_branch_workflow'
    if kind in ('workflow', 'job', 'merge_group', 'mention'):
        return kind
    if kind == 'push' and len(parts) >= 7:
        if parts[5] != 'branch':
            return 'push_other'
        return 'issue_push' if ISSUE_BRANCH.fullmatch(parts[6]) and not NOT_TASK_BRANCH.search(parts[6]) else 'base_push'
    if kind in ('pr', 'issue') and len(parts) >= 6:
        suffix = parts[6] if len(parts) > 6 else ''
        if suffix in ('checks', 'review', 'comment', 'mention'):
            return 'settlement' if suffix == 'checks' else suffix
        return 'pull_request' if kind == 'pr' else 'issue'
    raise ValueError(f'unclassified GitHub subject: {subject!r}')


def matches(subject, filters):
    for pattern in filters:
        regex = '^' + re.escape(pattern).replace(r'\*', '[^.]+').replace('>', '.+') + '$'
        if re.fullmatch(regex, subject):
            return True
    return False


def count_mix(webhook, settlements, start, end, filters, queries):
    lower, upper = parse_time(start), parse_time(end)
    if upper - lower != 86400 * 1_000_000_000:
        raise ValueError('window must be exactly 24 hours')
    if not filters or not queries:
        raise ValueError('subject filters and queries are required')
    counts = collections.Counter()
    subjects = collections.Counter()

    def add(subject):
        if not matches(subject, filters):
            return
        counts[category(subject)] += 1
        subjects[subject] += 1

    for entry in webhook:
        at = parse_time(entry.get('timestamp'))
        if not lower <= at < upper:
            continue
        text = entry.get('textPayload')
        if not isinstance(text, str) or not re.search(r'(?:^|\s)result=stored(?:\s|$)', text):
            raise ValueError('webhook log lacks result=stored')
        found = re.search(r'(?:^|\s)topic=(\S+)', text)
        if found is None:
            raise ValueError('webhook log lacks topic')
        add(found.group(1))
    for entry in settlements:
        at = parse_time(entry.get('timestamp'))
        if not lower <= at < upper:
            continue
        payload = entry.get('jsonPayload')
        if not isinstance(payload, dict) or payload.get('msg') != 'checks settlement published':
            raise ValueError('invalid settlement log')
        owner, repo, number = (str(payload.get(key, '')) for key in ('owner', 'repo', 'number'))
        if not owner or not repo or not number.isdecimal():
            raise ValueError('settlement log lacks repository or number')
        add(f'notifications.github.{owner.replace(".", "_")}.{repo.replace(".", "_")}.pr.{number}.checks')
    total = sum(counts.values())
    if not total:
        raise ValueError('no matching GitHub log entries: UNKNOWN')
    return {'from': start, 'to': end, 'filters': filters, 'queries': queries,
            'counts': dict(sorted(counts.items())), 'subjectCounts': dict(sorted(subjects.items())),
            'total': total, 'shares': {key: value / total for key, value in sorted(counts.items())},
            'rate': total / 86400, 'source': 'listener logs; settlement lines count successful publishes, not confirmed stored envelopes'}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--to', help='run start in UTC; defaults to the current time')
    parser.add_argument('--project', required=True, help="the Google Cloud project that holds the production listener's logs")
    parser.add_argument('--subject-filter', action='append', dest='filters')
    args = parser.parse_args()
    end = parse_time(args.to) if args.to else time.time_ns()
    start = end - 86400 * 1_000_000_000
    start_text = format_time(start)
    end_text = format_time(end)
    base = f'resource.labels.namespace_name="envoy" AND resource.labels.container_name="envoy-listener" AND timestamp >= "{start_text}" AND timestamp < "{end_text}"'
    queries = [base + ' AND textPayload:"github published" AND textPayload:"result=stored"',
               base + ' AND jsonPayload.msg="checks settlement published"']
    rows = []
    for query, fields in zip(queries, ('json(timestamp,textPayload)', 'json(timestamp,jsonPayload)')):
        result = subprocess.run(['gcloud', 'logging', 'read', query, '--project', args.project, '--format', fields],
                                capture_output=True, text=True)
        if result.returncode != 0:
            raise ValueError(f'gcloud logging read exited {result.returncode}: {result.stderr.strip()}')
        rows.append(json.loads(result.stdout))
    print(json.dumps(count_mix(rows[0], rows[1], start_text, end_text,
                               args.filters or ['notifications.github.>'], queries), indent=2))


if __name__ == '__main__':
    try:
        main()
    except (ValueError, json.JSONDecodeError) as exc:
        print(f'github mix: {exc}', file=sys.stderr)
        sys.exit(1)
