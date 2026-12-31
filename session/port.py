# port.py: my package as it stands in the tree, on the newer codecs of main, into treeM.
import glob,os,re
S='/legion/scratch/tmp/t9024/session/'; T=S+'tree/packages/envoy/internal/sessionmailruns/'; O=S+'treeM/packages/envoy/internal/sessionmailruns/'
src={os.path.basename(f):open(f).read() for f in glob.glob(T+'*.go')}
def r(f,a,b,n=1):
    assert src[f].count(a)==n,(f,src[f].count(a),a[:90]); src[f]=src[f].replace(a,b)
def every(f,a,b):
    assert a in src[f],(f,a); src[f]=src[f].replace(a,b)
r('host.go','	gaps      []native.SessionMailGap\n','	gaps      []native.SessionMailPageGap\n')
r('host.go','gapName(item.Gap.SessionMailGap)','gapName(item.Gap.GapID)')
i=src['host.go'].index('func gapName('); j=src['host.go'].index('\n}\n',i)+3
src['host.go']=src['host.go'][:i]+'func gapName(id string) string { return "gap " + id }\n'+src['host.go'][j:]
r('host.go','append(h.gaps, c.gap.SessionMailGap)','append(h.gaps, c.gap.SessionMailPageGap)')
every('judge_end.go','func(g native.SessionMailGap) bool','func(g native.SessionMailPageGap) bool')
r('judge_end.go','gapName(s.record.gaps[0].SessionMailGap)','gapName(s.record.gaps[0].GapID)')
every('judge_mail.go','&item.Gap.SessionMailGap','&item.Gap.SessionMailPageGap')
src['judge_mail.go']=re.sub(r'(gap +)\*native\.SessionMailGap\b',r'\1*native.SessionMailPageGap',src['judge_mail.go'])
every('judge_mail.go','gapName(g.SessionMailGap)','gapName(g.GapID)')
every('judge_mail.go','		gap := g.SessionMailGap\n','		gap := g\n')
every('judge_mail.go','gapName(g)','gapName(g.GapID)')
r('service.go','slices.Contains(r.Gaps, g.SessionMailGap)','slices.Contains(r.Gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})')
r('service.go','a.ListSeq, a.ListRead = &seq, s.fanOutList == seq','a.ListSeq, a.ListWrite, a.ListRead = &seq, s.list.Write, s.fanOutList == seq')
r('stores.go','		SessionMailGap: native.SessionMailGap{Kind: kind, Session: s.session, MailboxID: s.box.id, LastLost: lastLost, Since: ms},\n		OpenStart:      open,\n','		GapID: s.newHexID("gap"), Kind: kind, Session: s.session, MailboxID: s.box.id, LastLost: lastLost, Since: ms, OpenStart: open,\n')
r('stores.go','	l := &list{SessionListBase: native.SessionListBase{LogID: s.log.id, ListSeq: s.next()},','	l := &list{SessionListBase: native.SessionListBase{LogID: s.log.id, ListSeq: s.next(), Write: s.newHexID("write")},')
r('stores.go','			l.SessionListBase = native.SessionListBase{LogID: s.log.id, ListSeq: s.next()}\n','			l.LogID, l.ListSeq = s.log.id, s.next()\n',2)
r('stores.go','func (s *stores) next() uint64 {\n','// newHexID names a gap or a write as the service does, in 32 hexadecimal digits.\nfunc (s *stores) newHexID(kind string) string {\n	s.ids[kind]++\n	return fmt.Sprintf("%032x", s.ids[kind])\n}\n\nfunc (s *stores) next() uint64 {\n')
c='sample_client_test.go'
every(c,'map[native.SessionMailGap]','map[string]')
every(c,'.give.Gap.SessionMailGap','.give.Gap.GapID')
r(c,'namesAgain(g native.SessionMailGap,','namesAgain(g string,')
every(c,'g.SessionMailGap','g.GapID')
r(c,'func(g native.SessionMailGap) bool','func(g string) bool')
r(c,'	var gaps []native.SessionMailGap\n','	var gaps []native.SessionGapID\n')
r(c,'			gaps = append(gaps, gap)\n','			gaps = append(gaps, native.SessionGapID{Session: c.env.Session, GapID: gap})\n')
every(c,'for _, gap := range gaps {\n','for _, named := range gaps {\n			gap := named.GapID\n')
r(c,'func (c *sample) anyGap() (native.SessionMailGap, bool) {','func (c *sample) anyGap() (string, bool) {')
r(c,'	return native.SessionMailGap{}, false\n','	return "", false\n')
r('bends_test.go','native.SessionMailPageGap{SessionMailGap: native.SessionMailGap{Kind: native.SessionMailGapKindLost, Session: c.env.Session, MailboxID: "m.1", Since: 1}}','native.SessionMailPageGap{GapID: "none", Kind: native.SessionMailGapKindLost, Session: c.env.Session, MailboxID: "m.1", Since: 1}')
r('bends_test.go','&native.SessionListBase{LogID: r.Base.LogID, ListSeq: r.Base.ListSeq - 1}','&native.SessionListBase{LogID: r.Base.LogID, ListSeq: r.Base.ListSeq - 1, Write: r.Base.Write}')
r('judge_list.go','case m.ListSeq == nil || *m.ListSeq != w.base.ListSeq:','case m.ListSeq == nil || *m.ListSeq != w.base.ListSeq || m.ListWrite != w.base.Write:')
r(c,'if m.ListSeq == nil || *m.ListSeq != own.ListSeq {','if m.ListSeq == nil || *m.ListSeq != own.ListSeq || m.ListWrite != own.Write {')
left=[(f,l) for f,t in src.items() for l in t.split('\n') if re.search(r'SessionMailGap\b',l)]; print(len(src),'files; left:',left[:8])
for f in glob.glob(O+'*.go'): os.remove(f)
for f,t in src.items(): open(O+f,'w').write(t)
