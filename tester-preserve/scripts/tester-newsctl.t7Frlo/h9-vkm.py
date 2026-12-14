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
