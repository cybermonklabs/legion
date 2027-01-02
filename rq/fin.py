import sys
d='/legion/scratch/tmp/rq/'; run='20270102T021611Z-88b19d794bef-50ad'; res=sys.argv[1]
t=open(d+'verification.md').read().replace('@@F@@',run).replace('@@FR@@',res); open(d+'verification.md','w').write(t)
t=open(d+'res.run.tpl').read().replace('@@F@@',run); assert '@@' not in t; open(d+'res.run','w').write(t)
t=open(d+'res.observed.tpl').read().replace('@@CARRY@@',''); assert '@@' not in t; open(d+'res.observed','w').write(t)
