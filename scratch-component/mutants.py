import difflib
R='/legion/scratch/tmp/impl/component/tree/'; F='packages/envoy/infra/core/envoy_login.go'; M=R+'packages/envoy/infra/core/testdata/mutants/nats-login-component-'
s=open(R+F).read()
def gen(name,a,b):
    assert s.count(a)==1,(name,s.count(a))
    head=''.join(open(M+name+'.patch').readlines()[:3])
    d=''.join(difflib.unified_diff(s.splitlines(True),s.replace(a,b).splitlines(True),'a/'+F,'b/'+F))
    open(M+name+'.patch','w').write(head+d)
gen('migrates-beside-cipher','	if w.config.Cipher != nil {\n		return nil, nil\n	}\n','')
gen('names-the-login-user','"user=" + c.LoginUser.NKey','"user=" + c.LoginUser.Name')
gen('takes-any-setting','			return InputErrorf("settings", "settings.%s is no setting of %s", name, envoyLoginProgram)\n','')
