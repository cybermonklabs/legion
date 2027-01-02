package pmdoc

import (
	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"slices"
)

type spreadToken uint8

const (
	tokenContent spreadToken = iota
	tokenLineEnding
	tokenLineEndingBlank
	tokenQuotePrefix
	tokenItemPrefix
	tokenList
	tokenQuote
	tokenContainer
)

func (t spreadToken) container() bool {
	return t == tokenList || t == tokenQuote || t == tokenContainer
}

type spreadEvent struct {
	token   spreadToken
	enter   bool
	node    ast.Node
	settled bool
}

type spreads map[ast.Node]bool

func readSpreads(root ast.Node, lines sourceLines) spreads {
	events := newLineMachine(root, lines).run()
	moveContainerExits(events)
	return prepareLists(events)
}

type containerKind uint8

const (
	kindQuote containerKind = iota
	kindList
	kindDirective
	kindDefinition
)

func (k containerKind) token() spreadToken {
	switch k {
	case kindQuote:
		return tokenQuote
	case kindList:
		return tokenList
	default:
		return tokenContainer
	}
}

type openContainer struct {
	kind         containerKind
	node         ast.Node
	size         int
	initialBlank bool
	further      bool
	indent       int
}

type opening struct {
	kind    containerKind
	node    ast.Node
	item    *ast.ListItem
	newList bool
	depth   int
}

type lineMachine struct {
	lines            sourceLines
	source           []byte
	openings         map[int][]opening
	lazy             map[int]bool
	flowHeld         map[int]bool
	fenceClosing     map[int]*typedDirective
	openFence        map[int]int
	endsInLineEnding bool
	lineFirst        []int
	lineLast         []int
	inserts          []eventInsert
	bare             []bool
	typedLeft        []bool
	lastStrip        []int
	fenced           []bool

	stack  []*openContainer
	events []spreadEvent
}

func newLineMachine(root ast.Node, lines sourceLines) *lineMachine {
	machine := &lineMachine{
		lines:        lines,
		source:       lines.source,
		openings:     map[int][]opening{},
		lazy:         map[int]bool{},
		flowHeld:     map[int]bool{},
		fenceClosing: map[int]*typedDirective{},
		openFence:    map[int]int{},
	}
	machine.endsInLineEnding = len(lines.source) > 0 && lines.source[len(lines.source)-1] == '\n'
	machine.lineFirst = make([]int, len(lines.starts))
	machine.lineLast = make([]int, len(lines.starts))
	machine.bare = make([]bool, len(lines.starts))
	machine.typedLeft = make([]bool, len(lines.starts))
	machine.fenced = make([]bool, len(lines.starts))
	machine.lastStrip = make([]int, len(lines.starts))
	for line := range machine.lastStrip {
		machine.lastStrip[line] = -1
	}

	for line := range lines.held {
		machine.flowHeld[line] = true
	}
	if starts, ok := root.Attribute(linesAfterTextAttr); ok {
		for _, start := range starts.([]int) {
			machine.lazy[lines.lineOf(start)] = true
		}
	}
	depth := 0
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node := node.(type) {
		case *ast.Blockquote:
			if entering {
				machine.openAt(lines.lineOf(startOf(node)), opening{kind: kindQuote, node: node, depth: depth})
				depth++
			} else {
				depth--
			}
		case *typedDirective:
			if entering {
				machine.openAt(lines.lineOf(startOf(node)), opening{kind: kindDirective, node: node, depth: depth})
				if node.Closed {
					machine.fenceClosing[lines.lineOf(node.closer)] = node
				}
				depth++
			} else {
				depth--
			}
		case *extensionast.Footnote:
			if entering {
				machine.openAt(lines.lineOf(node.Pos()), opening{kind: kindDefinition, node: node, depth: depth})
				depth++
			} else {
				depth--
			}
		case *ast.List:
			if entering {
				for child := node.FirstChild(); child != nil; child = child.NextSibling() {
					item, ok := child.(*ast.ListItem)
					if !ok {
						continue
					}
					machine.openAt(lines.lineOf(startOf(item)), opening{
						kind:    kindList,
						node:    node,
						item:    item,
						newList: child == node.FirstChild(),
						depth:   depth,
					})
				}
				depth++
			} else {
				depth--
			}
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading, *ast.LinkReferenceDefinition, *extensionast.Table:
			if entering {
				machine.markLazy(node)
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if entering {
				machine.markFlow(node)
				if _, closed := node.Attribute(fenceClosedAttr); !closed {
					machine.openFence[machine.lastLine(node)+1] = depth
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock, *ast.HTMLBlock:
			if entering {
				machine.markFlow(node)
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return machine
}

func (m *lineMachine) openAt(line int, entry opening) {
	m.openings[line] = append(m.openings[line], entry)
}

func (m *lineMachine) lastLine(node ast.Node) int {
	segments := node.Lines()
	if segments.Len() == 0 {
		return m.lines.lineOf(startOf(node))
	}
	return m.lines.lineOf(segments.At(segments.Len() - 1).Start)
}

func (m *lineMachine) markLazy(node ast.Node) {
	first := m.lines.lineOf(startOf(node))
	if !m.endsText(node.PreviousSibling(), first-1) {
		first++
	}
	for line := first; line <= m.lastLine(node); line++ {
		m.lazy[line] = true
	}
}

func continuesText(block ast.Node) bool {
	switch block.(type) {
	case *ast.Paragraph, *ast.TextBlock, *ast.Heading, *ast.LinkReferenceDefinition, *extensionast.Table:
		return true
	}
	return false
}

func (m *lineMachine) endsText(block ast.Node, line int) bool {
	switch block.(type) {
	case *ast.Paragraph, *ast.TextBlock, *ast.LinkReferenceDefinition:
		return m.lastLine(block) == line
	}
	return false
}

func (m *lineMachine) markFlow(node ast.Node) {
	segments := node.Lines()
	for index := range segments.Len() {
		m.flowHeld[m.lines.lineOf(segments.At(index).Start)] = true
	}
}

type eventInsert struct {
	at     int
	events []spreadEvent
}

func (m *lineMachine) run() []spreadEvent {
	fenceDepth := -1
	for line := range m.lines.starts {
		if depth, ok := m.openFence[line]; ok {
			fenceDepth = depth
		}
		fenceDepth = m.readLine(line, fenceDepth)
	}
	continued, lazyEnd := len(m.stack), false
	if m.endsInLineEnding {
		continued = 0
		for _, entry := range m.stack {
			if entry.kind == kindQuote {
				break
			}
			continued++
		}
		lazyEnd = continued != len(m.stack)
	}
	last := len(m.lines.starts) - 1
	bareEnd := last >= 0 && m.bare[last] && m.exitsATypedBlock(0) &&
		(!m.endsInLineEnding || lazyEnd && m.typedIsLazy(0, continued))
	if bareEnd {
		m.exitBare(0, last)
	} else {
		m.exit(0, lazyEnd, continued)
	}
	m.writeInserts()
	return m.events
}

func (m *lineMachine) readLine(line, fenceDepth int) int {
	cursor := m.cursorAt(line)
	m.lineFirst[line] = len(m.events)
	opens := m.openings[line]
	var newItem ast.Node
	if len(opens) > 0 && opens[0].kind == kindList && !opens[0].newList {
		newItem = opens[0].node
	}
	var prefix []spreadEvent
	continued, closeFlow, closedFence, typed := 0, false, false, false
	typedOffset := 0
	around := 0
	for _, entry := range m.stack {
		state, events := m.continueContainer(entry, &cursor, line, newItem)
		if state == contFail {
			break
		}
		prefix = append(prefix, events...)
		continued++
		if entry.kind == kindDirective {
			typed, typedOffset = true, cursor.offset()
			around = len(prefix)
		}
		if state == contCloseFlow {
			closeFlow = true
			closedFence = entry.kind == kindDirective
			break
		}
	}
	m.bare[line] = typed && cursor.i >= cursor.end && typedOffset == cursor.offset()
	m.typedLeft[line] = typed && m.lastStrip[line] >= typedOffset
	keep := continued
	if len(opens) > 0 && !closeFlow {
		keep = min(opens[0].depth, continued)
	}
	exits := len(m.stack) - keep
	lazyDirective := len(opens) > 0 && opens[0].kind == kindDirective && continued < len(m.stack)
	lazyLine := lazyDirective || len(opens) == 0 && !closeFlow
	switch {
	case exits > 0 && len(opens) == 0 && !closeFlow && m.lazy[line]:
		m.events = append(m.events, prefix...)
	case exits > 0 && m.exitsATypedBlock(keep) && !closedFence &&
		lazyLine && m.typedIsLazy(keep, continued) && line > 0 && m.bare[line-1]:
		m.exitBare(keep, line-1)
		m.events = append(m.events, prefix...)
	case exits > 0 && m.exitsATypedBlock(keep) && !closedFence:
		m.exit(keep, lazyLine, continued)
		m.events = append(m.events, prefix...)
	case exits > 0 && m.keepsAnOpenDirective(keep) && !closedFence &&
		(closeFlow || len(opens) == 0 || lazyDirective):
		m.events = append(m.events, prefix[:around]...)
		m.exit(keep, lazyLine, continued)
		m.events = append(m.events, prefix[around:]...)
	case exits > 0 && len(opens) > 0 && !closeFlow && !lazyDirective:
		m.events = append(m.events, prefix...)
		m.exit(keep, lazyLine, continued)
	case exits > 0:
		m.exit(keep, lazyLine, continued)
		m.events = append(m.events, prefix...)
	default:
		m.events = append(m.events, prefix...)
	}
	if closedFence {
		m.exit(len(m.stack)-1, false, continued)
	}
	for _, entry := range opens {
		m.openContainer(entry, &cursor, line)
	}
	if len(opens) > 0 {
		fenceDepth = -1
	}
	blank := !m.fenced[line] && !m.flowHeld[line] && m.blankFrom(cursor)
	switch {
	case blank && fenceDepth >= 0 && continued >= fenceDepth:
		blank = false
	case fenceDepth >= 0:
		fenceDepth = -1
	}
	if !blank {
		m.events = append(m.events, spreadEvent{token: tokenContent, enter: true})
	}
	ending := tokenLineEnding
	if blank {
		ending = tokenLineEndingBlank
	}
	m.lineLast[line] = len(m.events)
	if m.endsInLineEnding || line+1 < len(m.lines.starts) {
		m.events = append(m.events, spreadEvent{token: ending, enter: true})
	}
	return fenceDepth
}

func (m *lineMachine) typedIsLazy(keep, continued int) bool {
	for index := len(m.stack) - 1; index >= keep; index-- {
		if m.stack[index].kind == kindDirective {
			return index >= continued
		}
	}
	return false
}

func (m *lineMachine) exitBare(keep, line int) {
	block := keep
	for index := keep; index < len(m.stack); index++ {
		if m.stack[index].kind == kindDirective {
			block = index
			break
		}
	}
	var inner, own, outer []spreadEvent
	for index := len(m.stack) - 1; index >= keep; index-- {
		entry := m.stack[index]
		event := spreadEvent{token: entry.kind.token(), node: entry.node}
		if entry.kind == kindDirective {
			event.settled = true
			own = append(own, event)
			continue
		}
		if index > block {
			inner = append(inner, event)
		} else {
			outer = append(outer, event)
		}
	}
	first, last := m.lineFirst[line], m.lineLast[line]
	m.insertEvents(last, own)
	if m.typedLeft[line] {
		m.insertEvents(last, inner)
	} else {
		m.insertEvents(first, inner)
	}
	m.events = append(m.events, outer...)
	m.stack = m.stack[:keep]
}

func (m *lineMachine) insertEvents(index int, added []spreadEvent) {
	if len(added) == 0 {
		return
	}
	m.inserts = append(m.inserts, eventInsert{at: index, events: added})
}

func (m *lineMachine) writeInserts() {
	if len(m.inserts) == 0 {
		return
	}
	added := 0
	for _, insert := range m.inserts {
		added += len(insert.events)
	}
	slices.Reverse(m.inserts)
	slices.SortStableFunc(m.inserts, func(left, right eventInsert) int { return left.at - right.at })
	out := make([]spreadEvent, 0, len(m.events)+added)
	next := 0
	for index := range m.events {
		for next < len(m.inserts) && m.inserts[next].at == index {
			out = append(out, m.inserts[next].events...)
			next++
		}
		out = append(out, m.events[index])
	}
	for ; next < len(m.inserts); next++ {
		out = append(out, m.inserts[next].events...)
	}
	m.events, m.inserts = out, nil
}

func (m *lineMachine) exitsATypedBlock(keep int) bool {
	for _, entry := range m.stack[keep:] {
		if entry.kind == kindDirective {
			return true
		}
	}
	return false
}

func (m *lineMachine) keepsAnOpenDirective(keep int) bool {
	for _, entry := range m.stack[:keep] {
		if entry.kind == kindDirective {
			return true
		}
	}
	return false
}

type contState uint8

const (
	contOK contState = iota
	contCloseFlow
	contFail
)

func (m *lineMachine) continueContainer(entry *openContainer, cursor *lineCursor, line int, newItem ast.Node) (contState, []spreadEvent) {
	switch entry.kind {
	case kindQuote:
		probe := *cursor
		for count := 0; count < 3 && probe.space(); count++ {
			probe.take()
		}
		if probe.at() != '>' {
			return contFail, nil
		}
		probe.step()
		if probe.space() {
			probe.take()
		}
		*cursor = probe
		return contOK, []spreadEvent{{token: tokenQuotePrefix, enter: true}}
	case kindList:
		if cursor.space() {
			m.lastStrip[line] = cursor.offset()
		}
		state := m.continueList(entry, cursor)
		if state == contFail && entry.node == newItem {
			return contCloseFlow, nil
		}
		return state, nil
	case kindDirective:
		if entry.indent > 0 && cursor.space() {
			m.lastStrip[line] = cursor.offset()
		}
		if m.fenceClosing[line] == entry.node {
			m.fenced[line] = true
			cursor.toEnd()
			return contCloseFlow, []spreadEvent{{token: tokenContent, enter: true}}
		}
		for count := 0; count < entry.indent && cursor.space(); count++ {
			cursor.take()
		}
		return contOK, nil
	default:
		if m.blankFrom(*cursor) {
			return contOK, nil
		}
		if cursor.space() {
			m.lastStrip[line] = cursor.offset()
		}
		probe := *cursor
		count := 0
		for count < tabWidth && probe.space() {
			probe.take()
			count++
		}
		if count < tabWidth {
			return contFail, nil
		}
		*cursor = probe
		return contOK, []spreadEvent{{token: tokenContent, enter: true}}
	}
}

func (m *lineMachine) continueList(entry *openContainer, cursor *lineCursor) contState {
	if m.blankFrom(*cursor) {
		entry.further = entry.further || entry.initialBlank
		for count := 0; count < entry.size && cursor.space(); count++ {
			cursor.take()
		}
		return contOK
	}
	further := entry.further
	entry.further, entry.initialBlank = false, false
	if further || !cursor.space() {
		return contFail
	}
	probe := *cursor
	count := 0
	for count < entry.size && probe.space() {
		probe.take()
		count++
	}
	if count < entry.size {
		return contFail
	}
	*cursor = probe
	return contOK
}

func (m *lineMachine) openContainer(entry opening, cursor *lineCursor, line int) {
	switch entry.kind {
	case kindQuote:
		for count := 0; count < 3 && cursor.space(); count++ {
			cursor.take()
		}
		if cursor.at() == '>' {
			cursor.step()
			if cursor.space() {
				cursor.take()
			}
		}
		m.events = append(m.events,
			spreadEvent{token: tokenQuote, enter: true, node: entry.node},
			spreadEvent{token: tokenQuotePrefix, enter: true},
		)
		m.stack = append(m.stack, &openContainer{kind: kindQuote, node: entry.node})
	case kindList:
		size, initialBlank := m.itemPrefix(cursor)
		if entry.newList || len(m.stack) == 0 || m.stack[len(m.stack)-1].node != entry.node {
			m.events = append(m.events, spreadEvent{token: tokenList, enter: true, node: entry.node})
			m.stack = append(m.stack, &openContainer{kind: kindList, node: entry.node})
		}
		held := m.stack[len(m.stack)-1]
		held.size, held.initialBlank, held.further = size, initialBlank, false
		m.events = append(m.events, spreadEvent{token: tokenItemPrefix, enter: true, node: entry.item})
	case kindDirective:
		directive := entry.node.(*typedDirective)
		indent := directive.indent
		m.events = append(m.events,
			spreadEvent{token: tokenContainer, enter: true, node: entry.node},
			spreadEvent{token: tokenContent, enter: true},
		)
		m.fenced[line] = true
		cursor.toEnd()
		m.stack = append(m.stack, &openContainer{kind: kindDirective, node: entry.node, indent: indent})
	default:
		m.events = append(m.events,
			spreadEvent{token: tokenContainer, enter: true, node: entry.node},
			spreadEvent{token: tokenContent, enter: true},
		)
		m.skipDefinitionLabel(cursor)
		m.stack = append(m.stack, &openContainer{kind: kindDefinition, node: entry.node})
	}
}

func (m *lineMachine) itemPrefix(cursor *lineCursor) (size int, initialBlank bool) {
	initial := 0
	for initial < 3 && cursor.space() {
		cursor.take()
		initial++
	}
	marker := listMarker.Find(m.source[cursor.i:cursor.end])
	cursor.i += len(marker)
	cursor.col += len(marker)
	if m.blankFrom(*cursor) {
		return initial + len(marker) + 1, true
	}
	probe := *cursor
	count := 0
	for count < tabWidth && probe.space() {
		probe.take()
		count++
	}
	if count > 0 && !probe.space() {
		*cursor = probe
		return initial + len(marker) + count, false
	}
	if cursor.space() {
		cursor.take()
	}
	return initial + len(marker) + 1, false
}

func (m *lineMachine) skipDefinitionLabel(cursor *lineCursor) {
	for cursor.i < cursor.end && m.source[cursor.i] != ':' {
		cursor.step()
	}
	if cursor.i < cursor.end {
		cursor.step()
	}
	for cursor.space() {
		cursor.take()
	}
}

func (m *lineMachine) exit(keep int, lazyLine bool, continued int) {
	for index := len(m.stack) - 1; index >= keep; index-- {
		entry := m.stack[index]
		m.events = append(m.events, spreadEvent{
			token:   entry.kind.token(),
			node:    entry.node,
			settled: entry.kind == kindDirective && !(lazyLine && index >= continued),
		})
	}
	m.stack = m.stack[:keep]
}

func prepareLists(events []spreadEvent) spreads {
	found := spreads{}
	var stack []int
	for index := range events {
		if events[index].token != tokenList {
			continue
		}
		if events[index].enter {
			stack = append(stack, index)
			continue
		}
		if len(stack) == 0 {
			continue
		}
		start := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		prepareList(events, start, index, found)
	}
	return found
}

func prepareList(events []spreadEvent, start, length int, found spreads) {
	containerBalance := -1
	listSpread := false
	var listItem ast.Node
	lineIndex, firstBlankLineIndex := 0, 0
	atMarker := false

	for index := start; index <= length; index++ {
		event := events[index]
		switch event.token {
		case tokenList, tokenQuote:
			if event.enter {
				containerBalance++
			} else {
				containerBalance--
			}
			atMarker = false
		case tokenLineEndingBlank:
			if listItem != nil && !atMarker && containerBalance == 0 && firstBlankLineIndex == 0 {
				firstBlankLineIndex = index
			}
			atMarker = false
		case tokenItemPrefix:
		default:
			atMarker = false
		}

		opensItem := containerBalance == 0 && event.enter && event.token == tokenItemPrefix
		closesList := containerBalance == -1 && !event.enter && event.token == tokenList
		if !opensItem && !closesList {
			continue
		}
		if listItem != nil {
			lineIndex = 0
			for tail := index - 1; tail >= 0; tail-- {
				token := events[tail].token
				if token == tokenLineEnding || token == tokenLineEndingBlank {
					if lineIndex > 0 {
						events[lineIndex].token = tokenLineEndingBlank
						listSpread = true
					}
					events[tail].token = tokenLineEnding
					lineIndex = tail
					continue
				}
				if token == tokenQuotePrefix {
					continue
				}
				break
			}
			if firstBlankLineIndex > 0 && (lineIndex == 0 || firstBlankLineIndex < lineIndex) {
				found[listItem] = true
			}
		}
		if opensItem {
			listItem = event.node
			if _, seen := found[listItem]; !seen {
				found[listItem] = false
			}
			firstBlankLineIndex = 0
			atMarker = true
		}
	}
	found[events[start].node] = listSpread
}

func moveContainerExits(events []spreadEvent) {
	for index := range events {
		event := events[index]
		if event.enter || !event.token.container() || event.settled {
			continue
		}
		lineIndex := 0
		for other := index - 1; other >= 0; other-- {
			if events[other].token != tokenLineEnding && events[other].token != tokenLineEndingBlank {
				break
			}
			if lineIndex > 0 {
				events[lineIndex].token = tokenLineEndingBlank
			}
			events[other].token = tokenLineEnding
			lineIndex = other
		}
		if lineIndex > 0 {
			copy(events[lineIndex+1:index+1], events[lineIndex:index])
			events[lineIndex] = event
		}
	}
}
