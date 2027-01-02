import os, shutil
R="/legion/scratch/tmp/impl/login-log/"; D="packages/envoy/internal/cipher/natscallout/"; S="packages/envoy/internal/cipher/signinlog/compare_test.go"
def rep(s,a,b):
    assert s.count(a)==1,(s.count(a),a); return s.replace(a,b)
def put(t,p,s):
    os.makedirs(os.path.dirname(R+t+"/"+p),exist_ok=True); open(R+t+"/"+p,"w").write(s)
read=lambda f: open(R+"m26/"+f).read()
for t in ("t26","t27"): shutil.rmtree(R+t,ignore_errors=True)
log,dec,lab,test=read("decision_log.go"),read("decide.go"),read("labels.go"),read("decision_log_test.go")
new=rep(log,'len(keyed) == 1 {','len(keyed) == 1 && decision.LabelsUnread == "" {')
new=rep(new,'strings.HasPrefix(label, "envoy-path:")','strings.HasPrefix(label, labelPrefix("path"))')
new=rep(new,'strings.HasPrefix(label, "envoy-list:")','strings.HasPrefix(label, labelPrefix("list"))')
put("t27",D+"decision_log.go",new)
put("t27",D+"decide.go",rep(dec,'''	if !admitted {
		return Decision{}, refuse(labelOperatorNotHeld''','''	if !admitted {
		if _, whileHeld, err := operatorDecision(entry, user, layout, natsgrant.OperatorPhaseHeld); !whileHeld && err == nil {
			holdErr = nil
		}
		return Decision{}, refuse(labelOperatorNotHeld'''))
lab=rep(lab,'return "envoy-" + kind + ":" + hex','return labelPrefix(kind) + hex')
put("t27",D+"labels.go",rep(lab,'type record struct{ kind, id string }','func labelPrefix(kind string) string { return "envoy-" + kind + ":" }\n\ntype record struct{ kind, id string }'))
test=rep(test,'	require.Empty(t, rightsBy(func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }), "rights without the key")\n}\n','''
	late := (&answerer{deps: Deps{Label: readLabel(newLabel(t, labelKey(0)))}}).line(Request{}, user, Decision{LabelsUnread: NoAnswer}, nil, receipt{}, time.Time{})
	require.Equal(t, "labels", late.Unread)
	require.Empty(t, late.Rights, "a key that came after the decision")
}

func TestTheHashesOfALineStayAsTheyAre(t *testing.T) {
	t.Parallel()
	user := jwt.NewUserClaims("UUSER")
	user.Pub.Allow, user.Sub.Allow, user.Sub.Deny = jwt.StringList{"b.>", "a.*"}, jwt.StringList{"c"}, jwt.StringList{"$SYS.>"}
	user.Resp, user.AllowedConnectionTypes = &jwt.ResponsePermission{MaxMsgs: 1, Expires: time.Minute}, jwt.StringList{"STANDARD"}
	a := &answerer{deps: Deps{Label: readLabel(newLabel(t, labelKey(0)))}}
	line := a.line(Request{}, user, Decision{Labels: []string{"envoy-token:2", "envoy-person:1"}}, nil, receipt{}, time.Time{})
	require.Equal(t, "envoy-rights:f2494edd0e709aabc6924a516e2f9896", line.Rights, "two releases would differ on the rights of every sign-in")
	require.Equal(t, "0524994fa6cd108f29fc055218dbe1d8", line.Labels, "two releases would differ on the labels of every sign-in")
}
''')
test=rep(test,'	require.True(t, undecided(refuse(labelOperatorNotHeld, "").because(errNoHoldRow)))\n','')
test=rep(test,'	census.User, cut.User = natscred.HoldCensusUser, natscred.ConnectionCutUser\n','	census.User, cut.User = natscred.HoldCensusUser, natscred.ConnectionCutUser\n	undeclared := operator\n	undeclared.User = natslayout.OperatorUsers()[0]\n')
row='		{name: "a user for the hold alone without a hold",'
test=rep(test,row,'		{name: "a user of an account that is not there with an unread hold", deps: unreadHold, req: undeclared, want: refusedAs("service", "operator_user_not_held")},\n'+row)
test=rep(test,'	"github.com/sjawhar/envoy/natsgrant"\n','	"github.com/sjawhar/envoy/natsgrant"\n	"github.com/sjawhar/envoy/natslayout"\n')
for t in ("t26","t27"): put(t,D+"decision_log_test.go",test); put(t,S,open(R+"t24/"+S).read())
put("t26",D+"decision_log.go",rep(log,'encoded, _ := json.Marshal(value)','encoded, _ := json.Marshal([]any{value})'))
