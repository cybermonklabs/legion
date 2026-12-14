import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
DATA=json.loads(zlib.decompress(base64.b64decode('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')))
BASE=DATA['base']
OUT=pathlib.Path('/work/artifacts/vkm-h5')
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
print('VKM-COMMITTED-CONTROLS-H5-QUALIFIED',BASE,flush=True)
