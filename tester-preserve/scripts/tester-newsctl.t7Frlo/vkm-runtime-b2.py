import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
DATA=json.loads(zlib.decompress(base64.b64decode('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')))
BASE=DATA['base']
OUT=pathlib.Path('/work/artifacts/vkm-b2')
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
print('VKM-COMMITTED-CONTROLS-B2-QUALIFIED',BASE,flush=True)
