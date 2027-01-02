package pmdoc

import (
	"encoding/json"
	"slices"
	"sort"
	"testing"
)

func TestTokenJSONTracksMarksButNotIdentityOrServerState(t *testing.T) {
	t.Parallel()
	base, err := Parse(":::ask{#decision urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n")
	if err != nil {
		t.Fatalf("parse base: %v", err)
	}
	baseToken, err := EncodeTokenJSON(base, nil)
	if err != nil {
		t.Fatalf("token base: %v", err)
	}

	identityOnly := cloneNode(base)
	identityOnly.Children[0].Attrs.BlockID = Some("moved-decision")
	identityToken, err := EncodeTokenJSON(identityOnly, nil)
	if err != nil {
		t.Fatalf("token identity: %v", err)
	}
	if string(identityToken) != string(baseToken) {
		t.Fatalf("identity changed token\nbase: %s\n got: %s", baseToken, identityToken)
	}

	serverState := cloneNode(base)
	serverState.Children[0].Attrs.Block["state"] = "answered"
	serverToken, err := EncodeTokenJSON(serverState, nil)
	if err != nil {
		t.Fatalf("token server state: %v", err)
	}
	if string(serverToken) != string(baseToken) {
		t.Fatalf("server state changed token\nbase: %s\n got: %s", baseToken, serverToken)
	}

	marked := cloneNode(base)
	text := marked.Children[0].Children[0].Children[0]
	text.Marks = []Mark{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("comment-1"), By: Some("user:alice")}}}}
	markedToken, err := EncodeTokenJSON(marked, nil)
	if err != nil {
		t.Fatalf("token marked: %v", err)
	}
	if string(markedToken) == string(baseToken) {
		t.Fatal("inline mark did not change token")
	}
}

func TestTokenJSONIsWhatEncodingJSONMakesOfTheRepresentation(t *testing.T) {
	t.Parallel()
	parsed, err := Parse("---\ntitle: <T&C>\n---\n\n# Heading \"quoted\" & <b>\n\n" +
		":::ask{#decision urgency=\"high\" multiple=\"true\" state=\"answered\"}\nShip it?\n\n- Yes: now\n- No\n:::\n\n" +
		"| a | b |\n| :- | -: |\n| x \\| y | <i>z</i> |\n\n" +
		"3. third\n4. fourth\n   - nested `code`\n\n" +
		"```go\nfunc main() {}\n```\n\n" +
		"![alt](https://example.com/i.png \"title\") [link](https://example.com?a=1&b=2) **bold _both_** \u2028 snowman \u2603 tab\there\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	marked := cloneNode(parsed)
	var text *Node
	walk(marked, func(node *Node, _ []int, _, _ int) bool {
		if text == nil && node.Type == "text" {
			text = node
		}
		return true
	})
	text.Marks = append(text.Marks,
		Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("comment-2"), By: Some("user:bob")}, carried: carriedAttrs{"at": int64(7)}}},
		Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("comment-1"), By: Some("user:alice")}, carried: carriedAttrs{"weight": 1.5, "tags": []string{"a", "<b>"}}}},
	)
	for name, tree := range map[string]*Node{"a parsed document": parsed, "a document with marks": marked} {
		got, err := EncodeTokenJSON(tree, nil)
		if err != nil {
			t.Fatalf("%s: token: %v", name, err)
		}
		want, err := json.Marshal(tokenRepresentation(tree))
		if err != nil {
			t.Fatalf("%s: encode the representation: %v", name, err)
		}
		if string(got) != string(want) {
			t.Fatalf("%s: token encoding differs\n got: %s\nwant: %s", name, got, want)
		}
	}
}

type tokenRepresentationNode struct {
	Type    string                     `json:"type"`
	Attrs   map[string]any             `json:"attrs,omitempty"`
	Content []*tokenRepresentationNode `json:"content,omitempty"`
	Text    string                     `json:"text,omitempty"`
	Marks   []tokenMark                `json:"marks,omitempty"`
}

func tokenRepresentation(n *Node) *tokenRepresentationNode {
	out := &tokenRepresentationNode{Type: n.Type, Attrs: withoutNegativeZero(jsonSafeAttrs(tokenAttrs(n.Type, n.Attrs))).(map[string]any), Text: n.Text}
	for _, mark := range n.Marks {
		out.Marks = append(out.Marks, tokenMark{Type: mark.Type, Attrs: withoutNegativeZero(canonicalAttrs(mark.Attrs.asMap(mark.Type, false))).(map[string]any)})
	}
	sort.Slice(out.Marks, func(left, right int) bool {
		leftJSON, _ := json.Marshal(out.Marks[left])
		rightJSON, _ := json.Marshal(out.Marks[right])
		return string(leftJSON) < string(rightJSON)
	})
	for _, child := range n.Children {
		out.Content = append(out.Content, tokenRepresentation(child))
	}
	return out
}

func withoutNegativeZero(value any) any {
	switch v := value.(type) {
	case float64:
		if v == 0 {
			return 0.0
		}
	case []float64:
		out := slices.Clone(v)
		for index, number := range out {
			out[index] = withoutNegativeZero(number).(float64)
		}
		return out
	case []any:
		for index, item := range v {
			v[index] = withoutNegativeZero(item)
		}
	case map[string]any:
		for name, item := range v {
			v[name] = withoutNegativeZero(item)
		}
	}
	return value
}
