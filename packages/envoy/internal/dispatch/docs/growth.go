package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type growth struct {
	before, after string
	measured      func() pmdoc.DocumentSize
	count         func(markdown string) (pmdoc.DocumentSize, error)
	unchanged     bool
	margin        *marginWatch
	anchors       anchorWatch
	serverState   func() bool
}

func refuseGrowth(g growth) error {
	if g.margin != nil {
		if err := g.margin.refusal(); err != nil {
			return err
		}
	}
	if g.anchors.after != nil {
		if err := g.anchors.refusal(); err != nil {
			return err
		}
	}
	if !g.unchanged && !g.serverState() {
		if g.count != nil {
			return g.weighCounted()
		}
		after := renderingOf(g.after)
		if g.measured != nil {
			after.measured = g.measured
		}
		if err := weigh(renderingOf(g.before), after); err != nil {
			return &renderingRefusal{err}
		}
	}
	return nil
}

func (g growth) weighCounted() error {
	var failed error
	counted := func(markdown string) rendering {
		return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize {
			size, err := g.count(markdown)
			if err != nil {
				failed = err
			}
			return size
		})}
	}
	refused := weigh(counted(g.before), counted(g.after))
	switch {
	case failed != nil:
		return failed
	case refused != nil:
		return &renderingRefusal{refused}
	}
	return nil
}

func storedSize(ctx context.Context, codec doctext.Codec) func(markdown string) (pmdoc.DocumentSize, error) {
	return func(markdown string) (pmdoc.DocumentSize, error) {
		readings, err := codec.Read(ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
		if err != nil {
			return pmdoc.DocumentSize{}, fmt.Errorf("count the elements of the document: %w", err)
		}
		return pmdoc.DocumentSize{
			Bytes: len(markdown), Elements: readings[0].Counts.Elements, Counted: !errors.Is(readings[0].Refused, pmdoc.ErrTooManyElements),
		}, nil
	}
}

func weighRendering(before, after string) error {
	if err := weigh(renderingOf(before), renderingOf(after)); err != nil {
		return &renderingRefusal{err}
	}
	return nil
}

type rendering struct {
	bytes    int
	measured func() pmdoc.DocumentSize
}

func renderingOf(markdown string) rendering {
	return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize { return pmdoc.MeasureDocument(markdown) })}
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
	marks *crdt.YMap
	was   map[string]int
}

func watchMargin(fork *crdt.Doc) (watch *marginWatch, stop func()) {
	watch = &marginWatch{marks: fork.GetMap(marksMapName)}
	stop = watch.marks.Observe(func(event crdt.YMapEvent) {
		for key, change := range event.Keys {
			if _, seen := watch.was[key]; seen {
				continue
			}
			if watch.was == nil {
				watch.was = map[string]int{}
			}
			watch.was[key] = marginText(change.OldValue)
		}
	})
	return watch, stop
}

func (w *marginWatch) refusal() error {
	grew := 0
	for key, wasText := range w.was {
		now, _ := w.marks.Get(key)
		text := marginText(now)
		if text > maxMarginRecordBytes && text > wasText {
			return fmt.Errorf("%w: a comment's margin record - its body, its replies and its suggestion's replacement - holds at most %s (%d bytes) of text, and this change would make one hold %d bytes (it held %d); shorten the comment or the suggestion, or start a new thread",
				ErrDocumentTooLarge, binarySize(maxMarginRecordBytes), maxMarginRecordBytes, text, wasText)
		}
		grew += text - wasText
	}
	if grew <= 0 {
		return nil
	}
	held := 0
	w.marks.ForEach(func(_ string, record any) { held += marginText(record) })
	if held > maxMarginBytes {
		return fmt.Errorf("%w: a document's margin holds at most %s (%d bytes) of comment and suggestion text, and this change would make it hold %d bytes (it held %d); shorten the comment or the suggestion. A document keeps every comment it has had, so one whose margin is full takes more once it is split",
			ErrDocumentTooLarge, binarySize(maxMarginBytes), maxMarginBytes, held, held-grew)
	}
	return nil
}

const maxAnchorBytes = maxMarginBytes

func MaxAnchorSizeText() string { return binarySize(maxAnchorBytes) }

type anchorWatch struct{ before, after *pmdoc.Node }

func (w anchorWatch) refusal() error {
	held := anchorText(w.after)
	if held <= maxAnchorBytes {
		return nil
	}
	was := anchorText(w.before)
	if held <= was {
		return nil
	}
	return fmt.Errorf("%w: the marks a document's comments, suggestions and asks hold on its text carry at most %s (%d bytes) of ids and authors, and this change would make them carry %d bytes (they carried %d); anchor fewer, or split the document",
		ErrDocumentTooLarge, binarySize(maxAnchorBytes), maxAnchorBytes, held, was)
}

func anchorText(tree *pmdoc.Node) int {
	seen := map[string]bool{}
	text := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			switch MarkKind(mark.Type) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				continue
			}
			id := mark.Attrs.ID().Value()
			if key := mark.Type + "\x00" + id; !seen[key] {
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

const parkedEncodeStructsPerItem = 2

func needsDecodeCapCheck(fork *crdt.Doc) bool {
	return fork.StructCount()+parkedEncodeStructsPerItem*fork.PendingStats().Items > maxUpdateItems
}

const itemCountAttempts = 3

var errEditsOutranItemCount = errors.New("an edit landed after the last count of the document's items, before the server's own write")

func (s *Service) transactWithinItemLimit(ctx context.Context, doc *crdt.Doc, rewrite liveRewrite, origin any, changes func() error) error {
	log := doc.OpenUpdateLogWithoutBase()
	defer log.Close()
	for outrun := 0; outrun < itemCountAttempts; {
		log.Drain()
		schema := pmdoc.ServedSchema()
		items := 0
		_, err := doc.Speculate(doc.ClientID(), nil, rewrite.uncounted, crdt.WithEncodeStructCount(func(count int) { items = count }))
		if schemaMovedFrom(schema) != nil {
			continue
		}
		if err != nil {
			return err
		}
		if items > s.roomItemLimit {
			return fmt.Errorf("%w: the server's own write would leave its live state at %d items, past the %d ygo decodes in one update",
				ErrDocumentTooLarge, items, s.roomItemLimit)
		}
		s.serviceSeams.runAfterSettleItemsCounted()
		err = doc.TransactE(func(transaction *crdt.Transaction) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("make the server's own write once its items were counted: %w", err)
			}
			if log.Pending() > 0 {
				return errEditsOutranItemCount
			}
			return rewrite(transaction, func() error {
				if err := schemaMovedFrom(schema); err != nil {
					return err
				}
				return changes()
			})
		}, origin)
		switch {
		case errors.Is(err, errEditsOutranItemCount):
			outrun++
		case !errors.Is(err, errSchemaMoved):
			return err
		}
	}
	return errEditsOutranItemCount
}

func refuseUndecodable(fork *crdt.Doc) error {
	if !needsDecodeCapCheck(fork) {
		return nil
	}
	state := crdt.EncodeStateAsUpdateV1(fork, nil)
	if err := decodeStoredState(newDocumentCopy(), state); err != nil {
		return fmt.Errorf("%w: this change would leave the document's live state past the %d items ygo decodes in one update; shorten the change, or split the document",
			ErrDocumentTooLarge, maxUpdateItems)
	}
	return nil
}
