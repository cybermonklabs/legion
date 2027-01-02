# paste.py <in dir> <out dir>: case five, two processes together keep a document under its limit.
import sys,pathlib
I,O=map(pathlib.Path,sys.argv[1:])
def edit(name,*pairs):
    s=(I/name).read_text()
    for a,b in pairs:
        assert s.count(a)==1,(name,s.count(a),a[:110]); s=s.replace(a,b)
    (O/name).write_text(s)
edit('replica.go',
('''	continued      *waitingMessage
	owing          bool
''','''	continued      *waitingMessage
	owing          bool
	pasted         bool
'''),
('''	r.messages.origin = txn.Origin
	moved := false
''','''	r.messages.origin = txn.Origin
	moved, before := false, r.textBytes()
'''),
('''		r.noteText(view)
		r.messages.checked, r.messages.judged = false, nil
''','''		r.noteText(view)
		text := r.textBytes()
		note.pasted = text-before > maxTypedInsertBytes
		if r.instance != nil {
			r.instance.text.Store(int64(text))
		}
		r.messages.checked, r.messages.judged = false, nil
'''),
('''	before := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
''','''	rendered := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
'''),
('''			r.take(note, before, published.rendering, view, blocks, inFragment)
''','''			r.take(note, rendered, published.rendering, view, blocks, inFragment)
'''),
('''	case !inFragment && before != nil:
''','''	case !inFragment && rendered != nil:
'''),
('''	case before.madeUnder(served) && len(note.touched) <= maxTouchedBlocks:
		if spliced := r.splice(view, blocks, before); spliced != nil && r.rereadAsks(view, blocks) {
''','''	case rendered.madeUnder(served) && len(note.touched) <= maxTouchedBlocks:
		if spliced := r.splice(view, blocks, rendered); spliced != nil && r.rereadAsks(view, blocks) {
'''),
('''			r.take(note, before, spliced, view, blocks, inFragment)
''','''			r.take(note, rendered, spliced, view, blocks, inFragment)
'''),
('''	r.renderWhole(view, fragment, blocks, touched, note, before, served, inFragment)
''','''	r.renderWhole(view, fragment, blocks, touched, note, rendered, served, inFragment)
'''))
edit('roomcursor.go',('''	deletionLimit   sync.RWMutex
''','''	deletionLimit   sync.RWMutex
	text            atomic.Int64
'''))
edit('roomstate.go',('''	othersMeasured int64

	unmeasuredCredit *UpdateCredit
''','''	othersMeasured int64
	pasted         bool

	unmeasuredCredit *UpdateCredit
'''))
edit('websocket.go',
('''	if !published && !remote {
		class.instance = instance
	}
	update := logged.Update
''','''	if !published && !remote {
		class.instance, class.pasted = instance, note != nil && note.pasted
	}
	update := logged.Update
'''),
('''	flush := &RoomFlush{service: a.service, room: room, cursor: class.cursor, caller: class}
	started := time.Now()
	err = a.service.safeDeleteHooks.BeforeAppend(room)
	if err == nil {
		_, err = a.store.AppendRoomFlush(ctx, room, flush, through, class.credit)
	}
	if err != nil {
		return false, a.service.appendFailed(room, class.instance, started, err)
	}
''','''	flush, started, err := a.appendRun(ctx, room, class, through)
	if err != nil {
		return false, a.service.appendFailed(room, class.instance, started, err)
	}
'''))
edit('flush.go',
('''			instance:         class.instance,
			othersMeasured:   stored[index].othersMeasured,
''','''			instance:         class.instance,
			pasted:           class.pasted,
			othersMeasured:   stored[index].othersMeasured,
'''),
('''			s.closeRefusedAppend(flush.room, taking[0].instance, appendCloseAccess, err, time.Time{})
		}
''','''			s.closeRefusedAppend(flush.room, taking[0].instance, appendCloseAccess, err, time.Time{})
		}
		if errors.Is(err, errPastesTooLarge) {
			at := slices.IndexFunc(taking, func(class *queuedClass) bool { return class.pasted })
			s.failInstance(flush.room, taking[at].instance, err)
		}
'''))
edit('room_appends.go',
('''	refusedCut     *[][2]uint64
	direct         bool
''','''	refusedCut     *[][2]uint64
	direct         bool
	pasted         bool
'''),
('''	land := func() {
		credit.landed()
''','''	land := func() {
		if errors.Is(err, errPasteBehind) {
			return
		}
		credit.landed()
'''))
edit('append_gate.go',('''			ErrRoomBehindHead, room, through, latest)
	}
	return latest, admitted, false, nil
}
''','''			ErrRoomBehindHead, room, through, latest)
	}
	if kind == appendBrowser {
		if err := pastesFit(cursor, latest > through, updates); err != nil {
			return 0, 0, false, fmt.Errorf("%w: room %s", err, room)
		}
	}
	return latest, admitted, false, nil
}
'''))
(O/'paste_appends.go').write_text('''package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	pasteReads       = 5
	pasteReadTimeout = 5 * time.Second
)

var (
	errPasteBehind    = fmt.Errorf("%w: an edit that adds much text is stored only once its room has read the rows before it", ErrRoomBehindHead)
	errPastesTooLarge = fmt.Errorf("%w: the edits of two processes together take the document past its size limit", ErrServiceUnavailable)
)

func pastesFit(cursor documentCursor, behind bool, updates []BrowserUpdate) error {
	for _, update := range updates {
		switch {
		case !update.pasted:
		case behind:
			return errPasteBehind
		case cursor.tookOthersAfter(update.othersMeasured) && update.instance.text.Load() > pmdoc.MaxDocumentBytes:
			return errPastesTooLarge
		}
	}
	return nil
}

func (a *servicePersistenceAdapter) appendRun(ctx context.Context, room string, class *queuedClass, through uint64) (flush *RoomFlush, started time.Time, err error) {
	for reads := 0; ; reads++ {
		flush = &RoomFlush{service: a.service, room: room, cursor: class.cursor, caller: class}
		started = time.Now()
		if err = a.service.safeDeleteHooks.BeforeAppend(room); err == nil {
			_, err = a.store.AppendRoomFlush(ctx, room, flush, through, class.credit)
		}
		if !errors.Is(err, errPasteBehind) || reads == pasteReads {
			return flush, started, err
		}
		if err := a.service.readRowsBefore(ctx, room, class.instance); err != nil {
			return flush, started, err
		}
	}
}

func (s *Service) readRowsBefore(ctx context.Context, room string, instance *roomInstance) error {
	live := s.srv.GetDoc(room)
	if live == nil || s.instanceOf(live) != instance {
		return errPasteBehind
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return err
	}
	ctx, cancel := s.clock.WithTimeout(ctx, pasteReadTimeout)
	defer cancel()
	outcome, err := s.catchUpRoomFromPool(ctx, ctx, rooms, room, live)
	if err == nil && slices.Contains([]catchUpOutcome{catchUpGone, catchUpReplaced}, outcome) {
		return errPasteBehind
	}
	return err
}
''')
edit('BUILD.bazel',('''        "parked_appender.go",
        "parked_resync.go",
''','''        "parked_appender.go",
        "parked_resync.go",
        "paste_appends.go",
'''),
('''        "parked_resync_test.go",
''','''        "parked_resync_test.go",
        "paste_appends_test.go",
'''))
(O/'paste_appends_test.go').write_text('''//go:build testhooks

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
''')
