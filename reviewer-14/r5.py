import subprocess, re
D='internal/dispatch/'; S=D+'github/snippets.go'; C=D+'api/core/github_snippet_authority.go'; Q=D+'api/tests/sight/sight_seeds_test.go'
G='./internal/dispatch/github'; T='./internal/dispatch/api/tests/github'; P='./internal/dispatch/githubapp'; I='./internal/dispatch/api/tests/sight'
def run(name, pkgs, extra, show=False):
    for p in pkgs:
        r=subprocess.run(['go','test','-tags','testhooks','-count=1','-timeout','25m','-v',*extra,p],capture_output=True,text=True); o=r.stdout+r.stderr
        c=lambda w: len(re.findall(r'^ *--- '+w,o,re.M))
        print(f'RT {name} | {p} | exit={r.returncode} pass={c("PASS")} fail={c("FAIL")} skip={c("SKIP")}',flush=True)
        for l in sorted(set(re.findall(r'^ *--- (?:FAIL|SKIP): (\S+)',o,re.M)))[:16]: print('RT    ',l,flush=True)
        for l in re.findall(r'^.*(?:build failed|undefined:|declared and not used|imported and not used|^panic).*$',o,re.M)[:4]: print('RT    !',l[:200],flush=True)
        if show:
            for l in [x for x in re.findall(r'^.*_probe_test.go.*$',o,re.M) if 'storetest:' not in x][:16]: print('RT     ',l.strip()[:300],flush=True)
def sub(f,a,b,n=1):
    s=open(f).read()
    if s.count(a)!=n: print('RT    ! cannot apply',f,s.count(a),a[:50],flush=True); raise SystemExit(1)
    open(f,'w').write(s.replace(a,b)); return s
sh=lambda c: subprocess.run(c,shell=True,check=True)
run('head, whole',[G,T,P],[])
sh('cp /tmp/mixed_probe_test.go /tmp/stress_probe_test.go /tmp/replaced_probe_test.go '+D+'github/; cp /tmp/later_probe_test.go '+D+'api/tests/github/')
run('head, older release',[G],['-run','^TestZAfterTheOlderRelease$'],True)
run('head, my two earlier points',[T],['-run','^TestZ'],True)
run('head, stress and replaced',[G],['-run','^TestZ(Stress|Replaced)$'],True)
only=['-run','Private|Overlapping|PassesTo|HadTheName|WithoutTheRepositorysID|TestZFile|TestZLinked']
s=sub(S,'exists (select from github_snippet_files where repository = $1)','false'); run('without: the first id counts as another one',[G,T],only); open(S,'w').write(s)
s=sub(C,'errors.Is(err, githubapp.ErrNoRepositoryID)','false'); run('without: an answer without an id is stored',[T],only); open(C,'w').write(s)
sub(S,'func CacheKey(parts ...string) string {','func FileKey(repository, commit, path string) string {\n\treturn CacheKey("files of one repository id", repository, commit, path)\n}\n\nfunc CacheKey(parts ...string) string {')
sub(S,'CacheKey(repository, commit, path), repository','FileKey(repository, commit, path), repository'); sub(S,'CacheKey(c.Repository, f.Commit, f.Path)','FileKey(c.Repository, f.Commit, f.Path)')
sub(Q,'github.CacheKey(sightSnippetRepository, apitest','github.FileKey(sightSnippetRepository, apitest')
run('candidate, older release',[G],['-run','^TestZAfterTheOlderRelease$'],True)
run('candidate, whole',[G,T,I],['-skip','^TestZ'])
print('RT DONE',flush=True)
