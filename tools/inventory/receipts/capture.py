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


def check_checkout(root, source, tree, env):
    identity = checked(['git', 'rev-parse', 'HEAD', 'HEAD^{tree}'], root, env).splitlines()
    assert identity == [source, tree], identity
    changes = checked(['git', 'status', '--porcelain', '--untracked-files=no'], root, env)
    assert not changes, changes


def capture_invocation(output, request, source, tree, root, scratch, env):
    with tempfile.TemporaryDirectory(prefix='invocation-', dir=scratch) as tmp:
        checkout = Path(tmp) / 'source'
        checked(['git', '-c', 'core.hooksPath=/dev/null', '-c', 'core.sparseCheckout=false',
                 'worktree', 'add', '--quiet', '--detach', checkout, source], root, env)
        try:
            check_checkout(checkout, source, tree, env)
            workspace = checkout / 'go.work'
            use_workspace = env.get('GOWORK') != 'off' and workspace.is_file()
            run_env = dict(env, GOWORK=str(workspace) if use_workspace else 'off')
            write_run(output, request, source, tree, checkout / 'packages/envoy', run_env)
            check_checkout(checkout, source, tree, env)
        finally:
            checked(['git', 'worktree', 'remove', '--force', checkout], root, env)


def write_run(output, invocation, source, tree, module, env):
    name = invocation['name']
    package = invocation['package']
    selector = invocation['run']
    assert re.fullmatch('[a-z0-9][a-z0-9-]{0,39}', name), name
    assert re.fullmatch(r'(?:\./internal/dispatch|\.\./\.\./dispatch/internal)/api/tests(?:/[a-z][a-z0-9_]*)*', package), package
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


source, tree, encoded = sys.argv[1:]
root = Path.cwd()
env = {**os.environ, 'GOENV': 'off', 'GOFLAGS': '', 'GOTOOLCHAIN': 'local'}
check_checkout(root, source, tree, env)
requests = json.loads(base64.b64decode(encoded, validate=True))
assert requests and len({request['name'] for request in requests}) == len(requests)
assert all(set(request) == {'name', 'package', 'run'} for request in requests)
with tempfile.TemporaryDirectory(prefix='receipt-', dir=os.environ['TMPDIR']) as tmp:
    captured = Path(tmp) / 'out'
    captured.mkdir()
    env.update(GOCACHE=str(Path(tmp) / 'go-cache'), GOMODCACHE=str(Path(tmp) / 'go-mod-cache'))
    for request in requests:
        capture_invocation(captured, request, source, tree, root, tmp, env)
    check_checkout(root, source, tree, env)
    archive = Path('/work/out/receipts.tar.gz')
    with archive.open('xb') as stream, gzip.GzipFile(fileobj=stream, mtime=0, filename='') as compressed:
        with tarfile.open(fileobj=compressed, mode='w') as bundle:
            for member in sorted(captured.iterdir()):
                bundle.add(member, arcname='out/' + member.name)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    (Path(os.environ['RUNNER_TEMP']) / 'legion-remote-test-manifest.sha256').write_text(digest + '\n')
    print('RECEIPT_ARCHIVE_SHA256', digest, flush=True)
