import collections
import json
from pathlib import Path
import sys
from xml.etree import ElementTree as ET


def need(ok, message):
    if not ok:
        raise ValueError(message)


def read_rows(file):
    return collections.Counter((row[0], Path(row[1]).name, *row[2:])
                               for row in map(json.loads, file.read_text().splitlines()))


def browser_rows(suite, describes):
    for spec in suite.get('specs', []):
        for test in spec['tests']:
            key = (test['projectName'], Path(spec['file']).name, *describes, spec['title'])
            yield key, test
    for child in suite.get('suites', []):
        yield from browser_rows(child, (*describes, child['title']))


def xunit_name(key):
    return key[1], f'[{key[0]}] ' + ' › '.join(key[2:])


def one_phase(root, phase, numbers):
    done = {}
    for number in numbers:
        prefix = f'full-shard-{number}'
        directory = root / phase / str(number)
        registered = read_rows(directory / f'{prefix}.selection.jsonl')
        ran = read_rows(directory / f'{prefix}.ran.jsonl')
        pw = json.loads((directory / 'playwright-report.json').read_text())
        entries = [entry for suite in pw['suites'] for entry in browser_rows(suite, ())]
        matched = collections.Counter(key for key, _ in entries)
        xml = ET.parse(directory / 'test.xml')
        declared = xml.findall('.//testcase')
        junit = collections.Counter((Path(test.attrib['classname']).name, test.attrib['name']) for test in declared)
        where = f'{phase} {number}'
        need(all((registered, ran, matched, junit)), f'{where}: UNKNOWN empty population')
        need(all(count == 1 for rows in (registered, ran, matched, junit) for count in rows.values()),
             f'{where}: duplicate registered or executed identities')
        need(matched == ran, f'{where}: browser JSON and launcher identities differ: {matched-ran} {ran-matched}')
        expected = collections.Counter(xunit_name(key) for key in matched.elements())
        need(expected == junit, f'{where}: xUnit identities differ: {expected-junit} {junit-expected}')
        if number in (1002, 1074):
            need(ran == registered, f'{where}: unsplit selection differs: {registered-ran} {ran-registered}')
        xunit = {(Path(test.attrib['classname']).name, test.attrib['name']): test for test in declared}
        results = {}
        for key, test in entries:
            need(len(test['results']) == 1 and test['results'][0]['retry'] == 0,
                 f'{where}: {key} is missing or retried')
            attempt, = test['results']
            receipt = xunit[xunit_name(key)]
            status = attempt['status']
            expected_xml = ('skipped' if receipt.find('skipped') is not None else
                            'failed' if any(receipt.find(child) is not None for child in ('failure','error')) else 'passed')
            need(status == expected_xml, f'{where}: status mismatch on {key}: {status} / {expected_xml}')
            if status != 'skipped':
                need(abs(float(receipt.attrib['time']) * 1000 - attempt['duration']) < 0.001,
                     f'{where}: duration mismatch on {key}')
            results[key] = status
            print(f'{where}\t{status}\t{attempt["duration"]} ms\t' + ' › '.join(key))
            if status == 'failed':
                print(f'{where} failure: {attempt["error"]["message"]}')
            if number == 1074 and key[-1].startswith('the Spec margin reads its thread and replies'):
                for item in attempt.get('stdout', []):
                    if 'Spec margin:' in item.get('text',''):
                        print(item['text'].strip())
        group = json.loads((directory / 'bep-result.json').read_text())
        summary = group['summary']
        status_counts = collections.Counter(results.values())
        need(not pw['errors'] and status_counts['passed'] == pw['stats']['expected'] and
             status_counts['failed'] == pw['stats']['unexpected'] and status_counts['skipped'] == pw['stats']['skipped'] and
             pw['stats']['flaky'] == 0 and sum(status_counts.values()) == len(results),
             f'{where}: CASE outcomes or launcher failure differ from Playwright totals')
        print(f'{where}: {status_counts["passed"]}/{len(results)} passed, {status_counts["failed"]} failed, '
              f'{status_counts["skipped"]} skipped, Bazel {summary["overallStatus"]} in {summary["totalRunDuration"]}')
        done[number] = registered, ran, results
    both = done[2059][1] + done[2060][1]
    need(done[2059][0] == done[2060][0] == both, f'{phase}: combined Dashboard execution does not cover the pre-split population once')
    print(f'{phase}: Dashboard parts form a disjoint union of all {len(both)} registered cases')
    return done


try:
    root = Path(sys.argv[1])
    base = one_phase(root, 'main', (1002,2059,2060))
    head = one_phase(root, 'candidate', (1002,2059,2060,1074))
    for number in (1002,2059,2060):
        need(base[number] == head[number], f'{number}: registrations, executed membership or outcomes changed')
        print(f'{number}: tested main and candidate agree on exact selection and outcomes ({len(head[number][2])} cases)')
except (OSError, ValueError, KeyError, ET.ParseError) as exc:
    sys.exit(f'Shard identity check: {exc}')
