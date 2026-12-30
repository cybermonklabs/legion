package listenerclient

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
)

func credentialTransport(ctx context.Context, o Options) (http.RoundTripper, string, bool, error) {
	base := o.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	if o.Bearer != "" {
		return base, "", false, nil
	}
	get := o.Lookup
	if get == nil {
		get = func(string) string { return "" }
	}
	owner := strings.TrimSpace(o.OwnerSession)
	if o.Managed && owner == "" {
		return nil, "", false, localError("NOT_SIGNED_IN", "the managed listener call has no owner session")
	}
	subject, err := cipherclient.MachineIdentity(get)
	if err != nil {
		return nil, "", false, localError("NOT_SIGNED_IN", "the broker identity could not be prepared")
	}
	if subject == nil {
		if o.Managed {
			return nil, "", false, localError("NOT_SIGNED_IN", "the managed listener call has no credential")
		}
		return base, "", false, nil
	}
	if owner == "" {
		owner = o.TradeSession
	}
	session := cipherclient.TradeSession(func(string) string { return "" }, owner)
	key, err := cipherclient.MachineKey(get)
	if err != nil {
		return nil, "", false, localError("NOT_SIGNED_IN", "the broker signing key could not be prepared")
	}
	projects, err := cipherclient.TradeProjects(get)
	if err != nil {
		return nil, "", false, localError("NOT_SIGNED_IN", "the projects for this broker request are invalid")
	}
	brokerHTTP := cipherclient.HTTPClient()
	brokerHTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	broker, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(get(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: session, Projects: projects, NoLauncherCredential: true, UserAgent: o.UserAgent, HTTP: brokerHTTP})
	if err != nil {
		return nil, "", false, localError("NOT_SIGNED_IN", "the broker route could not be prepared")
	}
	trade, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := broker.Token(trade); err != nil {
		return nil, "", false, localError("NOT_SIGNED_IN", "the broker did not issue a listener credential")
	}
	return cipherclient.NewTokenTransport(broker, base), session, true, nil
}
