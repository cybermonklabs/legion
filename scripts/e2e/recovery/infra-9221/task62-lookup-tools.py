tree={l.split('\t',1)[1]:l.split()[2] for l in git('ls-tree','-r',main,'packages/daemon','packages/envoy').splitlines() if l.endswith('.go')}
previous_base=base
@functools.cache
def base(k):
 if k in tree and (P/k).is_file():
  data=(P/k).read_bytes()
  if hashlib.sha1(b'blob '+str(len(data)).encode()+b'\x00'+data).hexdigest()==tree[k]:return data.decode()
 return previous_base(k)
def scan(reg,*paths,n=15,tests=False):
 items=[]
 for k in sorted(set(tree)|set(proj)|set(hashes)):
  if not k.endswith('.go') or not k.startswith(paths) or ('_test.go' in k and not tests):continue
  if k in proj or k in hashes:text=src(k)
  elif (P/k).is_file():text=(P/k).read_text()
  else:continue
  for j,line in enumerate(text.splitlines(),1):
   if re.search(reg,line):items.append((k,j,line))
 print(len(items));print('\n'.join(x.replace(I,'').replace(e,'')+':'+str(j)+' '+line[:139] for x,j,line in items[:n]))
