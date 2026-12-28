from pathlib import Path, PurePosixPath
import sys
import tarfile
from xml.etree import ElementTree as ET

RECEIPTS = {'source.txt', 'status', 'controls-status.txt', 'typecheck.status'}
FOCUS = ('Dashboard from Spec', "a thread item's link", 'cold outline', 'reads finish', 'stays confirmed', 'filtered list that drops', 'page holds whole draws its title')

for arg in sys.argv[1:]:
    path = Path(arg)
    print(path)
    with tarfile.open(path, 'r:gz') as archive:
        count = 0
        for member in sorted(archive.getmembers(), key=lambda entry: entry.name):
            name = PurePosixPath(member.name)
            if not member.isfile():
                continue
            if name.name in RECEIPTS or name.name.endswith('.status'):
                file = archive.extractfile(member)
                assert file is not None
                print(name, file.read().decode().strip().replace('\n', ' '))
            elif name.suffix == '.xml' and ('test.outputs' not in name.parts):
                file = archive.extractfile(member)
                assert file is not None
                rows = ET.parse(file).findall('.//testcase')
                count += len(rows)
                tally = {key: 0 for key in ('passed', 'failure', 'error', 'skipped')}
                for row in rows:
                    outcome = next((tag for tag in ('failure', 'error', 'skipped') if row.find(tag) is not None), 'passed')
                    tally[outcome] += 1
                print(name, tally if rows else 'UNKNOWN: no test cases')
                for row in rows:
                    title = row.get('name', '')
                    outcome = next((tag for tag in ('failure', 'error', 'skipped') if row.find(tag) is not None), 'passed')
                    if any(fragment in title for fragment in FOCUS) or outcome in ('failure', 'error'):
                        print(f'  {outcome} {row.get("time", "?")} s {title}')
        if count == 0:
            print('UNKNOWN: archive contained no test cases')
