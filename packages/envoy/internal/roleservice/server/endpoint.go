package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const maxSends = 32

// answerBound is how long after its arrival a send's answer may still go out. A caller waits longer
// than native.RolePassWait, and DrainLimit covers it.
const answerBound = native.RolePassWait + time.Second

const confirmWait = time.Second

// Endpoint takes role sends from a NATS connection as the micro service native.RoleServiceName. It
// serves at most 32 at once and answers each further one unavailable.
type Endpoint struct {
	conn    *nats.Conn
	sender  Sender
	trusted TrustedScopes
	sends   *Sends
	logger  *slog.Logger
	service micro.Service
	slots   chan struct{}
	// confirmed is the connection, counted from 1, on which NATS has the subscription.
	confirmed atomic.Uint64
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

// subscribed reports whether NATS has the endpoint's subscription on the present connection, which
// counts as made a moment before NATS has read the subscription.
func (e *Endpoint) subscribed() bool {
	if !e.conn.IsConnected() {
		return false
	}
	connection := e.conn.Stats().Reconnects + 1
	if e.confirmed.Load() == connection {
		return true
	}
	if e.conn.FlushTimeout(confirmWait) != nil {
		return false
	}
	e.confirmed.Store(connection)
	return true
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
		e.sends.count(outcomeError, foreignReply)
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
	end := unavailable(request, "", tooManySends)
	e.record(caller, request, end.outcome(), end.reason, slog.String("error", "every place for a running send is taken"))
	return e.answer(end.answer)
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
	request, err := native.DecodeRoleSendRequest(data)
	var unreadable *native.RoleAuthorityError
	if err != nil && !errors.As(err, &unreadable) {
		return caller, request, e.refuse(caller, request, &RequestError{Status: http.StatusBadRequest, Message: err.Error()})
	}
	if err == nil {
		caller.Verified, err = native.ValidateRoleAuthority(subject, request.Authority, e.trusted.scopeOf(subject))
	}
	if err == nil {
		return caller, request, nil
	}
	if _, fault := checkMessage(kindThatMayHaveSent(subject), request); fault != nil {
		return caller, request, e.refuse(caller, request, fault)
	}
	end := refused(request, native.RoleSendRefusalForbiddenCaller)
	e.record(caller, request, end.outcome(), end.reason, slog.String("error", err.Error()))
	return caller, request, e.answer(end.answer)
}

func kindThatMayHaveSent(subject native.RoleServiceCaller) string {
	if subject.Kind == native.RoleCallerListener {
		return native.RoleCallerDispatch
	}
	return subject.Kind
}

func (e *Endpoint) refuse(caller Caller, request native.RoleSendRequest, err *RequestError) *nats.Msg {
	e.record(caller, request, outcomeError, invalidRequest, slog.Int("status", err.Status), slog.String("error", err.Message))
	return errorAnswer(err)
}

func (e *Endpoint) record(caller Caller, request native.RoleSendRequest, outcome, reason string, more ...slog.Attr) {
	e.sends.count(outcome, reason)
	attrs := append(callerAttrs(caller),
		slog.String("publication_id", request.PublicationID), slog.String("outcome", outcome), slog.String("reason", reason))
	e.logger.LogAttrs(context.Background(), slog.LevelWarn, "role send refused", append(attrs, more...)...)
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

// publish sends the answer, once the connection is back where it is lost and comes back by until: the
// connection refuses a publish while it is made again, which each end of this service's login does.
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
