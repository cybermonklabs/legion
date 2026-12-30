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

// ServiceOn is Service on clk, whose keeper logs in again as late as it can: at the draw 0.
func ServiceOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	return ServiceDrawing(reader, clk, latest)
}

// ServiceDrawing is Service on clk, whose keeper draws from draw, or from its own draw where draw is nil.
func ServiceDrawing(reader TokenReader, clk clock.Clock, draw func() float64) (nats.Option, Keeper) {
	option, keeper := Service(reader)
	credential := keeper.(*serviceCredential)
	credential.clock = clk
	if draw != nil {
		credential.draw = draw
	}
	return option, keeper
}

func latest() float64 { return 0 }

// ServiceLivingOn is Service on a hub that ends each login life after it began, whose keeper starts
// to log in again renewBefore its end.
func ServiceLivingOn(reader TokenReader, life, renewBefore time.Duration) (nats.Option, Keeper) {
	option, keeper := Service(reader)
	credential := keeper.(*serviceCredential)
	credential.life, credential.renewBefore, credential.draw = life, renewBefore, latest
	return option, keeper
}

func StepDownOn(reader TokenReader, clk clock.Clock) (nats.Option, Keeper) {
	option, keeper := StepDown(reader)
	credential := keeper.(*serviceCredential)
	credential.clock, credential.draw = clk, latest
	return option, keeper
}

var Probe = probe

const ServicePoll = servicePoll

const PlaceholderJWT = placeholderJWT

func HoldsSeedWork(text string) (found bool, work uint64) {
	found = holdsSeed(text, &work)
	return found, work
}
