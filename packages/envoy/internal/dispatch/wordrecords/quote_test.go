package wordrecords

import (
	"strings"
	"testing"
)

func TestSplitQuoteKeepsThePersonsOwnLines(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, text, own, quoted string }{
		{"no quote", "  What is a store?\n", "  What is a store?\n", ""},
		{"quote then question", "> holds rows that a delete already removed\nWhat does that mean?", "What does that mean?", "holds rows that a delete already removed"},
		{"blocks", "> A previous paragraph.\n>\n> **Ship it.**\n\nWhy?\n", "Why?", "A previous paragraph.\n\n**Ship it.**"},
		{"words then quote", "One thing I cannot read:\n\n> which lane?\n\n", "One thing I cannot read:", "which lane?"},
		{"indent", "   > quoted\n    > typed", "    > typed", "quoted"},
		{"nested", ">> said before\n> > said too\nOK", "OK", "> said before\n> said too"},
		{"comparison", "5 > 3, so yes", "5 > 3, so yes", ""},
		{"quote alone", "> What is a store?\n\n", "", "What is a store?"},
	} {
		own, quoted := SplitQuote(c.text)
		if own != c.own || quoted != c.quoted {
			t.Errorf("%s: %q / %q, want %q / %q", c.name, own, quoted, c.own, c.quoted)
		}
	}
}

func TestTheInputGivesQuotedLinesAsThePartThePersonPointsTo(t *testing.T) {
	t.Parallel()
	agent := Text{Kind: "comment", Text: "The mirror holds rows that a delete already removed."}
	got := Input(agent, "", Text{Kind: "comment", Text: "> holds rows that a delete already removed\nWhat does that mean?"})
	want := "<agent_text kind=\"comment\">\nThe mirror holds rows that a delete already removed.\n</agent_text>\n\n<quoted_part>\nholds rows that a delete already removed\n</quoted_part>\n\n<person_text kind=\"comment\">\nWhat does that mean?\n</person_text>\n"
	if got != want {
		t.Errorf("input = %q, want %q", got, want)
	}
	anchored := Input(agent, "the mirror", Text{Kind: "comment", Text: "> a delete\n\nWhich delete?"})
	if !strings.Contains(anchored, "<quoted_part>\nthe mirror\n\na delete\n</quoted_part>") || !strings.Contains(anchored, "<person_text kind=\"comment\">\nWhich delete?\n</person_text>") {
		t.Errorf("anchor and quote composition = %q", anchored)
	}
}
