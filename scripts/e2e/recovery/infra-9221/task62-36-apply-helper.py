def prepOld(source):
 before={k:(P/k).read_text() for k in source};after={}
 for k,text in source.items():
  if before[k]==original(k):after[k]=text;continue
  if k==am:after[k]=sub(before[k],finishBefore,finishAfter);continue
  if k==pht:
   part='func TestUnstoredWakeAfterLostResponse';lim='// The answer callback supplies';a=before[k];old=original(k);b=source[k];adapt=lambda s:sub(s[s.index(part):s.index(lim)],'if _, err := r.st.PutClaim(r.ctx, worker);','if err := r.st.PutClaim(r.ctx, worker);');after[k]=sub(a,adapt(old),adapt(b))+b[len(old)+len(b[b.index(part):b.index(lim)])-len(old[old.index(part):old.index(lim)]):];assert after[k].endswith(marker32) and after[k].count('func TestSessionWakeRecordsItsOwedNoticeBeforeDeletion')==1;continue
  if k==parts:
   a='    for name, test in ANSWER_PROOF.items():';b='    go_test_part(\n        name = "daemon_kept_property_test"';cut=lambda s:s[s.index(a):s.index(b)]
   after[k]=sub(before[k],cut(original(k)),cut(text));continue
  raise ValueError(k)
 patch=''.join(delta(k,before[k],after[k]) for k in sorted(source));assert all(applysrc(before[k],h)==after[k] for k,h in parseChunks(patch).items());return before,after,patch

def retainHistorical(n,candidate):
 before,after,patch=prepOld(candidate);assert len(before)==len(after)==len(parseChunks(patch))==8
 assert all((P/k).read_text()==v for k,v in before.items());assert not any('<<<<<<< ' in v or '>>>>>>> ' in v for v in after.values())
 for k in after:
  assert digest(candidate[k])=={l[66:]:l[:64] for l in readr(f'task62-main-{n}.sha256').splitlines()}[k]
 def manifest(entries):return ''.join(digest(v)+'  '+k+'\n' for k,v in sorted(entries.items()))
 old=pres(31);assert set(after)<=set(old)
 save(f'task62-inherited-31-to-{n}.patch',patch);save(f'task62-inherited-before-{n}.sha256',manifest(before));save(f'task62-inherited-{n}.sha256',manifest(after));save(f'task62-status-before-{n}.txt',readr('task62-status-after-31.txt'));save(f'task62-dirty-before-{n}.sha256',readr('task62-dirty-after-31.sha256'))
 assert pres(31)==old
 print('patch response',repr(git('apply','--whitespace=error',str(R/f'task62-inherited-31-to-{n}.patch'))))
 expected=old|{k:digest(v) for k,v in after.items()};assert all(digest((P/k).read_text())==v for k,v in expected.items())
 save(f'task62-status-after-{n}.txt',git('status','--porcelain','--untracked-files=all'));save(f'task62-dirty-after-{n}.sha256',''.join(v+'  '+k+'\n' for k,v in sorted(expected.items())))
 assert pres(n)==expected and readr(f'task62-status-after-{n}.txt')==readr('task62-status-after-31.txt')
 print('unchanged paths',len(old),'modified',sum(1 for k in old if expected[k]!=old[k]),'remaining identical',sum(1 for k in old if expected[k]==old[k]))

