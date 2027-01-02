import sys
W=sys.argv[1]+"/"
def sub(p,*pairs):
    s=open(W+p).read()
    for o,n in pairs:
        assert s.count(o)==1,(p,s.count(o),o); s=s.replace(o,n)
    open(W+p,"w").write(s)
N="packages/envoy/internal/cipher/natscallout/"
sub(N+"decide.go",
("	// LabelsUnread is how the read of the labels' key ended,","	// HoldUnread is whether the user is let in though the writer hold could not be read.\n	HoldUnread bool\n	// LabelsUnread is how the read of the labels' key ended,"),
("	decision.Expires = expiry\n	return decision, nil\n","	decision.Expires, decision.HoldUnread = expiry, holdErr != nil\n	return decision, nil\n"),
("	if phase, err := deps.Hold.phase(ctx); err == nil && phase == natsgrant.OperatorPhaseHeld {\n","	phase, holdErr := deps.Hold.phase(ctx)\n	if holdErr == nil && phase == natsgrant.OperatorPhaseHeld {\n"),
("	decision, _ := serviceDecision(entry, entry.User(), serviceGrant(entry), natslayout.Layout{})\n	decision.Expires, decision.Labels = caller.Expiry, labels\n","	decision, _ := serviceDecision(entry, entry.User(), serviceGrant(entry), natslayout.Layout{})\n	decision.Expires, decision.Labels, decision.HoldUnread = caller.Expiry, labels, holdErr != nil\n"),
)
sub(N+"decision_log.go",
("	line.Rights = rightsHash(user)\n","	if keyed, _ := a.deps.labelsWhereRead(record{\"rights\", rightsHash(user)}); len(keyed) == 1 {\n		line.Rights = keyed[0]\n	}\n"),
("		return errors.Is(refused.Cause, oidc.ErrIssuerUnavailable)\n","		return errors.Is(refused.Cause, oidc.ErrIssuerUnavailable)\n	case labelOperatorNotHeld:\n		return refused.Cause != nil\n"),
("		unread = append(unread, \"labels\")\n	}\n","		unread = append(unread, \"labels\")\n	}\n	if decision.HoldUnread {\n		unread = append(unread, \"hold\")\n	}\n"),
)
S="packages/envoy/internal/cipher/signinlog/signinlog.go"
sub(S,
('// let in without what could not be read: "ends", "labels" or "ends labels"','// let in without what could not be read: "ends", "labels" and "hold", with a space between'),
('// a hash of what it may do\n','// a hash of what it may do by the key of the labels, "" where that key is not read\n'),
)
sub(N+"decision_log_test.go",
("func eachField(",'''func TestTheHashOfTheRightsHasTheKeyOfTheLabels(t *testing.T) {
	t.Parallel()
	user := jwt.NewUserClaims("UUSER")
	rightsBy := func(label func() (func(kind, id string) string, ReadResult)) string {
		return (&answerer{deps: Deps{Label: label}}).line(Request{}, user, Decision{}, nil, receipt{}, time.Time{}).Rights
	}
	one := rightsBy(readLabel(newLabel(t, labelKey(0))))
	require.NotEqual(t, one, rightsBy(readLabel(newLabel(t, labelKey(1)))), "the same rights have one hash by two keys")
	require.Equal(t, one, rightsBy(readLabel(newLabel(t, labelKey(0)))))
	require.Regexp(t, "^envoy-rights:[0-9a-f]{32}$", one)
	require.Empty(t, rightsBy(func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }), "rights without the key")
}

func eachField('''),
('''	require.False(t, undecided(refuse(labelServiceToken, "").because(errors.New("the token did not verify"))))
''','''	require.False(t, undecided(refuse(labelServiceToken, "").because(errors.New("the token did not verify"))))
	require.True(t, undecided(refuse(labelOperatorNotHeld, "").because(errNoHoldRow)))
'''),
('''		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
''','''		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
		"cut-token":      {account: cutAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	unreadHold := service
	unreadHold.Hold = holdUnknown.Hold
'''),
('''	listener, operator := serviceRequest("listener-token"), serviceRequest("operator-token")
''','''	listener, operator := serviceRequest("listener-token"), serviceRequest("operator-token")
	census, cut := operator, serviceRequest("cut-token")
	census.User, cut.User = natscred.HoldCensusUser, natscred.ConnectionCutUser
'''),
('''	onLegacy, onNative := letIn(''','''	cutWithoutTheHold := letIn("service", natscred.ConnectionCutUser, 900)
	cutWithoutTheHold.Unread = "hold"
	onLegacy, onNative := letIn('''),
('''		{name: "not sent", ''','''		{name: "let in: the operator with an unread hold", deps: unreadHold, req: operator, want: withoutReading("hold", 600)},
		{name: "let in: the login that cuts with an unread hold", deps: unreadHold, req: cut, want: cutWithoutTheHold},
		{name: "a user for the hold alone with an unread hold", deps: unreadHold, req: census, want: signinlog.Line{Kind: "service", Answer: "operator_user_not_held", Undecided: true}},
		{name: "a user for the hold alone without a hold", deps: service, req: census, want: refusedAs("service", "operator_user_not_held")},
		{name: "not sent", '''),
('''level: natslevel.Newest(), deps: deps, services: holdServices,
''','''level: natslevel.Newest(), deps: deps,
		services: append(slices.Clone(holdServices), config.NATSService{Kind: config.NATSConnectionCut, Account: inCluster(cutAccount), AllProjects: true}),
'''),
('''	want.Name, want.Account, want.Rights = user.Name, user.Audience, rightsHash(user)
''','''	want.Name, want.Account = user.Name, user.Audience
	if label, _ := row.deps.Label(); label != nil {
		want.Rights = label("rights", rightsHash(user))
	}
'''),
('''const hashForm = "^[0-9a-f]{32}$"
''','''const (
	hashForm   = "^[0-9a-f]{32}$"
	cutAccount = "system:serviceaccount:example-ns:example-broker"
)
'''),
)
D="docs/site/src/content/docs/broker/operate.md"
sub(D,
("`rights`, a hash of what it may do;","`rights`, a hash of what it may do, which nobody without the key of the labels can try out, and absent where that key could not be read;"),
("and `unread`, `ends`, `labels` or both, where it was let in although the ended pods or the key of the labels could not be read.","and `unread`, where it was let in although something could not be read: `ends` for the ended pods, `labels` for the key of the labels and `hold` for the writer hold, with a space between."),
("because more came than a pod writes each second. The line of the servers","because more came than a pod writes each second. At a stop a pod waits at most five seconds for its last lines, and what is lost then is not counted. The line of the servers"),
)
sub("packages/envoy/ARCHITECTURE.md",
("without the ids that the login's database gives, since a program that only judges neither signs nor stores.\n","without the ids that the login's database gives, since a program that only judges neither signs nor stores.\n  The hash of the rights has the key of the labels: a session's rights hold a plain hash of its projects and its person, so without a key a reader of the log could try out whom and what they name.\n"),
)
sub("packages/envoy/.changes/unreleased/INFRA-9351-Added-20270102-031000.yaml",
("a hash of the connection's rights and one of its labels,","a hash of the connection's rights and one of its labels, both by a key that the login's database holds,"),
)
