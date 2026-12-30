package pmdoc

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// VersionSpans is VersionSource's reading of a stored version with the original bytes of each
// part a reader takes as content: each line of text of its leaf blocks, code blocks, code block info
// strings and frontmatter, each footnote definition's label, each typed block's opener with the raw
// value of each attribute and id written in it, and each inline tag the reader takes as a comment,
// suggestion or ask mark. A byte no span holds is structure: container and list markers,
// indentation, fences, typed block closers and line endings. No text span holds a byte of a mark's
// tag.
type VersionSpans struct {
	Blocks []SourceBlock
	Text   []VersionTextSpan
	Labels []VersionTextSpan
	Typed  []VersionTypedSpan
	Marks  []VersionMarkSpan
}

// VersionTextSpan is part of one line of content, without its line ending. Typed is the index in
// VersionSpans.Typed of the innermost typed block holding it, -1 for none.
type VersionTextSpan struct {
	From, To int
	Typed    int
}

// VersionTypedSpan is the opener of one typed block: From and To bound its line past its
// indentation and its containers' markers, without its line ending, and Values holds each value
// written in it, in byte order.
type VersionTypedSpan struct {
	Block    SourceBlock
	From, To int
	Values   []VersionValueSpan
}

// VersionMarkSpan bounds an opening or closing comment, suggestion or ask tag.
// Type names the reader's mark for an opening tag, and is empty for a closing tag.
// Values holds the attributes the reader uses. Other holds the tag's remaining non-whitespace bytes outside its opener and closer.
type VersionMarkSpan struct {
	From, To int
	Type     string
	Values   []VersionValueSpan
	Other    []VersionTextSpan
}

// VersionValueSpan is one value of a typed block's opener or a mark's tag: From and To bound its
// raw text, between the quotes of a name="value" or after the # of an id, and Value is the value
// it reads as. The block's id is named BlockIDAttr.
type VersionValueSpan struct {
	Name, Value string
	From, To    int
}

// VersionSourceSpans reads markdown as VersionSource does, with the stored grammar.
func VersionSourceSpans(markdown string) (VersionSpans, error) {
	normalized := LineFeeds(markdown)
	var result VersionSpans
	_, err := parseMarkdown(storedVersionReader, normalized, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		stored := storedOffsets(markdown, normalized, rest, offsets)
		result.Blocks = sourceBlocks(doc, typedSpans(root), stored)
		var typed []SourceBlock
		for _, block := range result.Blocks {
			if block.Typed != nil {
				typed = append(typed, block)
			}
		}
		add := func(from, to, owner int, tags [][2]int) {
			for from < to {
				end := to
				if next := bytes.IndexByte(source[from:to], '\n'); next >= 0 {
					end = from + next
				}
				start := from
				for _, tag := range tags {
					if tag[1] <= start || tag[0] >= end {
						continue
					}
					if start < tag[0] {
						result.Text = append(result.Text, VersionTextSpan{From: stored(start), To: stored(tag[0]), Typed: owner})
					}
					start = max(start, tag[1])
				}
				if start < end {
					result.Text = append(result.Text, VersionTextSpan{From: stored(start), To: stored(end), Typed: owner})
				}
				from = end + 1
			}
		}
		marks := func(block ast.Node) [][2]int {
			var tags [][2]int
			open := 0
			_ = ast.Walk(block, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				html, raw := node.(*ast.RawHTML)
				if !entering || !raw || insideImage(html) {
					return ast.WalkContinue, nil
				}
				var pieces []sourcePiece
				value := segmentsTextPieces(html.Segments, source, &pieces)
				var mark VersionMarkSpan
				switch {
				case open > 0 && strings.EqualFold(strings.TrimSpace(value), "</span>"):
					open--
				default:
					parsed, ok := parseAnchorMark(value)
					if !ok {
						return ast.WalkSkipChildren, nil
					}
					mark.Type = parsed.Type
					other := func(from, to int) {
						for _, piece := range pieces {
							start, end := max(from, piece.from), min(to, piece.to)
							for start < end {
								if strings.ContainsRune(" \t\r\n", rune(value[start])) {
									start++
									continue
								}
								stop := start + 1
								for stop < end && !strings.ContainsRune(" \t\r\n", rune(value[stop])) {
									stop++
								}
								mark.Other = append(mark.Other, VersionTextSpan{
									From: stored(piece.at + start - piece.from), To: stored(piece.at + stop - piece.from), Typed: -1,
								})
								start = stop
							}
						}
					}
					next := strings.Index(value, "<span") + len("<span")
					for _, match := range anchorAttribute.FindAllStringSubmatchIndex(value, -1) {
						name := value[match[2]:match[3]]
						switch name {
						case "data-proof", "data-dispatch", "data-kind", "data-id", "data-by":
						default:
							continue
						}
						from, to, ok := pieceRange(pieces, match[4], match[5])
						if !ok {
							return ast.WalkSkipChildren, nil
						}
						other(next, match[0])
						mark.Values = append(mark.Values, VersionValueSpan{Name: name, Value: value[match[4]:match[5]], From: stored(from), To: stored(to)})
						next = match[1]
					}
					other(next, strings.LastIndexByte(value, '>'))
					open++
				}
				if len(pieces) == 0 {
					return ast.WalkSkipChildren, nil
				}
				for _, piece := range pieces {
					tags = append(tags, [2]int{piece.at, piece.at + piece.to - piece.from})
				}
				last := pieces[len(pieces)-1]
				mark.From, mark.To = stored(pieces[0].at), stored(last.at+last.to-last.from)
				result.Marks = append(result.Marks, mark)
				return ast.WalkSkipChildren, nil
			})
			slices.SortFunc(tags, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
			return tags
		}
		if rest > 0 {
			unmarked, _ := text.WithoutLeadingMark(normalized)
			front := nulAsReplacement(unmarked)[:rest]
			first := strings.IndexByte(front, '\n') + 1
			last := strings.LastIndexByte(strings.TrimSuffix(front, "\n"), '\n')
			for start := first; start < last; {
				end := last
				if next := strings.IndexByte(front[start:last], '\n'); next >= 0 {
					end = start + next
				}
				if start < end {
					result.Text = append(result.Text, VersionTextSpan{From: stored(start - rest), To: stored(end - rest), Typed: -1})
				}
				start = end + 1
			}
		}
		var walk func(ast.Node, int)
		walk = func(parent ast.Node, owner int) {
			for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
				switch node := child.(type) {
				case *typedDirective:
					index := len(result.Typed)
					end := node.opener
					for end < len(source) && source[end] != '\n' {
						end++
					}
					opener := VersionTypedSpan{Block: typed[index], From: stored(node.opener), To: stored(end)}
					ranges := map[string][2]int{}
					if _, values, ok := parseTypedDirectiveOpenAt(string(source[node.opener:end]), ranges); ok {
						for _, name := range slices.Sorted(maps.Keys(ranges)) {
							span := ranges[name]
							value, _ := values[name].(string)
							opener.Values = append(opener.Values, VersionValueSpan{Name: name, Value: value, From: stored(node.opener + span[0]), To: stored(node.opener + span[1])})
						}
						slices.SortFunc(opener.Values, func(a, b VersionValueSpan) int { return cmp.Compare(a.From, b.From) })
					}
					result.Typed = append(result.Typed, opener)
					walk(node, index)
				case *ast.FencedCodeBlock:
					if node.Info != nil {
						add(node.Info.Segment.Start, node.Info.Segment.Stop, owner, nil)
					}
					for index := range node.Lines().Len() {
						line := node.Lines().At(index)
						add(line.Start, line.Stop, owner, nil)
					}
				case *ast.CodeBlock:
					for index := range node.Lines().Len() {
						line := node.Lines().At(index)
						add(line.Start, line.Stop, owner, nil)
					}
				case *ast.Paragraph, *ast.TextBlock, *ast.Heading, *extensionast.TableCell:
					tags := marks(node)
					for index := range node.Lines().Len() {
						line := node.Lines().At(index)
						add(line.Start, line.Stop, owner, tags)
					}
				case *extensionast.Footnote:
					if at, held := node.Attribute(footnoteLabelAttr); held {
						from := at.(int)
						result.Labels = append(result.Labels, VersionTextSpan{From: stored(from), To: stored(from + len(node.Ref)), Typed: owner})
					}
					walk(node, owner)
				default:
					if first := child.FirstChild(); first != nil && first.Type() == ast.TypeBlock {
						walk(child, owner)
					}
				}
			}
		}
		walk(root, -1)
		slices.SortFunc(result.Text, func(a, b VersionTextSpan) int { return cmp.Compare(a.From, b.From) })
		slices.SortFunc(result.Marks, func(a, b VersionMarkSpan) int { return cmp.Compare(a.From, b.From) })
	})
	if err != nil {
		return VersionSpans{}, err
	}
	return result, nil
}

func pieceRange(pieces []sourcePiece, from, to int) (int, int, bool) {
	for _, piece := range pieces {
		if piece.from <= from && to <= piece.to {
			return piece.at + from - piece.from, piece.at + to - piece.from, true
		}
	}
	return 0, 0, false
}
