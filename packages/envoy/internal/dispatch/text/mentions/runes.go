package mentions

import (
	"bytes"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	markdowntext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const longestWholeReferenceRunes = 1024

func HeadRefs(value string, limit int, ellipsis string, origins text.Origins) string {
	keep := max(limit-utf8.RuneCountInString(ellipsis), 0)
	cut, window, count, walked := 0, len(value), 0, 0
	over := false
	for index := range value {
		walked = index
		if count == keep {
			cut = index
		}
		if count == limit {
			over = true
		}
		if count == limit+longestWholeReferenceRunes {
			window = index
			break
		}
		count++
	}
	headBytes.Add(uint64(walked))
	if !over {
		return value
	}
	_, mark := text.WithoutLeadingMark(value)
	return keptHead(value[:window], window < len(value), cut, mark, ellipsis, origins) + ellipsis
}

func HeadRefsOfPiece(piece string, limit int, ellipsis string, origins text.Origins) string {
	if !strings.HasPrefix(piece, text.ByteOrderMark) || limit < utf8.RuneCountInString(ellipsis) {
		return HeadRefs(piece, limit, ellipsis, origins)
	}
	return HeadRefs(text.ByteOrderMark+piece, limit+1, ellipsis, origins)[len(text.ByteOrderMark):]
}

var headBytes atomic.Uint64

func headWork() uint64 { return headBytes.Load() }

func headOf(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {
	headBytes.Add(uint64(len(window)))
	written := cutReferences(window, origins)
	if truncated {
		written = slices.DeleteFunc(written, func(reference cutReference) bool {
			return reference.end >= len(window)
		})
	}
	spans := windowSpans(window, truncated)
	if end := headEnd(window, written, spans, cut, ellipsis, origins); end > floor {
		return window[:end]
	}
	return closeCut(window, written, spans, cut, floor, origins)
}

func headEnd(window string, written []cutReference, spans []text.CodeRange, cut int, ellipsis string, origins text.Origins) int {
	head := cut
	for head > 0 {
		back := head
		for _, reference := range written {
			if reference.start < head && head < reference.end {
				back = min(back, reference.start)
			}
		}
		for _, span := range spans {
			if span.Start < head && head < span.End {
				back = min(back, span.Start)
			}
		}
		read := cutReferences(window[:head]+ellipsis, origins)
		for _, reference := range read {
			if reference.start < head && !slices.Contains(written, reference) {
				back = min(back, reference.start)
			}
		}
		for _, reference := range written {
			if reference.end <= head && !slices.Contains(read, reference) {
				back = min(back, reference.start)
			}
		}
		if back == head {
			break
		}
		head = len(strings.TrimRight(window[:back], " \t\r\n"))
		if head < back && slices.ContainsFunc(written, func(reference cutReference) bool {
			return reference.end == head
		}) {
			head++
		}
	}
	return head
}

func closeCut(window string, written []cutReference, spans []text.CodeRange, cut, floor int, origins text.Origins) string {
	if head, closed := closeLink(window, written, cut, floor, origins); closed {
		return head
	}
	for _, span := range spans {
		if floor <= span.Start && span.Start < cut && cut < span.End {
			return closeSpan(window, span, cut)
		}
	}
	return window[:cut]
}

func closeLink(window string, written []cutReference, cut, floor int, origins text.Origins) (string, bool) {
	for _, link := range linkRanges(window) {
		if link.open < floor || link.open >= cut || cut >= link.close {
			continue
		}
		if !slices.ContainsFunc(written, func(reference cutReference) bool {
			return reference.start == link.open && reference.end == link.close
		}) {
			return "", false
		}
		words := link.open + 1
		if window[link.open] == '!' {
			words++
		}
		rest := window[link.words:link.close]
		room := utf8.RuneCountInString(window[:cut]) - utf8.RuneCountInString(window[:words]) -
			utf8.RuneCountInString(rest)
		if room <= 0 {
			return "", false
		}
		wordsCut := words
		for range room {
			_, size := utf8.DecodeRuneInString(window[wordsCut:])
			wordsCut += size
		}
		head := headOf(window[:link.words], false, wordsCut, words, "", origins) + rest
		if !slices.ContainsFunc(linkRanges(head), func(read linkRange) bool {
			return read.open == link.open && read.close == len(head)
		}) {
			return "", false
		}
		return head, true
	}
	return "", false
}

func closeSpan(window string, span text.CodeRange, cut int) string {
	content := text.BacktickRunEnd(window, span.Start, len(window))
	opener := window[span.Start:content]
	end := cut
	for range len(opener) {
		_, size := utf8.DecodeLastRuneInString(window[:end])
		end -= size
	}
	if end > content {
		if held := strings.TrimRight(window[content:end], "` \t\r\n"); held != "" {
			return window[:content+len(held)] + opener
		}
	}
	return window[:min(cut, content)]
}

func windowSpans(window string, truncated bool) []text.CodeRange {
	if !strings.Contains(window, "`") {
		return nil
	}
	read := window
	if truncated {
		read += closingLine(window)
	}
	return slices.DeleteFunc(text.CodeRanges(read), func(code text.CodeRange) bool {
		return code.Block || code.Start >= len(window)
	})
}

func closingLine(window string) string {
	var widths []int
	for at := strings.IndexByte(window, '`'); at >= 0; {
		end := text.BacktickRunEnd(window, at, len(window))
		widths = append(widths, end-at, end-at-1)
		next := strings.IndexByte(window[end:], '`')
		if next < 0 {
			break
		}
		at = end + next
	}
	slices.Sort(widths)
	var line strings.Builder
	if !strings.HasSuffix(window, "\n") {
		line.WriteByte('\n')
	}
	line.WriteByte('x')
	for _, width := range slices.Compact(widths) {
		if width > 0 {
			line.WriteByte(' ')
			line.WriteString(strings.Repeat("`", width))
		}
	}
	return line.String()
}

type cutReference struct {
	start, end int
	ref        text.Ref
}

func cutReferences(body string, origins text.Origins) []cutReference {
	spans := text.ReferenceSpans(body)
	links := linkRanges(body)
	var found []cutReference
	add := func(start, end int, ref text.Ref) {
		for _, link := range links {
			if link.open <= start && start < link.close {
				start, end = link.open, link.close
				break
			}
		}
		found = append(found, cutReference{start: start, end: end, ref: ref})
	}
	for _, span := range spans {
		start, raw := span[0], text.SpanReference(body, span[0], span[1])
		if raw == "" {
			continue
		}
		if ref, ok := text.LocateSpan(raw, origins, true); ok && ref.Kind != "url" {
			add(start, start+len(raw), ref)
		}
	}
	candidates, _, _ := bareCandidates(body, spans)
	for _, candidate := range candidates {
		if candidate.key != "" {
			add(candidate.offset, candidate.offset+len(candidate.key),
				text.Ref{Kind: "issue", IssueKey: candidate.key, ID: candidate.key})
			continue
		}
		add(candidate.offset, candidate.offset+1+len(candidate.id), text.Ref{Kind: "ask", ID: candidate.id})
	}
	return found
}

type linkRange struct {
	open, words, close int
}

func linkRanges(body string) []linkRange {
	if !strings.Contains(body, "[") {
		return nil
	}
	unmarked, mark := text.WithoutLeadingMark(body)
	var ranges []linkRange
	context := parser.NewContext()
	context.Set(linkRangesKey, &ranges)
	linkReader.Parse(markdowntext.NewReader([]byte(unmarked)), parser.WithContext(context))
	slices.SortFunc(ranges, func(left, right linkRange) int { return left.open - right.open })
	if mark > 0 {
		for index := range ranges {
			ranges[index].open += mark
			ranges[index].words += mark
			ranges[index].close += mark
		}
	}
	return ranges
}

var linkRangesKey = parser.NewContextKey()

var linkReader = parser.NewParser(
	parser.WithBlockParsers(parser.DefaultBlockParsers()...),
	parser.WithInlineParsers(rangedInlineParsers()...),
	parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
)

func rangedInlineParsers() []util.PrioritizedValue {
	parsers := parser.DefaultInlineParsers()
	link := parser.NewLinkParser()
	for index, prioritized := range parsers {
		if inline, held := prioritized.Value.(parser.InlineParser); held && inline == link {
			parsers[index].Value = rangedLinkParser{InlineParser: inline}
		}
	}
	return parsers
}

type rangedLinkParser struct {
	parser.InlineParser
}

func (p rangedLinkParser) Parse(parent ast.Node, block markdowntext.Reader, pc parser.Context) ast.Node {
	_, at := block.Position()
	node := p.InlineParser.Parse(parent, block, pc)
	closer := byte(')')
	switch link := node.(type) {
	case *ast.Link:
		if link.Reference != nil {
			closer = ']'
		}
	case *ast.Image:
		if link.Reference != nil {
			closer = ']'
		}
	default:
		return node
	}
	ranges, held := pc.Get(linkRangesKey).(*[]linkRange)
	if !held {
		return node
	}
	_, after := block.Position()
	closed := bytes.LastIndexByte(block.Source()[:after.Start], closer) + 1
	*ranges = append(*ranges, linkRange{open: node.Pos(), words: at.Start, close: closed})
	return node
}

func (p rangedLinkParser) CloseBlock(parent ast.Node, block markdowntext.Reader, pc parser.Context) {
	if closer, held := p.InlineParser.(parser.CloseBlocker); held {
		closer.CloseBlock(parent, block, pc)
	}
}
