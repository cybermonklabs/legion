package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document socket's caller reads its room under row security (readAdmittedIssue), and the socket
// goes on only while that caller still does. The caller is the one the socket was admitted as,
// with its credential (SocketCaller.Credentialed): for a broker-issued token the caller the API
// decided for the token, whose viewer is the one the API resolves for that token, and for a
// sign-in the person's browser. Each socket is rechecked under its own caller, and no recheck
// groups sockets by a login. An access change - a project's owner, visibility or access list, a
// group, or what a session is tied to - is announced on store.AccessChangedChannel or
// events.SessionAccessChannel, which cmd/dispatch hears on the process's shared listener and hands
// to AccessChanged; the API's heartbeat of the socket (its documentSocketStillResolves, for a token
// and for a sign-in alike) asks the same (StillReads) as the backstop for a notification this
// process missed. A socket whose caller no longer reads its room closes with
// contracts.DocumentAdmissionRevokedCloseCode, on which the provider reconnects and the
// reconnect's admission decides again; a recheck whose read fails closes it too. A service with no
// request store (Deps.Request) admits no socket (errNoRequestStore), so it has none to recheck.

// documentSocket is one document socket this process serves: the room it joined, the caller it
// was admitted as, with its credential (SocketCaller.Credentialed), and the cancel of the request
// context ygo serves it on, which the schema switch (CloseDocumentSockets) and a recheck
// (recheckOnAccessChange) close it by, with a cause whose close code ygo sends. recheck holds at
// most one ask, from AccessChanged, that the socket read its room again.
type documentSocket struct {
	room    string
	caller  model.Actor
	close   context.CancelCauseFunc
	recheck chan struct{}
}

// AccessChanged asks every document socket this process serves to read its room again under its
// caller's viewer (recheckOnAccessChange): an access change was announced. It never waits, since
// it runs on the process's shared listener's goroutine (pglisten.Hub).
func (s *Service) AccessChanged() {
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
		if err := s.StillReads(ctx, socket.caller, socket.room); err != nil {
			if ctx.Err() == nil && !errors.Is(err, errAccessRevoked) {
				s.log().Warn("dispatch: close a document socket whose access recheck failed; the provider reconnects", "room", socket.room, "error", err)
			}
			socket.close(err)
			return
		}
	}
}

// StillReads answers whether caller, a document socket's caller with its credential
// (SocketCaller.Credentialed), still reads room: nil while it does, errAccessRevoked once room is a
// document it does not see, and the read's error when what it sees, or the room, cannot be read.
// What the caller sees is resolved again on the system store (socketViewer), the viewer the API
// resolves for a broker-issued token's caller, and a person's browser for a sign-in
// (model.BrowserActor); a caller who sees every project (open, in a deployment with no private
// project) reads every room, so the room is not read again. Any other's room is read on the
// request store under its viewer. With no request store it answers errNoRequestStore and reads
// nothing, as the admission does.
func (s *Service) StillReads(ctx context.Context, caller model.Actor, room string) error {
	if s.request == nil {
		return errNoRequestStore
	}
	viewer, err := s.socketViewer(ctx, caller)
	if err != nil {
		return err
	}
	if viewer.SeesEveryProject() {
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

// errAccessRevoked is the cause a document socket is closed with once its caller no longer reads
// its room. ygo reads CloseCode off the cause and sends the peer that close frame before it closes
// the connection.
var errAccessRevoked error = accessRevoked{}

// accessRevoked is that cause's type: an error whose CloseCode ygo sends.
type accessRevoked struct{}

func (accessRevoked) Error() string {
	return "the caller this document socket was admitted as no longer reads its document"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (accessRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
