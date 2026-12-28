import base64
from concurrent.futures import ThreadPoolExecutor
import json
import subprocess
import sys

base = sys.argv[1]
objects = subprocess.check_output(['git', 'ls-tree', '-r', '--object-only', base])
checks = subprocess.check_output(['git', 'cat-file', '--batch-check'], input=objects, text=False)
missing = sorted({line.split()[0].decode() for line in checks.splitlines() if line.endswith(b' missing')})
if not checks:
    raise SystemExit('UNKNOWN: base enumerated no paths')

def fetch(oid):
    payload = subprocess.check_output(['gh', 'api', f'repos/cybermonklabs/legion/git/blobs/{oid}'], timeout=20)
    blob = json.loads(payload)
    if blob['sha'] != oid or blob['encoding'] != 'base64':
        raise ValueError(f'unexpected GitHub object response for {oid}')
    content = base64.b64decode(blob['content'])
    computed = subprocess.check_output(['git', 'hash-object', '--stdin'], input=content).decode().strip()
    if computed != oid:
        raise ValueError(f'wrong blob: {oid} versus {computed}')
    stored = subprocess.check_output(['git', 'hash-object', '-w', '--stdin'], input=content).decode().strip()
    if stored != oid:
        raise ValueError(f'unexpected stored object: {stored}')
    return oid

with ThreadPoolExecutor(max_workers=10) as pool:
    hydrated = list(pool.map(fetch, missing))
print(f'{len(hydrated)}/{len(missing)} missing blobs restored from GitHub with matching object IDs')
