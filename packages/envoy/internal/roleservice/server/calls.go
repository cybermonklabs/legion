package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	maxCalls     = 256
	laterMs      = 5_000
	unreadableMs = 60_000

	chainVerb = "successors"
)

type call struct {
	verb        string
	from        func(subject, reply string) (native.RoleServiceCaller, bool)
	scopeless   bool
	passed      []string
	answer      func(ctx context.Context, engine *roleservice.Engine, by Caller, request []byte) ([]byte, error)
	unavailable func(retryAfterMs uint64) ([]byte, error)
	stranger    func() ([]byte, error)
}

func callOf[Q, A any](verb string, kinds, passed []string, decode func([]byte) (Q, error), encode func(A) ([]byte, error),
	ask func(ctx context.Context, engine *roleservice.Engine, by Caller, request Q) A, unavailable func(retryAfterMs uint64) A) call {
	return call{
		verb: verb, passed: passed,
		from: func(subject, reply string) (native.RoleServiceCaller, bool) {
			_, caller, ok := native.ParseRoleServiceSubject(subject)
			takes := slices.Contains(kinds, caller.Kind) || caller.Kind == native.RoleCallerListener && len(passed) > 0
			return caller, ok && takes && native.ValidRoleServiceReply(reply, caller)
		},
		answer: func(ctx context.Context, engine *roleservice.Engine, by Caller, request []byte) ([]byte, error) {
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

func unreadHolder(ms uint64) native.RoleLeaseRead {
	return native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms}
}

func calls(pass *Pass) []call {
	holder := []string{native.RoleCallerSession}
	claim := callOf(native.RoleCallVerbClaim, holder, holder, native.DecodeRoleClaimRequest, native.EncodeRoleClaimAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleClaimRequest) native.RoleClaimAnswer {
			return e.Claim(ctx, callerOf(by), q)
		},
		func(ms uint64) native.RoleClaimAnswer {
			return native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms}
		})
	claim.stranger = func() ([]byte, error) {
		return native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})
	}
	catchup := callOf(native.RoleCallVerbCatchup, holder, holder, native.DecodeRoleCatchupRequest, native.EncodeRoleCatchupAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleCatchupRequest) native.RoleCatchupAnswer {
			return e.Page(ctx, callerOf(by), q)
		},
		func(ms uint64) native.RoleCatchupAnswer {
			return native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: ms}
		})
	receipt := callOf(native.RoleCallVerbReceipt, holder, holder, native.DecodeRoleReceiptRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleReceiptRequest) native.RoleEndAnswer {
			return e.Receipt(ctx, callerOf(by), q, pass.asksFor(by))
		}, endOf)
	refuse := callOf(native.RoleCallVerbRefuse, holder, holder, native.DecodeRoleRefuseRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleRefuseRequest) native.RoleEndAnswer {
			return e.Refuse(ctx, callerOf(by), q, pass.asksFor(by))
		}, endOf)
	release := callOf(native.RoleCallVerbRelease, holder, holder, native.DecodeRoleReleaseRequest, native.EncodeRoleEndAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleReleaseRequest) native.RoleEndAnswer {
			return e.Release(ctx, callerOf(by), q)
		}, endOf)
	holders := callOf(native.RoleHoldersVerb, []string{native.RoleCallerDispatch}, []string{native.RoleCallerListener},
		native.DecodeRoleHoldersRequest, native.EncodeRoleHoldersAnswer,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleHoldersRequest) native.RoleHoldersAnswer {
			return e.Holders(ctx, callerOf(by), q)
		},
		func(ms uint64) native.RoleHoldersAnswer {
			return native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: ms}
		})
	return []call{claim, readCall(pass), catchup, receipt, refuse, release, holders, chainCall()}
}

func readCall(pass *Pass) call {
	read := callOf(native.RoleCallVerbRead, []string{native.RoleCallerSession, native.RoleCallerDaemon, native.RoleCallerDispatch},
		[]string{native.RoleCallerSession, native.RoleCallerDaemon, native.RoleCallerListener}, native.DecodeRoleLeaseReadRequest, native.EncodeRoleLeaseRead,
		func(ctx context.Context, e *roleservice.Engine, by Caller, q native.RoleLeaseReadRequest) native.RoleLeaseRead {
			answer, err := e.ReadHolder(ctx, callerOf(by), q)
			switch {
			case err == nil:
				return answer
			case by.Subject.Kind == native.RoleCallerListener:
				return unreadHolder(laterMs)
			}
			return pass.Read(ctx, by, q)
		}, unreadHolder)
	read.stranger = func() ([]byte, error) {
		return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
	}
	return read
}

func chainCall() call {
	return call{
		verb: chainVerb, scopeless: true,
		from: func(subject, reply string) (native.RoleServiceCaller, bool) {
			kind, identity, ok := native.ParseRoleChainSubject(subject)
			if ok && kind == native.RoleChainCallerListener {
				return listenerOfEveryProject(identity, reply)
			}
			inbox, err := native.RoleChainReplyPrefix(kind, identity)
			return native.RoleServiceCaller{Kind: kind, Identity: identity}, ok && err == nil &&
				strings.HasPrefix(reply, inbox+"."+native.RoleReplyToken+".")
		},
		answer: func(ctx context.Context, engine *roleservice.Engine, _ Caller, request []byte) ([]byte, error) {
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

func listenerOfEveryProject(identity, reply string) (native.RoleServiceCaller, bool) {
	caller := native.RoleServiceCaller{Kind: native.RoleCallerListener, Identity: identity}
	scope, err := natsgrant.RoleListenerScope(identity, true, nil)
	if err != nil {
		return caller, false
	}
	caller.ContextID, err = native.ListenerContextID(identity, scope)
	return caller, err == nil && native.ValidRoleServiceReply(reply, caller)
}

var errPassed = errors.New("a listener does not make this call for such a caller")

func (e *Endpoint) caller(c call, subject native.RoleServiceCaller, header micro.Headers) (Caller, error) {
	caller := Caller{Subject: subject}
	if c.scopeless {
		return caller, nil
	}
	authority, err := native.DecodeRoleRequestAuthority([]byte(header.Get(rolecaller.AuthorityHeader)))
	if err == nil {
		caller, err = e.proven(subject, authority, c.passed)
	}
	if err != nil && !errors.Is(err, errPassed) {
		err = fmt.Errorf("the request does not state the scope that this service has for its caller: %w", err)
	}
	return caller, err
}

func (e *Endpoint) proven(subject native.RoleServiceCaller, authority native.RoleRequestAuthority, passed []string) (Caller, error) {
	if subject.Kind == native.RoleCallerListener {
		if err := checkPassed(authority.Delegated, passed); err != nil {
			return Caller{Subject: subject}, fmt.Errorf("%w: %w", errPassed, err)
		}
	}
	verified, ceiling, err := native.ValidateRoleAuthority(subject, authority, e.trusted.scopeOf(subject))
	if err != nil {
		return Caller{Subject: subject}, err
	}
	return Caller{Subject: subject, Verified: verified, Ceiling: ceiling}, nil
}

func checkPassed(delegated *native.VerifiedDelegatedCaller, passed []string) error {
	kind := native.RoleCallerListener
	if delegated != nil {
		kind = delegated.Kind
	}
	switch {
	case !slices.Contains(passed, kind):
		return errors.New(kind)
	case kind == native.RoleCallerDaemon:
		return checkDaemon(delegated.Identity, delegated.Scope)
	}
	return nil
}

func callerOf(caller Caller) rolelease.Caller {
	verified := caller.Verified
	by := rolelease.Caller{
		Kind: rolelease.CallerKind(verified.Kind), Principal: verified.Identity, Session: verified.Session,
		Projects: slices.Clone(verified.Scope.Projects), SeesAll: verified.Scope.Scope == native.RoleScopeAll,
	}
	if verified.Kind == native.RoleCallerSession || verified.Kind == native.RoleCallerUnnamed {
		by.Principal = roleservice.PrincipalOf(verified.Scope)
	}
	if caller.Subject.Kind == native.RoleCallerSession {
		by.Context, by.Limited = caller.Subject.ContextID, verified.Scope.Member != native.TokenMemberFull
	}
	if ceiling := caller.Ceiling; ceiling != nil && ceiling.Scope != native.RoleScopeAll {
		by.Ceiling = rolelease.Visibility{Known: true, Projects: ceiling.Projects}
	}
	return by
}

// AnswerCalls takes the calls about roles beside the sends. While engine gives none, every call hears
// unavailable. pass asks a listener who holds a role that a listener serves.
func (e *Endpoint) AnswerCalls(engine func() *roleservice.Engine, pass *Pass) error {
	for _, c := range calls(pass) {
		take := func(message micro.Request) { e.takeCall(c, engine, message) }
		if err := e.service.AddEndpoint(c.verb, micro.HandlerFunc(take), micro.WithEndpointSubject(native.RoleServicePrefix+c.verb+".>")); err != nil {
			return errors.Join(err, e.service.Stop())
		}
	}
	return nil
}

// AnswerCall is what an Endpoint answers to one call about a role, for a caller that has no NATS connection to
// it. It is nil where the Endpoint gives no answer. A role that a listener serves is unavailable.
func AnswerCall(engine *roleservice.Engine, trusted TrustedScopes, logger *slog.Logger, subject, reply string, header map[string][]string, request []byte) []byte {
	e := &Endpoint{trusted: trusted, logger: logger}
	for _, c := range calls(NewPass(new(nats.Conn), logger, nil)) {
		if strings.HasPrefix(subject, native.RoleServicePrefix+c.verb+".") {
			if caller, ok := e.callerOfCall(c, subject, reply); ok {
				return e.answerCall(context.Background(), c, engine, caller, header, request)
			}
		}
	}
	return nil
}

func (e *Endpoint) callerOfCall(c call, subject, reply string) (native.RoleServiceCaller, bool) {
	caller, ok := c.from(subject, reply)
	if !ok {
		e.logger.Warn("role call not answered: its subject and its reply subject are not one allowed caller's own", "subject", subject, "reply", reply)
	}
	return caller, ok
}

func (e *Endpoint) takeCall(c call, engine func() *roleservice.Engine, message micro.Request) {
	reply := message.Reply()
	caller, ok := e.callerOfCall(c, message.Subject(), reply)
	if !ok {
		return
	}
	select {
	case e.places <- struct{}{}:
		data, header := message.Data(), message.Headers()
		go func() {
			defer func() { <-e.places }()
			ctx, changed := context.Background(), neverChanged
			if caller.Kind == native.RoleCallerListener && c.verb != native.RoleHoldersVerb {
				ctx, changed = roleservice.PassedOn(ctx)
			}
			if answer := e.answerCall(ctx, c, engine(), caller, header, data); answer != nil {
				e.publish(reply, saysChanged(&nats.Msg{Data: answer}, changed))
			}
		}()
	default:
		e.logger.Warn("role call turned away: every place for a call is taken", "call", c.verb, "caller", caller.Identity)
		e.reply(reply, e.written(c, func() ([]byte, error) { return c.unavailable(laterMs) }))
	}
}

func (e *Endpoint) answerCall(ctx context.Context, c call, engine *roleservice.Engine, caller native.RoleServiceCaller, header micro.Headers, data []byte) []byte {
	by, err := e.caller(c, caller, header)
	if err != nil {
		e.logger.Error("role call refused for its scope", "call", c.verb, "caller_kind", caller.Kind, "caller", caller.Identity, "error", err)
		provesItself := caller.Kind == native.RoleCallerSession || caller.Kind == native.RoleCallerListener
		if c.stranger != nil && (errors.Is(err, errPassed) || !provesItself) {
			return e.written(c, c.stranger)
		}
		return e.written(c, func() ([]byte, error) { return c.unavailable(unreadableMs) })
	}
	if engine == nil {
		return e.written(c, func() ([]byte, error) { return c.unavailable(laterMs) })
	}
	answer, err := c.answer(ctx, engine, by, data)
	if err != nil {
		e.logger.Error("role call cannot be read", "call", c.verb, "caller_kind", caller.Kind, "caller", caller.Identity, "error", err)
		return e.written(c, func() ([]byte, error) { return c.unavailable(unreadableMs) })
	}
	if !engine.Stands() {
		return e.written(c, func() ([]byte, error) { return c.unavailable(laterMs) })
	}
	return answer
}

func neverChanged() (uint64, bool) { return 0, false }

func saysChanged(answer *nats.Msg, changed func() (number uint64, changed bool)) *nats.Msg {
	if number, yes := changed(); yes {
		if answer.Header == nil {
			answer.Header = nats.Header{}
		}
		answer.Header.Set(native.RoleSideChangedHeader, strconv.FormatUint(number, 10))
	}
	return answer
}

func (e *Endpoint) written(c call, text func() ([]byte, error)) []byte {
	body, err := text()
	if err != nil {
		e.logger.LogAttrs(context.Background(), slog.LevelError, "role call's answer cannot be encoded", slog.String("call", c.verb), slog.Any("error", err))
		return nil
	}
	return body
}

func (e *Endpoint) reply(to string, answer []byte) {
	if answer != nil {
		e.publish(to, &nats.Msg{Data: answer})
	}
}
