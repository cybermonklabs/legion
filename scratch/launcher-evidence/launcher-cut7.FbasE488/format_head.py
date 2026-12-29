import json
from pathlib import Path
import re
import subprocess
import sys

root = Path(__file__).resolve().parent
old = Path('/work/.tmp/launcher-cut5.TPsm1mTS')
assert len(sys.argv) == 4
round_name, = {name.split('-')[0] for name in sys.argv[1:]}
assert round_name in {'round5', 'round6', 'round7', 'round8'}
prefix = '' if round_name == 'round5' else f'{round_name}-'
sha = ('f7005ad26f16527a15fc40560752d34561b02d0e' if round_name == 'round5'
       else json.loads((root / f'{round_name}-refs.json').read_text())['control'])
runs = []
samples = []
wall_times = []
refused = {}
for i, name in enumerate(sys.argv[1:], 1):
    folder = old / name
    proof, = folder.rglob('proof.json')
    run = re.fullmatch(r'test-target-(\d+)-1', proof.parent.name)[1]
    receipt = json.loads(proof.read_text())
    if receipt['certification_status'] == 'refused':
        refused[run] = receipt['errors']
    step = json.loads((root / f'{name}.step.json').read_text())
    assert step['conclusion'] == 'success'
    assert step['job_conclusion'] == ('failure' if run in refused else 'success')
    assert (folder / 'cache-receipt.txt').read_text().strip() == 'effective remote endpoints: []; 0 cached among 8 test results'
    cache_setup = (folder / 'cache-log.txt').read_text()
    assert 'setup-bazel:' in cache_setup
    assert not re.search(r'starting.*bazel-remote|cache-r2-|LEGION_CACHE_R2|--remote_cache=', cache_setup, re.I)
    result = subprocess.check_output(['python3', '-I', str(old / 'case_times.py'), sha, str(folder)], text=True)
    (root / f'{prefix}timing-{i}.txt').write_text(result)
    readings = re.findall(r'^(Test\w+)\t([\d.]+)\twall=([\d.]+)\t', result, re.M)
    lines = {name: elapsed for name, elapsed, _ in readings}
    assert len(readings) == len(lines) == 20
    wall_times.extend(float(wall) for _, _, wall in readings)
    samples.append(lines)
    runs.append(run)
assert len(set(runs)) == 3 and all(set(s) == set(samples[0]) for s in samples)
maximum = max(float(value) for sample in samples for value in sample.values())
assert 0 < maximum < 30 and max(wall_times) < 30, (maximum, max(wall_times))
links = ' · '.join(f'[{run}](https://github.com/cybermonklabs/legion/actions/runs/{run})' for run in runs)
certification = ''
if refused and all(errors and all('skipped cases' in error for error in errors) for errors in refused.values()):
    certification = f'GitHub marked {len(refused)} jobs failed because whole-run certification rejected skips outside the measured cases. The Bazel test step succeeded in each run. '
elif refused:
    certification = f'The collector refused whole-run certification on {len(refused)} runs. '
lines = [f'All 60 case readings at `{sha}` were under 30 s. The case-cap clock subtracts recorded wait from elapsed time. '
         f'The maximum on that clock was {maximum:.3f} s. The maximum elapsed time before subtracting wait was {max(wall_times):.3f} s. '
         'Each run packed eight uncached launcher shards and Bazel exited 0. '
         'The case-cap records and XML verdicts verify the 20 targeted cases. '
         + certification + links,
         '', '| Launcher case | Run 1 packed (s) | Run 2 packed (s) | Run 3 packed (s) |', '|---|---:|---:|---:|']
for case in sorted(samples[0]):
    lines.append(f'| `{case}` | ' + ' | '.join(s[case] for s in samples) + ' |')
output = root / f'{prefix}head-timings.md'
output.write_text('\n'.join(lines) + '\n')
print(output)
