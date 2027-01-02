#!/bin/bash
# usage: treecommit.sh <tree> <parent> <msg file> <branch> <head file>: commits each file of the tree that differs from the parent
set -euo pipefail
python3 - "$1" "$2" "$1.changed" <<'E'
import os,subprocess,sys
R=sys.argv[1].rstrip('/')+'/'; G='/legion/repos/github.com/cybermonklabs/legion'
names=sorted(os.path.relpath(os.path.join(root,f),R) for root,_,fs in os.walk(R) for f in fs)
h=subprocess.run(['git','-C',G,'hash-object','--stdin-paths'],input='\n'.join(R+n for n in names),capture_output=True,text=True,check=True).stdout.split()
t=subprocess.run(['git','-C',G,'ls-tree','-r','-z',sys.argv[2]],capture_output=True,text=True,check=True).stdout.split('\0')
base={l.split('\t',1)[1]:l.split()[2] for l in t if l}
ch=[n for n,x in zip(names,h) if base.get(n)!=x]
open(sys.argv[3],'w').write('\n'.join(ch)+'\n'); print(len(names),len(ch))
for n in ch: print(('NEW ' if n not in base else '')+n.replace('packages/envoy/internal/dispatch/','D/'))
E
mapfile -t F < "$1.changed"
bash $TMPDIR/st/commit.sh "$1" "$2" "$3" "$4" "${F[@]}" 2>/dev/null | tail -1 | tee "$5"
