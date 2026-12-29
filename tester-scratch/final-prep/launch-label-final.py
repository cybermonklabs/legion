import json
import os
from pathlib import Path
import subprocess
import sys

head, part, labels = sys.argv[1:4]
folder = Path('/legion/scratch/tmp/infra9586-tester-next-XAoNBp/final') / head[:8]
folder.mkdir(parents=True, exist_ok=True)
names = [line.strip() for line in Path(labels).read_text().splitlines() if line.strip()]
if len(names) != len(set(names)) or not names:
    raise SystemExit('empty or duplicate labels')
cpus = '16' if part in ('outbox-alone', 'cmd-memory') else '8'
args = ['/opt/legion-remote-test/legion-remote-test.sh', '--ref', head, '--class', 'build-nosandbox-spot', '--cpus', cpus, '--mem', '32Gi', '--work-disk', '60Gi', '--title', 'INFRA-9586 final ' + part, '--out', str(folder / (part + '.log')), '--tail', '60']
for name in names:
    args.extend(['--bazel', name])
for arg in sys.argv[4:]:
    args.extend(['--test-arg', arg])
(folder / (part + '.command.json')).write_text(json.dumps(args, indent=2))
print('START', part, head, len(names), 'labels', flush=True)
with (folder / (part + '.launch')).open('w') as log:
    result = subprocess.run(args, env=dict(os.environ, LEGION_REMOTE_TEST_SRC_BUNDLE='off'), stdout=log, stderr=subprocess.STDOUT)
print('END', part, 'exit', result.returncode, 'launcher', folder / (part + '.launch'), flush=True)
raise SystemExit(result.returncode)
