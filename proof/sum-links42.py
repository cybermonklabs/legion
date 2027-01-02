# sum-links42.py <log>: for each size of row 5b and each side, the last batch by part, the longest holds, and what each long hold wrote.
import re,sys,collections
def ms(s): return sum(float(v)*{"ms":1,"µs":.001,"s":1000,"m":60000}[u] for v,u in re.findall(r"([\d.]+)(ms|µs|m|s)",s))
K=[("Excerpts of the targets",r"reference_excerpt_freshness"),("Names of the nodes of links",r"update block_refs r set node_kind = coalesce"),("References of the document (refs)",r"(from|into|update) refs|from refs"),("Read of all links",r"select block_id, kind, to_kind, to_id, to_types"),("Which targets are issues",r"select key from issues"),("Graph: nodes, edges, events",r"graph_|with written as \( select kind, id, visib|insert into (public\.)?events|with incoming as"),("Old links out",r"delete from block_refs"),("Commit",r"^commit")]
size=lambda what:'22,800' if '12 links' in what else '98,800'
parts=collections.OrderedDict(); allh=collections.defaultdict(dict); notes=collections.defaultdict(list)
for l in open(sys.argv[1],errors='replace'):
    if re.search(r'LOCK LINKS|=== |panic|FAIL|model name|LOCK WAL [a-z]',l) : print(l.rstrip()[:200])
    h=re.match(r'(\d) (\w+)\| LOCK HOLD 5b run (\d), the pass (.*?), in batches of 2000, (\d+): ([\d.]+(?:ms|s)),',l)
    if h: allh[(h[1],h[2],h[3],size(h[4]))][int(h[5])]=ms(h[6]); continue
    m=re.match(r'(\d) (\w+)\| LOCK (SPENT|WAL|BUSY|WROTE) 5b run (\d), the pass (.*?), hold (\d+) of (\d+), held (\S+): (.*)',l)
    if not m: continue
    key=(m[1],m[2],m[4],size(m[5]),int(m[6]),int(m[7]),ms(m[8]))
    if m[3]!='SPENT': notes[key].append(m[3]+' '+m[9]); continue
    s=re.match(r'(\S+) between=(\w+) "?(.*)',m[9])
    k="Dispatch's own work between statements" if s[2]=='true' else next((n for n,p in K if re.search(p,s[3])),'The rest')
    parts.setdefault(key,collections.Counter())[k]+=ms(s[1])
for sz in ('98,800','22,800'):
    L=collections.defaultdict(list)
    for k,p in parts.items():
        if k[3]==sz and k[4]==k[5]-1: L[k[1]].append((k[6],p))
    print(f'\n##### {sz} links: the last batch')
    for s in L: print(s,len(L[s]),[round(h/1000,2) for h,_ in L[s]],'named',[round(sum(p.values())/max(h,1),2) for h,p in L[s]])
    names=sorted({n for s in L for _,p in L[s] for n in p},key=lambda n:(n=='The rest',-sum(p[n] for s in L for _,p in L[s])))
    for n in names: print(f"| {n} | "+" | ".join(f"{sum(p[n] for _,p in L[s])/len(L[s]):.0f} ms" for s in ('change','main') if L[s])+" |")
    print("| **All of it** | "+" | ".join(f"**{sum(h for h,_ in L[s])/len(L[s])/1000:.2f} s**" for s in ('change','main') if L[s])+" |")
    print('longest hold of each pass:')
    for k,v in allh.items():
        if k[3]==sz:
            b=max(v,key=v.get); print('  ',k[:3],f'{len(v)} holds, longest {b} with {v[b]/1000:.2f} s; over 1.5 s:',{i:round(x/1000,2) for i,x in v.items() if x>1500})
print('\n##### holds over 1.5 s')
for k,p in parts.items():
    if k[6]>1500:
        print('\n',k[:4],f'hold {k[4]} of {k[5]}, {k[6]/1000:.2f} s:',', '.join(f'{n} {v:.0f}' for n,v in p.most_common(5)))
        for n in notes[k]: print('     ',n[:200])
