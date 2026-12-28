import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

here = Path(__file__).parent.resolve()
saved = Path(os.environ['MUTE_SAVED_INPUTS'])
private = Path(os.environ['MUTE_KUBE_DIRECTORY'])
manager = os.environ['MUTE_KUBERNETES_CONTEXT']
launcher = os.environ['MUTE_BUILD_LAUNCHER']
cloud = os.environ['MUTE_BUILD_INPUT_PREFIX']
artifacts = {
    'server': 'thread-mute-server',
    'browsers': 'thread-mute-acceptance-results',
    'readers': 'marks-ended',
    'keyboard': 'mute-keyboard',
}
service, step, *receipt_suffix = sys.argv[1:]
assert receipt_suffix in ([], ['with-plan'])
assert step in ('dry', 'run')
artdir = artifacts[service]
inputs = {
    'be2f5fc1.bundle': 1798482287963732,
    'server-final.sh': 1798482287310740,
    'browsers-final.sh': 1798482287243377,
    'run-plan-final.json': 1798482287236000,
    'readers-final.sh': 1798482287228060,
    '8071a010.bundle': 1798482930843674,
    'keyboard-final.sh': 1798482930053771,
}


def pin(name, source):
    digest = hashlib.sha256((here / source).read_bytes()).hexdigest()
    return ['--input', f'{name}={cloud}/{source}#{inputs[source]}@{digest}']


original = json.loads((saved / f'{service}-args.json').read_text()) if service != 'keyboard' else []
keep = {
    'server': {'controls.py'},
    'browsers': {'prepared.bundle', 'thread-mute-acceptance.multiprocess.e2e.ts', 'thread-mute-lifecycle.multiprocess.e2e.ts', 'thread-mute-held.multiprocess.e2e.ts', 'unmute.patch', 'thread-mute-legacy.multiprocess.e2e.ts'},
    'readers': set(),
    'keyboard': set(),
}[service]
retained = [item for item in original if item.split('=', 1)[0] in keep]
assert {item.split('=', 1)[0] for item in retained} == keep
cold_secs = {'server': '1100', 'browsers': '1800', 'readers': '600', 'keyboard': '420'}[service]
class_name = 'build' if service in ('server', 'keyboard') else 'build-nosandbox-spot'
driver_name = 'run-thread-mute-acceptance.sh' if service == 'browsers' else 'check.sh'
revision = '8071a010' if service == 'keyboard' else 'be2f5fc1'
disk = {'server': '16Gi', 'browsers': '52Gi', 'readers': '32Gi', 'keyboard': '16Gi'}[service]
cmd = ['bash', launcher, '--ref', '57b9e59688aeda5206f123bb222e81766b4794d9', '--second-ref', 'aa62557f101de9f42246b66d96923bda4d843016', '--namespace', 'builds', '--class', class_name, '--project', 'infra', '--owner', 'engineering', '--title', f'INFRA-9222 private {revision} {service}', '--cpus', '8', '--mem', '18Gi', '--work-disk', disk, '--deadline', '2700', '--expect-secs', cold_secs, '--tail', '24', '--artifacts', f'/work/{artdir}']
if service in ('browsers', 'readers'):
    cmd += ['--browser']
cmd += pin('candidate.bundle', f'{revision}.bundle') + pin(driver_name, f'{service}-final.sh')
if service in ('server', 'browsers'):
    cmd += pin('run-plan.json', 'run-plan-final.json')
for item in retained:
    cmd += ['--input', item]
cmd += ['--sh', f'bash /work/in/{driver_name}']
base = here / '-'.join((revision, service, *receipt_suffix))
env = {key: val for key, val in os.environ.items() if key not in {'VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'PYTHONPATH', 'DOCKER_CONFIG'}}
env.update(KUBECONFIG=str(private / 'config'), TMPDIR=str(private), LEGION_REMOTE_TEST_SRC_BUNDLE='off', LEGION_REMOTE_TEST_MIRROR=str(here / 'legion.git'))
if step == 'dry':
    subprocess.run(cmd + ['--dry-run', '--out', f'{base}.dry'], env=env, check=True)
    manifest = json.loads(Path(f'{base}.dry.job.json').read_text())
    labels = manifest['metadata']['labels']
    assert manifest['metadata']['namespace'] == 'builds' and labels['owner'] == 'engineering' and labels['theorem.dev/omp-session']
    observed = subprocess.check_output(['kubectl', '--context', manager, '-n', 'builds', 'create', '--dry-run=server', '-f', f'{base}.dry.job.json', '-o', 'jsonpath={.spec.managedBy}'], env=env, text=True)
    assert observed == 'kueue.x-k8s.io/multikueue', observed
    Path(f'{base}.managed-by').write_text(observed)
    print(f'{service}: {observed}', flush=True)
else:
    assert Path(f'{base}.managed-by').read_text() == 'kueue.x-k8s.io/multikueue'
    with Path(f'{base}.terminal').open('x') as receipt:
        process = subprocess.Popen(cmd + ['--out', f'{base}.log'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        for line in process.stdout:
            print(line, end='', flush=True)
            receipt.write(line)
            receipt.flush()
        sys.exit(process.wait())
