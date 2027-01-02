import sys
part=sys.argv[1]; D='cmd/listener/'
def sub(f,pairs):
    s=open(D+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a[:70],s.count(a)); s=s.replace(a,b)
    open(D+f,'w').write(s)
U,W='role_keep_unread.go','role_keep_walks.go'
TAKE='\tif w.reopened {\n\t\tsweep.reset()\n\t\tw.reopened = false\n\t}\n'
if part=='1': sub(U,[('\tw.reopened = w.reopened || w.led.leader.Name != ""\n',''),('\tw.beginLocked(leader)\n\tw.tellLocked()\n','\tw.beginLocked(leader)\n\tw.reopened = true\n\tw.tellLocked()\n')])
if part=='2': sub(W,[(TAKE,''),('\tw.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.leader.Is(leader) })\n\tw.leadLocked(leader)\n\tif w.led.closed',TAKE+'\tw.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.leader.Is(leader) })\n\tw.leadLocked(leader)\n\tif w.led.closed')])
if part=='3': sub(W,[('\t\tif sweep.from == 0 {\n\t\t\twalks.keepReopened()\n\t\t}\n','')])
if part=='5': sub(W,[(TAKE,'')]); sub(U,[('\treturn w.reopened\n','\treopened := w.reopened\n\tw.reopened = false\n\treturn reopened\n')])
if part=='6': sub(W,[('\t\tsweep.reset()\n\t\tw.reopened = false\n','\t\tw.reopened = false\n')])
