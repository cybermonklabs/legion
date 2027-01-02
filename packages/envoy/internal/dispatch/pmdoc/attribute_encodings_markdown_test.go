package pmdoc

import (
	"testing"
)

func init() {
	attributeMarkdown.reads, attributeMarkdown.writes = readAttributeRow, writeAttributeMarkdown
}

func readAttributeRow(t *testing.T, fields map[string]string, source, markdown string) bool {
	t.Helper()
	if source == "corpus" {
		_, err := ParseWithBlockIDs(markdown, counterBlockIDs())
		if err != nil {
			fields["refusal"] = err.Error()
		}
		return err != nil
	}
	for _, mode := range []struct {
		name string
		mode DisplayMode
	}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
		tree := ReadForDisplay(markdown, mode.mode)
		fields[mode.name+".display_json"] = attributeJSON(t, tree.toDisplayJSON())
		recordAttributeTree(t, fields, mode.name+".", tree)
	}
	return true
}

func writeAttributeMarkdown(t *testing.T, fields map[string]string, prefix string, tree *Node) {
	t.Helper()
	markdown, _, _, err := RenderWithLayout(tree)
	switch {
	case err == nil:
		fields[prefix+"markdown"] = markdown
	case prefix == "":
		t.Fatalf("render markdown: %v", err)
	default:
		fields[prefix+"markdown_error"] = err.Error()
	}
}
