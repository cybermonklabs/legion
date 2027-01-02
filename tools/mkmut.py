import difflib,sys
R='/legion/scratch/tmp/i7055/tele/'
def mut(folder,name,why,pkg,test,f,a,b):
    s=open(R+f).read(); assert s.count(a)==1,(name,s.count(a))
    d=''.join(difflib.unified_diff(s.splitlines(1),s.replace(a,b).splitlines(1),'a/'+f,'b/'+f,n=3))
    open(R+f'packages/envoy/{folder}/testdata/mutants/{name}.patch','w').write(f'# {name}: {why}\n# package: {pkg}\n# must fail: {test}\n'+d)
L='packages/envoy/natslayout/'
live='TestTheBrokersGitHubReadingsAreNobodyElsesAtNative'
mut('infra/core','nats-native-github-readings-cross-at-any-length','the way from the clients to the log takes a GitHub reading of any length, the broker\'s own among them.','./infra/core/',live,L+'native.go','		if family == githubReadings {\n','		if family == "" {\n')
mut('infra/core','nats-native-daemon-reports-readings-of-any-length','a daemon keeps its right to report a GitHub reading of any length.','./infra/core/',live,L+'native_rights.go','	if kind == natsgrant.KindDaemon {\n','	if kind == "" {\n')
mut('infra/core','nats-native-dispatch-reports-readings-of-any-length','Dispatch may report a GitHub reading of more than two parts.','./infra/core/',live,L+'native_rights.go','contracts.GithubRateTopicPrefix + "*", githubReadingsOfTwoParts + ".>",','contracts.GithubRateTopicPrefix + "*",')
mut('natslayout','nats-native-verifier-skips-the-longest-lanes','the verifier judges a lane by each length but the last, which is every longer one.','./natslayout/verify/','TestTheVerifierRefusesEachHoleAtNative',L+'verify/native_rules.go','	return append(parts, prefix+".>")\n','	return parts\n')
