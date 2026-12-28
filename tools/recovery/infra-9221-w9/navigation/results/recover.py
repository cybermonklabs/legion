from hashlib import sha256
from pathlib import Path
import re
import subprocess
import sys

run_folder = Path(sys.argv[1]).resolve()
log = (run_folder / 'acceptance.log').read_text()
outputs = dict.fromkeys(re.findall(r'artifacts: stored as (gs://\S+), generation ([1-9][0-9]*), sha256 ([0-9a-f]{64})', log))
if len(outputs) != 1:
    raise SystemExit(f'UNKNOWN: log names {len(outputs)} distinct completed artifacts')
uri, generation, expected = next(iter(outputs))
archive = run_folder / 'artifacts.tar.gz'
if not archive.exists():
    temporary = run_folder / 'artifacts.download'
    subprocess.run(['gcloud', 'storage', 'cp', f'{uri}#{generation}', str(temporary)], check=True)
    with temporary.open('rb') as stream:
        actual = sha256(stream.read()).hexdigest()
    if actual != expected:
        raise SystemExit(f'Artifact SHA-256 mismatch, expected {expected}, read {actual}')
    temporary.rename(archive)
with archive.open('rb') as stream:
    actual = sha256(stream.read()).hexdigest()
if expected != actual:
    raise SystemExit(f'Local artifact SHA-256 mismatch, expected {expected}, read {actual}')
print(f'{uri}#{generation} SHA-256 {actual}')
summary = subprocess.check_output([sys.executable, str(Path(__file__).with_name('summarize.py')), str(archive), *sys.argv[2:]], text=True)
(run_folder / 'summary.txt').write_text(summary)
for line in summary.splitlines():
    if line.startswith(('W9_BOUND', 'NAV_RESULT', 'NAV_FAULT', 'NAV_TIMING_', 'navigation-acceptance=', 'chromium-', 'iphone-', 'OLD_TAB_')) or 'UNKNOWN' in line:
        print(line)
