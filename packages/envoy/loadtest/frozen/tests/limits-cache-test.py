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

    def settings(output):
        return dict(word.split('=', 1) for word in output.split() if word.startswith('V1SAME_'))

    repository = work / 'repository'
    source = repository / 'packages/envoy/loadtest/limits-job'
    source.mkdir(parents=True)
    maker = source / 'make-part.sh'
    maker.write_text('''#!/usr/bin/env bash
printf "%s\\n" "$@" > "$CAPTURE"
jq -n --arg parallel "${V1SAME_PARALLEL:-128}" --arg most "${V1SAME_LARGEST_MAX:-}" '
  [{name: "V1SAME_PARALLEL", value: $parallel}, (if $most == "" then empty else {name: "V1SAME_LARGEST_MAX", value: $most} end)] as $env |
  {metadata: {labels: {}}, spec: {template: {metadata: {labels: {}}, spec: {containers: [{resources: {requests: {cpu: "16"}}, env: $env}]}}}}'
''')
    (source / 'climits_report.py').write_text('print("fixture report")\n')
    (source / 'lib.sh').write_text('BUCKET=example-frozen-bucket\n')
    (source / 'stage.sh').write_text('url=https://storage.googleapis.com/upload/storage/v1/b/example-frozen-bucket/o?uploadType=media\n')
    environment = {key: value for key, value in os.environ.items()
                   if not key.startswith('GIT_') and key not in ('FROZEN_LIMITS_CACHE', 'COPY_BUCKET', 'BASH_ENV', 'ENV', 'V1SAME_PARALLEL', 'V1SAME_LARGEST_MAX')}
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
    assert settings(result.stdout) == {'V1SAME_PARALLEL': '128', 'V1SAME_LARGEST_MAX': 'unset'}, result.stdout
    staged = cache / commit
    manifest = (staged / '.source-files.sha256').read_bytes()
    inode = staged.stat().st_ino
    result = run(['bash', str(tools / 'render/v1same6916.sh')], configured)
    assert result.returncode == 0, result.stdout + result.stderr
    assert capture.read_text().splitlines() == ['L-6916', environment['V1SAME6916_COPY'], '5ac82ddccc719337300987e81f9c31d8ee2b0e5a', '2fce637071ff7ed855cf2f52ba05411935db804c', environment['V1SAME6916_MEASURE'], environment['V1SAME6916_INPUTS'], 'frozen-v1same6916']
    assert staged.stat().st_ino == inode and (staged / '.source-files.sha256').read_bytes() == manifest
    active = work / 'run'
    active.mkdir()
    (active / 'run.conf').write_text(f'LABEL=fixture\nCAP=1\nLIMITS_SCRIPTS={commit}\nV1SAME_PARALLEL=1\nV1SAME_LARGEST_MAX=115\n')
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
    entries = [{'id': part, 'check': 'c-limits', 'timed': False, 'render': shlex.join(['bash', str(tools / surface[0]), *surface[1:]])}
               for part, surface in zip(('climits-lv', 'v1same6916'), surfaces)]
    (active / 'manifest.jsonl').write_text(''.join(json.dumps(entry) + '\n' for entry in entries))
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
    assert result.returncode == 0 and '2 parts, 0 failed; nothing created' in result.stdout, result.stdout + result.stderr
    for entry in entries:
        job = json.loads((active / 'specs' / (entry['id'] + '.json')).read_text())
        given = {item['name']: item['value'] for item in job['spec']['template']['spec']['containers'][0]['env']}
        printed = settings((active / 'specs' / (entry['id'] + '.render.log')).read_text())
        assert given == printed == {'V1SAME_PARALLEL': '1', 'V1SAME_LARGEST_MAX': '115'}, (entry['id'], given, printed)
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
    # A LIMITS_SCRIPTS pin older than the two params makes its Job without them, whatever the params say.
    current = maker.read_bytes()
    maker.write_bytes(current.replace(b'${V1SAME_PARALLEL:-128}', b'128').replace(b'${V1SAME_LARGEST_MAX:-}', b''))
    for arguments in (['-C', str(repository), 'add', '.'], ['-C', str(repository), 'commit', '-qm', 'older maker']):
        result = run(['git', *arguments], environment)
        assert result.returncode == 0, result.stdout + result.stderr
    older = run(['git', '-C', str(repository), 'rev-parse', 'HEAD'], environment).stdout.strip()
    maker.write_bytes(current)
    for surface in surfaces:
        result = run(['bash', str(tools / surface[0]), *surface[1:]],
                     {**configured, 'LIMITS_SCRIPTS': older, 'V1SAME_PARALLEL': '1', 'V1SAME_LARGEST_MAX': '115'})
        assert result.returncode == 0, result.stdout + result.stderr
        assert settings(result.stdout) == {'V1SAME_PARALLEL': '128', 'V1SAME_LARGEST_MAX': 'unset'}, result.stdout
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

print('PASS limits-cache-test: both renderers and analyzer use pinned external atomic cache, reuse preserves staging, missing/changed/checkout-local inputs are refused; both renderers pass the params V1SAME_PARALLEL and V1SAME_LARGEST_MAX and print what the Job holds')
