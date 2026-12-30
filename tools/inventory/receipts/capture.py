import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile


def checked(args, cwd, env):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True).strip()


def write_run(output, invocation, source, tree, module, env):
    name = invocation['name']
    package = invocation['package']
    selector = invocation['run']
    assert re.fullmatch('[a-z0-9][a-z0-9-]{0,39}', name), name
    assert re.fullmatch(r'\./internal/dispatch/api/tests(?:/[a-z][a-z0-9_]*)*', package), package
    assert selector
    packages = checked(['go', 'list', '-mod=readonly', '-tags=testhooks',
                        '-f', '{{.ImportPath}}', package], module, env).splitlines()
    assert len(packages) == 1 and packages[0].startswith('github.com/sjawhar/envoy/internal/dispatch/api/tests'), packages
    args = ['go', 'test', '-mod=readonly', '-p=1', '-parallel=1', '-tags=testhooks',
            '-count=1', '-json', '-timeout=20m', '-run', selector, package]
    process = subprocess.run(args, cwd=module, env=env, capture_output=True)
    raw = process.stdout
    (output / (name + '.jsonl')).write_bytes(raw)
    (output / (name + '.stderr')).write_bytes(process.stderr)
    selected = sorted({(row['Package'], row['Test']) for line in raw.splitlines()
                       if (row := json.loads(line))['Action'] == 'run'})
    assert process.returncode in (0, 1) and selected, (name, process.returncode, process.stderr)
    receipt = dict(source=source, tree=tree, cwd='packages/envoy', toolchain=checked(['go', 'env', 'GOVERSION'], module, env),
                   go_flags=checked(['go', 'env', 'GOFLAGS'], module, env), go_args=args, packages=packages,
                   exit=process.returncode, stdout_member='out/' + name + '.jsonl', stdout_sha256=hashlib.sha256(raw).hexdigest(),
                   selected_tests=[dict(package=pkg, test=test) for pkg, test in selected])
    assert receipt['go_flags'] == ''
    (output / (name + '.runner.json')).write_text(json.dumps(receipt, sort_keys=True) + '\n')
    print(json.dumps(receipt, sort_keys=True), flush=True)


expected_source, expected_tree, encoded = sys.argv[1:]
root = Path.cwd()
module = root / 'packages/envoy'
env = {**os.environ, 'GOENV': 'off', 'GOFLAGS': '', 'GOTOOLCHAIN': 'local'}
source = checked(['git', 'rev-parse', 'HEAD'], root, env)
tree = checked(['git', 'rev-parse', 'HEAD^{tree}'], root, env)
assert (source, tree) == (expected_source, expected_tree), (source, tree)
assert checked(['git', 'status', '--porcelain', '--untracked-files=no'], root, env) == ''
requests = json.loads(base64.b64decode(encoded, validate=True))
assert requests and len({request['name'] for request in requests}) == len(requests)
assert all(set(request) == {'name', 'package', 'run'} for request in requests)
with tempfile.TemporaryDirectory(prefix='receipt-', dir=os.environ['TMPDIR']) as tmp:
    captured = Path(tmp) / 'out'
    captured.mkdir()
    env.update(GOCACHE=str(Path(tmp) / 'go-cache'), GOMODCACHE=str(Path(tmp) / 'go-mod-cache'))
    for request in requests:
        write_run(captured, request, source, tree, module, env)
    assert checked(['git', 'status', '--porcelain', '--untracked-files=no'], root, env) == ''
    archive = Path('/work/out/receipts.tar.gz')
    with archive.open('xb') as stream, gzip.GzipFile(fileobj=stream, mtime=0, filename='') as compressed:
        with tarfile.open(fileobj=compressed, mode='w') as bundle:
            for member in sorted(captured.iterdir()):
                bundle.add(member, arcname='out/' + member.name)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    (Path(os.environ['RUNNER_TEMP']) / 'legion-remote-test-manifest.sha256').write_text(digest + '\n')
    print('RECEIPT_ARCHIVE_SHA256', digest, flush=True)
