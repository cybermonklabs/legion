package docstest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type Peer struct {
	*docspeer.Peer
}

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
		t.Fatalf("%v", got.err)
	}
	testcleanup.Add(t, got.peer.Close)
	if end, bounded := testwait.ReadingContext(t).Deadline(); bounded {
		if err := got.peer.SetWriteDeadline(end); err != nil {
			t.Fatalf("set the write deadline of the peer of document %s: %v", artifactID, err)
		}
	}
	return &Peer{Peer: got.peer}
}

func (p *Peer) AwaitAwareness(t testing.TB, holds func(map[uint64]json.RawMessage) bool) error {
	t.Helper()
	var ended error
	testwait.Until(t, "the awareness states the room sent the peer to hold what was awaited", func() (string, bool) {
		select {
		case <-p.Ended:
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

func (p *Peer) WaitForText(render func(*Peer) string, want string, within time.Duration) error {
	return p.Peer.WaitForText(func(*docspeer.Peer) string { return render(p) }, want, within)
}

func (p *Peer) AwaitText(t testing.TB, render func(*Peer) string, want string) error {
	t.Helper()
	var failed error
	got, asked := render(p), false
	testwait.Until(t, fmt.Sprintf("the peer's copy of the document to render %q", want), func() (string, bool) {
		select {
		case <-p.Ended:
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

func Shutdown(t testing.TB, ctx context.Context, service interface{ Shutdown(context.Context) error }) error {
	t.Helper()
	var err error
	testwait.Returns(t, "the document service's shutdown to return", func() { err = service.Shutdown(ctx) })
	return err
}
