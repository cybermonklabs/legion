//go:build testhooks

package docs

import (
	"strings"
	"testing"

	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestPastesOfTwoProcessesAtOneMomentKeepADocumentUnderItsLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		paste int
		saved bool
	}{
		{"both fit", 30_000, true},
		{"the second passes the limit", 135_000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const text = 900_000
			r := openSizeRoom(t, textOfBytes("", text), nil)
			service, live := openInAnotherProcess(t, r)
			other := sizeRoom{service: service, room: r.room, url: newTestServer(t, service).URL}
			page, second := r.dial(t, currentPageCapabilities), other.dial(t, currentPageCapabilities)

			requireSaved(t, page, "the paste of the first process", insertedText(t, page.doc, strings.Repeat("a", c.paste), nil))
			waitForLandedAppends(t, r.service, r.room)
			paste := insertedText(t, second.doc, strings.Repeat("b", c.paste), nil)
			if c.saved {
				requireSaved(t, second, "the paste of the second process", paste)
				if service.srv.GetDoc(r.room) != live {
					t.Error("the room of the second process started again, want it kept")
				}
				if got := len(replayedMarkdown(t, r.service.store, r.room)); got != text+2*c.paste {
					t.Errorf("the document stores %d bytes, want both pastes in its %d", got, text+2*c.paste)
				}
				return
			}
			second.sendSync(ygsync.EncodeUpdate(paste))
			second.readUntil("the end of the second page's room", func() bool { return second.ended != nil })
			if got := len(replayedMarkdown(t, r.service.store, r.room)); got != text+c.paste {
				t.Fatalf("the document stores %d bytes, want the first paste alone in its %d", got, text+c.paste)
			}
			again := other.dial(t, currentPageCapabilities)
			again.sendSync(ygsync.EncodeUpdate(paste))
			again.readUntil("the answer to the second paste", func() bool { return again.ended != nil })
			requireSizeClose(t, again, "the second paste", "DOC_TOO_LARGE", [][2]uint64{{uint64(second.doc.ClientID()), 0}})
			if got := len(replayedMarkdown(t, r.service.store, r.room)); got > pmdoc.MaxDocumentBytes {
				t.Fatalf("the document stores %d bytes, past its limit", got)
			}
		})
	}
}
