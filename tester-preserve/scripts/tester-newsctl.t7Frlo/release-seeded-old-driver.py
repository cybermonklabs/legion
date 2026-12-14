import base64,json,pathlib,re,subprocess,sys
spec=json.loads(pathlib.Path('/work/tmp/release-seeded-spec.json').read_text())
out=pathlib.Path('/work/out/logs')
cmd=['go','-C','packages/daemon','test','-p=1','-count=1','-v','-timeout','30m','-run','^TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy$','./internal/daemon/']
target='TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy'
for label,key,negative in [('seeded-global-branch-control','combined',True),('extra-ref-only-positive','fixture',False)]:
    patch=out/(label+'.patch')
    patch.write_bytes(base64.b64decode(spec[key]))
    subprocess.run(['git','diff','--exit-code'],check=True)
    subprocess.run(['git','apply',str(patch)],check=True)
    try:
        p=subprocess.run(cmd,capture_output=True,text=True)
        text=(p.stdout or '')+'\n'+(p.stderr or '')
        (out/(label+'.out')).write_text(text)
    finally:
        subprocess.run(['git','apply','-R',str(patch)],check=True)
        subprocess.run(['git','diff','--exit-code'],check=True)
    invalid=bool(re.search(r'--- SKIP:|^panic:|\[build failed\]|\[setup failed\]|\[no test files\]',text,re.M))
    if negative:
        required=['the task this release composed for the reviewer of','names the working copy legion/','.default','want the issue\'s own']
        failures=re.findall(r'^\s*--- FAIL: (\S+)',text,re.M)
        valid=p.returncode!=0 and not invalid and target in failures and all(x in text for x in required)
        print('NEGATIVE',label,'exit',p.returncode,'prescribed-reviewer-assertion',valid,flush=True)
        for line in text.splitlines():
            if 'the task this release composed for the reviewer of' in line:
                print('REVIEWER-ASSERTION',line.strip(),flush=True)
    else:
        runs=len(re.findall(r'^=== RUN\s+'+re.escape(target)+r'\s*$',text,re.M))
        passes=len(re.findall(r'^--- PASS: '+re.escape(target)+r' ',text,re.M))
        valid=p.returncode==0 and not invalid and runs==1 and passes==1
        print('POSITIVE',label,'exit',p.returncode,'runs',runs,'passes',passes,'valid',valid,flush=True)
    if not valid:
        print(text,flush=True)
        raise SystemExit(1)
print('SEEDED-CONTROL-AND-FIXTURE-POSITIVE-PASS',spec['head'],flush=True)
