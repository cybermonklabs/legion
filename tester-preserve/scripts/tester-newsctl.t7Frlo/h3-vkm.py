import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
DATA=json.loads(zlib.decompress(base64.b64decode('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')))
BASE=DATA['base']
OUT=pathlib.Path('/work/artifacts/vkm-h3')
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
print('VKM-COMMITTED-CONTROLS-H3-QUALIFIED',BASE,flush=True)
