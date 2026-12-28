package rolemailruns_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/rolemailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// library is the Go library behind the runs' seam.
type library struct {
	out     *rolemailruns.Outside
	session *nativeclient.Session

	mu     sync.Mutex
	down   bool
	events *nativeclient.Events
}

func startLibrary(out *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
	l := &library{out: out}
	roles := make([]nativeclient.Role, len(env.Roles))
	for i, r := range env.Roles {
		roles[i] = nativeclient.Role(r)
	}
	session, err := nativeclient.Start(nativeclient.Config{
		Session: env.Session, ClientInstanceID: env.Process, PreviousSession: env.Previous,
		Roles: roles, Host: l, Rights: rights(env.Rights), Dial: l.dial,
		Presence: func() native.Presence {
			return native.Presence{Plugin: "runs", PluginVersion: "1", MachineID: "runs", Host: "runs", Dir: "/runs", Title: "runs"}
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		panic(err)
	}
	l.session = session
	return l
}

// rights are those that the runs name: the name is the text that states them.
func rights(name string) nativeclient.Rights {
	return nativeclient.Rights{Context: contexts[name], Authority: name}
}

var contexts = map[string]string{
	"full": strings.Repeat("a", 64), "other": strings.Repeat("b", 64), "narrow": strings.Repeat("c", 64),
}

type connection struct {
	l      *library
	mu     sync.Mutex
	closed bool
}

func (l *library) dial(_ context.Context, r nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return nil, errors.New("the server is not there")
	}
	l.events = &events
	return &connection{l: l}, nil
}

type pending chan []byte

func (p pending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p:
		return raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	}
}

func (c *connection) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
}

func (c *connection) Send(subject string, header nats.Header, body []byte) (nativeclient.Pending, error) {
	p := make(pending, 1)
	answer := func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.closed {
			select {
			case p <- raw:
			default:
			}
		}
	}
	parts := strings.Split(subject, ".")
	verb := parts[3]
	if verb != native.HeartbeatVerb {
		name := header.Get(nativeclient.HeaderRoleAuthority)
		if parts[len(parts)-1] != contexts[name] {
			name = "a header that does not match its subject"
		}
		c.l.out.Call(verb, name, body, answer)
		return p, nil
	}
	request, err := native.DecodeHeartbeatRequest(body, parts[5])
	if err != nil {
		panic(err)
	}
	c.l.out.Heartbeat(request.End != "", func(b rolemailruns.Beat, retry time.Duration) {
		a := native.HeartbeatAnswer{RequestID: request.RequestID}
		switch b {
		case rolemailruns.Stands:
			a.Presence = native.HeartbeatPresenceStands
		case rolemailruns.Ended:
			a.Presence = native.HeartbeatPresenceEnded
		case rolemailruns.Unavailable:
			a.Refusal = &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: uint64(retry.Milliseconds())}
		case rolemailruns.Refused:
			a.Refusal = &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}
		default:
			answer([]byte(`{"a later form":1}`))
			return
		}
		raw, err := native.EncodeHeartbeatAnswer(a)
		if err != nil {
			panic(err)
		}
		answer(raw)
	})
	return p, nil
}

func (l *library) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	said := func(a rolemailruns.Answer) int {
		switch a {
		case rolemailruns.NotNow:
			return int(answer(nativeclient.NotNow))
		case rolemailruns.Never:
			return int(answer(nativeclient.Never("the host refuses it")))
		}
		return int(answer(nativeclient.Handled))
	}
	given := false
	if role := rolemailruns.Role(item.Role); item.Copy == nil {
		given = l.out.Gap(role, uint64(item.Gap.UnixMilli()), int(item.PutOffs), said)
	} else {
		given = l.out.Handle(role, native.RoleMailCopy{Copy: item.Copy.ID}, int(item.PutOffs), said)
	}
	if !given {
		return errors.New("the host is not there")
	}
	return nil
}

func (l *library) Tell(w nativeclient.Word) {
	if w.Role == (nativeclient.Role{}) {
		return
	}
	for kind, told := range map[nativeclient.WordKind]rolemailruns.Told{
		nativeclient.WordHeld: rolemailruns.ToldHeld, nativeclient.WordPending: rolemailruns.ToldPending,
		nativeclient.WordLost: rolemailruns.ToldLost, nativeclient.WordNotAllowed: rolemailruns.ToldNotAllowed,
		nativeclient.WordNewerFormat: rolemailruns.ToldNewer, nativeclient.WordStill: rolemailruns.ToldSilent,
	} {
		if w.Kind == kind {
			l.out.Tell(rolemailruns.Role(w.Role), told)
		}
	}
}

func (l *library) Claim(r rolemailruns.Role, byForce bool) {
	_ = l.session.Claim(nativeclient.Role(r), byForce)
}
func (l *library) Release(r rolemailruns.Role)  { l.session.Release(nativeclient.Role(r)) }
func (l *library) HandBack(r rolemailruns.Role) { l.session.HandBack(nativeclient.Role(r)) }

func (l *library) Rights(name string) {
	l.mu.Lock()
	l.down = false
	l.mu.Unlock()
	l.session.SetRights(rights(name))
}

func (l *library) Down() {
	l.mu.Lock()
	l.down = true
	events := l.events
	l.mu.Unlock()
	if events != nil {
		events.Lost(errors.New("the connection broke"))
	}
}

func (l *library) Up() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
}

func (l *library) Push(body []byte) {
	l.mu.Lock()
	events, down := l.events, l.down
	l.mu.Unlock()
	if events != nil && !down {
		events.Push(body)
	}
}

func (l *library) Stop()  { go l.session.End(context.Background()) }
func (l *library) Crash() { go l.session.Close() }

func init() { realClient = startLibrary }
