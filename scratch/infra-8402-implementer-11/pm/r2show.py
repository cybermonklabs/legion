import sys,json
for l in sys.stdin:
    if not l.startswith('{'): continue
    r=json.loads(l); bad=[s for s in('page','headless') if r.get(s,{}).get('words')!='same']
    print(("LOST " if bad else "ok   ")+r['name'],bad if bad else '', r.get('error',''), json.dumps(r.get('page',{}).get('written',''),ensure_ascii=True)[:150], r.get('page',{}).get('doc'), r.get('headless',{}).get('doc'), '' if r.get('page',{}).get('written')==r.get('headless',{}).get('written') else 'HEADLESS '+json.dumps(r.get('headless',{}).get('written',''))[:120])
