package docs

import (
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type growth struct {
	before, after             string
	beforeLayout, afterLayout *pmdoc.Layout
	unchanged                 bool
	margin                    *marginWatch
	anchors                   anchorWatch
	serverState               func() bool
}

func refuseGrowth(schema pmdoc.SchemaContext, g growth) error {
	if g.margin != nil {
		if err := g.margin.refusal(); err != nil {
			return err
		}
	}
	if g.anchors.after != nil || g.anchors.summed {
		if err := g.anchors.refusal(); err != nil {
			return err
		}
	}
	if !g.unchanged && !g.serverState() {
		if err := weigh(renderingWithLayout(schema, g.before, g.beforeLayout), renderingWithLayout(schema, g.after, g.afterLayout)); err != nil {
			return err
		}
	}
	return nil
}

func weighRendering(schema pmdoc.SchemaContext, before, after string) error {
	return weigh(renderingOf(schema, before), renderingOf(schema, after))
}

// renderingWithLayout is markdown measured from layout, the record of the render that wrote it:
// the summed weight, node count and table padding of its blocks, which is what
// pmdoc.MeasureDocument answers of the same markdown. A rendering with no layout is parsed whole
// (renderingOf), as every caller outside an edit's path measures it.
func renderingWithLayout(schema pmdoc.SchemaContext, markdown string, layout *pmdoc.Layout) rendering {
	if layout == nil {
		return renderingOf(schema, markdown)
	}
	return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize {
		_, _, _, size := layout.Measure(markdown)
		return size
	})}
}

type rendering struct {
	bytes    int
	measured func() pmdoc.DocumentSize
}

func renderingOf(schema pmdoc.SchemaContext, markdown string) rendering {
	return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize { return schema.MeasureDocument(markdown) })}
}

func (r rendering) size() pmdoc.DocumentSize {
	size := r.measured()
	size.Bytes = r.bytes
	return size
}

func weigh(before, after rendering) error {
	if after.bytes > pmdoc.MaxDocumentBytes && after.bytes > before.bytes {
		return fmt.Errorf("%w: a markdown document is at most %s (%d bytes), and this change would make the document's markdown %d bytes (it was %d); shorten the change, or split the document",
			ErrDocumentTooLarge, binarySize(pmdoc.MaxDocumentBytes), pmdoc.MaxDocumentBytes, after.bytes, before.bytes)
	}
	size := after.size()
	if size.TooHeavy() && heavier(before.size(), size) {
		return fmt.Errorf("%w: this change would make the document's markdown make %s elements, past the %d one document may hold (it made %s); shorten the change, or split the document",
			ErrDocumentTooLarge, elements(size), pmdoc.MaxDocumentElements, elements(before.size()))
	}
	return nil
}

const maxMarginBytes = pmdoc.MaxDocumentBytes

func MaxMarginSizeText() string { return binarySize(maxMarginBytes) }

const maxMarginRecordBytes = 256 << 10

func MaxMarginRecordSizeText() string { return binarySize(maxMarginRecordBytes) }

type marginWatch struct {
	was, now map[string]any
	held     int
}

// refusal is the margin bound's refusal of what the operation wrote, or nil. An operation that
// wrote no margin record has no watch at all, and refuses nothing.
func (w *marginWatch) refusal() error {
	if w == nil {
		return nil
	}
	grew := 0
	for key, was := range w.was {
		text, wasText := marginText(w.now[key]), marginText(was)
		if text > maxMarginRecordBytes && text > wasText {
			return fmt.Errorf("%w: a comment's margin record - its body, its replies and its suggestion's replacement - holds at most %s (%d bytes) of text, and this change would make one hold %d bytes (it held %d); shorten the comment or the suggestion, or start a new thread",
				ErrDocumentTooLarge, binarySize(maxMarginRecordBytes), maxMarginRecordBytes, text, wasText)
		}
		grew += text - wasText
	}
	if grew <= 0 {
		return nil
	}
	if w.held > maxMarginBytes {
		return fmt.Errorf("%w: a document's margin holds at most %s (%d bytes) of comment and suggestion text, and this change would make it hold %d bytes (it held %d); shorten the comment or the suggestion. A document keeps every comment it has had, so one whose margin is full takes more once it is split",
			ErrDocumentTooLarge, binarySize(maxMarginBytes), maxMarginBytes, w.held, w.held-grew)
	}
	return nil
}

const maxAnchorBytes = maxMarginBytes

func MaxAnchorSizeText() string { return binarySize(maxAnchorBytes) }

type anchorWatch struct {
	before, after *pmdoc.Node
	// beforeSum and afterSum are the sums the token passes read, and summed says they are the
	// ones to weigh.
	beforeSum, afterSum int
	summed              bool
}

// text is the anchor-mark text of the document tree stands for: the sum the token pass read for
// a sparse batch, and a walk of the tree otherwise.
func (w anchorWatch) text(tree *pmdoc.Node, sum int) int {
	if w.summed {
		return sum
	}
	return anchorText(tree)
}

func (w anchorWatch) refusal() error {
	held := w.text(w.after, w.afterSum)
	if held <= maxAnchorBytes {
		return nil
	}
	was := w.text(w.before, w.beforeSum)
	if held <= was {
		return nil
	}
	return fmt.Errorf("%w: the marks a document's comments, suggestions and asks hold on its text carry at most %s (%d bytes) of ids and authors, and this change would make them carry %d bytes (they carried %d); anchor fewer, or split the document",
		ErrDocumentTooLarge, binarySize(maxAnchorBytes), maxAnchorBytes, held, was)
}

// markKey is one mark identity, its type and its id: a key a repeat visit looks up without
// building a string.
type markKey struct{ typ, id string }

// anchorMarkSum is a visitor for the document token's streaming pass that sums what anchorText
// sums over a tree: the text of the attributes of the first occurrence of each comment, ask and
// suggestion mark identity. It keeps a key for each identity it has seen and nothing of the
// document's text.
func anchorMarkSum() (visit pmdoc.MarkVisitor, sum func() int) {
	seen := map[markKey]bool{}
	text := 0
	return func(markType string, attrs pmdoc.MarkAttrs) {
			switch MarkKind(markType) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				return
			}
			key := markKey{typ: markType, id: attrs.ID().Value()}
			if seen[key] {
				return
			}
			seen[key] = true
			for value := range (pmdoc.Mark{Type: markType, Attrs: attrs}).Strings() {
				text += len(value)
			}
		}, func() int {
			return text
		}
}

func anchorText(tree *pmdoc.Node) int {
	seen := map[markKey]bool{}
	text := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			switch MarkKind(mark.Type) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				continue
			}
			if key := (markKey{typ: mark.Type, id: mark.Attrs.ID().Value()}); !seen[key] {
				seen[key] = true
				for value := range mark.Strings() {
					text += len(value)
				}
			}
		}
		return true
	})
	return text
}

func binarySize(bytes int) string {
	switch {
	case bytes%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", bytes>>20)
	case bytes%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", bytes>>10)
	}
	return fmt.Sprintf("%d bytes", bytes)
}

func marginText(record any) int {
	fields, ok := record.(map[string]any)
	if !ok {
		return textIn(record)
	}
	text := 0
	for name, value := range fields {
		switch name {
		case "kind", "createdAt", "status":
		default:
			text += textIn(value)
		}
	}
	return text
}

func textIn(value any) int {
	text := 0
	switch value := value.(type) {
	case string:
		text = len(value)
	case []any:
		for _, item := range value {
			text += textIn(item)
		}
	case map[string]any:
		for _, item := range value {
			text += textIn(item)
		}
	}
	return text
}

func heavier(before, after pmdoc.DocumentSize) bool {
	switch {
	case after.Counted && before.Counted:
		return after.Elements > before.Elements
	case after.Counted:
		return false
	case before.Counted:
		return true
	default:
		return after.Bytes > before.Bytes
	}
}

func elements(size pmdoc.DocumentSize) string {
	if size.Counted {
		return fmt.Sprint(size.Elements)
	}
	return fmt.Sprintf("more than %d", pmdoc.MaxDocumentElements)
}

func refuseUndecodable(read speculation) error {
	if read.clocks <= maxUpdateItems || read.structs <= maxUpdateItems {
		return nil
	}
	return fmt.Errorf("%w: this change would leave the document's live state past the %d items ygo decodes in one update; shorten the change, or split the document",
		ErrDocumentTooLarge, maxUpdateItems)
}
