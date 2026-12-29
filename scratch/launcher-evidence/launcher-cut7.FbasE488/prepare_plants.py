import json
from pathlib import Path
import re
import runpy
import subprocess
import sys

base = Path(__file__).resolve().parent
prior = Path('/work/.tmp/launcher-cut5.TPsm1mTS')
args = sys.argv[1:]
round_name = args.pop(0) if args[:1] in (['round6'], ['round7'], ['round8']) else 'round5'
prefix = '' if round_name == 'round5' else f'{round_name}-'
refs = json.loads((base / ('refs.json' if round_name == 'round5' else f'{round_name}-refs.json')).read_text())
reader = runpy.run_path(str(prior / 'race_result.py'))
case_lines = reader['case_lines']
checks = {
    'follows-one': r'volumedelete_test\.go:1040: the bait .+/system/tmp/notes\.md: open .+: no such file or directory',
    'entries-stay': r'volumedelete_test\.go:(1084|1218): 4 of the 4 entries .+ are still there',
    'protected-gone': r'volumedelete_test\.go:(1086|1220): the protected file .+/go\.mod: lstat .+: no such file or directory',
}
folder = prior / f'{round_name}-race'
assert (folder / 'cache-receipt.txt').read_text().strip() == 'effective remote endpoints: []; 0 cached among 8 test results'
logs = reader['main'](folder, refs['race'], require_targeted=True, verbose=False)
modes = reader['MODES']
volume, vm = reader['VOLUME'], reader['VM']
miss_lines = {f'{volume}/gVisor': 1078, f'{volume}/microVM': 1078, vm: 1213}
zero_lines = {f'{volume}/gVisor': 1081, f'{volume}/microVM': 1081, vm: 1215}
seen_late = 0
matched = {plant: 0 for plant in ['none', *checks]}
reported = []
events = 0
for path, _, arms in logs:
    for name, text in arms:
        if name in matched:
            verb = 'PASS' if name == 'none' else 'FAIL'
            assert all(re.search(rf'--- {verb}: {re.escape(case)} \(', text) for case, _ in modes), (path, name)
            if name != 'none':
                for case, mode in modes:
                    assert any(subject == case and re.search(checks[name], line) for subject, line in case_lines(text)), (path, name, case, mode)
            matched[name] += 1
        elif name == 'never-lands':
            events += len(reader['SUPPRESSED'].findall(text))
            for case, _ in modes:
                misses = [line for subject, line in case_lines(text) if subject == case
                          and '/system/tmp landed in none' in line and reader['MISSED'].match(line)]
                assert len(misses) == 1 and f'volumedelete_test.go:{miss_lines[case]}:' in misses[0], (path, case)
        elif name == 'no-deletions':
            reported.extend(int(count) for _, _, count in reader['WITHHELD'].findall(text))
            for case, _ in modes:
                failures = [line for subject, line in case_lines(text) if subject == case and reader['ZERO'].match(line)]
                assert len(failures) == 1 and f'volumedelete_test.go:{zero_lines[case]}:' in failures[0], (path, case)
        elif name == 'swap-late':
            for case, _ in modes:
                misses = [line for subject, line in case_lines(text) if subject == case and reader['MISSED'].match(line)]
                assert len(misses) == 17 and all(f'volumedelete_test.go:{miss_lines[case]}:' in line for line in misses), (path, case)
            seen_late += 1
assert set(matched.values()) == {2}
assert seen_late == 2
assert events >= 6 and len(reported) >= 6 and min(reported) > 0
amount = str(reported[0]) if len(set(reported)) == 1 else f'{min(reported)} to {max(reported)}'
if args == ['--race-only']:
    print(f'{refs["race"]} packed: {events} suppressed events, withheld deletions {amount}, '
          f'{seen_late} late-link replicas, two verified copies of each control and assertion arm')
    sys.exit(0)
assert not args
run_ids = {arm: re.fullmatch(r"test-target-(\d+)-1", next((prior / f"{round_name}-{arm}").rglob("proof.json")).parent.name)[1] for arm in ("race", "p1a", "p1b")}
links = ' · '.join(f'[{arm}](https://github.com/cybermonklabs/legion/commit/{refs[arm]})' for arm in ('race', 'p1a', 'p1b'))
p1b_result = 'The reset diagnostic named the actual live PID in the other mount namespace. The witness is `testpg_disk_test.go:665`. The assertion failed at `:670`.'
if round_name in {'round7', 'round8'}:
    identity = json.loads((base / f'{round_name}-p1b-source.json').read_text())
    assert identity['sha'] == refs['p1b']
    p1b_result = ('The reset diagnostic named the live holder in another mount namespace, where a bind mount '
                  'exposed the same directory inode. The witness is '
                  f'`testpg_disk_test.go:{identity["witness"]}`. The assertion failed at `:{identity["failure"]}`.')
text = f'''The three plant commits are direct children of `{refs['control'][:8]}`. The race run packed eight shards and ran two copies per arm. The unplanted exact-head timing runs exercised the corresponding PostgreSQL cases. {links}

| Plant | What the failing assertion observed |
|---|---|
| `never-lands` | All six case, mode and shard combinations recorded a matching `IN_DELETE` event suppressed at `volumedelete_test.go:963`, with {events} events in all. The assertion at `:1007` failed for `/system/tmp`. Go reported the callers at `:1078` and `:1213` because the function registers as a test helper. |
| `follows-one` | The uncovered `/system/tmp/notes.md` bait was missing. All six combinations failed at `volumedelete_test.go:1040`. |
| `no-deletions` | The mutation withheld sweep reports of {amount} deletions while the accumulated count stayed zero. All six combinations failed the zero-count assertion at `volumedelete_test.go:1081` or `:1215`. |
| `entries-stay` | All four ordinary entries remained in the racing fixture. All six combinations failed at `volumedelete_test.go:1084` or `:1218`. |
| `protected-gone` | `lstat` failed for the protected `go.mod`. All six combinations failed at `volumedelete_test.go:1086` or `:1220`. |
| `swap-late` | Both replicas verified 17 uncredited links in each of three case and mode combinations. Each corresponding “landed in none” assertion at `volumedelete_test.go:1007` failed. Go reported the callers at `:1078` and `:1213`. |
| `swap-late-nocheck` | Both replicas verified 17 credited links in each of the same three combinations and passed. |
| `holders-none` | The same process held the same cluster inode as its cwd changed from `data` to `data.reset`. The witness is `testpg_disk_test.go:656`. The reset invariant failed at `:660`. |
| `no-signal-grant` | The PostgreSQL login lacked `pg_signal_backend` at `testpg_disk_test.go:423`. The reset line at `:427` named the databases. |
| `holders-anyns` | {p1b_result} |

Both unplanted race controls passed. All packed hosted plant runs recorded zero cache hits across eight shards. [Race](https://github.com/cybermonklabs/legion/actions/runs/{run_ids["race"]}) · [P1a](https://github.com/cybermonklabs/legion/actions/runs/{run_ids["p1a"]}) · [P1b](https://github.com/cybermonklabs/legion/actions/runs/{run_ids["p1b"]})
'''
for arm, count in [('p1a', 2), ('p1b', 1)]:
    result = (base / f'{round_name}-{arm}.verified.txt').read_text()
    assert 'UNKNOWN' not in result and result.count('packed hosted ') == count
output = base / f'{prefix}plant-evidence.md'
output.write_text(text)
print(output)
