import subprocess, re
S='internal/dispatch/github/snippets.go'; A='internal/dispatch/githubapp/repository_authority.go'; F='internal/dispatch/githubapp/file_at.go'; C='internal/dispatch/githubapp/client.go'; R='internal/dispatch/api/github/github_snippet_authority.go'
G='./internal/dispatch/github'; T='./internal/dispatch/api/tests/github'; P='./internal/dispatch/githubapp'
def run(name, pkgs, extra, show=False):
    for p in pkgs:
        r=subprocess.run(['go','test','-tags','testhooks','-count=1','-timeout','25m','-v',*extra,p],capture_output=True,text=True); o=r.stdout+r.stderr
        c=lambda w: len(re.findall(r'^ *--- '+w,o,re.M))
        print(f'RT {name} | {p} | exit={r.returncode} pass={c("PASS")} fail={c("FAIL")} skip={c("SKIP")}',flush=True)
        for l in sorted(set(re.findall(r'^ *--- (?:FAIL|SKIP): (\S+)',o,re.M)))[:14]: print('RT    ',l,flush=True)
        for l in re.findall(r'^.*(?:build failed|undefined:|declared and not used|imported and not used|^panic).*$',o,re.M)[:4]: print('RT    !',l[:200],flush=True)
        if show:
            for l in re.findall(r'^.*_probe_test.go.*$',o,re.M)[:14]: print('RT     ',l.strip()[:330],flush=True)
def sub(f,a,b,n=1):
    s=open(f).read()
    if s.count(a)!=n: print('RT    ! cannot apply',f,s.count(a),flush=True); raise SystemExit(1)
    open(f,'w').write(s.replace(a,b))
subprocess.run('cp /tmp/later_probe_test.go internal/dispatch/api/tests/github/',shell=True,check=True)
Z=['-run','^TestZ(FileWithoutAVisibilityRow|LinkedRecheck)$']
run('head, probes',[T],Z,True)
sub(S,'''	if passed {
		if err := lockSnippetCachePublication(ctx, tx); err != nil {
			return false, err
		}
''','''	if passed || errors.Is(err, pgx.ErrNoRows) {
		if err := lockSnippetCachePublication(ctx, tx); err != nil {
			return false, err
		}
''')
run('fix 1, probes',[T],Z,True)
sub(C,'	// ErrRepositoryUnreadable is GitHub\'s 403','	// ErrNoRepositoryID is an answer of GitHub that does not say which repository it is of.\n	ErrNoRepositoryID = errors.New("GitHub answered no id of the repository")\n	// ErrRepositoryUnreadable is GitHub\'s 403')
for f,n in ((A,2),(F,1)):
    sub(f,'fmt.Errorf("%w: GitHub answered no id of %s/%s", ErrRepositoryUnreadable, owner, repo)','fmt.Errorf("%w: %w: %s/%s", ErrRepositoryUnreadable, ErrNoRepositoryID, owner, repo)',n)
sub(R,'if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) {','if credential.GitHubUserID() == 0 && errors.Is(fetchErr, githubapp.ErrRepositoryUnreadable) || errors.Is(fetchErr, githubapp.ErrNoRepositoryID) {')
run('fixes 1 and 2, probes',[T],Z,True)
run('fixes 1 and 2, whole packages',[G,T,P],['-skip','^TestZ'])
print('RT DONE',flush=True)
