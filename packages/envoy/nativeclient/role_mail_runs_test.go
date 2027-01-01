package nativeclient_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailruns"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

type runsClient struct {
	out     *rolemailruns.Outside
	session *nativeclient.Session
	rights  map[string]nativeclient.Rights
	hears   func(verb string, body, raw []byte)

	mu     sync.Mutex
	down   bool
	events *nativeclient.Events
}

func startRunsClient(t testing.TB) rolemailruns.Start {
	return startHearingClient(t, func(string, []byte, []byte) {})
}

func startHearingClient(t testing.TB, hears func(verb string, body, raw []byte)) rolemailruns.Start {
	return func(out *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
		return newRunsClient(t, out, env, hears)
	}
}

func newRunsClient(t testing.TB, out *rolemailruns.Outside, env rolemailruns.Env, hears func(verb string, body, raw []byte)) *runsClient {
	l := &runsClient{out: out, rights: runsRights(env.Session), hears: hears}
	roles := make([]nativeclient.Role, len(env.Roles))
	for i, r := range env.Roles {
		roles[i] = nativeclient.Role(r)
	}
	session, err := nativeclient.StartWatched(t, nativeclient.Config{
		Session: env.Session, ClientInstanceID: env.Process, PreviousSession: env.Previous,
		Roles: roles, Host: l, Rights: l.rights[env.Rights], Dial: l.dial,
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

func runsRights(session string) map[string]nativeclient.Rights {
	all := map[string]nativeclient.Rights{}
	for name, scope := range map[string]native.TokenAnswer{
		"full":   {Projects: []string{"ACME", "OPS", "SECRET"}},
		"other":  {Projects: []string{"ACME", "OPS", "SECRET"}, BindingGeneration: 1},
		"narrow": {Projects: []string{"ACME"}},
	} {
		scope.Scope, scope.OnBehalfOf = native.RoleScopeNamed, "service:runs"
		rights, err := nativeclient.NewRights(session, scope)
		if err != nil {
			panic(err)
		}
		all[name] = rights
	}
	return all
}

func (l *runsClient) nameOf(context, authority string) string {
	for name, r := range l.rights {
		if r.Context == context && r.Authority == authority {
			return name
		}
	}
	return "a header that does not match its subject"
}

type runsConnection struct {
	l      *runsClient
	mu     sync.Mutex
	closed bool
}

func (l *runsClient) dial(_ context.Context, r nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return nil, errors.New("the server is not there")
	}
	l.events = &events
	return &runsConnection{l: l}, nil
}

type runsPending chan []byte

func (p runsPending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p:
		return raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	}
}

func (c *runsConnection) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
}

func (c *runsConnection) Send(subject string, header nats.Header, body []byte, _ string) (nativeclient.Pending, error) {
	p := make(runsPending, 1)
	parts := strings.Split(subject, ".")
	verb := parts[3]
	answer := func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.closed {
			select {
			case p <- raw:
				c.l.hears(verb, body, raw)
			default:
			}
		}
	}
	if verb != native.HeartbeatVerb {
		c.l.out.Call(verb, c.l.nameOf(parts[len(parts)-1], header.Get(native.RoleAuthorityHeader)), body, answer)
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

func (l *runsClient) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	said := func(a rolemailruns.Answer) int {
		switch a {
		case rolemailruns.NotNow:
			return int(answer(nativeclient.NotNow))
		case rolemailruns.Never:
			return int(answer(nativeclient.Never))
		}
		return int(answer(nativeclient.Handled))
	}
	given := false
	switch role := rolemailruns.Role(item.Role); {
	case item.Unreadable != nil:
		answer(nativeclient.Handled)
		given = true
	case item.Copy == nil:
		given = l.out.Gap(role, uint64(item.Gap.UnixMilli()), int(item.PutOffs), said)
	default:
		given = l.out.Handle(role, native.RoleMailCopy{
			Copy: item.Copy.ID, FirstAt: uint64(item.Copy.StoredAt.UnixMilli()), Repeat: item.Copy.Repeat, PublicationDigest: item.Copy.Digest,
			OriginSubject: item.Copy.OriginSubject, OriginProject: item.Copy.OriginProject, Body: item.Copy.Body,
		}, int(item.PutOffs), said)
	}
	if !given {
		return errors.New("the host is not there")
	}
	return nil
}

func (l *runsClient) Tell(w nativeclient.Word) {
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

func (l *runsClient) Claim(r rolemailruns.Role, byForce bool) {
	_ = l.session.Claim(nativeclient.Role(r), byForce)
}
func (l *runsClient) Release(r rolemailruns.Role)  { l.session.Release(nativeclient.Role(r)) }
func (l *runsClient) HandBack(r rolemailruns.Role) { l.session.HandBack(nativeclient.Role(r)) }

func (l *runsClient) Rights(name string) {
	l.mu.Lock()
	l.down = false
	l.mu.Unlock()
	l.session.SetRights(l.rights[name])
}

func (l *runsClient) Down() {
	l.mu.Lock()
	l.down = true
	events := l.events
	l.mu.Unlock()
	if events != nil {
		events.Lost(errors.New("the connection broke"))
	}
}

func (l *runsClient) Up() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
}

func (l *runsClient) Push(body []byte) {
	l.mu.Lock()
	events, down := l.events, l.down
	l.mu.Unlock()
	if events != nil && !down {
		events.Push(body)
	}
}

func (l *runsClient) Stop(within time.Duration) {
	go func() {
		ctx := context.Background()
		if within > 0 {
			bounded, cancel := context.WithTimeout(ctx, within)
			defer cancel()
			ctx = bounded
		}
		l.session.End(ctx)
	}()
}

func (l *runsClient) Crash() { go l.session.Close() }

var everyCall = nativeclient.EverySearch

func TestEveryFaultRunHoldsOnTheLibraryEvenScripts(t *testing.T) {
	t.Parallel()
	playEverySecondScript(t, 0)
}

func TestEveryFaultRunHoldsOnTheLibraryOddScripts(t *testing.T) {
	t.Parallel()
	playEverySecondScript(t, 1)
}

func playEverySecondScript(t *testing.T, first int) {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/role-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := rolemailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	mine := map[string]bool{}
	for i := first; i < len(runs.Scripts); i += 2 {
		mine[runs.Scripts[i].Name] = true
	}
	base := func(s rolemailruns.Script) rolemailruns.Outcome {
		return rolemailruns.Play(t, runs, rolemailruns.Run{Script: s}, 10*time.Second, startRunsClient(t))
	}
	single, calls := runs.Single, "the calls that the file names"
	if *everyCall {
		single, calls = runs.Every, "every call that goes out"
	}
	search := nativeclient.NewSearch(t, "each fault at %s, and the stuck and the mixed runs, of every second script", calls)
	for kind, list := range map[string][]rolemailruns.Run{
		"single": single(base), "stuck": runs.StuckRuns(), "mixed": runs.MixedRuns(),
	} {
		t.Run(kind, func(t *testing.T) {
			for _, run := range list {
				if !mine[run.Script.Name] {
					continue
				}
				t.Run(run.String(), func(t *testing.T) {
					t.Parallel()
					ends, start := search.Part(), startRunsClient(search.Listens(t, run.String()))
					out := rolemailruns.Play(t, runs, run, 10*time.Second, start)
					for tries := 1; *everyCall && out.Missed && tries < 20; tries++ {
						out = rolemailruns.Play(t, runs, run, 10*time.Second, start)
					}
					if *everyCall && out.Missed && len(out.Broken) == 1 {
						ends()
						t.Skip("the call that the fault is for did not go out in 20 plays")
					}
					search.Plays.Add(1)
					for _, what := range out.Broken {
						search.Complains(t, 1, what, run.String()+"\n"+strings.Join(out.Log, "\n"))
					}
					ends()
				})
			}
		})
	}
}
