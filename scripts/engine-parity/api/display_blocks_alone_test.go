//go:build engineparity

package pmdoc

import (
	"reflect"

	"github.com/yuin/goldmark/ast"
)

// Whether each mode's display read read the text's top-level blocks one at a time after its whole
// read refused a block (displayBlockByBlock): a fact compare.ts finds a class of texts by, never a
// caller's answer. A revision whose display read takes no visitor leaves this file out.
func init() {
	read := reflect.ValueOf(readForDisplay)
	parityFacts["display_blocks_alone"] = func(markdown string) (any, error) {
		alone := map[string]bool{}
		for name, mode := range map[string]DisplayMode{"latest": DisplayLatest, "version": DisplayVersion, "body": DisplayBody} {
			path := &parityDisplayPath{}
			args := []reflect.Value{reflect.ValueOf(markdown), reflect.ValueOf(mode), reflect.ValueOf(path)}
			// A read that also takes the soft-break mode reads soft breaks as spaces, as
			// ReadForDisplay does.
			if read.Type().NumIn() == 4 {
				args = append(args, reflect.ValueOf(false))
			}
			read.Call(args)
			alone[name] = path.spanned && !path.fellBack && (path.pieces != 1 || !path.whole)
		}
		return alone, nil
	}
}

// parityDisplayPath is the display read's visitor that records which read drew the tree: the
// whole body at once, then a single tree of all of it, or its blocks one at a time, then a tree a
// block (none where a block still refuses), or neither, a refused whole read's literal text.
type parityDisplayPath struct {
	spanned  bool
	body     int
	pieces   int
	whole    bool
	fellBack bool
}

var _ displayVisitor = (*parityDisplayPath)(nil)

func (p *parityDisplayPath) spans(_ int, spans []textRange) {
	p.spanned = true
	p.body = spans[len(spans)-1].stop
}

func (p *parityDisplayPath) drawn(_ ast.Node, body []byte, offset int) {
	if p.pieces == 0 {
		p.whole = offset == 0 && len(body) == p.body
	}
	p.pieces++
}

func (p *parityDisplayPath) literal() { p.fellBack = true }
