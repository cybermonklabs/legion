import json,sys
b={r['id']:r for r in map(json.loads,open(sys.argv[1]))}
for k in sys.argv[2:]:
    r=b[k]; print(k, 'ok' if r['ok'] else 'WRONG'); print('   ',json.dumps(r['t'])); print('   ',json.dumps(r['w']))
