import base64
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys

head, part = sys.argv[1:3]
work = Path('/legion/scratch/tmp/infra9586-tester-next-XAoNBp')
folder = work / 'final' / head[:8]
folder.mkdir(parents=True, exist_ok=True)
if part == 'burst':
    script = work / 'burst-final.py'
    remote = '/work/tmp/burst-final.py'
    run = ['python3', remote]
    extra = ['--shm', '4Gi']
elif part == 'burst-join':
    script = work / 'burst-join.py'
    remote = '/work/tmp/burst-join.py'
    run = ['python3', remote]
    extra = ['--shm', '4Gi']
elif part == 'roll':
    script = work / 'roll-final.sh'
    remote = '/work/tmp/roll-final.sh'
    run = ['bash', remote, head, sys.argv[3]]
    extra = []
else:
    raise SystemExit('expected burst or roll')
payload = base64.b64encode(script.read_bytes()).decode()
command = 'set -euo pipefail; mkdir -p /work/tmp; printf %s ' + shlex.quote(payload) + ' | base64 -d > ' + shlex.quote(remote) + '; ' + shlex.join(run)
args = ['/opt/legion-remote-test/legion-remote-test.sh', '--ref', head, '--class', 'build-nosandbox-spot', '--cpus', '8', '--mem', '24Gi', '--work-disk', '60Gi', '--artifacts', '/work/tester-proof', '--small-artifacts', '--title', 'INFRA-9586 #12926 ' + part + ' once', '--out', str(folder / (part + '.log')), '--tail', '80', *extra, '--sh', command]
(folder / (part + '.command.json')).write_text(json.dumps(args, indent=2))
print('START', part, head, flush=True)
with (folder / (part + '.launch')).open('w') as log:
    result = subprocess.run(args, env=dict(os.environ, LEGION_REMOTE_TEST_SRC_BUNDLE='off'), stdout=log, stderr=subprocess.STDOUT)
print('END', part, 'exit', result.returncode, 'launcher', folder / (part + '.launch'), flush=True)
raise SystemExit(result.returncode)
