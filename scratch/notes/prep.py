import gzip,json,collections,os
D='/legion/scratch/tmp/arch-7430/places-count.hmtd/'
J=lambda p: json.load(gzip.open(p))
rows=J(D+'rows2.json.gz')
by=collections.defaultdict(list); c=collections.Counter()
for i,r in rows.items():
    a=r['anchor']
    if not a or r['resolved'] or r['deleted_at']: c['over']+=1; continue
    s=r.get('suggestion')
    if s and (s.get('accepted') is not None or (s.get('kind') or 'replace')!='replace'): c['decided or other suggestion']+=1; continue
    first=''
    p=D+f'raw/first/{i}.json.gz'
    if os.path.exists(p):
        f=J(p); f=f.get('comment',f); first=(f.get('anchor') or {}).get('quote') or ''
    if not a['orphaned'] and (not first or first==a['quote']): c['placed on its first words']+=1; continue
    c['lost' if a['orphaned'] else 'placed on other words']+=1
    by[a['artifact_id']].append(dict(id=i,mark=a['mark_id'],type='ask' if r['src'].startswith('ask') else 'proofSuggestion' if s else 'proofComment',quote=a['quote'],block=a.get('block_id') or a.get('cleared_block_id') or '',first=first,lost=a['orphaned'],created=r['created_at']))
out=open('/legion/scratch/tmp/places-return.DoTn/private/check.jsonl','w'); miss=0
for a,l in by.items():
    p=D+f'raw/text/{a}.json.gz'
    if not os.path.exists(p): miss+=len(l); continue
    d=J(p); l.sort(key=lambda r:(r['created'],r['id']))
    out.write(json.dumps(dict(doc=a,markdown=d['markdown'],blocks=[dict(id=b['id'],type=b['type'],frm=b['from'],to=b['to'],table=b.get('table')) for b in d['blocks']],rows=l))+'\n')
print(len(by),dict(c),'rows without a text',miss)
