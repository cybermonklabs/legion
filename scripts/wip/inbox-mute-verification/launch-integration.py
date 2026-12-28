import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

here = Path(__file__).resolve().parent
saved = Path(os.environ['MUTE_SAVED_INPUTS'])
kube = Path(os.environ['MUTE_KUBE_DIRECTORY'])
manager = os.environ['MUTE_KUBERNETES_CONTEXT']
managed_by = 'kueue.x-k8s.io/multikueue'
cloud = os.environ['MUTE_BUILD_INPUT_PREFIX']
launcher = os.environ['MUTE_BUILD_LAUNCHER']
kind, step, *revision_arg = sys.argv[1:]
variant = revision_arg[0] if revision_arg else 'integrated'
revision = '4c0b2387' if variant == 'integrated' else 'd7b7afed'
assert variant in ('integrated', 'corrected') or (kind, variant) in {
    ('rollback', 'corrected-image'), ('browsers', 'corrected-browser'),
}
artifact, seconds, disk, service_class = {
    'server': ('thread-mute-server', 1100, '20Gi', 'build'),
    'browsers': ('thread-mute-acceptance-results', 1800, '52Gi', 'build-nosandbox-spot'),
    'readers': ('marks-ended', 700, '32Gi', 'build-nosandbox-spot'),
    'rollback': ('mute-rollback-image', 1100, '24Gi', 'build'),
}[kind]
base = here / f'{revision}-{kind}{variant.removeprefix("corrected") if variant.startswith("corrected") else ""}'
driver = 'run-thread-mute-acceptance.sh' if kind == 'browsers' else 'check.sh'
cmd = [
    'bash', launcher, '--ref', '57b9e59688aeda5206f123bb222e81766b4794d9',
    '--second-ref', 'aa62557f101de9f42246b66d96923bda4d843016',
    '--namespace', 'builds', '--class', service_class, '--project', 'infra', '--owner', 'engineering',
    '--title', f'INFRA-9222 private {revision} {kind}', '--cpus', '8', '--mem', '18Gi',
    '--work-disk', disk, '--deadline', '2700', '--expect-secs', str(seconds), '--tail', '24',
    '--artifacts', f'/work/{artifact}',
]
if kind in ('browsers', 'readers'):
    cmd += ['--browser']

pins = Path(f'{base}.pins.json')
sources = [('candidate.bundle', f'{revision}.bundle'), (driver, f'{kind}-{variant}.sh')]
if kind in ('server', 'browsers'):
    plan_variant = 'integrated' if variant == 'integrated' else 'corrected'
    sources.append(('run-plan.json', f'run-plan-{plan_variant}.json'))
if step == 'dry':
    pinned = []
    for name, item in sources:
        gen = subprocess.check_output(['gcloud', 'storage', 'objects', 'describe', f'gs://{os.environ["MUTE_BUILD_BUCKET"]}/in/{cloud}/{item}', '--format=value(generation)'], text=True).strip()
        assert gen.isdecimal()
        digest = hashlib.sha256((here / item).read_bytes()).hexdigest()
        pinned.append(f'{name}={cloud}/{item}#{gen}@{digest}')
    if kind == 'rollback':
        pinned.append(f'crane={cloud}/rollback-crane#1798484675951341@8e75c326adb43b053cfd78b9b987663f8f4fe4557f4d3915905643f25c730992')
    with pins.open('x') as f:
        json.dump(pinned, f)
for item in json.loads(pins.read_text()):
    cmd += ['--input', item]
keep = {
    'server': {'controls.py'},
    'browsers': {'prepared.bundle', 'thread-mute-acceptance.multiprocess.e2e.ts', 'thread-mute-lifecycle.multiprocess.e2e.ts', 'thread-mute-held.multiprocess.e2e.ts', 'unmute.patch', 'thread-mute-legacy.multiprocess.e2e.ts'},
    'readers': set(),
    'rollback': set(),
}[kind]
if keep:
    original = json.loads((saved / f'{kind}-args.json').read_text())
    retained = [item for item in original if item.split('=', 1)[0] in keep]
    assert {item.split('=', 1)[0] for item in retained} == keep
    for item in retained:
        cmd += ['--input', item]
cmd += ['--sh', f'bash /work/in/{driver}']
env = {k: v for k, v in os.environ.items() if k not in {'VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'PYTHONPATH', 'DOCKER_CONFIG'}}
env.update(KUBECONFIG=str(kube / 'config'), TMPDIR=str(kube), LEGION_REMOTE_TEST_SRC_BUNDLE='off', LEGION_REMOTE_TEST_MIRROR=str(here / 'legion.git'))
if step == 'dry':
    subprocess.run(cmd + ['--dry-run', '--out', f'{base}.dry'], env=env, check=True)
    spec = json.loads(Path(f'{base}.dry.job.json').read_text())
    labels = spec['metadata']['labels']
    assert spec['metadata']['namespace'] == 'builds' and labels['owner'] == 'engineering' and labels['theorem.dev/omp-session']
    observed = subprocess.check_output(['kubectl', '--context', manager, '-n', 'builds', 'create', '--dry-run=server', '-f', f'{base}.dry.job.json', '-o', 'jsonpath={.spec.managedBy}'], env=env, text=True)
    assert observed == managed_by, observed
    Path(f'{base}.managed-by').write_text(observed)
    print(f'{kind}: {observed}', flush=True)
else:
    assert step == 'run' and Path(f'{base}.managed-by').read_text() == managed_by
    with Path(f'{base}.terminal').open('x') as receipt:
        process = subprocess.Popen(cmd + ['--out', f'{base}.log'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        for line in process.stdout:
            print(line, end='', flush=True)
            receipt.write(line)
            receipt.flush()
        sys.exit(process.wait())
