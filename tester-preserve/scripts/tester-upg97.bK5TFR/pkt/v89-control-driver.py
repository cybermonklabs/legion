import base64,hashlib,json,os,pathlib,re,subprocess,sys
ROOT=pathlib.Path('/work/src'); OUT=pathlib.Path('/work/out/logs'); OUT.mkdir(parents=True,exist_ok=True)
items=json.loads(base64.b64decode(sys.argv[1])); results=[]
def run(args):
 return subprocess.run(args,cwd=ROOT,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
for item in items:
 key=item['id']; patch=item['patch'].encode(); assert hashlib.sha256(patch).hexdigest()==item['sha256']
 p=OUT/(key+'.patch');p.write_bytes(patch)
 assert run(['git','status','--porcelain']).stdout.strip()==''
 applied=run(['git','apply',str(p)]); assert applied.returncode==0,applied.stdout
 try:
  args=item.get('command') or ['go','-C','packages/daemon','test','-p=1','-count=1','-v','-timeout','30m','-run','^'+item['test']+'$','./internal/store/']
  print('BEGIN',key,'COMMAND',json.dumps(args),flush=True)
  result=run(args);text=result.stdout;(OUT/(key+'.out')).write_text(text);print(text,flush=True)
  if 'test' not in item:
   accepted=result.returncode==1; reason='the exact removed page produced no match'
  else:
   named=item['test']; began=bool(re.search(r'^=== RUN   '+re.escape(named)+r'$',text,re.M)); failed=bool(re.search(r'^--- FAIL: '+re.escape(named)+r' ',text,re.M))
   invalid=bool(re.search(r'--- SKIP:|no tests to run|\[build failed\]|^panic:|^fatal error:',text,re.M))
   missing=[s for s in item['contains'] if s not in text]
   cases=all(re.search(r'^\s*--- FAIL: '+re.escape(named+'/'+case)+r' ',text,re.M) for case in ('without_the_retired_table','with_the_historical_table')) if item.get('rollback_cases') else True
   accepted=result.returncode==1 and began and failed and not invalid and not missing and cases
   reason={'ran':began,'failed':failed,'invalid':invalid,'missing':missing,'rollback_cases_failed':bool(cases)}
  record={'id':key,'exit':result.returncode,'accepted':bool(accepted),'reason':reason,'patch_sha256':item['sha256'],'command':args}
  results.append(record); f=OUT/(key+'.json');f.write_text(json.dumps(record,indent=2))
  print('CONTROL',json.dumps(record),flush=True)
  store=run([os.environ['RT_STORE'],'put',str(f),'controls/'+key+'/result.json']);print(store.stdout,flush=True)
  if store.returncode: raise RuntimeError('the control result was not stored')
 finally:
  restored=run(['git','apply','-R',str(p)]);assert restored.returncode==0,restored.stdout
  assert run(['git','status','--porcelain']).stdout.strip()=='','source was not restored after '+key
(OUT/'results.json').write_text(json.dumps(results,indent=2))
print('V89-CONTROLS',len(results),'qualified',sum(r['accepted'] for r in results),flush=True)
sys.exit(0 if len(results)==8 and all(r['accepted'] for r in results) else 1)
