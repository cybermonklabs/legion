package pmdoc

import (
	"fmt"
	"maps"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type liveWalk struct {
	enterElement  func(e *crdt.YXmlElement, pos int) error
	leaveElement  func(e *crdt.YXmlElement, pos, end int) error
	openTextNode  func(pos int, attrs crdt.Attributes) error
	textChunk     func(chunk string) error
	closeTextNode func(pos, end int) error

	intoLeaves bool
	strict     bool
	pos        int
	inLeaf     int
	stop       bool

	strictRefused bool

	current  crdt.Attributes
	runAttrs crdt.Attributes
	runOpen  bool
	runUnits int
	carry    [utf8.UTFMax]byte
	carried  int
	depth    int
	err      error
	child    func(int, crdt.XMLNode) bool
}

func (w *liveWalk) prepare() {
	if w.child != nil {
		return
	}
	w.child = func(_ int, node crdt.XMLNode) bool {
		switch child := node.(type) {
		case *crdt.YXmlElement:
			w.err = w.element(child)
		case *crdt.YXmlText:
			w.err = w.text(child)
		default:
			w.err = fmt.Errorf("%w: unexpected yjs child %T", ErrSchema, node)
		}
		return w.err == nil && !w.stop
	}
}

func (w *liveWalk) fragment(frag *crdt.YXmlFragment) error {
	w.prepare()
	w.children(frag)
	return w.err
}

func (w *liveWalk) children(frag *crdt.YXmlFragment) {
	if !w.stop {
		frag.EachChild(w.child)
	}
}

func (w *liveWalk) element(e *crdt.YXmlElement) error {
	if w.stop {
		return nil
	}
	if err := treeDepthError(w.depth + 1); err != nil {
		return err
	}
	start := w.pos
	if w.enterElement != nil {
		if err := w.enterElement(e, start); err != nil {
			return err
		}
		if w.stop {
			return nil
		}
	}
	leaf := isLeafNodeType(e.NodeName)
	if !leaf {
		w.pos++
	}
	if !leaf || w.intoLeaves {
		if leaf {
			w.inLeaf++
		}
		w.depth++
		w.children(&e.YXmlFragment)
		w.depth--
		if leaf {
			w.inLeaf--
		}
		if w.err != nil {
			return w.err
		}
	}
	if leaf {
		w.pos = start + 1
	} else {
		w.pos++
	}
	if w.stop || w.leaveElement == nil {
		return nil
	}
	return w.leaveElement(e, start, w.pos)
}

func (w *liveWalk) text(t *crdt.YXmlText) error {
	if w.current == nil {
		w.current, w.runAttrs = crdt.Attributes{}, crdt.Attributes{}
	} else {
		clear(w.current)
	}
	w.runOpen, w.runUnits, w.carried = false, 0, 0
	attrsDirty := false
	for item := yTextStart(t); item != nil; item = item.Right {
		if w.stop {
			return nil
		}
		if item.Deleted {
			continue
		}
		switch content := item.Content.(type) {
		case *crdt.ContentString:
			switch {
			case !w.runOpen:
				copyYAttributes(w.runAttrs, w.current)
			case attrsDirty && !sameYTextRunAttrs(w.current, w.runAttrs):
				if err := w.closeRun(); err != nil {
					return err
				}
				if w.stop {
					return nil
				}
				copyYAttributes(w.runAttrs, w.current)
			}
			attrsDirty = false
			if content.Str == "" {
				continue
			}
			if !w.runOpen {
				w.runOpen = true
				if w.openTextNode != nil {
					if err := w.openTextNode(w.pos, w.runAttrs); err != nil {
						return err
					}
					if w.stop {
						return nil
					}
				}
			}
			if w.textChunk != nil {
				if err := w.textChunk(content.Str); err != nil {
					return err
				}
				if w.stop {
					return nil
				}
			}
			w.countChunk(content.Str)
		case *crdt.ContentEmbed:
			w.strictRefused = true
			if w.strict {
				return fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, content.Val)
			}
			if err := w.closeRun(); err != nil {
				return err
			}
			if w.stop {
				return nil
			}
			embedded, ok := content.Val.(string)
			if !ok {
				return fmt.Errorf("%w: unsupported yjs text embed %T", ErrSchema, content.Val)
			}
			if err := w.embed(embedded); err != nil {
				return err
			}
		case *crdt.ContentFormat:
			if content.Val == nil {
				delete(w.current, content.Key)
			} else {
				w.current[content.Key] = content.Val
			}
			attrsDirty = true
		default:
			w.strictRefused = true
			if w.strict {
				return fmt.Errorf("%w: unsupported Yjs text content %T", ErrSchema, item.Content)
			}
		}
	}
	if w.stop {
		return nil
	}
	return w.closeRun()
}

func (w *liveWalk) countChunk(chunk string) {
	for w.carried > 0 {
		for len(chunk) > 0 && !utf8.FullRune(w.carry[:w.carried]) {
			w.carry[w.carried] = chunk[0]
			w.carried++
			chunk = chunk[1:]
		}
		if !utf8.FullRune(w.carry[:w.carried]) {
			return
		}
		r, size := utf8.DecodeRune(w.carry[:w.carried])
		w.runUnits += text.RuneUnits16(r)
		copy(w.carry[:], w.carry[size:w.carried])
		w.carried -= size
	}
	for len(chunk) > 0 {
		if chunk[0] < utf8.RuneSelf {
			w.runUnits++
			chunk = chunk[1:]
			continue
		}
		if !utf8.FullRuneInString(chunk) {
			w.carried = copy(w.carry[:], chunk)
			return
		}
		r, size := utf8.DecodeRuneInString(chunk)
		w.runUnits += text.RuneUnits16(r)
		chunk = chunk[size:]
	}
}

func (w *liveWalk) closeRun() error {
	if !w.runOpen {
		return nil
	}
	start, end := w.pos, w.pos+w.runUnits+w.carried
	w.runOpen, w.runUnits, w.carried = false, 0, 0
	w.pos = end
	if w.closeTextNode == nil {
		return nil
	}
	return w.closeTextNode(start, end)
}

func (w *liveWalk) embed(embedded string) error {
	end := w.pos + text.Units16(embedded)
	if w.openTextNode != nil {
		if err := w.openTextNode(w.pos, w.current); err != nil {
			return err
		}
		if w.stop {
			w.pos = end
			return nil
		}
	}
	if embedded != "" && w.textChunk != nil {
		if err := w.textChunk(embedded); err != nil {
			return err
		}
		if w.stop {
			w.pos = end
			return nil
		}
	}
	if w.closeTextNode != nil {
		if err := w.closeTextNode(w.pos, end); err != nil {
			return err
		}
	}
	w.pos = end
	return nil
}

func copyYAttributes(dst, src crdt.Attributes) {
	clear(dst)
	maps.Copy(dst, src)
}

func markupOfYAttributes(attrs crdt.Attributes) inlineMarkup {
	var markup inlineMarkup
	for name := range attrs {
		markup |= markTypeMarkup(yattrToMarkName(name))
	}
	return markup
}

func marksOfYAttributes(dst []Mark, attrs crdt.Attributes, wants func(string) bool) ([]Mark, error) {
	for name, raw := range attrs {
		typ := yattrToMarkName(name)
		if wants != nil && !wants(typ) {
			continue
		}
		marked, err := attrsFromY(typ, raw, false)
		if err != nil {
			return dst, markAttrsRefusal(name, raw)
		}
		dst = append(dst, Mark{Type: typ, Attrs: marked})
	}
	sortMarks(dst)
	return dst, nil
}

func markAttrsRefusal(name string, raw any) error {
	return fmt.Errorf("%w: mark %q attributes: want object, got %T", ErrSchema, name, raw)
}
