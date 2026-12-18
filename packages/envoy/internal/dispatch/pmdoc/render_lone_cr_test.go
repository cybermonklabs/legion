package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// storedTreeReaders are the readers of stored text that answer a tree (loneCRReaders). Each mints
// its block ids without setting the process's generator, so a test reading through them runs
// beside the others.
var storedTreeReaders = []struct {
	name string
	read func(markdown string) (*Node, error)
}{
	{"Parse", Parse},
	{"ParseRendering", ParseRendering},
	{"ParseRenderingWithBlockIDs", func(markdown string) (*Node, error) {
		return ParseRenderingWithBlockIDs(markdown, counterBlockIDs())
	}},
	{"ParseWithSourceStarts", func(markdown string) (*Node, error) {
		tree, _, err := ParseWithSourceStarts(markdown)
		return tree, err
	}},
}

// A code block's language holding a line ending - a lone CR, a line feed or a CR LF - is written
// with each ending as its character reference (spelledLanguage), so the rendering holds no lone CR,
// keeps its blocks, and a document's reads (ParseRendering, ParseRenderingWithBlockIDs) read the
// language back as written, the code as it was. Parse and ParseWithSourceStarts, which keep
// goldmark's reading of a language, refuse it, as they refuse every language a decode changes.
// BaseBytes, the release before's bytes, still moves the lines after the language's first line
// ending into the code, behind the prefix of the list item the block stands in, and as the whole
// code where the block holds none, and every reader of stored text reads that as the language's
// first line with the rest as the code's first lines.
func TestRenderWritesACodeLanguagesLineEndingsAsReferences(t *testing.T) {
	t.Parallel()
	containers := []struct {
		name string
		doc  func(block *Node) *Node
	}{
		{"the top level", func(block *Node) *Node { return &Node{Type: "doc", Children: []*Node{block}} }},
		{"a list item", func(block *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{
				{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}}},
				block,
			}}}}}}
		}},
	}
	codes := []struct {
		name     string
		children func() []*Node
		text     string
		moved    string
	}{
		{"code", func() []*Node { return []*Node{{Type: "text", Text: "body"}} }, "body", "o\nbody"},
		{"an empty text", func() []*Node { return []*Node{{Type: "text", Text: ""}} }, "", "o"},
		{"no text", func() []*Node { return nil }, "", "o"},
	}
	// codeBlockOf is the one code block back holds, with its language and its code.
	codeBlockOf := func(back *Node) (language, text string) {
		Walk(back, func(node *Node) bool {
			if node.Type == "code_block" {
				language, text = attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value(), TextContent(node)
				return false
			}
			return true
		})
		return language, text
	}
	for _, language := range []string{"g\ro", "g\no", "g\r\no"} {
		for _, code := range codes {
			for _, container := range containers {
				t.Run(fmt.Sprintf("%q with %s in %s", language, code.name, container.name), func(t *testing.T) {
					t.Parallel()
					doc := container.doc(&Node{
						Type:     "code_block",
						Attrs:    Attrs{Core: CodeBlockAttrs{Language: Some(language)}},
						Children: code.children(),
					})
					markdown := mustRender(t, doc)
					if holdsLoneCR(markdown) {
						t.Errorf("Render() = %q, which holds a raw lone CR", markdown)
					}
					for _, reader := range storedTreeReaders {
						back, err := reader.read(markdown)
						if reader.name == "Parse" || reader.name == "ParseWithSourceStarts" {
							if !errors.Is(err, ErrSchema) {
								t.Errorf("%s(%q) = %v, want the refusal of a language a decode changes", reader.name, markdown, err)
							}
							continue
						}
						if err != nil {
							t.Errorf("%s(%q): %v", reader.name, markdown, err)
							continue
						}
						if got, want := blockKindsOf(back), blockKindsOf(doc); got != want {
							t.Errorf("%s(%q) reads blocks %s, want %s", reader.name, markdown, got, want)
							continue
						}
						if got, text := codeBlockOf(back); got != language || text != code.text {
							t.Errorf("%s(%q) reads a code block of language %q with code %q, want language %q with code %q",
								reader.name, markdown, got, text, language, code.text)
						}
					}
					base, err := BaseBytes(doc)
					if err != nil {
						t.Fatalf("BaseBytes() = %v", err)
					}
					if holdsLoneCR(base) {
						t.Errorf("BaseBytes() = %q, which holds a raw lone CR", base)
					}
					for _, reader := range storedTreeReaders {
						back, err := reader.read(base)
						if err != nil {
							t.Errorf("%s(%q): %v", reader.name, base, err)
							continue
						}
						if got, want := blockKindsOf(back), blockKindsOf(doc); got != want {
							t.Errorf("%s(%q) reads blocks %s, want %s", reader.name, base, got, want)
							continue
						}
						if got, text := codeBlockOf(back); got != "g" || text != code.moved {
							t.Errorf("%s(%q) reads a code block of language %q with code %q, want language %q with code %q",
								reader.name, base, got, text, "g", code.moved)
						}
					}
				})
			}
		}
	}
}

// A link's or an image's title is written quoted, with each lone CR it holds as its character
// reference, which every reader of stored text decodes to the CR the title holds: written raw, the
// CR would end the title's line, and the title would read back with a line feed in its place.
func TestRenderWritesATitlesLoneCRAsItsReference(t *testing.T) {
	t.Parallel()
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	link := func(title string) *Node {
		return paragraph(&Node{Type: "text", Text: "label", Marks: []Mark{
			{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test"), Title: Some(title)}}},
		}}, &Node{Type: "text", Text: " after"})
	}
	image := func(title string) *Node {
		return paragraph(&Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://x.test/i.png"), Alt: Some("alt"), Title: Some(title)}}},
			&Node{Type: "text", Text: " after"})
	}
	// titles is each title held in back: a link's from its mark, an image's from its attributes.
	titles := func(back *Node) (links, images []string) {
		Walk(back, func(node *Node) bool {
			if node.Type == "image" {
				images = append(images, attrsOf[ImageAttrs](node.Attrs.Core).Title.Value())
			}
			for _, mark := range node.Marks {
				if mark.Type == "link" {
					links = append(links, attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value())
				}
			}
			return true
		})
		return links, images
	}
	for _, title := range []string{"a\rb", "a\r"} {
		for _, row := range []struct {
			name                  string
			doc                   *Node
			wantLinks, wantImages []string
		}{
			{"a link", link(title), []string{title}, nil},
			{"an image", image(title), nil, []string{title}},
		} {
			t.Run(fmt.Sprintf("%s titled %q", row.name, title), func(t *testing.T) {
				t.Parallel()
				markdown := mustRender(t, row.doc)
				if !strings.Contains(markdown, "&#13;") || holdsLoneCR(markdown) {
					t.Errorf("Render() = %q, want the title's CR as &#13; and no raw lone CR", markdown)
				}
				for _, reader := range storedTreeReaders {
					back, err := reader.read(markdown)
					if err != nil {
						t.Errorf("%s(%q): %v", reader.name, markdown, err)
						continue
					}
					links, images := titles(back)
					if !slices.Equal(links, row.wantLinks) || !slices.Equal(images, row.wantImages) {
						t.Errorf("%s(%q) reads link titles %q and image titles %q, want %q and %q",
							reader.name, markdown, links, images, row.wantLinks, row.wantImages)
					}
				}
			})
		}
	}
}
