package pmdoc

import (
	"bytes"
	"regexp"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type angleOpener struct {
	at     int
	node   *Node
	offset int
}

func autolinkAt(after []byte) bool {
	end := 0
	for end < len(after) && after[end] > ' ' && after[end] != '<' && after[end] != '>' && after[end] != 0x7f {
		end++
	}
	if end == 0 || end == len(after) || after[end] != '>' {
		return false
	}
	address := after[:end]
	return util.FindURLIndex(address) == end || util.FindEmailIndex(address) == end
}

var rawHTMLParser = inlineRawHTMLParser{parser.NewRawHTMLParser()}

var openTagPattern = regexp.MustCompile("^<[A-Za-z][A-Za-z0-9-]*" +
	`(?:[\r\n \t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\r\n \t]*=[\r\n \t]*(?:[^"'=<>` + "`" + `\t\n\r ]+|'[^']*'|"[^"]*"))?)*` +
	`(?:[ \t]|(?:\r\n|\n){0,1})*/?>`)

const (
	htmlEndUnasked = 0
	htmlEndNone    = -1
)

type rawHTMLScan struct {
	written []byte
	from    int
	prefix  string
	lines   text.Segments
	reader  walkedLines
	line    int
	ends    [htmlCloserKinds]int
}

func (s *rawHTMLScan) opensAt(at int) bool {
	if at+1 >= len(s.written) || !opensAngleConstruct(s.written[at+1]) {
		return false
	}
	if s.reader.Reader == nil {
		s.readLines()
	}
	for s.lines.At(s.line).Stop <= at {
		s.line++
	}
	s.reader.SetPosition(s.line, text.NewSegment(at, s.lines.At(s.line).Stop))
	line, _ := s.reader.Reader.PeekLine()
	kind := rawHTMLCloser(line)
	if kind != htmlNoCloser {
		switch end := s.ends[kind]; {
		case end == htmlEndNone:
			return false
		case end != htmlEndUnasked && at < end:
			return true
		}
	}
	if isASCIILetter(s.written[at+1]) {
		return s.reader.Match(openTagPattern)
	}
	html := rawHTMLParser.parseWalk(nil, &s.reader, nil, kind)
	if kind != htmlNoCloser {
		s.ends[kind] = htmlEndNone
		if html != nil {
			segments := html.(*ast.RawHTML).Segments
			s.ends[kind] = segments.At(segments.Len() - 1).Stop
		}
	}
	return html != nil
}

func (s *rawHTMLScan) readLines() {
	for start := s.from; start < len(s.written); {
		stop, next := blockLine(s.written, start, s.prefix)
		s.lines.Append(text.NewSegment(start, stop))
		start = next
	}
	s.reader.Reader = text.NewBlockReader(s.written, &s.lines)
}

func blockLine(written []byte, start int, prefix string) (stop, next int) {
	end := bytes.IndexByte(written[start:], '\n')
	if end < 0 {
		return len(written), len(written)
	}
	stop = start + end + 1
	next = stop
	if len(written)-next >= len(prefix) && string(written[next:next+len(prefix)]) == prefix {
		next += len(prefix)
	}
	return stop, next
}

func (r *renderer) escapesOpener(node *Node, offset int) bool {
	if len(r.escapedOpeners) == 0 || r.escapedOpeners[0].node != node || r.escapedOpeners[0].offset != offset {
		return false
	}
	r.escapedOpeners = r.escapedOpeners[1:]
	return true
}
