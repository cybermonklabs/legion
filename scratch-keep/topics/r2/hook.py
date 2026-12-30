import sys
for p in sys.argv[1:]:
    s=open(p).read()
    a='func (w *followWorld) happens(event string) (happened bool) {\n'; assert s.count(a)==1,p
    s=s.replace(a,a+'\tdefer func() {\n\t\tif happened && showStep != nil {\n\t\t\tshowStep(w, event)\n\t\t}\n\t}()\n')
    a='\t\tcase a.ends:\n\t\t\tw.heard'; assert s.count(a)==1,p
    s=s.replace(a,'\t\tcase a.isRemoved:\n\t\t\tw.heard = append(w.heard, "removed "+short(a.topic))\n'+a); open(p,'w').write(s)
