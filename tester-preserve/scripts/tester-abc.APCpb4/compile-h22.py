import hashlib
import json
import os
import pathlib
import subprocess
import time

HEAD = '4d76fddc5d589b3f763b508db52242142f0d3952'
TREE = '85c2d1309e8aebea6455061417d0bfe3e7b3ed47'

def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()

assert git('rev-parse', 'HEAD') == HEAD
assert git('rev-parse', 'HEAD^{tree}') == TREE
assert not git('status', '--porcelain')
print('SOURCE', HEAD, 'TREE', TREE, flush=True)
out = pathlib.Path('/work/artifacts/h22-e2e-compile')
out.mkdir(parents=True, exist_ok=True)
binary = pathlib.Path('/work/h22-daemon-driver.test')
command = ['go', '-C', 'packages/daemon', 'test', '-c', '-tags', 'e2e', '-o', str(binary), './internal/daemon']
print('COMMAND', json.dumps(command), flush=True)
start = time.monotonic()
with (out / 'build.log').open('w') as log:
    result = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, env={**os.environ, 'GOMAXPROCS': '2'})
receipt = {'head': HEAD, 'tree': TREE, 'command': command, 'exit': result.returncode, 'elapsed_seconds': time.monotonic() - start}
if result.returncode == 0:
    with binary.open('rb') as built:
        receipt['binary_sha256'] = hashlib.file_digest(built, 'sha256').hexdigest()
    receipt['binary_bytes'] = binary.stat().st_size
    binary.unlink()
(out / 'receipt.json').write_text(json.dumps(receipt, indent=2) + '\n')
print('COMPILE-RECEIPT', json.dumps(receipt), flush=True)
assert result.returncode == 0, (out / 'build.log').read_text()
assert not git('status', '--porcelain')
print('E2E-DRIVER-COMPILE-QUALIFIED', HEAD, flush=True)
