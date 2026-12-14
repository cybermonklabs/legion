import base64, json, pathlib, re, subprocess, sys
BASE = 'c69105cf879de86a4247f103474937a202ab9170'
ROOT = pathlib.Path.cwd()
OUT = pathlib.Path('/work/out/logs')
OUT.mkdir(parents=True, exist_ok=True)
spec = json.loads(pathlib.Path('/work/tmp/vkm-spec.json').read_text())
jj = ['jj', '--config', 'user.name="Legion Tester"', '--config', 'user.email="legion-reviewer[bot]@users.noreply.github.com"']
def checked(cmd, **kw):
    p = subprocess.run(cmd, capture_output=True, text=True, **kw)
    if p.returncode:
        print(p.stdout, p.stderr, flush=True)
        raise RuntimeError(f'{cmd[:4]} exited {p.returncode}')
    return p.stdout.strip()
checked(jj + ['git', 'init', '--colocate', '.'])
for c in spec:
    checked(jj + ['new', BASE])
    patch = pathlib.Path('/work/tmp') / (c['id'] + '.patch')
    patch.write_bytes(base64.b64decode(c['patch_b64']))
    checked(['git', 'apply', str(patch)])
    paths = checked(['git', 'diff', '--name-only']).splitlines()
    if not paths:
        raise RuntimeError('empty mutation')
    checked(jj + ['split', '-m', 'test: negative control ' + c['id']] + paths)
    sha = checked(jj + ['log','-r','@-','--no-graph','-T','commit_id'])
    parent = checked(jj + ['log','-r','@--','--no-graph','-T','commit_id'])
    if parent != BASE:
        raise RuntimeError(f'control {sha} has parent {parent}, not {BASE}')
    cmd = ['go','-C','packages/daemon','test','-p=1','-count=1','-v','-timeout','30m','-run',c['run']] + c['packages']
    p = subprocess.run(cmd,capture_output=True,text=True)
    text = (p.stdout or '') + '\n' + (p.stderr or '')
    (OUT / (c['id']+'.out')).write_text(text)
    (OUT / (c['id']+'.patch')).write_bytes(patch.read_bytes())
    failures = re.findall(r'^\s*--- FAIL: (\S+)',text,re.M)
    invalid = bool(re.search(r'--- SKIP:|^panic:|\[build failed\]|\[setup failed\]|\[no test files\]',text,re.M))
    expected = c['expected_fail'][0]
    if p.returncode == 0 or invalid or expected not in failures:
        print(text,flush=True)
        raise RuntimeError('negative control did not fail its test')
    print('CONTROL-COMMIT', c['id'], sha, 'parent', parent, 'exit', p.returncode, 'target', expected, flush=True)
    for line in text.splitlines():
        if re.search(r'_test\.go:\d+:',line) and '"time"' not in line and 'answered /healthz' not in line:
            print('ASSERT',line.strip(),flush=True)
checked(jj + ['new',BASE])
if checked(['git','diff',BASE,'--name-only']):
    raise RuntimeError('source did not return to base')
positive = {
    './internal/daemon/':['TestADesignNewsOfAStepAKeyedAgentWorksReachesThatAgentsClaim'],
    './internal/workflow/':['TestAMergeForwardMessageNamesTheClaimOfItsRolesStep','TestAKeyedAgentAskedToMergeIsAskedAgainAtItsNextLaunchAndNeverHeld','TestAKeyedAgentWhosePhaseAWaitOnChildrenEndsIsToldToFinishTheMergeItOwes','TestTheAgentOfAKeyGetsOneLandedMessageForAMergeThatLandsWhileItTests']
}
for pkg, names in positive.items():
    regex='^('+'|'.join(names)+')$'
    cmd=['go','-C','packages/daemon','test','-p=1','-count=1','-v','-timeout','30m','-run',regex,pkg]
    p=subprocess.run(cmd,capture_output=True,text=True)
    text=(p.stdout or '')+'\n'+(p.stderr or '')
    (OUT/('positive-'+pkg.strip('./').replace('/','-')+'.out')).write_text(text)
    invalid=bool(re.search(r'--- SKIP:|^panic:|\[build failed\]|\[setup failed\]|\[no test files\]',text,re.M))
    for name in names:
        runs=len(re.findall(r'^=== RUN\s+'+re.escape(name)+r'\s*$',text,re.M))
        passes=len(re.findall(r'^--- PASS: '+re.escape(name)+r' ',text,re.M))
        print('POSITIVE',BASE,pkg,name,'runs',runs,'passes',passes,flush=True)
        if p.returncode or invalid or runs!=1 or passes!=1:
            print(text,flush=True)
            raise RuntimeError('positive did not pass exactly once after controls')
print('VKM-COMMITS-AND-POSITIVE-PASS',BASE,flush=True)
