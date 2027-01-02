import difflib
W="/legion/scratch/tmp/impl/w-log/"
N="packages/envoy/internal/cipher/natscallout/"
def sub(path, *pairs):
    s=open(W+path).read()
    for o,n in pairs:
        assert s.count(o)==1,(path,s.count(o),o); s=s.replace(o,n)
    open(W+path,"w").write(s)
sub(N+"stored_path.go",("		decision.Path = admission.Path\n",""),("""		if admission, err = admitPath(ctx, deps, valid.answer); err != nil {
			return Decision{}, err
		}
""","""		if admission, err = admitPath(ctx, deps, valid.answer); err != nil {
			return Decision{}, err
		}
		decision.Path = admission.Path
"""))
sub(N+"decide.go",("""		labels, keyUnread := deps.labelsWhereRead(records...)
		decision.Labels, decision.LabelsUnread = labels, keyUnread != ""
""","""		decision.Labels, decision.LabelsUnread = deps.labelsWhereRead(records...)
"""),("""	// LabelsUnread is whether the user is let in without labels because their key could not be read.
	LabelsUnread bool
""","""	// LabelsUnread is how the read of the labels' key ended, where the user is let in without labels for it.
	LabelsUnread ReadResult
"""))
sub(N+"decision_log.go",("if decision.LabelsUnread {",'if decision.LabelsUnread != "" {'))
C,D,S=N+"callout.go",N+"decide.go",N+"stored_path.go"
GUARD="""		if left <= unnamedTimeReserve {
			return 0
		}
"""
RES="		left -= unnamedTimeReserve\n"
END="	return issued.Add((left + time.Second - 1).Truncate(time.Second)), left > 0\n"
LAB="		decision.Labels, decision.LabelsUnread = deps.labelsWhereRead(records...)\n"
faults={
"nats-login-unnamed-time-reserve-wraps":[(C,[(GUARD,"")])],
"nats-login-unnamed-time-without-reserve":[(C,[("	if issued.IsZero() {\n"+GUARD+RES+"	}\n","")])],
"nats-login-without-time-left-admitted":[(C,[(END,END.replace("left > 0","true"))])],
"nats-session-path-end-fixed-after-the-read":[(C,[(END,END.replace("issued.Add","received.Add")),("	if issued.IsZero() {\n"+GUARD+RES+"	}\n","")]),
  (S,[("		decision.Path = admission.Path\n","		decision.Path = admission.Path\n		decision.Expires = deps.now().Add(sessionLife)\n")])],
"nats-cut-unread-end-operator-stays":[(D,[("		decision.EndUnread = unread != nil\n"+LAB,LAB)])],
"nats-callout-reads-the-operators-sign-in":[(D,[(LAB,"		decision.Labels, _ = deps.labels(records...)\n")])],
}
for name,files in faults.items():
    p=W+N+"testdata/mutants/"+name+".patch"
    head="".join(l for l in open(p).read().splitlines(True) if l.startswith("# "))
    out=head
    for path,pairs in files:
        a=open(W+path).read(); b=a
        for o,n in pairs:
            assert b.count(o)==1,(name,b.count(o),o); b=b.replace(o,n)
        out+="".join(difflib.unified_diff(a.splitlines(True),b.splitlines(True),"a/"+path,"b/"+path))
    open(p,"w").write(out)
