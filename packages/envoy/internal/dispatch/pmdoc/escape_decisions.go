package pmdoc

import (
	"crypto/sha256"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

type escapeDecisions struct {
	cache    *bytelru.Cache[[sha256.Size]byte, string]
	searched func(search escapeSearch)
}

type escapeSearch struct {
	nodes    []*Node
	prefix   string
	context  inlineContext
	inputs   escapeInputs
	labels   footnoteLabelSet
	breaks   map[*Node]bool
	decision escapeDecision
	written  string
}

func (r *renderer) searchedRun(nodes []*Node, prefix string, context inlineContext, inputs escapeInputs, decision escapeDecision, from int) escapeSearch {
	search := escapeSearch{nodes: nodes, prefix: prefix, context: context, inputs: inputs, labels: r.footnoteLabels,
		breaks: map[*Node]bool{}, decision: decision, written: string(r.b.Bytes()[from:])}
	search.inputs.before, search.inputs.scopes = slices.Clone(inputs.before), slices.Clone(inputs.scopes)
	for _, node := range nodes {
		if r.breakLineHTML[node] {
			search.breaks[node] = true
		}
	}
	return search
}

func newEscapeDecisions(limit int64) *escapeDecisions {
	return &escapeDecisions{cache: bytelru.New[[sha256.Size]byte, string](limit)}
}

const (
	escapeDecisionsBytes      = 4 << 20
	escapeDecisionEntryBytes  = 256
	escapeDecisionValueBytes  = 1 << 10
	escapeDecisionSpellingLen = 4
)

var sharedEscapeDecisions = newEscapeDecisions(escapeDecisionsBytes)

type escapeOutcome byte

const (
	keptFirstWrite escapeOutcome = iota + 1
	keptSpelling
	keptSegments
	wroteBesideAddresses
)

type escapeDecision struct {
	outcome   escapeOutcome
	spelling  runSpelling
	spellings []runSpelling
}

func (d escapeDecision) encode() (string, bool) {
	value := []byte{byte(d.outcome)}
	switch d.outcome {
	case keptSpelling:
		value = appendSpelling(value, d.spelling)
	case keptSegments:
		if 1+escapeDecisionSpellingLen*len(d.spellings) > escapeDecisionValueBytes {
			return "", false
		}
		for _, spelling := range d.spellings {
			value = appendSpelling(value, spelling)
		}
	}
	return string(value), true
}

func decodeEscapeDecision(value string) escapeDecision {
	d := escapeDecision{outcome: escapeOutcome(value[0])}
	switch d.outcome {
	case keptSpelling:
		d.spelling = spellingOf(value[1:])
	case keptSegments:
		for rest := value[1:]; rest != ""; rest = rest[escapeDecisionSpellingLen:] {
			d.spellings = append(d.spellings, spellingOf(rest))
		}
	}
	return d
}

func spellingFlags(s *runSpelling) [12]*bool {
	return [12]*bool{&s.angleURLs, &s.schemeColons, &s.wwwDots, &s.ats, &s.bareURLColons, &s.flanking,
		&s.bareEmails, &s.pairBackslash, &s.tildeBackslash, &s.flankingFused, &s.flankingAll, &s.codeAlone}
}

func appendSpelling(dst []byte, s runSpelling) []byte {
	var flags uint16
	for bit, set := range spellingFlags(&s) {
		if *set {
			flags |= 1 << bit
		}
	}
	return append(dst, byte(s.escapes), byte(s.order), byte(flags), byte(flags>>8))
}

func spellingOf(value string) runSpelling {
	s := runSpelling{escapes: delimiterEscapes(value[0]), order: markOrder(value[1])}
	flags := uint16(value[2]) | uint16(value[3])<<8
	for bit, set := range spellingFlags(&s) {
		*set = flags&(1<<bit) != 0
	}
	return s
}

func (r *renderer) writeDecided(d escapeDecision, nodes []*Node, prefix string, context inlineContext, from int) {
	switch d.outcome {
	case keptSpelling:
		r.b.Truncate(from)
		r.writeInlineRun(nodes, prefix, context, d.spelling)
	case keptSegments:
		r.b.Truncate(from)
		segments := newRunSegments(nodes, prefix)
		segments.spellings = d.spellings
		r.segments = segments
		r.writeInlineRun(nodes, prefix, context, d.spellings[0])
		r.segments = nil
	case wroteBesideAddresses:
		r.b.Truncate(from)
		r.writeBesideAddresses(nodes, prefix, context)
	}
}

func (r *renderer) escapeDecisionsAtEntry() *escapeDecisions {
	if r.escapes == nil || r.err != nil || r.heldLineStart != nil || r.htmlLineAt != 0 || r.inlineCodeFence != "" ||
		r.inlineCodePadded || r.segments != nil || r.addresses != nil || r.escapedOpeners != nil {
		return nil
	}
	return r.escapes
}

type escapeInputs struct {
	before      []byte
	startsDoc   bool
	wholeLine   bool
	checkboxEnd int
	footnote    string
	scopes      []scope
}

func (r *renderer) escapeInputsAt(nodes []*Node, context inlineContext, from int) escapeInputs {
	written := r.b.Bytes()[:from]
	in := escapeInputs{scopes: r.scopes}
	if context.startsLine || breaksLines(nodes) {
		lineStart := markdownLineStart(written, from)
		in.before, in.startsDoc, in.wholeLine = written[lineStart:], lineStart == 0, true
		if r.checkboxEnd > lineStart {
			in.checkboxEnd = r.checkboxEnd - lineStart
		}
		if r.footnoteLineAt == lineStart {
			in.footnote = r.footnoteLabel
		}
		return in
	}
	start := from
	for start > 0 && strings.IndexByte(`*~\`, written[start-1]) >= 0 {
		start--
	}
	if start > 0 {
		_, width := utf8.DecodeLastRune(written[:start])
		start -= width
	}
	in.before, in.startsDoc = written[start:], start == 0
	return in
}

func breaksLines(nodes []*Node) bool {
	for _, node := range nodes {
		switch node.Type {
		case "hardbreak":
			return true
		case "html":
			if strings.Contains(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value(), "\n") {
				return true
			}
		}
		if strings.Contains(node.Text, "\n") {
			return true
		}
	}
	return false
}

func (r *renderer) escapeKey(nodes []*Node, prefix string, context inlineContext, in escapeInputs) ([sha256.Size]byte, bool) {
	b := identityWriter{buf: r.escapeKeyBuf[:0], exact: true}
	b.text(prefix)
	for _, set := range [...]bool{context.tableCell, context.startsLine, context.heading, context.paragraph} {
		b.flag(set)
	}
	b.flag(in.startsDoc)
	b.flag(in.wholeLine)
	b.length(len(in.before))
	b.buf = append(b.buf, in.before...)
	b.integer(int64(in.checkboxEnd))
	b.text(in.footnote)
	b.length(len(in.scopes))
	for _, frame := range in.scopes {
		writeScopeKey(&b, frame)
	}
	labels := r.footnoteLabelsKey()
	b.buf = append(b.buf, labels[:]...)
	b.length(len(nodes))
	for _, node := range nodes {
		r.writeNodeKey(&b, node)
	}
	r.escapeKeyBuf = b.buf
	return sha256.Sum256(b.buf), b.exact
}

func writeScopeKey(b *identityWriter, frame scope) {
	if frame.node == nil {
		b.tag('0')
	} else {
		b.tag('n')
		b.text(frame.node.Type)
	}
	b.text(frame.prefix)
	b.integer(int64(frame.items))
	b.integer(int64(frame.quotes))
	b.flag(frame.listReadsLoose)
	b.flag(frame.footnote != nil)
	if frame.footnote != nil {
		b.integer(int64(frame.footnote.quotes))
		b.integer(int64(frame.footnote.indentAt))
	}
	b.flag(frame.typed != nil)
	if frame.typed != nil {
		b.text(frame.typed.prefix)
		b.integer(int64(frame.typed.colons))
		b.integer(int64(frame.typed.quotes))
	}
}

func (r *renderer) writeNodeKey(b *identityWriter, node *Node) {
	b.text(node.Type)
	b.text(node.Text)
	node.Attrs.BlockID.writeKey(b)
	b.keyedCore(node.Attrs.Core)
	writeEntries(b, 'B', node.Attrs.Block)
	b.carried(node.Attrs.carried)
	b.flag(r.breakLineHTML[node])
	b.length(len(node.Marks))
	for _, mark := range node.Marks {
		b.text(mark.Type)
		b.keyedCore(mark.Attrs.Core)
		b.carried(mark.Attrs.carried)
	}
	if len(node.Children) > 0 {
		b.unknown(node)
	}
}

type keyedField interface {
	writeKey(*identityWriter)
}

func (a Attr[T]) writeKey(b *identityWriter) {
	b.integer(int64(a.state))
	b.strict(a.value)
}

func (b *identityWriter) keyedCore(core any) {
	if core == nil {
		b.tag('0')
		return
	}
	value := reflect.ValueOf(core)
	if value.Kind() != reflect.Struct {
		b.unknown(core)
		return
	}
	b.tag('c')
	b.text(value.Type().PkgPath())
	b.text(value.Type().Name())
	for index := range value.NumField() {
		field := value.Field(index)
		if !field.CanInterface() {
			b.unknown(core)
			return
		}
		keyed, ok := field.Interface().(keyedField)
		if !ok {
			b.unknown(core)
			return
		}
		keyed.writeKey(b)
	}
}

func (r *renderer) footnoteLabelsKey() [sha256.Size]byte {
	if !r.footnoteLabelsKeyed {
		b := identityWriter{exact: true}
		for _, set := range [...]map[string]bool{r.footnoteLabels.keys, r.footnoteLabels.lowered} {
			labels := make([]string, 0, len(set))
			for label, held := range set {
				if held {
					labels = append(labels, label)
				}
			}
			slices.Sort(labels)
			b.length(len(labels))
			for _, label := range labels {
				b.text(label)
			}
		}
		b.integer(int64(r.footnoteLabels.longestRuneCount))
		b.flag(r.footnoteLabels.hasBracket)
		r.footnoteLabelsSum, r.footnoteLabelsKeyed = sha256.Sum256(b.buf), true
	}
	return r.footnoteLabelsSum
}
