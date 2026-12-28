package server

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	maxSends    = 32
	answerBound = native.RolePassWait + time.Second
	confirmWait = time.Second
)

// Endpoint takes role sends from a NATS connection as the micro service native.RoleServiceName. It
// serves at most 32 at once and answers each further one unavailable. A Sender gets only the sends
// that it finds no fault in.
type Endpoint struct {
	conn        *nats.Conn
	sender      Sender
	trusted     TrustedScopes
	sends       *Sends
	logger      *slog.Logger
	service     micro.Service
	slots       chan struct{}
	confirmedOn atomic.Uint64
	refusedOn   atomic.Uint64
}

// Serve subscribes the endpoint on conn. A connection that is not made yet subscribes once it is.
func Serve(conn *nats.Conn, sender Sender, trusted TrustedScopes, sends *Sends, logger *slog.Logger) (*Endpoint, error) {
	e := &Endpoint{conn: conn, sender: sender, trusted: trusted, sends: sends, logger: logger, slots: make(chan struct{}, maxSends)}
	service, err := micro.AddService(conn, micro.Config{
		Name: native.RoleServiceName, Version: "1.0.0", Description: "Passes a role send on to a listener", QueueGroup: native.RoleServiceName,
	})
	if err != nil {
		return nil, err
	}
	if err := service.AddEndpoint(native.RoleSendVerb, micro.HandlerFunc(e.take), micro.WithEndpointSubject(native.RoleServicePrefix+native.RoleSendVerb+".>")); err != nil {
		return nil, errors.Join(err, service.Stop())
	}
	e.service = service
	return e, nil
}

func (e *Endpoint) notSubscribed() string {
	if !e.conn.IsConnected() {
		return "no NATS connection"
	}
	connection := e.conn.Stats().Reconnects + 1
	if e.confirmedOn.Load() != connection {
		if e.conn.FlushTimeout(confirmWait) != nil {
			return "NATS has not confirmed the subscription"
		}
		e.confirmedOn.Store(connection)
	}
	if last := e.conn.LastError(); errors.Is(last, nats.ErrPermissionViolation) && strings.Contains(last.Error(), "Subscription to ") {
		e.refusedOn.Store(connection)
	}
	if e.refusedOn.Load() == connection {
		return "NATS refused a subscription of the service"
	}
	return ""
}

// Stop takes no new send and returns once each send that it took is answered, or once ctx ends.
func (e *Endpoint) Stop(ctx context.Context) error {
	stopped := e.service.Stop()
	for range cap(e.slots) {
		select {
		case e.slots <- struct{}{}:
		case <-ctx.Done():
			return errors.Join(stopped, ctx.Err())
		}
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
		until := time.Now().Add(answerBound)
		go func() {
			defer func() { <-e.slots }()
			e.publish(reply, e.serve(caller, data), until)
		}()
	default:
		e.publish(reply, e.turnAway(caller, data), time.Time{})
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
	answer, err := e.sender.Send(context.Background(), caller, request)
	if err != nil {
		return errorAnswer(err)
	}
	return e.answer(answer)
}

func (e *Endpoint) admit(subject native.RoleServiceCaller, data []byte) (caller Caller, request native.RoleSendRequest, refusal *nats.Msg) {
	caller.Subject = subject
	request, unproven := native.DecodeRoleSendRequest(data)
	var authority *native.RoleAuthorityError
	if unproven != nil && !errors.As(unproven, &authority) {
		return caller, request, e.refuse(caller, request, &RequestError{Status: http.StatusBadRequest, Message: unproven.Error()})
	}
	if unproven == nil {
		caller.Verified, unproven = native.ValidateRoleAuthority(subject, request.Authority, e.trusted.scopeOf(subject))
	}
	stated, fault := checkMessageOf(caller, request)
	if fault != nil {
		return caller, request, e.refuse(caller, request, fault)
	}
	if unproven != nil {
		return caller, request, e.end(caller, request, refused(request, native.RoleSendRefusalForbiddenCaller), slog.String("error", unproven.Error()))
	}
	if reason := refusalOf(caller.Verified, stated); reason != "" {
		return caller, request, e.end(caller, request, refused(request, reason))
	}
	return caller, request, nil
}

func (e *Endpoint) refuse(caller Caller, request native.RoleSendRequest, err *RequestError) *nats.Msg {
	return e.end(caller, request, ended{err: err, reason: invalidRequest}, slog.Int("status", err.Status), slog.String("error", err.Message))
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

func (e *Endpoint) publish(reply string, answer *nats.Msg, until time.Time) {
	answer.Subject = reply
	err := e.conn.PublishMsg(answer)
	for errors.Is(err, nats.ErrReconnectBufExceeded) && e.connectedBy(until) {
		err = e.conn.PublishMsg(answer)
	}
	if err != nil {
		e.logger.Error("role send's answer was not sent", "reply", answer.Subject, "error", err)
	}
}

func (e *Endpoint) connectedBy(until time.Time) bool {
	changed := e.conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer e.conn.RemoveStatusListener(changed)
	if e.conn.IsConnected() {
		return true
	}
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case status := <-changed:
		return status == nats.CONNECTED
	case <-timer.C:
		return false
	}
}
