package roomtext

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Room keeps the finished text of one open document. Its zero value has none. Its methods can run at
// one time, and none of them waits.
type Room struct{ text atomic.Pointer[Text] }

var closed = new(Text)

// Newest is the finished text to start from, or nil.
func (r *Room) Newest() *Text {
	if text := r.text.Load(); text != closed {
		return text
	}
	return nil
}

// Publish makes text the newest one and says whether it did. A Saved text gives way to each text that
// Make made. A text for the block schema that Dispatch serves goes before one for another schema, and
// of two others the one with the higher position. At one position, a text that is known to read back as
// the document goes before one that is not. A closed Room takes none.
func (r *Room) Publish(text *Text) bool {
	for {
		held := r.text.Load()
		if held == closed || held != nil && !goesBefore(text, held) {
			return false
		}
		if r.text.CompareAndSwap(held, text) {
			return true
		}
	}
}

func goesBefore(text, held *Text) bool {
	if text.saved != held.saved {
		return held.saved
	}
	if served := isServed(text); served != isServed(held) {
		return served
	}
	if text.Position != held.Position {
		return text.Position > held.Position
	}
	return isRead(text) && !isRead(held)
}

func isRead(text *Text) bool {
	return text.Document != nil && text.Document.Layout != nil && text.Document.Layout.Reading().Known()
}

func isServed(text *Text) bool {
	return text.Document != nil && text.Document.Schema == pmdoc.ServedSchema()
}

// Close drops the text and keeps every later one out.
func (r *Room) Close() { r.text.Store(closed) }
