import base64
import hashlib
import io
import os
from pathlib import Path
import subprocess
import sys
import tarfile

root = Path(__file__).resolve().parent
repository = Path(os.environ["CARD_SOURCE_WORKTREE"])
base = sys.argv[2] if len(sys.argv) == 3 else 'b626939c4e479c5441df10ef4b2fa103f77c555e'
head = sys.argv[1]
state_dir = root / f'actual-base-{base}'
web_paths = ('packages/dispatch/web/src', 'packages/proof-editor/src')
needed = ('scripts/check-biome-design.sh', 'scripts/biome-design', 'biome.design.jsonc', '.gitignore')

def export(commit, paths, destination):
    destination.mkdir()
    data = subprocess.check_output(['git', 'archive', commit, '--', *paths], cwd=repository)
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        archive.extractall(destination, filter='data')

if not state_dir.exists():
    state_dir.mkdir()
    export(base, web_paths, state_dir / 'files')
    (state_dir / 'paths').write_text(''.join(path + '/\n' for path in web_paths))
    (state_dir / 'state').write_text('base\n')

work = root / f'design-{head}'
export(head, (*web_paths, *needed), work)
biome_package = root / 'biomejs-cli-linux-x64-2.6.7.tgz'
expected_integrity = 'VpHQ33CPNYrlIn0vyDdRS1KUlS3AiM17FiyEE2gwU000NwzyY4MgjzVHEv2KrmMb5D9Ksm3gFkwg+IOx/ULJNQ=='
assert base64.b64encode(hashlib.sha512(biome_package.read_bytes()).digest()).decode() == expected_integrity
biome_path = work / 'scripts/node_modules/@biomejs/biome/bin/biome'
biome_path.parent.mkdir(parents=True)
with tarfile.open(biome_package) as archive:
    biome_path.write_bytes(archive.extractfile('package/biome').read())
biome_path.chmod(0o755)
subprocess.run([biome_path, '--version'], check=True)
print(f'base={base} head={head}', flush=True)
env = {k: v for k, v in os.environ.items() if k not in ('VIRTUAL_ENV', 'UV_PROJECT_ENVIRONMENT', 'PYTHONPATH', 'DOCKER_CONFIG')}
env.update(TEST_SRCDIR=str(root), DESIGN_LINT_BASE_STATE=f'{state_dir.name}/state')
raise SystemExit(subprocess.run(['bash', 'scripts/check-biome-design.sh'], cwd=work, env=env).returncode)
