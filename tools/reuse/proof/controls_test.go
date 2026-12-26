package proof

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

func plantAndBuild(t *testing.T, edit func(core string) string) error {
	t.Helper()
	dir := t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("MaterializeSources: %v", err)
	}
	corePath := filepath.Join(dir, "Core.lean")
	data, err := os.ReadFile(corePath)
	if err != nil {
		t.Fatalf("read Core.lean: %v", err)
	}
	planted := edit(string(data))
	if planted == string(data) {
		t.Fatal("control edit changed nothing: the planted text was not found")
	}
	if err := os.WriteFile(corePath, []byte(planted), 0o644); err != nil {
		t.Fatalf("write Core.lean: %v", err)
	}
	_, err = Build(t.Context(), dir, dir)
	return err
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func TestControlSorry(t *testing.T) {
	err := plantAndBuild(t, func(core string) string {
		return strings.Replace(core, "    rw [ih (w q) ht]", "    sorry", 1)
	})
	if err == nil {
		t.Fatal("checker passed with a sorry planted in the proof of reuse_sound")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "sorry") {
		t.Fatalf("checker failed but not for sorry: %v", err)
	}
	t.Logf("sorry control failed the checker: %s", firstLine(err.Error()))
}

func TestControlHonestRestated(t *testing.T) {
	err := plantAndBuild(t, func(core string) string {
		c := strings.Replace(core,
			"rec.complete = true → ∃ w, u.run w = (rec.result, rec.reads)",
			"rec.complete = true → ∃ w, (rec.result, rec.reads) = u.run w", 1)
		c = strings.Replace(c, "simpa [hrun] using hq", "simpa [← hrun] using hq", 1)
		c = strings.Replace(c, "rw [this, hrun]", "rw [this, ← hrun]", 1)
		return c
	})
	if err == nil {
		t.Fatal("checker passed with the definition of a truthful record restated")
	}
	if !strings.Contains(err.Error(), "Pin.lean") {
		t.Fatalf("checker failed but did not name Pin.lean: %v", err)
	}
	t.Logf("Honest-restatement control failed the checker: %s", firstLine(err.Error()))
}

// TestControlReadsOnlyTheLastRecord is the negative control the approved check names: a decision
// that reads only the last record of the store. It takes the first request of the bound that
// carries more than one readable record, and holds the comparison's own check of a decision to
// refusing the decision such a reader gives, while it accepts the shipped decision for the same
// request. The comparison calls that check on every request it decides, so a decision that
// skips the records before the last one cannot walk the bound unnoticed.
func TestControlReadsOnlyTheLastRecord(t *testing.T) {
	t.Parallel()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	var found reuse.Request
	at, place := 0, 0
	if _, err := walker.Walk(func(req reuse.Request) bool {
		at++
		if !severalRecordsAndPlainCaller(req) {
			return true
		}
		found, place = req, at
		return false
	}); err != nil {
		t.Fatalf("the walk of the bound: %v", err)
	}
	if place == 0 {
		t.Fatal("no request of the bound carries more than one readable record, so the control has nothing to read")
	}
	if err := walker.CheckDecision(found, reuse.Decide(found)); err != nil {
		t.Fatalf("the comparison refuses the shipped decision of the request at place %d of the walk: %v", place, err)
	}
	refused := walker.CheckDecision(found, lastRecordOnly(found))
	if refused == nil {
		t.Fatalf("a decision that reads only the last record of the %d the store held, at place %d of the walk, is accepted",
			len(found.Records.Records()), place)
	}
	t.Logf("a decision that reads only the last of %d records, at place %d of the walk, is refused: %s",
		len(found.Records.Records()), place, firstLine(refused.Error()))
}

// severalRecordsAndPlainCaller reports whether a request carries more than one record, every one
// of them readable, and a caller that neither moves what it answers nor edits what it handed
// over, so the shipped decision and the reader below judge the same records.
func severalRecordsAndPlainCaller(req reuse.Request) bool {
	records := req.Records.Records()
	if len(records) < 2 || len(req.Records.Unreadable()) > 0 {
		return false
	}
	if slices.ContainsFunc(records, func(rec reuse.Record) bool { return rec.Valid() != nil }) {
		return false
	}
	_, plainAnswers := req.Answers.(reuse.AnswerMap)
	_, plainTrust := req.Trust.(reuse.TrustedWriters)
	return plainAnswers && plainTrust
}

// lastRecordOnly is the decision a reader of the last record alone gives: the shipped decision
// over a store holding that record and no other, which is what Decide returns once its loop over
// the records is cut to the last one.
func lastRecordOnly(req reuse.Request) reuse.Decision {
	records := req.Records.Records()
	req.Records = reuse.RecordSetFrom(records[len(records)-1:], req.Records.Unreadable())
	return reuse.Decide(req)
}
