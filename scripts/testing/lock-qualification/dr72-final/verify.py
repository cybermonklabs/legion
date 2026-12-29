import collections,json,pathlib,re,sys
config=json.loads(pathlib.Path(sys.argv[1]).read_text());text=pathlib.Path(sys.argv[2]).read_text()
results={test:action for action,test in re.findall(r'^\s*--- (PASS|FAIL|SKIP): (\S+) \(',text,re.M)}
passed={test for test,action in results.items() if action=='PASS'}
leaves={name for name in passed if not any(other.startswith(name+'/') for other in passed)}
bad=[]
if any(action!='PASS' for action in results.values()):bad.append('A selected test failed or skipped')
for name in config['required']:
 if name not in passed:bad.append('ABSENT OR NOT PASSED: '+name)
expected=set(config['crossing_leaves']);actual={name for name in leaves if name.split('/')[0] in config['crossing_roots']}
for name in sorted(expected-actual):bad.append('MISSING CROSSING: '+name)
for name in sorted(actual-expected):bad.append('UNEXPECTED CROSSING: '+name)
for line in bad:print(line)
print('crossing leaves passed: %d, want %d'%(len(actual),len(expected)))
print('required test roots passed: %d, want %d'%(sum(name in passed for name in config['required']),len(config['required'])))
print('test actions:',dict(collections.Counter(results.values())))
sys.exit(bool(bad))
