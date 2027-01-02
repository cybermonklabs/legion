package server

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	maxSends  = 32
	drainLook = 20 * time.Millisecond
)

// Endpoint takes role sends from a NATS connection as the micro service native.RoleServiceName. It
// serves at most 32 at once and answers each further one unavailable. A Sender gets only the sends
// that it finds no fault in.
type Endpoint struct {
	conn    *nats.Conn
	sender  Sender
	trusted TrustedScopes
	sends   *Sends
	logger  *slog.Logger
	service micro.Service
	slots   chan struct{}
	places  chan struct{}
	others  int
}

// Serve subscribes the endpoint on conn. A connection that is not made yet subscribes once it is. Where the
// connection makes requests of its own, the first one comes before Serve: its subscription for the answers
// is not the endpoint's.
func Serve(conn *nats.Conn, sender Sender, trusted TrustedScopes, sends *Sends, logger *slog.Logger) (*Endpoint, error) {
	e := &Endpoint{
		conn: conn, sender: sender, trusted: trusted, sends: sends, logger: logger,
		slots: make(chan struct{}, maxSends), places: make(chan struct{}, maxCalls),
	}
	if err := e.subscribe(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Endpoint) beside(conn *nats.Conn) (*Endpoint, error) {
	other := &Endpoint{
		conn: conn, sender: e.sender, trusted: e.trusted, sends: e.sends, logger: e.logger,
		slots: e.slots, places: e.places,
	}
	if err := other.subscribe(); err != nil {
		return nil, err
	}
	return other, nil
}

func (e *Endpoint) subscribe() error {
	e.others = e.conn.NumSubscriptions()
	service, err := micro.AddService(e.conn, micro.Config{
		Name: native.RoleServiceName, Version: "1.0.0", Description: "Passes a role send on to a listener", QueueGroup: native.RoleServiceName,
	})
	if err != nil {
		return err
	}
	if err := service.AddEndpoint(native.RoleSendVerb, micro.HandlerFunc(e.take), micro.WithEndpointSubject(native.RoleServicePrefix+native.RoleSendVerb+".>")); err != nil {
		return errors.Join(err, service.Stop())
	}
	e.service = service
	return nil
}

// Stop takes no new request and returns once each one that it took is answered, or once ctx ends.
func (e *Endpoint) Stop(ctx context.Context) error {
	stopped := e.takesNoMore(ctx)
	for _, taken := range []chan struct{}{e.slots, e.places} {
		for range cap(taken) {
			select {
			case taken <- struct{}{}:
			case <-ctx.Done():
				return errors.Join(stopped, ctx.Err())
			}
		}
	}
	return stopped
}

func (e *Endpoint) takesNoMore(ctx context.Context) error {
	stopped := e.service.Stop()
	for e.conn.NumSubscriptions() > e.others && !e.conn.IsClosed() && ctx.Err() == nil {
		wait(ctx, drainLook)
	}
	return stopped
}

func (e *Endpoint) take(message micro.Request) {
	reply, data := message.Reply(), message.Data()
	verb, caller, ok := native.ParseRoleServiceSubject(message.Subject())
	if !ok || verb != native.RoleSendVerb || !native.ValidRoleServiceReply(reply, caller) {
		e.sends.count(cmp.Or(caller.Kind, unknownCaller), outcomeError, foreignReply)
		e.logger.Warn("role send not answered: its subject and its reply subject are not one caller's own",
			"subject", message.Subject(), "reply", reply, "outcome", outcomeError, "reason", foreignReply)
		return
	}
	select {
	case e.slots <- struct{}{}:
		go func() {
			defer func() { <-e.slots }()
			e.publish(reply, e.serve(caller, data))
		}()
	default:
		e.publish(reply, e.turnAway(caller, data))
	}
}

func (e *Endpoint) turnAway(subject native.RoleServiceCaller, data []byte) *nats.Msg {
	caller, request, refusal := e.admit(subject, data)
	if refusal != nil {
		return refusal
	}
	return e.end(caller, request, unavailable(request, "", tooManySends), slog.String("error", "every place for a running send is taken"))
}

func (e *Endpoint) serve(subject native.RoleServiceCaller, data []byte) *nats.Msg {
	caller, request, refusal := e.admit(subject, data)
	if refusal != nil {
		return refusal
	}
	ctx, changed := context.Background(), neverChanged
	if subject.Kind == native.RoleCallerListener {
		ctx, changed = roleservice.PassedOn(ctx)
	}
	answer, err := e.sender.Send(ctx, caller, request)
	if err != nil {
		return errorAnswer(err)
	}
	return saysChanged(e.answer(answer), changed)
}

func (e *Endpoint) admit(subject native.RoleServiceCaller, data []byte) (caller Caller, request native.RoleSendRequest, refusal *nats.Msg) {
	caller.Subject = subject
	request, unproven := native.DecodeRoleSendRequest(data)
	var authority *native.RoleAuthorityError
	if unproven != nil && !errors.As(unproven, &authority) {
		return caller, request, e.refuse(caller, request, &RequestError{Status: http.StatusBadRequest, Message: unproven.Error()})
	}
	if unproven == nil {
		caller, unproven = e.proven(subject, request.Authority, listenersSenders)
	}
	if errors.Is(unproven, errPassed) {
		return caller, request, e.forbid(caller, request, unproven)
	}
	stated, fault := checkMessageOf(caller.kind(), request)
	if fault != nil {
		return caller, request, e.refuse(caller, request, fault)
	}
	if unproven != nil {
		return caller, request, e.forbid(caller, request, unproven)
	}
	if reason := refusalOf(caller.Verified, stated); reason != "" {
		return caller, request, e.end(caller, request, refused(request, reason))
	}
	return caller, request, nil
}

func (e *Endpoint) refuse(caller Caller, request native.RoleSendRequest, err *RequestError) *nats.Msg {
	return e.end(caller, request, ended{err: err, reason: invalidRequest}, slog.Int("status", err.Status), slog.String("error", err.Message))
}

func (e *Endpoint) forbid(caller Caller, request native.RoleSendRequest, err error) *nats.Msg {
	return e.end(caller, request, refused(request, native.RoleSendRefusalForbiddenCaller), slog.String("error", err.Error()))
}

func (e *Endpoint) end(caller Caller, request native.RoleSendRequest, end ended, more ...slog.Attr) *nats.Msg {
	e.sends.count(caller.kind(), end.outcome(), end.reason)
	attrs := append(callerAttrs(caller),
		slog.String("publication_id", request.PublicationID), slog.String("outcome", end.outcome()), slog.String("reason", end.reason))
	e.logger.LogAttrs(context.Background(), slog.LevelWarn, "role send refused", append(attrs, more...)...)
	if end.err != nil {
		return errorAnswer(end.err)
	}
	return e.answer(end.answer)
}

func (e *Endpoint) answer(answer native.RoleSendAnswer) *nats.Msg {
	body, err := native.EncodeRoleSendAnswer(answer)
	if err != nil {
		e.logger.Error("role send's answer cannot be encoded", "publication_id", answer.PublicationID, "error", err)
		return errorAnswer(err)
	}
	return &nats.Msg{Data: body}
}

func errorAnswer(err error) *nats.Msg {
	status := http.StatusInternalServerError
	var request *RequestError
	if errors.As(err, &request) {
		status = request.Status
	}
	return &nats.Msg{Header: nats.Header{
		micro.ErrorCodeHeader: {strconv.Itoa(status)}, micro.ErrorHeader: {err.Error()},
	}}
}

func (e *Endpoint) publish(reply string, answer *nats.Msg) {
	answer.Subject = reply
	if err := e.conn.PublishMsg(answer); err != nil {
		e.logger.Error("an answer of the role service was not sent", "reply", reply, "error", err)
	}
}
