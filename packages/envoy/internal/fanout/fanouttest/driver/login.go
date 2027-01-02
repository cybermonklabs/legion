package driver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/redirects"
	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

// Login is how the sessions sign in at the real auth service. Auth is its address. Pod is the file with the token of
// one pod, which each session shows for its own. Registrar is the file with the token of an account that may register
// sessions for that pod. Where it is empty, the sessions are registered already.
//
// The auth service gives the tokens of one address out slowly. ProxyHeader is the header in which it reads the address
// of a caller behind a proxy. With it, each session names an address of its own, as if each had its own machine.
type Login struct {
	Auth, Pod, Registrar, ProxyHeader string
}

type ownAddress struct {
	header, address string
	to              http.RoundTripper
}

func (o ownAddress) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(o.header, o.address)
	return o.to.RoundTrip(r)
}

func (l *Login) http(session string) *http.Client {
	client := cipherclient.HTTPClient()
	if l.ProxyHeader != "" {
		name := sha256.Sum256([]byte(session))
		address := netip.AddrFrom16([16]byte(append([]byte{0xfd}, name[:15]...)))
		client.Transport = ownAddress{l.ProxyHeader, address.String(), cmp.Or(client.Transport, http.DefaultTransport)}
	}
	return client
}

const (
	podSessionsPath   = "/v1/oauth/exchange/pod-sessions"
	registersAtOnce   = 32
	registrationLimit = 30 * time.Second
	nativePath        = "native"
)

func (l *Login) registers(ctx context.Context, sessions []*session) error {
	if l == nil || l.Registrar == "" {
		return nil
	}
	if err := cipheraddr.New(l.Auth).RefuseProxiedLocalhost("-auth"); err != nil {
		return err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var all sync.WaitGroup
	waiting := make(chan *session)
	for range registersAtOnce {
		all.Go(func() {
			for s := range waiting {
				if err := l.register(ctx, s.name); err != nil {
					stop(fmt.Errorf("register %s at the auth service: %w", s.name, err))
				}
			}
		})
	}
	for _, s := range sessions {
		select {
		case waiting <- s:
		case <-ctx.Done():
		}
	}
	close(waiting)
	all.Wait()
	return context.Cause(ctx)
}

func (l *Login) register(ctx context.Context, session string) error {
	pod, err := os.ReadFile(l.Pod)
	if err != nil {
		return err
	}
	registrar, err := os.ReadFile(l.Registrar)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"pod_token": strings.TrimSpace(string(pod)), "session": session})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, registrationLimit)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(l.Auth, "/")+podSessionsPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(registrar)))
	response, err := redirects.Refused(l.http(session)).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		said, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("%s: %s", response.Status, strings.TrimSpace(string(said)))
	}
	return nil
}

const slowSignIn = 5 * time.Second

type lastSaid struct {
	slog.Handler
	said atomic.Pointer[string]
}

func (l *lastSaid) Enabled(context.Context, slog.Level) bool { return true }

func (l *lastSaid) Handle(ctx context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			l.says(a.Value.String())
		}
		return true
	})
	if !l.Handler.Enabled(ctx, r.Level) {
		return nil
	}
	return l.Handler.Handle(ctx, r)
}

func (l *lastSaid) says(reason string) { l.said.Store(&reason) }

type signIn struct {
	session string
	client  *cipherclient.Client
	option  nats.Option
	keeper  natscred.Keeper
	stop    context.CancelFunc
	over    chan struct{}
}

func (s *session) signsIn(ctx context.Context) (*signIn, error) {
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	log := &lastSaid{Handler: s.d.log.Handler()}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(s.d.cfg.Login.Auth), Key: key, Subject: cipherclient.NewProjectedToken(s.d.cfg.Login.Pod),
		Session: s.name, Paths: []string{"legacy", nativePath}, NoLauncherCredential: true, HTTP: s.d.cfg.Login.http(s.name), Log: slog.New(log),
	})
	if err != nil {
		return nil, err
	}
	in, hasRights := &signIn{session: s.name, client: client, over: make(chan struct{})}, make(chan struct{})
	in.option, in.keeper = natscred.Session(client)
	running, stop := context.WithCancel(s.d.ctx)
	in.stop = stop
	first := sync.OnceFunc(func() { close(hasRights) })
	var ended error
	go func() {
		defer close(in.over)
		ended = client.Run(running, func(_ context.Context, token *cipherclient.Token) error {
			rights, err := in.rights(token)
			if err != nil {
				log.says(err.Error())
				s.hears(time.Now(), "no rights", err.Error())
				return nil
			}
			s.givenRights(rights)
			first()
			return nil
		})
		if ended != nil {
			s.hears(time.Now(), "no login", ended.Error())
		}
	}()
	for slow := s.d.slow(); ; {
		select {
		case <-hasRights:
			return in, nil
		case <-slow:
			about := "the auth service has not answered"
			if said := log.said.Load(); said != nil {
				about = *said
			}
			s.hears(time.Now(), "no login yet", about)
		case <-in.over:
			stop()
			return nil, cmp.Or(ended, ctx.Err(), errors.New("the login has ended"))
		case <-ctx.Done():
			in.ends()
			return nil, ctx.Err()
		}
	}
}

func (i *signIn) rights(token *cipherclient.Token) (nativeclient.Rights, error) {
	if token.Path != nativePath {
		return nativeclient.Rights{}, fmt.Errorf("the auth service names the path %q for the session, and not %q: %s", token.Path, nativePath, token.PathProblem)
	}
	answer, err := token.Authority()
	if err != nil {
		return nativeclient.Rights{}, err
	}
	rights, err := nativeclient.NewRights(i.session, answer, i.option)
	if token.PathPlace != nil {
		place := uint64(*token.PathPlace)
		rights.PathChange = &place
	}
	return rights, err
}

func (i *signIn) ends() {
	if i != nil {
		i.stop()
		<-i.over
	}
}

func (s *session) givesRights() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.login != nil:
		s.login.client.Wake()
	case s.client != nil:
		s.client.SetRights(s.rights)
	}
}

func (s *session) givenRights(rights nativeclient.Rights) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rights = rights
	if s.client != nil {
		s.client.SetRights(rights)
	}
}

func madeRights(session string) (nativeclient.Rights, error) {
	rights, err := nativeclient.NewRights(session, native.TokenAnswer{
		Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:driver@example.com", Member: native.TokenMemberFull,
	})
	rights.PathChange = new(uint64)
	return rights, err
}
