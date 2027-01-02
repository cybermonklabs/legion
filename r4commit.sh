#!/bin/bash
# usage: r4commit.sh <parent> <msg file>
set -euo pipefail
python3 - "$1" <<'E'
import os,subprocess,sys
R=os.environ['TMPDIR']+'/r4/'; G='/legion/repos/github.com/cybermonklabs/legion'
names=[]
for root,_,fs in os.walk(R):
    for f in fs: names.append(os.path.relpath(os.path.join(root,f),R))
names.sort()
h=subprocess.run(['git','-C',G,'hash-object','--stdin-paths'],input='\n'.join(R+n for n in names),capture_output=True,text=True,check=True).stdout.split()
t=subprocess.run(['git','-C',G,'ls-tree','-r','-z',sys.argv[1],'packages/envoy','.dispatch/architecture'],capture_output=True,text=True,check=True).stdout.split('\0')
base={l.split('\t',1)[1]:l.split()[2] for l in t if l}
ch=[n for n,x in zip(names,h) if base.get(n)!=x]
open(os.environ['TMPDIR']+'/st/r4.changed','w').write('\n'.join(ch)+'\n'); print(len(names),len(ch))
for n in ch: print(('NEW ' if n not in base else '')+n.replace('packages/envoy/internal/dispatch/','D/'))
E
mapfile -t F < $TMPDIR/st/r4.changed
bash $TMPDIR/st/commit.sh $TMPDIR/r4 "$1" "$2" legion/INFRA-8402.small-texts-references "${F[@]}" | tail -1 | tee $TMPDIR/st/refs.head
