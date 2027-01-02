"""diff.py <packed> <head> [path regex] [context]: the edit as a diff."""
import json,sys,re,difflib
a=json.load(open(sys.argv[1])); b=json.load(open(f'/tmp/srv-10462/edit.{sys.argv[2]}.json')); rx=sys.argv[3] if len(sys.argv)>3 else '.'; c=int(sys.argv[4]) if len(sys.argv)>4 else 0
for p in sorted(b):
    if re.search(rx,p):
        for l in difflib.unified_diff(a.get(p,'').split('\n'),b[p].split('\n'),p.replace('packages/envoy/internal/dispatch/',''),'',n=c,lineterm=''):
            if not l.startswith(('+++','@@')): print(l[:230])
