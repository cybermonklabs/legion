package reuse

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

var (
	qFile = Question{Kind: "file", Name: "data.json"}
	qDecl = Question{Kind: "declaration", Name: "pkg.Fn"}
)

func testUnit() Unit {
	return Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestX"}}
}

func passRecord(answers []Read, writer string, complete bool, run string) Record {
	return NewRecord(testUnit(), Result{Kind: ResultPass, Hash: "pass-" + run}, run, "commit-"+run, writer, answers, complete)
}

func freshRun() Freshness {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	return Freshness{Newest: now.Add(-time.Hour), Complete: true, Now: now}
}

func baseRequest(records ...Record) Request {
	return Request{
		Unit:      testUnit(),
		Records:   RecordSetOf(records...),
		Answers:   AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}},
		Trust:     TrustedWriters{"full-suite"},
		Invalid:   NoInvalidations(),
		Freshness: freshRun(),
	}
}

func holdingReads() []Read {
	return []Read{{Question: qFile, Answer: Answer{Hash: "f1"}}, {Question: qDecl, Answer: Answer{Hash: "d1"}}}
}

func TestDecideReusesAHoldingRecord(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if !dec.Reuse || dec.Reason != ReasonReused {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want reuse with %q", dec.Reuse, dec.Reason, ReasonReused)
	}
	if dec.Record == nil || dec.Record.ID != rec.ID {
		t.Fatalf("Decide reused %+v, want record %q", dec.Record, rec.ID)
	}
}

func TestDecideRunsWhenThereIsNoRecord(t *testing.T) {
	t.Parallel()
	dec := Decide(baseRequest())
	if dec.Reuse || dec.Reason != ReasonNoRecord {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonNoRecord)
	}
	if len(dec.Verdicts) != 0 {
		t.Fatalf("Decide examined %d records, want none", len(dec.Verdicts))
	}
}

func TestDecideRunsWhenAnAnswerDiffers(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "f1"}}, {Question: qDecl, Answer: Answer{Hash: "old"}}}, "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if dec.Reuse || dec.Reason != ReasonAnswerDiffers {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonAnswerDiffers)
	}
	v := dec.Verdicts[0]
	if v.Question == nil || *v.Question != qDecl {
		t.Fatalf("verdict names question %v, want the first differing one %v", v.Question, qDecl)
	}
	if v.Recorded != (Answer{Hash: "old"}) || v.Now != (Answer{Hash: "d1"}) {
		t.Fatalf("verdict answers recorded=%v now=%v, want old and d1", v.Recorded, v.Now)
	}
}

func TestDecideTreatsAnUnnamedQuestionAsAbsent(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "f1"}}, {Question: Question{Kind: "file", Name: "gone"}, Answer: Answer{Hash: "was-here"}}}, "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if dec.Reuse || dec.Reason != ReasonAnswerDiffers {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonAnswerDiffers)
	}
	if dec.Verdicts[0].Now != (Answer{Absent: true}) {
		t.Fatalf("the answer now of an unnamed question is %v, want absent", dec.Verdicts[0].Now)
	}
}

func TestDecideRunsWhenTheRecordIsNotComplete(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", false, "r1")
	dec := Decide(baseRequest(rec))
	if dec.Reuse || dec.Reason != ReasonIncomplete {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonIncomplete)
	}
}

func TestDecideRunsWhenTheWriterIsNotTrusted(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "pull-request", true, "r1")
	req := baseRequest(rec)
	req.Trust = TrustedWriters{"full-suite"}
	dec := Decide(req)
	if dec.Reuse || dec.Reason != ReasonUntrusted {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonUntrusted)
	}
}

func TestDecideRunsWhenTheRecordIsInvalidated(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	req := baseRequest(rec)
	req.Invalid = Invalidations{rec.ID: {Run: "weekly", Reason: "wrong"}}
	dec := Decide(req)
	if dec.Reuse || dec.Reason != ReasonInvalidated {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonInvalidated)
	}
}

func TestDecideRunsWhenARecordIsUnreadable(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	req := baseRequest(rec)
	req.Records.unreadable = []string{"damaged.json"}
	dec := Decide(req)
	if dec.Reuse || dec.Reason != ReasonUnreadable {
		t.Fatalf("Decide = (reuse=%v, reason=%q), want run with %q", dec.Reuse, dec.Reason, ReasonUnreadable)
	}
	if len(dec.Verdicts) != 0 {
		t.Fatalf("an unreadable set examined %d records, want none", len(dec.Verdicts))
	}
}

func TestDecideReusesTheFirstHoldingRecordPastAnIncompleteAndADiffering(t *testing.T) {
	t.Parallel()
	incomplete := passRecord(holdingReads(), "full-suite", false, "r-incomplete")
	differing := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "stale"}}}, "full-suite", true, "r-stale")
	holding := passRecord(holdingReads(), "full-suite", true, "r-holding")
	dec := Decide(baseRequest(incomplete, differing, holding))
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != holding.ID {
		t.Fatalf("Decide = (reuse=%v, record=%+v), want the holding record %q", dec.Reuse, dec.Record, holding.ID)
	}
	if len(dec.Verdicts) != 3 {
		t.Fatalf("Decide gave %d verdicts, want one per record", len(dec.Verdicts))
	}
	if dec.Verdicts[0].Reason != ReasonIncomplete || dec.Verdicts[1].Reason != ReasonAnswerDiffers || dec.Verdicts[2].Reason != ReasonReused {
		t.Fatalf("verdicts %v, want incomplete, answer differs, reused", dec.Verdicts)
	}
}

func TestDecideRunsASecondQuestionThatDiffersAfterTheFirstMatched(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "f1"}}, {Question: qDecl, Answer: Answer{Hash: "old"}}}, "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if dec.Verdicts[0].Question == nil || *dec.Verdicts[0].Question != qDecl {
		t.Fatalf("verdict names %v, want the second question %v", dec.Verdicts[0].Question, qDecl)
	}
}

func TestDecideFreshnessGate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	for name, tc := range map[string]struct {
		fresh     Freshness
		wantReuse bool
	}{
		"at the limit":              {Freshness{Newest: now.Add(-FullRunMaxAge), Complete: true, Now: now}, true},
		"one second past the limit": {Freshness{Newest: now.Add(-FullRunMaxAge - time.Second), Complete: true, Now: now}, false},
		"no full run":               {Freshness{Complete: false, Now: now}, false},
		"an incomplete full run":    {Freshness{Newest: now, Complete: false, Now: now}, false},
	} {
		t.Run(name, func(t *testing.T) {
			req := baseRequest(rec)
			req.Freshness = tc.fresh
			dec := Decide(req)
			if dec.Reuse != tc.wantReuse {
				t.Fatalf("Decide reuse=%v, want %v", dec.Reuse, tc.wantReuse)
			}
			if !tc.wantReuse {
				if dec.Reason != ReasonNoFullRun {
					t.Fatalf("Decide reason=%q, want %q", dec.Reason, ReasonNoFullRun)
				}
				if len(dec.Verdicts) != 1 || dec.Verdicts[0].Reason != ReasonNoFullRun {
					t.Fatalf("the verdicts are %v, want one refusing the test's pass for %q", dec.Verdicts, ReasonNoFullRun)
				}
			}
		})
	}
}

func TestDecidePassesByARecordOfAnotherUnitAndReusesTheRightOne(t *testing.T) {
	t.Parallel()
	other := Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestOther"}}
	foreign := NewRecord(other, Result{Kind: ResultPass, Hash: "pass-foreign"}, "r-foreign", "commit-r1", "full-suite", holdingReads(), true)
	dec := Decide(baseRequest(foreign))
	if dec.Reuse || dec.Reason != ReasonOtherUnit {
		t.Fatalf("a record of %s gives reuse=%t for %q, want a run for %q", other, dec.Reuse, dec.Reason, ReasonOtherUnit)
	}
	ours := passRecord(holdingReads(), "full-suite", true, "r-ours")
	dec = Decide(baseRequest(foreign, ours))
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != ours.ID {
		t.Fatalf("with a record of another unit first, Decide reused %+v, want %q", dec.Record, ours.ID)
	}
}

func TestDecidePassesByARecordOfTheSameNameAndAnotherKind(t *testing.T) {
	t.Parallel()
	build := Unit{Kind: UnitModuleBuild, Name: testUnit().Name}
	foreign := NewRecord(build, Result{Kind: ResultPass, Hash: "pass-build"}, "r-build", "commit-r1", "full-suite", holdingReads(), true)
	dec := Decide(baseRequest(foreign))
	if dec.Reuse || dec.Reason != ReasonOtherUnit {
		t.Fatalf("a %s record of the same name gives reuse=%t for %q, want a run for %q", build.Kind, dec.Reuse, dec.Reason, ReasonOtherUnit)
	}
}

func TestDecideRunsWhenARecordLeftItsIdentity(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Record){
		"its identity cleared":   func(r *Record) { r.ID = "" },
		"another writer":         func(r *Record) { r.Writer = "pull-request" },
		"its reads taken away":   func(r *Record) { r.Reads = nil },
		"its completeness moved": func(r *Record) { r.Complete = !r.Complete },
	} {
		t.Run(name, func(t *testing.T) {
			rec := passRecord(holdingReads(), "full-suite", true, "r1")
			change(&rec)
			good := passRecord(holdingReads(), "full-suite", true, "r-good")
			dec := Decide(baseRequest(rec, good))
			if dec.Reuse || dec.Reason != ReasonUnreadable {
				t.Fatalf("a record with %s beside a good one gives reuse=%t for %q, want a run for %q", name, dec.Reuse, dec.Reason, ReasonUnreadable)
			}
			if len(dec.Verdicts) != 0 {
				t.Fatalf("a damaged record examined %d records, want none", len(dec.Verdicts))
			}
		})
	}
}

func TestDecideHoldsTheFullRunLimitOverATestPassAlone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	stale := Freshness{Newest: now.Add(-FullRunMaxAge - time.Second), Complete: true, Now: now}
	for name, tc := range map[string]struct {
		unit      Unit
		result    Result
		wantReuse bool
	}{
		"a test's pass":        {testUnit(), Result{Kind: ResultPass, Hash: "p"}, false},
		"a test's failure":     {testUnit(), Result{Kind: ResultFailure, Hash: "f"}, true},
		"a module build":       {Unit{Kind: UnitModuleBuild, Name: []string{"//pkg:lib"}}, Result{Kind: ResultValue, Hash: "v"}, true},
		"a pipeline stage":     {Unit{Kind: UnitPipelineStage, Name: []string{"stage"}}, Result{Kind: ResultPass, Hash: "p"}, true},
		"an analysis step":     {Unit{Kind: UnitAnalysisStep, Name: []string{"step"}}, Result{Kind: ResultValue, Hash: "v"}, true},
		"a test's pass, fresh": {testUnit(), Result{Kind: ResultPass, Hash: "p"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			rec := NewRecord(tc.unit, tc.result, "r1", "commit-r1", "full-suite", holdingReads(), true)
			req := baseRequest(rec)
			req.Unit = tc.unit
			if name != "a test's pass, fresh" {
				req.Freshness = stale
			}
			dec := Decide(req)
			if dec.Reuse != tc.wantReuse {
				t.Fatalf("%s with that freshness gives reuse=%t for %q, want reuse=%t", name, dec.Reuse, dec.Reason, tc.wantReuse)
			}
			if !tc.wantReuse && dec.Reason != ReasonNoFullRun {
				t.Fatalf("%s is refused for %q, want %q", name, dec.Reason, ReasonNoFullRun)
			}
		})
	}
}

func TestDecideReadsOneStateOfTheWorldPerDecision(t *testing.T) {
	t.Parallel()
	stale := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "gone"}}}, "full-suite", true, "r-stale")
	holding := passRecord(holdingReads(), "full-suite", true, "r-holding")
	req := baseRequest()
	moving := &movingAnswers{answers: AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}}}
	req.Answers = moving
	req.Records = RecordSetOf(stale, holding)
	dec := Decide(req)
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != holding.ID {
		t.Fatalf("with an answer set that moves after each read, Decide gives reuse=%t for %q, want the holding record", dec.Reuse, dec.Reason)
	}
	if moving.asked[qFile] != 1 || moving.asked[qDecl] != 1 {
		t.Fatalf("the decision asked %v, want each question once", moving.asked)
	}
}

type movingAnswers struct {
	answers AnswerMap
	asked   map[Question]int
	moves   int
}

func (m *movingAnswers) Answer(q Question) Answer {
	if m.asked == nil {
		m.asked = map[Question]int{}
	}
	m.asked[q]++
	answer := m.answers.Answer(q)
	m.moves++
	m.answers[q] = Answer{Hash: fmt.Sprintf("moved-%d", m.moves)}
	return answer
}

func TestDecideKeepsTheRecordItJudgedWhenAnAnswerEditsTheSet(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "f1"}}, {Question: qDecl, Answer: Answer{Hash: "d1"}}}, "full-suite", true, "r1")
	req := baseRequest(rec)
	held := RecordSetOf(rec)
	req.Records = held
	req.Answers = &editingAnswers{answers: AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}}, records: held.Records()}
	dec := Decide(req)
	if !dec.Reuse {
		t.Fatalf("a decision whose answers edit the caller's records runs for %q", dec.Reason)
	}
	if dec.Record == nil || dec.Record.Valid() != nil {
		t.Fatalf("Decide returned %+v, whose content is not that of its identity", dec.Record)
	}
}

type editingAnswers struct {
	answers AnswerMap
	records []Record
}

func (e *editingAnswers) Answer(q Question) Answer {
	for i := range e.records {
		for j := range e.records[i].Reads {
			e.records[i].Reads[j].Answer = Answer{Hash: "edited"}
		}
	}
	return e.answers.Answer(q)
}

type editingRequest struct {
	answers AnswerMap
	unit    Unit
	invalid Invalidations
	trust   *TrustedWriters
	id      RecordID
}

func (e *editingRequest) Answer(q Question) Answer {
	e.unit.Name[len(e.unit.Name)-1] = "TestOther"
	e.invalid[e.id] = Cause{Run: "weekly-9", Reason: "withdrawn under the decision"}
	*e.trust = TrustedWriters{"nobody"}
	return e.answers.Answer(q)
}

func TestDecideReportsTheUnitOfTheRecordItReused(t *testing.T) {
	t.Parallel()
	stale := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "gone"}}}, "full-suite", true, "r-stale")
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	unit := Unit{Kind: testUnit().Kind, Name: slices.Clone(testUnit().Name)}
	trust := TrustedWriters{"full-suite"}
	req := baseRequest(stale, rec)
	req.Unit = unit
	req.Invalid = Invalidations{}
	req.Trust = &trust
	req.Answers = &editingRequest{
		answers: AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}},
		unit:    unit,
		invalid: req.Invalid,
		trust:   &trust,
		id:      rec.ID,
	}
	dec := Decide(req)
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != rec.ID {
		t.Fatalf("a decision whose answers edit its request gives reuse=%t for %q, want the holding record", dec.Reuse, dec.Reason)
	}
	if !sameUnit(dec.Unit, dec.Record.Unit) {
		t.Fatalf("the decision reports the unit %s and returns a record of %s", dec.Unit, dec.Record.Unit)
	}
	if !sameUnit(dec.Unit, testUnit()) {
		t.Fatalf("the decision reports the unit %s, want the one it was asked about %s", dec.Unit, testUnit())
	}
}

func TestDecideReusesTheFirstHoldingRecordOfSeveral(t *testing.T) {
	t.Parallel()
	first := passRecord(holdingReads(), "full-suite", true, "r-first")
	later := passRecord(holdingReads(), "full-suite", true, "r-later")
	dec := Decide(baseRequest(first, later))
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != first.ID {
		t.Fatalf("Decide reused %+v, want the first holding record %q", dec.Record, first.ID)
	}
}

func TestDecideRunsWhenTheClockIsUnsetOrTheFullRunIsAhead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	for name, fresh := range map[string]Freshness{
		"no clock":                {Newest: now, Complete: true},
		"a full run after now":    {Newest: now.Add(time.Second), Complete: true, Now: now},
		"a full run far after it": {Newest: now.AddDate(1, 0, 0), Complete: true, Now: now},
	} {
		t.Run(name, func(t *testing.T) {
			req := baseRequest(rec)
			req.Freshness = fresh
			dec := Decide(req)
			if dec.Reuse || dec.Reason != ReasonNoFullRun {
				t.Fatalf("with %s the decision is reuse=%t for %q, want a run for %q", name, dec.Reuse, dec.Reason, ReasonNoFullRun)
			}
		})
	}
}

func TestDecideReusesAnAbsentRecordedAnswerThatIsStillAbsent(t *testing.T) {
	t.Parallel()
	gone := Question{Kind: "file", Name: "looked-for"}
	rec := passRecord([]Read{{Question: gone, Answer: Answer{Absent: true}}}, "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if !dec.Reuse {
		t.Fatalf("a record whose absent read is still absent runs for %q", dec.Reason)
	}
}

func TestDecideRunsWhenAnAbsentRecordedAnswerNowHasAValue(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Absent: true}}}, "full-suite", true, "r1")
	dec := Decide(baseRequest(rec))
	if dec.Reuse || dec.Reason != ReasonAnswerDiffers {
		t.Fatalf("an absent read whose question now answers gives reuse=%t for %q, want a run for %q", dec.Reuse, dec.Reason, ReasonAnswerDiffers)
	}
	if dec.Verdicts[0].Recorded != (Answer{Absent: true}) || dec.Verdicts[0].Now != (Answer{Hash: "f1"}) {
		t.Fatalf("the verdict reads recorded=%v now=%v, want absent and f1", dec.Verdicts[0].Recorded, dec.Verdicts[0].Now)
	}
}

func TestAnswerMapAnswersAbsentForAnUnnamedQuestion(t *testing.T) {
	t.Parallel()
	answers := AnswerMap{qFile: {Hash: "f1"}}
	if got := answers.Answer(qDecl); got != (Answer{Absent: true}) {
		t.Fatalf("Answer of an unnamed question = %v, want absent", got)
	}
}

func TestRecordSetOfWalksElementZeroFirst(t *testing.T) {
	t.Parallel()
	a := passRecord(holdingReads(), "full-suite", true, "ra")
	b := passRecord(holdingReads(), "full-suite", true, "rb")
	set := RecordSetOf(a, b)
	if got := set.Records(); got[0].ID != a.ID {
		t.Fatalf("RecordSetOf walked %q first, want element zero %q", got[0].ID, a.ID)
	}
}

func TestDecideRunsWithNilTrust(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	req := baseRequest(rec)
	req.Trust = nil
	dec := Decide(req)
	if dec.Reuse || dec.Reason != ReasonUntrusted {
		t.Fatalf("a nil trust gives reuse=%t reason=%q, want a run and %q", dec.Reuse, dec.Reason, ReasonUntrusted)
	}
}

func TestDecideTreatsNilAnswersAsAbsent(t *testing.T) {
	t.Parallel()
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	req := baseRequest(rec)
	req.Answers = nil
	dec := Decide(req)
	if dec.Reuse || dec.Reason != ReasonAnswerDiffers {
		t.Fatalf("nil answers gives reuse=%t reason=%q, want a run and %q", dec.Reuse, dec.Reason, ReasonAnswerDiffers)
	}
}

type writerEditingAnswers struct {
	answers AnswerMap
	writers TrustedWriters
}

func (w *writerEditingAnswers) Answer(q Question) Answer {
	w.writers[len(w.writers)-1] = "nobody"
	return w.answers.Answer(q)
}

func TestDecideKeepsTheTrustedWritersItWasGiven(t *testing.T) {
	t.Parallel()
	stale := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "gone"}}}, "weekly", true, "r-stale")
	rec := passRecord(holdingReads(), "full-suite", true, "r1")
	writers := TrustedWriters{"weekly", "full-suite"}
	req := baseRequest(stale, rec)
	req.Trust = writers
	req.Answers = &writerEditingAnswers{answers: AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}}, writers: writers}
	dec := Decide(req)
	if !dec.Reuse || dec.Record == nil || dec.Record.ID != rec.ID {
		t.Fatalf("a decision whose answers edit the trusted writers gives reuse=%t for %q, want the holding record", dec.Reuse, dec.Reason)
	}
	if got := writers[len(writers)-1]; got != "nobody" {
		t.Fatalf("the caller's own list of writers reads %q, want the edit its answers made", got)
	}
	if len(dec.Verdicts) != 2 || dec.Verdicts[0].Reason != ReasonAnswerDiffers || dec.Verdicts[1].Reason != ReasonReused {
		t.Fatalf("the verdicts are %v, want the stale record refused for a differing answer and the second reused", dec.Verdicts)
	}
}
