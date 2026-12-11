package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	// autolinkParagraph is a document holding one paragraph: the text `see ` and then the text node
	// the verb takes.
	autolinkParagraph = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"see "},%s]}]}`
	// autolinkTable is a document holding a one-column table: a header cell holding the text `h`,
	// and one body cell holding only the text node the verb takes.
	autolinkTable = `{"type":"doc","content":[{"type":"table","content":[` +
		`{"type":"table_header_row","content":[{"type":"table_header","attrs":{"colspan":1,"rowspan":1,"colwidth":null,"alignment":"none"},` +
		`"content":[{"type":"paragraph","content":[{"type":"text","text":"h"}]}]}]},` +
		`{"type":"table_row","content":[{"type":"table_cell","attrs":{"colspan":1,"rowspan":1,"colwidth":null,"alignment":"none"},` +
		`"content":[{"type":"paragraph","content":[%s]}]}]}]}]}`
)

// A link whose text is its own address is written so that both readers read it back as that link,
// and each writer writes each reader's reading with the bytes it first wrote. The addresses are
// `https://x.y/a\` (a backslash at its end), `https://x.y/a\b` (a backslash before a letter),
// `https://x.y/a\\b` (two backslashes before a letter), `https://x.y/a\*b` (a backslash before
// ASCII punctuation) and the control `https://x.y/a`, each in a paragraph after the text `see ` and
// alone in a one-column table's body cell; one more row is `https://x.y/a|b` alone in that cell,
// whose pipe ends the cell where it is written bare. CommonMark reads no escape inside an autolink
// `<…>`, so a writer that escapes a backslash there writes another address. The writers are the
// live Proof editor (gen.ts's `serialize`, its getMarkdown), the headless engine
// (`serialize-headless`) and Go's Render; the readers are the browser editor's engine and Go's
// Parse. A writer writes each reader's reading as it wrote the tree: Go with Render, the browser
// writers through the reading's JSON.
//
// Each row is named `autolink-backslash: <context> <address>`, the context `paragraph` or `table`
// and the address as above. The engine's reading of Go's writing of each row is asked as a
// `named-markdown` question under that name, which packages/proof-editor's
// src/tests/autolink-backslash.test.ts builds as well to find Go's writing of the row in
// testdata/engine-answers.json, so the names stay exactly so.
//
// The byte controls pin the bytes each writer writes for links that a change to the autolink's
// writing must leave as they are: a link with a title, one whose text is not its address, an
// autolink inside strong, an email autolink, addresses holding a space, a `<` or a `>`, and an
// address whose scheme holds a digit. The pipe row's bytes are pinned for a writer only where that
// writing reads back.
//
// Two self-test rows hold the assertions to what they must reject: the read-back assertion
// rejects each reader's reading of `<https://x.y/a\\>` for the address `https://x.y/a\`, and the
// fixed-point assertion rejects a second writing one byte off the first.
func TestRenderAutolinkBackslash(t *testing.T) {
	t.Parallel()
	var rows []autolinkRow
	for _, context := range []struct{ name, template string }{{"paragraph", autolinkParagraph}, {"table", autolinkTable}} {
		for _, address := range []string{`https://x.y/a\`, `https://x.y/a\b`, `https://x.y/a\\b`, `https://x.y/a\*b`, "https://x.y/a"} {
			rows = append(rows, autolinkRow{
				name:     "autolink-backslash: " + context.name + " " + address,
				template: context.template,
				link:     autolinkLink{text: address, href: address},
			})
		}
	}
	// The browser writers write the pipe row as `| <https://x.y/a|b> |`, which reads as two cells,
	// so only Go's writing of it is pinned.
	rows = append(rows, autolinkRow{
		name:     "autolink-backslash: table https://x.y/a|b",
		template: autolinkTable,
		link:     autolinkLink{text: "https://x.y/a|b", href: "https://x.y/a|b"},
		writes:   [3]string{"", "", "| h |\n| --- |\n| [https://x.y/a\\|b](https://x.y/a\\|b) |\n"},
	})
	controls := []autolinkRow{
		{
			name:     "a link with a title",
			template: autolinkParagraph,
			link:     autolinkLink{text: "https://x.y/a", href: "https://x.y/a", title: "t"},
			writes: [3]string{
				"see [https://x.y/a](https://x.y/a \"t\")\n",
				"see [https://x.y/a](https://x.y/a \"t\")\n",
				"see [https://x.y/a](https://x.y/a \"t\")\n",
			},
		},
		{
			name:     "a link whose text is not its address",
			template: autolinkParagraph,
			link:     autolinkLink{text: "x", href: "https://x.y/a"},
			writes:   [3]string{"see [x](https://x.y/a)\n", "see [x](https://x.y/a)\n", "see [x](https://x.y/a)\n"},
		},
		{
			name:     "an autolink inside strong",
			template: autolinkParagraph,
			link:     autolinkLink{text: "https://x.y/a", href: "https://x.y/a", strong: true},
			writes: [3]string{
				"see [**https://x.y/a**](https://x.y/a)\n",
				"see [**https://x.y/a**](https://x.y/a)\n",
				"see **https://x.y/a**\n",
			},
		},
		{
			name:     "an email autolink",
			template: autolinkParagraph,
			link:     autolinkLink{text: "a@x.y", href: "mailto:a@x.y"},
			writes:   [3]string{"see <a@x.y>\n", "see <a@x.y>\n", "see [a@x.y](mailto:a@x.y)\n"},
		},
		{
			name:     "an address holding a space",
			template: autolinkParagraph,
			link:     autolinkLink{text: "https://x.y/a b", href: "https://x.y/a b"},
			writes: [3]string{
				"see [https://x.y/a b](<https://x.y/a b>)\n",
				"see [https://x.y/a b](<https://x.y/a b>)\n",
				"see [https://x.y/a b](<https://x.y/a b>)\n",
			},
		},
		{
			name:     "an address holding <",
			template: autolinkParagraph,
			link:     autolinkLink{text: "https://x.y/a<b", href: "https://x.y/a<b"},
			writes: [3]string{
				"see [https://x.y/a\\<b](https://x.y/a<b)\n",
				"see [https://x.y/a\\<b](https://x.y/a<b)\n",
				"see [https://x.y/a<b](https://x.y/a<b)\n",
			},
		},
		{
			name:     "an address holding >",
			template: autolinkParagraph,
			link:     autolinkLink{text: "https://x.y/a>b", href: "https://x.y/a>b"},
			writes: [3]string{
				"see [https://x.y/a>b](https://x.y/a>b)\n",
				"see [https://x.y/a>b](https://x.y/a>b)\n",
				"see [https://x.y/a>b](https://x.y/a>b)\n",
			},
		},
		{
			name:     "an address whose scheme holds a digit",
			template: autolinkParagraph,
			link:     autolinkLink{text: "h2:abc", href: "h2:abc"},
			writes:   [3]string{"see [h2\\:abc](h2\\:abc)\n", "see [h2\\:abc](h2\\:abc)\n", "see [h2:abc](h2:abc)\n"},
		},
	}
	for index := range rows {
		rows[index].build(t)
	}
	for index := range controls {
		controls[index].build(t)
	}

	t.Run("self-test: the read-back assertion rejects a doubled backslash", func(t *testing.T) {
		tree := rows[0].tree
		if err := autolinkReadsBack(tree, tree); err != nil {
			t.Fatalf("the read-back assertion rejects %s's own tree: %v", rows[0].name, err)
		}
		doubled := `see <https://x.y/a\\>` + "\n"
		goReading, err := ParseWithBlockIDs(doubled, counterBlockIDs())
		if err != nil {
			t.Fatalf("Go does not read %q: %v", doubled, err)
		}
		for _, reading := range []struct {
			reader string
			tree   *Node
		}{{"the engine", engineReadings(t, []string{doubled})[0]}, {"Go", goReading}} {
			if reading.tree == nil {
				t.Errorf("%s does not read %q", reading.reader, doubled)
			} else if autolinkReadsBack(tree, reading.tree) == nil {
				t.Errorf("the read-back assertion takes %s's reading of %q, %s, for the link to %q", reading.reader, doubled, strings.Join(autolinkContent(reading.tree), ", "), rows[0].link.href)
			}
		}
	})
	t.Run("self-test: the fixed-point assertion rejects a writing one byte off", func(t *testing.T) {
		first := "see <https://x.y/a>\n"
		if err := autolinkWritesAgain(first, first); err != nil {
			t.Fatalf("the fixed-point assertion rejects %q written again as itself: %v", first, err)
		}
		second := []byte(first)
		second[len("see <https://x.y/")] = 'b'
		if autolinkWritesAgain(first, string(second)) == nil {
			t.Errorf("the fixed-point assertion takes %q for %q written again", second, first)
		}
	})

	trees := make([]*Node, 0, len(rows)+len(controls))
	docs := make([]string, 0, len(rows)+len(controls))
	names := make([]string, len(rows))
	for index, row := range rows {
		trees, docs, names[index] = append(trees, row.tree), append(docs, row.doc), row.name
	}
	for _, control := range controls {
		trees, docs = append(trees, control.tree), append(docs, control.doc)
	}
	// Each writer runs in a subtest of its own, so that while gen/engine-answers.sh records the
	// questions, a writer whose answers are not there yet skips alone and the others still ask
	// theirs.
	writers := []autolinkWriter{
		{
			name: "the live writer",
			write: func(t *testing.T, _ []*Node, docs []string) []string {
				t.Helper()
				return liveProofWritings(t, docs)
			},
			engineRead: func(t *testing.T, _, markdowns []string) []*Node {
				t.Helper()
				return engineReadings(t, markdowns)
			},
		},
		{
			name: "the headless writer",
			write: func(t *testing.T, _ []*Node, docs []string) []string {
				t.Helper()
				return headlessProofWritings(t, docs)
			},
			engineRead: func(t *testing.T, _, markdowns []string) []*Node {
				t.Helper()
				return engineReadings(t, markdowns)
			},
		},
		{
			name: "Go's Render",
			write: func(t *testing.T, trees []*Node, _ []string) []string {
				t.Helper()
				written := make([]string, len(trees))
				for index, tree := range trees {
					markdown, err := Render(tree)
					if err != nil {
						t.Fatalf("Go's Render does not write %s: %v", strings.Join(autolinkContent(tree), ", "), err)
					}
					written[index] = markdown
				}
				return written
			},
			engineRead: engineNamedReadings,
		},
	}
	readers := [2]string{"the engine", "Go"}
	for order, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			written := writer.write(t, trees, docs)
			firsts := written[:len(rows)]
			engine := writer.engineRead(t, names, firsts)
			// Each reader's reading of each row's writing, and the writer's writing of each reading
			// there is, asked in one batch.
			readings := make([][2]*Node, len(rows))
			refusals := make([][2]error, len(rows))
			var again []*Node
			var againDocs []string
			for index, first := range firsts {
				readings[index][0] = engine[index]
				readings[index][1], refusals[index][1] = ParseWithBlockIDs(first, counterBlockIDs())
				for _, reading := range readings[index] {
					if reading == nil {
						continue
					}
					encoded, err := reading.JSON()
					if err != nil {
						t.Fatalf("%s: the JSON of a reading of %q: %v", rows[index].name, first, err)
					}
					again, againDocs = append(again, reading), append(againDocs, string(encoded))
				}
			}
			seconds := writer.write(t, again, againDocs)
			for index, row := range rows {
				first := firsts[index]
				for reader, by := range readers {
					reading, refusal := readings[index][reader], refusals[index][reader]
					var second string
					if reading != nil {
						second, seconds = seconds[0], seconds[1:]
					}
					t.Run(row.name+"/read by "+by, func(t *testing.T) {
						if reading == nil {
							t.Fatalf("%s writes the row as %q, which %s does not read (%v)", writer.name, first, by, refusal)
						}
						if err := autolinkReadsBack(row.tree, reading); err != nil {
							t.Errorf("%s writes the row as %q, which %s does not read back as the row: %v", writer.name, first, by, err)
						}
						if err := autolinkWritesAgain(first, second); err != nil {
							t.Errorf("%s writes %s's reading of %q: %v", writer.name, by, first, err)
						}
					})
				}
				if pinned := row.writes[order]; pinned != "" {
					t.Run(row.name+"/bytes", func(t *testing.T) {
						if first != pinned {
							t.Errorf("%s writes the row as %q, want %q", writer.name, first, pinned)
						}
					})
				}
			}
			for index, control := range controls {
				t.Run("byte control: "+control.name, func(t *testing.T) {
					if got, pinned := written[len(rows)+index], control.writes[order]; got != pinned {
						t.Errorf("%s writes %s as %q, want %q", writer.name, strings.Join(autolinkContent(control.tree), ", "), got, pinned)
					}
				})
			}
		})
	}
}

// autolinkLink is the text node a row's template holds: text under a link to href, titled title
// where title is not nil, and in strong too where strong says so.
type autolinkLink struct {
	text, href string
	title      any
	strong     bool
}

// autolinkRow is a row of TestRenderAutolinkBackslash: its name, the document's JSON template, the
// link the template holds, and the markdown each writer is pinned to write for it, in the order of
// the test's writers (the live writer, the headless writer, Go's Render), "" pinning none. build
// fills tree and its JSON, doc, which the browser writers are asked to write.
type autolinkRow struct {
	name     string
	template string
	link     autolinkLink
	writes   [3]string
	tree     *Node
	doc      string
}

func (row *autolinkRow) build(t *testing.T) {
	t.Helper()
	marks := []map[string]any{}
	if row.link.strong {
		marks = append(marks, map[string]any{"type": "strong"})
	}
	marks = append(marks, map[string]any{"type": "link", "attrs": map[string]any{"href": row.link.href, "title": row.link.title}})
	text, err := json.Marshal(map[string]any{"type": "text", "text": row.link.text, "marks": marks})
	if err != nil {
		t.Fatalf("%s: the JSON of its text node: %v", row.name, err)
	}
	if row.tree, err = FromJSON(fmt.Appendf(nil, row.template, text)); err != nil {
		t.Fatalf("%s: FromJSON: %v", row.name, err)
	}
	encoded, err := row.tree.JSON()
	if err != nil {
		t.Fatalf("%s: the JSON of its tree: %v", row.name, err)
	}
	row.doc = string(encoded)
}

// autolinkWriter is a writer of TestRenderAutolinkBackslash. write writes each tree, docs holding
// each tree's JSON; engineRead is the engine's reading of each writing, names holding each row's
// name.
type autolinkWriter struct {
	name       string
	write      func(t *testing.T, trees []*Node, docs []string) []string
	engineRead func(t *testing.T, names, markdowns []string) []*Node
}

// autolinkReadsBack returns an error naming the first difference between tree's content and
// reading's, nil where there is none. The content is each node in document order (autolinkContent):
// each block as the types of the blocks from the document down to it, so a paragraph and a table
// cell's paragraph differ, and each inline node as its type, a text node's text, and each mark on
// it, a link with its href and title. Block ids and other attributes are not compared.
func autolinkReadsBack(tree, reading *Node) error {
	if reading == nil {
		return errors.New("there is no reading")
	}
	want, got := autolinkContent(tree), autolinkContent(reading)
	for index := range max(len(want), len(got)) {
		wanted, read := "nothing", "nothing"
		if index < len(want) {
			wanted = want[index]
		}
		if index < len(got) {
			read = got[index]
		}
		if wanted != read {
			return fmt.Errorf("the reading has %s where the tree has %s (the reading: %s; the tree: %s)", read, wanted, strings.Join(got, ", "), strings.Join(want, ", "))
		}
	}
	return nil
}

// autolinkContent is the content autolinkReadsBack compares, one entry for each node of doc in
// document order.
func autolinkContent(doc *Node) []string {
	var content []string
	var walk func(node *Node, path string)
	walk = func(node *Node, path string) {
		if !isInlineNodeType(node.Type) {
			if path != "" {
				path += " > "
			}
			path += node.Type
			content = append(content, "block "+path)
			for _, child := range node.Children {
				walk(child, path)
			}
			return
		}
		var entry strings.Builder
		entry.WriteString(node.Type)
		if node.Type == "text" {
			fmt.Fprintf(&entry, " %q", node.Text)
		}
		for _, mark := range node.Marks {
			if mark.Type != "link" {
				entry.WriteString(" " + mark.Type)
				continue
			}
			// A null title and an empty one both write a link with no title.
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			fmt.Fprintf(&entry, " linked to %q", link.Href.Value())
			if title := link.Title.Value(); title != "" {
				fmt.Fprintf(&entry, " titled %q", title)
			}
		}
		content = append(content, entry.String())
	}
	walk(doc, "")
	return content
}

// autolinkWritesAgain returns an error where second, a writer's writing of a reading of its first
// writing, is not first byte for byte, naming the first byte where they part.
func autolinkWritesAgain(first, second string) error {
	if first == second {
		return nil
	}
	at := 0
	for at < len(first) && at < len(second) && first[at] == second[at] {
		at++
	}
	return fmt.Errorf("it writes %q, which parts from its first writing %q at byte %d", second, first, at)
}
