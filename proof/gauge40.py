import sys
R=sys.argv[1]+'/'; P='packages/envoy/internal/dispatch/'
def ed(f,*pairs):
    s=open(R+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,a); s=s.replace(a,b)
    open(R+f,'w').write(s)
s=open(R+P+'docs/object_nodes_test.go').read(); assert s.startswith('package docs\n'); open(R+P+'docs/object_nodes_test.go','w').write('//go:build testhooks\n\n'+s)
ed(P+'store/background.go',
('''// BackgroundStepNames are the steps that run with Pool.InBackground or tell of a long hold with
// Pool.NoteHold, as the counts name them.
''','''// BackgroundStepNames are the steps that run with Pool.InBackground, or tell of a long hold with
// Pool.NoteHold and of a stop with Pool.NoteStopped, as the counts name them.
'''),
('''func (q *turnQueue) noteHoldPassed(''','''// NoteStopped counts that step, work of the server that does not run with InBackground, was stopped at
// a limit of its own. inARow says how often in a row that happened to the same item, this stop included.
func (p *Pool) NoteStopped(step string, inARow int) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.metrics.holdEnded(step, inARow, time.Now())
}

func (q *turnQueue) noteHoldPassed('''))
ed(P+'docs/settlement_limit.go',
('''	settlementStopTimeout  = 10 * time.Second
''','''	settlementStopTimeout  = 10 * time.Second
	settlementStep         = "settlement"
'''),
('store.BackgroundStep{Name: "settlement", Subject','store.BackgroundStep{Name: settlementStep, Subject'),
('''	st.setNext(next)
	level, message := slog.LevelWarn''','''	st.setNext(next)
	s.store.Pool.NoteStopped(settlementStep, stops)
	level, message := slog.LevelWarn'''))
ed(P+'docs/settlement_limit_test.go',
('''func TestAnotherProcessGivesTheNextTryOfADocumentMoreTime(''','''func TestOnlyTheThirdStopInARowOfASettlementSetsTheTimeThatTheAlertReads(t *testing.T) {
	t.Parallel()
	l := newSettledDocument(t)
	counts := metrics.New()
	l.database.Pool.RegisterTurnMetrics(counts)
	var slow bool
	l.service.afterSettleLock = func(string) {
		if slow {
			l.fake.Advance(30 * time.Second)
		}
	}
	nextTry := func() {
		waitForLandedAppends(t, l.service, l.document)
		l.fake.Advance(time.Minute)
	}
	stopsTwice := func(word string) {
		t.Helper()
		slow = true
		l.edit(t, replaceRun("start", "start "+word))
		l.fake.Advance(DefaultSettle)
		nextTry()
		if row := l.row(t); row.stops != 2 {
			t.Fatalf("after two tries that take too long the row holds %+v, want 2 stops", row)
		}
	}
	require := func(what string, ended, again int) {
		t.Helper()
		requireHoldEnds(t, counts, settlementStep, ended, again)
		const metric = "envoy_dispatch_background_last_hold_ended_again_timestamp_seconds"
		served := string(counts.Text(metric))
		if never := strings.Contains(served, metric+`{step="settlement"} 0`+"\\n"); never != (again == 0) {
			t.Errorf("%s, the time that the alert reads is 0: %t, want %t\\n%s", what, never, again == 0, linesHolding(served, settlementStep))
		}
	}
	stopsTwice("once")
	require("after two stops", 2, 0)
	slow = false
	nextTry()
	if row := l.row(t); row.owed {
		t.Fatalf("after a try with enough time the row holds %+v, want nothing owed", row)
	}
	stopsTwice("twice")
	require("after a good settlement and two more stops", 4, 0)
	nextTry()
	require("after the third stop in a row", 5, 1)
}

func TestAnotherProcessGivesTheNextTryOfADocumentMoreTime('''))
ed('docs/site/src/content/docs/dispatch/running-dispatch.md',
('''The first count has the step `settlement` for the settlement of a document, which has limits of its own: for one that is stopped three times in a row, the server's log names the document in an error.
''','''The settlement of a document has the step `settlement` and limits of its own, one of them for the time before it has its lock: each stop at one of them counts as such an end, and from the third in a row on the server's log names the document in an error.
'''))
