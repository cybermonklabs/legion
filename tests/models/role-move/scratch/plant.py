# plant.py: one overlay for each rule that the replay covers
import json
import sys
R=sys.argv[1]+'/packages/envoy/rolelease/'; O=sys.argv[2]+'/'
F={
 'maygoon':('move.go','s.Cutoff.Number > s.Note.Number || ',''),
 'maygoon-stop':('move.go','		return GoOnWait\n','		return GoOnElsewhere\n'),
 'look-cutoff':('move.go','	case before.Cutoff != after.Cutoff:\n		return LookedAgain\n',''),
 'look-note':('move.go','asksNote && !before.Note.servedAs(after.Note), ',''),
 'done-void':('group.go','return carried || slices.Contains(p.Void, id)','return carried'),
 'done-place':('group.go','number <= p.Number && ',''),
 'end':('move.go','note.Unfinished || ',''),
 'giveup':('move.go','Number: note.Number + 1, Place','Number: note.Number + 2, Place'),
 'route':('move.go','	case GoOnWait:\n		return RouteKeep\n','	case GoOnWait:\n		return RouteTryAgain\n'),
}
for n,(f,a,b) in F.items():
    s=open(R+f).read(); assert s.count(a)==1,(n,s.count(a))
    s=s.replace(a,b)
    if n=='done-void': s=s.replace('carried := number','_ = id\n	carried := number') 
    open(O+n+'.go','w').write(s); json.dump({'Replace':{R+f:O+n+'.go'}},open(O+n+'.json','w'))
print(' '.join(F))
