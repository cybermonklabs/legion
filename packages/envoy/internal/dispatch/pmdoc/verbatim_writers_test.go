package pmdoc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

var spliceWriterFields = map[string][]string{
	"doc": nil, "paragraph": {BlockIDAttr}, "heading": {"level", "id", BlockIDAttr},
	"blockquote": {BlockIDAttr}, "bullet_list": {"spread", BlockIDAttr},
	"ordered_list": {"order", "spread", BlockIDAttr}, "list_item": {"spread", "checked", "label", "listType", BlockIDAttr},
	"code_block": {"language", BlockIDAttr}, "hr": {BlockIDAttr}, "hardbreak": {"isInline"},
	"image": {"src", "alt", "title"}, "html": {"value", BlockIDAttr}, "text": nil,
	"table": {BlockIDAttr}, "table_header_row": {BlockIDAttr}, "table_row": {BlockIDAttr},
	"table_cell":          {"alignment", "colspan", "colwidth", "rowspan", BlockIDAttr},
	"table_header":        {"alignment", "colspan", "colwidth", "rowspan", BlockIDAttr},
	"footnote_definition": {"label", BlockIDAttr}, "footnote_reference": {"label"}, "frontmatter": {BlockIDAttr},
	"strong": {"marker"}, "emphasis": {"marker"}, "inlineCode": nil, "strike_through": nil, "link": {"href", "title"},
	"proofSuggestion": {"id", "kind", "by", "content", "status", "createdAt", "runId", "focusAreaId", "focusAreaName", "agentId", "proposalId", "provisional", "orchestrator", "debugAutoFixedQuotes", "debugAutoFixedQuotesReason"},
	"proofComment":    {"id", "by"}, "proofFlagged": {"id", "by"},
	"proofApproved": {"id", "by"}, "proofAuthored": {"id", "by"}, "dispatchAsk": {"id", "by"},
	"callout":     {BlockIDAttr, "kind", "title"},
	"ask":         {BlockIDAttr, "answer", "answered_at", "answered_by", "copied_from", "copied_from_document", "invalid", "multiple", "selected", "shaped", "state", "urgency"},
	"requirement": {BlockIDAttr, "about", "base", "kind", "removes", "supports", "under"},
	"plan_task":   {BlockIDAttr, "agent", "attests", "docs", "fixes_defect", "issue", "merges", "model", "needs", "owner", "parent", "pull_request", "role", "serves", "size", "skills", "steps", "workspace"},
	"check":       {BlockIDAttr, "base", "branches", "ci_check", "ci_repo", "job", "negative_control", "procedure", "program", "removes", "run", "runner", "selector", "serves", "statement", "subject", "surface", "time_limit", "when"},
	"decision":    {BlockIDAttr, "decided_by", "from_ask", "kept_by", "kept_text_sum", "replaced", "shaped", "uncertainty", "uncertainty_reason"},
	"reading":     {BlockIDAttr}, "plan_role": {BlockIDAttr, "model", "type"},
	"component":  {BlockIDAttr, "base", "joins", "kind", "name", "removes", "under"},
	"conclusion": {BlockIDAttr, "difference", "no_statement", "statement"},
}

func TestEveryVerbatimWriterIsFlagged(t *testing.T) {
	t.Parallel()
	var schema struct {
		Nodes []struct{ Name string } `json:"nodes"`
		Marks []struct{ Name string } `json:"marks"`
		Types []struct {
			Name       string         `json:"name"`
			Attributes map[string]any `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, node := range schema.Nodes {
		if _, held := spliceWriterFields[node.Name]; !held {
			t.Errorf("node %s has no verbatim-writer inventory row", node.Name)
		}
		for _, attr := range nodeAttrCodecs[node.Name].decls {
			if !slices.Contains(spliceWriterFields[node.Name], attr.name) {
				t.Errorf("node field %s.%s has no inventory row", node.Name, attr.name)
			}
		}
	}
	for _, mark := range schema.Marks {
		if _, held := spliceWriterFields[mark.Name]; !held {
			t.Errorf("mark %s has no verbatim-writer inventory row", mark.Name)
		}
		for _, attr := range markAttrCodecs[mark.Name].decls {
			if !slices.Contains(spliceWriterFields[mark.Name], attr.name) {
				t.Errorf("mark field %s.%s has no inventory row", mark.Name, attr.name)
			}
		}
	}
	for _, typed := range schema.Types {
		if _, held := spliceWriterFields[typed.Name]; !held {
			t.Errorf("typed block %s has no inventory row", typed.Name)
		}
		for name := range typed.Attributes {
			if !slices.Contains(spliceWriterFields[typed.Name], name) {
				t.Errorf("typed field %s.%s has no inventory row", typed.Name, name)
			}
		}
	}
	fields, rendered := 0, 0
	for owner, attributes := range spliceWriterFields {
		for _, attribute := range append([]string{""}, attributes...) {
			fields++
			planTaskString := owner == "plan_task" && (attribute == "role" || attribute == "agent" || attribute == "model" || attribute == "fixes_defect")
			values := []string{"\n~~~\n[x]: u\n- a", "~note", "`note", "`\n~~~", "~`", "https://example.com/probe"}
			if planTaskString {
				values = append(values, "", "plain-value", "\"&<>\r\n\t\\ café 中文")
			}
			for _, value := range values {
				block, ok := spliceWriterProbe(owner, attribute, value)
				if !ok {
					continue
				}
				flag := owner == "frontmatter" && attribute == "" || owner == "html" && attribute == "value" ||
					(owner == "code_block" && attribute == "language" || (owner == "image" || owner == "link") && attribute == "title") &&
						(strings.Contains(value, "\n") || strings.HasPrefix(value, "~") || strings.HasPrefix(value, "`")) ||
					owner == "inlineCode" && attribute == "" && strings.Contains(value, "\n")
				if flag && VerbatimTextCause(block, false) == "" {
					t.Errorf("%s.%s holding %q has no writer flag", owner, attribute, value)
				}
				if planTaskString && VerbatimTextCause(block, false) != "" {
					t.Errorf("escaped plan_task.%s holding %q is flagged as verbatim text", attribute, value)
				}
				doc := blocksAlone([]*Node{paragraph("intro"), block, paragraph("sentinel")})
				markdown, _, _, err := RenderWithLayout(doc)
				if err != nil {
					if planTaskString {
						t.Errorf("plan_task.%s holding valid string %q does not render: %v", attribute, value, err)
					}
					continue
				}
				rendered++
				whole, err := ParseRendering(markdown)
				if err != nil {
					if !flag {
						t.Errorf("unlisted verbatim writer %s.%s holding %q refuses: %v", owner, attribute, value, err)
					}
					continue
				}
				last := whole.Children[len(whole.Children)-1]
				if !flag && (last.Type != "paragraph" || TextContent(last) != "sentinel") {
					t.Errorf("unlisted verbatim writer %s.%s swallowed its follower", owner, attribute)
				}
				if planTaskString {
					if len(whole.Children) != 3 || whole.Children[1].Type != "plan_task" {
						t.Errorf("plan_task.%s holding %q changed its block boundaries", attribute, value)
					} else if got := whole.Children[1].Attrs.Block[attribute]; got != value {
						t.Errorf("plan_task.%s reads back as %#v, want %q", attribute, got, value)
					}
				}
			}
		}
	}
	t.Logf("writer inventory fields %d; rendered probes %d", fields, rendered)
}

func spliceWriterProbe(owner, attribute, value string) (*Node, bool) {
	inline := func(node *Node) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before "}, node, {Type: "text", Text: " after."}}}
	}
	var node, block *Node
	switch owner {
	case "doc":
		return nil, false
	case "text":
		node = &Node{Type: "text", Text: "probe"}
		block = inline(node)
	case "paragraph", "heading":
		node = paragraph("probe")
		if owner == "heading" {
			node.Type, node.Attrs.Core = "heading", HeadingAttrs{Level: Some(2.0)}
		}
		block = node
	case "blockquote":
		node = &Node{Type: owner, Children: []*Node{paragraph("probe")}}
		block = node
	case "bullet_list", "ordered_list", "list_item":
		item := listItem(false, paragraph("probe"))
		block = bulletList(false, item)
		node = block
		if owner == "ordered_list" {
			block.Type, block.Attrs.Core = owner, OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}
		} else if owner == "list_item" {
			node = item
		}
	case "code_block", "frontmatter":
		node = &Node{Type: owner, Children: []*Node{{Type: "text", Text: "probe"}}}
		block = node
	case "hr":
		node, block = &Node{Type: owner}, &Node{Type: owner}
		block = node
	case "image":
		node = &Node{Type: owner, Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("alt"), Title: Null[string]()}}}
		block = inline(node)
	case "html":
		node = spliceHTML("<span>")
		block = inline(node)
	case "hardbreak":
		node = &Node{Type: owner}
		block = inline(node)
	case "footnote_definition":
		node = footnoteDefinition("n", paragraph("note"))
		block = node
	case "footnote_reference":
		node = &Node{Type: owner, Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}}
		block = inline(node)
	case "table", "table_header_row", "table_row", "table_header", "table_cell":
		block = spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}, {1, 1}})
		node = block
		switch owner {
		case "table_header_row":
			node = block.Children[0]
		case "table_row":
			node = block.Children[1]
		case "table_header":
			node = block.Children[0].Children[0]
		case "table_cell":
			node = block.Children[1].Children[0]
		}
	default:
		if typ, ok := typedBlock(owner); ok {
			node = &Node{Type: owner, Attrs: Attrs{BlockID: Some("probe-block"), Block: defaultAttributes(typ)}, Children: []*Node{paragraph("probe")}}
			block = node
		} else if active.Load().marks[owner] {
			node = &Node{Type: "text", Text: "probe", Marks: []Mark{{Type: owner, Attrs: decodeMarkAttrs(owner, map[string]any{"id": "m1", "by": "user:probe", "href": "https://example.com", "title": nil}, false)}}}
			block = inline(node)
		} else {
			panic(fmt.Sprintf("inventory has no holder for %s", owner))
		}
	}
	switch {
	case attribute != "" && len(node.Marks) > 0:
		mark := &node.Marks[0]
		raw := mark.Attrs.asMap(mark.Type, false)
		raw[attribute] = value
		mark.Attrs = decodeMarkAttrs(mark.Type, raw, false)
	case attribute != "":
		raw := node.Attrs.asMap(node.Type, false)
		if raw == nil {
			raw = map[string]any{}
		}
		raw[attribute] = value
		node.Attrs = decodeNodeAttrs(node.Type, raw, false, false)
	case node.Type == "text":
		node.Text = value
	case node.Type == "code_block" || node.Type == "frontmatter":
		node.Children = []*Node{{Type: "text", Text: value}}
	default:
		return nil, false
	}
	return block, true
}
