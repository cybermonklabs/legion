package programcalls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	roleAwayRetry    = 5 * time.Second
	roleListReadWait = 5 * time.Second
	roleListReads    = 3
)

var (
	errRoleServiceAbsent = errors.New("no role service took the call, so nothing was done")
	errRoleServiceSilent = errors.New("the role service gave no answer that can be read")
	errRoleCallTooLarge  = errors.New("the call is larger than the role service's hub takes")
	errRoleNotAllowed    = errors.New("the role service does not let this caller act on the role")
	errCallerUnproved    = errors.New("the caller's token does not say what it may do in the form that the role service reads")
	errHolderUnread      = errors.New("the listener cannot read now how the holder of the role runs")
)

type roleCallRefused struct {
	status  int
	message string
}

func (e *roleCallRefused) Error() string {
	return fmt.Sprintf("the role service refused the call with %d: %s", e.status, e.message)
}

// roleAway is a role that nobody serves to this caller for a moment. maybeDone says that the call may have
// been carried out all the same.
type roleAway struct {
	role      string
	dispatch  bool
	retry     time.Duration
	cause     error
	maybeDone bool
	counted   *metrics.Counter
}

func (e *roleAway) Unwrap() error { return e.cause }

func (e *roleAway) Error() string {
	text := fmt.Sprintf("the role service, which serves role %s, did not say what this listener asked", e.role)
	switch {
	case e.dispatch:
		text = fmt.Sprintf("this listener does not serve role %s, and Dispatch asks the listener for it and not the role service itself", e.role)
	case e.role == "":
		text = "the role service did not say who holds its roles"
	}
	if e.cause != nil {
		text += ": " + e.cause.Error()
	}
	return text
}

func (e *roleAway) why() string {
	if e.dispatch {
		return "dispatch_through_listener"
	}
	return "service_silent"
}

type roleCaller = native.VerifiedDelegatedCaller

type roleService struct {
	client    *bus.Client
	tryAgain  *metrics.Counter
	identity  string
	scope     native.CanonicalScope
	contextID string
	replies   string
}

func newRoleService(client *bus.Client, machineID string, tryAgain *metrics.Counter) (*roleService, error) {
	scope, err := natsgrant.RoleListenerScope(machineID, true, nil)
	if err != nil {
		return nil, err
	}
	s := &roleService{client: client, tryAgain: tryAgain, identity: bus.ListenerSpelling(machineID), scope: scope}
	if s.contextID, err = native.ListenerContextID(s.identity, scope); err != nil {
		return nil, err
	}
	s.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerListener, s.identity, s.contextID)
	return s, err
}

// granted fails only where the hub refuses this listener the service's answers. Any other error can be an
// outage, and an outage ends no listener.
func (s *roleService) granted(ctx context.Context) error {
	answers := s.replies + ".>"
	taken, err := s.client.SubscribeAccepted(ctx, s.client.Connection, answers, func() (*nats.Subscription, error) {
		return s.client.Connection().SubscribeSync(answers)
	})
	if taken != nil {
		_ = taken.Unsubscribe()
	}
	if errors.Is(err, bus.ErrSubscriptionRefused) {
		return fmt.Errorf("the entry of this listener at the auth service gives it another scope at the role service than ENVOY_MACHINE_ID does, so the listener ends: %w", err)
	}
	return nil
}

func (s *roleService) authority(caller *roleCaller) native.RoleRequestAuthority {
	return native.RoleRequestAuthority{Ceiling: &s.scope, Delegated: caller}
}

func (s *roleService) ask(ctx context.Context, verb string, caller *roleCaller, body []byte) ([]byte, error) {
	subject, err := native.RoleServiceSubject(verb, native.RoleCallerListener, s.identity, s.contextID)
	if err != nil {
		return nil, err
	}
	question := nats.NewMsg(subject)
	question.Data, question.Reply = body, s.replies+"."+id.New()
	if verb != native.RoleSendVerb {
		authority, err := native.EncodeRoleRequestAuthority(s.authority(caller))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errCallerUnproved, err)
		}
		question.Header.Set(native.RoleAuthorityHeader, string(authority))
	}
	conn := s.client.Connection()
	if conn == nil || !conn.IsConnected() {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, nats.ErrDisconnected)
	}
	answers, err := conn.SubscribeSync(question.Reply)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, context.Cause(ctx))
	}
	switch err := conn.PublishMsg(question); {
	case errors.Is(err, nats.ErrMaxPayload):
		return nil, errRoleCallTooLarge
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	}
	answer, err := answers.NextMsgWithContext(ctx)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errRoleServiceSilent, err)
	}
	if code := answer.Header.Get(micro.ErrorCodeHeader); code != "" {
		status, err := strconv.Atoi(code)
		if err != nil || status >= http.StatusInternalServerError {
			return nil, fmt.Errorf("%w: it answered %s", errRoleServiceSilent, code)
		}
		return nil, &roleCallRefused{status: status, message: answer.Header.Get(micro.ErrorHeader)}
	}
	return answer.Data, nil
}

func askRoleService[Q, A any](ctx context.Context, s *roleService, verb string, caller *roleCaller, question Q,
	encode func(Q) ([]byte, error), decode func([]byte) (A, error)) (answer A, err error) {
	body, err := encode(question)
	if err != nil {
		return answer, &roleCallRefused{status: http.StatusBadRequest, message: err.Error()}
	}
	raw, err := s.ask(ctx, verb, caller, body)
	if err != nil {
		return answer, err
	}
	if answer, err = decode(raw); err != nil {
		return answer, fmt.Errorf("%w: %w", errRoleServiceSilent, err)
	}
	return answer, nil
}

func (s *roleService) holder(ctx context.Context, caller *roleCaller, role contracts.RoleClaimName) (native.RoleLeaseRead, error) {
	return askRoleService(ctx, s, native.RoleCallVerbRead, caller, native.RoleLeaseReadRequest{Role: role.Role, Project: role.Project},
		native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
}

func (s *roleService) page(ctx context.Context, after string) (native.RoleHoldersAnswer, error) {
	return askRoleService(ctx, s, native.RoleHoldersVerb, nil, native.RoleHoldersRequest{After: after},
		native.EncodeRoleHoldersRequest, native.DecodeRoleHoldersAnswer)
}

func (s *roleService) send(ctx context.Context, caller roleCaller, send native.RoleSendRequest) (native.RoleSendAnswer, error) {
	send.Authority = s.authority(&caller)
	answer, err := askRoleService(ctx, s, native.RoleSendVerb, &caller, send, native.EncodeRoleSendRequest, native.DecodeRoleSendAnswer)
	if err != nil && native.RoleSendRequestBytes(send) > native.RoleServiceRequestMaxBytes {
		err = errRoleCallTooLarge
	}
	return answer, err
}

func (s *roleService) away(role string) *roleAway {
	return &roleAway{role: role, retry: roleAwayRetry, counted: s.tryAgain}
}

func (s *roleService) throughListener(role string) *roleAway {
	away := s.away(role)
	away.dispatch = true
	return away
}

func (s *roleService) later(role string, retryAfter time.Duration, why string) *roleAway {
	away := s.away(role)
	away.cause = errors.New(why)
	if retryAfter != 0 {
		away.retry = retryAfter
	}
	return away
}

// silent keeps a refusal of the call as it is, and makes each other failure one that the caller can repeat.
func (s *roleService) silent(role string, err error) error {
	if _, refused := errors.AsType[*roleCallRefused](err); refused || errors.Is(err, errRoleCallTooLarge) || errors.Is(err, errCallerUnproved) {
		return err
	}
	away := s.away(role)
	away.cause = err
	return away
}

func writeRoleRefused(w http.ResponseWriter, err error, send bool) (status int, ok bool) {
	if away, is := errors.AsType[*roleAway](err); is {
		return writeRoleAway(w, away, send), true
	}
	said, refused := errors.AsType[*roleCallRefused](err)
	switch {
	case refused:
		status = said.status
	case errors.Is(err, errRoleCallTooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, errRoleNotAllowed), errors.Is(err, errCallerUnproved):
		status = http.StatusForbidden
	default:
		return 0, false
	}
	writeJSONError(w, status, err.Error())
	return status, true
}

func writeRoleAway(w http.ResponseWriter, away *roleAway, send bool) int {
	away.counted.Inc([2]string{"cause", away.why()})
	seconds := max(1, int(away.retry/time.Second))
	text := fmt.Sprintf("%s. Nothing was stored or changed. Try again in %d seconds.", away.Error(), seconds)
	code := listenerwire.CodeBusUnanswered
	switch {
	case away.maybeDone:
		text = fmt.Sprintf("%s. The call may have been carried out: send the same call again in %d seconds.", away.Error(), seconds)
		if send {
			code = listenerwire.CodeMaybeStored
		}
	case send:
		code, text = listenerwire.CodeNotSent, contracts.MessageNotSentPrefix+": "+text
	}
	return writeOutage(w, code, text, strconv.Itoa(seconds))
}

func publicScope(onBehalfOf string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: onBehalfOf}
}

// roleCaller is the caller as the role service hears of it, who acts as sessionID. A daemon acts as itself.
func (c *call) roleCaller(sessionID string) (roleCaller, error) {
	if c.caller.Daemon {
		name, err := listenerwire.LegionProjectToken(c.caller.DaemonProject)
		return roleCaller{Kind: native.RoleCallerDaemon, Identity: name, Scope: native.CanonicalScope{
			Scope: native.RoleScopeNamed, Projects: []string{c.caller.DaemonProject},
			OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDaemon, name),
		}}, err
	}
	asks := roleCaller{Kind: native.RoleCallerSession, Identity: sessionID, Session: sessionID}
	switch {
	case c.caller.Broker && c.caller.Token.Authority == nil:
		return roleCaller{}, errCallerUnproved
	case c.caller.Broker:
		asks.Scope = *c.caller.Token.Authority
		asks.Scope.Member = ""
	case c.caller.Principal != "":
		asks.Scope = publicScope("oidc:" + c.caller.Principal)
	default:
		asks.Scope = publicScope(native.RoleUnverified)
	}
	if sessionID == "" {
		asks.Kind, asks.Identity = native.RoleCallerUnnamed, native.RoleUnnamedIdentity
	}
	return asks, nil
}

// roleHolder is who holds a role. record is the presence of the process that the lease names, or else the
// newest of its session.
type roleHolder struct {
	state        listenerwire.RoleState
	session      string
	sessionState listenerwire.SessionState
	process      string
	handedBack   bool
	epoch        uint64
	lastSeen     int64
	record       native.Presence
}

func (c *call) resolve(ctx context.Context, caller *roleCaller, role string) (roleHolder, error) {
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return roleHolder{}, invalid(err.Error(), "role")
	}
	read, err := c.roles.holder(ctx, caller, name)
	switch {
	case err != nil:
		return roleHolder{}, c.roles.silent(role, err)
	case read.Result == native.LeaseResultNotAllowed:
		return roleHolder{}, errRoleNotAllowed
	case read.Result == native.LeaseResultUnavailable:
		return roleHolder{}, c.roles.later(role, time.Duration(read.RetryAfterMs)*time.Millisecond, "it cannot say now who holds the role")
	case read.Holder == nil:
		return roleHolder{state: roles.Unclaimed}, nil
	}
	held := roleHolder{
		state: roles.Lapsed, session: read.Holder.Session, sessionState: listenerwire.SessionState(read.Holder.HolderState),
		process: read.Holder.ClientInstanceID, handedBack: read.Holder.HandedBack, epoch: read.HolderEpoch,
	}
	if held.sessionState == listenerwire.SessionLive {
		held.state = roles.Live
	}
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, holderReadTimeout)
	defer cancel()
	present, err := c.hear(ctx, held.session)
	if err != nil {
		return roleHolder{}, errHolderUnread
	}
	entry, _ := newestOf(present.SessionPresence)
	for _, process := range present.Entries {
		if process.ClientInstanceID == held.process {
			entry = process
		}
	}
	held.record, held.lastSeen = recordOf(entry), millis(entry.StoredAt)
	if read.Holder.LastSeen != nil {
		held.lastSeen = *read.Holder.LastSeen
	}
	return held, nil
}

// readHolders is the roles that each session holds, by the keys of their claims.
func (f *Front) readHolders(ctx context.Context) (map[string][]string, error) {
	for range roleListReads {
		holders, whole, err := f.roles.allHolders(ctx)
		if err != nil {
			f.logger.Warn("listener could not read who holds the roles", slog.String("error", err.Error()))
			return nil, err
		}
		if !whole {
			continue
		}
		held := map[string][]string{}
		for _, holder := range holders {
			held[holder.Session] = append(held[holder.Session], contracts.RoleClaimKey(holder.Project, holder.Role))
		}
		for _, keys := range held {
			slices.Sort(keys)
		}
		return held, nil
	}
	return nil, f.roles.later("", 0, "the groups of roles changed their side during each read of who holds a role")
}

func (s *roleService) allHolders(ctx context.Context) (holders []native.RoleHeldBy, whole bool, err error) {
	first, err := s.page(ctx, "")
	for page := first; ; {
		switch {
		case err != nil:
			return nil, false, s.silent("", err)
		case page.Result != native.RoleHoldersResultPage:
			return nil, false, s.later("", time.Duration(page.RetryAfterMs)*time.Millisecond, "it cannot list the held roles now")
		case page.Small != first.Small, page.Rest != first.Rest, page.ListenerServesAll != first.ListenerServesAll:
			return nil, false, nil
		}
		holders = append(holders, page.Holders...)
		if page.Next == "" {
			return holders, true, nil
		}
		page, err = s.page(ctx, page.Next)
	}
}

func (f *Front) heldRoles(ctx context.Context) (map[string][]string, error) {
	held, err := f.holders.get(ctx)
	if err != nil && ctx.Err() != nil {
		return nil, f.roles.later("", 0, "it did not list the held roles in time")
	}
	return held, err
}
