package pmdoc

import (
	"math"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

var delimitersKey = parser.NewContextKey()

type delimiterList struct {
	last        *listedRun
	lastInGroup [runGroups]*listedRun
	openers     [runKinds][3][2]*listedRun
	pushed      int
	bottoms     []int
	first       runGroup
	slab        []listedRun
}

type listedRun struct {
	delimiter                *parser.Delimiter
	seq                      int
	group                    runGroup
	kind                     runKind
	prev, next               *listedRun
	prevInGroup, nextInGroup *listedRun
	prevOpener, nextOpener   *listedRun
	bucket                   **listedRun
}

type runGroup uint8

const (
	emphasisRuns runGroup = iota
	tildeRuns
	runGroups
)

type runKind uint8

const (
	starRun runKind = iota
	underscoreRun
	tildeRun
	doubleTildeRun
	runKinds
)

func delimitersOf(pc parser.Context) *delimiterList {
	list, _ := pc.Get(delimitersKey).(*delimiterList)
	if list == nil {
		list = &delimiterList{first: runGroups}
		pc.Set(delimitersKey, list)
	}
	return list
}

func (l *delimiterList) tokenized(group runGroup) {
	if l.first == runGroups {
		l.first = group
	}
}

func (l *delimiterList) push(d *parser.Delimiter, rules delimiterRules) {
	if len(l.slab) == cap(l.slab) {
		l.slab = make([]listedRun, 0, 64)
	}
	l.slab = append(l.slab, listedRun{delimiter: d, group: emphasisRuns})
	run := &l.slab[len(l.slab)-1]
	switch {
	case d.Char == '*':
		run.kind = starRun
	case d.Char == '_':
		run.kind = underscoreRun
	case !rules.readsAsEditor():
		run.kind = tildeRun
	case d.OriginalLength == 2:
		run.group, run.kind = tildeRuns, doubleTildeRun
	default:
		run.group, run.kind = tildeRuns, tildeRun
	}
	l.tokenized(run.group)
	l.pushed++
	run.seq = l.pushed
	run.prev = l.last
	if l.last != nil {
		l.last.next = run
	}
	l.last = run
	run.prevInGroup = l.lastInGroup[run.group]
	if run.prevInGroup != nil {
		run.prevInGroup.nextInGroup = run
	}
	l.lastInGroup[run.group] = run
}

func (l *delimiterList) pairTextblock() {
	if l.first == tildeRuns {
		l.pair(0, tildeRuns, emphasisRuns)
		return
	}
	l.pair(0, emphasisRuns, tildeRuns)
}

func (l *delimiterList) openLabel(bottom int) {
	l.bottoms = append(l.bottoms, bottom)
}

func (l *delimiterList) closeLabel() (bottom int, open bool) {
	if l == nil || len(l.bottoms) == 0 {
		return 0, false
	}
	bottom = l.bottoms[len(l.bottoms)-1]
	l.bottoms = l.bottoms[:len(l.bottoms)-1]
	return bottom, true
}

func (l *delimiterList) pairLabel(bottom int) {
	l.pair(bottom, tildeRuns, emphasisRuns)
}

type pairingPass struct {
	group       runGroup
	bottom, top int
	closer      *listedRun
}

func (l *delimiterList) pair(bottom int, groups ...runGroup) {
	var stack []pairingPass
	for _, group := range groups {
		stack = append(stack, pairingPass{group: group, bottom: bottom, top: math.MaxInt, closer: l.firstAfter(group, bottom)})
		for len(stack) > 0 {
			pass := stack[len(stack)-1]
			if inner, found := l.advance(&pass); found {
				stack[len(stack)-1] = pass
				stack = append(stack, inner)
				continue
			}
			l.clear(pass)
			stack = stack[:len(stack)-1]
		}
	}
}

func (l *delimiterList) firstAfter(group runGroup, bottom int) *listedRun {
	var first *listedRun
	for run := l.lastInGroup[group]; run != nil && run.seq > bottom; run = run.prevInGroup {
		first = run
	}
	return first
}

func (l *delimiterList) advance(pass *pairingPass) (pairingPass, bool) {
	for pass.closer != nil && pass.closer.seq < pass.top {
		closer := pass.closer
		end := closer.delimiter
		if !end.CanClose {
			pass.closer = closer.nextInGroup
			if end.CanOpen {
				l.enlist(closer)
			}
			continue
		}
		opener, maybeOpener := l.nearestOpener(closer, pass.bottom)
		if opener == nil {
			pass.closer = closer.nextInGroup
			switch {
			case end.CanOpen:
				l.enlist(closer)
			case !maybeOpener:
				l.remove(closer)
			}
			continue
		}
		start := opener.delimiter
		start.Processor.CanOpenCloser(start, end)
		consume := start.CalcComsumption(end)
		start.ConsumeCharacters(consume)
		end.ConsumeCharacters(consume)
		mark := start.Processor.OnMatch(consume)
		mark.(interface{ SetPos(int) }).SetPos(start.Segment.Start)
		parent := start.Parent()
		for child := start.NextSibling(); child != nil && child != end; {
			next := child.NextSibling()
			mark.AppendChild(mark, child)
			child = next
		}
		parent.InsertAfter(parent, start, mark)
		for run := opener.nextInGroup; run != closer; {
			next := run.nextInGroup
			l.remove(run)
			run = next
		}
		enclosed := opener.next
		if start.Length == 0 {
			l.remove(opener)
		} else {
			l.delist(opener)
			l.enlist(opener)
		}
		if end.Length == 0 {
			pass.closer = closer.nextInGroup
			l.remove(closer)
		}
		if enclosed != closer {
			return pairingPass{group: enclosed.group, bottom: opener.seq, top: closer.seq, closer: enclosed}, true
		}
	}
	return pairingPass{}, false
}

func (l *delimiterList) clear(pass pairingPass) {
	run := l.lastInGroup[pass.group]
	if pass.closer != nil {
		run = pass.closer.prevInGroup
	}
	for run != nil && run.seq > pass.bottom {
		prev := run.prevInGroup
		l.remove(run)
		run = prev
	}
}

func (l *delimiterList) remove(run *listedRun) {
	if run.prev != nil {
		run.prev.next = run.next
	}
	if run.next != nil {
		run.next.prev = run.prev
	} else {
		l.last = run.prev
	}
	if run.prevInGroup != nil {
		run.prevInGroup.nextInGroup = run.nextInGroup
	}
	if run.nextInGroup != nil {
		run.nextInGroup.prevInGroup = run.prevInGroup
	} else {
		l.lastInGroup[run.group] = run.prevInGroup
	}
	l.delist(run)
	d := run.delimiter
	parent := d.Parent()
	if d.Length != 0 {
		ast.MergeOrReplaceTextSegment(parent, d, d.Segment)
	} else {
		parent.RemoveChild(parent, d)
	}
}

func (l *delimiterList) nearestOpener(closer *listedRun, bottom int) (opener *listedRun, maybeOpener bool) {
	end := closer.delimiter
	length := ruleLength(closer) % 3
	for openerLength, buckets := range &l.openers[closer.kind] {
		for canClose, last := range buckets {
			if last == nil || last.seq <= bottom {
				continue
			}
			maybeOpener = true
			if (canClose == 1 || end.CanOpen) && (openerLength+length)%3 == 0 && length != 0 {
				continue
			}
			if opener == nil || last.seq > opener.seq {
				opener = last
			}
		}
	}
	return opener, maybeOpener
}

func ruleLength(run *listedRun) int {
	if run.kind == starRun || run.kind == underscoreRun {
		return run.delimiter.Length
	}
	return run.delimiter.OriginalLength
}

func (l *delimiterList) enlist(run *listedRun) {
	canClose := 0
	if run.delimiter.CanClose {
		canClose = 1
	}
	run.bucket = &l.openers[run.kind][ruleLength(run)%3][canClose]
	run.prevOpener = *run.bucket
	if run.prevOpener != nil {
		run.prevOpener.nextOpener = run
	}
	*run.bucket = run
}

func (l *delimiterList) delist(run *listedRun) {
	if run.bucket == nil {
		return
	}
	if run.prevOpener != nil {
		run.prevOpener.nextOpener = run.nextOpener
	}
	if run.nextOpener != nil {
		run.nextOpener.prevOpener = run.prevOpener
	} else {
		*run.bucket = run.prevOpener
	}
	run.prevOpener, run.nextOpener, run.bucket = nil, nil, nil
}
