package envoy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleSendPlaces    = 16
	roleSendPlaceWait = 2 * time.Second
	roleSendWait      = native.RolePassWait + time.Second
)

// The limit is asked before a send's wait for its place. The role service can take the request as late as the end
// of this client's wait, and then hands it to the listener, whose waits up to the stream's store fit in
// native.RolePassWait. A post through the listener's own routes takes CallWindow and those same waits, which is less.
const _ = uint64(model.RoleSendMargin - roleSendPlaceWait - max(roleSendWait, CallWindow) - native.RolePassWait)

// RoleCaller is Dispatch as a caller of the role service: the subject that it asks on, the prefix that
// each answer comes under, and the authority that it states with each send and each read.
type RoleCaller struct {
	MachineID   string
	Subject     string
	ReplyPrefix string
	authority   native.RoleRequestAuthority
	stated      string
}

// NewRoleCaller is the Dispatch of machineID. It refuses an id that no subject of the role service can
// hold, one with a dot among them.
func NewRoleCaller(machineID string) (RoleCaller, error) {
	scope, err := native.RoleServiceDispatchScope(machineID)
	if err != nil {
		return RoleCaller{}, err
	}
	subject, err := native.RoleSendSubject(native.RoleCallerDispatch, machineID, "")
	if err != nil {
		return RoleCaller{}, err
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerDispatch, machineID, "")
	if err != nil {
		return RoleCaller{}, err
	}
	authority := native.RoleRequestAuthority{Scope: &scope}
	stated, err := native.EncodeRoleRequestAuthority(authority)
	if err != nil {
		return RoleCaller{}, err
	}
	return RoleCaller{
		MachineID: machineID, Subject: subject, ReplyPrefix: replies, authority: authority, stated: string(stated),
	}, nil
}

// RoleServiceClient is what a RoleSender needs of envoybus.RoleService, whose comments say what each
// error of Request means.
type RoleServiceClient interface {
	Request(ctx context.Context, body []byte, limitPassed func() bool) (envoybus.RoleServiceAnswer, error)
	MaxPayload() int64
}

// RoleSender sends through Envoy's role service. It lets at most 16 requests out at once, and a send
// waits up to 2 seconds for its place. The process has one, which the outbox and the relay share, so
// that they share the places and the log lines about sends that the service does not take.
type RoleSender struct {
	caller  RoleCaller
	service RoleServiceClient
	clock   clock.Clock
	places  chan struct{}
	waits   *roleWaits
}

// NewRoleSender sends as caller on service, a connection for caller's Subject and ReplyPrefix.
func NewRoleSender(caller RoleCaller, service RoleServiceClient, clk clock.Clock, log *slog.Logger) *RoleSender {
	return &RoleSender{
		caller: caller, service: service, clock: clk,
		places: make(chan struct{}, roleSendPlaces), waits: newRoleWaits(clk, log),
	}
}

// NewRoleClients are a sender and a reader on one connection. They share their waits, so that an outage is told also
// while only reads meet it, and a message that the role service takes ends it for both.
func NewRoleClients(caller RoleCaller, service interface {
	RoleServiceClient
	RoleReadClient
}, clk clock.Clock, log *slog.Logger) (*RoleSender, *RoleReader) {
	sender, reader := NewRoleSender(caller, service, clk, log), NewRoleReader(caller, service, clk, log)
	reader.waits = sender.waits
	return sender, reader
}

// RoleSendID is the publication id of the number-th send of one message to role. Envoy drops a repeat under an id
// that it stored, and repeats its refusal of one, so a send that has to count anew takes the next number. It fails
// where role is no name of a role.
func RoleSendID(dedupeKey, role string, number int) (string, error) {
	if number <= 1 {
		return dedupeKey, nil
	}
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return "", err
	}
	return envoybus.KeptAttemptMsgID(dedupeKey, claim.Key, number), nil
}

// Send makes one try, as rolesend.Sender says. A request that is too large for the service or for the
// connection, or that the service's contract cannot hold, never leaves and is refused as TooLarge with
// NeverLeft.
func (s *RoleSender) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	body, fits := s.encode(request)
	if !fits {
		return tooLargeToLeave
	}
	message := roleMessage{role: request.Role, publicationID: request.PublicationID}
	if err := s.takePlace(ctx); err != nil {
		return s.unanswered(ctx, message, err, rolesend.Answer{Outcome: rolesend.Unavailable})
	}
	defer func() { <-s.places }()
	limitPassed := func() bool { return request.Deadline != nil && !time.Now().Before(request.Deadline()) }
	if limitPassed() {
		return rolesend.Answer{Outcome: rolesend.NotSent}
	}
	asking, cancel := s.clock.WithTimeout(ctx, roleSendWait)
	defer cancel()
	reply, err := s.service.Request(asking, body, limitPassed)
	switch {
	case err == nil:
		return s.answered(message, reply)
	case errors.Is(err, envoybus.ErrLimitPassed):
		return rolesend.Answer{Outcome: rolesend.NotSent}
	case errors.Is(err, envoybus.ErrTooLarge):
		return tooLargeToLeave
	case errors.Is(err, envoybus.ErrRefused), errors.Is(err, envoybus.ErrNobodyListens),
		errors.Is(err, envoybus.ErrReconnecting), errors.Is(err, envoybus.ErrClosed):
		return s.unanswered(ctx, message, err, rolesend.Answer{Outcome: rolesend.Unavailable})
	default:
		return s.unanswered(ctx, message, err, maybeStored)
	}
}

var (
	maybeStored     = rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	tooLargeToLeave = rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge, NeverLeft: true}
)

func (s *RoleSender) encode(request rolesend.Request) (body []byte, fits bool) {
	claim, err := contracts.RoleClaimOf(request.Role)
	if err != nil {
		return nil, false
	}
	envelope, err := json.Marshal(request.Envelope)
	if err != nil {
		return nil, false
	}
	mode := native.RoleDeliveryOrdinary
	if request.ConnectedOnly {
		mode = native.RoleDeliveryConnectedOnly
	}
	body, err = native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: request.PublicationID, Role: claim.Role, Project: claim.Project, Projects: request.Projects,
		Envelope: envelope, DeliveryMode: mode, Authority: s.caller.authority,
	})
	if err != nil {
		return nil, false
	}
	limit := int64(native.RoleServiceRequestMaxBytes)
	if connection := s.service.MaxPayload(); connection > 0 {
		limit = min(limit, connection)
	}
	return body, int64(len(body)) <= limit-native.OriginHeaderRoomBytes
}

func (s *RoleSender) takePlace(ctx context.Context) error {
	timer := s.clock.NewTimer(roleSendPlaceWait)
	defer timer.Stop()
	select {
	case s.places <- struct{}{}:
		return nil
	case <-timer.C():
		return fmt.Errorf("%d sends to the role service were already on their way for %s", roleSendPlaces, roleSendPlaceWait)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *RoleSender) unanswered(ctx context.Context, message roleMessage, err error, answer rolesend.Answer) rolesend.Answer {
	words, refused := envoybus.ServerRefusal(err)
	switch {
	case refused || errors.Is(err, envoybus.ErrRefused):
		s.waits.fault(roleRightRefused, cmp.Or(words, err.Error()), slog.String("machine_id", s.caller.MachineID))
	case !errors.Is(ctx.Err(), context.Canceled):
		s.waits.unavailable(message, err.Error())
	}
	return answer
}

func (s *RoleSender) answered(message roleMessage, reply envoybus.RoleServiceAnswer) rolesend.Answer {
	answer, words := readRoleAnswer(reply)
	switch {
	case answer.Outcome == rolesend.Unavailable:
		s.waits.unavailable(message, words)
	case answer.LacksRight():
		s.waits.fault(answer.Reason, words)
	default:
		s.waits.taken()
	}
	return answer
}

func roleServiceError(reply envoybus.RoleServiceAnswer) (code, words string, failed bool) {
	codes := reply.Headers[micro.ErrorCodeHeader]
	if len(codes) == 0 {
		return "", "", false
	}
	return codes[0], fmt.Sprintf("the role service answered %s: %s", codes[0], strings.Join(reply.Headers[micro.ErrorHeader], ", ")), true
}

func readRoleAnswer(reply envoybus.RoleServiceAnswer) (answer rolesend.Answer, words string) {
	if code, words, failed := roleServiceError(reply); failed {
		status, err := strconv.Atoi(code)
		if err != nil {
			return maybeStored, words
		}
		return rolesend.StatusAnswer(status), words
	}
	sent, err := native.DecodeRoleSendAnswer(reply.Body)
	if err != nil {
		return maybeStored, fmt.Sprintf("the role service's answer cannot be read: %v", err)
	}
	answer = rolesend.Answer{Outcome: rolesend.Unavailable, EventID: sent.EventID, Reason: sent.Reason}
	if sent.Holder != nil {
		answer.Holder, answer.HolderEpoch = sent.Holder.Session, sent.Holder.HolderEpoch
	}
	switch sent.Outcome {
	case native.RoleSendOutcomeDelivered:
		answer.Outcome = rolesend.Delivered
	case native.RoleSendOutcomeStored:
		answer.Outcome = rolesend.Stored
	case native.RoleSendOutcomeRefused:
		answer.Outcome = rolesend.Refused
	case native.RoleSendOutcomeEnded:
		answer.Outcome = rolesend.EndedByEnvoy
	}
	return answer, rolesend.Words(sent.Reason)
}
