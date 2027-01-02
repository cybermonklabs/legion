package uploadtest_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func TestDraft(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("DRAFT"))
	if err != nil {
		t.Skip()
	}
	var drafts []map[string]any
	if err := json.Unmarshal(data, &drafts); err != nil {
		t.Fatal(err)
	}
	for _, draft := range drafts {
		markdown := draft["stored"].(string)
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			draft["bad"] = err.Error()
			continue
		}
		if rendered, _ := pmdoc.Render(tree); rendered != markdown {
			draft["bad"] = "stored as " + rendered
			continue
		}
		stored := readStored(t, markdown)
		uploaded := draft["uploaded"].(string)
		want, document, wholeErr := readWhole(stored.tree, uploaded)
		draft["document"], draft["refusal"], draft["needs"] = document, refusalOf(wholeErr), string(uploadtest.More)
		var parts []string
		for _, known := range uploadtest.Needs[:3] {
			tree, text, err := stored.readParts(linesOf(strings.TrimPrefix(pmdoc.LineFeeds(uploaded), "\ufeff")), known)
			if wholeErr == nil && err == nil && text == document && tree.Equal(want) {
				draft["needs"] = string(known)
				break
			}
			if err != nil {
				text = "REFUSED " + err.Error()
			}
			parts = append(parts, text)
		}
		draft["parts"] = parts
	}
	out, _ := json.Marshal(drafts)
	if err := os.WriteFile(os.Getenv("DRAFT")+".out", out, 0o600); err != nil {
		t.Fatal(err)
	}
}
