#!/usr/bin/env python3
"""Read copied Bazel shell logs, not harness-times timestamp artifacts.

Usage:
  bazel_shell_cases.py extract --repo REPO --bep-dir DIR [--bep-dir DIR ...]
      [--label LABEL] [--out FILE]
  bazel_shell_cases.py compare --base BASE.json --head HEAD.json

Without --out, extract writes JSON to stdout. The leading 'extract' is optional.
A heading is context, never an assertion. A log with no assertions remains an
explicit empty result, not a synthetic passing case. Compare retains configuration,
run, attempt and every occurrence inside its (label, shard) report groups.
"""

import argparse
from collections import defaultdict
import json
from pathlib import Path
import re
import sys
from urllib.parse import unquote, urlsplit


DEFAULT_REPO = Path('/legion/workspaces/cybermonklabs/legion/infra-8855')
SUMMARY = re.compile(r'^Results:\s+(\d+) passed,\s+(\d+) failed$')
PART = re.compile(r'^harness\.sh: part (.+)$')
VERDICT = re.compile(r'^verdict (\S+) (PASS|FAIL|INVALID)(?:\s|$)')
SMOKE = re.compile(r'^SMOKE ROLE TAKEOVER (PASS|FAIL)(?::|\s|$)')
ROW = re.compile(r'^(?:\[[^\]]+\]\s*)?(?:begin_row\s*:?[ \t]+|==\s+)(.+)$')


def copied_log(directory, reference):
    uri = urlsplit(reference.get('uri', ''))
    if uri.scheme != 'file' or uri.netloc not in ('', 'localhost') or uri.query or uri.fragment:
        raise ValueError(f'{directory}: test.log must name a local file:// URI: {reference!r}')
    source = unquote(uri.path)
    # action.yml uses ${dir#*/testlogs/}: remove through the FIRST marker.
    prefix, marker, relative = source.partition('/testlogs/')
    del prefix
    if not marker or not relative or relative.startswith('/') or '..' in Path(relative).parts:
        raise ValueError(f'{directory}: test.log URI has no safe testlogs-relative path: {source!r}')
    root = (directory / 'testlogs').resolve()
    path = (root / relative).resolve()
    if not path.is_relative_to(root) or not path.is_file():
        raise ValueError(f'{directory}: copied test.log is missing or escapes testlogs: {path}')
    return path


def read_log(path, classify):
    assertions, contexts, summaries = [], [], []
    heading = None
    part = None
    smoke_row = None
    with path.open(encoding='utf-8', errors='replace') as source:
        for number, raw in enumerate(source, 1):
            line = raw.rstrip('\r\n')
            text = line.strip()
            common = {'raw_line': line, 'line_number': number}
            match = PART.fullmatch(text)
            if match:
                part, heading, smoke_row = match[1], None, None
                contexts.append({'kind': 'harness_part', 'name': part, **common})
            match = ROW.fullmatch(text)
            if match:
                smoke_row = match[1].strip().strip('"')
                contexts.append({'kind': 'begin_row', 'name': smoke_row, **common})
            match = SUMMARY.fullmatch(text)
            if match:
                passed, failed = int(match[1]), int(match[2])
                summaries.append({'heading': heading, 'part': part, 'passed': passed,
                                  'failed': failed, 'total': passed + failed, **common})

            classified = classify(line, heading)
            if classified is not None:
                name, status, is_head = classified
                if is_head:
                    heading = name
                    contexts.append({'kind': 'heading', 'name': name, 'part': part, **common})
                else:
                    # The smoke prints evidence after an em dash; it is not the
                    # row's identity. Retain the classifier's full name as well.
                    stable_name = smoke_row if smoke_row and text.startswith(('PASS:', 'FAIL:')) else name
                    assertions.append({'heading': heading, 'part': part, 'name': stable_name,
                                       'classified_name': name, 'status': status,
                                       'kind': 'assertion', **common})
                    if stable_name == smoke_row:
                        smoke_row = None

            match = VERDICT.match(text)
            if match:
                assertions.append({'heading': heading, 'part': part, 'name': match[1],
                                   'status': match[2].lower(), 'kind': 'verdict', **common})
            match = SMOKE.match(text)
            if match:
                assertions.append({'heading': heading, 'part': part, 'name': 'SMOKE ROLE TAKEOVER',
                                   'status': match[1].lower(), 'kind': 'smoke_verdict', **common})
    return assertions, contexts, summaries


def extract(args):
    repo = args.repo.resolve()
    # Import the existing classifier, not a local copy of its regular expressions.
    sys.dont_write_bytecode = True  # The imported repository remains read-only.
    sys.path.insert(0, str(repo / '.github/scripts'))
    from harness_case_times import classify

    results = []
    labels = set(args.label or [])
    for raw_dir in args.bep_dir:
        directory = raw_dir.resolve()
        with (directory / 'bep.json').open(encoding='utf-8') as source:
            for number, line in enumerate(source, 1):
                try:
                    event = json.loads(line)
                except json.JSONDecodeError as error:
                    raise ValueError(f'{directory}/bep.json:{number}: {error}') from error
                result_id = event.get('id', {}).get('testResult')
                if result_id is None:
                    continue
                label = result_id['label']
                if labels and label not in labels:
                    continue
                payload = event.get('testResult')
                if payload is None:
                    raise ValueError(f'{directory}/bep.json:{number}: {label}: testResult has no payload')
                refs = [r for r in payload.get('testActionOutput', []) if r.get('name') == 'test.log']
                if len(refs) != 1:
                    raise ValueError(f'{directory}/bep.json:{number}: {label}: expected one test.log, got {len(refs)}')
                path = copied_log(directory, refs[0])
                assertions, contexts, summaries = read_log(path, classify)
                configuration = result_id.get('configuration', {})
                if isinstance(configuration, dict):
                    configuration = configuration.get('id')
                if not isinstance(configuration, str) or not configuration:
                    raise ValueError(f'{directory}/bep.json:{number}: {label}: configuration id is missing')
                coordinates = {}
                for key in ('run', 'shard', 'attempt'):
                    value = result_id.get(key)
                    if type(value) is not int or value < 1:
                        raise ValueError(f'{directory}/bep.json:{number}: {label}: invalid {key}: {value!r}')
                    coordinates[key] = value
                execution = ('reused-local' if payload.get('cachedLocally') else
                             'reused-remote' if payload.get('executionInfo', {}).get('cachedRemotely') else
                             'executed')
                results.append({'label': label, 'configuration': configuration, **coordinates,
                                'bep_status': payload.get('status', 'NO_STATUS'), 'execution': execution,
                                'bep_dir': str(directory), 'bep_line_number': number,
                                'test_log_path': str(path), 'assertions': assertions,
                                'contexts': contexts, 'summaries': summaries,
                                'assertion_total': len(assertions)})
    if not results:
        raise ValueError('no matching testResult events; an empty population proves nothing')
    missing = sorted(labels - {row['label'] for row in results})
    if missing:
        raise ValueError(f'labels have no testResult: {missing}')
    return {'schema': 1, 'classifier': str(repo / '.github/scripts/harness_case_times.py'),
            'results': results}


def load(path):
    data = json.loads(path.read_text(encoding='utf-8'))
    if data.get('schema') != 1 or not isinstance(data.get('results'), list) or not data['results']:
        raise ValueError(f'{path}: expected schema 1 and nonempty results')
    return data['results']


def indexed(rows, fields):
    counts = defaultdict(int)
    result = {}
    for row in rows:
        key = tuple(row.get(field) for field in fields)
        counts[key] += 1
        result[(*key, counts[key])] = row
    return result


def compare(args):
    result_fields = ('label', 'shard', 'configuration', 'run', 'attempt')
    assertion_fields = ('part', 'heading', 'kind', 'name')
    before, after = (indexed(load(path), result_fields) for path in (args.base, args.head))
    problems, changes = [], []
    for key, base in before.items():
        where = dict(zip((*result_fields, 'occurrence'), key))
        head = after.get(key)
        if head is None:
            problems.append({'kind': 'missing_result', **where})
            head = {'assertions': [], 'summaries': [], 'assertion_total': 0, 'bep_status': 'ABSENT'}
        if base['bep_status'] == 'PASSED' and head['bep_status'] != 'PASSED':
            problems.append({'kind': 'weakened_bep_status', **where,
                             'base': base['bep_status'], 'head': head['bep_status']})
        old_assertions, new_assertions = (indexed(row['assertions'], assertion_fields) for row in (base, head))
        for assertion_key, assertion in old_assertions.items():
            identity = dict(zip((*assertion_fields, 'assertion_occurrence'), assertion_key))
            current = new_assertions.get(assertion_key)
            if current is None:
                problems.append({'kind': 'missing_assertion', **where, **identity,
                                 'base_line_number': assertion['line_number']})
                if assertion['status'] == 'pass':
                    problems.append({'kind': 'weakened_status', **where, **identity,
                                     'base': 'pass', 'head': 'absent'})
            elif assertion['status'] != current['status']:
                change = {'kind': 'status_change', **where, **identity,
                          'base': assertion['status'], 'head': current['status']}
                changes.append(change)
                if assertion['status'] == 'pass':
                    problems.append({**change, 'kind': 'weakened_status'})
            elif assertion['raw_line'] != current['raw_line']:
                changes.append({'kind': 'assertion_text_change', **where, **identity,
                                'base': assertion['raw_line'], 'head': current['raw_line']})
        if len(head['assertions']) < len(base['assertions']):
            problems.append({'kind': 'decreased_assertion_total', **where,
                             'base': len(base['assertions']), 'head': len(head['assertions'])})
        old_summaries, new_summaries = (indexed(row['summaries'], ('part', 'heading')) for row in (base, head))
        for summary_key, summary in old_summaries.items():
            identity = dict(zip(('part', 'heading', 'summary_occurrence'), summary_key))
            current = new_summaries.get(summary_key)
            if current is None:
                problems.append({'kind': 'missing_summary', **where, **identity, 'base': summary})
            else:
                for total in ('passed', 'failed', 'total'):
                    if current[total] < summary[total]:
                        problems.append({'kind': 'decreased_summary_total', **where, **identity,
                                         'field': total, 'base': summary[total], 'head': current[total]})
    extras = [dict(zip((*result_fields, 'occurrence'), key)) for key in after if key not in before]
    return {'schema': 1, 'matches': not problems, 'problems': problems,
            'changes': changes, 'extra_results': extras}


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest='command', required=True)
    export = sub.add_parser('extract')
    export.add_argument('--repo', type=Path, default=DEFAULT_REPO)
    export.add_argument('--bep-dir', type=Path, action='append', required=True)
    export.add_argument('--label', action='append')
    export.add_argument('--out', type=Path)
    check = sub.add_parser('compare')
    check.add_argument('--base', type=Path, required=True)
    check.add_argument('--head', type=Path, required=True)
    if argv and argv[0].startswith('--') and argv[0] not in ('--help',):
        argv = ['extract', *argv]
    args = parser.parse_args(argv)
    try:
        report = extract(args) if args.command == 'extract' else compare(args)
        text = json.dumps(report, indent=2, ensure_ascii=True) + '\n'
        if args.command == 'extract' and args.out:
            args.out.write_text(text, encoding='utf-8')
        else:
            sys.stdout.write(text)
        return 0 if report.get('matches', True) else 1
    except (OSError, ValueError, KeyError, TypeError, ImportError) as error:
        print(f'bazel_shell_cases: {error}', file=sys.stderr)
        return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
