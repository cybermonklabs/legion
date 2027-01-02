package compare

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACreateEndsItsComparisonByHowItStands(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	for _, test := range []struct {
		name    string
		finder  finderFunc
		judge   Judge
		unread  bool
		want    string
		byAgent bool
		says    string
	}{
		{name: "it is refused, which the writer did not say", finder: finds(own), judge: names(0), want: "not_made unread", says: "refused, not_made unread"},
		{name: "it is refused and the writer heard nothing", finder: finds(own), judge: names(0), unread: true, want: "not_made unread", says: "refused, not_made unread"},
		{name: "it found nothing", finder: finds(), judge: names(), want: "passed", says: "passed"},
		{name: "it found nothing and the writer heard nothing", finder: finds(), judge: names(), unread: true, want: "not_made unread", says: "passed, not_made unread"},
		{name: "it found an agent's answer", finder: finds(agents), judge: names(0), want: "passed", byAgent: true, says: "passed"},
		{name: "it was not made", finder: finds(), want: "not_made off", says: "not_made off"},
		{name: "it was not made and the writer heard nothing", finder: finds(), unread: true, want: "not_made unread", says: "not_made off, not_made unread"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			comparisons := *w.Comparisons
			w.T, w.Comparisons = t, &comparisons
			w.Finder, w.Judge = test.finder, test.judge
			id, ask := w.compared(), uuid.NewString()
			tied := w.create(Tie{Comparison: strings.ToUpper(id), Unread: test.unread, Ask: ask})
			if tied == nil || tied.ID != id || strings.TrimSpace(tied.Outcome+" "+tied.Reason) != test.want || tied.RefusalUnknown {
				t.Fatalf("the create left %+v, want %s in the row %s", tied, test.want, id)
			}
			outcome, reason, _ := strings.Cut(test.want, " ")
			if row, want := w.row(id), (stored{Actor: session, Outcome: outcome, Reason: reason, Ask: ask, ByAgent: test.byAgent}); row != want {
				t.Errorf("the row is %+v, want %+v", row, want)
			}
			if said := w.outcomes(id); said != test.says {
				t.Errorf("the log says %q, want %q", said, test.says)
			}
		})
	}
}

func TestACreateThatNamesNoComparisonWritesNoRow(t *testing.T) {
	w := newWorld(t)
	for _, tie := range []Tie{{}, {Unread: true}} {
		tie.Ask = uuid.NewString()
		if tied := w.create(tie); tied != nil {
			t.Errorf("the create %+v left %+v, want nothing", tie, tied)
		}
	}
	if count := w.rows(); count != 0 || w.lines.Len() != 0 {
		t.Errorf("there are %d rows and the log lines %q, want none", count, w.lines)
	}
}

func TestACreateWhoseComparisonLeftNoRowWritesIt(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(w.own()), names(0)
	for unread, reason := range map[bool]string{false: "unrecorded", true: "unread"} {
		q, ask := w.question(), uuid.NewString()
		tied := w.create(Tie{Comparison: q.ID, Unread: unread, Ask: ask})
		if tied.ID != q.ID || tied.Outcome != "not_made" || tied.Reason != reason {
			t.Fatalf("the create left %+v, want not_made, %s", tied, reason)
		}
		if late := w.compare(q); late.Outcome != "not_made" || late.Reason != "unrecorded" {
			t.Errorf("the comparison that ended after its create gave %+v, want not_made, unrecorded", late)
		}
		if row, want := w.row(q.ID), (stored{Actor: session, Outcome: "not_made", Reason: reason, Ask: ask}); row != want {
			t.Errorf("the row is %+v, want %+v", row, want)
		}
		if said := w.outcomes(q.ID); said != "not_made "+reason {
			t.Errorf("the log says %q", said)
		}
	}
	if tied := w.create(Tie{Comparison: "no-id", Ask: uuid.NewString()}); tied.Outcome != "not_made" || tied.Reason != "unrecorded" || uuid.Validate(tied.ID) != nil {
		t.Errorf("a create that names what is no id left %+v", tied)
	}
}

func TestAForcedCreateNamesTheRefusalItGoesPast(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(w.own()), names(0)
	begin := func(id string) New {
		q := w.question()
		q.ID = id
		return q
	}
	refused := func(id string) string { w.compare(begin(id)); return id }
	alone := refused("fedcba01-0000-4000-8000-000000000001")
	twin := refused("abcdef02-0000-4000-8000-000000000001")
	refused("abcdef02-0000-4000-8000-000000000002")
	w.Judge = names()
	cleared := "abcdef03-0000-4000-8000-000000000001"
	w.compare(begin(cleared))
	for _, test := range []struct {
		name, id string
		refusal  string
		unknown  bool
	}{
		{name: "no id"},
		{name: "a whole id", id: alone, refusal: alone},
		{name: "a whole id in capitals", id: strings.ToUpper(alone), refusal: alone},
		{name: "the first eight digits", id: alone[:8], refusal: alone},
		{name: "the first eight digits in capitals", id: strings.ToUpper(alone[:8]), refusal: alone},
		{name: "the whole id of one of two that begin alike", id: twin, refusal: twin},
		{name: "the first eight digits of two", id: twin[:8], unknown: true},
		{name: "the first seven digits", id: alone[:7], unknown: true},
		{name: "a comparison that refused nothing", id: cleared, unknown: true},
		{name: "an unknown id", id: uuid.NewString(), unknown: true},
		{name: "what is no id", id: "%", unknown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ask := uuid.NewString()
			tied := w.create(Tie{Force: true, Comparison: test.id, Ask: ask})
			if tied == nil || tied.Outcome != "forced" || tied.Reason != "" || tied.RefusalUnknown != test.unknown {
				t.Fatalf("the create left %+v, want forced, with an unknown refusal: %t", tied, test.unknown)
			}
			if row, want := w.row(tied.ID), (stored{Actor: session, Outcome: "forced", Ask: ask, Refusal: test.refusal, Unknown: test.unknown}); row != want {
				t.Errorf("the row is %+v, want %+v", row, want)
			}
			if said := w.outcomes(tied.ID); said != "forced" {
				t.Errorf("the log says %q", said)
			}
			again := w.create(Tie{Comparison: tied.ID, Ask: uuid.NewString()})
			if again.ID == tied.ID || again.Reason != "unrecorded" {
				t.Errorf("a create that names the forced row as its comparison left %+v, want a row of its own", again)
			}
		})
	}
	if row := w.row(alone); row.Outcome != "refused" || row.Question == "" || row.Ask != "" {
		t.Errorf("the refusal is %+v, want it as it was", row)
	}
}

func TestAComparisonAndItsCreateThatEndAtTheSameMomentLeaveOneRow(t *testing.T) {
	for _, commits := range []bool{true, false} {
		w := newWorld(t)
		w.Finder, w.Judge = finds(w.own()), names(0)
		q, ask := w.question(), uuid.NewString()
		tx := w.begin()
		w.tie(tx, Tie{Comparison: q.ID, Unread: true, Ask: ask})
		answered, ctx := make(chan Verdict, 1), testwait.Context(t)
		go func() {
			verdict, err := w.Compare(ctx, ctx, q)
			if err != nil {
				t.Error(err)
			}
			answered <- verdict
		}()
		storetest.WaitForStatementBehindBeforeAnswer(t, w.database, tx, insertRow, "the comparison", answered)
		want := stored{Actor: session, Outcome: "not_made", Reason: "unread", Ask: ask}
		if commits {
			w.commit(tx)
		} else {
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			want = stored{Actor: session, Outcome: "refused", Question: "May I push it with password: [redacted]"}
		}
		if verdict := testwait.Receive(t, "the comparison to answer", answered); (verdict.Outcome == "refused") == commits {
			t.Errorf("where the create commits: %t, the comparison answers %+v", commits, verdict)
		}
		if row := w.row(q.ID); row != want || w.rows() != 1 {
			t.Errorf("where the create commits: %t, the row is %+v of %d, want %+v alone", commits, row, w.rows(), want)
		}
	}
}

func TestAComparisonIsTiedToOneQuestion(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(), names()
	id := w.compared()
	first, second := uuid.NewString(), uuid.NewString()
	failed := w.begin()
	w.tie(failed, Tie{Comparison: id, Ask: first})
	if err := failed.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if row := w.row(id); row.Ask != "" {
		t.Errorf("a create that failed left the row %+v", row)
	}
	w.create(Tie{Comparison: id, Ask: first})
	want := stored{Actor: session, Outcome: "passed", Ask: first}
	if row := w.row(id); row != want || w.rows() != 1 {
		t.Errorf("the create that was sent again left the row %+v of %d, want %+v alone", row, w.rows(), want)
	}
	tied := w.create(Tie{Comparison: id, Ask: second})
	if tied.ID == id || tied.Outcome != "not_made" || tied.Reason != "unrecorded" {
		t.Errorf("a second question left %+v, want a row of its own", tied)
	}
	if row := w.row(id); row != want {
		t.Errorf("a second question changed the row to %+v", row)
	}
}

func TestAComparisonCountsOnlyForThePlaceThatItWasMadeFor(t *testing.T) {
	w := newWorld(t)
	w.Finder = finds(w.own())
	document, another := w.document("plan"), w.document("guide")
	onIssue, onDocument := Tie{IssueKey: new("DEMO-41")}, Tie{ArtifactID: &document}
	for _, test := range []struct {
		name     string
		made, of Tie
		counts   bool
	}{
		{name: "the same issue", made: onIssue, of: onIssue, counts: true},
		{name: "the same document", made: onDocument, of: onDocument, counts: true},
		{name: "another issue", made: onIssue, of: Tie{IssueKey: new("DEMO-40")}},
		{name: "another document", made: onDocument, of: Tie{ArtifactID: &another}},
		{name: "a document instead of its issue", made: onIssue, of: onDocument},
		{name: "an issue instead of its document", made: onDocument, of: onIssue},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			w.T = t
			compared := func(judge Judge) string {
				comparisons := *w.Comparisons
				w.Comparisons, comparisons.Judge = &comparisons, judge
				q := w.question()
				q.IssueKey, q.ArtifactID = test.made.IssueKey, test.made.ArtifactID
				return w.compare(q).ID
			}
			create := func(tie Tie) *Tied {
				tie.IssueKey, tie.ArtifactID, tie.Ask = test.of.IssueKey, test.of.ArtifactID, uuid.NewString()
				return w.create(tie)
			}
			passed := compared(names())
			before := w.row(passed)
			tied := create(Tie{Comparison: passed})
			if counted := tied.ID == passed && tied.Outcome == "passed"; counted != test.counts {
				t.Errorf("the create left %+v of the comparison %s, want it tied: %t", tied, passed, test.counts)
			}
			if !test.counts && (tied.Reason != "unrecorded" || w.row(passed) != before) {
				t.Errorf("the create left %+v and the comparison %+v, want a row of its own for the reason unrecorded beside %+v", tied, w.row(passed), before)
			}
			refused := compared(names(0))
			if forced := create(Tie{Comparison: refused, Force: true}); forced.RefusalUnknown == test.counts {
				t.Errorf("the forced create left %+v, want the refusal %s known: %t", forced, refused, test.counts)
			}
		})
	}
}

func TestTheTableHoldsNoRowThatContradictsItself(t *testing.T) {
	w := newWorld(t)
	const columns = `insert into near_copy_checks (project_key, actor_kind, actor_id, force, title, spec_sha256, refuse_score, nudge_score, outcome, reason, kind, issue_key, spec, detail)
		values ('DEMO', 'session', 's', false, '', '', 0, 0, `
	for _, test := range []struct{ values, constraint string }{
		{`'passed', null, 'epic', 'DEMO-41', null, '{}'`, "near_copy_checks_kind"},
		{`'refused', null, 'issue', null, null, '{}'`, "near_copy_checks_issue"},
		{`'refused', null, 'issue', 'DEMO-41', 'A spec', '{}'`, "near_copy_checks_issue"},
		{`'passed', null, 'issue', 'DEMO-41', null, '{"ask": "1"}'`, "near_copy_checks_issue"},
		{`'not_made', 'time', 'issue', 'DEMO-41', null, '{}'`, "near_copy_checks_reason_check"},
		{`'refused', null, 'ask', 'DEMO-41', null, '{}'`, "near_copy_checks_ask"},
		{`'passed', null, 'ask', 'DEMO-41', null, '{"question": "May I?"}'`, "near_copy_checks_ask"},
		{`'passed', null, 'ask', 'DEMO-41', 'A spec', '{}'`, "near_copy_checks_ask"},
		{`'nudged', null, 'ask', 'DEMO-41', null, '{}'`, "near_copy_checks_ask"},
		{`'passed', null, 'ask', null, null, '{}'`, "near_copy_checks_ask"},
		{`'passed', null, 'ask', 'DEMO-41', null, '{"artifact": "1"}'`, "near_copy_checks_ask"},
		{`'not_made', 'bound', 'ask', 'DEMO-41', null, '{}'`, "near_copy_checks_reason_check"},
		{`'passed', 'time', 'ask', 'DEMO-41', null, '{}'`, "near_copy_checks_check"},
	} {
		if _, err := w.database.Pool.Exec(t.Context(), columns+test.values+`)`); err == nil || !strings.Contains(err.Error(), `"`+test.constraint+`"`) {
			t.Errorf("the values %s gave %v, want a breach of %s", test.values, err, test.constraint)
		}
	}
	for _, values := range []string{
		`'refused', null, 'issue', null, '', '{}'`, `'not_made', 'bound', 'issue', 'DEMO-41', null, '{}'`, `'not_made', 'unrecorded', 'issue', 'DEMO-41', null, '{}'`,
		`'refused', null, 'ask', 'DEMO-41', null, '{"question": "May I?"}'`, `'not_made', 'time', 'ask', null, null, '{"artifact": "1"}'`,
	} {
		w.exec(columns + values + `)`)
	}
}
