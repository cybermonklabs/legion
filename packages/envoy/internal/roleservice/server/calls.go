package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	// maxCalls is how many calls one replica works on at a time. The NATS client gives out one message
	// after another, so without places of their own one slow call would hold up all others.
	maxCalls = 256
	// laterMs is the wait of a call that finds no engine or no place, and unreadableMs that of a request
	// that this service cannot read: a sign of releases in the wrong order, so its caller keeps its role.
	laterMs      = 5_000
	unreadableMs = 60_000

	holdersVerb = "holders"
	chainVerb   = "successors"
)

// call is one verb of the service.
type call struct {
	verb string
	// from is who asks, if the reply goes to that caller's own inbox.
	from func(subject, reply string) (native.RoleServiceCaller, bool)
	// scopeless callers are services that are shown everything, so they state no scope.
	scopeless bool
	// answer reads the request, asks the engine and gives the text of the answer. An error is a request
	// that cannot be read.
	answer func(ctx context.Context, engine *roleservice.Engine, by rolelease.Caller, request []byte) ([]byte, error)
	// unavailable is the text for a call that is not decided.
	unavailable func(retryAfterMs uint64) ([]byte, error)
	// stranger is the text for a service whose scope is not the one that this service has for it, nil
	// where such a caller hears unavailable.
	stranger func() ([]byte, error)
}

func callOf[Q, A any](verb string, kinds []string, decode func([]byte) (Q, error), encode func(A) ([]byte, error),
	ask func(ctx context.Context, engine *roleservice.Engine, by rolelease.Caller, request Q) A, unavailable func(retryAfterMs uint64) A) call {
	return call{
		verb: verb,
		from: func(subject, reply string) (native.RoleServiceCaller, bool) {
			_, caller, ok := native.ParseRoleServiceSubject(subject)
			return caller, ok && slices.Contains(kinds, caller.Kind) && native.ValidRoleServiceReply(reply, caller)
		},
		answer: func(ctx context.Context, engine *roleservice.Engine, by rolelease.Caller, request []byte) ([]byte, error) {
			q, err := decode(request)
			if err != nil {
				return nil, err
			}
			return encode(ask(ctx, engine, by, q))
		},
		unavailable: func(ms uint64) ([]byte, error) { return encode(unavailable(ms)) },
	}
}

func endOf(ms uint64) native.RoleEndAnswer {
	return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: ms}
}

// calls are those of a role's holder, and what Dispatch and the daemons ask.
func calls() []call {
	holder := []string{native.RoleCallerSession}
	claim := callOf(native.RoleCallVerbClaim, holder, native.DecodeRoleClaimRequest, native.EncodeRoleClaimAnswer,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleClaimRequest) native.RoleClaimAnswer {
			return e.Claim(ctx, by, q)
		},
		func(ms uint64) native.RoleClaimAnswer {
			return native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms}
		})
	catchup := callOf(native.RoleCallVerbCatchup, holder, native.DecodeRoleCatchupRequest, native.EncodeRoleCatchupAnswer,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleCatchupRequest) native.RoleCatchupAnswer {
			return e.Page(ctx, by, q)
		},
		func(ms uint64) native.RoleCatchupAnswer {
			return native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: ms}
		})
	receipt := callOf(native.RoleCallVerbReceipt, holder, native.DecodeRoleReceiptRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleReceiptRequest) native.RoleEndAnswer {
			return e.Receipt(ctx, by, q)
		}, endOf)
	refuse := callOf(native.RoleCallVerbRefuse, holder, native.DecodeRoleRefuseRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleRefuseRequest) native.RoleEndAnswer {
			return e.Refuse(ctx, by, q)
		}, endOf)
	release := callOf(native.RoleCallVerbRelease, holder, native.DecodeRoleReleaseRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleReleaseRequest) native.RoleEndAnswer {
			return e.Release(ctx, by, q)
		}, endOf)
	holders := callOf(holdersVerb, []string{native.RoleCallerDispatch}, native.DecodeRoleHoldersRequest, native.EncodeRoleHoldersAnswer,
		func(ctx context.Context, e *roleservice.Engine, _ rolelease.Caller, q native.RoleHoldersRequest) native.RoleHoldersAnswer {
			return e.Holders(ctx, q)
		},
		func(ms uint64) native.RoleHoldersAnswer {
			return native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: ms}
		})
	return []call{claim, readCall(), catchup, receipt, refuse, release, holders, chainCall()}
}

// readCall asks who holds a role. A daemon and Dispatch take a definite answer as true, so one whose scope
// is unknown here hears that it may not ask.
func readCall() call {
	unavailable := func(ms uint64) native.RoleLeaseRead {
		return native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms}
	}
	read := callOf(native.RoleCallVerbRead, []string{native.RoleCallerSession, native.RoleCallerDaemon, native.RoleCallerDispatch},
		native.DecodeRoleLeaseReadRequest, native.EncodeRoleLeaseRead,
		func(ctx context.Context, e *roleservice.Engine, by rolelease.Caller, q native.RoleLeaseReadRequest) native.RoleLeaseRead {
			answer, err := e.ReadHolder(ctx, by, q)
			if err != nil {
				return unavailable(laterMs)
			}
			return answer
		}, unavailable)
	read.stranger = func() ([]byte, error) {
		return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
	}
	return read
}

// chainCall says which sessions one session replaced. Catch-up and the listener ask it.
func chainCall() call {
	return call{
		verb: chainVerb, scopeless: true,
		from: func(subject, reply string) (native.RoleServiceCaller, bool) {
			kind, identity, ok := native.ParseRoleChainSubject(subject)
			inbox, err := native.RoleChainReplyPrefix(kind, identity)
			return native.RoleServiceCaller{Kind: kind, Identity: identity}, ok && err == nil && strings.HasPrefix(reply, inbox+".")
		},
		answer: func(ctx context.Context, engine *roleservice.Engine, _ rolelease.Caller, request []byte) ([]byte, error) {
			ask, err := native.DecodeRoleChainRequest(request)
			var refused *native.RoleChainRequestError
			switch {
			case errors.As(err, &refused):
				return native.EncodeRoleChainAnswer(native.RoleChainAnswer{Outcome: native.RoleChainOutcomeRefused, Reason: refused.Reason}, ask)
			case err != nil:
				return nil, err
			}
			return native.EncodeRoleChainAnswer(engine.Chain(ctx, ask), ask)
		},
		unavailable: func(ms uint64) ([]byte, error) {
			return native.EncodeRoleChainAnswer(native.RoleChainAnswer{Outcome: native.RoleChainOutcomeUnavailable, RetryAfterMs: ms}, native.RoleChainRequest{})
		},
	}
}

var errScope = errors.New("the request does not state the scope that this service has for its caller")

// caller is who asks, as its sign-in says. The authority is a header, since the request is the same for
// every caller.
func (e *Endpoint) caller(subject native.RoleServiceCaller, header micro.Headers) (rolelease.Caller, error) {
	authority, err := native.DecodeRoleRequestAuthority([]byte(header.Get(native.RoleAuthorityHeader)))
	if err != nil {
		return rolelease.Caller{}, fmt.Errorf("%w: %w", errScope, err)
	}
	verified, err := native.ValidateRoleAuthority(subject, authority, e.trusted.scopeOf(subject))
	if err != nil {
		return rolelease.Caller{}, fmt.Errorf("%w: %w", errScope, err)
	}
	return callerOf(verified, subject.ContextID), nil
}

func callerOf(verified native.VerifiedDelegatedCaller, contextID string) rolelease.Caller {
	return rolelease.Caller{
		Kind: rolelease.CallerKind(verified.Kind), Principal: verified.Identity, Session: verified.Session, Context: contextID,
		Projects: slices.Clone(verified.Scope.Projects), SeesAll: verified.Scope.Scope == native.RoleScopeAll,
	}
}

// AnswerCalls takes the calls of role holders beside the sends. While engine gives none, every call hears
// unavailable.
func (e *Endpoint) AnswerCalls(engine func() *roleservice.Engine) error {
	for _, c := range calls() {
		take := func(message micro.Request) { e.takeCall(c, engine, message) }
		if err := e.service.AddEndpoint(c.verb, micro.HandlerFunc(take), micro.WithEndpointSubject(native.RoleServicePrefix+c.verb+".>")); err != nil {
			return errors.Join(err, e.service.Stop())
		}
	}
	return nil
}

func (e *Endpoint) takeCall(c call, engine func() *roleservice.Engine, message micro.Request) {
	reply := message.Reply()
	caller, ok := c.from(message.Subject(), reply)
	if !ok {
		e.logger.Warn("role call not answered: its subject and its reply subject are not one allowed caller's own", "subject", message.Subject(), "reply", reply)
		return
	}
	select {
	case e.places <- struct{}{}:
		data, header := message.Data(), message.Headers()
		go func() {
			defer func() { <-e.places }()
			e.answerCall(c, engine(), caller, header, reply, data)
		}()
	default:
		e.logger.Warn("role call turned away: every place for a call is taken", "call", c.verb, "caller", caller.Identity)
		e.reply(c, reply, func() ([]byte, error) { return c.unavailable(laterMs) })
	}
}

func (e *Endpoint) answerCall(c call, engine *roleservice.Engine, caller native.RoleServiceCaller, header micro.Headers, reply string, data []byte) {
	var by rolelease.Caller
	var err error
	if !c.scopeless {
		by, err = e.caller(caller, header)
	}
	if err != nil {
		e.logger.Error("role call refused for its scope", "call", c.verb, "caller_kind", caller.Kind, "caller", caller.Identity, "setting", trustedSetting, "error", err)
		if c.stranger != nil && caller.Kind != native.RoleCallerSession {
			e.reply(c, reply, c.stranger)
			return
		}
		e.reply(c, reply, func() ([]byte, error) { return c.unavailable(unreadableMs) })
		return
	}
	if engine == nil {
		e.reply(c, reply, func() ([]byte, error) { return c.unavailable(laterMs) })
		return
	}
	answer, err := c.answer(context.Background(), engine, by, data)
	if err != nil {
		e.logger.Error("role call cannot be read", "call", c.verb, "caller_kind", caller.Kind, "caller", caller.Identity, "error", err)
		e.reply(c, reply, func() ([]byte, error) { return c.unavailable(unreadableMs) })
		return
	}
	e.publish(&nats.Msg{Subject: reply, Data: answer})
}

func (e *Endpoint) reply(c call, reply string, text func() ([]byte, error)) {
	body, err := text()
	if err != nil {
		e.logger.LogAttrs(context.Background(), slog.LevelError, "role call's answer cannot be encoded", slog.String("call", c.verb), slog.Any("error", err))
		return
	}
	e.publish(&nats.Msg{Subject: reply, Data: body})
}
