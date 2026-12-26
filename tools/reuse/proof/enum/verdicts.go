package enum

import (
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/legion/tools/reuse"
)

// Decide gives a request to the shipped decision and holds the whole decision to the request: the
// unit it reports, the reason it gives, the record it reuses, and one verdict for each record it
// considered, in the order the store held them. A caller that moves what it answers, or that edits
// what it handed over, is put back as the walk made it, so one request may be decided more than
// once and each decision sees what the walk sent.
func (w *Walker) Decide(req reuse.Request) (reuse.Decision, error) {
	return w.decideBy(reuse.Decide, req)
}

func (w *Walker) decideBy(decide func(reuse.Request) reuse.Decision, req reuse.Request) (reuse.Decision, error) {
	if moving, ok := req.Answers.(*movingAnswers); ok {
		clear(moving.asked)
	}
	if moving, ok := req.Trust.(*movingTrust); ok {
		clear(moving.asked)
	}
	if editing, ok := req.Trust.(*editingTrust); ok {
		editing.edited = false
	}
	if !editsWhatItHandedOver(req) {
		decision := decide(req)
		return decision, w.CheckDecision(req, decision)
	}
	unit := slices.Clone(req.Unit.Name)
	trust := slices.Clone(trustedBy(req.Trust))
	withdrawn := maps.Clone(req.Invalid)
	records := req.Records.Records()
	held := make([]reuse.Record, len(records))
	for i, rec := range records {
		rec.Unit.Name = slices.Clone(rec.Unit.Name)
		rec.Reads = slices.Clone(rec.Reads)
		held[i] = rec
	}
	decision := decide(req)
	copy(req.Unit.Name, unit)
	restoreTrust(req.Trust, trust)
	if req.Invalid != nil {
		clear(req.Invalid)
		maps.Copy(req.Invalid, withdrawn)
	}
	for i, rec := range records {
		copy(rec.Unit.Name, held[i].Unit.Name)
		copy(rec.Reads, held[i].Reads)
	}
	return decision, w.CheckDecision(req, decision)
}

// CheckDecision holds a decision to the request it answers: the unit it reports, the reason it
// gives, the record it reuses, and one verdict for each record the store held, in that order.
// Decide holds the shipped decision to this check; a control hands it a decision of its own, so
// a test can show that a decision which reads other records than the store held is refused here.
func (w *Walker) CheckDecision(req reuse.Request, decision reuse.Decision) error {
	if !sameUnit(decision.Unit, req.Unit) {
		return fmt.Errorf("the decision reports the unit %q, not the unit it was asked about %q", decision.Unit, req.Unit)
	}
	records := req.Records.Records()
	switch {
	case !w.readable(req):
		return examinedNothing(decision, reuse.ReasonUnreadable)
	case len(records) == 0:
		return examinedNothing(decision, reuse.ReasonNoRecord)
	}
	if len(decision.Verdicts) == 0 || len(decision.Verdicts) > len(records) {
		return fmt.Errorf("the decision reports %d verdicts over %d records", len(decision.Verdicts), len(records))
	}
	for i, verdict := range decision.Verdicts {
		if verdict.ID != records[i].ID {
			return fmt.Errorf("verdict %d is for the record %q, the record at that place is %q", i, verdict.ID, records[i].ID)
		}
		reused := verdict.Reason == reuse.ReasonReused
		if reused != (decision.Reuse && i == len(decision.Verdicts)-1) {
			return fmt.Errorf("verdict %d of %d says %q while the decision says reuse=%t",
				i, len(decision.Verdicts), verdict.Reason, decision.Reuse)
		}
		if err := w.trueOfRecord(req, records[i], verdict); err != nil {
			return fmt.Errorf("verdict %d: %w", i, err)
		}
	}
	if decision.Reuse {
		reused := records[len(decision.Verdicts)-1]
		if decision.Record == nil || !sameRecord(*decision.Record, reused) {
			return fmt.Errorf("the decision reuses %+v, the record it last judged is %+v", decision.Record, reused)
		}
		if decision.Reason != reuse.ReasonReused {
			return fmt.Errorf("a decision that reuses a record gives the reason %q", decision.Reason)
		}
		return nil
	}
	if decision.Record != nil {
		return fmt.Errorf("a decision that runs the unit names the record %+v", decision.Record)
	}
	if len(decision.Verdicts) != len(records) {
		return fmt.Errorf("a decision that runs the unit judged %d of %d records", len(decision.Verdicts), len(records))
	}
	if decision.Reason != decision.Verdicts[0].Reason {
		return fmt.Errorf("the decision gives the reason %q, the first record it judged %q", decision.Reason, decision.Verdicts[0].Reason)
	}
	return nil
}

func examinedNothing(decision reuse.Decision, reason reuse.Reason) error {
	if decision.Reuse || decision.Record != nil || decision.Reason != reason || len(decision.Verdicts) > 0 {
		return fmt.Errorf("a unit that must run with the reason %q gives reuse=%t reason=%q over %d verdicts",
			reason, decision.Reuse, decision.Reason, len(decision.Verdicts))
	}
	return nil
}

func (w *Walker) trueOfRecord(req reuse.Request, rec reuse.Record, verdict reuse.RecordVerdict) error {
	moved := movedAt(req, rec)
	if verdict.Reason != reuse.ReasonAnswerDiffers {
		if verdict.Question != nil || verdict.Recorded != (reuse.Answer{}) || verdict.Now != (reuse.Answer{}) {
			return fmt.Errorf("%q names the question %+v, which only a differing answer names", verdict.Reason, verdict.Question)
		}
	}
	switch verdict.Reason {
	case reuse.ReasonOtherUnit:
		if sameUnit(rec.Unit, req.Unit) {
			return fmt.Errorf("the record %q is of the unit asked about", rec.ID)
		}
	case reuse.ReasonIncomplete:
		if rec.Complete || !sameUnit(rec.Unit, req.Unit) {
			return fmt.Errorf("the record %q is complete=%t of the unit %q", rec.ID, rec.Complete, rec.Unit)
		}
	case reuse.ReasonNoFullRun:
		if !testPass(rec) || w.insideLimit(req.Freshness) {
			return fmt.Errorf("the record %q is %s of a %s, and the newest full run is %+v",
				rec.ID, rec.Result.Kind, rec.Unit.Kind, req.Freshness)
		}
	case reuse.ReasonUntrusted:
		if slices.Contains(trustedBy(req.Trust), rec.Writer) {
			return fmt.Errorf("the writer %q of the record %q is trusted", rec.Writer, rec.ID)
		}
	case reuse.ReasonInvalidated:
		if _, withdrawn := req.Invalid[rec.ID]; !withdrawn {
			return fmt.Errorf("no invalidation withdrew the record %q", rec.ID)
		}
	case reuse.ReasonAnswerDiffers:
		if !w.eligible(req, rec) || !rec.Complete || moved < 0 {
			return fmt.Errorf("the record %q holds, or is not one the answers decide", rec.ID)
		}
		read := rec.Reads[moved]
		if verdict.Question == nil || *verdict.Question != read.Question {
			return fmt.Errorf("the verdict names the question %+v, the first answer to move is %+v", verdict.Question, read.Question)
		}
		if verdict.Recorded != read.Answer || verdict.Now != answerNow(req, read.Question) {
			return fmt.Errorf("the verdict says %+v became %+v, the record read %+v and the world answers %+v",
				verdict.Recorded, verdict.Now, read.Answer, answerNow(req, read.Question))
		}
	case reuse.ReasonReused:
		if !w.eligible(req, rec) || !rec.Complete || moved >= 0 {
			return fmt.Errorf("the record %q is not one that may be reused", rec.ID)
		}
	default:
		return fmt.Errorf("the verdict gives the reason %q, which no record earns", verdict.Reason)
	}
	return nil
}
