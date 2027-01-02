import pathlib,sys
p=pathlib.Path(sys.argv[1])/'packages/envoy/internal/dispatch/api/delivery/deploy_operations.go'; t=p.read_text()
for old,new in (('RunID: in.RunID, RunAttempt','RunID: in.RunAttempt, RunAttempt'),('	if created {\n','	if !created {\n'),('Offset: in.Offset','Offset: 0')):
    if t.count(old)!=1: sys.exit(old)
    t=t.replace(old,new)
p.write_text(t)
