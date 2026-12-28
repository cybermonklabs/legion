import os,re,shutil,subprocess,sys
D=os.path.dirname(os.path.abspath(__file__))
R=os.environ['REPO']+'/packages/'
C='cipher-client/src/token-client.ts'; N='envoy-client/src/nats-credential.ts'; K='envoy-client/src/nats-connection.ts'; F='cipher-client/src/token-file.ts'
MP=('cipher-client','src/__tests__/mail-path.test.ts'); KP=('envoy-client','src/__tests__/nats-credential-keeper.test.ts'); DR=('envoy-client','src/__tests__/nats-dial-retry.test.ts')
M=[
('try-again-at-half-life',C,'token.pathProblem === PATH_TRY_AGAIN ? Math.min(half, landed + PATH_ASK_EVERY_MS) : half','half',MP),
('failed-trade-on-the-usual-backoff',C,'held.token.pathProblem === PATH_TRY_AGAIN\n','false\n',MP),
('replaces-after-admission',C,'  admitted(): void {\n    this.#replaces = "";','  admitted(): void {',MP),
('paths-always-sent',C,'(options.paths ?? [])','(options.paths ?? ["legacy"])',MP),
('file-drops-problem',F,'      path,\n      pathProblem,\n','      path,\n      pathProblem: "",\n',MP),
('refusals-drop-try-again',N,'if (token.asksAgain?.() === true) {','if (false) {',KP),
('try-again-cuts-connection',N,'credential.needsReconnect() && credential.asksAgain?.() !== true','credential.needsReconnect()',KP),
('ready-keeps-try-again',N,'if (live() && !asksAgain()) return;','if (live()) return;',KP),
('dial-keeps-try-again',K,'if (refusal?.asksAgain === true) {','if (false) {',DR),
]
for name,f,a,b,(pkg,test) in M:
    s=open(R+f).read()
    assert s.count(a)==1,(name,s.count(a))
    try:
        open(R+f,'w').write(s.replace(a,b))
        r=subprocess.run(['bun','test','--timeout','20000',test],cwd=R+pkg,capture_output=True,text=True)
    finally:
        open(R+f,'w').write(s)
    out=r.stdout+r.stderr
    open(f'{D}/mutants/ts-{name}.txt','w').write(out)
    print('==',name,'rc',r.returncode); print('\n'.join(l for l in out.splitlines() if l.startswith('(fail)'))[:900],flush=True)
