package reuse

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"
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

var requestType = reflect.TypeOf(Request{})

func copyFixture() (Request, Record) {
	differing := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "gone"}}}, "weekly", true, "r-stale")
	invalidated := passRecord([]Read{{Question: qFile, Answer: Answer{Hash: "f1"}}}, "weekly", true, "r-invalidated")
	holding := passRecord(holdingReads(), "full-suite", true, "r-holding")
	req := baseRequest(differing, invalidated, holding)
	req.Trust = TrustedWriters{"weekly", "full-suite"}
	req.Invalid = Invalidations{invalidated.ID: {Run: "weekly-9", Reason: "withdrawn under the decision"}}
	return req, holding
}

type listedTrust struct {
	writers []string
}

func (l *listedTrust) Trusted(writer string) bool { return slices.Contains(l.writers, writer) }

var trustShapes = []struct {
	name string
	of   func(Request) Request
}{
	{"a list of writers", func(req Request) Request { return req }},
	{"a pointer to a list of writers", func(req Request) Request {
		writers := req.Trust.(TrustedWriters)
		req.Trust = &writers
		return req
	}},
	{"a trust of the caller's own", func(req Request) Request {
		req.Trust = &listedTrust{writers: slices.Clone(req.Trust.(TrustedWriters))}
		return req
	}},
}

// TestEveryCallerValueIsCopied changes everything behind each field of a request from inside each
// call a decision makes into its caller, at each question it asks and each writer it asks the
// trust about, and holds the decision to the one the request as given decides. Two fields are the
// caller's to move, and the test holds the decision to following them: the answers of a question
// not asked yet, which a decision asks when it needs them and does not copy, and the trust of a
// writer not asked about yet.
func TestEveryCallerValueIsCopied(t *testing.T) {
	t.Parallel()
	for _, shape := range trustShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			everyCallerValueIsCopied(t, shape.of)
		})
	}
}

func everyCallerValueIsCopied(t *testing.T, shape func(Request) Request) {
	fixture, holding := copyFixture()
	want := Decide(shape(fixture))
	if !want.Reuse || want.Record == nil || want.Record.ID != holding.ID {
		t.Fatalf("the fixture decides %s, want it to reuse the holding record %s", decisionText(want), holding.ID)
	}
	if len(want.Verdicts) != 3 || want.Verdicts[0].Reason != ReasonAnswerDiffers ||
		want.Verdicts[1].Reason != ReasonInvalidated || want.Verdicts[2].Reason != ReasonReused {
		t.Fatalf("the fixture decides %s, want a differing record, an invalidated one and the reuse", decisionText(want))
	}
	for i := range requestType.NumField() {
		field := requestType.Field(i)
		var passedBy []reflect.Type
		if !holdsAReference(field.Type, map[reflect.Type]bool{}, &passedBy) {
			t.Logf("%s holds no reference a caller can change once the decision has it, passing by %v", field.Name, passedBy)
			continue
		}
		t.Run(field.Name, func(t *testing.T) {
			t.Parallel()
			early := shape(firstReturn(copyFixture()))
			walk := changeBehind(heldField(&early, i), field.Name)
			if len(walk.blocked) > 0 {
				t.Fatalf("the walk cannot change %v, so this subtest cannot show that the decision copies %s", walk.blocked, field.Name)
			}
			if walk.changed == 0 {
				t.Fatalf("nothing behind %s could be changed, so this subtest exercises nothing", field.Name)
			}
			for _, path := range walk.empty {
				t.Logf("the fixture holds nothing behind %s, so this subtest changes nothing there", path)
			}
			if blind := Decide(early); reflect.DeepEqual(blind, want) {
				t.Fatalf("%s changed before the decision still decides %s, so a decision that read the caller's value could not fail this subtest", field.Name, decisionText(blind))
			}
			for _, driver := range copyDrivers {
				counted := shape(firstReturn(copyFixture()))
				count := driver.install(&counted, 0, nil)
				Decide(counted)
				calls := count()
				if calls < 2 {
					t.Fatalf("the decision calls %s %d times, so no call comes after another one's edit", driver.name, calls)
				}
				for call := 1; call <= calls; call++ {
					for _, edit := range callerEdits(field.Name) {
						req := shape(firstReturn(copyFixture()))
						records, target := req.Records.Records(), heldField(&req, i)
						driver.install(&req, call, func() { edit(records, target) })
						got := Decide(req)
						if driver.follows(field.Name, call == calls) {
							if reflect.DeepEqual(got, want) {
								t.Fatalf("call %d of %s changed %s while the decision ran and it still decides %s, so %s no longer has to be left out of what a decision copies",
									call, driver.name, field.Name, decisionText(got), field.Name)
							}
							continue
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("call %d of %s changed %s while the decision ran and it decides %s, want %s, the decision of the request it was given",
								call, driver.name, field.Name, decisionText(got), decisionText(want))
						}
					}
				}
			}
		})
	}
}

func callerEdits(field string) []func(records []Record, target reflect.Value) {
	edits := []func([]Record, reflect.Value){func(_ []Record, target reflect.Value) { changeBehind(target, "") }}
	if field == "Invalid" {
		edits = append(edits, func(records []Record, target reflect.Value) {
			withdrawn := target.Interface().(Invalidations)
			for _, rec := range records {
				withdrawn[rec.ID] = Cause{Run: "weekly-9"}
			}
		})
	}
	return edits
}

type orderedCaller struct {
	world AnswerMap
	asked []string
}

func (o *orderedCaller) Answer(q Question) Answer {
	o.asked = append(o.asked, "question "+q.Kind+" "+q.Name)
	return o.world.Answer(q)
}

func (o *orderedCaller) Trusted(writer string) bool {
	o.asked = append(o.asked, "writer "+writer)
	return true
}

// TestDecideAsksItsCallerInTheOrderOfTheRecords holds a decision to the calls its comment
// promises: each writer once, in the order of the records and before any question, and then each
// question once, in the order the records it judges read them. A caller whose answer to one call
// follows from an earlier one is decided by that order.
func TestDecideAsksItsCallerInTheOrderOfTheRecords(t *testing.T) {
	t.Parallel()
	third := Question{Kind: "env", Name: "HOME"}
	read := func(q Question, hash string) Read { return Read{Question: q, Answer: Answer{Hash: hash}} }
	req := baseRequest(
		passRecord([]Read{read(qDecl, "d1"), read(qFile, "gone")}, "zeta", true, "r1"),
		passRecord([]Read{read(qFile, "gone")}, "alpha", true, "r2"),
		passRecord([]Read{read(qFile, "f1"), read(third, "here"), read(qDecl, "d1")}, "zeta", true, "r3"),
		passRecord([]Read{read(third, "here")}, "middle", true, "r4"),
	)
	caller := &orderedCaller{world: AnswerMap{qFile: {Hash: "f1"}, qDecl: {Hash: "d1"}, third: {Hash: "here"}}}
	req.Answers, req.Trust = caller, caller
	if dec := Decide(req); !dec.Reuse || dec.Record.Run != "r3" {
		t.Fatalf("the fixture decides %s, want the third record reused", decisionText(dec))
	}
	want := []string{
		"writer zeta", "writer alpha", "writer middle",
		"question declaration pkg.Fn", "question file data.json", "question env HOME",
	}
	if !slices.Equal(caller.asked, want) {
		t.Fatalf("the decision asks its caller\n%q, want\n%q", caller.asked, want)
	}
}

func firstReturn(req Request, _ Record) Request { return req }

type mutatingAnswers struct {
	from  Answers
	call  int
	calls int
	edit  func()
}

func (m *mutatingAnswers) Answer(q Question) Answer {
	answer := m.from.Answer(q)
	m.calls++
	if m.calls == m.call {
		m.edit()
	}
	return answer
}

var copyDrivers = []struct {
	name    string
	install func(req *Request, call int, edit func()) (calls func() int)
	follows func(field string, last bool) bool
}{
	{name: "the answers", install: func(req *Request, call int, edit func()) func() int {
		midway := &mutatingAnswers{from: req.Answers, call: call, edit: edit}
		req.Answers = midway
		return func() int { return midway.calls }
	}, follows: func(field string, last bool) bool { return field == "Answers" && !last }},
	{name: "the trust", install: func(req *Request, call int, edit func()) func() int {
		midway := &mutatingTrust{from: req.Trust, call: call, edit: edit}
		req.Trust = midway
		return func() int { return midway.calls }
	}, follows: func(field string, last bool) bool { return field == "Answers" || field == "Trust" && !last }},
}

type mutatingTrust struct {
	from  Trust
	call  int
	calls int
	edit  func()
}

func (m *mutatingTrust) Trusted(writer string) bool {
	trusted := m.from.Trusted(writer)
	m.calls++
	if m.calls == m.call {
		m.edit()
	}
	return trusted
}

type nilTakingTrust struct{ writers []string }

func (n *nilTakingTrust) Trusted(writer string) bool {
	return n != nil && slices.Contains(n.writers, writer)
}

type nilTakingAnswers struct{ world AnswerMap }

func (n *nilTakingAnswers) Answer(q Question) Answer {
	if n == nil {
		return Answer{Hash: "f1"}
	}
	return n.world.Answer(q)
}

// TestANilPointerBehindATrustOrAnAnswersNeverGivesAReuse hands a decision an interface that is not
// nil and holds a nil pointer, which is its caller's error: one whose methods take a nil receiver,
// a trust that then trusts nobody and answers that then answer truly, and one whose methods do
// not. A decision that runs the unit and one that panics both hold; a reuse is wrong. The record
// read a question as absent, so a decision that took the nil pointer for no answers would reuse it,
// as the last case shows it does for an interface that is nil.
func TestANilPointerBehindATrustOrAnAnswersNeverGivesAReuse(t *testing.T) {
	t.Parallel()
	rec := passRecord([]Read{{Question: qFile, Answer: Answer{Absent: true}}}, "full-suite", true, "r1")
	for name, tc := range map[string]struct {
		change func(*Request)
		reuse  bool
	}{
		"a trust that takes a nil receiver":      {change: func(req *Request) { req.Trust = (*nilTakingTrust)(nil) }},
		"a trust that does not":                  {change: func(req *Request) { req.Trust = (*TrustedWriters)(nil) }},
		"answers that take a nil receiver":       {change: func(req *Request) { req.Answers = (*nilTakingAnswers)(nil) }},
		"answers that do not":                    {change: func(req *Request) { req.Answers = (*AnswerMap)(nil) }},
		"both, neither of which takes one":       {change: func(req *Request) { req.Trust, req.Answers = (*TrustedWriters)(nil), (*AnswerMap)(nil) }},
		"no answers at all, which reads absent":  {change: func(req *Request) { req.Answers = nil }, reuse: true},
		"a trust and answers that hold a record": {change: func(*Request) {}, reuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := baseRequest(rec)
			req.Answers = AnswerMap{}
			tc.change(&req)
			dec, panicked := Decision{}, any(nil)
			func() {
				defer func() { panicked = recover() }()
				dec = Decide(req)
			}()
			if dec.Reuse != tc.reuse {
				t.Errorf("the decision is reuse=%t for %q, want reuse=%t", dec.Reuse, dec.Reason, tc.reuse)
			}
			t.Logf("reuse=%t for %q, panic: %v", dec.Reuse, dec.Reason, panicked)
		})
	}
}

func decisionText(dec Decision) string {
	reused := RecordID("none")
	if dec.Record != nil {
		reused = dec.Record.ID
	}
	reasons := make([]Reason, 0, len(dec.Verdicts))
	for _, verdict := range dec.Verdicts {
		reasons = append(reasons, verdict.Reason)
	}
	return fmt.Sprintf("reuse=%t for %q, the record %s and the verdicts %v", dec.Reuse, dec.Reason, reused, reasons)
}

func heldField(req *Request, i int) reflect.Value {
	field := open(reflect.ValueOf(req).Elem().Field(i))
	held := reflect.New(field.Type()).Elem()
	held.Set(field)
	return held
}

var unchangeableOnceMade = map[reflect.Type]bool{reflect.TypeFor[time.Location](): true}

func holdsAReference(t reflect.Type, seen map[reflect.Type]bool, passedBy *[]reflect.Type) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer:
		if unchangeableOnceMade[t.Elem()] {
			*passedBy = append(*passedBy, t)
			return false
		}
		return true
	case reflect.Slice, reflect.Map, reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return true
	case reflect.Array:
		return holdsAReference(t.Elem(), seen, passedBy)
	case reflect.Struct:
		for i := range t.NumField() {
			if holdsAReference(t.Field(i).Type, seen, passedBy) {
				return true
			}
		}
	}
	return false
}

type changeWalk struct {
	changed int
	empty   []string
	blocked []string
	seen    map[walked]bool
}

type walked struct {
	at  unsafe.Pointer
	typ reflect.Type
}

func changeBehind(v reflect.Value, path string) *changeWalk {
	w := &changeWalk{seen: map[walked]bool{}}
	w.through(v, path)
	return w
}

func (w *changeWalk) first(v reflect.Value) bool {
	key := walked{at: v.UnsafePointer(), typ: v.Type()}
	if w.seen[key] {
		return false
	}
	w.seen[key] = true
	return true
}

func (w *changeWalk) through(v reflect.Value, path string) {
	v = open(v)
	switch v.Kind() {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		w.blocked = append(w.blocked, path)
	case reflect.Interface:
		if v.IsNil() {
			w.empty = append(w.empty, path)
			return
		}
		w.through(v.Elem(), path)
	case reflect.Pointer:
		if v.IsNil() {
			w.empty = append(w.empty, path)
			return
		}
		if !unchangeableOnceMade[v.Type().Elem()] && w.first(v) {
			w.behind(v.Elem(), "*"+path)
		}
	case reflect.Slice:
		if v.Len() == 0 {
			w.empty = append(w.empty, path)
			return
		}
		if !w.first(v) {
			return
		}
		for i := range v.Len() {
			w.behind(v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	case reflect.Map:
		if v.Len() == 0 {
			w.empty = append(w.empty, path)
			return
		}
		if !v.CanInterface() {
			w.blocked = append(w.blocked, path)
			return
		}
		if !w.first(v) {
			return
		}
		keys := v.MapKeys()
		for _, key := range keys {
			w.through(key, fmt.Sprintf("%s key %v", path, key))
			w.through(v.MapIndex(key), fmt.Sprintf("%s[%v]", path, key))
		}
		for _, key := range keys {
			v.SetMapIndex(key, reflect.Value{})
			w.changed++
		}
	case reflect.Struct:
		for i := range v.NumField() {
			w.through(v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Array:
		for i := range v.Len() {
			w.through(v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	}
}

func (w *changeWalk) behind(v reflect.Value, path string) {
	v = open(v)
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			w.behind(v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Array:
		for i := range v.Len() {
			w.behind(v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		if !v.CanSet() {
			w.blocked = append(w.blocked, path)
			return
		}
		change(v)
		w.changed++
	default:
		w.through(v, path)
	}
}

func change(v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.String:
		v.SetString(v.String() + "~")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() ^ 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		v.SetUint(v.Uint() ^ 1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(v.Float() + 1)
	case reflect.Complex64, reflect.Complex128:
		v.SetComplex(v.Complex() + 1)
	}
}

func open(v reflect.Value) reflect.Value {
	if v.CanInterface() || !v.CanAddr() {
		return v
	}
	return reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem()
}
