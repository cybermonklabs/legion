package reuse

import (
	"testing"
	"time"
)

var (
	qFile = Question{Kind: "file", Name: "data.json"}
	qDecl = Question{Kind: "declaration", Name: "pkg.Fn"}
)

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
				if len(dec.Verdicts) != 0 {
					t.Fatalf("the freshness gate examined %d records, want none", len(dec.Verdicts))
				}
			}
		})
	}
}

func TestDecideRunsWhenTheRecordIsOfAnotherUnit(t *testing.T) {
	t.Parallel()
	other := Unit{Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestOther"}}
	rec := NewRecord(other, Result{Kind: ResultPass, Hash: "pass-r1"}, "r1", "commit-r1", "full-suite", holdingReads(), true)
	dec := Decide(baseRequest(rec))
	if dec.Reuse || dec.Reason != ReasonUnusable {
		t.Fatalf("a record of %s gives reuse=%t for %q, want a run for %q", other, dec.Reuse, dec.Reason, ReasonUnusable)
	}
}

func TestDecideRunsWhenARecordLeftItsIdentity(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Record){
		"its identity cleared":   func(r *Record) { r.ID = "" },
		"another writer":         func(r *Record) { r.Writer = "pull-request" },
		"its reads taken away":   func(r *Record) { r.Reads = nil },
		"its completeness moved": func(r *Record) { r.Complete = true },
	} {
		t.Run(name, func(t *testing.T) {
			rec := passRecord(holdingReads(), "full-suite", true, "r1")
			if name == "its completeness moved" {
				rec = passRecord(holdingReads(), "full-suite", false, "r1")
			}
			change(&rec)
			dec := Decide(baseRequest(rec))
			if dec.Reuse || dec.Reason != ReasonUnusable {
				t.Fatalf("a record with %s gives reuse=%t for %q, want a run for %q", name, dec.Reuse, dec.Reason, ReasonUnusable)
			}
		})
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
