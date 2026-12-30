package natscred

import (
	"context"
	"crypto/ecdsa"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

func SessionFrom(key *ecdsa.PrivateKey, current func(context.Context) (string, error)) (option nats.Option, sign func([]byte) ([]byte, error)) {
	credential := &sessionCredential{key: key, current: func(ctx context.Context) (*cipherclient.Token, error) {
		token, err := current(ctx)
		if err != nil {
			return nil, err
		}
		return &cipherclient.Token{AccessToken: token}, nil
	}, now: time.Now, drop: func(*cipherclient.Token) {}, admitted: func() {}}
	return credential.option(), credential.sign
}

func SessionKeeper(run func(context.Context, func(context.Context, *cipherclient.Token) error) error,
	renewal func(*cipherclient.Token) time.Time, presented *cipherclient.Token) Keeper {
	return &sessionCredential{run: run, renewal: renewal, presented: presented}
}

func SessionDecision(renewal func(*cipherclient.Token) time.Time, presented *cipherclient.Token, conn reconnector) func(context.Context, *cipherclient.Token) error {
	credential := &sessionCredential{renewal: renewal, presented: presented}
	return credential.onToken(conn)
}

func ServiceOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	option, keeper := Service(reader)
	keeper.(*serviceCredential).clock = clk
	return option, keeper
}

// ServiceLivingOn is Service on a hub that ends each login life after it began, whose keeper starts
// to log in again renewBefore its end and stops probing cutoff before it.
func ServiceLivingOn(reader TokenReader, life, renewBefore, cutoff time.Duration) (nats.Option, Keeper) {
	option, keeper := Service(reader)
	credential := keeper.(*serviceCredential)
	credential.life, credential.renewBefore, credential.cutoff = life, renewBefore, cutoff
	return option, keeper
}

func StepDownOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	option, keeper := StepDown(reader)
	keeper.(*serviceCredential).clock = clk
	return option, keeper
}

var Probe = probe

const ServicePoll = servicePoll

const PlaceholderJWT = placeholderJWT

var ExpiryOf = expiryOf

func HoldsSeedWork(text string) (found bool, work uint64) {
	found = holdsSeed(text, &work)
	return found, work
}
