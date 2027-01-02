import argparse
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
import html
import json
import os
from pathlib import Path
import subprocess
import sys

MAIN_ARTIFACT = 'check-proofs-main'
WORKFLOW = 'check-proofs.yaml'
PROOF_STEP = 'Run named cases and replay their faults'
OUTCOME_ORDER = {'passed': 0, 'absent': 1, 'unknown': 2, 'failed': 3}


def combine(parts, head, map_head, expected, count):
    receipts = {}
    for part in parts:
        index = part['part']
        if (part['head'], part['driver_head'], part['map_head'], part['parts']) != (head, head, map_head, count):
            raise ValueError(f'Part {index} has different proof inputs')
        if index in receipts or not 1 <= index <= count:
            raise ValueError(f'Duplicate or invalid part {index}')
        receipts[index] = part
    missing = sorted(set(range(1, count + 1)) - receipts.keys())
    observations = defaultdict(list)
    for _, part in sorted(receipts.items()):
        for check, result in part['checks'].items():
            if check not in expected:
                raise ValueError(f'Unexpected check {check} in part {part["part"]}')
            observations[check].append(result)
    checks = {}
    for check in sorted(expected):
        legs = observations[check]
        if len({(leg['sha256'], leg['complete'], leg.get('input_digest')) for leg in legs}) > 1:
            raise ValueError(f'Check {check} has different maps between parts')
        if legs:
            state = max(legs, key=lambda leg: OUTCOME_ORDER[leg['outcome']])
            keys = ('outcome', 'reason', 'first_failing_line', 'sha256', 'complete', 'input_digest')
            checks[check] = {key: state.get(key) for key in keys}
            checks[check]['bun'] = any(leg.get('bun') for leg in legs)
        else:
            checks[check] = {'outcome': 'unknown', 'reason': 'NO_RECEIPT', 'first_failing_line': None, 'complete': False}
        if missing:
            checks[check]['complete'] = False
            if checks[check]['outcome'] == 'passed':
                checks[check].update(outcome='unknown', reason='MISSING_PART')
    return {'head': head, 'map_head': map_head, 'parts': count, 'missing_parts': missing, 'checks': checks}


def intervening(first_parent_history, finished):
    for index, commit in enumerate(first_parent_history[1:], 1):
        if commit in finished:
            return commit, list(reversed(first_parent_history[1:index]))
    return None, []


def untested(candidates, proof_started):
    with ThreadPoolExecutor(max_workers=4) as workers:
        verdicts = list(workers.map(proof_started, candidates))
    skipped = [commit for commit, seen in zip(candidates, verdicts) if seen is False]
    unconfirmed = [commit for commit, seen in zip(candidates, verdicts) if seen is not False]
    return skipped, unconfirmed


def gh_json(path, **params):
    fields = [item for key, value in params.items() for item in ('-f', f'{key}={value}')]
    return json.loads(subprocess.check_output(['gh', 'api', '--method', 'GET', path, *fields], text=True))


def proof_started(repo, head):
    try:
        answer = gh_json(f'repos/{repo}/actions/workflows/{WORKFLOW}/runs', event='push', branch='main',
                         head_sha=head, per_page=100)
        if answer['total_count'] > len(answer['workflow_runs']):
            return None
        for run in answer['workflow_runs']:
            url = f'repos/{repo}/actions/runs/{run["id"]}/jobs'
            answer = gh_json(url, filter='all', per_page=100)
            if answer['total_count'] > len(answer['jobs']):
                return None
            for job in answer['jobs']:
                for step in job['steps']:
                    if step['name'] == PROOF_STEP and step.get('started_at') and step.get('conclusion') != 'skipped':
                        return True
            if run['status'] != 'completed':
                return None
        return False
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError):
        return None


def history(repo, head):
    response = gh_json(f'repos/{repo}/actions/artifacts', name=MAIN_ARTIFACT, per_page=100)
    finished = {entry['workflow_run']['head_sha'] for entry in response['artifacts']
                if not entry['expired'] and (entry.get('workflow_run') or {}).get('head_branch') == 'main'}
    revisions = subprocess.check_output(['git', 'rev-list', '--first-parent', head], text=True).splitlines()
    previous, candidates = intervening(revisions, finished)
    skipped, unconfirmed = untested(candidates, lambda commit: proof_started(repo, commit))
    return previous, skipped, unconfirmed


def table_cell(value):
    return html.escape(str(value).splitlines()[0]).replace('|', '&#124;') if value else '—'


def write_summary(report):
    lines = [f"### Check proofs at `{report['head']}`", '', '| Check | Outcome | First failing line |', '| --- | --- | --- |']
    for check, item in report['checks'].items():
        outcome = item['outcome']
        if item.get('reason'):
            outcome += f" ({item['reason']})"
        lines.append(f"| `{check}` | {outcome} | {table_cell(item.get('first_failing_line'))} |")
    if report['missing_parts']:
        lines.extend(['', 'No receipts for parts ' + ', '.join(map(str, report['missing_parts'])) + '.'])
    for key, title in [('untested_commits', 'Untested by main check proofs'),
                       ('unconfirmed_commits', 'No conclusive main receipt')]:
        if report[key]:
            lines.extend(['', f'### {title}', '', *(f'- `{commit}`' for commit in report[key])])
    if report.get('history_error'):
        lines.extend(['', 'Could not read the prior main receipts.'])
    return '\n'.join(lines) + '\n'


def main():
    parser = argparse.ArgumentParser(description='Summarize the packed proofs from a main push.')
    parser.add_argument('--in', dest='source', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--head', required=True)
    parser.add_argument('--map-head', required=True)
    parser.add_argument('--checks', required=True)
    parser.add_argument('--parts', type=int, required=True)
    parser.add_argument('--repo')
    args = parser.parse_args()
    parts = [json.loads(path.read_text()) for path in sorted(args.source.glob('pack-*.json'))]
    report = combine(parts, args.head, args.map_head, args.checks.split(','), args.parts)
    previous, skipped, unconfirmed = None, [], []
    if args.repo:
        try:
            previous, skipped, unconfirmed = history(args.repo, args.head)
        except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
            report['history_error'] = str(error)
    report.update(previous_head=previous, untested_commits=skipped, unconfirmed_commits=unconfirmed)
    summary = write_summary(report)
    args.out.mkdir(parents=True, exist_ok=True)
    (args.out / 'main.json').write_text(json.dumps(report, indent=2) + '\n')
    (args.out / 'main.md').write_text(summary)
    if destination := os.environ.get('GITHUB_STEP_SUMMARY'):
        with Path(destination).open('a', encoding='utf-8') as file:
            file.write(summary)
    if destination := os.environ.get('GITHUB_OUTPUT'):
        with Path(destination).open('a', encoding='utf-8') as file:
            file.write('complete=' + ('false' if report['missing_parts'] else 'true') + '\n')
    return int(bool(report['missing_parts']) or any(item['outcome'] == 'failed' for item in report['checks'].values()))


if __name__ == '__main__':
    sys.exit(main())
