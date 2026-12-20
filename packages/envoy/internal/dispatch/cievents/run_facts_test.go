package cievents

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A check run's external_id and the digest of its whole output are kept and read back on the head:
// a delivery stores both, and its output's digest covers output.text, which the record does not
// keep; a newer state without an external_id member keeps the stored one (plan D4), and with
// another output replaces the digest. Mutants: the digest taken of the cut output the row stores
// (the stored digest differs from the whole output's; fails); external_id cleared when the member
// is absent (fails).
func TestARunKeepsItsExternalIDAndTheDigestOfItsWholeOutput(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(9101)
	output := map[string]any{"title": "Lint", "summary": "3 warnings", "text": strings.Repeat("t", 5000), "annotations_count": 3}
	apply(t, pool, delivery(t, recorded(t, "created", run, func(b, checkRun map[string]any) {
		withStatus("in_progress", nil, nil)(b, checkRun)
		checkRun["external_id"] = run.sha + ":7"
		checkRun["output"] = output
	}), 10))
	whole, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	want := contracts.CheckRunOutputDigest(whole)
	got := mustStored(t, pool, run.id)
	if got.ExternalID != run.sha+":7" || got.OutputDigest == nil || *got.OutputDigest != want {
		t.Fatalf("stored external_id %q, output_digest %v; want %q and the whole output's %q", got.ExternalID, deref(got.OutputDigest), run.sha+":7", want)
	}
	cut, err := json.Marshal(map[string]any{"title": got.OutputTitle, "summary": got.OutputSummary})
	if err != nil {
		t.Fatal(err)
	}
	if contracts.CheckRunOutputDigest(cut) == want {
		t.Fatal("the cut output digests the same as the whole one: the test cannot tell them apart")
	}
	facts := readHead(t, pool, testRepo, run.sha).Facts[run.id]
	if facts.ExternalID != run.sha+":7" || facts.OutputDigest != want {
		t.Fatalf("the head reads facts %+v, want external_id %q and digest %q", facts, run.sha+":7", want)
	}

	apply(t, pool, delivery(t, recorded(t, "completed", run, func(b, checkRun map[string]any) {
		withStatus("completed", "success", completedAt)(b, checkRun)
		delete(checkRun, "external_id")
		checkRun["output"] = map[string]any{"title": "Lint", "summary": "clean"}
	}), 11))
	got = mustStored(t, pool, run.id)
	if got.ExternalID != run.sha+":7" {
		t.Errorf("a delivery without external_id left %q, want the stored %q", got.ExternalID, run.sha+":7")
	}
	if got.OutputDigest == nil || *got.OutputDigest == want {
		t.Errorf("a delivery with another output left the digest %v, want the new output's", deref(got.OutputDigest))
	}
}

// A repair answer's run body has lost its output.text in the publisher, so the intake stores the
// digest the answer carries, of GitHub's whole output, never one of the cut body. A marker leaves
// the digest unknown (null). Mutant: the digest taken from the answer's cut body (fails).
func TestARepairAnswerStoresTheWholeOutputsDigestItCarries(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(9102)
	output := map[string]any{"title": "Build", "summary": "done", "text": "the long log", "annotations_count": 0}
	whole, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	want := contracts.CheckRunOutputDigest(whole)
	body := restAnswer(t, recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["output"] = map[string]any{"title": "Build", "summary": "done", "annotations_count": 0}
	}))
	answer := readAnswer(run, body, 10, at(11))
	answer.OutputDigest = want
	apply(t, pool, repairOf(t, answer, 11))
	if got := mustStored(t, pool, run.id); got.OutputDigest == nil || *got.OutputDigest != want {
		t.Fatalf("a repair answer stores output_digest %v, want the whole output's %q", deref(got.OutputDigest), want)
	}

	apply(t, pool, markerOf(t, recorded(t, "completed", run, nil), 12))
	if got := mustStored(t, pool, run.id); got.OutputDigest != nil {
		t.Errorf("a marker left output_digest %q, want null (unknown)", *got.OutputDigest)
	}
}
