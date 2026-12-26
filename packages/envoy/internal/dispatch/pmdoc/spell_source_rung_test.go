package pmdoc

import "testing"

// A spelling stored within a room is taken back whole by an upload of its own bytes, and spelled
// again within that room it writes those bytes and loses nothing: each title stored at its
// references starts there, where it would start raw and a code span beside it would misread.
func TestAStoredSpellingWithinARoomIsTakenAndSpelledAgainAsStored(t *testing.T) {
	t.Parallel()
	var tree *Node
	for _, row := range manyCandidateTrees() {
		if row.name == "paragraph/7" {
			tree = row.tree
		}
	}
	EnsureBlockIDs(tree)
	room := firstChoiceSize(t, tree) - 1
	spelling, _, _ := spelledWith(t, tree, room)
	if !spelling.Fits {
		t.Fatalf("Spell() within %d bytes does not fit", room)
	}
	stored := spelling.Markdown
	requireReadsBack(t, stored, spelling.Tree)
	parsed, err := ParseForWrite(stored, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, _, _ := spelledWith(t, parsed, room)
	if len(again.Losses) != 0 {
		t.Fatalf("Spell(ParseForWrite(%q)) within %d bytes lost %v, want nothing", stored, room, again.Losses)
	}
	if again.Markdown != stored {
		t.Fatalf("Spell(ParseForWrite(%q)) within %d bytes writes %q, want the bytes uploaded", stored, room, again.Markdown)
	}
}

// writerRungRows are a block of each writer's node that markdown writes at a faithful rung past
// its first choice: stored is its markdown, first its spelling from first choice.
var writerRungRows = []struct{ name, stored, first string }{
	{"a link title written with its references", "[x](https://u.test \"a&#10;b\")\n", "[x](https://u.test \"a\nb\")\n"},
	{"an image title written with its references", "![x](i.png \"a&#10;b\")\n", "![x](i.png \"a\nb\")\n"},
	{"a linked image's link title written with its references", "[![x](i.png)](https://u.test \"a&#10;b\")\n", "[![x](i.png)](https://u.test \"a\nb\")\n"},
	{"a code span behind the short delimiter before a raw title", "` &\n`` ` [x](https://u.test \"a\nb\")\n", "` &\n`` ` [x](https://u.test \"a&#10;b\")\n"},
	{"a code span behind the short delimiter", "a `x``y` b\n", "a ```x``y``` b\n"},
	{"a heading's code span written setext", "h ```a``b```\n---\n", "## h ```a``b```\n"},
}

// Each writer's node that markdown writes at a faithful rung past its first choice is spelled
// again at that rung: an upload of those bytes stores them as they stand. The same tree at its
// first choices (AtFirstChoices), as a room's edit holds it, is spelled from its first choice and
// writes first: a title raw where its lines read on, and a title after a code span whose first
// choice opens a fence at the paragraph's start stepped to its references with that code span.
// The copy is the same tree, and the parse it was copied from keeps its rungs.
func TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites(t *testing.T) {
	t.Parallel()
	for _, row := range writerRungRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := ParseForWrite(row.stored, nil)
			if err != nil {
				t.Fatal(err)
			}
			if spelling := spelledLossless(t, parsed); spelling.Markdown != row.stored {
				t.Fatalf("Spell(ParseForWrite(%q)) writes %q, want the bytes uploaded", row.stored, spelling.Markdown)
			}
			atFirst := AtFirstChoices(parsed)
			if !atFirst.EqualWithBlockIDs(parsed) {
				t.Fatalf("AtFirstChoices(ParseForWrite(%q)) is another tree", row.stored)
			}
			if spelling := spelledLossless(t, atFirst); spelling.Markdown != row.first {
				t.Fatalf("Spell() of ParseForWrite(%q)'s tree from its first choice writes %q, want %q", row.stored, spelling.Markdown, row.first)
			}
			if spelling := spelledLossless(t, parsed); spelling.Markdown != row.stored {
				t.Fatalf("Spell(ParseForWrite(%q)) after its copy at its first choices writes %q, want the bytes uploaded", row.stored, spelling.Markdown)
			}
		})
	}
}

// Nodes of one block holding the same title or code span text take one rung (spellRungs), so where
// their markdown writes them at two, both are spelled from their first choice, and where it writes
// them at one, both keep it.
func TestNodesOfOneTextInABlockTakeOneRung(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, uploaded, stored string }{
		{"two code spans at two rungs", "a `x``y` b ```x``y``` c\n", "a ```x``y``` b ```x``y``` c\n"},
		{"two code spans at one rung", "a `x``y` b `x``y` c\n", "a `x``y` b `x``y` c\n"},
		{"two titles at two rungs", "[a](u \"p&#10;q\") [b](u \"p\nq\")\n", "[a](u \"p\nq\") [b](u \"p\nq\")\n"},
		{"two titles at one rung", "[a](u \"p&#10;q\") [b](u \"p&#10;q\")\n", "[a](u \"p&#10;q\") [b](u \"p&#10;q\")\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := ParseForWrite(row.uploaded, nil)
			if err != nil {
				t.Fatal(err)
			}
			if spelling := spelledLossless(t, parsed); spelling.Markdown != row.stored {
				t.Fatalf("Spell(ParseForWrite(%q)) writes %q, want %q", row.uploaded, spelling.Markdown, row.stored)
			}
		})
	}
}

// A node a parse started at its own spelling that misreads there is read at its first choice next,
// and then steps on from it.
func TestASeededNodeThatMisreadsIsReadAtItsFirstChoiceNext(t *testing.T) {
	t.Parallel()
	parsed, err := ParseForWrite("a `x``y` b\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	b := newBlockSpeller(parsed.Children[0], true)
	n := b.nodes[0]
	for _, want := range []rung{rungDelimiter, rungAsWritten, rungDelimiter} {
		if n.rung() != want {
			t.Fatalf("the code span stands at %v, want %v", n.rung(), want)
		}
		b.stepNodes([]int{0})
	}
	if n.first != 0 {
		t.Fatalf("the code span starts at %d after its seeded rung misread, want its first choice", n.first)
	}
}

// spelledLossless is Spell of tree with no room, which must lose nothing.
func spelledLossless(t *testing.T, tree *Node) DocumentSpelling {
	t.Helper()
	spelling, _, _ := spelledWith(t, tree, 0)
	if len(spelling.Losses) != 0 {
		t.Fatalf("Spell() lost %v, want nothing", spelling.Losses)
	}
	return spelling
}

// Each reader takes the rung a node's own markdown writes it at, where the node's bytes there,
// delimiters and padding included, are exactly that rung's, and its first choice otherwise: a code
// span's fence, counted on its closer, against its first choice's and shortDelimiter's, and setext
// behind the first choice's in a level-one or level-two heading; a title holding a line feed at its
// references; and an image's two titles at their references only where both are written there.
func TestEachReaderReadsTheRungItsNodesMarkdownWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		want           sourceRungs
	}{
		{"a code span behind the short delimiter", "x `a``b` y\n", sourceRungs{code: rungDelimiter}},
		{"a code span behind its first choice", "x ```a``b``` y\n", sourceRungs{}},
		{"a code span padded where no rung pads it", "x ` a``b ` y\n", sourceRungs{}},
		{"a code span behind a fence no rung writes", "x ``a\nb`` y\n", sourceRungs{}},
		{"a code span opening after an escaped backtick", "\\``a``b`\n", sourceRungs{code: rungDelimiter}},
		{"a code span padded over two lines", "` &\n`` `\n", sourceRungs{code: rungDelimiter}},
		{"a code span closed alone on a quote's next line", "> x ``a`b```c\n> ``\n", sourceRungs{code: rungDelimiter}},
		{"a level-two heading written setext", "h ```a``b```\n---\n", sourceRungs{code: rungHeadingForm}},
		{"a level-two heading written setext with a longer underline", "h ```a``b```\n-----\n", sourceRungs{}},
		{"a level-two heading written setext in a quote", "> h ```a``b```\n> ---\n", sourceRungs{code: rungHeadingForm}},
		{"a level-one heading written setext behind the short delimiter", "h `a``b`\n===\n", sourceRungs{code: rungDelimiter}},
		{"a level-two heading written ATX", "## h ```a``b```\n", sourceRungs{}},
		{"a link title written with its references", "[x](https://u.test \"a&#10;b\")\n", sourceRungs{title: rungReferences}},
		{"a link title written raw", "[x](https://u.test \"a\nb\")\n", sourceRungs{}},
		{"a link title written with its references in another delimiter", "[x](https://u.test 'a&#10;b')\n", sourceRungs{}},
		{"a link title written with its references and a backslash no rung writes", "[x](https://u.test \"a&#10;\\b\")\n", sourceRungs{}},
		{"a link title holding a carriage return alone", "[x](https://u.test \"a&#13;b\")\n", sourceRungs{}},
		{"a code span in a link whose title is written with its references", "[`a``b`](https://u.test \"p&#10;q\")\n", sourceRungs{code: rungDelimiter, title: rungReferences}},
		{"an image title written with its references", "![x](i.png \"a&#10;b\")\n", sourceRungs{title: rungReferences}},
		{"a linked image's link title written with its references", "[![x](i.png)](https://u.test \"a&#10;b\")\n", sourceRungs{title: rungReferences}},
		{"a linked image's two titles written with their references", "[![x](i.png \"p&#10;q\")](https://u.test \"a&#10;b\")\n", sourceRungs{title: rungReferences}},
		{"a linked image's link title written raw", "[![x](i.png \"p&#10;q\")](https://u.test \"a\nb\")\n", sourceRungs{}},
		{"a linked image's image title written raw", "[![x](i.png \"p\nq\")](https://u.test \"a&#10;b\")\n", sourceRungs{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			var read *Node
			Walk(parsed, func(node *Node) bool {
				if read == nil && (node.Type == "image" || node.Type == "text" && len(node.Marks) > 0) {
					read = node
				}
				return read == nil
			})
			if read == nil {
				t.Fatalf("ParseForWrite(%q) holds no code span, link or image", row.markdown)
			}
			if read.source != row.want {
				t.Fatalf("ParseForWrite(%q) reads its %s at %+v, want %+v", row.markdown, read.Type, read.source, row.want)
			}
		})
	}
}
