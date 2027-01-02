"""Solver for x/fastjoin3.py, for the join of INFRA-10462/e2e-callers (#23146) with a main that holds #20737, #22887 or both.
With #22887: main's two event helpers stay, getEventLog also takes limit and sort, and our callers of getIssueEvents say order
again, as main's text has it. Without it: main's text, with our two helpers in the place of the old ones."""
import os,re,subprocess,sys
R=os.environ['TMPDIR']+'/i10462/jr.git'; D='packages/dispatch/e2e/'
def rep(t,a,b,n=1):
    assert t.count(a)==n,(t.count(a),n,a[:90]); return t.replace(a,b)
def helper(text,name):
    i=text.index(re.search(r'export (?:async )?function '+name+r'\(',text).group(0)); return text[i:text.index('\n}\n',i)+3]
def ours_text(): return subprocess.run(['git','-C',R,'show',N+'ours:'+D+'api.ts'],capture_output=True,text=True,check=True).stdout
def api(t,m):
    if not typed:
        o=ours_text()
        for n in ('getIssueEvents','getEventLog'): m=rep(m,helper(m,n),helper(o,n))
        return m
    return rep(rep(m,'''  { after }: { after?: number } = {},
''','''  {
    after,
    limit,
    sort,
  }: { after?: number } & Pick<Query<"/api/v2/events", "get">, "limit" | "sort"> = {},
'''),'''    { query: { after: after?.toString() } },
''','''    { query: { after: after?.toString(), limit, sort } },
''')
def define(t): return rep(t,'getEventLog({ after: `${eventsBefore}` })','getEventLog({ after: eventsBefore })')
def base(p): return subprocess.run(['git','-C',R,'show',N+'base:'+p],capture_output=True,text=True,check=True).stdout
# In these files our branch changes only the key of the order, or the form of `after`, so main's own text is the result.
PLAIN=[D+p for p in ('activity.e2e.ts','conversation-tree-landing.e2e.ts','issue-page-l.e2e.ts','issue-page-m.e2e.ts','issue-page-threads.ts','issue-threads-tab.e2e.ts','question-map-load.e2e.ts')]+['packages/pi-legion/scripts/skill-scenarios/seed.ts']
hf=sys.argv[1]; main=os.environ.get('FJ_MAIN') or 'refs/heads/main'
N='refs/j/'+re.sub(r'\W','_',hf)+'/'
typed='"/api/v2/issues/{key}/events"' in subprocess.run(['git','-C',R,'show',N+'main:'+D+'api.ts'],capture_output=True,text=True,check=True).stdout
theirs=set(subprocess.run(['git','-C',R,'diff-tree','-r','--name-only','--no-renames',N+'base',N+'main'],capture_output=True,text=True,check=True).stdout.split('\n'))
A=D+'ask-card-define.e2e.ts'
SOLVE={D+'api.ts':api}; OURS={}
if typed:
    for p in PLAIN:
        if p in theirs: SOLVE[p]=lambda t,m:m
        else: OURS[p]=lambda t,p=p:base(p)
    if A in theirs: SOLVE[A]=lambda t,m:define(t)
    else: OURS[A]=define
