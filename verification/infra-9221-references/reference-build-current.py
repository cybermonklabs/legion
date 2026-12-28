from hashlib import sha256
import json
import os
from pathlib import Path
import re
import subprocess
import sys

case_file = Path(sys.argv[1]).resolve(strict=True)
evidence = Path(__file__).resolve().parent
spec = json.loads(case_file.read_text())
case, files = spec['case'], spec['files']
assert case in ('compile60', 'compile61', 'snapshot60', 'witness61', 'witness62', 'reader60', 'mounted60'), case
prefix = f'reference-{case}'
paths = [(alias, Path(path).resolve(strict=True), digest) for alias, path, digest in files]
assert paths and paths[0][0] == 'driver'
assert all(sha256(path.read_bytes()).hexdigest() == digest for _, path, digest in paths)
assert len(paths) == len({alias for alias, _, _ in paths})

manager = os.environ['REFERENCE_MANAGER']
namespace = os.environ['REFERENCE_BUILD_NAMESPACE']
ref = '9b79388431f8951b42a87f7a585f4ce8e85188b9'
private = Path(os.environ['REFERENCE_PRIVATE_KUBECONFIG_DIR'])
runner = Path(os.environ['REFERENCE_RUNNER']).resolve(strict=True)
expected_runner = ('65577dd2400e9ad6fd7079bbf91a7c12e3d7ab1a', '4862c354a85a5da99598b4f6b209936e2a1078cb')


def output(*args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()


assert private.resolve() == private and private.stat().st_mode & 0o777 == 0o700
assert tuple(output('git', 'hash-object', runner, runner.parent / 'pkgcache-env.json').splitlines()) == expected_runner
claim_file = evidence / f'{prefix}-submit.claim'
assert not claim_file.exists(), claim_file

env = {key: value for key, value in os.environ.items() if key not in {
    'UV_PROJECT_ENVIRONMENT', 'VIRTUAL_ENV', 'PYTHONPATH', 'DOCKER_CONFIG', 'GIT_DIR', 'GIT_WORK_TREE',
    'GIT_INDEX_FILE', 'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'KUBECONFIG',
}}
session = env.get('PI_SESSION_ID') or 'ReferenceDeliveryD57'
env.update(KUBECONFIG=str(private / 'config'), TMPDIR=str(private),
           OMP_SESSION_ID=session, CLOUDSDK_CORE_DISABLE_FILE_LOGGING='1')
kubectl = ['kubectl', '--context', manager, '--request-timeout=20s', '-n', namespace]
assert output(*kubectl, 'auth', 'can-i', 'create', 'jobs', env=env) == 'yes'

mirror = evidence / f'{prefix}-mirror.git'
subprocess.run(['git', 'init', '-q', '--bare', mirror], check=True)
subprocess.run(['git', '-C', mirror, 'config', 'remote.origin.url',
                'https://github.com/cybermonklabs/legion'], check=True)
(mirror / 'objects/info/alternates').write_text(os.environ['REFERENCE_OBJECT_ALTERNATES'].replace(':', '\n') + '\n')
env['LEGION_REMOTE_TEST_MIRROR'] = str(mirror)

args = ['bash', str(runner), '--ref', ref, '--namespace', namespace,
        '--owner', os.environ['REFERENCE_BUILD_OWNER'], '--project', os.environ['REFERENCE_BUILD_PROJECT'], '--class', os.environ['REFERENCE_BUILD_CLASS'],
        '--cpus', '8', '--mem', '12Gi', '--deadline', '1500', '--request-limits',
        '--one-shot', '--kind', 'legion-remote-test-timed',
        '--title', f'INFRA-9221 task 64 verification {case}',
        '--postgres-setting', 'shared_preload_libraries=pg_textsearch',
        '--postgres-setting', 'max_prepared_transactions=10', '--artifacts', '/work/task64-published']

pinned = []
for alias, path, digest in paths:
    key = f'legion/infra-9221/bounded-backlinks/v2341-{case}/{digest[:16]}-{path.name}'
    obj = f"gs://{os.environ['REFERENCE_BUILD_BUCKET']}/in/{key}"
    subprocess.run(['gcloud', 'storage', 'cp', '--no-clobber', path, obj], env=env, check=True)
    generation = output('gcloud', 'storage', 'objects', 'describe', obj, '--format=value(generation)', env=env)
    assert re.fullmatch(r'[1-9][0-9]*', generation), generation
    pinned.append(f'{alias}={key}#{generation}@{digest}')
    args += ['--input', pinned[-1]]
    print(pinned[-1], flush=True)
(evidence / f'{prefix}-inputs.txt').write_text('\n'.join(pinned) + '\n')

command = ['--sh', 'env RT_ARTIFACTS=/work/task64-published bash "$RT_INPUTS/driver"']
manifest = evidence / f'{prefix}-dry-run.job.json'
subprocess.run(args + ['--out', str(evidence / f'{prefix}-dry-run.log'), '--dry-run'] + command,
               env=env, cwd=evidence, check=True)
managed = output(*kubectl, 'create', '--dry-run=server', '-f', manifest,
                 '-o', 'jsonpath={.spec.managedBy}', env=env)
assert managed == 'kueue.x-k8s.io/multikueue', managed
manifest_data = json.loads(manifest.read_text())
labels = {**manifest_data['metadata']['labels'], **manifest_data['spec']['template']['metadata']['labels']}
assert os.environ['REFERENCE_BUILD_OWNER'] in labels.values() and session in labels.values(), labels
(evidence / f'{prefix}-admission.txt').write_text(f'{manager} {managed}\n{json.dumps(labels, sort_keys=True)}\n')
print(f'Manager admitted {managed}', flush=True)

with claim_file.open('x') as claim:
    claim.write('\n'.join(pinned) + '\n')
process = subprocess.Popen(args + ['--out', str(evidence / f'{prefix}-run.log')] + command,
                           env=env, cwd=evidence, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
seen = False
assert process.stdout is not None
for line in process.stdout:
    print(line, end='', flush=True)
    match = re.search(r'job builds/(legion-rt-[a-z0-9]+):', line)
    if match and not seen:
        actual = json.loads(output(*kubectl, 'get', 'job', match[1], '-o', 'json', env=env))
        pod = actual['spec']['template']
        containers = pod['spec'].get('initContainers', []) + pod['spec']['containers']
        cpu = {c['name']: [c['resources'][field]['cpu'] for field in ('requests', 'limits')] for c in containers}
        assert pod['metadata']['labels'][os.environ['REFERENCE_CPU_QOS_LABEL']] == 'guaranteed' and cpu and all(a == b for a, b in cpu.values()), cpu
        (evidence / f'{prefix}-job.json').write_text(json.dumps({'job': match[1], 'cpu': cpu}, indent=2) + '\n')
        seen = True
status = process.wait()
if not seen:
    raise SystemExit(f'No admitted job identity was observed, launcher exit {status}')
raise SystemExit(status)
