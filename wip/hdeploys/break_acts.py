import pathlib,sys
p=pathlib.Path(sys.argv[1])
if p.is_dir(): p=p/'packages/envoy/internal/dispatch/api/issues/priority_operations.go'
t=p.read_text()
for old,new in (('	if in.Sort == "at" {','	if in.Sort != "at" {'),('routing.PageQuery{Limit: in.Limit, Offset: in.Offset}','routing.PageQuery{Limit: in.Limit, Offset: 0}')):
    if t.count(old)!=1: sys.exit(old)
    t=t.replace(old,new)
p.write_text(t)
