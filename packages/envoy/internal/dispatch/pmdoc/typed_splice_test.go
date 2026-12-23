package pmdoc

import (
	"slices"
	"testing"
)

func TestSpliceKeepsAnAskItsReplacementDoesNotFit(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	r, err := FindQuote(doc, "Which one?", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := Parse("Which?\n\n```\ncode\n```\n")
	if err != nil {
		t.Fatal(err)
	}

	got, err := splice(doc, r, with)

	if err != nil {
		t.Fatalf("Splice() error = %v", err)
	}
	ask := got.Children[1]
	var children []string
	for _, child := range ask.Children {
		children = append(children, child.Type)
	}
	if ask.Type != "ask" || ask.ID() != "a1" || !slices.Equal(children, []string{"paragraph", "code_block"}) {
		t.Fatalf("Splice() second block = %s %v holding %v, want ask a1 holding the paragraph and the code block",
			ask.Type, ask.Attrs, children)
	}
}

func TestSpliceRewritesATypedBlockAReplacementOfItsTypeCovers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, quote, replacement, want string }{
		{name: "an ask's whole question",
			markdown:    "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n",
			quote:       "Which one?",
			replacement: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			want:        "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n"},
		{name: "a callout's only paragraph",
			markdown:    "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			quote:       "A note.",
			replacement: ":::callout{#c1 kind=\"warning\" title=\"\"}\nReworded.\n:::\n",
			want:        "Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"\"}\nReworded.\n:::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			r, err := FindQuote(doc, test.quote, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			with, err := Parse(test.replacement)
			if err != nil {
				t.Fatal(err)
			}

			got, err := splice(doc, r, with)

			if err != nil {
				t.Fatalf("Splice() error = %v", err)
			}
			if rendered, err := Render(got); err != nil || rendered != test.want {
				t.Fatalf("Splice() = %q (%v), want %q", rendered, err, test.want)
			}
		})
	}
}

func TestSpliceKeepsATypedBlockAReplacementOfItsTypeUnderAnotherIDLandsIn(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, quote, replacement, parent, id string }{
		{name: "an ask under another id",
			markdown:    "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n",
			quote:       "Which one?",
			replacement: ":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			parent:      "ask", id: "a1"},
		{name: "an ask under no id",
			markdown:    "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n",
			quote:       "Which one?",
			replacement: ":::ask{urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			parent:      "ask", id: "a1"},
		{name: "a callout under no id",
			markdown:    "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			quote:       "A note.",
			replacement: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			parent:      "callout", id: "c1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			r, err := FindQuote(doc, test.quote, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			with, err := Parse(test.replacement)
			if err != nil {
				t.Fatal(err)
			}

			got, err := splice(doc, r, with)

			if err != nil {
				t.Fatalf("Splice() error = %v", err)
			}
			block := got.Children[1]
			if block.Type != test.parent || block.ID() != test.id || len(block.Children) != 1 ||
				block.Children[0].Type != test.parent || block.Children[0].ID() == test.id {
				rendered, _ := Render(got)
				t.Fatalf("Splice() = %q, want %s %s holding the replacement %s under its own id", rendered, test.parent, test.id, test.parent)
			}
		})
	}
}
