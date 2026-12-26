import hashlib
import json
import shlex
import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory).resolve()

    def run(arguments, environment):
        return subprocess.run(arguments, cwd=work, env=environment, text=True, capture_output=True, timeout=30)

    repository = work / 'repository'
    source = repository / 'packages/envoy/loadtest/limits-job'
    source.mkdir(parents=True)
    (source / 'make-part.sh').write_text('''#!/usr/bin/env bash
printf "%s\\n" "$@" > "$CAPTURE"
printf '%s\\n' '{"metadata":{"labels":{}},"spec":{"template":{"metadata":{"labels":{}},"spec":{"containers":[{"resources":{"requests":{"cpu":"16"}}}]}}}}'
''')
    (source / 'climits_report.py').write_text('print("fixture report")\n')
    (source / 'lib.sh').write_text('BUCKET=example-frozen-bucket\n')
    (source / 'stage.sh').write_text('url=https://storage.googleapis.com/upload/storage/v1/b/example-frozen-bucket/o?uploadType=media\n')
    environment = {key: value for key, value in os.environ.items()
                   if not key.startswith('GIT_') and key not in ('FROZEN_LIMITS_CACHE', 'COPY_BUCKET', 'BASH_ENV', 'ENV')}
    environment.pop('LABEL', None)
    environment.update(GIT_AUTHOR_NAME='fixture', GIT_AUTHOR_EMAIL='fixture@example.test',
                       GIT_COMMITTER_NAME='fixture', GIT_COMMITTER_EMAIL='fixture@example.test',
                       GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                       GIT_CEILING_DIRECTORIES=str(work))
    environment['COPY_BUCKET'] = 'example-frozen-bucket'
    for arguments in (['init', '-q', str(repository)], ['-C', str(repository), 'add', '.'],
                      ['-C', str(repository), 'commit', '-qm', 'fixture']):
        result = run(['git', *arguments], environment)
        assert result.returncode == 0, result.stdout + result.stderr
    commit = run(['git', '-C', str(repository), 'rev-parse', 'HEAD'], environment).stdout.strip()
    cache = work / 'cache'
    capture = work / 'arguments'
    environment.update(REPO_GIT=str(repository / '.git'), LIMITS_SCRIPTS=commit, HEAD='a' * 40, BASE='b' * 40,
                       LIMITS_MEASURE='c' * 40, LIMITS_COPY='object 1 ' + '0' * 64, LIMITS_INPUTS=str(work / 'inputs'),
                       V1SAME6916_COPY='other 2 ' + '1' * 64, V1SAME6916_MEASURE='d' * 40,
                       V1SAME6916_INPUTS=str(work / 'pair-inputs'), CAPTURE=str(capture), OUT=str(work / 'job.json'))
    surfaces = (('render/climits.sh', 'lv'), ('render/v1same6916.sh',))
    for surface in surfaces:
        result = run(['bash', str(tools / surface[0]), *surface[1:]], environment)
        assert result.returncode != 0 and 'FROZEN_LIMITS_CACHE' in result.stderr, result.stdout + result.stderr
        assert not capture.exists() and not (work / 'job.json').exists()
        result = run(['bash', str(tools / surface[0]), *surface[1:]],
                     {key: value for key, value in environment.items() if key != 'COPY_BUCKET'})
        assert result.returncode != 0 and 'COPY_BUCKET' in result.stderr, result.stdout + result.stderr
        assert not capture.exists() and not (work / 'job.json').exists()
    configured = {**environment, 'FROZEN_LIMITS_CACHE': str(cache)}
    for surface in surfaces:
        result = run(['bash', str(tools / surface[0]), *surface[1:]], {**configured, 'COPY_BUCKET': 'example-other-bucket'})
        assert result.returncode != 0 and 'COPY_BUCKET' in result.stderr and 'lib.sh' in result.stderr, result.stdout + result.stderr
        assert not capture.exists() and not (work / 'job.json').exists()
    result = run(['bash', str(tools / 'render/climits.sh'), 'lv'], configured)
    assert result.returncode == 0, result.stdout + result.stderr
    assert capture.read_text().splitlines() == ['L-V', environment['LIMITS_COPY'], environment['BASE'], environment['HEAD'], environment['LIMITS_MEASURE'], environment['LIMITS_INPUTS'], 'frozen-limits-lv']
    staged = cache / commit
    manifest = (staged / '.source-files.sha256').read_bytes()
    inode = staged.stat().st_ino
    result = run(['bash', str(tools / 'render/v1same6916.sh')], configured)
    assert result.returncode == 0, result.stdout + result.stderr
    assert capture.read_text().splitlines() == ['L-6916', environment['V1SAME6916_COPY'], '5ac82ddccc719337300987e81f9c31d8ee2b0e5a', '2fce637071ff7ed855cf2f52ba05411935db804c', environment['V1SAME6916_MEASURE'], environment['V1SAME6916_INPUTS'], 'frozen-v1same6916']
    assert staged.stat().st_ino == inode and (staged / '.source-files.sha256').read_bytes() == manifest
    active = work / 'run'
    active.mkdir()
    (active / 'run.conf').write_text(f'LABEL=fixture\nCAP=1\nLIMITS_SCRIPTS={commit}\n')
    (active / 'manifest.jsonl').write_text('')
    (active / 'copy-bucket.sha256').write_text(hashlib.sha256(b'example-frozen-bucket').hexdigest() + '\n')
    analysis_env = {**configured, 'COPY_BUCKET': 'example-frozen-bucket'}
    commands = work / 'commands'
    commands.mkdir()
    manager_called, cloud_called = work / 'manager-called', work / 'cloud-called'
    manager = commands / 'kubectl'
    manager.write_text('#!/usr/bin/env bash\nif [[ $* == *"create --dry-run=server"* ]]; then touch "$MANAGER_CALLED"; printf kueue.x-k8s.io/multikueue; else exit 99; fi\n')
    manager.chmod(0o755)
    cloud = commands / 'gcloud'
    cloud.write_text('#!/usr/bin/env bash\ntouch "$CLOUD_CALLED"\nexit 99\n')
    cloud.chmod(0o755)
    before_tree = {path.relative_to(tools): (hashlib.sha256(path.read_bytes()).hexdigest(), path.stat().st_mode)
                   for path in tools.rglob('*') if path.is_file()}
    entry = {'id': 'climits-lv', 'check': 'c-limits', 'timed': False,
             'render': 'bash ' + shlex.quote(str(tools / 'render/climits.sh')) + ' lv'}
    (active / 'manifest.jsonl').write_text(json.dumps(entry) + '\n')
    dry_env = {**analysis_env, 'PATH': str(commands) + os.pathsep + os.environ['PATH'],
               'MANAGER_KUBECONFIG': '/dev/null', 'MANAGER_CALLED': str(manager_called), 'CLOUD_CALLED': str(cloud_called),
               'TMPDIR': str(work)}
    for rejected in ({key: value for key, value in dry_env.items() if key != 'COPY_BUCKET'},
                     {**dry_env, 'COPY_BUCKET': 'example-other-bucket'}):
        result = run(['bash', str(tools / 'submitter.sh'), str(active), '--dry-run'], rejected)
        assert result.returncode != 0 and 'COPY_BUCKET' in result.stderr, result.stdout + result.stderr
        assert not manager_called.exists() and not cloud_called.exists()
    capture.unlink()
    result = run(['bash', str(tools / 'submitter.sh'), str(active), '--dry-run'], dry_env)
    assert result.returncode == 0 and '1 parts, 0 failed; nothing created' in result.stdout, result.stdout + result.stderr
    assert manager_called.exists() and not cloud_called.exists()
    assert before_tree == {path.relative_to(tools): (hashlib.sha256(path.read_bytes()).hexdigest(), path.stat().st_mode)
                           for path in tools.rglob('*') if path.is_file()}
    result = run(['bash', str(tools / 'analyze/climits.sh'), str(active)], analysis_env)
    assert result.returncode == 3 and 'CLIMITS-WAITING' in result.stdout, result.stdout + result.stderr
    result = run(['bash', str(tools / 'analyze/climits.sh'), str(active)],
                 {key: value for key, value in analysis_env.items() if key != 'FROZEN_LIMITS_CACHE'})
    assert result.returncode != 0 and 'FROZEN_LIMITS_CACHE' in result.stderr, result.stdout + result.stderr
    (staged / 'packages/envoy/loadtest/limits-job/make-part.sh').write_text('exit 0\n')
    capture.unlink()
    for surface in surfaces:
        result = run(['bash', str(tools / surface[0]), *surface[1:]], configured)
        assert result.returncode != 0 and not capture.exists(), result.stdout + result.stderr
    result = run(['bash', str(tools / 'analyze/climits.sh'), str(active)], analysis_env)
    assert result.returncode != 0 and 'changed after staging' in result.stderr, result.stdout + result.stderr
    refreshed = ''.join(f'{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.relative_to(staged)}\n'
                        for path in sorted((staged / 'packages/envoy/loadtest/limits-job').rglob('*')) if path.is_file())
    (staged / '.source-files.sha256').write_text(refreshed)
    result = run(['bash', str(tools / 'render/climits.sh'), 'lv'], configured)
    assert result.returncode != 0 and 'LIMITS_SCRIPTS blob' in result.stderr and not capture.exists(), result.stdout + result.stderr
    result = run(['bash', str(tools / 'render/climits.sh'), 'lv'], {**configured, 'FROZEN_LIMITS_CACHE': str(tools / 'limits-scripts')})
    assert result.returncode != 0 and 'outside' in result.stderr, result.stdout + result.stderr
    assert not (tools / 'limits-scripts').exists()
    assert not list(cache.glob('.staging-*'))
    cache_link = work / 'cache-link'
    cache_link.symlink_to(tools, target_is_directory=True)
    result = run(['bash', str(tools / 'render/climits.sh'), 'lv'], {**configured, 'FROZEN_LIMITS_CACHE': str(cache_link / 'limits-scripts')})
    assert result.returncode != 0 and 'outside' in result.stderr, result.stdout + result.stderr
    assert not (tools / 'limits-scripts').exists()
    checkout = work / 'checkout'
    checkout_tools = checkout / 'packages/envoy/loadtest/frozen'
    (checkout_tools / 'render').mkdir(parents=True)
    (checkout_tools / 'runtime').mkdir()
    for relative in ('render/climits.sh', 'runtime/limits-cache.sh'):
        (checkout_tools / relative).write_bytes((tools / relative).read_bytes())
    result = run(['git', 'init', '-q', str(checkout)], environment)
    assert result.returncode == 0, result.stdout + result.stderr
    checkout_cache = checkout / 'cache-outside-frozen'
    result = run(['bash', str(checkout_tools / 'render/climits.sh'), 'lv'], {**configured, 'FROZEN_LIMITS_CACHE': str(checkout_cache)})
    assert result.returncode != 0 and 'outside' in result.stderr, result.stdout + result.stderr
    assert not checkout_cache.exists()
    for changed in ('stage.sh', 'lib.sh'):
        target = source / changed
        original = target.read_bytes()
        if changed == 'stage.sh':
            target.write_text('url=https://storage.googleapis.com/upload/storage/v1/b/example-other-bucket/o?uploadType=media\n')
        else:
            target.write_text('BUCKET=example-frozen-bucket\nBUCKET=example-other-bucket\n')
        for arguments in (['-C', str(repository), 'add', '.'], ['-C', str(repository), 'commit', '-qm', 'conflicting bucket']):
            result = run(['git', *arguments], environment)
            assert result.returncode == 0, result.stdout + result.stderr
        conflicting = run(['git', '-C', str(repository), 'rev-parse', 'HEAD'], environment).stdout.strip()
        capture.unlink(missing_ok=True)
        result = run(['bash', str(tools / 'render/climits.sh'), 'lv'], {**configured, 'LIMITS_SCRIPTS': conflicting})
        assert result.returncode != 0 and 'COPY_BUCKET' in result.stderr and changed in result.stderr, result.stdout + result.stderr
        assert not capture.exists()
        target.write_bytes(original)

print('PASS limits-cache-test: both renderers and analyzer use pinned external atomic cache, reuse preserves staging, missing/changed/checkout-local inputs are refused')
