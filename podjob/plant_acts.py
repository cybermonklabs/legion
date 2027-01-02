import subprocess,sys
R='internal/roleservice/'
P=[('hardclaim',R+'claim.go',"landed, err := e.writeLease(ctx, *next, revision)\n\t\t\tif err != nil {\n\t\t\t\treturn native.RoleClaimAnswer{}, err","landed, err := e.writeLease(ctx, *next, revision)\n\t\t\tif err != nil {\n\t\t\t\treturn decision.Answer, nil",'a_hard_claim'),
('holders',R+'holders.go',"\tif err != nil {\n\t\treturn native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable,","\tif err != nil {\n\t\treturn native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage}\n\t}\n\tif err != nil {\n\t\treturn native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable,",'the_holders'),
('successors',R+'links.go',"\tif err != nil {\n\t\treturn native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable,","\tif err != nil {\n\t\treturn native.RoleChainAnswer{Outcome: native.RoleChainOutcomePage}\n\t}\n\tif err != nil {\n\t\treturn native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable,",'the_successors')]
for name,f,a,b,part in P:
    was=open(f).read(); assert was.count(a)==1,(name,was.count(a))
    try:
        open(f,'w').write(was.replace(a,b))
        r=subprocess.run(['go','test','-vet=off','-count=1','-p','1','-run','^TestZZAFaultAtEachCallOfTheOtherActs$','-v','./internal/roleservice'],capture_output=True,text=True)
    finally: open(f,'w').write(was)
    print(f'PLANT {name} exit {r.returncode}, wants {part} red'); print(r.stdout+r.stderr)
