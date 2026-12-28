import json
import os
from pathlib import Path
import subprocess
import sys

here = Path(__file__).resolve().parent
kube = Path(os.environ['MUTE_KUBE_DIRECTORY'])
manager = os.environ['MUTE_KUBERNETES_CONTEXT']
managed_by = 'kueue.x-k8s.io/multikueue'
step, *selection = sys.argv[1:]
kind = selection[0] if selection else 'web-recovery'
title, generation, digest, expect_secs = {
    'web-recovery': ('web fixtures', '1798483400174743', '157651dc9c796f975dcacac92472f59cef433e86937a30b4bb051451ea5b65ab', '420'),
    'bulk-restore': ('bulk Restore', '1798483656744479', '1e5a9a888d3b2ee5b5339dc4b1bfd7396194cba52bc95b1eb98f53d6adce9536', '1100'),
}[kind]
base = here / f'44ea7cb0-{kind}'
cloud = os.environ['MUTE_BUILD_INPUT_PREFIX']
launcher = os.environ['MUTE_BUILD_LAUNCHER']
cmd = [
    'bash', launcher, '--ref', '57b9e59688aeda5206f123bb222e81766b4794d9',
    '--second-ref', 'aa62557f101de9f42246b66d96923bda4d843016',
    '--namespace', 'builds', '--class', 'build', '--project', 'infra', '--owner', 'engineering',
    '--title', f'INFRA-9222 private 44ea7cb0 {title}', '--cpus', '8', '--mem', '18Gi',
    '--work-disk', '16Gi', '--deadline', '2700', '--expect-secs', expect_secs, '--tail', '24',
    '--artifacts', f'/work/mute-{kind}',
    '--input', f'candidate.bundle={cloud}/44ea7cb0.bundle#1798483400706812@8edded36f1a389b53fc11810a6d9e6bb56bb42ff8bd180f5868f36d154131afe',
    '--input', f'check.sh={cloud}/{kind}.sh#{generation}@{digest}',
    '--sh', 'bash /work/in/check.sh',
]
env = {key: val for key, val in os.environ.items() if key not in {'VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'PYTHONPATH', 'DOCKER_CONFIG'}}
env.update(KUBECONFIG=str(kube / 'config'), TMPDIR=str(kube), LEGION_REMOTE_TEST_SRC_BUNDLE='off', LEGION_REMOTE_TEST_MIRROR=str(here / 'legion.git'))
if step == 'dry':
    subprocess.run(cmd + ['--dry-run', '--out', f'{base}.dry'], env=env, check=True)
    spec = json.loads(Path(f'{base}.dry.job.json').read_text())
    labels = spec['metadata']['labels']
    assert spec['metadata']['namespace'] == 'builds' and labels['owner'] == 'engineering' and labels['theorem.dev/omp-session']
    observed = subprocess.check_output(['kubectl', '--context', manager, '-n', 'builds', 'create', '--dry-run=server', '-f', f'{base}.dry.job.json', '-o', 'jsonpath={.spec.managedBy}'], env=env, text=True)
    assert observed == managed_by, observed
    Path(f'{base}.managed-by').write_text(observed)
    print(observed, flush=True)
else:
    assert step == 'run' and Path(f'{base}.managed-by').read_text() == managed_by
    with Path(f'{base}.terminal').open('x') as receipt:
        process = subprocess.Popen(cmd + ['--out', f'{base}.log'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        for line in process.stdout:
            print(line, end='', flush=True)
            receipt.write(line)
            receipt.flush()
        sys.exit(process.wait())
