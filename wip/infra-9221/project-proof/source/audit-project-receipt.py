from copy import deepcopy
import json
from pathlib import Path
import re
import sys
import tarfile

routes = ('Architecture', 'Documents', 'Issues Board')
titles = {f'Project {route} fetches the table only after opening Issues List': route for route in routes}
ansi = re.compile(r'\x1b\[[0-9;]*m')


def walk(suite):
    yield from suite.get('specs', [])
    for child in suite.get('suites', []):
        yield from walk(child)


def audit_matrix(report, projects, eager):
    expected = {(project, route) for project in projects for route in routes}
    found = set()
    for spec in walk(report):
        assert spec['title'] in titles, spec['title']
        route = titles[spec['title']]
        for test in spec['tests']:
            pair = test['projectName'], route
            assert pair in expected and pair not in found, pair
            found.add(pair)
            assert test['expectedStatus'] == 'passed', pair
            assert test['status'] == ('unexpected' if eager else 'expected'), pair
            result, = test['results']
            assert result['retry'] == 0, pair
            assert result['status'] == ('failed' if eager else 'passed'), pair
            if eager:
                error = result['error']
                text = ansi.sub('', error['message'])
                assert text.startswith(f'Error: {route} requests for the table chunk\n'), text
                assert 'toEqual(' in text and '- Array []' in text and '/assets/DataTable-' in text, text
                assert error['location']['file'].endswith('/e2e/architecture.e2e.ts'), error['location']
                assert error['location']['line'] == 216, error['location']
    assert found == expected, sorted(expected - found)
    stats = report['stats']
    assert stats['expected'] == (0 if eager else len(expected)), stats
    assert stats['unexpected'] == (len(expected) if eager else 0), stats
    assert stats['skipped'] == stats['flaky'] == 0, stats
    return len(found)


path = Path(sys.argv[1])
with tarfile.open(path) as archive:
    def data(name):
        return archive.extractfile('compact-results/' + name).read()

    def report(name):
        return json.loads(data(name + '.json'))

    projects = ('iphone', 'firefox', 'webkit')
    control = report('matrix-eager')
    for fault in ('empty', 'duplicate', 'after-click'):
        edited = deepcopy(control)
        if fault == 'empty':
            edited['suites'] = []
        if fault == 'duplicate':
            specs = list(walk(edited))
            specs[1]['title'] = specs[0]['title']
        if fault == 'after-click':
            error = next(walk(edited))['tests'][0]['results'][0]['error']
            error['message'] = 'Error: requests for the table chunk\n\ntoHaveLength(1): /assets/DataTable-SAMPLE.js'
        try:
            audit_matrix(edited, projects, eager=True)
        except AssertionError:
            print(f'{fault} rejected')
        else:
            raise AssertionError(f'{fault} was accepted')
    for name, profiles, eager in (
        ('eager', ('chromium',), True),
        ('project', ('chromium',), False),
        ('matrix-eager', projects, True),
        ('matrix-candidate', projects, False),
    ):
        print(f'{name}: {audit_matrix(report(name), profiles, eager)} exact case/profile pairs')
    for name, count in (('removal', 2), ('project_filter', 1)):
        stats = report(name)['stats']
        assert stats['expected'] == count and stats['unexpected'] == stats['skipped'] == stats['flaky'] == 0
        print(f'{name}: {count} passes')
    print(data('identity').decode())
    print(data('budget.log').decode())
