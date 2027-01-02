"""Solver for x/fastjoin3.py, for the join of INFRA-10462/web-callers (#22646) with a main that holds the group of 2 January:
failed-read-retry.e2e.ts fails the two reads at the address that each side moved."""
import re
def retry(t,m):
    t,n=re.subn(r'<<<<<<< [^\n]*\n[^\n]*/api/v1/projects/CORE/artifacts/[^\n]*\n([^\n]*/api/v2/issues/[^\n]*\n)=======\n([^\n]*/api/v2/projects/CORE/artifacts[^\n]*\n)[^\n]*/api/v1/issues/[^\n]*\n>>>>>>> [^\n]*\n',r'\2\1',t)
    assert n==1; return t
SOLVE={'packages/dispatch/e2e/failed-read-retry.e2e.ts':retry}
