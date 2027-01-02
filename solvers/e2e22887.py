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
def order(n): return lambda t:rep(t,'sort: "-seq" }','order: "desc" }',n)
def pages(t): return order(1)(rep(t,'{ limit: 200, sort: "-seq" } : { before: `${before}`, limit: 200 }','{ limit: 200, order: "desc" } : { before, limit: 200 }'))
mine={'ask-card-define.e2e.ts':define,'activity.e2e.ts':order(2),'conversation-tree-landing.e2e.ts':order(2),'issue-page-l.e2e.ts':order(3),
 'issue-page-m.e2e.ts':pages,'issue-page-threads.ts':order(1),'issue-threads-tab.e2e.ts':order(3),'question-map-load.e2e.ts':order(2)}
hf=sys.argv[1]; main=os.environ.get('FJ_MAIN') or 'refs/heads/main'
N='refs/j/'+re.sub(r'\W','_',hf)+'/'
typed='"/api/v2/issues/{key}/events"' in subprocess.run(['git','-C',R,'show',N+'main:'+D+'api.ts'],capture_output=True,text=True,check=True).stdout
if not typed: mine={}
theirs=set(subprocess.run(['git','-C',R,'diff-tree','-r','--name-only','--no-renames',N+'base',N+'main'],capture_output=True,text=True,check=True).stdout.split('\n'))
mine={D+p:f for p,f in mine.items()}
if typed: mine['packages/pi-legion/scripts/skill-scenarios/seed.ts']=lambda t:rep(t,'after: `${page.at(-1)?.seq}`','after: page.at(-1)?.seq')
SOLVE={D+'api.ts':api,**{p:(lambda t,m,f=f:f(t)) for p,f in mine.items() if p in theirs}}
OURS={p:f for p,f in mine.items() if p not in theirs}
