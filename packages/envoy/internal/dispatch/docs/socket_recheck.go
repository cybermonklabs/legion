package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document socket's person reads its room under row security (readAdmittedIssue), and the socket
// goes on only while that person still does. An access change - a project's owner, visibility or
// access list, a group, or what a session is tied to - is announced on store.AccessChangedChannel
// or events.SessionAccessChannel, which cmd/dispatch hears on the process's shared listener and
// hands to AccessChanged; the API's heartbeat of the socket (its signInStillResolves) asks the same
// (StillReads) as the backstop for a notification this process missed. A socket whose person no
// longer reads its room closes with contracts.DocumentAdmissionRevokedCloseCode, on which the
// provider reconnects and the reconnect's admission decides again; a recheck whose read fails
// closes it too. A service with no request store (Deps.Request) rechecks nothing.

// documentSocket is one document socket this process serves: the room it joined, the person it
// was admitted as, and the cancel of the request context ygo serves it on, which the schema switch
// (CloseDocumentSockets) and a recheck (recheckOnAccessChange) close it by, with a cause whose close
// code ygo sends. recheck holds at most one ask, from AccessChanged, that the socket read its room
// again.
type documentSocket struct {
	room, person string
	close        context.CancelCauseFunc
	recheck      chan struct{}
}

// AccessChanged asks every document socket this process serves to read its room again under its
// person's viewer (recheckOnAccessChange): an access change was announced. It never waits, since
// it runs on the process's shared listener's goroutine (pglisten.Hub), and with no request store it
// does nothing.
func (s *Service) AccessChanged() {
	if s.request == nil {
		return
	}
	s.documentSockets.Range(func(key, _ any) bool {
		select {
		case key.(*documentSocket).recheck <- struct{}{}:
		default:
		}
		return true
	})
}

// recheckOnAccessChange reads socket's room again on each ask AccessChanged leaves it, until ctx,
// the socket's own, ends or a recheck closes the socket. It reads on a pool mark of its own, beside
// ygo's work on the socket.
func (s *Service) recheckOnAccessChange(ctx context.Context, socket *documentSocket) {
	ctx = store.ForConcurrentWorker(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-socket.recheck:
		}
		if err := s.StillReads(ctx, socket.person, socket.room); err != nil {
			if ctx.Err() == nil && !errors.Is(err, errAccessRevoked) {
				s.log().Warn("dispatch: close a document socket whose access recheck failed; the provider reconnects", "room", socket.room, "error", err)
			}
			socket.close(err)
			return
		}
	}
}

// StillReads answers whether person, a browser at its sign-in (model.BrowserActor), still reads
// room: nil while it does, errAccessRevoked once room is a document it does not see, and the
// read's error when what it sees, or the room, cannot be read. What the person sees is resolved
// again on the system store; a person who sees every project (open, in a deployment with no
// private project) reads every room, so the room is not read again. Any other's room is read on
// the request store under its viewer. With no request store it answers nil and reads nothing.
func (s *Service) StillReads(ctx context.Context, person, room string) error {
	if s.request == nil {
		return nil
	}
	viewer, err := access.Resolve(ctx, s.store.Pool, model.BrowserActor(person))
	if err != nil {
		return err
	}
	if viewer.All || (viewer.Open && !viewer.AnyPrivate) {
		return nil
	}
	if _, err := s.issueOpen(store.WithViewer(ctx, viewer), s.request.Pool, room); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errAccessRevoked
		}
		return err
	}
	return nil
}

// errAccessRevoked is the cause a document socket is closed with once its person no longer reads
// its room. ygo reads CloseCode off the cause and sends the peer that close frame before it closes
// the connection.
var errAccessRevoked error = accessRevoked{}

// accessRevoked is that cause's type: an error whose CloseCode ygo sends.
type accessRevoked struct{}

func (accessRevoked) Error() string {
	return "the person this document socket was admitted as no longer reads its document"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (accessRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
