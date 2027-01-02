"""Solver for x/fastjoin3.py, for the join of INFRA-10462/script-callers (#22648) with a main that holds #22712: our shared server stays,
and answers the events of TEST-1 at the v2 address as a page, as #22712 does."""
import os,re,subprocess,sys
R=os.environ['TMPDIR']+'/i10462/jr.git'; N='refs/j/'+re.sub(r'\W','_',sys.argv[1])+'/'; P='scripts/dispatch/__tests__/ask-census-json.test.ts'
A='''    if (url.pathname === "/api/v1/issues/TEST-1/events") {
      return Response.json(url.searchParams.get("after") === "0" ? issueOneEvents : []);
    }
'''
B='''    if (url.pathname === "/api/v2/issues/TEST-1/events") {
      const items = url.searchParams.get("after") === "0" ? issueOneEvents : [];
      return Response.json({ items, total: items.length, limit: 200, offset: 0 });
    }
'''
def census(t,m):
    o=subprocess.run(['git','-C',R,'show',N+'ours:'+P],capture_output=True,text=True,check=True).stdout
    assert o.count(A)==1 and m.count('/api/v2/issues/TEST-1/events')==1; return o.replace(A,B)
SOLVE={P:census}
