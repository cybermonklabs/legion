import collections,os,re,subprocess,sys
W=os.environ['LEGION_WORKSPACE']; base,group,join=sys.argv[1:4]; here=os.path.dirname(os.path.abspath(__file__))
TABLES=r'server_process_(rank_lock_order|keyword_spec_vectors|version_forms|fence_protocols|excerpts_owed_by_document|mergeable_barriers)|embedding_window_states|search_term_(queue|stats|totals)|search-term-stats'
def git(*a): return subprocess.run(['git','-C',W,*a],stdout=subprocess.PIPE,check=False)
def kind(f):
    if '/migrations/' in f: return 'migration'
    if f.endswith('_test.go') or re.search(r'/testdata/|test/|/e2e/|\.test\.|/tests/',f): return 'test'
    if f.endswith(('.md','.yaml','.tsv','.txt','.json')): return 'text'
    return 'code'
grp=set(git('diff','--name-only','--no-renames',base,group).stdout.decode().split('\n'))-{''}
r=git('grep','--threads=1','-I','-nE',TABLES,join,'--','.'); assert r.returncode==0,r.returncode
rows=[l.split(':',3) for l in r.stdout.decode('utf8','replace').split('\n') if l]
print('TABLES: %d lines in %d files of the whole join; the group changed %d paths'%(len(rows),len({x[1] for x in rows}),len(grp)))
for _,f,n,t in rows:
    if kind(f)=='code' or (kind(f)=='migration' and f in grp): print('  ',kind(f),'GROUP' if f in grp else 'old',f+':'+n,t.strip()[:110])
names=set(open(os.path.join(here,'gone-names.txt')).read().split())-{'__pkg__','exports_files','processestest','com_github_google_uuid'}
word=re.compile(r'[A-Za-z_][A-Za-z0-9_]{5,}'); cur=''; n=0; hits=[]
p=subprocess.Popen(['git','-C',W,'diff','-U0','--no-renames',base,group],stdout=subprocess.PIPE)
for raw in p.stdout:
    l=raw.decode('utf8','replace')
    if l.startswith('+++ '): cur=l[6:].strip(); continue
    if l[:1]!='+': continue
    n+=1; h=set(word.findall(l))&names
    if h: hits.append((cur,','.join(sorted(h)),l.strip()[:120]))
assert p.wait()==0
print('NAMES: %d removed names in %d added lines of the group, whole repository: %d hits'%(len(names),n,len(hits)))
for h in hits: print('  ',*h,sep=' | ')
x=git('grep','--threads=1','-I','-nE',r'excerpt_version( is null|.* = null)|excerpts? null',join,'--','packages/envoy/internal/dispatch')
ex=[l.split(':',3) for l in x.stdout.decode('utf8','replace').split('\n') if l]
print('EXCERPT MARKS: readers of a null excerpt_version in files of the group:')
for _,f,n,t in ex:
    if f in grp and kind(f)!='test': print('  ',f+':'+n,t.strip()[:150])
