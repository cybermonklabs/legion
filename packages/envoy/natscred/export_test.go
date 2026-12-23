package natscred

import (
	"context"
	"crypto/ecdsa"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
)

// SessionFrom is Session's credential on a token source of the test's own, which a test of the
// one snapshot per CONNECT rotates between the signature and the token. Sign is its SignatureCB,
// for the control that reads the token again in its TokenHandler.
func SessionFrom(key *ecdsa.PrivateKey, current func(context.Context) (string, error)) (option nats.Option, sign func([]byte) ([]byte, error)) {
	credential := &sessionCredential{key: key, current: func(ctx context.Context) (*cipherclient.Token, error) {
		token, err := current(ctx)
		if err != nil {
			return nil, err
		}
		return &cipherclient.Token{AccessToken: token}, nil
	}, now: time.Now}
	return credential.option(), credential.sign
}

// SessionKeeper is Session's Keeper on a renewal loop of the test's own, which stands in for
// cipherclient.Client.Run and renews each token at renewal, beside a connection that presented
// the token presented.
func SessionKeeper(run func(context.Context, func(context.Context, *cipherclient.Token) error) error,
	renewal func(*cipherclient.Token) time.Time, presented *cipherclient.Token) Keeper {
	return &sessionCredential{run: run, renewal: renewal, presented: presented.AccessToken, expiry: presented.Expiry}
}

// SessionDecision is the session keeper's answer to each token its renewal loop lands (onToken),
// beside a connection that presented the token presented, each token renewed at renewal: it
// reconnects conn on the tokens it moves the connection to.
func SessionDecision(renewal func(*cipherclient.Token) time.Time, presented *cipherclient.Token, conn reconnector) func(context.Context, *cipherclient.Token) error {
	credential := &sessionCredential{renewal: renewal, presented: presented.AccessToken, expiry: presented.Expiry}
	return credential.onToken(conn)
}

// ServiceOn is Service's credential whose Keeper reads the time and waits on clk.
func ServiceOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	option, keeper := Service(reader)
	keeper.(*serviceCredential).clock = clk
	return option, keeper
}

// StepDownOn is StepDown's credential whose Keeper reads the time and waits on clk.
func StepDownOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	option, keeper := StepDown(reader)
	keeper.(*serviceCredential).clock = clk
	return option, keeper
}

var Probe = probe

// ServicePoll is how often a service's Keeper, once its token is due, tries a later one, and
// checks that its reconnect has presented it.
const ServicePoll = servicePoll

// PlaceholderJWT is the user JWT a session's CONNECT names.
const PlaceholderJWT = placeholderJWT

// ExpiryOf is when a platform identity token lapses, read from its 'exp' unverified, for the test
// of what its refusals print.
var ExpiryOf = expiryOf

// HoldsSeedWork is HoldsSeed's answer for text, and the work it did: the steps of its scans,
// their checksums and its decodings (holdsSeed), counted for this call alone.
func HoldsSeedWork(text string) (found bool, work uint64) {
	found = holdsSeed(text, &work)
	return found, work
}

// EnvironmentCredential is the Credential lookup's credential variables name, as FromEnvironment
// reads it, with the seed file's path it holds unexported.
