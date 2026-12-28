package pmdoc

import (
	"strings"
	"testing"
)

func inlineSummaries(doc *Node) string {
	if doc == nil {
		return "nothing"
	}
	var summaries []string
	Walk(doc, func(node *Node) bool {
		if len(node.Children) > 0 && isInlineNodeType(node.Children[0].Type) {
			summaries = append(summaries, inlineSummary(node))
		}
		return true
	})
	return strings.Join(summaries, " || ")
}

func TestAnEmailAutolinkIsAMailLinkInGoAndTheEngine(t *testing.T) {
	t.Parallel()
	rows := []string{
		"Mail a@b.test now.\n",
		"Mail <a@b.test> now.\n",
		"| h |\n| --- |\n| a@b.test |\n",
		"Mail *a@b.test* end\n",
		"Mail (a@b.test) end\n",
		"Mail A@B.TEST end\n",
		"Mail a.b-c+d@x-y.test. end\n",
	}
	docs := make([]*Node, len(rows))
	renderings := make([]string, len(rows))
	for index, markdown := range rows {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		docs[index] = doc
		renderings[index] = mustRender(t, doc)
	}
	readings := engineReadings(t, append(append([]string{}, rows...), renderings...))
	for index, markdown := range rows {
		doc, rendering := docs[index], renderings[index]
		if reading := readings[index]; reading == nil || !doc.Equal(reading) {
			t.Errorf("%q: Go reads %s, the engine %s", markdown, inlineSummaries(doc), inlineSummaries(reading))
		}
		var addresses []string
		Walk(doc, func(node *Node) bool {
			for _, mark := range node.Marks {
				if mark.Type != "link" {
					continue
				}
				addresses = append(addresses, node.Text)
				if href := attrsOf[LinkAttrs](mark.Attrs.Core).Href.Value(); href != "mailto:"+node.Text {
					t.Errorf("%q: the link on %q goes to %v, want %q", markdown, node.Text, href, "mailto:"+node.Text)
				}
			}
			return true
		})
		if len(addresses) == 0 {
			t.Errorf("%q: Go reads no link: %s", markdown, inlineSummaries(doc))
		}
		for _, address := range addresses {
			if want := "](mailto:" + address + ")"; !strings.Contains(rendering, want) {
				t.Errorf("%q: Render = %q, which does not link to %q", markdown, rendering, "mailto:"+address)
			}
		}
		back, err := Parse(rendering)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", rendering, err)
		}
		if !back.Equal(doc) {
			t.Errorf("%q: its rendering %q reads in Go as %s, not as %s", markdown, rendering, inlineSummaries(back), inlineSummaries(doc))
		}
		if reading := readings[len(rows)+index]; reading == nil || !reading.Equal(doc) {
			t.Errorf("%q: its rendering %q reads in the engine as %s, not as %s", markdown, rendering, inlineSummaries(reading), inlineSummaries(doc))
		}
	}
}

func TestEmailReadingsAgreeWithTheEngine(t *testing.T) {
	t.Parallel()
	markdowns := []string{
		"Mail mailto:a@b.test now.\n",
		"Mail xmpp:a@b.test now.\n",
		"x;a@b.test end\n",
		"www.a@b.test\n",
		"Mail a'b@c.test now.\n",
		"Mail a!b@c.test now.\n",
		"Mail a@b.test1 now.\n",
		"Mail a@b.test_ end\n",
		"Mail a@b end\n",
		"_a@b.test_\n",
		"a\\@b.test\n",
		"\"a@b.test\"\n",
		"a@-b.test\n",
		"\\<a@b.test>\n",
		"\\*a@b.test c\n",
		"\"a@b.test\" c\n",
		"éa@b.test c\n",
		"x&amp;a@b.test c\n",
		"see www\\.a@b.test\n",
		"x;mailto:a@b.test end\n",
		"x^a@b.test end\n",
		"x ^a@b.test end\n",
		"x_a@b.test end\n",
		"x _a@b.test end\n",
		"*a@b.test*\n",
		"x *a@b.test* y\n",
		"a~b~x@y.co\n",
		"~~a c~~x@y.co\n",
		"a\\_b@c.dd\\.@y.zz\n",
		"- a\\_b@c.dd\\.@y.zz\n",
		"> a\\_b@c.dd\\.@y.zz\n",
		"| a |\n| - |\n| a\\_b@c.dd\\.@y.zz |\n",
		"x /www.x.test.a_b@c.dd y\n",
	}
	docs := make([]*Node, len(markdowns))
	renderings := make([]string, len(markdowns))
	for index, markdown := range markdowns {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		docs[index] = doc
		renderings[index] = mustRender(t, doc)
	}
	readings := engineReadings(t, append(append([]string{}, markdowns...), renderings...))
	for index, markdown := range markdowns {
		doc, rendering := docs[index], renderings[index]
		if reading := readings[index]; reading == nil || !doc.Equal(reading) {
			t.Errorf("%q: Go reads %s, the engine %s", markdown, readingSummary(doc), readingSummary(reading))
		}
		if back, err := Parse(rendering); err != nil || !back.Equal(doc) {
			t.Errorf("%q is written %q, which Go reads back as %s (%v), not %s", markdown, rendering, readingSummary(back), err, readingSummary(doc))
		}
		if reading := readings[len(markdowns)+index]; reading == nil || !reading.Equal(doc) {
			t.Errorf("%q is written %q, which the engine reads back as %s, not %s", markdown, rendering, readingSummary(reading), readingSummary(doc))
		}
	}
}
