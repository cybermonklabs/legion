package oidc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

func TestCodeFlowExchangeReadsOnlyAnOutageAsTheIssuerUnavailable(t *testing.T) {
	for _, c := range []struct {
		name        string
		fail        func(issuer *oidctest.Issuer)
		unavailable bool
	}{
		{"400 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusBadRequest, "invalid_grant") }, false},
		{"401 invalid_client", func(i *oidctest.Issuer) { i.FailToken(http.StatusUnauthorized, "invalid_client") }, false},
		{"403 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusForbidden, "invalid_grant") }, false},
		{"403 unauthorized_client", func(i *oidctest.Issuer) { i.FailToken(http.StatusForbidden, "unauthorized_client") }, false},
		{"400 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusBadRequest, "") }, false},
		{"401 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusUnauthorized, "") }, false},
		{"403 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusForbidden, "") }, false},
		{"404 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusNotFound, "") }, false},
		{"200 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusOK, "invalid_grant") }, false},
		{"200 holding no token", func(i *oidctest.Issuer) { i.FailToken(http.StatusOK, "") }, false},
		{"302 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusFound, "") }, false},
		{"408 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusRequestTimeout, "invalid_grant") }, true},
		{"503 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "") }, true},
		{"503 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "invalid_grant") }, true},
		{"500 invalid_client", func(i *oidctest.Issuer) { i.FailToken(http.StatusInternalServerError, "invalid_client") }, true},
		{"429 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusTooManyRequests, "invalid_grant") }, true},
		{"no answer", func(i *oidctest.Issuer) { i.DropToken() }, true},
		{"200 cut off mid-body", func(i *oidctest.Issuer) { i.CutToken(http.StatusOK) }, true},
		{"400 cut off mid-body", func(i *oidctest.Issuer) { i.CutToken(http.StatusBadRequest) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer, flow := newCodeFlowForDomain(t, flowDomain)
			c.fail(issuer)
			_, err := flow.Exchange(context.Background(), flowRedirect, "a-code", "a-nonce")
			if err == nil || errors.Is(err, ErrIssuerUnavailable) != c.unavailable {
				t.Fatalf("Exchange against a token endpoint answering %s: err = %v, want an error matching ErrIssuerUnavailable: %t", c.name, err, c.unavailable)
			}
			_, err = flow.OnlineExchange(context.Background(), flowRedirect, "a-code", onlineSignIn("a-nonce"))
			if err == nil || errors.Is(err, ErrIssuerUnavailable) != c.unavailable {
				t.Fatalf("OnlineExchange against a token endpoint answering %s: err = %v, want an error matching ErrIssuerUnavailable: %t", c.name, err, c.unavailable)
			}
		})
	}
}

func TestCodeFlowPrintsNoCredentialOfARefusal(t *testing.T) {
	const (
		user     = "demouser7q"
		password = "demopass9z-not-a-secret"
		token    = "demotoken4k-not-a-secret"
		leaky    = "no answer from https://" + user + ":" + password + "@directory.example.test/people?access_token=" + token
		ordinary = "no entry lists ops@example.test, so ask the fleet's owner"
		withheld = " (description not printed: it may hold a credential)"
	)
	for _, c := range []struct {
		name   string
		status int
		answer map[string]string
		want   string
	}{
		{"a refusal", http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": leaky}, `oauth2: "invalid_grant"` + withheld},
		{"a refusal of the provider's own code", http.StatusBadRequest, map[string]string{"error": "redirect_uri_mismatch", "error_description": leaky}, `oauth2: "redirect_uri_mismatch"` + withheld},
		{"an outage", http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable", "error_description": leaky}, `oauth2: "temporarily_unavailable"` + withheld},
		{"a refusal with an error_uri", http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": leaky, "error_uri": "https://docs.example.test/?key=" + token}, "the server answered HTTP 401 invalid_client"},
		{"a refusal naming no OAuth error", http.StatusBadRequest, map[string]string{"error_description": leaky}, "the server answered HTTP 400"},
		{"an ordinary refusal", http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": ordinary}, `oauth2: "invalid_grant" "` + ordinary + `"`},
	} {
		for call, answered := range map[string]func(flow *CodeFlow) error{
			"Exchange": func(flow *CodeFlow) error {
				_, err := flow.Exchange(context.Background(), flowRedirect, "a-code", "a-nonce")
				return err
			},
			"OnlineExchange": func(flow *CodeFlow) error {
				_, err := flow.OnlineExchange(context.Background(), flowRedirect, "a-code", onlineSignIn("a-nonce"))
				return err
			},
			"Refresh": func(flow *CodeFlow) error {
				_, err := flow.Refresh(context.Background(), "a-refresh-token")
				return err
			},
		} {
			t.Run(call+", "+c.name, func(t *testing.T) {
				issuer, flow := newCodeFlowForDomain(t, flowDomain)
				issuer.RefuseToken(c.status, c.answer)
				err := answered(flow)
				if err == nil || !strings.HasSuffix(err.Error(), ": "+c.want) {
					t.Errorf("%s = %v, want an error that ends with %q", call, err, c.want)
				}
				for _, secret := range []string{user, password, token} {
					if err != nil && strings.Contains(err.Error(), secret) {
						t.Errorf("%s = %v, which holds %q", call, err, secret)
					}
				}
				var answer *oauth2.RetrieveError
				if !errors.As(err, &answer) || answer.Response.StatusCode != c.status || answer.ErrorCode != c.answer["error"] {
					t.Errorf("%s = %v, which does not hold the issuer's answer; a caller must still read its status and code", call, err)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCodeFlowExchangeReadsABodyThatBreaksOffAsAnOutage(t *testing.T) {
	for _, c := range []struct {
		name string
		cut  func(issuer *oidctest.Issuer)
	}{
		{"closed after 10 bytes", func(i *oidctest.Issuer) { i.CutToken(http.StatusOK) }},
		{"reset after 10 bytes", func(i *oidctest.Issuer) { i.ResetToken(http.StatusOK) }},
		{"stalled after 10 bytes past the request's timeout", func(i *oidctest.Issuer) { i.StallToken(http.StatusOK) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer, flow := newCodeFlowForDomain(t, flowDomain)
			if err := flow.Discover(context.Background()); err != nil {
				t.Fatalf("Discover: %v", err)
			}
			c.cut(issuer)
			client := *flow.http
			client.Timeout = 300 * time.Millisecond
			flow.http = &client
			_, err := flow.Exchange(context.Background(), flowRedirect, "a-code", "a-nonce")
			if !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, context.Canceled) {
				t.Fatalf("Exchange against a 200 %s: err = %v, want ErrIssuerUnavailable and not context.Canceled", c.name, err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCodeFlowExchangeReadsACallerWhoLeavesMidBodyAsGone(t *testing.T) {
	for _, c := range []struct {
		name  string
		leave func() (ctx context.Context, end func(), cancel context.CancelFunc)
		want  error
	}{
		{"its deadline passes", func() (context.Context, func(), context.CancelFunc) {
			fake := clocktest.New(time.Now())
			ctx, cancel := fake.WithTimeout(context.Background(), 300*time.Millisecond)
			return ctx, func() { fake.Advance(300 * time.Millisecond) }, cancel
		}, context.DeadlineExceeded},
		{"it is cancelled", func() (context.Context, func(), context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			return ctx, cancel, cancel
		}, context.Canceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer, flow := newCodeFlowForDomain(t, flowDomain)
			if err := flow.Discover(context.Background()); err != nil {
				t.Fatalf("Discover: %v", err)
			}
			stalled := issuer.StallToken(http.StatusOK)
			ctx, end, cancel := c.leave()
			defer cancel()
			headers := make(chan struct{}, 1)
			client := *flow.http
			client.Timeout = 30 * time.Second
			base := client.Transport
			client.Transport = roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				response, err := base.RoundTrip(request)
				if err == nil {
					headers <- struct{}{}
				}
				return response, err
			})
			flow.http = &client
			left := make(chan error, 1)
			go func() {
				_, err := flow.Exchange(ctx, flowRedirect, "a-code", "a-nonce")
				left <- err
			}()
			testwait.Receive(t, "the issuer to flush the token answer's partial body", stalled)
			testwait.Receive(t, "the client to receive the token answer's headers", headers)
			end()
			err := testwait.Receive(t, "the caller to leave while its token answer's body is incomplete", left)
			if !errors.Is(err, c.want) || errors.Is(err, ErrIssuerUnavailable) {
				t.Fatalf("Exchange whose caller's context ends mid-body (%s): err = %v, want %v and not ErrIssuerUnavailable", c.name, err, c.want)
			}
		})
	}
}

func TestCodeFlowExchangeTheCallerLeftIsNoIssuerOutage(t *testing.T) {
	issuer, flow := newCodeFlowForDomain(t, flowDomain)
	if err := flow.Discover(context.Background()); err != nil {
		t.Fatalf("Discover: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := flow.Exchange(ctx, flowRedirect, "a-code", "a-nonce")
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Exchange whose context ended: err = %v, want context.Canceled and not ErrIssuerUnavailable", err)
	}
	_, err = flow.OnlineExchange(ctx, flowRedirect, "a-code", onlineSignIn("a-nonce"))
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("OnlineExchange whose context ended: err = %v, want context.Canceled and not ErrIssuerUnavailable", err)
	}
	if got := issuer.TokenRequests(); len(got) != 0 {
		t.Fatalf("the token endpoint received %q, want nothing: the context had ended", got)
	}
}

type leaveAfterAnswer struct {
	base  http.RoundTripper
	leave context.CancelFunc
}

func (l leaveAfterAnswer) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := l.base.RoundTrip(request)
	if response != nil {
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			l.leave()
			return nil, readErr
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
	}
	l.leave()
	return response, err
}

// If this test fails because it is brittle, delete it.
func TestCodeFlowExchangeReadsTheCallerGoneOnlyFromItsOwnContext(t *testing.T) {
	for _, c := range []struct {
		name  string
		fail  func(issuer *oidctest.Issuer)
		leave bool
	}{
		{"a 503 answered as the caller leaves", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "invalid_grant") }, true},
		{"no answer as the caller leaves", func(i *oidctest.Issuer) { i.DropToken() }, true},
		{"an answer past the token request's timeout", func(i *oidctest.Issuer) { i.DelayToken(5 * time.Second) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			issuer, flow := newCodeFlowForDomain(t, flowDomain)
			if err := flow.Discover(context.Background()); err != nil {
				t.Fatalf("Discover: %v", err)
			}
			c.fail(issuer)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := *flow.http
			if c.leave {
				client.Transport = leaveAfterAnswer{base: client.Transport, leave: cancel}
			} else {
				client.Timeout = 200 * time.Millisecond
			}
			flow.http = &client
			_, err := flow.Exchange(ctx, flowRedirect, "a-code", "a-nonce")
			if !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, context.Canceled) {
				t.Fatalf("Exchange against %s: err = %v, want ErrIssuerUnavailable and not context.Canceled", c.name, err)
			}
		})
	}
}
