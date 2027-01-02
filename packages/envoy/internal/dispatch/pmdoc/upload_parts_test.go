//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestADocumentReadsBackInTheFormThatItsTreeIsGiven(t *testing.T) {
	t.Parallel()
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 41))}
	docs := joinedCorpora(t, editor.mint)
	for _, corpus := range corpusMarkdown(t) {
		if doc, err := Parse(corpus.markdown); err == nil {
			docs = append(docs, doc)
		}
	}
	for seed := range uint64(400) {
		docs = append(docs, alignGenDrawLive(t, seed, alignGenCaps).live)
	}
	known, formed := 0, 0
	for index, doc := range docs {
		written, rendered := readWhole(t, fmt.Sprintf("document %d", index), doc)
		if !rendered || !written.Layout.Reading().Known() {
			continue
		}
		known++
		form, ok := readForm(asWritten(doc))
		if !ok {
			continue
		}
		formed++
		back, err := parseUnstamped(written.Markdown, readBackBudget())
		if err != nil {
			t.Fatalf("document %d: %v", index, err)
		}
		if len(form.Children) != len(doc.Children) {
			t.Errorf("document %d: its form holds %d blocks, the document %d", index, len(form.Children), len(doc.Children))
			continue
		}
		form.Children = writtenChildren(form)
		if got, want := withoutUntypedIDs(form), withoutUntypedIDs(back); treeText(got) != treeText(want) {
			t.Errorf("document %d reads back as\n%s\nand its form is\n%s", index, treeText(want), treeText(got))
		}
	}
	if known < 300 || 10*formed < 9*known {
		t.Errorf("%d documents read back as themselves and %d of them have a form; want at least 300, and nine in ten", known, formed)
	}
}

func treeText(node *Node) string {
	var out strings.Builder
	var write func(node *Node, indent string)
	write = func(node *Node, indent string) {
		fmt.Fprintf(&out, "%s%s %+v %q %+v\n", indent, node.Type, node.Attrs, node.Text, node.Marks)
		for _, child := range node.Children {
			write(child, indent+"  ")
		}
	}
	write(node, "")
	return out.String()
}

var uploadLines = []string{
	"", "- an item", "1. a step", "* another item", "  a line with two spaces", "    a line with four", "> a quote", "```", "~~~~", ":::", "::::",
	":::callout{#drawn-note kind=\"note\"}", "---", "***", "===", "# A heading", "| a | b |", "| --- | --- |", "[^drawn]: A definition.",
	"[link]: https://example.com/a", "A call[^1] and [link].", "<div>", "</div>", "<!-- a comment", "-->", "A sentence with `code` and **words**.", "\tA tab.", "\\",
}

func drawnUpload(random *rand.Rand, text string) (string, string) {
	lines := strings.Split(text, "\n")
	var names []string
	for range 1 + random.IntN(3) {
		at := random.IntN(len(lines))
		kind := []string{"insert", "between", "delete", "change", "cut", "swap", "copy"}[random.IntN(7)]
		names = append(names, kind)
		line := uploadLines[random.IntN(len(uploadLines))]
		switch kind {
		case "insert":
			lines = slices.Insert(lines, at, line)
		case "between":
			lines = slices.Insert(lines, at, "", line, "")
		case "delete":
			lines = slices.Delete(lines, at, min(len(lines), at+1+random.IntN(3)))
		case "change":
			lines[at] += " changed"
		case "cut":
			lines[at] = lines[at][random.IntN(len(lines[at])+1):]
		case "swap":
			other := random.IntN(len(lines))
			lines[at], lines[other] = lines[other], lines[at]
		case "copy":
			lines = slices.Insert(lines, random.IntN(len(lines)), lines[at])
		}
		if len(lines) == 0 {
			lines = []string{""}
		}
	}
	return strings.Join(lines, "\n"), strings.Join(names, ", ")
}

func footnotedCorpora(t *testing.T, plain []*Node, mint func() string) []*Node {
	t.Helper()
	var docs []*Node
	for _, corpus := range corpusMarkdown(t) {
		doc, err := Parse(corpus.markdown)
		if err != nil || len(FootnoteDefinitionLabels(doc)) == 0 {
			continue
		}
		for _, block := range cloneNode(plain[len(docs)%len(plain)]).Children {
			if block.Type != "frontmatter" {
				doc.Children = append(doc.Children, block)
			}
		}
		for _, block := range doc.Children {
			block.Attrs.BlockID = Some(mint())
		}
		docs = append(docs, doc)
	}
	return docs
}

func tabledCorpora(t *testing.T, plain []*Node, mint func() string) []*Node {
	t.Helper()
	var docs []*Node
	for index := 0; index < len(plain); index += 4 {
		rows := make([]string, 40)
		for row := range rows {
			rows[row] = fmt.Sprintf("| row %d of %d | `code` and **words** |", row, index)
		}
		table, err := Parse(uploadTable(rows...))
		if err != nil {
			t.Fatal(err)
		}
		doc := cloneNode(plain[index])
		doc.Children = slices.Insert(doc.Children, len(doc.Children)/2+1, table.Children[0])
		for _, block := range doc.Children {
			block.Attrs.BlockID = Some(mint())
		}
		docs = append(docs, doc)
	}
	return docs
}

func TestAnUploadReadByPartsIsTheUploadReadWhole(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 42))
	editor := &blockEditor{t: t, random: random}
	check := uploadCheck{t: t}
	sources := joinedCorpora(t, editor.mint)
	sources = slices.Concat(sources, footnotedCorpora(t, sources, editor.mint), tabledCorpora(t, sources, editor.mint))
	for index, source := range sources {
		before, rendered := readWhole(t, fmt.Sprintf("corpus %d", index), source)
		if !rendered {
			continue
		}
		for range drawnUploads {
			upload, kinds := drawnUpload(random, before.Markdown)
			check.upload(fmt.Sprintf("corpus %d, lines: %s", index, kinds), before, upload)
		}
		for range 3 {
			edited, kinds := editor.edit(before.Tree, 1+random.IntN(3))
			if upload, err := Render(edited); err == nil {
				check.upload(fmt.Sprintf("corpus %d, blocks: %v", index, kinds), before, upload)
			}
		}
	}
	for seed := range uint64(100 * drawnUploads) {
		drawn := alignGenDrawLive(t, seed, alignGenCaps)
		before, rendered := readWhole(t, fmt.Sprintf("seed %d", seed), drawn.live)
		if !rendered {
			continue
		}
		_, _, edits, upload := drawn.edit(t)
		check.upload(fmt.Sprintf("seed %d, %v", seed, edits), before, upload)
		for range drawnUploads {
			upload, kinds := drawnUpload(random, before.Markdown)
			check.upload(fmt.Sprintf("seed %d, lines: %s", seed, kinds), before, upload)
		}
	}
	t.Logf("%d uploads, %d refused, %d read by parts", check.uploads, check.refused, check.byParts)
	if check.uploads < 2000 || 5*check.byParts < check.uploads {
		t.Errorf("%d uploads were drawn and %d read by parts; want at least 2000, and a fifth", check.uploads, check.byParts)
	}
}

const drawnUploads = 2

type uploadCheck struct {
	t                         *testing.T
	uploads, refused, byParts int
}

func (c *uploadCheck) upload(name string, before *RenderedDocument, markdown string) {
	c.t.Helper()
	live := before.Tree
	held := treeText(live)
	wanted, stands, whole, err := ParseWritten(markdown, live)
	c.uploads++
	if err != nil {
		c.refused++
	}
	got, gotStands, parts, decided := before.ParseWrittenParts(markdown, live)
	if treeText(live) != held {
		c.t.Fatalf("%s: the upload changed the stored tree", name)
	}
	if !decided {
		return
	}
	c.byParts++
	fail := func(format string, args ...any) {
		c.t.Helper()
		c.t.Errorf("%s: %s\nstored:\n%s\nuploaded:\n%s", name, fmt.Sprintf(format, args...), before.Markdown, markdown)
	}
	if err != nil {
		fail("the whole text is refused with %v, and its parts are not", err)
		return
	}
	minted, same := mintedIDs(wanted, got, held, markdown)
	if !same {
		fail("the whole text makes\n%s\nand its parts\n%s", treeText(wanted), treeText(got))
		return
	}
	if text := minted.Replace(whole.Markdown); text != parts.Markdown || !slices.Equal(whole.written.Layout.ends, parts.written.Layout.ends) {
		fail("the whole text is stored as\n%s\nand its parts as\n%s", text, parts.Markdown)
	}
	if whole.reading != parts.reading {
		fail("the whole text counts %+v, its parts %+v", whole.reading, parts.reading)
	}
	if want, got := withoutUntypedIDs(whole.Tree), withoutUntypedIDs(parts.Tree); minted.Replace(treeText(want)) != treeText(got) {
		fail("the stored text reads back as\n%s\nand by parts as\n%s", treeText(want), treeText(got))
	}
	if want, got := standsAt(stands, wanted), standsAt(gotStands, got); !maps.Equal(want, got) {
		fail("the blocks that stand in for stored ones are\n%v\nand by parts\n%v", want, got)
	}
	c.sharesNoNode(name, live, got, parts.Tree)
}

func (c *uploadCheck) sharesNoNode(name string, live, made, back *Node) {
	c.t.Helper()
	held := map[*Node]bool{}
	for _, tree := range []*Node{live, made, back} {
		own := map[*Node]bool{}
		Walk(tree, func(node *Node) bool {
			if held[node] || own[node] {
				c.t.Fatalf("%s: a %s stands in two places", name, node.Type)
			}
			own[node] = true
			return true
		})
		maps.Copy(held, own)
	}
}

func mintedIDs(want, got *Node, held, markdown string) (*strings.Replacer, bool) {
	var pairs []string
	same := true
	var pair func(want, got *Node)
	pair = func(want, got *Node) {
		if want.Type != got.Type || len(want.Children) != len(got.Children) {
			same = false
			return
		}
		if id, other := want.ID(), got.ID(); id != other {
			if strings.Contains(held, id) || strings.Contains(markdown, id) || id == "" || other == "" {
				same = false
				return
			}
			pairs = append(pairs, id, other)
		}
		for index := range want.Children {
			pair(want.Children[index], got.Children[index])
		}
	}
	pair(want, got)
	minted := strings.NewReplacer(pairs...)
	if !same {
		return minted, false
	}
	return minted, minted.Replace(treeText(want)) == treeText(got)
}

func standsAt(stands *StandIns, doc *Node) map[*Node]string {
	paths := map[*Node]string{}
	var walk func(node *Node, path string)
	walk = func(node *Node, path string) {
		for index, child := range blockChildren(node) {
			paths[child] = blockPathKey(path, index)
			walk(child, paths[child])
		}
	}
	walk(doc, "")
	at := map[*Node]string{}
	for held, stand := range stands.blocks {
		at[held] = paths[stand]
	}
	for held := range stands.unread {
		at[held] += " unread"
	}
	return at
}
