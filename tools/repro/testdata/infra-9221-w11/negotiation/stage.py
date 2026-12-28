from pathlib import Path
import hashlib
import subprocess
import sys
import tarfile

work, successor = sys.argv[1:]
output = Path(__file__).resolve().parent
checkout = '710e9549fe167dffc22a7cd1a9e511a89e06555e'
held = '0932d8f1e143a002f7089d7a96a4e3e401f4bbf7'
wire_tested = '7ea33e3cd9bea135c809015d628a0a5e2e0fe655'


def git(*args):
    return subprocess.check_output(['git', '-C', work, *args])


def revision(ref):
    return git('rev-parse', '--verify', ref).decode().strip()


assert revision(f'{successor}^') == held
assert revision(f'{held}:packages/envoy/internal/dispatch/store/migrations') == revision(f'{successor}:packages/envoy/internal/dispatch/store/migrations')
schemas = 'packages/contracts/schemas'
generated = (output / 'w11-evidence/generated-openapi.patch').read_bytes()
assert git('diff', '--binary', '--full-index', held, successor, '--', schemas) == generated
additional_paths = (output / 'w11-evidence/generated-openapi-paths.txt').read_text().splitlines()
assert len(additional_paths) == len(set(additional_paths)) == 14
additional_paths.append('packages/daemon/internal/api/gate_basis_test.go')
assert git('diff', '--name-only', wire_tested, successor).decode().splitlines() == sorted(additional_paths)
patch = git('diff', '--binary', '--full-index', checkout, successor)
assert patch.startswith(b'diff --git ')
(output / 'candidate.patch').write_bytes(patch)
(output / 'w11-trees.txt').write_text(f'{checkout} {revision(f"{successor}^{{tree}}")}\n')
files = ['candidate.patch', 'w11-trees.txt', 'required-focused.txt', 'prove.sh']
with tarfile.open(output / 'w11-input.tar.gz', 'w:gz') as bundle:
    for name in files:
        entry = output / name
        digest = hashlib.sha256(entry.read_bytes()).hexdigest()
        print(f'{digest} {name}')
        bundle.add(entry, arcname=name)
archive = output / 'w11-input.tar.gz'
print(f'{hashlib.sha256(archive.read_bytes()).hexdigest()} {archive} (successor {successor})')
