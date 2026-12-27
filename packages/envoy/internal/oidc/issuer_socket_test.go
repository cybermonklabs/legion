package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

type issuerSocket struct {
	path                  string
	server                *httptest.Server
	discoveries, keyReads atomic.Int64
}

func serveIssuerSocket(t *testing.T, issuer *oidctest.Issuer) *issuerSocket {
	t.Helper()
	socket := &issuerSocket{path: testtmp.Socket(t, "issuer.sock")}
	listener, err := net.Listen("unix", socket.path)
	if err != nil {
		t.Fatalf("listen on the issuer's socket: %v", err)
	}
	socket.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			socket.discoveries.Add(1)
		case "/keys":
			socket.keyReads.Add(1)
		}
		issuer.ServeHTTP(w, r)
	}))
	_ = socket.server.Listener.Close()
	socket.server.Listener = listener
	socket.server.Start()
	t.Cleanup(socket.server.Close)
	return socket
}

func (s *issuerSocket) reads() [2]int {
	return [2]int{int(s.discoveries.Load()), int(s.keyReads.Load())}
}

func machineVerifiers(t *testing.T, issuer *oidctest.Issuer, options ...LazyOption) *VerifierSet {
	t.Helper()
	return NewVerifierSet([]NamedIssuer{{Name: "machine", URL: issuer.URL()}}, testAudience, append(options, WithWaitArm(testwait.BoundArm(t)))...)
}

func machineToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key) string {
	t.Helper()
	return issuer.Mint(t, key, issuer.Claims(testSubject, testAudience))
}

func discoveryDocument(issuer, jwksURI string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": jwksURI})
	})
}

func TestAnIssuersSocketCarriesItsDiscoveryAndEachReadOfItsKeys(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	first, rotated := sharedIssuerKey(t, "key-a"), sharedIssuerKey(t, "key-b")
	issuer.Publish(first)
	socket := serveIssuerSocket(t, issuer)
	sockets := map[string]string{issuer.URL(): socket.path}
	set := machineVerifiers(t, issuer, WithIssuerSockets(sockets))
	clear(sockets)
	verify := func(key *oidctest.Key) {
		t.Helper()
		name, claims, err := set.Verify(testwait.Context(t), machineToken(t, issuer, key))
		if err != nil || name != "machine" || claims.Subject != testSubject || claims.Issuer != issuer.URL() {
			t.Fatalf("Verify(a token under %s) = %q, %+v, %v; want machine, %s and the issuer's own URL", key.KeyID(), name, claims, err, testSubject)
		}
	}
	verify(first)
	issuer.Publish(rotated)
	verify(rotated)
	want := [2]int{1, 2}
	if through, all := socket.reads(), reads(issuer); through != want || all != want {
		t.Fatalf("the socket carried %v of the %v discovery and key reads the issuer answered, want all of %v: one discovery and a key read for each key", through, all, want)
	}
}

func TestAStoppedIssuerSocketIsNotReplacedByTheIssuersAddress(t *testing.T) {
	t.Parallel()
	first, rotated := sharedIssuerKey(t, "key-a"), sharedIssuerKey(t, "key-b")
	refused := func(t *testing.T, issuer *oidctest.Issuer, set *VerifierSet, key *oidctest.Key) {
		t.Helper()
		before := reads(issuer)
		if _, _, err := set.Verify(testwait.Context(t), machineToken(t, issuer, key)); !errors.Is(err, ErrIssuerUnavailable) {
			t.Fatalf("Verify with the issuer's socket stopped = %v, want ErrIssuerUnavailable", err)
		}
		if after := reads(issuer); after != before {
			t.Fatalf("with its socket stopped the issuer's discovery and key reads went from %v to %v, want none at its address", before, after)
		}
		if _, _, err := machineVerifiers(t, issuer).Verify(testwait.Context(t), machineToken(t, issuer, key)); err != nil {
			t.Fatalf("Verify at the issuer's address = %v, want it verified: the address must answer for this test to show no fallback", err)
		}
	}
	t.Run("before its discovery", func(t *testing.T) {
		issuer := oidctest.New(t)
		issuer.Publish(first)
		socket := serveIssuerSocket(t, issuer)
		socket.server.Close()
		refused(t, issuer, machineVerifiers(t, issuer, WithIssuerSockets(map[string]string{issuer.URL(): socket.path})), first)
	})
	t.Run("before a later read of its keys", func(t *testing.T) {
		issuer := oidctest.New(t)
		issuer.Publish(first)
		socket := serveIssuerSocket(t, issuer)
		set := machineVerifiers(t, issuer, WithIssuerSockets(map[string]string{issuer.URL(): socket.path}))
		if _, _, err := set.Verify(testwait.Context(t), machineToken(t, issuer, first)); err != nil {
			t.Fatalf("Verify while the socket serves: %v", err)
		}
		socket.server.Close()
		issuer.Publish(rotated)
		refused(t, issuer, set, rotated)
		if _, _, err := set.Verify(testwait.Context(t), machineToken(t, issuer, first)); err != nil {
			t.Fatalf("Verify(a token under a key already read) with the socket stopped = %v, want it verified", err)
		}
	})
}

func TestAnIssuerReadThroughASocketIsAnsweredFromItsOwnOriginAlone(t *testing.T) {
	t.Parallel()
	key := sharedIssuerKey(t, "key-a")
	advertise := func(jwksURI func(issuer, other string) string) func(issuer, other *oidctest.Issuer) {
		return func(issuer, other *oidctest.Issuer) {
			issuer.Handle("GET /.well-known/openid-configuration", discoveryDocument(issuer.URL(), jwksURI(issuer.URL(), other.URL())))
		}
	}
	for _, c := range []struct {
		name       string
		misdirect  func(issuer, other *oidctest.Issuer)
		discovered bool
	}{
		{name: "keys on another port", misdirect: advertise(func(_, other string) string { return other + "/keys" })},
		{name: "keys under another host name", misdirect: advertise(func(issuer, _ string) string { return strings.Replace(issuer, "127.0.0.1", "localhost", 1) + "/keys" })},
		{name: "keys under another scheme", misdirect: advertise(func(issuer, _ string) string { return strings.Replace(issuer, "http:", "https:", 1) + "/keys" })},
		{name: "keys redirected to another address", discovered: true, misdirect: func(issuer, other *oidctest.Issuer) {
			issuer.Handle("GET /keys", http.RedirectHandler(other.URL()+"/moved/keys", http.StatusFound))
		}},
		{name: "keys redirected at the issuer's own address", discovered: true, misdirect: func(issuer, _ *oidctest.Issuer) {
			issuer.Handle("GET /keys", http.RedirectHandler("/moved/keys", http.StatusFound))
		}},
		{name: "a discovery document redirected to another address", misdirect: func(issuer, other *oidctest.Issuer) {
			moved := discoveryDocument(issuer.URL(), issuer.URL()+"/keys")
			issuer.Handle("GET /moved/discovery", moved)
			other.Handle("GET /moved/discovery", moved)
			issuer.Handle("GET /.well-known/openid-configuration", http.RedirectHandler(other.URL()+"/moved/discovery", http.StatusFound))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer, other := oidctest.New(t), oidctest.New(t)
			issuer.Publish(key)
			other.Publish(key)
			moved := http.StripPrefix("/moved", other)
			issuer.Handle("GET /moved/keys", moved)
			other.Handle("GET /moved/keys", moved)
			c.misdirect(issuer, other)
			set := machineVerifiers(t, issuer, WithIssuerSockets(map[string]string{issuer.URL(): serveIssuerSocket(t, issuer).path}))
			if _, _, err := set.Verify(testwait.Context(t), machineToken(t, issuer, key)); !errors.Is(err, ErrIssuerUnavailable) {
				t.Fatalf("Verify = %v, want ErrIssuerUnavailable", err)
			}
			if set.Discovered() != c.discovered {
				t.Fatalf("Discovered() = %t, want %t", set.Discovered(), c.discovered)
			}
			if got := reads(other); got != [2]int{} {
				t.Fatalf("another issuer answered %v discovery and key reads, want none", got)
			}
		})
	}
}

func TestAnIssuerWithNoSocketIsReadAtItsAddressBesideOneWithASocket(t *testing.T) {
	t.Parallel()
	machine, ordinary, elsewhere := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	key := sharedIssuerKey(t, "key-a")
	elsewhere.Publish(key)
	ordinary.Handle("GET /.well-known/openid-configuration", discoveryDocument(ordinary.URL(), elsewhere.URL()+"/keys"))
	socket := serveIssuerSocket(t, machine)
	set := NewVerifierSet([]NamedIssuer{{Name: "machine", URL: machine.URL()}, {Name: "ordinary", URL: ordinary.URL()}}, testAudience,
		WithIssuerSockets(map[string]string{machine.URL(): socket.path}), WithWaitArm(testwait.BoundArm(t)))
	if name, _, err := set.Verify(testwait.Context(t), machineToken(t, ordinary, key)); err != nil || name != "ordinary" {
		t.Fatalf("Verify(a token of the issuer with no socket, its keys at another origin) = %q, %v; want ordinary", name, err)
	}
	if fetches, through := elsewhere.JWKSFetches(), socket.reads(); fetches != 1 || through != [2]int{} {
		t.Fatalf("the advertised key set was read %d times and the other issuer's socket %v, want once and never", fetches, through)
	}
}

func TestEachReaderOfAnIssuerReadsItThroughItsSocket(t *testing.T) {
	t.Parallel()
	key := sharedIssuerKey(t, "key-a")
	for name, verify := range map[string]func(ctx context.Context, issuer, token string, options ...LazyOption) error{
		"NewKeys": func(ctx context.Context, issuer, token string, options ...LazyOption) error {
			keys, err := NewKeys(ctx, issuer, options...)
			if err != nil {
				return err
			}
			_, err = NewWithKeys(issuer, testAudience, keys).Verify(ctx, token)
			return err
		},
		"NewIssuerSet": func(ctx context.Context, issuer, token string, options ...LazyOption) error {
			set := NewIssuerSet([]NamedIssuer{{URL: issuer}}, 0, options...)
			_, err := NewWithKeys(issuer, testAudience, setKeys{set: set, url: issuer}).Verify(ctx, token)
			return err
		},
		"NewCodeFlow": func(ctx context.Context, issuer, token string, options ...LazyOption) error {
			flow, err := NewCodeFlow(issuer, testAudience, "client-secret", "", options...).discovery.discover(ctx)
			if err != nil {
				return err
			}
			_, err = flow.verifier.Verify(ctx, token)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			issuer := oidctest.New(t)
			issuer.Publish(key)
			socket := serveIssuerSocket(t, issuer)
			if err := verify(testwait.Context(t), issuer.URL(), machineToken(t, issuer, key), WithIssuerSockets(map[string]string{issuer.URL(): socket.path}), WithWaitArm(testwait.BoundArm(t))); err != nil {
				t.Fatalf("verify a token of the issuer: %v", err)
			}
			want := [2]int{1, 1}
			if through, all := socket.reads(), reads(issuer); through != want || all != want {
				t.Fatalf("the socket carried %v of the %v discovery and key reads the issuer answered, want all of %v", through, all, want)
			}
		})
	}
}

func TestAReadThroughASocketThatIsNeverAnsweredEndsAtItsBound(t *testing.T) {
	t.Parallel()
	key := sharedIssuerKey(t, "key-a")
	for _, c := range []struct {
		name  string
		hold  func(t *testing.T, issuer *oidctest.Issuer)
		held  [2]int
		bound time.Duration
	}{
		{name: "discovery", hold: func(t *testing.T, issuer *oidctest.Issuer) { issuer.HoldDiscovery(t) }, held: [2]int{1, 0}, bound: discoveryAttemptTimeout},
		{name: "keys", hold: func(t *testing.T, issuer *oidctest.Issuer) { issuer.HoldKeys(t) }, held: [2]int{1, 1}, bound: DefaultKeysFetchTimeout},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer := oidctest.New(t)
			issuer.Publish(key)
			socket := serveIssuerSocket(t, issuer)
			c.hold(t, issuer)
			fake := clocktest.New(time.Now())
			verifier := NewLazyVerifier(issuer.URL(), testAudience, WithIssuerSockets(map[string]string{issuer.URL(): socket.path}), WithWaitArm(fake.WithTimeout))
			token := machineToken(t, issuer, key)
			answered := make(chan error, 1)
			go func() {
				_, err := verifier.Verify(context.Background(), token)
				answered <- err
			}()
			testwait.Until(t, "the read to reach the issuer that holds it", func() ([2]int, bool) {
				got := reads(issuer)
				return got, got == c.held
			})
			fake.Advance(c.bound)
			if err := testwait.Receive(t, "the held read to end at its bound", answered); !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Verify past the bound of a read the issuer never answers = %v, want ErrIssuerUnavailable and context.DeadlineExceeded", err)
			}
		})
	}
}
