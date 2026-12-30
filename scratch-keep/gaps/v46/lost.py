"""lost.py : each build of builds.py and older_builds.py whose text no longer stands once."""
import re,sys
G='/legion/scratch/tmp/core62/gaps/'; t=open(G+'v46/builds.py').read()
t=t[:t.index("sys.path.insert(0,G+'v46'); import older_builds as O")].replace('for n,x,y in edits: assert src[n].count(x)==1,(id,src[n].count(x),x)','[print(id,"|",case,"|",n,src[n].count(x),repr(x)[:200]) for n,x,y in edits if src[n].count(x)!=1]')
exec(t); sys.path.insert(0,G+'v46'); import older_builds as O; O.add(b,R,M,I)
