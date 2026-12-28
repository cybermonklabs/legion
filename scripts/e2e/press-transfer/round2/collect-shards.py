import collections
import json
from pathlib import Path
import shutil
import subprocess
import sys
from urllib.parse import unquote, urlsplit
from xml.etree import ElementTree as ET


def need(condition, message):
    if not condition:
        raise ValueError(message)


def output_path(uri, target, name):
    parsed = urlsplit(uri)
    need(parsed.scheme == 'file' and not parsed.netloc, f'{target}: non-local {name} URI')
    path = Path(unquote(parsed.path))
    need(path.is_absolute() and 'testlogs' in path.parts and target in path.parts,
         f'{target}: wrong test output path {path}')
    need(path.is_file(), f'{target}: output {path} is missing')
    return path


def read_event_objects(path):
    return [json.loads(line) for line in path.read_text().splitlines() if line]


def specs(node):
    yield from node.get('specs', [])
    for suite in node.get('suites', []):
        yield from specs(suite)


def receipt_keys(report):
    for spec in specs(report):
        for test in spec['tests']:
            results = test['results']
            yield (test['projectName'], Path(spec['file']).name, spec['title']), test['status'], results


def report_group(directory, number, files):
    prefix = f'full-shard-{number}'
    report = json.loads((directory / 'playwright-report.json').read_text())
    xml = ET.parse(directory / 'test.xml')
    rows = []
    keys = collections.Counter()
    for key, outcome, results in receipt_keys(report):
        keys[key] += 1
        rows.append({'project': key[0], 'file': key[1], 'title': key[2],
                     'outcome': outcome, 'attempts': [
                         {'status': r.get('status'), 'duration_ms': r.get('duration'),
                          'retry': r.get('retry')} for r in results]})
    listed = xml.findall('.//testcase')
    xml_keys = collections.Counter((Path(case.get('classname', '')).name, case.get('name', ''))
                                   for case in listed)
    json_keys = collections.Counter((file, f'[{project}] {title}')
                                    for project, file, title in keys.elements())
    ran = [json.loads(line) for line in (directory / f'{prefix}.ran.jsonl').read_text().splitlines()]
    selected = [json.loads(line) for line in (directory / f'{prefix}.selection.jsonl').read_text().splitlines()]
    browser_count = int((directory / f'{prefix}.txt').read_text().strip())
    group = {'number': number, 'playwright_count': len(rows), 'xml_count': len(listed),
             'selected_before_split': len(selected), 'launcher_ran_count': len(ran),
             'launcher_count': browser_count, 'stats': report['stats'], 'rows': rows}
    (directory / 'cases.json').write_text(json.dumps(group, indent=2) + '\n')
    need(rows and listed and selected and ran, f'{prefix}: UNKNOWN empty case enumeration')
    need(set(file for _, file, _ in keys) == files and {Path(row[1]).name for row in selected} == files,
         f'{prefix}: wrong group files')
    need(browser_count == len(rows) == len(listed) == len(ran) and all(v == 1 for v in keys.values()),
         f'{prefix}: browser, XML, launcher or unique case totals differ')
    # JUnit may include a describe prefix in the name. Require a one-to-one match in every file.
    xml_unmatched = xml_keys.copy()
    for (file, name), count in json_keys.items():
        project, title = name.split('] ', 1)
        matching = [entry for entry, n in xml_unmatched.items() if n == count and entry[0] == file
                    and entry[1].startswith(project + '] ') and
                    (entry[1] == name or entry[1].endswith(' › ' + title))]
        need(len(matching) == 1, f'{prefix}: xUnit identity mismatch for {file} {name!r}')
        del xml_unmatched[matching[0]]
    need(not xml_unmatched, f'{prefix}: extra xUnit identities')
    need(not report['errors'] and report['stats']['expected'] == len(rows) and
         all(report['stats'][key] == 0 for key in ('skipped', 'unexpected', 'flaky')) and
         not any(case.find(child) is not None for case in listed for child in ('skipped', 'failure', 'error'))
         and all(row['outcome'] == 'expected' and len(row['attempts']) == 1 and
                 row['attempts'][0]['status'] == 'passed' and row['attempts'][0]['retry'] == 0 for row in rows),
         f'{prefix}: browser cases did not all pass once')
    return group


def copy_results(root, dispatch):
    phase = root.name
    groups = {
        '1074': {'margin-kind-switch.e2e.ts', 'margin.e2e.ts', 'writer-spelling.e2e.ts'},
        '1002': {'address-links.e2e.ts', 'list-item-heading.e2e.ts', 'load-settled.e2e.ts',
                 'margin-card-stack.e2e.ts', 'poll-cut-role-states.e2e.ts'},
        '2059': {'issue-page-dashboard.e2e.ts'},
        '2060': {'issue-page-dashboard.e2e.ts'},
    }
    if phase == 'main':
        del groups['1074']
    events = read_event_objects(root / 'bep.json')
    labels = {f'//packages/dispatch:e2e_full_shard_{number}': number for number in groups}
    for kind in ('testResult', 'testSummary'):
        seen = collections.Counter(event['id'][kind]['label'].removeprefix('@@') for event in events
                                   if kind in event.get('id', {}))
        need(seen == {label: 1 for label in labels}, f'{phase}: UNKNOWN wrong {kind} enumeration {seen}')
    errors = []
    for label, number in labels.items():
        target = label.split(':')[1]
        directory = root / number
        directory.mkdir()
        try:
            result, = [event for event in events if event.get('id', {}).get('testResult', {}).get('label', '').removeprefix('@@') == label]
            summary, = [event['testSummary'] for event in events if event.get('id', {}).get('testSummary', {}).get('label', '').removeprefix('@@') == label]
            data = result['testResult']
            (directory / 'bep-result.json').write_text(json.dumps({'result': result, 'summary': summary}, indent=2) + '\n')
            prefix = f'full-shard-{number}'
            desired = {'test.log', 'test.xml', f'test.outputs/blob-report/report-{prefix}.zip'} | {
                f'test.outputs/rows/{prefix}.{suffix}' for suffix in ('selection.jsonl', 'ran.jsonl', 'txt', 'seconds')}
            copies = [item for item in data['testActionOutput'] if item.get('name') in desired]
            need(collections.Counter(item['name'] for item in copies) == {name: 1 for name in desired},
                 f'{target}: UNKNOWN missing or duplicate BEP output names')
            for item in copies:
                path = output_path(item['uri'], target, item['name'])
                shutil.copyfile(path, directory / Path(item['name']).name)
            blob_dir = directory / 'blob'
            blob_dir.mkdir()
            (directory / f'report-{prefix}.zip').rename(blob_dir / f'report-{prefix}.zip')
            with (directory / 'merge-report.log').open('wb') as log:
                subprocess.run(['env', f'PLAYWRIGHT_JSON_OUTPUT_FILE={directory / "playwright-report.json"}',
                                'node', 'node_modules/@playwright/test/cli.js', 'merge-reports',
                                '--reporter=json', str(blob_dir)], cwd=dispatch, stdout=log,
                               stderr=subprocess.STDOUT, check=True)
            group = report_group(directory, number, groups[number])
            need(data['status'] == 'PASSED' and summary['overallStatus'] == 'PASSED' and
                 summary['attemptCount'] == 1 and result['id']['testResult']['attempt'] == 1 and
                 not data.get('cachedLocally') and not data.get('executionInfo', {}).get('cachedRemotely'),
                 f'{target}: expected one uncached pass')
            print(f'{phase} {label}: {group["playwright_count"]} browser cases matched xUnit, '
                  f'{summary["totalRunDuration"]}', flush=True)
        except (OSError, ValueError, KeyError, subprocess.SubprocessError, ET.ParseError) as error:
            errors.append(str(error))
            print(f'{phase} {label}: {error}', file=sys.stderr, flush=True)
    return not errors


def compare(root):
    def group(phase, number):
        return json.loads((root / phase / str(number) / 'cases.json').read_text())

    dashboard = {}
    for number in (1002, 2059, 2060):
        main = group('main', number)
        head = group('candidate', number)
        def keys(rows):
            return collections.Counter((row['project'], row['file'], row['title']) for row in rows)
        a, b = keys(main['rows']), keys(head['rows'])
        need(a and a == b, f'{number}: candidate membership changed, removed={a-b}, added={b-a}')
        if number != 1002:
            dashboard[number] = a
        print(f'{number}: {len(a)} identical exact-main and candidate case identities', flush=True)
    need(not (dashboard[2059].keys() & dashboard[2060].keys()), 'Dashboard split ran overlapping cases')
    rows = group('candidate', 1074)['rows']
    for title in ('the Spec margin reads its thread and replies without downloading unanchored comments',
                  'a comment a verified service token wrote names its service account in the margin'):
        need(sum(row['project'] == 'chromium' and row['file'] == 'margin.e2e.ts' and row['title'] == title
                 for row in rows) == 1, f'1074: original Chromium row missing or duplicated: {title}')
    return True


try:
    evidence = Path(sys.argv[1]).resolve()
    ok = compare(evidence) if sys.argv[2] == 'compare' else copy_results(evidence, sys.argv[2])
except (OSError, ValueError, KeyError) as exc:
    sys.exit(f'Receipt gate: {exc}')
sys.exit(0 if ok else 1)
