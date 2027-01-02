import base64
import io
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tarfile

HEAD = 'c790cd5fa5a68830c4eb4c9ac9e38adef3be234b'
root = Path('/legion/scratch/tmp/doctree')
out = root / 'runs' / 'seams'
out.mkdir(parents=True, exist_ok=True)
payload = io.BytesIO()
with tarfile.open(fileobj=payload, mode='w:gz') as archive:
    for name in ('test.patch', 'seams.patch', 'run.sh'):
        source = {'test.patch': 'type-test.patch', 'seams.patch': 'seams-3.patch', 'run.sh': 'seams.sh'}[name]
        content = (root / source).read_bytes()
        assert content, source
        info = tarfile.TarInfo(name)
        info.size = len(content)
        archive.addfile(info, io.BytesIO(content))
encoded = base64.b64encode(payload.getvalue()).decode()
command = 'mkdir -p /work/tmp/doctree /work/moved && printf %s ' + shlex.quote(encoded) + ' | base64 -d | tar -xz -C /work/tmp/doctree && bash /work/tmp/doctree/run.sh'
os.execv(os.environ['LEGION_REMOTE_TEST'], [
    os.environ['LEGION_REMOTE_TEST'], '--ref', HEAD, '--cpus', '8', '--mem', '24Gi',
    '--artifacts', '/work/moved', '--out', str(out / 'run.log'), '--tail', '80', '--sh', command])
