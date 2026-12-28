def previous(k):return orig17[k] if k in orig17 else original(k)
def mhash(files):return ''.join(digest(v)+'  '+k+'\n' for k,v in sorted(files.items()))
def sealnext(n):
 p,d,h=seal(n);d17=''.join(delta(k,previous(k),src(k)) for k in sorted(proj));save(f'task62-17-to-{n}.patch',d17);return p,d17,h
def script17(name,m):return sub(readr(name+'.sh'),digest(h17),digest(m))
def bounded(cmd):return cmd.replace('cat "$report/positive.log"',r'''grep -E '^(--- (PASS|FAIL|SKIP): |ok[[:space:]]|FAIL|PASS)|legacy stop|pause cause|^# github|^internal/' "$report/positive.log" || status=1''')
