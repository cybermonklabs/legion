def changesfor(k):return delta(k,previous(k),src(k))
def portcontexts(s,hunk):
 for h in re.split('(?m)^@@ -',hunk)[1:]:
  u=''.join(x[1:] for x in h.splitlines(True)[1:] if x[0] in ' -');v=''.join(x[1:] for x in h.splitlines(True)[1:] if x[0] in ' +');s=sub(s,u,v)
 return s
def oldread(k):return (P/k).read_text() if (P/k).is_file() else ''
def adapted(k):
 before=oldread(k);current=src(k)
 if k in [sp,ep,su+'sessionrun.go',pr]:return before
 if k==pht:
  addition=current[current.index('func TestAnEarlierAbandonmentSurvivesTwoReplacements'):].replace('worker := r.stopped(issue, claim.RoleArchitect)','worker := r.released(issue, claim.RoleArchitect)')
  addition=sub(addition,'if _, err := r.st.PutClaim(r.ctx, worker);','if err := r.st.PutClaim(r.ctx, worker);')
  s=before
  for word,anchor in [('errors','encoding/json'),('os','net/http/httptest')]:
   if '\t"'+word+'"' not in s:s=sub(s,'\t"'+anchor+'"','\t"'+anchor+'"\n\t"'+word+'"')
  s=sub(s,'\t"github.com/sjawhar/legion/daemon/internal/intake"','\t"github.com/sjawhar/legion/daemon/internal/ghrepo"\n\t"github.com/sjawhar/legion/daemon/internal/ghtool"\n\t"github.com/sjawhar/legion/daemon/internal/intake"')
  return s+'\n'+addition
 if k==am:
  x=before[before.index('\tfinishedUndelivered :='):before.index('\treturn r.deliverHeld')];s=current.replace('\t"github.com/sjawhar/legion/daemon/internal/intake"\n','');s=s[:s.index('// Phase owners start')]+s[s.index('// Checking the role holder'):];s=sub(s,'\treturn r.deliverHeld(ctx, row, heldMessage{token: token,',x+'\treturn r.deliverHeld(ctx, row, heldMessage{issue: issue, token: token,');return s
 if k==sq:
  add=current[current.index('\t// The claim remembers only'):current.index('\treturn over, nil\n}\n\nfunc refusedRow')];add=add.replace('return false, fmt.Errorf','return fmt.Errorf');return sub(before,'\treturn nil\n}\n\nfunc refusedRow',add+'\treturn nil\n}\n\nfunc refusedRow')
 if k==arch:
  return before[:before.index('  A temporary loss of the holder')]+current[current.index('  A temporary loss of the holder'):current.index('  An unexpected active tool')]+before[before.index('  An unexpected active tool'):]
 if before==previous(k):return current
 return portcontexts(before,changesfor(k))
