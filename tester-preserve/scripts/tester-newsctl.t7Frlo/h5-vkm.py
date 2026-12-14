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
