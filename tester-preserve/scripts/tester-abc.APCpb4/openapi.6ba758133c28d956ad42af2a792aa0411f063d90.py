import json, os, pathlib, subprocess
os.set_blocking(1, True); os.set_blocking(2, True)
HEAD = '6ba758133c28d956ad42af2a792aa0411f063d90'
TREE = '70b8cb31860ab5619d110b21b73076fb82c3ac3d'
NAMES = ['TestOpenAPIDocumentIsTheSameBytesEveryRun', 'TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites']
def git(*a): return subprocess.check_output(['git', *a], text=True).strip()
if git('rev-parse', 'HEAD') != HEAD or git('rev-parse', 'HEAD^{tree}') != TREE or git('status', '--porcelain'):
    raise ValueError('wrong or dirty source')
print('SOURCE', HEAD, 'TREE', TREE, flush=True)
out = pathlib.Path('/work/artifacts/role-openapi'); out.mkdir(parents=True, exist_ok=True)
cmd = ['go', 'test', '-count=1', '-json', '-p=1', '-parallel=1', '-timeout=30m', '-run', '^(' + '|'.join(NAMES) + ')$', './internal/dispatch/api']
print('COMMAND', json.dumps(cmd), flush=True)
with (out / 'openapi.jsonl').open('w') as f:
    p = subprocess.run(cmd, cwd='packages/envoy', stdout=f, stderr=subprocess.STDOUT, env={**os.environ, 'GOMAXPROCS': '2'})
text = (out / 'openapi.jsonl').read_text()
events = [json.loads(l) for l in text.splitlines() if l.startswith('{')]
rows = {}
for e in events:
    if e.get('Test') and e.get('Action') in ('run', 'pass', 'fail', 'skip'):
        rows.setdefault(e['Test'], []).append(e['Action'])
bad = [e for e in events if e.get('Action') == 'build-fail']
receipt = {'head': HEAD, 'tree': TREE, 'command': cmd, 'exit': p.returncode, 'rows': rows, 'build_fail': bool(bad)}
(out / 'receipt.json').write_text(json.dumps(receipt, indent=2) + '\n')
print('ROWS', json.dumps(rows), flush=True)
if p.returncode or bad or any(rows.get(n, []).count('run') != 1 or rows.get(n, []).count('pass') != 1 for n in NAMES) or any('skip' in v or 'fail' in v for v in rows.values()):
    print(text[-4000:], flush=True); raise SystemExit('the two OpenAPI tests did not each run once and pass')
if git('status', '--porcelain'): raise ValueError('source not restored')
print('ROLE-OPENAPI-QUALIFIED', HEAD, flush=True)
