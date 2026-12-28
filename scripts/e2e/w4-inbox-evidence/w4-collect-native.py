import base64
import hashlib
import json
import pathlib
import re
import subprocess
import sys
import tarfile

run = pathlib.Path(sys.argv[1])
log = (run / 'run.log').read_text(errors='replace')
receipts = re.findall(r'--artifacts: stored as (gs://\S+), generation (\d+), sha256 ([0-9a-f]{64})$', log, re.MULTILINE)
if len(receipts) != 1:
    raise SystemExit(f'UNKNOWN: found {len(receipts)} immutable archive receipts in {run / "run.log"}')
uri, generation, sha = receipts[0]
print(f'{uri}#{generation} {sha}', flush=True)
archive = run / 'artifacts.tar.gz'
if not archive.exists():
    subprocess.run(['gcloud', 'storage', 'cp', f'{uri}#{generation}', str(archive)], check=True)
with archive.open('rb') as stream:
    if hashlib.file_digest(stream, 'sha256').hexdigest() != sha:
        raise SystemExit('Archive digest does not match its receipt')

with tarfile.open(archive) as tar:
    names = set(tar.getnames())
    for name in ('source.tsv', 'tree.txt', 'stages.tsv', 'recordings.paths', 'capture-routes.tsv'):
        path = f'results/{name}'
        if path in names:
            print(name, tar.extractfile(path).read().decode().rstrip(), sep='\n')
    judged = 0
    for path in sorted(p for p in names if re.fullmatch(r'results/[^/]+\.json', p)):
        try:
            result = json.load(tar.extractfile(path))
        except (ValueError, TypeError):
            continue
        if not isinstance(result, dict) or 'stats' not in result or 'suites' not in result:
            continue
        print(path, json.dumps(result['stats'], sort_keys=True))
        found = 0
        suites = list(result['suites'])
        while suites:
            suite = suites.pop()
            suites.extend(suite.get('suites', []))
            for spec in suite.get('specs', []):
                for case in spec['tests']:
                    found += 1
                    if case['status'] == 'unexpected':
                        error = case['results'][-1].get('error', {}).get('message', '')
                        print(case['projectName'], spec['title'], error, sep='\n')
                    for attempt in case['results']:
                        for attachment in attempt.get('attachments', []):
                            if attachment['name'] != 'issue-message-open':
                                continue
                            observed = json.loads(base64.b64decode(attachment['body']))
                            for answer in observed['answers']:
                                body = answer['body']
                                roots = body if isinstance(body, list) else [body]
                                root_ids = [root['message']['id'] for root in roots]
                                print('message response', answer['path'], answer['status'], root_ids)
                            print('message requests', observed['requests'])
                            print('selected and neighboring roots', observed['selected'], observed['other'])
        if found == 0:
            print(f'UNKNOWN: {path} enumerated no cases')
        judged += found
    if judged == 0:
        raise SystemExit('UNKNOWN: the archive has no judged browser population')
for line in log.splitlines():
    if 'the test command exited' in line or 'usage:' in line:
        print(line)
