package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type rpcService struct {
	attempt context.Context
	values  Values
	engine  *roleservice.Engine
	service micro.Service
}

func startRPC(attempt context.Context, rpcConn *nats.Conn, values Values, engine *roleservice.Engine, logger *slog.Logger) (*rpcService, error) {
	r := &rpcService{
		attempt: attempt,
		values:  values,
		engine:  engine,
	}
	svc, err := micro.AddService(rpcConn, micro.Config{
		Name:        native.RoleServiceName,
		Version:     "1.0.0",
		Description: "Envoy pre-first-lease role service",
		QueueGroup:  native.RoleServiceName,
		ErrorHandler: func(_ micro.Service, natsErr *micro.NATSError) {
			if natsErr != nil {
				logger.Warn("role service micro error", "subject", natsErr.Subject, "description", natsErr.Description, "error", natsErr.Error())
			}
		},
	})
	if err != nil {
		return nil, err
	}
	r.service = svc
	endpoints := []struct {
		name    string
		subject string
		verb    string
		handle  func(native.RoleServiceCaller, micro.Request)
	}{
		{
			name:    "read",
			subject: native.RoleServicePrefix + native.RoleReadVerb + ".>",
			verb:    native.RoleReadVerb,
			handle:  r.handleRead,
		},
		{
			name:    "send",
			subject: native.RoleServicePrefix + native.RoleSendVerb + ".>",
			verb:    native.RoleSendVerb,
			handle:  r.handleSend,
		},
		{
			name:    "complete",
			subject: native.RoleServicePrefix + native.RoleCompleteVerb + ".listener.>",
			verb:    native.RoleCompleteVerb,
			handle:  r.handleComplete,
		},
	}
	for _, ep := range endpoints {
		verb, handle := ep.verb, ep.handle
		err := svc.AddEndpoint(ep.name, micro.HandlerFunc(func(req micro.Request) {
			r.dispatch(verb, req, handle)
		}), micro.WithEndpointSubject(ep.subject), micro.WithEndpointQueueGroup(native.RoleServiceName))
		if err != nil {
			_ = svc.Stop()
			return nil, err
		}
	}
	return r, nil
}

func (r *rpcService) stop() {
	if r.service != nil {
		_ = r.service.Stop()
	}
}

func (r *rpcService) dispatch(expectedVerb string, req micro.Request, fn func(native.RoleServiceCaller, micro.Request)) {
	verb, caller, ok := native.ParseRoleServiceSubject(req.Subject())
	if !ok || verb != expectedVerb {
		return
	}
	if expectedVerb == native.RoleCompleteVerb && caller.Kind != native.RoleCallerListener {
		return
	}
	reply := req.Reply()
	if strings.HasPrefix(reply, "_R_.") {
		if len(reply) > native.SubjectMaxBytes {
			return
		}
		for token := range strings.SplitSeq(reply, ".") {
			if !native.ValidSubjectToken(token) {
				return
			}
		}
	} else if !native.ValidRoleServiceReply(reply, caller) {
		return
	}
	if r.attempt.Err() != nil {
		return
	}
	fn(caller, req)
}

func (r *rpcService) handleRead(caller native.RoleServiceCaller, req micro.Request) {
	values := req.Headers().Values(native.HeaderRoleAuthority)
	if len(values) != 1 || values[0] == "" {
		_ = req.Error("403", "missing role authority", nil)
		return
	}
	authority, err := native.DecodeRoleRequestAuthority([]byte(values[0]))
	if err != nil {
		_ = req.Error("400", "invalid role authority", nil)
		return
	}
	verified, err := native.ValidateRoleAuthority(caller, authority, r.values.trustedScope(caller))
	if err != nil {
		_ = req.Error("403", "unauthorized role caller", nil)
		return
	}
	readReq, err := native.DecodeRoleLeaseReadRequest(req.Data())
	if err != nil {
		_ = req.Error("400", "invalid role lease read request", nil)
		return
	}
	answer, err := r.engine.HandleRead(r.attempt, roleservice.Caller{Outer: caller, Effective: verified}, readReq)
	if err != nil {
		respondEngineError(req, err, "role lease read unavailable")
		return
	}
	body, err := native.EncodeRoleLeaseRead(answer)
	if err != nil {
		_ = req.Error("503", "role lease read unavailable", nil)
		return
	}
	_ = req.Respond(body)
}

func (r *rpcService) handleSend(caller native.RoleServiceCaller, req micro.Request) {
	sendReq, err := native.DecodeRoleSendRequest(req.Data())
	if err != nil {
		_ = req.Error("400", "invalid role send request", nil)
		return
	}
	verified, err := native.ValidateRoleAuthority(caller, sendReq.Authority, r.values.trustedScope(caller))
	if err != nil {
		_ = req.Error("403", "unauthorized role caller", nil)
		return
	}
	answer, err := r.engine.HandleSend(r.attempt, roleservice.Caller{Outer: caller, Effective: verified}, sendReq)
	if err != nil {
		respondEngineError(req, err, "role send unavailable")
		return
	}
	body, err := native.EncodeRoleSendAnswer(answer)
	if err != nil {
		_ = req.Error("503", "role send unavailable", nil)
		return
	}
	_ = req.Respond(body)
}

func (r *rpcService) handleComplete(caller native.RoleServiceCaller, req micro.Request) {
	compReq, err := native.DecodeRoleCompletionRequest(req.Data())
	if err != nil {
		respondCompletion(req, native.RoleCompletionAnswerRefused)
		return
	}
	verified, err := native.ValidateRoleAuthority(caller, compReq.Authority, nil)
	if err != nil {
		respondCompletion(req, native.RoleCompletionAnswerRefused)
		return
	}
	answer, err := r.engine.HandleCompletion(r.attempt, roleservice.Caller{Outer: caller, Effective: verified}, compReq)
	if err != nil {
		respondCompletion(req, native.RoleCompletionAnswerUnavailable)
		return
	}
	respondCompletion(req, answer.Outcome)
}

func respondEngineError(req micro.Request, err error, fallback string) {
	var requestErr *roleservice.RequestError
	if errors.As(err, &requestErr) && requestErr.Status > 0 {
		message := requestErr.Message
		if message == "" {
			message = fallback
		}
		_ = req.Error(strconv.Itoa(requestErr.Status), message, nil)
		return
	}
	_ = req.Error("503", fallback, nil)
}

func respondCompletion(req micro.Request, outcome string) {
	body, err := native.EncodeRoleCompletionAnswer(native.RoleCompletionAnswer{Outcome: outcome})
	if err != nil {
		_ = req.Error("503", "role completion unavailable", nil)
		return
	}
	_ = req.Respond(body)
}

func executeOn(attempt context.Context, storage *nats.Conn) func(context.Context, native.RoleExecuteRequest) error {
	return func(ctx context.Context, req native.RoleExecuteRequest) error {
		bound, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(attempt, cancel)
		defer func() { stop(); cancel() }()
		if err := attempt.Err(); err != nil {
			return err
		}
		if err := bound.Err(); err != nil {
			return err
		}
		if !storage.IsConnected() {
			return nats.ErrConnectionClosed
		}
		body, err := native.EncodeRoleExecuteRequest(req)
		if err != nil {
			return err
		}
		reply, err := bus.RequestConfirmedOnConn(bound, storage, native.RoleExecuteSubject, body)
		switch {
		case errors.Is(err, nats.ErrNoResponders):
			return roleservice.ErrNoExecutor
		case err != nil:
			return err
		case reply == nil:
			return errors.New("role executor returned no reply")
		case reply.Header.Get("Status") == "503":
			return roleservice.ErrNoExecutor
		case len(reply.Data) > 0:
			return fmt.Errorf("role executor failed: %s", string(reply.Data))
		default:
			return nil
		}
	}
}
