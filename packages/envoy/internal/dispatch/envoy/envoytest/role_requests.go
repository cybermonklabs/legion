package envoytest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleRequests is Roles and RoleSends in the bytes that the role service takes and answers.
type RoleRequests struct {
	leases
	sends rolesend.Sender
}

// RoleRequests answers the requests of a process that asks the role service itself. A nil clk is the real one.
func (e *Envoy) RoleRequests(clk clock.Clock) RoleRequests {
	return RoleRequests{leases: leases{e}, sends: e.RoleSends(clk, envoy.CallWindow)}
}

// MaxPayload is that of a connection without a limit.
func (RoleRequests) MaxPayload() int64 { return 0 }

// Request takes one send.
func (r RoleRequests) Request(ctx context.Context, body []byte, limitPassed func() bool) (envoybus.RoleServiceAnswer, error) {
	if limitPassed != nil && limitPassed() {
		return envoybus.RoleServiceAnswer{}, envoybus.ErrLimitPassed
	}
	asked, err := native.DecodeRoleSendRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	var item contracts.Envelope
	if err := json.Unmarshal(asked.Envelope, &item); err != nil {
		return envoybus.RoleServiceAnswer{}, fmt.Errorf("read the envelope of a send to a role: %w", err)
	}
	answer := r.sends.Send(ctx, rolesend.Request{
		Role: contracts.RoleClaimKey(asked.Project, asked.Role), Envelope: item, PublicationID: asked.PublicationID,
		Projects: asked.Projects, ConnectedOnly: asked.DeliveryMode == native.RoleDeliveryConnectedOnly,
	})
	sent := native.RoleSendAnswer{PublicationID: asked.PublicationID, EventID: answer.EventID, Reason: answer.Reason}
	switch answer.Outcome {
	case rolesend.Delivered:
		sent.Outcome = native.RoleSendOutcomeDelivered
		if answer.Holder != "" {
			sent.Holder = &native.RoleSendHolder{Session: answer.Holder, HolderEpoch: answer.HolderEpoch}
		}
	case rolesend.Stored:
		sent.Outcome = native.RoleSendOutcomeStored
	case rolesend.EndedByEnvoy:
		sent.Outcome = native.RoleSendOutcomeEnded
	case rolesend.Refused:
		if answer == rolesend.StatusAnswer(http.StatusBadRequest) {
			return roleStatus(http.StatusBadRequest), nil
		}
		sent.Outcome = native.RoleSendOutcomeRefused
	default:
		if answer.MayBeStored() {
			return roleStatus(http.StatusInternalServerError), nil
		}
		sent.Outcome, sent.RetryAfterMS = native.RoleSendOutcomeUnavailable, native.RoleUnavailableRetryMS
	}
	encoded, err := native.EncodeRoleSendAnswer(sent)
	return envoybus.RoleServiceAnswer{Body: encoded}, err
}

func roleStatus(status int) envoybus.RoleServiceAnswer {
	return envoybus.RoleServiceAnswer{Headers: map[string][]string{
		micro.ErrorCodeHeader: {strconv.Itoa(status)}, micro.ErrorHeader: {http.StatusText(status)},
	}}
}
