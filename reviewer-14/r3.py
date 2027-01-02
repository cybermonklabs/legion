import subprocess, re
S='internal/dispatch/github/snippets.go'; R='internal/dispatch/api/github/github_snippet.go'; F='internal/dispatch/githubapp/file_at.go'; A='internal/dispatch/githubapp/repository_authority.go'
G='./internal/dispatch/github'; T='./internal/dispatch/api/tests/github'; P='./internal/dispatch/githubapp'
def run(name, pkgs, extra, show=False):
    for p in pkgs:
        r=subprocess.run(['go','test','-tags','testhooks','-count=1','-timeout','25m','-v',*extra,p],capture_output=True,text=True); o=r.stdout+r.stderr
        c=lambda w: len(re.findall(r'^ *--- '+w,o,re.M))
        print(f'RT {name} | {p} | exit={r.returncode} pass={c("PASS")} fail={c("FAIL")} skip={c("SKIP")}',flush=True)
        for l in sorted(set(re.findall(r'^ *--- (?:FAIL|SKIP): (\S+)',o,re.M)))[:14]: print('RT    ',l,flush=True)
        for l in re.findall(r'^.*(?:build failed|undefined:|declared and not used|imported and not used|^panic).*$',o,re.M)[:4]: print('RT    !',l[:200],flush=True)
        if show:
            for l in [x for x in re.findall(r'^.*_probe_test.go.*$',o,re.M) if 'storetest:' not in x][:14]: print('RT     ',l.strip()[:260],flush=True)
sh=lambda c: subprocess.run(c,shell=True,check=True)
run('head',[G,T,P,'./internal/dispatch/duty'],[])
sh('cp /tmp/stress_probe_test.go /tmp/replaced_probe_test.go internal/dispatch/github/')
run('head, replaced repository',[G],['-run','^TestZReplaced$'],True)
run('head, stress',[G],['-run','^TestZStress$'],True)
lockchk='''		lost := c.held.Check(ctx, tx)
		if lost != nil && !errors.Is(lost, duty.ErrHoldLost) {
			return lost
		}
'''
s0=open(S).read(); i=s0.index(lockchk); gi=s0.rindex('		var generation int64\n',0,i); gen=s0[gi:i]
ins="	_, err = tx.Exec(ctx, `insert into github_repository_visibility as v"
st='		stands := generation == result.Generation\n'
M=[('old lock order',S,gen+lockchk,lockchk+gen,[G],1),
 ('no cache lock before the deletion',S,'	if passed {\n		if err := lockSnippetCachePublication(ctx, tx); err != nil {\n			return false, err\n		}\n','	if passed {\n',[G],1),
 ('the files survive a change of the id',S,'	if passed {\n		if err := lock','	if passed && ctx == nil {\n		if err := lock',[G,T],1),
 ('a change of the id ends no evidence',S,'	if passed || contradicted {','	if contradicted {',[G],0),
 ('a contradiction ends no evidence',S,'	if passed || contradicted {','	if passed {',[G,T],0),
 ('an answer without an id takes the known id away',S,'coalesce(nullif(excluded.repository_id, 0), v.repository_id)','excluded.repository_id',[G],0),
 ('the generation row keeps the old id',S,'case when $3 or repository_id = $2 then nullif($2::bigint, 0) end','case when $3 then nullif($2::bigint, 0) else repository_id end',[G],0),
 ('the last check ignores the id',R,'file.RepositoryID == authority.RepositoryID','file.RepositoryID >= 0',[T],0),
 ('stored time stands still',S,"v.validated_at + interval '1 microsecond'",'v.validated_at',[G],0),
 ('an overtaken public answer leaves no trace',S,ins,'	if learned.Visibility == Public && (!current || passed || contradicted) {\n		return false, nil\n	}\n'+ins,[G],0),
 ('a lost claim drops its answer',S,st,'		if lost != nil {\n			return nil\n		}\n'+st,[G],0),
 ('the count of rechecks never restarts',R,'generation, checks = authority.Generation, 0','generation = authority.Generation',[T],0),
 ('FileAtRefs takes an answer without an id',F,'repository.ID <= 0','repository.ID < 0',[P,T],0),
 ('RepositoryAuthority takes an answer without an id',A,'answer.Data.Repository.ID <= 0','answer.Data.Repository.ID < 0',[P,T],0),
 ('RepositoryAuthorityREST takes an answer without an id',A,'answer.ID <= 0','answer.ID < 0',[P],0)]
only='Private|Overlapping|PublicAnswer|Reopened|PublicSends|EvidenceEnds|StaleWriters|BothFind|PassesTo|ALostRead|HadTheName|WithoutTheRepositorysID'
for name,f,a,b,pkgs,stress in M:
    s=open(f).read()
    if s.count(a)!=1: print('RT    ! cannot apply',name,s.count(a),flush=True); continue
    open(f,'w').write(s.replace(a,b)); run('without: '+name,pkgs,['-run',only])
    if stress: run('without: '+name+', stress',[G],['-run','^TestZStress$'],True)
    open(f,'w').write(s)
sh('rm internal/dispatch/github/stress_probe_test.go internal/dispatch/github/replaced_probe_test.go')
run('head, other tests that seed snippet files',['./internal/dispatch/api/tests/sight'],[])
print('RT DONE',flush=True)
