import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    local, source = work / 'tools', work / 'source'
    local.mkdir()
    (local / 'inputs').mkdir()
    shutil.copy2(tools / 'collect-inputs.sh', local / 'collect-inputs.sh')
    path = Path('freeze/shaped/jobs/gcs.sh')
    target = source / path
    target.parent.mkdir(parents=True)
    shutil.copy2(tools / 'inputs' / path, target)
    environment = {**os.environ, 'INPUTS_SOURCE': str(source)}
    result = subprocess.run(['bash', str(local / 'collect-inputs.sh'), str(path)], env=environment, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    copied = local / 'inputs' / path
    inventory = local / 'inputs/SOURCES'
    before = (copied.read_bytes(), inventory.read_bytes())
    digest = hashlib.sha256(target.read_bytes()).hexdigest()
    assert copied.read_bytes() == target.read_bytes()
    assert inventory.read_text() == f'{path} {digest} {digest}\n'
    for content in ('COPY_BUCKET=example-frozen-bucket\n', ': "${COPY_BUCKET:?}"\nCOPY_BUCKET=example-other-bucket\n'):
        target.write_text(content)
        result = subprocess.run(['bash', str(local / 'collect-inputs.sh'), str(path)], env=environment, text=True, capture_output=True)
        assert result.returncode != 0 and 'COPY_BUCKET' in result.stderr, result.stdout + result.stderr
        assert (copied.read_bytes(), inventory.read_bytes()) == before

print('PASS bucket-collect-test: required bucket input collects byte-for-byte, defaulted and replaced configuration refuses before source inventory changes')
