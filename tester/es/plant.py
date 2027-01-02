import sys,subprocess,re,os
P='/legion/scratch/tmp/t2/help23/packages/envoy-client/'; F=P+'src/dispatch-command.ts'; L=P+'src/dispatch-launcher-commands.ts'
src=open(F).read(); lsrc=open(L).read()
near='nearest: { name: "follow", why: "It follows one thread, and this one silences each thread." }'
def entry(s,help_): return '  { name: "hush", sentence: %s, %s, help: () => %s },\n'%(s,near,help_)
cases={
 'own':       ('"Silence every thread for an hour."','"dispatch hush\\n\\nSilence every thread for an hour.\\n"'),
 'empty':     ('""','"dispatch hush\\n\\nNo words.\\n"'),
 'space':     ('" "','"dispatch hush\\n\\n \\n"'),
 'stop':      ('"."','"dispatch hush\\n\\n.\\n"'),
}
for where in('list','launcher'):
  for n,(s,h) in cases.items():
    try:
        if where=='list':
            a='  ...ARCHITECT_COMMANDS,\n'; assert src.count(a)==1; open(F,'w').write(src.replace(a,a+entry(s,h)))
        else:
            a='export const LAUNCHER_COMMANDS = [\n'; assert lsrc.count(a)==1; open(L,'w').write(lsrc.replace(a,a+entry(s,h)))
        r=subprocess.run(['bun','test','--timeout','45000','src/__tests__/dispatch-command.test.ts'],cwd=P,capture_output=True,text=True,timeout=50)
        t=r.stdout+r.stderr; print('##',where,n,'exit',r.returncode); 
        for x in re.findall(r'(?m)^(?:\(fail\).*|[+-] +".*|error:.*| *\d+ (?:pass|fail))$',t): print('    ',x[:230])
    finally:
        open(F,'w').write(src); open(L,'w').write(lsrc)
