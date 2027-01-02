import subprocess
# Each plant answers an error of the store at one write of the clean-up like a success.
R='internal/roleservice/tidy.go'
P=[('linkdelete',"\t_, err = e.stores.Links.Delete(ctx, key, revision)\n\treturn err\n","\t_, _ = e.stores.Links.Delete(ctx, key, revision)\n\treturn nil\n"),
('leasedelete',"\t\t\te.changed(ctx, f.Lease, rolelease.Lease{Role: role})\n\t\t}\n","\t\t\te.changed(ctx, f.Lease, rolelease.Lease{Role: role})\n\t\t}\n\t\terr = nil\n")]
for name,a,b in P:
    was=open(R).read(); assert was.count(a)==1,(name,was.count(a))
    try:
        open(R,'w').write(was.replace(a,b))
        r=subprocess.run(['go','test','-vet=off','-count=1','-p','1','-run','^TestZZAFaultAtEachCallOfTheCleanUp$','-v','./internal/roleservice'],capture_output=True,text=True)
    finally: open(R,'w').write(was)
    print(f'PLANT {name} exit {r.returncode}'); print(r.stdout+r.stderr)
