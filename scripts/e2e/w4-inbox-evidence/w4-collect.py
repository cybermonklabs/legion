import hashlib
import json
import pathlib
import re
import subprocess
import sys
import tarfile

location = pathlib.Path(sys.argv[1])
log = (location / 'run.log').read_text(errors='replace').splitlines()
stored = []
pattern = re.compile(r'--artifacts: stored as (gs://\S+), generation (\d+), sha256 ([a-f0-9]{64})$')
for line in log:
    match = pattern.search(line)
    if match:
        stored.append(match.groups())
if len(stored) != 1:
    raise SystemExit(f'UNKNOWN: found {len(stored)} immutable artifact locations in {location / "run.log"}')
uri, generation, digest = stored[0]
print(f'{uri}#{generation} {digest}', flush=True)
archive = location / 'artifacts.tar.gz'
if not archive.exists():
    subprocess.run(['gcloud', 'storage', 'cp', f'{uri}#{generation}', str(archive)], check=True)
with archive.open('rb') as stream:
    if hashlib.file_digest(stream, 'sha256').hexdigest() != digest:
        raise SystemExit('Archive hash mismatch')
with tarfile.open(archive, 'r:gz') as tar:
    names = set(tar.getnames())
    total_judged = 0
    for name in ('source.tsv', 'trees.txt', 'tree.txt', 'stages.tsv', 'recordings.paths', 'capture-routes.tsv',
                 'provider-without-db-control.log', 'provider.log'):
        path = f'results/{name}'
        if path in names:
            print(f'{name}\n{tar.extractfile(path).read().decode().rstrip()}')
    for name in ('old-recordings', 'capture', 'replay', 'priority', 'reader', 'warning'):
        path = f'results/{name}.json'
        if path not in names:
            continue
        data = json.load(tar.extractfile(path))
        stats = data['stats']
        print(f'{name}: {stats}')
        queue = list(data.get('suites', []))
        judged = 0
        while queue:
            suite = queue.pop(0)
            queue.extend(suite.get('suites', []))
            for spec in suite.get('specs', []):
                for case in spec['tests']:
                    judged += 1
                    print(f'  {case["projectName"]} {case["status"]} {spec["title"]}')
                    if case['status'] == 'unexpected':
                        message = case['results'][-1].get('error', {}).get('message', '')
                        print('    ' + '\n    '.join(message.splitlines()[:12]))
        if judged == 0:
            print(f'  UNKNOWN: {name} enumerated no browser cases')
        total_judged += judged
    if total_judged == 0:
        raise SystemExit('UNKNOWN: the archive enumerated no browser cases')
