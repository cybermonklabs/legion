"""dense.py: items that hold a footnote or a panel, or two blocks, in each container, as a JSON list of texts"""
import json,itertools,sys
ind=lambda s,f,r: '\n'.join((f if i==0 else r if l else r.rstrip())+l for i,l in enumerate(s.split('\n')))
q=lambda s: ind(s,'> ','> '); item=lambda s: ind(s,'- ','  ')
def note(s,n='n'): return ind(s,f'[^{n}]: ','    ')
def panel(s,c=3): return ':'*c+'callout{}\n'+s+'\n'+':'*c
two=[lambda a,b,k: a+'\n'*(k+1)+b]
pairs=[('- a','> q'),('- a\n\n- b','> q'),('- a','# h'),('p','q'),('# h','p'),('- > a','> q'),('- a\n  - b','> q'),('> a','- b'),('- a','+ b'),('> a','# h')]
def bodies():
    for b in ('p','','# h','- a','> a'): yield b
    for a,b in pairs:
        for k in (0,1,2):
            if a=='p' and k==0: continue
            yield a+'\n'*(k+1)+b
I=set()
for b in bodies():
    I.add(b); I.add(note(b)); I.add(panel(b) if b else panel(''))
    I.add(note(panel(b))); I.add(note(note(b,'k'))); I.add(panel(panel(b),5)); I.add(note(item(b)))
ctx={'q':q,'f':lambda s:note(s,'o'),'qf':lambda s:q(note(s,'o')),'fq':lambda s:note(q(s),'o'),'qp':lambda s:q(panel(s,7)),'pq':lambda s:panel(q(s),7),'fp':lambda s:note(panel(s,7),'o'),'qq':lambda s:q(q(s)),'iq':lambda s:item(q(s)),'qi':lambda s:q('- w\n'+ind(s,'  ','  ')),'qs':lambda s:q('- w\n\n'+ind(s,'  ','  ')),'fi':lambda s:note('- w\n'+ind(s,'  ','  '),'o'),'qfi':lambda s:q(note('- w\n'+ind(s,'  ','  '),'o')),'fqi':lambda s:note(q('- w\n'+ind(s,'  ','  ')),'o'),'qpi':lambda s:q(panel('- w\n'+ind(s,'  ','  '),7)),'i':lambda s:s}
after=['- z','p','> q','# h','+ c','[^m]: k',None]
T=[]
for name,c in ctx.items():
    for i in sorted(I):
        for k in range(4):
            for a in after:
                for first in (False,True):
                    L=('- y\n\n' if first else '')+item(i)
                    T.append(c(L+'\n'*k if a is None else L+'\n'*(k+1)+a))
T=sorted(set(T),key=lambda t:(len(t),t)); part,of=int(sys.argv[1]),int(sys.argv[2])
json.dump(T[part::of],open(sys.argv[3],'w')); print(len(T),file=sys.stderr)
