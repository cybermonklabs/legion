import json, collections, re, sys
modes=('after-other','warm','cold','once')
def parse(n):
    p=n.split('/')
    row,phase=p[0],p[1]
    i=2
    cold = p[i]=='cold-reads'
    if cold: i+=1
    route=p[i]; inp=p[i+1]; rest=p[i+2:]
    if not rest: return None
    leaf=rest[-1]; mid=rest[:-1]
    group = mid[0] if len(mid)==2 else ''
    copy = mid[-1] if mid else ''
    m=re.match(r'(after-other|warm|cold|once)-(current|earlier)-(.+)$', leaf)
    if not m: return None
    return dict(row=row,phase=phase,route=route,input=inp,group=group,copy=copy,mode=m[1],build=m[2],read=m[3])
def earlier_text(c):
    names=re.sub(r'-to-(current|earlier)(-by-(current|earlier)-cli)?$','',c['copy']).split('+')
    return c['group']=='previous-writings' or any(('earlier' in x or 'previous' in x) for x in names)
def current_only(c):
    cp=c['copy']
    if c['build']!='current' or c['mode']=='after-other': return False
    if cp.startswith('through-'):
        return cp=='through-current'
    if not re.search(r'-to-current(-by-current-cli)?$', cp): return False
    return not earlier_text(c)
