import sys
D='packages/envoy/internal/dispatch/'; C,S=D+'docs/copied_asks.go',D+'asks/stored.go'
ISS="ofItsOwner = ` and a.issue_key = $3`"; PRO="ofItsOwner = ` and a.artifact_id = any(array(select d.id from artifacts d where ` + documents + `))`"
B={
 'the-documents-own-asks-alone':[(C,ISS,"ofItsOwner = ` and a.block_artifact_id = $2 and $3::text is not null`"),(C,PRO,"ofItsOwner = ` and a.block_artifact_id = $2 and $3::text is not null`")],
 'the-issues-asks-alone':[(C,PRO,"ofItsOwner = ` and a.issue_key = $3`")],
 'no-ask-of-a-document-of-no-issue':[(S," or a.artifact_id = $1)",")")],
 'the-asks-of-today':[(S,"from asks a\n","from public.asks a\n")],
}
if sys.argv[1]=='list': print(*B); sys.exit()
for f,a,b in B[sys.argv[1]]:
    s=open(f).read(); n=s.count(a)
    if n!=1: print('PROVES NOTHING: the break',sys.argv[1],'fits',n,'times in',f); sys.exit(1)
    open(f,'w').write(s.replace(a,b))
print('BROKEN',sys.argv[1])
