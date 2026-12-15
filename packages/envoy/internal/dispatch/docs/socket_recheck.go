package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document socket's admission lets in only a person who sees the room's document
// (personSeesDocument), and the socket goes on only while that person still does. An access change
// - a project's owner, visibility or access list, a group, or what a session is tied to - is
// announced on store.AccessChangedChannel or events.SessionAccessChannel, which cmd/dispatch hears on
// the process's shared listener and hands to AccessChanged; the schema admission's re-check asks the
// same every live window (RunSchemaAdmission), for a change whose notification this process did not
// hear. A socket whose person no longer sees its room closes with
// contracts.DocumentAdmissionRevokedCloseCode, on which the provider reconnects and the reconnect's
// admission decides again; a recheck whose read fails closes it too, since it can no longer tell.

// documentSocket is one document socket this process serves: the room it joined, the person it was
// admitted as, and the cancel of the context ygo serves it on, which the schema switch
// (CloseDocumentSockets) and a recheck (recheckOnAccessChange) close it by, with a cause whose close
// code ygo sends. recheck holds at most one ask that the socket read its room again (ask).
type documentSocket struct {
	room, person string
	close        context.CancelCauseFunc
	recheck      chan struct{}
}

// ask leaves socket one ask to read its room again, unless one waits there already, which reads
// the access as it stands when it is taken and so answers this ask too. It never waits.
func (socket *documentSocket) ask() {
	select {
	case socket.recheck <- struct{}{}:
	default:
	}
}

// AccessChanged asks every document socket this process serves to read its room again under its
// person's viewer (recheckOnAccessChange). It never waits, since it runs on the process's shared
// listener's goroutine.
func (s *Service) AccessChanged() {
	s.accessChanges.Add(1)
	s.documentSockets.Range(func(key, _ any) bool {
		// holdDocumentSocket is the one writer of this map and keys it by a *documentSocket.
		key.(*documentSocket).ask()
		return true
	})
}

// recheckOnAccessChange reads socket's room again on each ask it is left, until ctx, the socket's
// own, ends or a recheck closes the socket. It reads on a pool mark of its own, since ygo works on
// the socket beside it.
func (s *Service) recheckOnAccessChange(ctx context.Context, socket *documentSocket) {
	ctx = store.ForConcurrentWorker(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-socket.recheck:
		}
		err := s.stillReads(ctx, s.accessChanges.Load(), socket.person, socket.room)
		if err == nil {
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
		socket.close(err)
		return
	}
}

// stillReads answers nil while person still sees room under the viewer a recheck of generation
// resolves for them (recheckViewer), errAccessRevoked once they do not, and the read's error when
// that cannot be read.
func (s *Service) stillReads(ctx context.Context, generation uint64, person, room string) error {
	viewer, err := s.recheckViewer(ctx, generation, person)
	if err != nil {
		return err
	}
	seen, err := s.viewerSeesDocument(ctx, viewer, room)
	if err != nil {
		return err
	}
	if !seen {
		return errAccessRevoked
	}
	return nil
}

// recheckViewers is what each person with an open document socket sees, resolved once for all of
// that person's sockets per AccessChanged ask: generation is the count of asks the rechecks it
// answers read as each took its ask, and byPerson their resolutions. Its zero value is ready to
// use.
type recheckViewers struct {
	mu         sync.Mutex
	generation uint64
	byPerson   map[string]*viewerResolution
}

// viewerResolution is one person's resolution for one generation; done closes once viewer and err
// hold its answer.
type viewerResolution struct {
	done   chan struct{}
	viewer model.Viewer
	err    error
}

// recheckViewer is what person, a browser at its sign-in (model.BrowserActor), sees, for a recheck
// that read generation as it took its ask. Each recheck of one generation takes the one resolution
// the first of them makes or waits for it, and that resolution began after the change the
// generation counts had reached the process. A recheck whose generation the count has passed
// resolves for itself. A resolution that failed answers no other recheck, since it may have failed
// on its own socket's context: the next recheck resolves again.
func (s *Service) recheckViewer(ctx context.Context, generation uint64, person string) (model.Viewer, error) {
	viewers := &s.recheckViewers
	for {
		viewers.mu.Lock()
		if generation > viewers.generation || viewers.byPerson == nil {
			viewers.generation, viewers.byPerson = generation, map[string]*viewerResolution{}
		}
		if generation < viewers.generation {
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
				if viewers.generation == generation && viewers.byPerson[person] == resolution {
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
// document room, under a viewer resolved for this call alone. The admission asks it rather than
// recheckViewer: a viewer resolved before a change whose notification has not arrived yet would
// hand the person the document's first sync, where a recheck under such a viewer only keeps open a
// socket that holds the document already, until that notification asks again.
func (s *Service) personSeesDocument(ctx context.Context, person, room string) (bool, error) {
	viewer, err := access.Resolve(ctx, s.store.Pool, model.BrowserActor(person))
	if err != nil {
		return false, err
	}
	return s.viewerSeesDocument(ctx, viewer, room)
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
// its room. ygo reads CloseCode off the cause and sends the peer that close frame before it closes
// the connection.
var errAccessRevoked error = accessRevoked{}

// accessRevoked is that cause's type: an error whose CloseCode ygo sends.
type accessRevoked struct{}

func (accessRevoked) Error() string {
	return "the person this document socket was admitted as no longer sees its document"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (accessRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
