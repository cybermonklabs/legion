package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document socket's admission lets in only a person who sees the room's document
// (personSeesDocument), and the socket goes on only while that person still does. An access change
// - a project's owner, visibility or access list, a group, or what a session is tied to - is
// announced on store.AccessChangedChannel or events.SessionAccessChannel, which cmd/dispatch hears on
// the process's shared listener and hands to AccessChanged, and every socket reads its room again,
// but for one whose person's viewer saw every row while no project is private (Deps.PrivateWatch),
// which reads nothing more. The schema admission's re-check asks again every live window
// (RunSchemaAdmission), for a change whose notification this process did not hear, but only of the
// sockets whose person's viewer does not see every row (recheckSocketsHeldToRows). A socket whose
// person no longer sees its room closes with contracts.DocumentAdmissionRevokedCloseCode, on which
// the provider reconnects and the reconnect's admission decides again; a recheck whose read fails
// closes it too, since it can no longer tell.

// documentSocket is one document socket this process serves: the room it joined, the person it was
// admitted as, the cancel of the context ygo serves it on, which the schema switch
// (CloseDocumentSockets) and a recheck (recheckOnAccessChange) close it by, with a cause whose close
// code ygo sends, and the end its connection keeps (socketEnd), which holds the socket's frames
// while an access judgment is asked of it. recheck holds at most one ask that the socket read its
// room again (ask), and seesEveryRow and open what the viewer it was last admitted or rechecked
// under is (judged).
type documentSocket struct {
	room, person string
	close        context.CancelCauseFunc
	end          *socketEnd
	recheck      chan struct{}
	seesEveryRow atomic.Bool
	open         atomic.Bool
}

// judged records on socket whether the viewer it was last admitted or rechecked under sees every
// row, and whether it is open (a full member's, model.Viewer.Open).
func (socket *documentSocket) judged(seesEveryRow, open bool) {
	socket.seesEveryRow.Store(seesEveryRow)
	socket.open.Store(open)
}

// ask leaves socket one ask to read its room again, unless one waits there already, which reads
// the access as it stands when it is taken and so answers this ask too. It never waits. From the
// ask until the recheck answers it, the socket's frames wait (socketEnd.hold), so no document data
// goes out under an access the ask may take away; the hold is counted before the ask is left, so
// the recheck's answer never comes before it.
func (socket *documentSocket) ask() {
	socket.end.hold()
	select {
	case socket.recheck <- struct{}{}:
	default:
		socket.end.release()
	}
}

// AccessChanged asks every document socket this process serves to read its room again under its
// person's viewer (recheckOnAccessChange). It never waits, since it runs on the process's shared
// listener's goroutine.
func (s *Service) AccessChanged() {
	s.accessChanges.Add(1)
	s.recheckRounds.Add(1)
	s.documentSockets.Range(func(key, _ any) bool {
		// holdDocumentSocket stores every entry of this map, keyed by a *documentSocket.
		key.(*documentSocket).ask()
		return true
	})
}

// recheckSocketsHeldToRows asks every document socket whose person's last viewer does not see every
// row to read its room again, in a round of its own, so under a viewer resolved afresh, and answers
// how many it asked. A socket whose viewer sees every row is left alone: every write that can take a
// room from such a viewer, a project turned private among them, is announced (AccessChanged), and
// the listener's reconnect asks every socket again too.
func (s *Service) recheckSocketsHeldToRows() int {
	s.recheckRounds.Add(1)
	asked := 0
	s.documentSockets.Range(func(key, _ any) bool {
		// holdDocumentSocket stores every entry of this map, keyed by a *documentSocket.
		if socket := key.(*documentSocket); !socket.seesEveryRow.Load() {
			socket.ask()
			asked++
		}
		return true
	})
	return asked
}

// recheckOnAccessChange reads socket's room again on each ask it is left, from the socket's upgrade
// (upgraded) until ctx, the socket's own, ends or a recheck closes the socket, and answers each
// ask's hold of the socket's frames (socketEnd.release) once it has judged it: a judgment that took
// the room closes the socket first, so the frames it held are dropped. An ask left before the
// upgrade waits for it, since ygo answers an end of ctx before the upgrade with an HTTP refusal
// that tells the room from one nobody holds. It reads on a pool mark of its own, since ygo works on
// the socket beside it. A socket it closes leaves the registry at once, so no later round asks it
// while ygo closes it.
func (s *Service) recheckOnAccessChange(ctx context.Context, socket *documentSocket, upgraded <-chan struct{}) {
	ctx = store.ForConcurrentWorker(ctx)
	// A frame still held when the recheck stops reads the socket's contexts again, which have
	// ended by then.
	defer socket.end.wake()
	select {
	case <-ctx.Done():
		return
	case <-upgraded:
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-socket.recheck:
		}
		err := s.stillReads(ctx, s.recheckRounds.Load(), socket)
		if s.afterAccessRecheck != nil {
			s.afterAccessRecheck(socket.room)
		}
		if err == nil {
			socket.end.release()
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errAccessRevoked) {
			s.log().Info("dispatch: close a document socket whose person no longer sees its document; the provider reconnects", "room", socket.room)
		} else {
			s.log().Warn("dispatch: close a document socket whose access recheck failed; the provider reconnects", "room", socket.room, "error", err)
		}
		s.documentSockets.Delete(socket)
		socket.close(err)
		socket.end.release()
		return
	}
}

// stillReads answers nil while socket's person still sees its room under the viewer a recheck of
// round resolves for them (recheckViewer), errAccessRevoked once they do not, and the read's error
// when that cannot be read, and records on socket what that viewer is (judged). An open viewer sees
// every row while no project is private, whatever it saw before, which the private watch answers
// with one read for every recheck of the same announcement: such a socket resolves nothing then.
func (s *Service) stillReads(ctx context.Context, round uint64, socket *documentSocket) error {
	if socket.open.Load() {
		private, err := s.privateWatch.AnyPrivate(ctx)
		if err != nil {
			return err
		}
		if !private {
			socket.seesEveryRow.Store(true)
			return nil
		}
	}
	viewer, err := s.recheckViewer(ctx, round, socket.person)
	if err != nil {
		return err
	}
	socket.judged(viewer.SeesEveryRow(), viewer.Open)
	seen, err := s.viewerSeesDocument(ctx, viewer, socket.room)
	if err != nil {
		return err
	}
	if !seen {
		return errAccessRevoked
	}
	return nil
}

// recheckViewers is what each person with an open document socket sees, resolved once for all of
// that person's sockets per round of rechecks: round is the round (recheckRounds) the rechecks it
// answers read as each took its ask, and byPerson their resolutions. Its zero value is ready to use.
type recheckViewers struct {
	mu       sync.Mutex
	round    uint64
	byPerson map[string]*viewerResolution
}

// viewerResolution is one person's resolution for one round; done closes once viewer and err hold
// its answer.
type viewerResolution struct {
	done   chan struct{}
	viewer model.Viewer
	err    error
}

// recheckViewer is what person, a browser at its sign-in (model.BrowserActor), sees, for a recheck
// that read round as it took its ask. Each recheck of one round takes the one resolution the first
// of them makes or waits for it, and that resolution began after the round did, so after every
// change this process heard before it. A recheck of a round already passed resolves for itself. A
// resolution that failed answers no other recheck, since it may have failed on its own socket's
// context: the next recheck resolves again.
func (s *Service) recheckViewer(ctx context.Context, round uint64, person string) (model.Viewer, error) {
	viewers := &s.recheckViewers
	for {
		viewers.mu.Lock()
		if round > viewers.round || viewers.byPerson == nil {
			viewers.round, viewers.byPerson = round, map[string]*viewerResolution{}
		}
		if round < viewers.round {
			viewers.mu.Unlock()
			return access.Resolve(ctx, s.store.Pool, model.BrowserActor(person))
		}
		resolution, resolving := viewers.byPerson[person]
		if !resolving {
			resolution = &viewerResolution{done: make(chan struct{})}
			viewers.byPerson[person] = resolution
			viewers.mu.Unlock()
			resolution.viewer, resolution.err = access.Resolve(ctx, s.store.Pool, model.BrowserActor(person))
			if resolution.err != nil {
				viewers.mu.Lock()
				if viewers.round == round && viewers.byPerson[person] == resolution {
					delete(viewers.byPerson, person)
				}
				viewers.mu.Unlock()
			}
			close(resolution.done)
			return resolution.viewer, resolution.err
		}
		viewers.mu.Unlock()
		select {
		case <-resolution.done:
		case <-ctx.Done():
			return model.Viewer{}, ctx.Err()
		}
		if resolution.err == nil {
			return resolution.viewer, nil
		}
	}
}

// personSeesDocument answers whether person, a browser at its sign-in (model.BrowserActor), sees the
// document room, under a viewer resolved for this call alone, which it answers too. The admission
// asks it rather than recheckViewer: a viewer resolved before a change whose notification has not
// arrived yet would hand the person the document's first sync, where a recheck under such a viewer
// only keeps open a socket that holds the document already, until that notification asks again.
func (s *Service) personSeesDocument(ctx context.Context, person, room string) (model.Viewer, bool, error) {
	viewer, err := access.Resolve(ctx, s.store.Pool, model.BrowserActor(person))
	if err != nil {
		return model.Viewer{}, false, err
	}
	seen, err := s.viewerSeesDocument(ctx, viewer, room)
	return viewer, seen, err
}

// viewerSeesDocument answers whether viewer sees the document room. A viewer that sees every row is
// answered yes with no read of the room; any other is answered by access.DocumentClause over the
// room's artifacts row, so a room no document holds answers exactly as a document the viewer may
// not read.
func (s *Service) viewerSeesDocument(ctx context.Context, viewer model.Viewer, room string) (bool, error) {
	if viewer.SeesEveryRow() {
		return true, nil
	}
	var seen bool
	if err := s.store.Pool.QueryRow(ctx, documentSeenStatement, room, access.VisibilityArgument(viewer)).Scan(&seen); err != nil {
		return false, fmt.Errorf("read whether the person sees the document: %w", err)
	}
	return seen, nil
}

var documentSeenStatement = `select exists (select from artifacts a where a.id = $1 and a.kind = 'doc' and ` +
	access.DocumentClause("a", "$2") + `)`

// errAccessRevoked is the cause a document socket is closed with once its person no longer sees
// its room, and errAccessUnjudged the one it is closed with once a frame waited on a judgment past
// its write's deadline (socketEnd.awaitJudgments). ygo reads CloseCode off the cause and sends the
// peer that close frame before it closes the connection.
var (
	errAccessRevoked  error = accessClose{"the person this document socket was admitted as no longer sees its document"}
	errAccessUnjudged error = accessClose{"a frame of this document socket waited on an access judgment past its write's deadline"}
)

// accessClose is those causes' type: an error whose CloseCode ygo sends.
type accessClose struct{ text string }

func (c accessClose) Error() string { return c.text }

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (accessClose) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
