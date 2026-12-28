def parseChunks(p):return {f.split()[0][2:]:f for f in p.split('diff --git ')[1:]}
def verifiedSource(n):
 full=parseChunks(readr(f'task62-main-{n}.patch'));new=parseChunks(readr(f'task62-31-to-{n}.patch'));targets={l[66:]:l[:64] for l in readr(f'task62-main-{n}.sha256').splitlines()};assert set(targets)==set(full)==set(chunks);assert len(new)>0
 basefiles=[k for k in targets if '--- /dev/null\n' not in full[k]]
 proc=subprocess.run(['git','--no-optional-locks','-C',str(P),'cat-file','--batch'],input=''.join(main+':'+k+'\n' for k in basefiles).encode(),capture_output=True,check=True);data=io.BytesIO(proc.stdout);raw={}
 for k in basefiles:
  header=data.readline().decode().split();assert header[1]=='blob',header;raw[k]=data.read(int(header[2])).decode();assert data.read(1)==b'\n'
 assert not data.read();mismatches=[]
 for k,sha in targets.items():
  prior=applysrc(raw.get(k,''),chunks[k]);assert digest(prior)==hashes[k]
  if digest(prior)!=sha:mismatches.append(k)
  assert digest(applysrc(prior,new.get(k,'')))==sha and digest(applysrc(raw.get(k,''),full[k]))==sha,k
 assert set(mismatches)==set(new);print('prior mismatch',len(mismatches),'manifest matches',len(targets),'both routes');return mismatches

def pres(n):
 assert git('branch','--show-current').strip()=='recovery/infra-7150-ghtool-host-wip' and git('rev-parse','HEAD').strip()=='3dc2d4ebdcefd20fb9e2bff9707381ca0f8d3d8f'
 assert not git('diff','--cached','--name-status') and git('status','--porcelain','--untracked-files=all')==readr(f'task62-status-after-{n}.txt')
 manifest={l[66:]:l[:64] for l in readr(f'task62-dirty-after-{n}.sha256').splitlines()};assert len(manifest)==62 and all((P/k).resolve()==P/k and digest((P/k).read_text())==sha for k,sha in manifest.items());return manifest

def prepOld(source):
 before={k:(P/k).read_text() for k in source};after={}
 for k,text in source.items():
  if before[k]==original(k):after[k]=text;continue
  if k==am:after[k]=sub(before[k],finishBefore,finishAfter);continue
  if k==pht:
   part='func TestUnstoredWakeAfterLostResponse';lim='// The answer callback supplies';a=before[k];old=original(k);b=source[k];adapt=lambda s:sub(s[s.index(part):s.index(lim)],'if _, err := r.st.PutClaim(r.ctx, worker);','if err := r.st.PutClaim(r.ctx, worker);');after[k]=sub(a,adapt(old),adapt(b))+b[len(old)+len(b[b.index(part):b.index(lim)])-len(old[old.index(part):old.index(lim)]):];assert after[k].endswith(marker32) and after[k].count('func TestSessionWakeRecordsItsOwedNoticeBeforeDeletion')==1;continue
  raise ValueError(k)
 patch=''.join(delta(k,before[k],after[k]) for k in sorted(source));assert all(applysrc(before[k],h)==after[k] for k,h in parseChunks(patch).items());return before,after,patch
