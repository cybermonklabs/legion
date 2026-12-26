import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import shutil


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent

def run(arguments, environment):
    return subprocess.run(arguments, env=environment, text=True, capture_output=True, timeout=30)


def refused(result):
    assert result.returncode != 0, result.stdout + result.stderr
    assert 'COPY_BUCKET' in result.stderr, result.stdout + result.stderr


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    environment = {key: value for key, value in os.environ.items() if key != 'COPY_BUCKET'}
    environment.pop('CSHAPED_SPLIT', None)
    environment.update(FROZEN=str(tools), LOADGEN='/bin/true', TMPDIR=str(work), GKE_PROJECT='example-project-alpha')
    configured = {**environment, 'COPY_BUCKET': 'example-frozen-bucket'}
    other = {**environment, 'COPY_BUCKET': 'example-other-bucket'}
    params = work / 'params.conf'
    params.write_bytes((tools / 'params-frozen.conf').read_bytes())
    missing = work / 'missing'
    refused(run(['bash', str(tools / 'new-run.sh'), str(missing), str(params), '--smoke'], environment))
    assert not missing.exists()
    active = work / 'run'
    result = run(['bash', str(tools / 'new-run.sh'), str(active), str(params), '--smoke'], configured)
    assert result.returncode == 0, result.stdout + result.stderr
    assert (active / 'copy-bucket.sha256').read_text().strip() == hashlib.sha256(b'example-frozen-bucket').hexdigest()
    commands = work / 'commands'
    commands.mkdir()
    marker = work / 'manager-called'
    for command in ('kubectl', 'gcloud'):
        executable = commands / command
        executable.write_text('#!/usr/bin/env bash\ntouch "$CALLED"\nexit 99\n')
        executable.chmod(0o755)
    for rejected in (environment, other):
        for consumer in ('submitter.sh', 'poller.sh', 'analyze/climits.sh'):
            result = run(['bash', str(tools / consumer), str(active), '--dry-run'],
                         {**rejected, 'PATH': str(commands) + os.pathsep + os.environ['PATH'], 'CALLED': str(marker)})
            refused(result)
            assert not marker.exists(), consumer
    before = (active / 'copy-bucket.sha256').read_bytes()
    refused(run(['bash', str(tools / 'new-run.sh'), str(active), str(params), '--smoke'], other))
    assert (active / 'copy-bucket.sha256').read_bytes() == before
    gcs = tools / 'inputs/freeze/shaped/jobs/gcs.sh'
    refused(run(['bash', '-ec', '. "$1"', '_', str(gcs)], environment))
    payload = work / 'payload'
    payload.write_text('pinned payload\n')
    digest = hashlib.sha256(payload.read_bytes()).hexdigest()
    curl = commands / 'curl'
    curl.write_text('''#!/usr/bin/env bash
if [[ $* == *metadata.google.internal* ]]; then printf '{"access_token":"fixture"}'; exit; fi
printf '%s\\n' "$@" > "$CAPTURE"
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then cp "$PAYLOAD" "$2"; exit; fi
  shift
done
exit 98
''')
    curl.chmod(0o755)
    for configuration in (configured, other):
        capture = work / 'curl.args'
        output = work / 'download'
        result = run(['bash', '-ec', '. "$1"; fail() { exit 3; }; say() { :; }; fetch_object "object 7 $DIGEST" "$OUTPUT"', '_', str(gcs)],
                     {**configuration, 'PATH': str(commands) + os.pathsep + os.environ['PATH'], 'CAPTURE': str(capture),
                      'PAYLOAD': str(payload), 'DIGEST': digest, 'OUTPUT': str(output)})
        assert result.returncode == 0, result.stdout + result.stderr
        assert output.read_bytes() == payload.read_bytes()
        assert f'https://storage.googleapis.com/storage/v1/b/{configuration["COPY_BUCKET"]}/o/object?alt=media&generation=7' in capture.read_text().splitlines()
    repository = work / 'repository'
    shaped = repository / 'packages/envoy/loadtest/cshaped'
    shaped.mkdir(parents=True)
    for name in ('split.json', 'kept-settle.sh', 'copy-templates-h6.sh', 'cshaped-v26.sh', 'attribution-statements.txt'):
        shutil.copy2(tools.parent / 'cshaped' / name, shaped / name)
    migrations = repository / 'packages/envoy/internal/dispatch/store/migrations'
    migrations.mkdir(parents=True)
    (migrations / '20260101000000_fixture.up.sql').touch()
    for arguments in (['init', '-q', str(repository)], ['-C', str(repository), 'add', '.'],
                      ['-C', str(repository), '-c', 'user.name=fixture', '-c', 'user.email=fixture@example.test', 'commit', '-qm', 'fixture']):
        result = run(['git', *arguments], environment)
        assert result.returncode == 0, result.stdout + result.stderr
    commit = run(['git', '-C', str(repository), 'rev-parse', 'HEAD'], environment).stdout.strip()
    for index, configuration in enumerate((configured, other)):
        output = work / f'shaped-{index}.json'
        settings = {**configuration, 'REPO_GIT': str(repository / '.git'), 'HEAD': commit, 'BASE': commit,
                    'CSHAPED_HARNESS': commit, 'CSHAPED_SEED': '7290', 'CSHAPED_MACHINE_TYPE': 'n4d-highmem-32',
                    'CSHAPED_CPU_PLATFORM': 'AMD EPYC 9B45', 'CSHAPED_DEADLINE': '43200', 'OUT': str(output)}
        result = run(['bash', str(tools / 'render/cshaped.sh'), 'record', 'c'], settings)
        assert result.returncode == 0, result.stdout + result.stderr
        spec = json.loads(output.read_text())
        values = {item['name']: item.get('value') for item in spec['spec']['template']['spec']['containers'][0]['env']}
        assert values['COPY_BUCKET'] == configuration['COPY_BUCKET']
        assert spec['spec']['activeDeadlineSeconds'] == 43200
        assert spec['spec']['template']['spec']['activeDeadlineSeconds'] == 43200
        assert spec['spec']['template']['spec']['containers'][0]['resources']['requests']['cpu'] == '16'
        attribution_output = work / f'attribution-{index}'
        attribution_output.mkdir()
        result = run(['bash', str(tools.parent / 'cshaped/prepare-attribution.sh'), commit, str(attribution_output), 'smoke'],
                     {**settings, 'DISPATCH_SESSION_ID': 'fixture'})
        assert result.returncode == 0, result.stdout + result.stderr
        spec = json.loads((attribution_output / 'job-cshaped-h14-attribution-smoke.json').read_text())
        values = {item['name']: item.get('value') for item in spec['spec']['template']['spec']['containers'][0]['env']}
        assert values['COPY_BUCKET'] == configuration['COPY_BUCKET']
    state = work / 'state'
    (state / 'gcs/run-a').mkdir(parents=True)
    (state / 'gcs/run-a/pod.log').write_text('whole log\n')
    stub = tools / 'stub/bin/gcloud'
    refused(run(['bash', str(stub), 'storage', 'cp', 'gs://example-frozen-bucket/out/legion/run-a/pod.log', str(work / 'log')], {**environment, 'STUB_STATE': str(state)}))
    result = run(['bash', str(stub), 'storage', 'cp', 'gs://example-frozen-bucket/out/legion/run-a/pod.log', str(work / 'log')], {**configured, 'STUB_STATE': str(state)})
    assert result.returncode == 0 and (work / 'log').read_text() == 'whole log\n', result.stdout + result.stderr
    result = run(['bash', str(stub), 'storage', 'cp', 'gs://example-other-bucket/out/legion/run-a/pod.log', str(work / 'wrong-log')], {**configured, 'STUB_STATE': str(state)})
    assert result.returncode != 0 and not (work / 'wrong-log').exists()
    renderer_env = {**environment, 'OUT': str(work / 'missing.json'), 'HEAD': 'a' * 40, 'BASE': 'b' * 40,
                    'CSHAPED_HARNESS': 'c' * 40, 'CSHAPED_SEED': '7290', 'CSHAPED_MACHINE_TYPE': 'n4d-highmem-32',
                    'CSHAPED_CPU_PLATFORM': 'AMD EPYC 9B45', 'CSHAPED_DEADLINE': '43200'}
    refused(run(['bash', str(tools / 'render/cshaped.sh'), 'record', 'c'], renderer_env))
    assert not (work / 'missing.json').exists()
    attribution = tools.parent / 'cshaped/prepare-attribution.sh'
    output = work / 'attribution'
    output.mkdir()
    refused(run(['bash', str(attribution), 'c' * 40, str(output), 'smoke'],
                {**environment, 'DISPATCH_SESSION_ID': 'fixture'}))
    assert not list(output.iterdir())

print('PASS copy-bucket-test: required input, run identity refusal before I/O, exact fetch destination and strict local stub routing')
