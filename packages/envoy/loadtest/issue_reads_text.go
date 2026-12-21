package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The issue-read run's documents hold synthetic text of the sizes and the block structure of
// production's (the architect's decision on the copy's bytes, in the contract of the run's tools):
// the capture records each served Markdown version's top-level blocks, each its type as the
// document schema names it, its byte length and, for a table or a list, its rows
// (documentStructure), and never the text; the writes make text of that structure whose stored
// rendering is the recorded size exactly (structuredMarkdown).

// documentStructure is markdown's top-level blocks: each its node type, the bytes of markdown
// from its start to the next block's (the last to the end), and a table's rows or a list's items.
func documentStructure(markdown string) ([]writesBlock, error) {
	doc, starts, err := pmdoc.ParseWithSourceStarts(markdown)
	if err != nil {
		return nil, err
	}
	blocks := make([]writesBlock, 0, len(doc.Children))
	for index, child := range doc.Children {
		start := starts[index]
		if start < 0 {
			continue
		}
		end := len(markdown)
		for next := index + 1; next < len(starts); next++ {
			if starts[next] >= 0 {
				end = starts[next]
				break
			}
		}
		block := writesBlock{Type: child.Type, Bytes: end - start}
		switch child.Type {
		case "table", "bullet_list", "ordered_list":
			block.Rows = len(child.Children)
		}
		blocks = append(blocks, block)
	}
	return blocks, nil
}

// textBlock is one block of structuredMarkdown being sized: its type and rows, the attributes of
// a typed block (its id and, for a serving block, what it serves), and the length of its filler.
type textBlock struct {
	writesBlock
	attrs  string
	filler int
}

// askOffer is what an ask block offers (textBlock.markdown): Options options, Option 1 to Option
// n (none, a free-text ask, for 0); whether more than one may be chosen; and its urgency, one of
// the ask block's (low, med, high, blocking).
type askOffer struct {
	Options  int
	Multiple bool
	Urgency  string
}

// blockOverhead is about how many bytes of a block of the type its syntax takes beside its
// filler, the first guess structuredMarkdown then corrects against the rendering. An ask block's
// is its own markdown less its one byte of filler: its attributes, its question mark and each
// option it offers (askOffer), so many that a guess that left them out took more from the
// document's largest block than it holds (PRJQ-1's doc-6 in rehearsal 10: 22 ask blocks of two to
// eight options each, its largest block 930 bytes).
func blockOverhead(b textBlock) int {
	switch b.Type {
	case "heading":
		return 3
	case "bullet_list", "ordered_list":
		return 3 * max(b.Rows, 1)
	case "table":
		return 8 * max(b.Rows, 2)
	case "code_block":
		return 8
	case "blockquote":
		return 2
	case "hr":
		return 3
	case "paragraph":
		return 0
	case "ask":
		probe := b
		probe.filler = 1
		return len(probe.markdown(newFillerWords("ask-overhead"))) - 1
	default:
		return 8 + len(b.Type) + len(b.attrs)
	}
}

// typedBlockTypes are the typed blocks structuredMarkdown writes as such, each of the form
// :::type{attrs}, content and a closing :::; any other type it does not know it writes as a
// paragraph of its size.
var typedBlockTypes = map[string]bool{
	"requirement": true, "check": true, "plan_task": true, "decision": true, "ask": true, "callout": true,
}

// textBlocks are the blocks of one text; render is their markdown, each filler drawn from words.
type textBlocks []textBlock

func (blocks textBlocks) render(words *fillerWords) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		parts = append(parts, b.markdown(words))
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func (b textBlock) markdown(words *fillerWords) string {
	switch b.Type {
	case "heading":
		return "## " + words.text(max(b.filler, 1))
	case "bullet_list", "ordered_list":
		rows := max(b.Rows, 1)
		lines := make([]string, rows)
		for index := range lines {
			marker := "- "
			if b.Type == "ordered_list" {
				marker = strconv.Itoa(index+1) + ". "
			}
			lines[index] = marker + words.text(max(share(b.filler, rows, index), 1))
		}
		return strings.Join(lines, "\n")
	case "table":
		rows := max(b.Rows, 2)
		lines := []string{"| " + words.text(max(share(b.filler, rows, 0), 1)) + " |", "| --- |"}
		for index := 1; index < rows; index++ {
			lines = append(lines, "| "+words.text(max(share(b.filler, rows, index), 1))+" |")
		}
		return strings.Join(lines, "\n")
	case "code_block":
		return "```\n" + words.text(max(b.filler, 1)) + "\n```"
	case "blockquote":
		return "> " + words.text(max(b.filler, 1))
	case "hr":
		return "---"
	}
	if typedBlockTypes[b.Type] {
		if b.Type == "ask" {
			// b.Ask, where askOptioned set it, is what the block offers; else two options, one
			// chosen, of low urgency.
			offer := askOffer{Urgency: "low"}
			var options []string
			if b.Ask == nil {
				options = []string{"- Yes: " + words.text(4), "- No: " + words.text(4)}
			} else {
				offer = *b.Ask
				for n := range offer.Options {
					options = append(options, "- Option "+strconv.Itoa(n+1)+": "+words.text(4))
				}
			}
			body := words.text(max(b.filler, 1)) + "?"
			if len(options) > 0 {
				body += "\n\n" + strings.Join(options, "\n")
			}
			return ":::ask{" + b.attrs + ` multiple="` + strconv.FormatBool(offer.Multiple) + `" urgency="` + offer.Urgency + `"}` + "\n" +
				body + "\n:::"
		}
		return ":::" + b.Type + "{" + b.attrs + "}\n" + words.text(max(b.filler, 1)) + "\n:::"
	}
	return words.text(max(b.filler, 1))
}

// share is the index'th of rows shares of total.
func share(total, rows, index int) int {
	part := total / rows
	if index < total%rows {
		part++
	}
	return part
}

// fillerWords is a source of plain words, letters alone, so no character of them is markdown
// syntax: the same seed gives the same words.
type fillerWords struct {
	random *rand.Rand
}

func newFillerWords(seed string) *fillerWords {
	h := fnv.New64a()
	_, _ = h.Write([]byte(seed))
	return &fillerWords{random: rand.New(rand.NewPCG(h.Sum64(), 7))}
}

// text is n bytes of words: lower-case letters in words of 2 to 9, single spaces between them,
// never a space at either end.
func (w *fillerWords) text(n int) string {
	var out strings.Builder
	out.Grow(n)
	for out.Len() < n {
		if out.Len() > 0 {
			if n-out.Len() < 2 {
				out.WriteByte('a')
				continue
			}
			out.WriteByte(' ')
		}
		word := 2 + w.random.IntN(8)
		for range min(word, n-out.Len()) {
			out.WriteByte(byte('a' + w.random.IntN(26)))
		}
	}
	return out.String()
}

// textAttrs is what structuredMarkdown gives each typed block beside its type: its attributes (its
// id and, for a block a coverage write makes serve a requirement, what it serves), and the byte
// length of its words where they have a length of their own (a requirement's, the size of its text
// in production's coverage answer), else 0, its words then sized with the rest.
type textAttrs func(index int, block writesBlock) (attrs string, words int)

// structuredMarkdown is markdown of blocks, in their order and of their types and rows, whose
// rendering as a replacement stores it (docs.ReplacementRendering, which an upload of a document
// stores) is bytes long exactly: each block's filler starts at its recorded size less its
// syntax's and what the rendering adds to it (renderingAdds), or is the length attrs gives its
// words, and the difference the rendering leaves is taken from or given to the largest block whose
// words have no length of their own (the largest of all where every block's have), until the
// rendering's size is bytes. A block's filler is its text as a coverage answer reads it (api's
// blockWords: plain words, single spaces, no URL), so a requirement given a length has a text of
// that many bytes. It answers that rendering, which is the text the version then holds. seed
// makes the words, so two calls of one seed answer one text; attrs names each typed block's
// attributes. An empty structure is one paragraph of the size, and an empty document of no bytes
// the empty text.
func structuredMarkdown(seed string, bytes int, blocks []writesBlock, attrs textAttrs) (string, error) {
	if len(blocks) == 0 {
		if bytes == 0 {
			return "", nil
		}
		blocks = []writesBlock{{Type: "paragraph", Bytes: bytes}}
	}
	sized := make(textBlocks, len(blocks))
	largest, free := 0, -1
	for index, block := range blocks {
		sized[index] = textBlock{writesBlock: block}
		words := 0
		if typedBlockTypes[block.Type] {
			sized[index].attrs, words = attrs(index, block)
		}
		added, err := renderingAdds(sized[index])
		if err != nil {
			return "", err
		}
		sized[index].filler = max(block.Bytes-2-blockOverhead(sized[index])-added, 1)
		if words > 0 {
			sized[index].filler = words
		} else if free < 0 || block.Bytes > blocks[free].Bytes {
			free = index
		}
		if block.Bytes > blocks[largest].Bytes {
			largest = index
		}
	}
	if free >= 0 {
		largest = free
	}
	for range 12 {
		rendered, err := docs.ReplacementRendering(sized.render(newFillerWords(seed)))
		if err != nil {
			return "", fmt.Errorf("render %d blocks of %d bytes: %w", len(sized), bytes, err)
		}
		delta := bytes - len(rendered)
		if delta == 0 {
			return rendered, nil
		}
		sized[largest].filler += delta
		if sized[largest].filler < 1 {
			return "", fmt.Errorf("the %d blocks recorded take more than %d bytes as this build renders them", len(blocks), bytes)
		}
	}
	return "", fmt.Errorf("no text of %d blocks renders to %d bytes exactly", len(blocks), bytes)
}

// renderingAdds is how many bytes the stored rendering (docs.ReplacementRendering) adds to the
// block's markdown beside its line end: the attributes a typed block's schema writes when the
// markdown names none (a check's when="before_merge"), which blockOverhead's guess leaves out. A
// document of 142 checks rendered 21 bytes more for each, more than its largest block could give
// back, so the guess takes each block's own rendering of one byte of filler.
func renderingAdds(b textBlock) (int, error) {
	probe := b
	probe.filler = 1
	markdown := probe.markdown(newFillerWords("rendering-adds"))
	rendered, err := docs.ReplacementRendering(markdown)
	if err != nil {
		return 0, fmt.Errorf("render a %s block alone: %w", b.Type, err)
	}
	return max(len(rendered)-len(markdown)-1, 0), nil
}

// typedIDs gives each typed block the id t<index>, the attributes every typed block needs.
func typedIDs(prefix string) textAttrs {
	return func(index int, _ writesBlock) (string, int) { return "#" + prefix + strconv.Itoa(index+1), 0 }
}

// gzipLength is body's length gzipped at gzip.BestSpeed, the level the server's compression of a
// JSON answer writes it at (api/response_compression.go, gzipWriters), so it is the size the
// server sends. The level is a constant, so NewWriterLevel cannot refuse it.
func gzipLength(body []byte) int64 {
	var out bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	_, _ = writer.Write(body)
	_ = writer.Close()
	return int64(out.Len())
}
