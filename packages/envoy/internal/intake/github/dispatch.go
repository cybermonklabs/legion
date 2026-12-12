package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
)

// DispatchSession is the session the processor's Dispatch credential is traded under, its
// service's own name.
const DispatchSession = "envoy-intake-processor"

// DispatchCredential is the processor's credential at Dispatch's covered-repositories route (R10,
// R13): its own identity (system:serviceaccount:envoy:envoy-intake-processor) traded at the broker
// as an account entry, as the Legion daemon trades its own: the identity getenv names
// (cipherclient.MachineIdentity), at the broker cipherclient.BrokerURLVar names, proving
// cipherclient.MachineKey's key, under a session of its own (DispatchSession), declining the
// launcher credential, since it enrols nothing with this identity. A machine login's token would
// get 403 SERVICE_CALLER_REQUIRED there. The caller presents it with DispatchTransport and keeps it
// renewed with the client's Run.
func DispatchCredential(getenv func(string) string, logger *slog.Logger) (*cipherclient.Client, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, fmt.Errorf("intake github: the processor's identity at the broker: %w", err)
	}
	if identity == nil {
		return nil, fmt.Errorf("intake github: %s names no identity the processor proves at the broker", cipherclient.IdentityVar)
	}
	broker := cipheraddr.New(strings.TrimSpace(getenv(cipherclient.BrokerURLVar)))
	if broker.Empty() {
		return nil, fmt.Errorf("intake github: %s names no secrets broker", cipherclient.BrokerURLVar)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, fmt.Errorf("intake github: the key the processor's trade proves: %w", err)
	}
	return cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: cipherclient.TradeSession(getenv, DispatchSession),
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: logger,
	})
}

// DispatchTransport is base presenting credential's token to Dispatch (cipherclient.NewTokenTransport).
func DispatchTransport(credential *cipherclient.Client, base http.RoundTripper) http.RoundTripper {
	return cipherclient.NewTokenTransport(credential, base)
}

// KeepDispatchCredential keeps credential's token renewed until ctx ends (cipherclient.Client.Run),
// logging at ERROR a refusal no retry cures, after which each call trades again and answers it.
func KeepDispatchCredential(ctx context.Context, credential *cipherclient.Client, logger *slog.Logger) {
	err := credential.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil })
	if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		logger.Error("intake github: the processor's Dispatch credential renewal stopped", "error", err.Error())
	}
}
