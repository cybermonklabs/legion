package enum

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/reuse"
)

// Line renders the case the proved rule is given, `<world>` tab `<records>`, from the request the
// shipped decision receives and from nothing else.
func (w *Walker) Line(req reuse.Request) string {
	var records []string
	for _, rec := range w.presented(req) {
		complete := "0"
		if rec.Complete {
			complete = "1"
		}
		records = append(records, complete+":"+string(rec.Result.Kind)+"~"+rec.Result.Hash+":"+readsLine(rec.Reads))
	}
	return worldLine(req) + "\t" + strings.Join(records, ";")
}

func (w *Walker) presented(req reuse.Request) []reuse.Record {
	if !w.readable(req) {
		return nil
	}
	var records []reuse.Record
	for _, rec := range req.Records.Records() {
		if w.eligible(req, rec) {
			records = append(records, rec)
		}
	}
	return records
}

func (w *Walker) readable(req reuse.Request) bool {
	if len(req.Records.Unreadable()) > 0 {
		return false
	}
	return !slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool {
		bad, named := w.refusedByID[rec.ID]
		return named && sameRecord(bad, rec)
	})
}

func (w *Walker) eligible(req reuse.Request, rec reuse.Record) bool {
	return sameUnit(req.Unit, rec.Unit) && w.eligibleApartFromUnit(req, rec)
}

func (w *Walker) eligibleApartFromUnit(req reuse.Request, rec reuse.Record) bool {
	if !slices.Contains(trustedBy(req.Trust), rec.Writer) {
		return false
	}
	if _, withdrawn := req.Invalid[rec.ID]; withdrawn {
		return false
	}
	return !testPass(rec) || w.insideLimit(req.Freshness)
}

func testPass(rec reuse.Record) bool {
	return rec.Unit.Kind == reuse.UnitTest && rec.Result.Kind == reuse.ResultPass
}

func (w *Walker) insideLimit(value reuse.Freshness) bool {
	for _, f := range freshnesses {
		if f.value == value {
			return f.inside
		}
	}
	w.failed(fmt.Errorf("a request carries the freshness %+v, which the bound does not name", value))
	return false
}

func sameUnit(a, b reuse.Unit) bool {
	return a.Kind == b.Kind && slices.Equal(a.Name, b.Name)
}

func sameRecord(a, b reuse.Record) bool {
	return a.ID == b.ID && sameUnit(a.Unit, b.Unit) && a.Result == b.Result && a.Run == b.Run &&
		a.Commit == b.Commit && a.Writer == b.Writer && a.Complete == b.Complete && slices.Equal(a.Reads, b.Reads)
}

func trustedBy(trust reuse.Trust) []string {
	switch trust := trust.(type) {
	case nil:
		return nil
	case reuse.TrustedWriters:
		return trust
	case *reuse.TrustedWriters:
		if trust == nil {
			return nil
		}
		return *trust
	case *movingTrust:
		return trust.writers
	default:
		panic(fmt.Sprintf("a request carries a trust the harness cannot read: %T", trust))
	}
}

func restoreTrust(trust reuse.Trust, writers []string) {
	if held, ok := trust.(*reuse.TrustedWriters); ok && held != nil {
		*held = reuse.TrustedWriters(writers)
		return
	}
	copy(trustedBy(trust), writers)
}

func worldOf(req reuse.Request) reuse.AnswerMap {
	switch answers := req.Answers.(type) {
	case nil:
		return nil
	case reuse.AnswerMap:
		return answers
	case *movingAnswers:
		return answers.world
	case *editingAnswers:
		return answers.world
	default:
		panic(fmt.Sprintf("a request carries answers the harness cannot read: %T", answers))
	}
}

func worldLine(req reuse.Request) string {
	var pairs []string
	for q, a := range worldOf(req) {
		pairs = append(pairs, pair(q, a))
	}
	slices.Sort(pairs)
	return strings.Join(pairs, ",")
}

func readsLine(reads []reuse.Read) string {
	pairs := make([]string, len(reads))
	for i, read := range reads {
		pairs[i] = pair(read.Question, read.Answer)
	}
	return strings.Join(pairs, ",")
}

func pair(q reuse.Question, a reuse.Answer) string { return q.Kind + "_" + q.Name + "=" + token(a) }

func token(a reuse.Answer) string {
	if a.Absent {
		return "absent"
	}
	return a.Hash
}

// Describe renders a request for a reader, so a disagreement names the case that found it.
func (w *Walker) Describe(req reuse.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "unit=%q fresh=%+v trust=%q answers=%T world=[%s] unreadable=%q",
		req.Unit, req.Freshness, trustedBy(req.Trust), req.Answers, worldLine(req), req.Records.Unreadable())
	for _, rec := range req.Records.Records() {
		_, withdrawn := req.Invalid[rec.ID]
		_, refused := w.refusedByID[rec.ID]
		fmt.Fprintf(&b, "\n  record unit=%q result=%s~%q complete=%t writer=%q withdrawn=%t refused=%t reads=[%s]",
			rec.Unit, rec.Result.Kind, rec.Result.Hash, rec.Complete, rec.Writer, withdrawn, refused, readsLine(rec.Reads))
	}
	return b.String()
}
