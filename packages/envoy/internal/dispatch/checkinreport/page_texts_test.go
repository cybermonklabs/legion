package checkinreport_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var updatePageTexts = flag.Bool("update", false, "rewrite testdata/page-texts.json from the texts that Text writes and the trees that the server draws of them")

const pageTextsFile = "testdata/page-texts.json"

type pageText struct {
	Name     string          `json:"name"`
	Text     string          `json:"text"`
	Shown    []string        `json:"shown"`
	BodyTree json.RawMessage `json:"body_tree,omitempty"`
}

func pageTexts() []pageText {
	type example struct {
		name   string
		report checkinreport.Report
		names  map[string]string
		tree   bool
	}
	examples := []example{
		{"usual", usualReport, exampleNames, true},
		{"blocked", blockedReport, exampleNames, true},
		{"hostile", hostileReport, nil, true},
	}
	for i, text := range hostile {
		examples = append(examples, example{name: fmt.Sprintf("hostile text %d in each field", i), names: map[string]string{"impl-a": text}, report: checkinreport.Report{
			Overall: text, Finished: []string{text}, Doing: []string{text, text}, FromYou: []string{text, text},
			Blocked: []checkinreport.Blocked{{What: text, Cause: text}, {What: "impl-a", Cause: text}, {Cause: text}},
			Tasks:   []checkinreport.TaskLine{{Task: "impl-a", Line: text}, {Task: text, Line: text}},
		}})
	}
	texts := make([]pageText, 0, len(examples))
	for _, e := range examples {
		text := checkinreport.Text("ACME-1", e.report, e.names)
		page := pageText{Name: e.name, Text: text, Shown: shownLines(checkinreport.Clean(e.report), e.names)}
		if e.tree {
			page.BodyTree = pmdoc.DisplayJSONOf(pmdoc.TextSum(text), text, pmdoc.DisplayBody)
		}
		texts = append(texts, page)
	}
	return texts
}

func TestThePageTextsAreWhatTextWritesAndWhatTheServerDraws(t *testing.T) {
	t.Parallel()
	encoded, err := json.MarshalIndent(pageTexts(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if *updatePageTexts {
		if err := os.WriteFile(pageTextsFile, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	stored, err := os.ReadFile(pageTextsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, encoded) {
		t.Fatalf("%s is not what Text writes and the server draws now; run go test ./internal/dispatch/checkinreport -run '^TestThePageTexts' -update", pageTextsFile)
	}
}
