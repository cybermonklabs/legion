package redact

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestBrokerDescriptionPrintsAFixedSessionTheBrokerAllows(t *testing.T) {
	t.Parallel()
	corpus := brokerRefusalCorpus(t)
	pick := func(suffix string) string {
		t.Helper()
		var found []string
		for _, description := range corpus {
			if strings.HasSuffix(description, suffix) {
				found = append(found, description)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the broker's corpus holds %d refusals ending %q, want one", len(found), suffix)
		}
		return strings.TrimSuffix(found[0], suffix)
	}
	account := pick("system:serviceaccount:legion:worker's tokens name the session legion-broker.")
	workflow := pick("the session ci-results:cybermonklabs/legion/.github/workflows/ci.yaml.")
	several := pick("the session example-probe or example-probe=sender,1.")
	pods := pick("the session legion-broker, which every pod of it may use, so its pods are registered for no name.")
	single := func(fixed string) []string {
		return []string{
			account + "system:serviceaccount:legion:worker's tokens name the session " + fixed + ".",
			account + "box@fleet.iam.gserviceaccount.com's tokens name the session " + fixed + ".",
			workflow + "the session " + fixed + ".",
		}
	}
	listed := func(fixed string) []string {
		return []string{
			account + "system:serviceaccount:legion:worker's tokens name the session " + fixed + ".",
			several + "the session " + fixed + ".",
			pods + "the session " + fixed + ", which every pod of it may use, so its pods are registered for no name.",
		}
	}
	data, err := os.ReadFile("testdata/fixed-session-refusals.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name, Session, Suffix string
		Repeat                int
		List, Prints          bool
	}
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("read the shared fixed-session corpus: %d rows, error %v", len(rows), err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			fixed := strings.Repeat(row.Session, max(row.Repeat, 1)) + row.Suffix
			texts := listed(fixed)
			if !row.List {
				texts = append(texts, single(fixed)...)
			}
			for i, text := range texts {
				if got := BrokerDescription(text, "a-session-of-its-own", ""); (got == text) != row.Prints {
					t.Errorf("fixed-session refusal %d printed whole: %t, want %t", i, got == text, row.Prints)
				}
			}
		})
	}
}
