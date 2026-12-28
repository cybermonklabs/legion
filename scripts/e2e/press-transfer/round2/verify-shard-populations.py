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


def source_data(directory):
    return dict(line.split('=', 1) for line in (directory / 'source.txt').read_text().splitlines())


try:
    root, round_one = (Path(arg) for arg in sys.argv[1:3])
    current_source = source_data(root)
    prior_source = source_data(round_one)
    need(prior_source['Input'] == '28692f7c48acbd6e4c5c2d767a254349b69e401d'
         and prior_source['TestedTree'] == '1fd43406803e67e195689e228b34bda6f14cc111',
         'wrong round-1 archive identity')
    base_root = root
    if current_source['Base'] == prior_source['Base']:
        need(not (root / 'main').exists(), 'an unchanged pinned main was executed again')
        base_root = round_one
    base = one_phase(base_root, 'main', (1002, 2059, 2060))
    head = one_phase(root, 'candidate', (1002, 2059, 2060, 1074))
    for number in (1002, 2059, 2060):
        need(base[number][:2] == head[number][:2], f'{number}: registrations or executed membership changed')
        changed = [(key, base[number][2][key], after) for key, after in head[number][2].items()
                   if base[number][2][key] != after]
        print(f'{number}: identical registered and executed identities ({len(head[number][2])} cases), '
              f'{len(changed)} changed outcomes {changed}')
    previously_run = read_rows(round_one / 'candidate/1074/full-shard-1074.ran.jsonl')
    added = ('chromium', 'margin.e2e.ts', 'a margin press opens its comment when ask replies arrive after the ask')
    need(previously_run and head[1074][1] == previously_run + collections.Counter([added]),
         f'1074: wrong change to case population, removed {previously_run - head[1074][1]}, '
         f'added {head[1074][1] - previously_run}')
    print(f'1074: preserved {len(previously_run)} previously executed identities and added exactly the new Chromium case')
except (OSError, ValueError, KeyError, ET.ParseError) as exc:
    sys.exit(f'Shard identity check: {exc}')
