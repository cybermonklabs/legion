"""controls.py: at the checked-out head, each control's test passes, fails on its stored counts once the patch is applied, and passes again after it is reversed."""
import json, os, re, subprocess, sys
from pathlib import Path
root, here, out = (Path(a).resolve() for a in sys.argv[1:4]); out.mkdir(parents=True, exist_ok=True)
CONTROLS = [
    ('batch-locks-late', 'TestAWalkBatchCountsTheRowOfTheWriterItWaitedFor', ['WORDX alpha = 1, want 0', 'WORDX beta = 0, want 1']),
    ('recount-locks-late', 'TestARecountTakesTheCountsOfTheWriterItWaitedFor', ['WORDX beta = 2, want 1']),
    ('update-ignores-project', 'TestTheWordCountTriggersKeepAProjectOffTheListEqualToItsRows', ['after a move of a row to another project the word counts are not those of the rows they hold:', 'WORDB beta: kept 0, the rows hold 1']),
]
BAD = ('panic:', '--- SKIP:', 'test timed out', 'gave up waiting', '[build failed]')
sh = lambda *a, cwd=root: subprocess.run(a, cwd=cwd, capture_output=True, text=True)
def test(name, step):
    r = sh('go', 'test', '-p=2', '-count=1', '-timeout=5m', '-v', '-run', f'^{name}$', './internal/dispatch/store/', cwd=root / 'packages/envoy')
    text = (r.stdout + r.stderr).replace('\x16', ''); (out / f'{step}.txt').write_text(text); return r.returncode, text
verdicts = []; bad = 0
for control, name, wants in CONTROLS:
    patch = here / f'{control}.patch'; exits = []
    code, text = test(name, f'{control}-before'); exits.append(code); ok = code == 0 and f'--- PASS: {name} (' in text and not any(b in text for b in BAD)
    a = sh('git', 'apply', str(patch)); (out / f'{control}.diff').write_text(sh('git', 'diff').stdout)
    code, text = test(name, f'{control}-control'); exits.append(code); ok &= a.returncode == 0 and code == 1 and f'--- FAIL: {name} (' in text and all(w in text for w in wants) and not any(b in text for b in BAD)
    r = sh('git', 'apply', '--reverse', str(patch)); clean = sh('git', 'diff', '--exit-code').returncode == 0
    code, text = test(name, f'{control}-after'); exits.append(code); ok &= r.returncode == 0 and clean and code == 0 and f'--- PASS: {name} (' in text
    bad += not ok; verdicts.append({'control': control, 'test': name, 'exits': exits, 'required': wants, 'tree_restored': clean, 'holds': ok}); print(json.dumps(verdicts[-1]), flush=True)
(out / 'verdicts.json').write_text(json.dumps(verdicts, indent=1)); sys.exit(bool(bad))
