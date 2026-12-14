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
