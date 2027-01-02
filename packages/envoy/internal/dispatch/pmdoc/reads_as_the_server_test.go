package pmdoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoredDocumentsAreTheOnesTheEditorIsHeldTo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "reads-as-the-server.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rules map[string][][2]string
	if err := json.Unmarshal(data, &rules); err != nil {
		t.Fatal(err)
	}
	if len(rules) == 0 {
		t.Fatal("testdata/reads-as-the-server.json holds no rule")
	}
	for rule, rows := range rules {
		t.Run(rule, func(t *testing.T) {
			for _, row := range rows {
				markdown, want := row[0], "doc["+row[1]+"]"
				doc, err := ParseForWrite(markdown, nil)
				if err != nil {
					t.Errorf("%q is refused: %v", markdown, err)
					continue
				}
				if got := drawnForTheEditor(t, doc); got != want {
					t.Errorf("%q is stored as\n\t%s\nwant\n\t%s", markdown, got, want)
				}
			}
		})
	}
}

func drawnForTheEditor(t *testing.T, node *Node) string {
	t.Helper()
	switch node.Type {
	case "text":
		drawn := quotedForTheEditor(t, node.Text)
		for _, mark := range node.Marks {
			if mark.Type != "link" {
				continue
			}
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			drawn += "(" + link.Href.Value()
			if title := link.Title.Value(); title != "" {
				drawn += " " + quotedForTheEditor(t, title)
			}
			drawn += ")"
		}
		return drawn
	case "image":
		image := attrsOf[ImageAttrs](node.Attrs.Core)
		if link := image.Link.Value(); link != "" {
			return "image(" + image.Src.Value() + " " + link + ")"
		}
		return "image(" + image.Src.Value() + ")"
	case "html":
		return "html(" + quotedForTheEditor(t, attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()) + ")"
	}
	children := make([]string, len(node.Children))
	for index, child := range node.Children {
		children[index] = drawnForTheEditor(t, child)
	}
	drawn := node.Type + "[" + strings.Join(children, " ") + "]"
	if node.Type != "list_item" {
		return drawn
	}
	if done, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get(); task && done {
		drawn = "done " + drawn
	} else if task {
		drawn = "open " + drawn
	}
	if listSpread(node).Value() {
		drawn = "spaced " + drawn
	}
	return drawn
}

func quotedForTheEditor(t *testing.T, text string) string {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(out.String(), "\n")
}
