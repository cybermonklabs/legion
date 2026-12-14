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
