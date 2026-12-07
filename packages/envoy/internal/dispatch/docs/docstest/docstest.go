// Package docstest holds the test side of a document peer and of a document service, for Dispatch
// tests in more than one package: Dial, which connects a docspeer.Peer through the shared wait and
// closes it when the test ends; the waits on a peer that fail the test by name (AwaitAwareness,
// AwaitText, AwaitAuthentication, Leave); and Shutdown, which shuts a document service down through
// the shared wait. The peer itself, which a program may link, is docspeer's. It is an ordinary
// package rather than a _test.go file because api, docs and cmd/dispatch cannot import one
// another's test helpers, and it imports none of them.
package docstest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Peer is a docspeer.Peer a test connected (Dial): it has every field and method of the client, and
// the waits below, which wait through the shared wait and fail the test by name.
type Peer struct {
	*docspeer.Peer
}

// Dial connects a peer to artifactID's room at url as docspeer.DialContext does, for a test: url is
// the document websocket's full address with its schema_version, header names the caller, and doc
// is the peer's copy of the document, a new one or the copy a reconnecting browser kept. The room's
// answer to the peer's ask arrives on Answers. The connection closes when t ends. The handshake
// carries no span of its own: the dial runs on a goroutine of its own and the test waits for its
// answer through the shared wait (testwait.Receive), so a room a loaded machine answers late still
// opens the peer, and one that never answers fails the test at the give-up naming the room's answer
// to the upgrade it waited for. The dial runs on a context t's cleanup cancels, which ends the
// handshake (docspeer.DialContext), and the cleanup waits for the dial to return and closes a peer
// it opened that the test no longer waited for, so no dial outlives the test.
func Dial(t testing.TB, url string, header http.Header, artifactID string, doc *crdt.Doc) *Peer {
	t.Helper()
	type dialed struct {
		peer *docspeer.Peer
		err  error
	}
	ctx, stop := context.WithCancel(context.Background())
	answered := make(chan dialed, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		peer, err := docspeer.DialContext(ctx, url, header, artifactID, doc)
		answered <- dialed{peer: peer, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-returned
		// An answer the test never took, its wait having given up first.
		select {
		case late := <-answered:
			if late.peer != nil {
				late.peer.Close()
			}
		default:
		}
	})
	got := testwait.Receive(t, fmt.Sprintf("document %s's room to answer the upgrade of %s", artifactID, url), answered)
	if got.err != nil {
		// Through Fatalf, which a caller that dials again overrides to take the refusal
		// (cmd/dispatch's lenientT).
		t.Fatalf("%v", got.err)
	}
	testcleanup.Add(t, got.peer.Close)
	return &Peer{Peer: got.peer}
}

// AwaitAwareness waits, through the shared wait, for the awareness states the room has sent this
// peer (AwarenessStates) to satisfy holds, and fails t naming the states it last read when they
// never do. When the peer's reader stops first (Ended), it returns an error naming the states and
// how the reader stopped (Ending).
func (p *Peer) AwaitAwareness(t testing.TB, holds func(map[uint64]json.RawMessage) bool) error {
	t.Helper()
	var ended error
	testwait.Until(t, "the awareness states the room sent the peer to hold what was awaited", func() (string, bool) {
		select {
		case <-p.Ended:
			// The reader has stopped, so these states are the last.
			final := p.AwarenessStates()
			if !holds(final) {
				ended = fmt.Errorf("%s before its awareness states held what was awaited; they hold %s", p.Ending(), docspeer.DescribeStates(final))
			}
			return docspeer.DescribeStates(final), true
		default:
		}
		states := p.AwarenessStates()
		return docspeer.DescribeStates(states), holds(states)
	})
	return ended
}

// WaitForText is docspeer's WaitForText for a render that takes this package's Peer.
// A row moved onto the shared wait calls AwaitText; this form goes with its last caller.
func (p *Peer) WaitForText(render func(*Peer) string, want string, within time.Duration) error {
	return p.Peer.WaitForText(func(*docspeer.Peer) string { return render(p) }, want, within)
}

// AwaitText asks the room for its document until render, which renders the peer's copy, answers
// want, asking again each time the room has answered. It waits through the shared wait, and fails
// t naming the copy's last render when the room never sends want. When the peer's reader stops
// first (Ended), it returns an error naming the copy's render and how the reader stopped (Ending).
func (p *Peer) AwaitText(t testing.TB, render func(*Peer) string, want string) error {
	t.Helper()
	var failed error
	got, asked := render(p), false
	testwait.Until(t, fmt.Sprintf("the peer's copy of the document to render %q", want), func() (string, bool) {
		select {
		case <-p.Ended:
			// The reader has stopped, so this render is the last.
			if got = render(p); got != want {
				failed = fmt.Errorf("%s before the room sent the document: its copy renders %q, want %q", p.Ending(), got, want)
			}
			return got, true
		default:
		}
		select {
		case <-p.Answers:
			got, asked = render(p), false
		default:
		}
		if got == want {
			return got, true
		}
		if asked {
			return got, false
		}
		if err := p.AskForDocument(); err != nil {
			failed = fmt.Errorf("ask the room for the document: %w", err)
			return got, true
		}
		asked = true
		return got, false
	})
	return failed
}

// AwaitAuthentication sends the room token (SendAuthToken), as Authenticate does, and waits through
// the shared wait for the answer: the scope the room granted, "read-write" or "readonly", or an
// error naming its refusal. It fails t when the room never answers. When the peer's reader stops
// first (Ended) with no answer read, it returns an error naming how the reader stopped (Ending).
func (p *Peer) AwaitAuthentication(t testing.TB, token string) (string, error) {
	t.Helper()
	if err := p.SendAuthToken(token); err != nil {
		return "", err
	}
	var reply docspeer.AuthReply
	ended := false
	testwait.Until(t, "the room's answer to the auth token", func() (string, bool) {
		select {
		case reply = <-p.AuthReplies:
			return "an answer", true
		case <-p.Ended:
			// The reader hands on every answer it read before it stops and Ended closes, so an
			// answer the room sent before its close is taken here, not reported as the close.
			select {
			case reply = <-p.AuthReplies:
			default:
				ended = true
			}
			return "the reader's stop", true
		default:
			return "no answer", false
		}
	})
	if ended {
		return "", fmt.Errorf("%s before the room answered the auth token", p.Ending())
	}
	return reply.Scope()
}

// Leave ends the peer's connection as a browser's page does when it closes: a close frame behind
// every frame the peer sent (SendClose), the room's close in answer, awaited through the shared
// wait, and then the connection's close. The room has read every frame the peer sent once it
// answers, so a test that reads what a departing peer typed last leaves with Leave; Close drops
// the connection as a lost network does, and the room can then drop the frames it had not read
// (docspeer's Close). A room that never answers fails t naming the wait. A peer whose connection
// has already ended leaves at once.
func (p *Peer) Leave(t testing.TB) {
	t.Helper()
	deadline, _ := testwait.GiveUpAt(t)
	// A close that cannot be written finds the connection closing or ended, and the reader's end,
	// which the wait below reads, follows either way (SendClose).
	_ = p.SendClose(deadline)
	testwait.Receive(t, "the room to answer the peer's close frame with its own", p.Ended)
	p.Close()
}

// Shutdown shuts service, a docs.Service, down on ctx, as a test's cleanup does once the test is
// over, and answers Shutdown's error. Shutdown joins the service's room workers, its settlements,
// its evictions, its compaction worker and its awareness relay's sends, and the last of these
// waits on no context, so the call runs through the shared wait: a join that never returns fails
// the test naming the shutdown rather than hanging the binary to its timeout. The service is taken
// by its method because this package imports no docs package (see the package comment).
func Shutdown(t testing.TB, ctx context.Context, service interface{ Shutdown(context.Context) error }) error {
	t.Helper()
	var err error
	testwait.Returns(t, "the document service's shutdown to return", func() { err = service.Shutdown(ctx) })
	return err
}
