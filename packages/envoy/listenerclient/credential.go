package listenerclient

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	internalcipher "github.com/sjawhar/envoy/internal/cipherclient"
)

const tradeBound = 20 * time.Second

func credentialTransport(ctx context.Context, o Options, record *credentialRecord) (http.RoundTripper, string, bool, error) {
	base := o.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	recorded := &recordingTransport{base: base, record: record}
	if o.Bearer != "" {
		record.add(o.Bearer)
		return &bearerTransport{base: recorded, bearer: o.Bearer}, "", false, nil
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

// tradedCredential trades a broker credential for the listener, naming owner, or the session
// cipherclient chooses from get when owner is empty. It answers a nil client when get names no
// broker identity.
func tradedCredential(ctx context.Context, get func(string) string, owner, userAgent string, record *credentialRecord) (*cipherclient.Client, string, error) {
	subject, err := cipherclient.MachineIdentity(get)
	if err != nil {
		return nil, "", localError("NOT_SIGNED_IN", "the broker identity could not be prepared")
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

type bearerTransport struct {
	base   http.RoundTripper
	bearer string
}

func (t *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.bearer)
	return t.base.RoundTrip(r)
}

type recordingTransport struct {
	base   http.RoundTripper
	record *credentialRecord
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
