import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
DATA=json.loads(zlib.decompress(base64.b64decode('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')))
BASE=DATA['base']
OUT=pathlib.Path('/work/artifacts/vkm-h4')
OUT.mkdir(parents=True,exist_ok=True)
jj=['jj','--config','user.name="Legion Tester"','--config','user.email="legion-reviewer[bot]@users.noreply.github.com"']
def checked(cmd):
    p=subprocess.run(cmd,capture_output=True,text=True)
    if p.returncode:
        raise RuntimeError(str(cmd[:4])+': '+p.stdout+p.stderr)
    return p.stdout.strip()
if checked(['git','rev-parse','HEAD'])!=BASE or checked(['git','rev-parse','HEAD^{tree}'])!=DATA['tree'] or checked(['git','status','--porcelain']):
    raise ValueError('wrong or dirty base')
print('SOURCE',BASE,'TREE',DATA['tree'],flush=True)
bundle=pathlib.Path('/work/tmp/vkm-controls.bundle')
blob=base64.b64decode(DATA['bundle_b64'])
if hashlib.sha256(blob).hexdigest()!=DATA['manifest']['bundle']['sha256']:
    raise ValueError('bundle hash mismatch')
bundle.write_bytes(blob)
(OUT/'controls.bundle').write_bytes(blob)
(OUT/'commit-manifest.json').write_text(json.dumps(DATA['manifest'],indent=2)+'\n')
checked(['git','bundle','verify',str(bundle)])
refs=['refs/heads/'+m['branch']+':refs/remotes/vkm-controls/'+m['branch'] for m in DATA['manifest']['controls'].values()]
checked(['git','fetch','--no-tags',str(bundle),*refs])
checked(jj+['git','init','--colocate','.'])
receipt={'head':BASE,'tree':DATA['tree'],'transport':'verified local Git bundle; no credentials or remote push needed','controls':{},'positive':{}}
def run(label,cmd,names,positive):
    print('COMMAND',label,json.dumps(cmd),flush=True)
    with (OUT/(label+'.jsonl')).open('w') as stream:
        p=subprocess.run(cmd,stdout=stream,stderr=subprocess.STDOUT,env={**os.environ,'GOMAXPROCS':'2'})
    text=(OUT/(label+'.jsonl')).read_text()
    (OUT/(label+'.process.json')).write_text(json.dumps({'exit':p.returncode})+'\n')
    events=[json.loads(line) for line in text.splitlines() if line.startswith('{')]
    if not events or any(e.get('Action') in ['skip','build-fail'] for e in events) or re.search(r'(?m)^panic:|\[build failed\]|\[setup failed\]',text):
        raise ValueError(label+': empty/skip/build/panic')
    action='pass' if positive else 'fail'
    if p.returncode!=(0 if positive else 1):
        raise ValueError(label+': wrong exit '+str(p.returncode))
    for name in names:
        if sum(e.get('Test')==name and e.get('Action')=='run' for e in events)!=1 or sum(e.get('Test')==name and e.get('Action')==action for e in events)!=1:
            raise ValueError(label+': missing test outcome '+name)
    if positive and any(e.get('Action')=='fail' for e in events):
        raise ValueError(label+': failed positive')
    for e in events:
        if e.get('OutputType')=='error':
            print('ASSERT',e['Output'].strip()[:1200],flush=True)
    return {'command':cmd,'exit':p.returncode,'tests':names}
# The check requires every committed control before the unmodified positives.
for c in DATA['spec']:
    m=DATA['manifest']['controls'][c['id']]
    line=checked(['git','show','-s','--format=%H %P %T',m['sha']]).split()
    if line!=[m['sha'],BASE,m['tree']]:
        raise ValueError('wrong committed control parent/tree: '+c['id'])
    paths=checked(['git','diff','--name-only',BASE,m['sha']]).splitlines()
    if paths!=m['changed_paths']:
        raise ValueError('wrong committed control paths')
    checked(jj+['new',m['sha']])
    if checked(['git','diff',m['sha'],'--name-only']):
        raise ValueError('working tree differs from committed control')
    (OUT/(c['id']+'.diff')).write_text(checked(['git','diff',BASE,m['sha']])+'\n')
    cmd=['go','-C','packages/daemon','test','-json','-p=1','-parallel=1','-count=1','-timeout=20m','-run',c['run'],*c['packages']]
    result=run(c['id'],cmd,c['expected_fail'],False)
    result.update({'commit':m['sha'],'parent':BASE,'tree':m['tree'],'paths':paths})
    receipt['controls'][c['id']]=result
    (OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
    print('CONTROL-COMMIT',c['id'],m['sha'],'parent',BASE,'exit',result['exit'],flush=True)
checked(jj+['new',BASE])
if checked(['git','diff',BASE,'--name-only']):
    raise ValueError('source did not return to base')
positive={
 './internal/daemon/':['TestADesignNewsOfAStepAKeyedAgentWorksReachesThatAgentsClaim'],
 './internal/workflow/':['TestAMergeForwardMessageNamesTheClaimOfItsRolesStep','TestAKeyedAgentAskedToMergeIsAskedAgainAtItsNextLaunchAndNeverHeld','TestAKeyedAgentWhosePhaseAWaitOnChildrenEndsIsToldToFinishTheMergeItOwes','TestTheAgentOfAKeyGetsOneLandedMessageForAMergeThatLandsWhileItTests']}
for pkg,names in positive.items():
    cmd=['go','-C','packages/daemon','test','-json','-p=1','-parallel=1','-count=1','-timeout=20m','-run','^('+'|'.join(names)+')$',pkg]
    label='positive-'+pkg.strip('./').replace('/','-')
    receipt['positive'][pkg]=run(label,cmd,names,True)
    (OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
    print('POSITIVE-QUALIFIED',pkg,flush=True)
receipt['restored']=not checked(['git','diff',BASE,'--name-only'])
(OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
print('VKM-COMMITTED-CONTROLS-H4-QUALIFIED',BASE,flush=True)
