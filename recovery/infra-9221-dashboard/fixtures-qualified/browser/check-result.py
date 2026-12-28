import re
import sys
import tarfile
from xml.etree import ElementTree as ET

with tarfile.open(sys.argv[1], 'r:gz') as archive:
    def data(name):
        member = archive.extractfile(f'out/{name}')
        if member is None:
            raise ValueError(f'missing evidence {name}')
        return member.read()

    assert data('browser.status').strip() == b'0'
    assert b'head=ec98e9ad619793b2b8668600a03a1bb328e064e2' in data('source.txt')
    assert b'tree=210998f11d442870afc3bd0a2b5fb3b7546371b2' in data('source.txt')
    group = 'e2e_multiprocess_dashboard_16'
    report = data(f'{group}/test.log').decode()
    [registered] = re.findall(r'^Running ([1-9][0-9]*) tests using [1-9][0-9]* workers?, shard 16 of 28$', report, re.M)
    assert re.search(rf'^\s*{registered} passed\s+\(', report, re.M)

    for target, count, name in (
        ('e2e_full_shard_2059', 8, 'pressing Dashboard from Spec'),
        ('e2e_full_shard_2060', 8, "a thread item's link opens the thread"),
        (group, int(registered), None),
        ('typecheck_e2e', 1, None),
        ('route_budget_test', 1, None),
    ):
        rows = ET.fromstring(data(f'{target}/test.xml')).findall('.//testcase')
        assert len(rows) == count, (target, len(rows), count)
        assert not any(row.find(kind) is not None for row in rows for kind in ('failure', 'error', 'skipped')), target
        if name:
            [case] = [row for row in rows if name in row.get('name', '')]
            print(f'{target}: {count}/{count}, named case {case.get("time")} s')
        else:
            print(f'{target}: {count}/{count}')
