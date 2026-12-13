package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

type htmlProvenanceInput struct {
	Key string `json:"key"`
	Tree json.RawMessage `json:"tree"`
	BrowserMarkdown string `json:"browserMarkdown"`
	BaselineMarkdown string `json:"baselineMarkdown"`
}

func TestHTMLProvenanceReaders(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("HTMLPROV_INPUT"))
	if err != nil { t.Fatal(err) }
	var rows []htmlProvenanceInput
	if err := json.Unmarshal(raw, &rows); err != nil { t.Fatal(err) }
	out, err := os.Create(os.Getenv("HTMLPROV_OUTPUT"))
	if err != nil { t.Fatal(err) }
	defer out.Close()
	for index, row := range rows {
		doc, err := FromJSON(row.Tree)
		if err != nil { t.Fatalf("%s: %v", row.Key, err) }
		written, err := Render(doc)
		if err != nil { t.Fatalf("%s: %v", row.Key, err) }
		answer := map[string]any{"key":row.Key, "tree":row.Tree, "commit":os.Getenv("HTMLPROV_COMMIT"), "rendered":written}
		forms := []struct { name, markdown string }{{"browser",row.BrowserMarkdown},{"baseline",row.BaselineMarkdown},{"rendered",written}}
		readings := map[string]any{}
		for _, form := range forms {
			if form.markdown == "" { continue }
			policies := map[string]any{}
			for _, mode := range []struct { name string; value DisplayMode }{{"DisplayLatest",DisplayLatest},{"DisplayVersion",DisplayVersion},{"DisplayBody",DisplayBody}} {
				read, err := ReadForDisplay(form.markdown,mode.value).JSON()
				if err != nil { t.Fatal(err) }
				policies[mode.name] = map[string]any{"ReadForDisplay":json.RawMessage(read),"DisplayJSON":DisplayJSON(form.markdown,mode.value),"DisplayTreeToStore":DisplayTreeToStore(form.markdown,mode.value)}
			}
			strict := map[string]any{}
			if read, err := Parse(form.markdown); err != nil { strict["error"] = err.Error() } else {
				raw, err := read.JSON()
				if err != nil { t.Fatal(err) }
				strict["tree"] = json.RawMessage(raw)
			}
			policies["Parse"] = strict
			readings[form.name] = map[string]any{"markdown":form.markdown,"policies":policies}
		}
		answer["readings"] = readings
		encoded, err := json.Marshal(answer)
		if err != nil { t.Fatal(err) }
		if _, err := fmt.Fprintln(out,string(encoded)); err != nil { t.Fatal(err) }
		if index == 2 { t.Log("FIRST_THREE_READERS_RECORDED=3") }
	}
	if _, err := FromJSON([]byte(`{"type":"doc","content":[{"type":"no_such_node"}]}`)); err == nil { t.Fatal("unknown-node control accepted") }
	t.Logf("HTMLPROV_ROWS=%d UNKNOWN_NODE_CONTROL=refused",len(rows))
}
