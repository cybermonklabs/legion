package listenerclient

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	internalcipher "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/writeoutcome"
)

const tradeBound = 20 * time.Second

func credentialTransport(ctx context.Context, o Options, record *credentialRecord) (http.RoundTripper, string, bool, error) {
	recorded := &recordingTransport{base: listenerConnection{base: countingTransport(o.Transport)}, record: record}
	if o.Bearer != "" && !o.Managed {
		record.add(o.Bearer)
		return recorded, "", false, nil
	}
	get := o.Lookup
	if get == nil {
		get = func(string) string { return "" }
	}
	owner := strings.TrimSpace(o.OwnerSession)
	if o.Managed && owner == "" {
		return nil, "", false, localError("NOT_SIGNED_IN", "a managed call has no session to trade a credential for, so nothing is sent")
	}
	broker, session, err := tradedCredential(ctx, get, owner, o.UserAgent, record)
	switch {
	case err != nil:
		return nil, "", false, err
	case broker == nil && o.Managed:
		return nil, "", false, localError("NOT_SIGNED_IN", "a managed call has no bearer and no broker route, so nothing is sent")
	case broker == nil:
		return recorded, "", false, nil
	}
	return cipherclient.NewTokenTransport(broker, recorded), session, true, nil
}

func tradedCredential(ctx context.Context, get func(string) string, owner, userAgent string, record *credentialRecord) (*cipherclient.Client, string, error) {
	subject, err := cipherclient.MachineIdentity(get)
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the broker identity could not be prepared")
	}
	if subject == nil && get(cipherclient.BrokerURLVar) != "" {
		return nil, "", localError("NOT_SIGNED_IN", "a broker route is set ("+cipherclient.BrokerURLVar+"), but this machine has no broker identity to trade a listener credential with, so nothing is sent")
	}
	if subject == nil {
		return nil, "", nil
	}
	session := cipherclient.TradeSession(get, owner)
	key, err := cipherclient.MachineKey(get)
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the broker signing key could not be prepared")
	}
	projects, err := internalcipher.TradeProjects(get)
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the projects named for the broker trade are invalid")
	}
	brokerHTTP := cipherclient.HTTPClient()
	brokerHTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	broker, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(get(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: session, Projects: projects, NoLauncherCredential: true, UserAgent: userAgent, HTTP: brokerHTTP})
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the broker route could not be prepared")
	}
	trade, cancel := context.WithTimeout(ctx, tradeBound)
	defer cancel()
	token, err := broker.Token(trade)
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the broker did not trade a listener credential for session "+session+", so nothing is sent")
	}
	record.add(token.AccessToken)
	return broker, session, nil
}

// CompletionCredential is what a completer's request carries, from the Options a Caller would take:
// o.Bearer when bearerReady says it needed no file read and no command
// (envoysettings.Settings.CompletionBearer), or nothing for a standalone call whose environment
// names no broker identity and no broker route. ok is false, and the completer sends nothing, for a
// managed call, which needs the session's login, for a bearer that is not ready, and for a call
// with no bearer that would need a broker trade.
func CompletionCredential(o Options, bearerReady bool) (bearer string, ok bool) {
	if o.Managed || !bearerReady {
		return "", false
	}
	if o.Bearer != "" {
		return o.Bearer, true
	}
	get := o.Lookup
	if get == nil {
		get = func(string) string { return "" }
	}
	if subject, err := cipherclient.MachineIdentity(get); err != nil || subject != nil || get(cipherclient.BrokerURLVar) != "" {
		return "", false
	}
	return "", true
}

// Redact replaces in text each credential this Caller sent or traded, so a text that another
// program answered (an agent socket's refusal, for example) repeats none of them.
func (c *Caller) Redact(text string) string { return c.redact(text) }

type recordingTransport struct {
	base   http.RoundTripper
	record *credentialRecord
}

type writePermitKey struct{}

// WithWritePermit gives ctx a write permit: each attempt of a call made with the returned context
// runs check after the credential is ready and before any byte of the attempt goes out, the first
// attempt and every retry alike. When check refuses, the attempt sends nothing and the call ends
// with a *writeoutcome.Refusal: check's own Refusal, or its error wrapped in one.
func WithWritePermit(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, writePermitKey{}, check)
}

func permitRefusal(ctx context.Context) error {
	check, _ := ctx.Value(writePermitKey{}).(func(context.Context) error)
	if check == nil {
		return nil
	}
	err := check(ctx)
	if err == nil {
		return nil
	}
	var refusal *writeoutcome.Refusal
	if errors.As(err, &refusal) {
		return refusal
	}
	if ctx.Err() != nil {
		return &writeoutcome.Refusal{Code: "CANCELLED", Err: err}
	}
	return &writeoutcome.Refusal{Err: err}
}

func (t *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	for _, name := range []string{"Authorization", "DPoP"} {
		for _, value := range r.Header.Values(name) {
			t.record.add(value)
			if _, credential, ok := strings.Cut(value, " "); ok {
				t.record.add(credential)
			}
		}
	}
	if err := permitRefusal(r.Context()); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	return t.base.RoundTrip(r)
}

type credentialRecord struct {
	mu     sync.Mutex
	values []string
}

func (r *credentialRecord) add(value string) {
	if value = strings.TrimSpace(value); value == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, known := range r.values {
		if known == value {
			return
		}
	}
	r.values = append(r.values, value)
}

func (r *credentialRecord) redact(text string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, value := range r.values {
		text = strings.ReplaceAll(text, value, "[redacted]")
	}
	return text
}
