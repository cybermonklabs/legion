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
