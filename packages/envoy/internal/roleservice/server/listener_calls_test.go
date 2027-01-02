package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

const (
	hubListener  = "example-hub"
	edgeListener = "example-edge"
	soft, hard   = native.RoleClaimModeSoft, native.RoleClaimModeHard
)

var listenerCalls = []string{
	native.RoleSendVerb, native.RoleCallVerbClaim, native.RoleCallVerbRelease, native.RoleCallVerbRead, native.RoleHoldersVerb,
	native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRefuse,
}

func served(names ...string) roles.Group { return roles.Group{Side: roles.GroupService, Roles: names} }

func acme(name string) rolelease.Role { return rolelease.Role{Project: "ACME", Name: name} }

func public(who string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: who}
}

func startGranted(t *testing.T, small, rest roles.Group) *service {
	t.Helper()
	hub := startCallout(t, map[string]string{
		"role-service/-/*": "service", "role-storage/-/*": "service", "listener/" + hubListener + "/*": hubListener,
		"edge-listener/" + edgeListener + "/ACME": edgeListener, "dispatch/dispatch-a/*": "dispatch-a", "daemon/-/-": "acme",
	}, testnatscallout.DaemonProjects("system:serviceaccount:example-ns:acme", "ACME"))
	cluster := &testnats.Cluster{Servers: []*testnats.Server{testnats.ServerAt(hub.URL())}}
	trusted := TrustedScopes{{native.RoleCallerDaemon, "acme"}: behind("daemon:acme", named("ACME"))}
	return startServiceOn(t, cluster, hub.Admin, trusted, loginLeft, func(s *service, shifts *Shifts) {
		shifts.Options.PassEvery = time.Hour
		shifts.Calls = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(s.url, nats.UserInfo(natscred.RoleServiceUser, "service"), nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.NoReconnect())
		}
		shifts.Stores = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(s.url, nats.UserInfo(natscred.RoleStorageUser, "service"), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox), nats.NoReconnect())
		}
		rolestoretest.Private(t, s.admin, "PRIV")
		rolestoretest.Serve(t, s.admin, small, rest)
	})
}

func (s *service) signIn(t *testing.T, token string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(s.url, append(options, nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

type speaker struct {
	*caller
	s                         *service
	kind, identity, contextID string
	authority                 native.RoleRequestAuthority
}

func (s *service) speaker(t *testing.T, kind, identity, contextID string, authority native.RoleRequestAuthority, connect func(inbox nats.Option) *nats.Conn) speaker {
	t.Helper()
	return speaker{caller: callerOn(t, kind, identity, contextID, connect), s: s, kind: kind, identity: identity, contextID: contextID, authority: authority}
}

func (s *service) session(t *testing.T, id string, scope native.CanonicalScope) speaker {
	t.Helper()
	return s.speaker(t, native.RoleCallerSession, id, sessionContext(t, id, scope), native.RoleRequestAuthority{Scope: &scope},
		func(inbox nats.Option) *nats.Conn { return s.connect(t, inbox) })
}

func (s *service) signedIn(t *testing.T, kind, identity string, scope native.CanonicalScope) speaker {
	t.Helper()
	return s.speaker(t, kind, identity, "", native.RoleRequestAuthority{Scope: &scope},
		func(inbox nats.Option) *nats.Conn { return s.signIn(t, identity, inbox) })
}

func (s *service) listener(t *testing.T, id string, projects ...string) speaker {
	t.Helper()
	ceiling, err := natsgrant.RoleListenerScope(id, len(projects) == 0, projects)
	require.NoError(t, err)
	contextID, err := native.ListenerContextID(id, ceiling)
	require.NoError(t, err)
	return s.speaker(t, native.RoleCallerListener, id, contextID, native.RoleRequestAuthority{Ceiling: &ceiling},
		func(inbox nats.Option) *nats.Conn { return s.signIn(t, id, inbox) })
}

func (p speaker) naming(caller native.VerifiedDelegatedCaller) speaker {
	p.authority.Delegated = &caller
	return p
}

func (p speaker) forSession(id string, scope native.CanonicalScope) speaker {
	return p.naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: id, Session: id, Process: "p1", Scope: scope})
}

func callFor[Q, A any](t *testing.T, p speaker, verb string, ask Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	t.Helper()
	request, err := encode(ask)
	require.NoError(t, err)
	subject, err := native.RoleServiceSubject(verb, p.kind, p.identity, p.contextID)
	require.NoError(t, err)
	answer, err := decode(p.s.askOn(t, p.conn, subject, &p.authority, request))
	require.NoError(t, err)
	return answer
}

func (p speaker) claim(t *testing.T, role rolelease.Role, mode, previous string) native.RoleClaimAnswer {
	t.Helper()
	ask := native.RoleClaimRequest{Role: role.Name, Project: role.Project, ClientInstanceID: "p1", Mode: mode, PreviousSessionID: previous}
	return callFor(t, p, native.RoleCallVerbClaim, ask, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
}

func (p speaker) takes(t *testing.T, role rolelease.Role) (epoch uint64) {
	t.Helper()
	answer := p.claim(t, role, soft, "")
	require.Equal(t, native.RoleClaimResultHeld, answer.Result, "%+v\n%s", answer, p.s.logs)
	return answer.HolderEpoch
}

func (p speaker) release(t *testing.T, role rolelease.Role, epoch uint64, mode string) native.RoleEndAnswer {
	t.Helper()
	ask := native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: epoch}, Mode: mode}
	return callFor(t, p, native.RoleCallVerbRelease, ask, native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
}

func (p speaker) read(t *testing.T, role rolelease.Role) native.RoleLeaseRead {
	t.Helper()
	ask := native.RoleLeaseReadRequest{Role: role.Name, Project: role.Project}
	return callFor(t, p, native.RoleCallVerbRead, ask, native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
}

func (p speaker) mail(t *testing.T, role rolelease.Role, epoch uint64) native.RoleCatchupAnswer {
	t.Helper()
	ask := native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: epoch}}
	return callFor(t, p, native.RoleCallVerbCatchup, ask, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
}

func (p speaker) confirms(t *testing.T, role rolelease.Role, epoch uint64, copied native.RoleMailCopy) string {
	t.Helper()
	ask := native.RoleReceiptRequest{HeldRole: native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: epoch}, Copy: copied.Copy, Seq: copied.Seq}
	return callFor(t, p, native.RoleCallVerbReceipt, ask, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer).Result
}

func (p speaker) refuses(t *testing.T, role rolelease.Role, epoch uint64, copied native.RoleMailCopy) string {
	t.Helper()
	ask := native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: epoch}, Copy: copied.Copy, Seq: copied.Seq},
		Reason:             native.DeadLetterReason{Kind: "unsupported_format"},
	}
	return callFor(t, p, native.RoleCallVerbRefuse, ask, native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer).Result
}

func (p speaker) holders(t *testing.T) native.RoleHoldersAnswer {
	t.Helper()
	return callFor(t, p, native.RoleHoldersVerb, native.RoleHoldersRequest{}, native.EncodeRoleHoldersRequest, native.DecodeRoleHoldersAnswer)
}

func holdersOf(answer native.RoleHoldersAnswer) map[string]string {
	held := map[string]string{}
	for _, h := range answer.Holders {
		held[h.Project+"/"+h.Role] = h.Session
	}
	return held
}

func (p speaker) request(t *testing.T, id string, role rolelease.Role, fields map[string]any) native.RoleSendRequest {
	t.Helper()
	stated := map[string]any{"topic": contracts.RoleTopicPrefix + role.Key(), "source_session": nil}
	maps.Copy(stated, fields)
	request := sendOf(t, id, native.CanonicalScope{}, stated)
	request.Role, request.Project, request.Projects, request.Authority = role.Name, role.Project, nil, p.authority
	return request
}

func (p speaker) sends(t *testing.T, id string, role rolelease.Role, fields map[string]any) native.RoleSendAnswer {
	t.Helper()
	answer := p.send(t, p.request(t, id, role, fields))
	require.Empty(t, answer.code, "%+v", answer)
	return answer.RoleSendAnswer
}

func (s *service) stream(t *testing.T) nats.JetStreamContext {
	t.Helper()
	js, err := s.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

func (s *service) written(t *testing.T) map[string]uint64 {
	t.Helper()
	last := map[string]uint64{}
	streams := []string{"KV_" + bus.RoleLeasesBucket, "KV_" + bus.RoleSuccessionBucket, "KV_" + bus.RoleOutcomesBucket}
	for n := range topology.RoleMailStreams {
		streams = append(streams, n.Name())
	}
	for _, stream := range streams {
		info, err := s.stream(t).StreamInfo(stream)
		require.NoError(t, err)
		last[stream] = info.State.LastSeq
	}
	return last
}

func (s *service) holderOf(t *testing.T, role rolelease.Role) rolelease.Holder {
	t.Helper()
	record, err := s.stream(t).GetLastMsg("KV_"+bus.RoleLeasesBucket, "$KV."+bus.RoleLeasesBucket+"."+role.Key())
	require.NoError(t, err)
	lease, err := rolelease.DecodeLease(role, record.Data)
	require.NoError(t, err)
	require.NotNil(t, lease.Holder)
	return *lease.Holder
}

func (s *service) linked(t *testing.T, session, replaced string) bool {
	t.Helper()
	_, err := s.stream(t).GetLastMsg("KV_"+bus.RoleSuccessionBucket, "$KV."+bus.RoleSuccessionBucket+"."+rolelease.Link{Session: session, Replaced: replaced}.Key())
	if err != nil {
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
	}
	return err == nil
}

func TestAnEdgeListenerReachesTheRolesOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	other := rolelease.Role{Project: "CORE", Name: "reviewer"}
	core := s.session(t, "ses_core", named("CORE"))
	s.seen(t, "ses_core", "p1")
	s.seen(t, "ses_acme", "p1")
	epoch := core.takes(t, other)
	require.Equal(t, native.RoleSendOutcomeDelivered, core.sends(t, "publish.waits", other, nil).Outcome)
	unread := core.mail(t, other, epoch)
	require.Len(t, unread.Copies, 1, "%+v", unread)
	copied := unread.Copies[0]
	s.session(t, "ses_acme", named("ACME")).takes(t, acme("reviewer"))
	edge := s.listener(t, edgeListener, "ACME")

	t.Run("the hub refuses a call that states every project", func(t *testing.T) {
		everywhere := s.listener(t, edgeListener)
		for _, verb := range listenerCalls {
			subject, err := native.RoleServiceSubject(verb, everywhere.kind, everywhere.identity, everywhere.contextID)
			require.NoError(t, err)
			require.NoError(t, edge.conn.Publish(subject, nil))
			require.NoError(t, edge.conn.FlushWithContext(testnats.Context(t)))
			require.ErrorContains(t, edge.conn.LastError(), fmt.Sprintf("Permissions Violation for Publish to %q", subject))
		}
	})
	for _, kind := range []string{native.RoleScopePublic, native.RoleScopePerson} {
		t.Run("a caller who sees every public project, as "+kind, func(t *testing.T) {
			scope := public(person)
			scope.Scope = kind
			holder := edge.forSession("ses_core", scope)
			before := s.written(t)
			for _, role := range []rolelease.Role{other, {Project: contracts.NoProject, Name: "reviewer"}} {
				for _, mode := range []string{soft, hard} {
					require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}, holder.claim(t, role, mode, ""))
				}
				for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
					require.Equal(t, native.RoleEndResultUnavailable, holder.release(t, role, epoch, mode).Result)
				}
				require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, holder.read(t, role))
				require.Equal(t, native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}, holder.mail(t, role, epoch))
				require.Equal(t, native.RoleEndResultUnavailable, holder.confirms(t, role, epoch, copied))
				id := "publish." + kind
				require.Equal(t, native.RoleSendAnswer{PublicationID: id, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalTopicNotInProject}, holder.sends(t, id, role, nil))
			}
			require.Equal(t, before, s.written(t), "a store was written")
			require.Equal(t, native.RoleSendOutcomeDelivered, core.sends(t, "publish."+kind, other, nil).Outcome, "the edge listener settled the answer of a message that the session sends itself")
			mine := acme("held-as-" + kind)
			held := holder.takes(t, mine)
			require.Equal(t, native.RoleEndResultDone, holder.release(t, mine, held, native.RoleReleaseModeRelease).Result)
		})
	}
	t.Run("a session of another project", func(t *testing.T) {
		stranger, before := edge.forSession("ses_core", named("CORE")), s.written(t)
		for _, role := range []rolelease.Role{other, acme("reviewer")} {
			require.Equal(t, native.RoleClaimResultUnavailable, stranger.claim(t, role, hard, "").Result)
			require.Equal(t, native.RoleEndResultUnavailable, stranger.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
			require.Equal(t, native.LeaseResultUnavailable, stranger.read(t, role).Result)
			require.Equal(t, native.RoleCatchupResultUnavailable, stranger.mail(t, role, epoch).Result)
			require.Equal(t, native.RoleEndResultUnavailable, stranger.confirms(t, role, epoch, copied))
			require.Equal(t, native.RoleSendRefusalForbiddenCaller, stranger.sends(t, "publish.stranger", role, nil).Reason)
		}
		require.Equal(t, before, s.written(t), "a store was written")
	})
	t.Run("the list of the holders", func(t *testing.T) {
		require.Equal(t, map[string]string{"ACME/reviewer": "ses_acme"}, holdersOf(edge.holders(t)))
	})
	require.NotContains(t, s.logs.String(), "lovelace", "who stands behind a call is in no log line")
}

func TestASessionIsServedThroughAListenerAsWhenItCallsItself(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub := s.listener(t, hubListener)
	held := map[string]string{}
	for _, way := range []struct {
		name string
		as   func(id string, scope native.CanonicalScope) speaker
	}{
		{"itself", func(id string, scope native.CanonicalScope) speaker { return s.session(t, id, full(scope)) }},
		{"through", hub.forSession},
	} {
		t.Run(way.name, func(t *testing.T) {
			role, secret := acme("worker-"+way.name), rolelease.Role{Project: "PRIV", Name: "worker-" + way.name}
			first, second, outsider, insider := way.as("ses_a", named("ACME")), way.as("ses_b", named("ACME")), way.as("ses_c", named("CORE")), way.as("ses_d", named("PRIV"))
			for _, session := range []string{"ses_a", "ses_d"} {
				s.seen(t, session, "p1")
			}
			epoch := first.takes(t, role)
			require.Equal(t, epoch, first.takes(t, role), "the holder claims again")
			refused := second.claim(t, role, soft, "")
			require.Equal(t, native.RoleClaimRefusalHeldByOther, refused.Reason)
			require.Equal(t, "ses_a", refused.Holder.Session)
			read := second.read(t, role)
			require.Equal(t, epoch, read.HolderEpoch)
			require.Equal(t, "ses_a", read.Holder.Session)
			sent := second.sends(t, "publish.one", role, map[string]any{"source_session": "ses_b"})
			require.Equal(t, native.RoleSendOutcomeDelivered, sent.Outcome)
			require.Equal(t, &native.RoleSendHolder{Session: "ses_a", Process: "p1", HolderEpoch: epoch, HolderState: "live"}, sent.Holder)
			require.Equal(t, sent, second.sends(t, "publish.one", role, map[string]any{"source_session": "ses_b"}), "a repeat")
			require.Equal(t, native.RoleSendRefusalSenderMismatch, second.sends(t, "publish.two", role, map[string]any{"source_session": "ses_a"}).Reason)
			require.Equal(t, native.RoleEndResultSuperseded, second.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
			require.Equal(t, native.RoleEndResultDone, first.release(t, role, epoch, native.RoleReleaseModeHandBack).Result)
			require.True(t, second.read(t, role).Holder.HandedBack)
			require.Equal(t, native.RoleEndResultDone, first.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
			require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch}, second.read(t, role))

			insider.takes(t, secret)
			require.Equal(t, native.RoleClaimRefusalNotAllowed, outsider.claim(t, secret, hard, "").Reason)
			require.Equal(t, native.LeaseResultNotAllowed, outsider.read(t, secret).Result)
			require.Equal(t, native.RoleSendRefusalTopicNotInProject, outsider.sends(t, "publish.three", secret, nil).Reason)
			nowhere := rolelease.Role{Project: contracts.NoProject, Name: "worker-" + way.name}
			first.takes(t, nowhere)
			held["PRIV/"+secret.Name], held["_/"+nowhere.Name] = "ses_d", "ses_a"
		})
	}
	require.Equal(t, held, holdersOf(hub.holders(t)), "a listener of every project reads every holder")
}

func TestAListenerNamesTheSessionThatHoldsARole(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub := s.listener(t, hubListener)
	role, secret := acme("reviewer"), rolelease.Role{Project: "PRIV", Name: "reviewer"}
	s.seen(t, "ses_a", "p1")
	s.seen(t, "ses_priv", "p1")
	epoch := hub.forSession("ses_a", named("ACME")).takes(t, role)
	hub.forSession("ses_priv", named("PRIV")).takes(t, secret)
	daemon := hub.naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "acme", Scope: behind("daemon:acme", named("ACME"))})
	before := s.written(t)
	for what, nobody := range map[string]speaker{"nobody": hub, "a daemon": daemon} {
		for _, free := range []rolelease.Role{role, acme("free")} {
			for _, mode := range []string{soft, hard} {
				require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}, nobody.claim(t, free, mode, ""), what)
			}
			require.Equal(t, native.RoleEndResultUnavailable, nobody.release(t, free, epoch, native.RoleReleaseModeRelease).Result, what)
			require.Equal(t, native.RoleCatchupResultUnavailable, nobody.mail(t, free, epoch).Result, what)
			require.Equal(t, native.RoleEndResultUnavailable, nobody.refuses(t, free, epoch, native.RoleMailCopy{Copy: strings.Repeat("a", 64), Seq: 1}), what)
			require.Equal(t, native.RoleEndResultUnavailable, nobody.confirms(t, free, epoch, native.RoleMailCopy{Copy: strings.Repeat("a", 64), Seq: 1}), what)
		}
	}
	require.Equal(t, before, s.written(t), "a store was written")
	require.Equal(t, native.LeaseResultNotAllowed, hub.read(t, secret).Result, "a read for nobody sees no private project")
	require.Equal(t, native.LeaseResultNoLease, hub.read(t, acme("free")).Result)
	require.Equal(t, native.RoleHoldersResultUnavailable, hub.forSession("ses_a", named("ACME")).holders(t).Result, "the list is the listener's own")
}

func TestAListenerReadsAndConfirmsTheMailOfTheSessionThatHoldsTheRole(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	for name, as := range map[string]func(id string, scope native.CanonicalScope) speaker{
		"the-session-itself":  func(id string, scope native.CanonicalScope) speaker { return s.session(t, id, scope) },
		"through-a-listener":  s.listener(t, hubListener).forSession,
		"through-an-edge-one": s.listener(t, edgeListener, "ACME").forSession,
	} {
		t.Run(name, func(t *testing.T) {
			role, holder, next := acme(name), as("ses_a", named("ACME")), as("ses_b", named("ACME"))
			s.seen(t, "ses_a", "p1")
			s.seen(t, "ses_b", "p1")
			epoch := holder.takes(t, role)
			for _, id := range []string{"publish.one." + name, "publish.two." + name} {
				require.Equal(t, native.RoleSendOutcomeDelivered, holder.sends(t, id, role, map[string]any{"source_session": "ses_a", "payload_summary": id}).Outcome)
			}
			page := holder.mail(t, role, epoch)
			require.Len(t, page.Copies, 2, "%+v\n%s", page, s.logs)
			first, second := page.Copies[0], page.Copies[1]
			require.Contains(t, first.Body, "publish.one."+name)
			require.Contains(t, second.Body, "publish.two."+name)
			require.Equal(t, native.RoleEndResultDone, holder.confirms(t, role, epoch, second), "a receipt out of order")
			require.Equal(t, native.RoleEndResultDone, holder.confirms(t, role, epoch, second), "a receipt for a copy that is gone")
			require.Equal(t, []native.RoleMailCopy{first}, holder.mail(t, role, epoch).Copies)

			for what, stranger := range map[string]struct {
				speaker
				epoch uint64
			}{"another session with the holder's epoch": {next, epoch}, "the holder with an older epoch": {holder, epoch - 1}} {
				require.Equal(t, native.RoleCatchupResultSuperseded, stranger.mail(t, role, stranger.epoch).Result, what)
				require.Equal(t, native.RoleEndResultSuperseded, stranger.confirms(t, role, stranger.epoch, first), what)
			}
			taken := next.claim(t, role, hard, "")
			require.Equal(t, native.RoleClaimResultHeld, taken.Result, "%+v", taken)
			require.Equal(t, native.RoleCatchupResultSuperseded, holder.mail(t, role, epoch).Result, "a session that lost the role reads on")
			require.Equal(t, native.RoleEndResultSuperseded, holder.confirms(t, role, epoch, first), "a session that lost the role ends a message of the next one")
			left := next.mail(t, role, taken.HolderEpoch).Copies
			require.Len(t, left, 1)
			require.Equal(t, []string{first.Copy, first.Body}, []string{left[0].Copy, left[0].Body})

			require.Equal(t, native.RoleEndResultSuperseded, holder.refuses(t, role, epoch, first), "a session that lost the role refuses a message of the next one")
			require.Len(t, next.mail(t, role, taken.HolderEpoch).Copies, 1)
			require.Equal(t, native.RoleEndResultDone, next.refuses(t, role, taken.HolderEpoch, first))
			require.Empty(t, next.mail(t, role, taken.HolderEpoch).Copies)
			require.Equal(t, 1, strings.Count(s.logs.Lines("a holder refuses a message for good"), first.Copy), "the sender hears of the refusal once")
		})
	}
}

func TestASessionThatClaimsByItselfTakesItsMailFromItsListener(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role, itself := acme("reviewer"), s.session(t, "ses_a", named("ACME"))
	behind := s.listener(t, hubListener).forSession("ses_a", named("ACME"))
	s.seen(t, "ses_a", "p1")
	epoch := behind.takes(t, role)
	for _, id := range []string{"publish.one", "publish.two"} {
		require.Equal(t, native.RoleSendOutcomeDelivered, behind.sends(t, id, role, map[string]any{"source_session": "ses_a"}).Outcome)
	}
	copies := behind.mail(t, role, epoch).Copies
	require.Len(t, copies, 2)

	require.Equal(t, epoch, itself.takes(t, role), "the same process keeps the role")
	require.Equal(t, native.RoleCatchupResultSuperseded, behind.mail(t, role, epoch).Result)
	require.Equal(t, native.RoleEndResultSuperseded, behind.refuses(t, role, epoch, copies[0]), "a listener refuses what the new client can take")
	require.Equal(t, copies, itself.mail(t, role, epoch).Copies)
	for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
		require.Equal(t, native.RoleEndResultSuperseded, behind.release(t, role, epoch, mode).Result, "an older client gives up the role of the running one")
	}
	require.Equal(t, native.RoleEndResultDone, behind.confirms(t, role, epoch, copies[0]), "a late receipt for a message that the client has handled")
	require.Equal(t, copies[1:], itself.mail(t, role, epoch).Copies)

	require.Equal(t, epoch, behind.takes(t, role))
	require.Equal(t, copies[1:], behind.mail(t, role, epoch).Copies, "a session that claims through its listener again")
	require.Equal(t, copies[1:], itself.mail(t, role, epoch).Copies)
	require.Equal(t, native.RoleEndResultDone, behind.refuses(t, role, epoch, copies[1]))
	require.Empty(t, itself.mail(t, role, epoch).Copies)
	require.Equal(t, native.RoleEndResultDone, behind.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
	require.Equal(t, native.RoleEndResultSuperseded, itself.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
}

func TestAListenerSpeaksForNoDispatchAndNoOperator(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role, hub := acme("reviewer"), s.listener(t, hubListener)
	s.seen(t, "ses_a", "p1")
	epoch := hub.forSession("ses_a", named("ACME")).takes(t, role)
	for _, through := range []speaker{hub, s.listener(t, edgeListener, "ACME")} {
		for _, row := range []struct {
			kind, source string
			scope        native.CanonicalScope
		}{
			{native.RoleCallerDispatch, "dispatch", named("ACME")},
			{native.RoleCallerDispatch, "dispatch", native.CanonicalScope{Scope: native.RoleScopeAll}},
			{native.RoleCallerOperator, "agent", named("ACME")},
		} {
			t.Run(through.identity+" as "+row.kind+" of "+row.scope.Scope, func(t *testing.T) {
				named := through.naming(native.VerifiedDelegatedCaller{Kind: row.kind, Identity: "example", Scope: behind(native.RoleServiceOnBehalfOf(row.kind, "example"), row.scope)})
				before := s.written(t)
				sent := named.sends(t, "publish."+through.identity+"."+row.kind+"."+row.scope.Scope, role, map[string]any{"source": row.source})
				require.Equal(t, []string{native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller}, []string{sent.Outcome, sent.Reason})
				require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}, named.claim(t, role, hard, ""))
				require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, named.read(t, role))
				require.Equal(t, native.RoleEndResultUnavailable, named.release(t, role, epoch, native.RoleReleaseModeRelease).Result)
				require.Equal(t, native.RoleHoldersResultUnavailable, named.holders(t).Result)
				require.Equal(t, before, s.written(t), "a store was written")
			})
		}
	}
	require.Equal(t, native.RoleSendRefusalForbiddenCaller, hub.sends(t, "publish.nobody", role, nil).Reason)
	refused := s.logs.Lines("role send refused")
	require.Equal(t, 7, strings.Count(refused, "\n"), refused)
	for line := range strings.Lines(refused) {
		var logged struct {
			CallerKind string `json:"caller_kind"`
			Error      string `json:"error"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &logged))
		require.Equal(t, native.RoleCallerListener, logged.CallerKind, line)
		require.Contains(t, logged.Error, errPassed.Error(), line)
	}
	counted := scrape(t, s.base)
	for kind, sends := range map[string]int{native.RoleCallerListener: 7, native.RoleCallerDispatch: 0, native.RoleCallerOperator: 0} {
		require.Contains(t, counted, fmt.Sprintf("%s%d\n", seriesOf(kind, native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller), sends))
	}
}

func TestAListenerNamesADaemonByItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role := acme("reviewer")
	s.seen(t, "ses_a", "p1")
	s.session(t, "ses_a", named("ACME")).takes(t, role)
	for _, through := range []speaker{s.listener(t, hubListener), s.listener(t, edgeListener, "ACME")} {
		for _, row := range []struct {
			what, identity string
			scope          native.CanonicalScope
			serves         bool
		}{
			{"its own token", "acme", named("ACME"), true},
			{"another project's token", "priv", named("ACME"), false},
			{"no project", "acme", named(), false},
			{"its project and every public one", "acme", native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{"ACME"}}, false},
		} {
			t.Run(through.identity+" names a daemon by "+row.what, func(t *testing.T) {
				daemon := through.naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: row.identity, Scope: behind("daemon:"+row.identity, row.scope)})
				before, id := s.written(t), "publish."+strings.ReplaceAll(t.Name(), "/", ".")
				if row.serves {
					require.Equal(t, native.LeaseResultLease, daemon.read(t, role).Result)
					require.Equal(t, native.RoleSendOutcomeDelivered, daemon.sends(t, id, role, nil).Outcome)
					return
				}
				require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, daemon.read(t, role))
				sent := daemon.sends(t, id, role, nil)
				require.Equal(t, []string{native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller}, []string{sent.Outcome, sent.Reason})
				require.Equal(t, before, s.written(t), "a store was written, and a notice goes to the project that the daemon's name states")
			})
		}
	}
}

func TestEveryListenerOfEveryProjectHearsThatMailWaitsForASessionBehindOne(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	s.seen(t, "ses_a", "p1")
	hub, other := s.listener(t, hubListener), s.listener(t, hubListener)
	heard := map[string]chan *nats.Msg{"the listener": make(chan *nats.Msg, 9), "another one": make(chan *nats.Msg, 9), "the session": make(chan *nats.Msg, 9)}
	listens := func(name string, conn *nats.Conn, subject string) {
		_, err := conn.ChanSubscribe(subject, heard[name])
		require.NoError(t, err)
		require.NoError(t, conn.Flush())
	}
	itself := s.session(t, "ses_a", named("ACME"))
	live, err := native.SessionLiveSubject("ses_a", itself.contextID)
	require.NoError(t, err)
	listens("the listener", hub.conn, native.RolePassMailSubject)
	listens("another one", other.conn, native.RolePassMailSubject)
	listens("the session", itself.conn, live)

	role := acme("reviewer")
	behind := hub.forSession("ses_a", named("ACME"))
	epoch := behind.takes(t, role)
	require.Equal(t, native.RoleSendOutcomeDelivered, behind.sends(t, "publish.one", role, map[string]any{"source_session": "ses_a"}).Outcome)
	for _, name := range []string{"the listener", "another one"} {
		mail, err := native.DecodeRolePassMail(testwait.Receive(t, "the word for "+name, heard[name]).Data)
		require.NoError(t, err)
		require.Equal(t, native.RolePassMail{HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: epoch}, Session: "ses_a"}, mail)
	}
	require.Empty(t, heard["the session"])

	require.Equal(t, epoch, itself.takes(t, role))
	require.Equal(t, native.RoleSendOutcomeDelivered, behind.sends(t, "publish.two", role, map[string]any{"source_session": "ses_a"}).Outcome)
	testwait.Receive(t, "the push to the session itself", heard["the session"])
	require.NoError(t, hub.conn.Flush())
	require.Empty(t, heard["the listener"], "a word to the listeners for a session that reads by itself")
}

func TestAListenerOfEveryProjectAloneHearsWhoFollowedASession(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role := rolelease.Role{Project: "CORE", Name: "reviewer"}
	s.seen(t, "ses_before", "p1")
	s.seen(t, "ses_after", "p1")
	s.session(t, "ses_before", named("CORE")).takes(t, role)
	require.Equal(t, native.RoleClaimResultHeld, s.session(t, "ses_after", named("CORE")).claim(t, role, soft, "ses_before").Result)
	require.True(t, s.linked(t, "ses_after", "ses_before"), "no chain to read")
	hub, edge := s.listener(t, hubListener), s.listener(t, edgeListener, "ACME")
	ask := native.RoleChainRequest{Kind: "chain", Session: "ses_after"}
	request, err := native.EncodeRoleChainRequest(ask)
	require.NoError(t, err)

	subject, err := native.RoleChainSubject(native.RoleChainCallerListener, hub.identity)
	require.NoError(t, err)
	chain, err := native.DecodeRoleChainAnswer(s.askOn(t, hub.conn, subject, nil, request), ask)
	require.NoError(t, err)
	require.Equal(t, native.RoleChainOutcomePage, chain.Outcome, "%+v", chain)
	require.Len(t, chain.Rows, 1)
	require.Equal(t, "ses_before", chain.Rows[0].Predecessor)

	require.NoError(t, edge.conn.Flush())
	subject, err = native.RoleChainSubject(native.RoleChainCallerListener, edge.identity)
	require.NoError(t, err)
	heard, err := s.admin.SubscribeSync(edge.replies + ".>")
	require.NoError(t, err)
	refused := make(chan error, 1)
	edge.conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refused <- err })
	require.NoError(t, edge.conn.PublishRequest(subject, edge.replies+".chain", request))
	require.ErrorIs(t, testwait.Receive(t, "NATS to refuse the edge its question", refused), nats.ErrPermissionViolation)

	require.NoError(t, s.admin.PublishRequest(subject, edge.replies+".chain", request))
	testwait.Until(t, "the service to turn the question away", func() (string, bool) {
		logs := s.logs.String()
		return logs, strings.Count(logs, "role call not answered") == 1
	})
	require.NoError(t, s.admin.Flush())
	pending, _, err := heard.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "a listener of some projects reads the chain of a session of another project")
}

func TestAHolderEndsItsRoleOfAPrivateProjectWithoutNamingTheProject(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub, role := s.listener(t, hubListener), rolelease.Role{Project: "PRIV", Name: "reviewer"}
	s.seen(t, "ses_priv", "p1")
	epoch := hub.forSession("ses_priv", named("PRIV")).takes(t, role)
	for what, scope := range map[string]native.CanonicalScope{"of the scope public": public(person), "that nobody verified": public(native.RoleUnverified)} {
		itself := hub.forSession("ses_priv", scope)
		require.Equal(t, native.LeaseResultLease, itself.read(t, role).Result, what)
		require.Equal(t, native.LeaseResultNotAllowed, hub.forSession("ses_other", scope).read(t, role).Result, "another session "+what)
		require.Equal(t, native.RoleEndResultSuperseded, hub.forSession("ses_other", scope).release(t, role, epoch, native.RoleReleaseModeRelease).Result, "another session "+what)
		require.Equal(t, native.RoleEndResultDone, itself.release(t, role, epoch, native.RoleReleaseModeHandBack).Result, what)
	}
	require.Equal(t, native.RoleEndResultDone, hub.forSession("ses_priv", public(native.RoleUnverified)).release(t, role, epoch, native.RoleReleaseModeRelease).Result)
}

func TestAHeldRoleLooksFreeOnlyWhereItsHolderIsPrivate(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub, open, hidden := s.listener(t, hubListener), acme("reviewer"), acme("architect")
	s.seen(t, "ses_acme", "p1")
	s.seen(t, "ses_priv", "p1")
	s.session(t, "ses_acme", named("ACME")).takes(t, open)
	s.session(t, "ses_priv", full(named("PRIV"))).takes(t, hidden)
	for what, who := range map[string]speaker{
		"nobody": hub, "a session of the scope public": hub.forSession("ses_x", public(person)),
		"a session that nobody verified": hub.forSession("ses_y", public(native.RoleUnverified)),
		"a session of another project":   hub.forSession("ses_z", named("CORE")),
		"such a session itself":          s.session(t, "ses_z", full(named("CORE"))),
	} {
		read := who.read(t, open)
		require.Equal(t, native.LeaseResultLease, read.Result, what)
		require.Equal(t, "ses_acme", read.Holder.Session, what)
		require.Equal(t, native.LeaseResultNoLease, who.read(t, hidden).Result, what)
	}
	refused := s.session(t, "ses_z", full(named("CORE"))).claim(t, open, soft, "")
	require.Equal(t, native.RoleClaimRefusalHeldByOther, refused.Reason)
	require.Equal(t, "ses_acme", refused.Holder.Session)
	require.Nil(t, s.session(t, "ses_z", full(named("CORE"))).claim(t, hidden, soft, "").Holder)
}

func TestADaemonBehindAListenerReadsWhoHoldsARoleOfItsProject(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	own, elsewhere := rolelease.Role{Project: "PRIV", Name: "reviewer"}, rolelease.Role{Project: "CORE", Name: "reviewer"}
	s.seen(t, "ses_priv", "p1")
	s.seen(t, "ses_core", "p1")
	epoch := s.session(t, "ses_priv", named("PRIV")).takes(t, own)
	s.session(t, "ses_core", named("CORE")).takes(t, elsewhere)
	daemon := native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "priv", Scope: behind("daemon:priv", named("PRIV"))}

	through := s.listener(t, hubListener).naming(daemon)
	read := through.read(t, own)
	require.Equal(t, native.LeaseResultLease, read.Result, "a daemon that hears of no holder starts another agent")
	require.Equal(t, epoch, read.HolderEpoch)
	require.Equal(t, "ses_priv", read.Holder.Session)
	require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, through.read(t, elsewhere), "a public project is not the daemon's own")
	refused := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: unreadableMs}
	require.Equal(t, refused, s.listener(t, edgeListener, "ACME").naming(daemon).read(t, own), "the edge listener serves another project")
}

func TestNoDaemonReadsWhoHoldsARoleWithNoProject(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	own, nowhere := acme("reviewer"), rolelease.Role{Project: contracts.NoProject, Name: "reviewer"}
	scope, holder := behind("daemon:acme", named("ACME")), s.session(t, "ses_a", full(named("ACME")))
	s.seen(t, "ses_a", "p1")
	holder.takes(t, own)
	holder.takes(t, nowhere)
	for what, daemon := range map[string]speaker{
		"itself":             s.signedIn(t, native.RoleCallerDaemon, "acme", scope),
		"through a listener": s.listener(t, hubListener).naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "acme", Scope: scope}),
	} {
		require.Equal(t, native.LeaseResultLease, daemon.read(t, own).Result, what)
		require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, daemon.read(t, nowhere), what)
	}
}

func TestOnePersonIsOneOnBothWays(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub := s.listener(t, hubListener)
	itself := func(id string, scope native.CanonicalScope) speaker { return s.session(t, id, scope) }
	for _, row := range []struct {
		name          string
		first, second func(id string, scope native.CanonicalScope) speaker
		who           string
		wins          bool
	}{
		{"listener-then-itself", hub.forSession, itself, person, true},
		{"listener-then-another-person", hub.forSession, itself, "person:hopper@example.com", false},
		{"itself-then-listener", itself, hub.forSession, person, true},
		{"itself-then-another-person", itself, hub.forSession, "person:hopper@example.com", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			role, before, after := acme(row.name), "ses_before_"+row.name, "ses_after_"+row.name
			s.seen(t, before, "p1")
			row.first(before, named("ACME")).takes(t, role)
			answer := row.second(after, behind(row.who, named("ACME"))).claim(t, role, soft, before)
			holder := after
			if !row.wins {
				holder = before
				require.Equal(t, native.RoleClaimRefusalHeldByOther, answer.Reason, "%+v", answer)
			}
			require.Equal(t, holder, s.holderOf(t, role).Session, "%+v", answer)
			require.Equal(t, row.wins, s.linked(t, after, before), "the link to the first session")
		})
	}
}

func TestAClaimThroughAnEdgeListenerWritesNoSuccessionRecord(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub, edge := s.listener(t, hubListener), s.listener(t, edgeListener, "ACME")
	itself := func(id string, scope native.CanonicalScope) speaker { return s.session(t, id, scope) }
	for _, row := range []struct {
		name          string
		first, second func(id string, scope native.CanonicalScope) speaker
		scope         native.CanonicalScope
		mode          string
		wins, linked  bool
	}{
		{"one-process-behind-the-edge", edge.forSession, edge.forSession, named("ACME"), soft, true, false},
		{"edge-then-itself", edge.forSession, itself, named("ACME"), hard, true, false},
		{"edge-then-hub", edge.forSession, hub.forSession, named("ACME"), hard, true, false},
		{"itself-then-edge", itself, edge.forSession, named("ACME"), hard, true, false},
		{"one-process-behind-the-hub", hub.forSession, hub.forSession, named("ACME"), soft, true, true},
		{"unverified-behind-the-edge", edge.forSession, edge.forSession, public(native.RoleUnverified), soft, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			role, before, after := acme(row.name), "ses_before_"+row.name, "ses_after_"+row.name
			s.seen(t, before, "p1")
			s.seen(t, after, "p1")
			epoch := row.first(before, row.scope).takes(t, role)
			require.Equal(t, epoch, row.first(before, row.scope).takes(t, role), "a second claim of the holder")
			require.Equal(t, row.scope.OnBehalfOf == native.RoleUnverified, s.holderOf(t, role).Principal == "", "the lease names a principal")
			answer := row.second(after, row.scope).claim(t, role, row.mode, before)
			if row.wins {
				require.Equal(t, native.RoleClaimResultHeld, answer.Result, "%+v", answer)
			} else {
				require.Equal(t, []string{native.RoleClaimResultRefused, native.RoleClaimRefusalHeldByOther}, []string{answer.Result, answer.Reason}, "%+v", answer)
			}
			require.Equal(t, row.linked, s.linked(t, after, before), "a record that %s took the place of %s", after, before)
		})
	}
}

func TestAnEdgeListenerChangesNoSuccessionRecordOfAnotherProject(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	core := rolelease.Role{Project: "CORE", Name: "reviewer"}
	for _, id := range []string{"ses_core_old", "ses_core_new", "ses_core_other", "ses_acme"} {
		s.seen(t, id, "p1")
	}
	s.session(t, "ses_core_old", named("CORE")).takes(t, core)
	require.Equal(t, native.RoleClaimResultHeld, s.session(t, "ses_core_new", named("CORE")).claim(t, core, soft, "ses_core_old").Result)
	require.True(t, s.linked(t, "ses_core_new", "ses_core_old"), "no record to change")
	before := s.written(t)["KV_"+bus.RoleSuccessionBucket]
	edge := s.listener(t, edgeListener, "ACME")
	for _, pair := range [][2]string{{"ses_core_old", "ses_core_new"}, {"ses_core_other", "ses_acme"}} {
		role := acme("after-" + pair[1])
		edge.forSession(pair[0], named("ACME")).takes(t, role)
		require.Equal(t, native.RoleClaimResultHeld, edge.forSession(pair[1], named("ACME")).claim(t, role, hard, pair[0]).Result)
	}
	require.Equal(t, before, s.written(t)["KV_"+bus.RoleSuccessionBucket], "the edge listener wrote a succession record")
}

func TestTwoCallersWhomNobodyVerifiedAreNotOnePerson(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub, unverified := s.listener(t, hubListener), public(native.RoleUnverified)
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		s.seen(t, session, "p1")
	}
	role := acme("reviewer")
	hub.forSession("ses_a", unverified).takes(t, role)
	require.Empty(t, s.holderOf(t, role).Principal)
	require.Equal(t, native.RoleClaimRefusalHeldByOther, hub.forSession("ses_b", unverified).claim(t, role, soft, "ses_a").Reason)
	require.Equal(t, native.RoleClaimResultHeld, hub.forSession("ses_b", unverified).claim(t, role, hard, "ses_a").Result)
	require.False(t, s.linked(t, "ses_b", "ses_a"), "the two are linked as one person")

	own := acme("architect")
	epoch := s.session(t, "ses_c", named("ACME")).takes(t, own)
	first := s.holderOf(t, own)
	require.NotEmpty(t, first.Principal)
	require.Equal(t, sessionContext(t, "ses_c", named("ACME")), first.Context)
	require.Equal(t, epoch, hub.forSession("ses_c", unverified).takes(t, own), "the holder claims again without its own sign-in")
	again := s.holderOf(t, own)
	require.Equal(t, first.Principal, again.Principal, "the lease forgets whom its holder's own sign-in named")
	require.Empty(t, again.Context, "a push would go to an address that nobody reads")
	s.session(t, "ses_d", named("ACME")).claim(t, own, soft, "ses_c")
	require.True(t, s.linked(t, "ses_d", "ses_c"), "the next session of the same person does not follow it")
}

func TestAMessageNamesMoreOfItsSenderThanItsSessionOnlyOnTheWordOfItsListener(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role, holder := acme("reviewer"), s.session(t, "ses_a", named("ACME"))
	s.seen(t, "ses_a", "p1")
	held := native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: holder.takes(t, role)}
	stamp := func(session, title string) map[string]any {
		return map[string]any{"sender": map[string]any{"session_id": session, "title": title, "roles": []string{"ACME.architect"}}}
	}
	through, itself := s.listener(t, hubListener).forSession("ses_b", named("ACME")), s.session(t, "ses_b", named("ACME"))
	first := through.sends(t, "publish.through", role, stamp("ses_b", "the first title"))
	require.Equal(t, native.RoleSendOutcomeDelivered, first.Outcome, "%+v\n%s", first, s.logs)
	require.Equal(t, first, through.sends(t, "publish.through", role, stamp("ses_b", "another title")), "a repeat with another stamp")
	through.sends(t, "publish.of-another", role, stamp("ses_c", "the title of another session"))
	itself.sends(t, "publish.itself", role, stamp("ses_b", "a title by its own word"))

	page := callFor(t, holder, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: held}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
	require.Len(t, page.Copies, 3, "%+v", page)
	senders := map[string]*contracts.EnvelopeSender{}
	for _, stored := range page.Copies {
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal([]byte(stored.Body), &item))
		senders[item.DedupeKey] = item.Sender
	}
	require.Equal(t, map[string]*contracts.EnvelopeSender{
		"publish.through":    {SessionID: "ses_b", Title: "the first title", Roles: []string{"ACME.architect"}},
		"publish.of-another": {SessionID: "ses_b"},
		"publish.itself":     {SessionID: "ses_b"},
	}, senders)

	confirmed := page.Copies[0]
	require.Contains(t, confirmed.Body, "publish.through")
	receipt := native.RoleReceiptRequest{HeldRole: held, Copy: confirmed.Copy, Seq: confirmed.Seq}
	done := callFor(t, holder, native.RoleCallVerbReceipt, receipt, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
	require.Equal(t, native.RoleEndResultDone, done.Result)
	before := s.written(t)
	require.Equal(t, first, through.sends(t, "publish.through", role, stamp("ses_b", "a third title")), "a repeat with another stamp after the receipt")
	require.Equal(t, before, s.written(t), "a store was written")
}

func TestAnUnnamedSendIsStoredOnceAndReadByTheHolder(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	job := s.listener(t, hubListener).naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerUnnamed, Identity: native.RoleUnnamedIdentity, Scope: public(native.RoleUnverified)})
	role, holder := acme("reviewer"), s.session(t, "ses_a", named("ACME"))
	require.Equal(t, native.RoleSendRefusalNoSourceSession, job.sends(t, "publish.early", role, nil).Reason, "nobody would hear that it ended unread")
	s.seen(t, "ses_a", "p1")
	held := native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: holder.takes(t, role)}

	forged := map[string]any{"sender": map[string]any{"session_id": "ses_victim"}}
	first := job.sends(t, "publish.job", role, forged)
	require.Equal(t, native.RoleSendOutcomeDelivered, first.Outcome, "%+v\n%s", first, s.logs)
	require.Equal(t, "ses_a", first.Holder.Session, "a holder of a public project is hidden")
	require.Equal(t, first, job.sends(t, "publish.job", role, forged), "a repeat")
	page := callFor(t, holder, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: held}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
	require.Len(t, page.Copies, 1, "%+v", page)
	var item contracts.Envelope
	require.NoError(t, json.Unmarshal([]byte(page.Copies[0].Body), &item))
	require.Equal(t, []string{first.EventID, "read this", ""}, []string{item.EventID, item.PayloadSummary, item.SourceSession})
	require.Nil(t, item.Sender, "the message names a session that did not send it")
	require.Contains(t, scrape(t, s.base), seriesOf("unnamed", "delivered", "")+"2\n")
}

func TestASendThatAListenerPassesOnMeetsTheRulesOfEverySend(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role, hub := acme("reviewer"), s.listener(t, hubListener)
	mailboxes := topology.RoleMailStreamOf(role.Project, role.Name).Name()
	s.seen(t, "ses_a", "p1")
	hub.forSession("ses_a", named("ACME")).takes(t, role)
	for kind, through := range map[string]speaker{
		native.RoleCallerSession: hub.forSession("ses_b", named("ACME")),
		native.RoleCallerUnnamed: hub.naming(native.VerifiedDelegatedCaller{Kind: native.RoleCallerUnnamed, Identity: native.RoleUnnamedIdentity, Scope: public(native.RoleUnverified)}),
	} {
		before := s.written(t)[mailboxes]
		steers := through.sends(t, "publish.steer."+kind, role, map[string]any{"payload": `{"delivery":{"mode":"steer"}}`})
		require.Equal(t, []string{native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenMode}, []string{steers.Outcome, steers.Reason}, "a mode that the holder does not take, from a caller of kind %s", kind)

		request := through.request(t, "publish.twice."+kind, role, nil)
		request.Envelope = append([]byte(`{"payload_summary":"read that",`), request.Envelope[1:]...)
		twice := through.send(t, request)
		require.Equal(t, "400", twice.code, "a field that stands twice, from a caller of kind %s: %+v", kind, twice)
		require.Contains(t, twice.text, "the envelope states a field in two ways")
		require.Equal(t, before, s.written(t)[mailboxes], "a refused message is stored")

		plain := through.sends(t, "publish.plain."+kind, role, nil)
		require.Equal(t, native.RoleSendOutcomeDelivered, plain.Outcome, "%+v", plain)
	}
}

func answersQuestions(t *testing.T, conn *nats.Conn, answer func(question *nats.Msg) []byte) <-chan native.RolePassRead {
	t.Helper()
	asked := make(chan native.RolePassRead, 16)
	_, err := conn.QueueSubscribe(native.RolePassReadSubject, native.RolePassQueue, func(message *nats.Msg) {
		question, err := native.DecodeRolePassRead(message.Data)
		if err != nil {
			t.Errorf("the question cannot be read: %v", err)
		}
		asked <- question
		if body := answer(message); body != nil {
			_ = message.Respond(body)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	require.NoError(t, conn.LastError())
	return asked
}

func leaseText(t *testing.T) (native.RoleLeaseRead, []byte) {
	t.Helper()
	seenAt := int64(1_798_387_200_000)
	lease := native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{
		Session: "ses_old", ClientInstanceID: "p9", HolderState: native.HolderUnresponsive, LastSeen: &seenAt,
	}}
	text, err := native.EncodeRoleLeaseRead(lease)
	require.NoError(t, err)
	return lease, text
}

func TestACallThatAListenerPassedOnGoesToNoListener(t *testing.T) {
	t.Parallel()
	s := startGranted(t, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, served())
	taking := s.signIn(t, hubListener)
	passed := standInOn(t, taking, accepted())
	_, lease := leaseText(t)
	asked := answersQuestions(t, taking, func(*nats.Msg) []byte { return lease })
	hub, role, before := s.listener(t, hubListener), acme("reviewer"), s.written(t)
	behindIt := hub.forSession("ses_a", named("ACME"))

	require.Equal(t, native.RoleSendAnswer{PublicationID: "publish.a", Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: native.RoleUnavailableRetryMS}, behindIt.sends(t, "publish.a", role, nil))
	for _, mode := range []string{soft, hard} {
		require.Equal(t, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: laterMs}, behindIt.claim(t, role, mode, ""))
	}
	require.Equal(t, native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: laterMs}, behindIt.release(t, role, 7, native.RoleReleaseModeRelease))
	for _, reader := range []speaker{behindIt, hub} {
		require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: laterMs}, reader.read(t, role))
	}
	require.Zero(t, passed.count.Load(), "a send came back to the listeners")
	require.Empty(t, asked, "a question came back to the listeners")
	require.Equal(t, before, s.written(t), "a store was written")
	require.Contains(t, scrape(t, s.base), seriesOf("session", "unavailable", "listener_serves")+"1\n")

	itself := s.session(t, "ses_a", named("ACME"))
	require.Equal(t, native.RoleSendOutcomeDelivered, itself.sends(t, "publish.b", role, map[string]any{"source_session": "ses_a"}).Outcome)
	require.Equal(t, native.LeaseResultLease, itself.read(t, role).Result)
	require.EqualValues(t, 1, passed.count.Load())
	require.Len(t, asked, 1)
}

func TestAListenerSaysWhoHoldsARoleThatItServes(t *testing.T) {
	t.Parallel()
	s := startGranted(t, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, served())
	role, acmeOnly, everywhere, ofDaemon := acme("reviewer"), named("ACME"), behind("dispatch:dispatch-a", everyProject()), behind("daemon:acme", named("ACME"))
	readers := []struct {
		speaker
		verified native.VerifiedDelegatedCaller
	}{
		{s.session(t, "ses_a", acmeOnly), native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Scope: acmeOnly}},
		{s.signedIn(t, native.RoleCallerDaemon, "acme", ofDaemon), native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "acme", Scope: ofDaemon}},
		{s.signedIn(t, native.RoleCallerDispatch, "dispatch-a", everywhere), native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch-a", Scope: everywhere}},
	}
	unknown := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: laterMs}
	complaints := func(reason string) int {
		return strings.Count(s.logs.Lines("no listener said who holds a role"), `"reason":"`+reason+`"`)
	}
	begun := time.Now()
	for _, reader := range readers {
		require.Equal(t, unknown, reader.read(t, role), "%s, and no listener runs", reader.kind)
	}
	require.Less(t, time.Since(begun), native.RolePassWait, "a reader waited for a listener that is not there")
	require.Equal(t, len(readers), complaints("no_listener"))

	lease, text := leaseText(t)
	answers := make(chan func(*nats.Msg) []byte, 1)
	asked := answersQuestions(t, s.signIn(t, hubListener), func(question *nats.Msg) []byte { return (<-answers)(question) })
	for _, reader := range readers {
		answers <- func(*nats.Msg) []byte { return text }
		require.Equal(t, lease, reader.read(t, role), reader.kind)
		require.Equal(t, native.RolePassRead{Role: "reviewer", Project: "ACME", Caller: reader.verified}, testwait.Receive(t, "the question", asked))
	}
	for what, garbage := range map[string]func(*nats.Msg) []byte{
		"no JSON":             func(*nats.Msg) []byte { return []byte("nobody") },
		"half an answer":      func(*nats.Msg) []byte { return []byte(`{"protocol":1,"result":"lease"}`) },
		"the question itself": func(question *nats.Msg) []byte { return question.Data },
	} {
		answers <- garbage
		require.Equal(t, unknown, readers[0].read(t, role), what)
	}
	require.Equal(t, 3, complaints("unreadable_answer"))
	require.NotContains(t, s.logs.String(), "lovelace", "who stands behind a question is in no log line")
}

func TestAQuestionThatNoListenerAnswersIsUnavailable(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	by := Caller{
		Subject:  native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: "ses_a"},
		Verified: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Scope: named("ACME")},
	}
	asked := answersQuestions(t, testnats.Connect(t, url), func(*nats.Msg) []byte { return nil })
	for _, row := range []struct {
		name, reason string
		wait         time.Duration
		lose         func(conn *nats.Conn)
	}{
		{"it says nothing in time", "no_answer", 100 * time.Millisecond, func(*nats.Conn) { <-asked }},
		{"the connection is lost meanwhile", "no_answer", 24 * time.Hour, func(conn *nats.Conn) { <-asked; conn.Close() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs, conn := &logtest.Buffer{}, testnats.Connect(t, url)
			pass := NewPass(conn, slog.New(slog.NewJSONHandler(logs, nil)), NewSends(metrics.New()))
			pass.wait = row.wait
			answers := make(chan native.RoleLeaseRead, 1)
			ask := func() {
				answers <- pass.Read(context.Background(), by, native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
			}
			go ask()
			row.lose(conn)
			unknown := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: laterMs}
			require.Equal(t, unknown, testwait.Receive(t, "the answer", answers))
			require.Equal(t, 1, strings.Count(logs.String(), `"reason":"`+row.reason+`"`), logs)
			conn.Close()
			ask()
			require.Equal(t, unknown, testwait.Receive(t, "the answer without a connection", answers))
			require.Equal(t, 1, strings.Count(logs.String(), `"reason":"no_connection"`), logs)
		})
	}
}

func TestTheHoldersOfAGroupThatMovesAwayStayInTheList(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served("ACME.leaves"), served())
	hub := s.listener(t, hubListener)
	s.seen(t, "ses_a", "p1")
	for _, name := range []string{"leaves", "comes"} {
		hub.forSession("ses_a", named("ACME")).takes(t, acme(name))
	}
	moving := func(from roles.GroupSide, names ...string) roles.Group {
		return roles.Group{Side: roles.GroupMoving, From: from, StartedAt: time.Now().Truncate(time.Millisecond), Roles: names}
	}
	rolestoretest.Stop(t, s.admin, moving(roles.GroupService, "ACME.leaves"), moving(roles.GroupListener))
	page := testwait.Until(t, "the service to read that both groups move", func() (native.RoleHoldersAnswer, bool) {
		page := hub.holders(t)
		return page, page.Small.Side == native.RoleGroupSideMoving && page.Rest.Side == native.RoleGroupSideMoving
	})
	require.Equal(t, map[string]string{"ACME/leaves": "ses_a"}, holdersOf(page))
	require.Equal(t, native.RoleClaimResultUnavailable, hub.forSession("ses_a", named("ACME")).claim(t, acme("leaves"), hard, "").Result)
	awaitReady(t, s.base, http.StatusOK)
}

func TestAListenerHearsThatTheSideHasChanged(t *testing.T) {
	t.Parallel()
	s := startGranted(t, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, served())
	s.seen(t, "ses_a", "p1")
	hub := s.listener(t, hubListener)
	behindIt, number := hub.forSession("ses_a", named("ACME")), hub.holders(t).Small.Number
	asks := func(subject string, authority *native.RoleRequestAuthority, request []byte) string {
		t.Helper()
		answer, err := hub.conn.RequestMsgWithContext(testwait.Context(t), messageOf(t, subject, authority, request))
		require.NoError(t, err)
		return answer.Header.Get(native.RoleSideChangedHeader)
	}
	for name, want := range map[string]string{"reviewer": strconv.FormatUint(number, 10), "tester": ""} {
		claim, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: name, Project: "ACME", ClientInstanceID: "p1", Mode: soft})
		require.NoError(t, err)
		subject, err := native.RoleServiceSubject(native.RoleCallVerbClaim, hub.kind, hub.identity, hub.contextID)
		require.NoError(t, err)
		require.Equal(t, want, asks(subject, &behindIt.authority, claim), "a claim of %s", name)

		send, err := native.EncodeRoleSendRequest(behindIt.request(t, "publish."+name, acme(name), nil))
		require.NoError(t, err)
		subject, err = native.RoleSendSubject(hub.kind, hub.identity, hub.contextID)
		require.NoError(t, err)
		require.Equal(t, want, asks(subject, nil, send), "a send to %s", name)

		release, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{
			HeldRole: native.HeldRole{Role: name, Project: "ACME", HolderEpoch: 1}, Mode: native.RoleReleaseModeRelease,
		})
		require.NoError(t, err)
		subject, err = native.RoleServiceSubject(native.RoleCallVerbRelease, hub.kind, hub.identity, hub.contextID)
		require.NoError(t, err)
		require.Equal(t, want, asks(subject, &behindIt.authority, release), "a release of %s", name)

		question, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: name, Project: "ACME"})
		require.NoError(t, err)
		subject, err = native.RoleServiceSubject(native.RoleCallVerbRead, hub.kind, hub.identity, hub.contextID)
		require.NoError(t, err)
		require.Equal(t, want, asks(subject, &behindIt.authority, question), "a question who holds %s", name)
	}
}

// The service has just read that it serves both groups. The cutoff among the leases is newer, so the service reads the
// records again and answers with a page after all.
func TestAPageOfHoldersDoesNotSayThatTheSideHasChanged(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub := s.listener(t, hubListener)
	number := hub.holders(t).Small.Number + 1
	rolestoretest.Serve(t, s.admin, roles.Group{Side: roles.GroupListener}, served())
	rolestoretest.Put(t, s.admin, bus.RoleLeasesBucket, contracts.CutoffKey(contracts.CutoffSmall), contracts.CutoffValue(number))
	request, err := native.EncodeRoleHoldersRequest(native.RoleHoldersRequest{})
	require.NoError(t, err)
	subject, err := native.RoleServiceSubject(native.RoleHoldersVerb, hub.kind, hub.identity, hub.contextID)
	require.NoError(t, err)
	answer, err := hub.conn.RequestMsgWithContext(testwait.Context(t), messageOf(t, subject, &hub.authority, request))
	require.NoError(t, err)
	page, err := native.DecodeRoleHoldersAnswer(answer.Data)
	require.NoError(t, err)
	require.Equal(t, native.RoleHoldersResultPage, page.Result)
	require.Equal(t, native.RoleGroupState{Side: native.RoleGroupSideListener, Number: number}, page.Small)
	require.Empty(t, answer.Header.Get(native.RoleSideChangedHeader))
}

func TestTheServiceEndsAStopWhoseMoverIsGone(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub, role := s.listener(t, hubListener), acme("reviewer")
	s.seen(t, "ses_a", "p1")
	epoch := s.session(t, "ses_a", named("ACME")).takes(t, role)
	before := hub.holders(t).Rest.Number
	stop := roles.Group{Side: roles.GroupMoving, From: roles.GroupService, StartedAt: time.Now().Truncate(time.Millisecond)}
	rolestoretest.Serve(t, s.admin, stop, stop)
	testwait.Until(t, "the service to serve both groups again", func() (native.RoleHoldersAnswer, bool) {
		page := hub.holders(t)
		return page, page.Small.Side == native.RoleGroupSideService && page.Rest == (native.RoleGroupState{Side: native.RoleGroupSideService, Number: before + 2})
	})
	require.Equal(t, epoch, s.session(t, "ses_a", named("ACME")).takes(t, role))
}

func TestAListenerSaysWhoMayEndACopyThatTheServiceStillHas(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	role, hub, holder := acme("reviewer"), s.listener(t, hubListener), s.session(t, "ses_a", named("ACME"))
	s.seen(t, "ses_a", "p1")
	held := native.HeldRole{Role: role.Name, Project: role.Project, HolderEpoch: holder.takes(t, role)}
	require.Equal(t, native.RoleSendOutcomeDelivered, holder.sends(t, "publish.a", role, map[string]any{"source_session": "ses_a"}).Outcome)
	page := callFor(t, holder, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: held}, native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
	require.Len(t, page.Copies, 1, "%+v", page)
	receipt := func() native.RoleEndAnswer {
		ask := native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}
		return callFor(t, holder, native.RoleCallVerbReceipt, ask, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
	}

	rolestoretest.Serve(t, s.admin, roles.Group{Side: roles.GroupListener}, roles.Group{Side: roles.GroupListener})
	testwait.Until(t, "the service to read that a listener serves both groups", func() (native.RoleHoldersAnswer, bool) {
		page := hub.holders(t)
		return page, page.Small.Side == native.RoleGroupSideListener && page.Rest.Side == native.RoleGroupSideListener
	})
	require.Equal(t, native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: laterMs}, receipt(), "no listener runs")

	lease, _ := leaseText(t)
	lease.HolderEpoch, lease.Holder.Session = held.HolderEpoch, "ses_a"
	text, err := native.EncodeRoleLeaseRead(lease)
	require.NoError(t, err)
	asked := answersQuestions(t, s.signIn(t, hubListener), func(*nats.Msg) []byte { return text })
	for _, what := range []string{"the copy is there", "the copy is gone"} {
		require.Equal(t, native.RoleEndAnswer{Result: native.RoleEndResultDone}, receipt(), what)
	}
	require.Equal(t, native.RolePassRead{Role: role.Name, Project: role.Project, Caller: native.VerifiedDelegatedCaller{
		Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Scope: named("ACME"),
	}}, testwait.Receive(t, "the question", asked))
	require.Empty(t, asked, "a listener was asked about a copy that is gone")
}

func TestTheHoldersNameARoleWhoseLeaseALaterReleaseWrote(t *testing.T) {
	t.Parallel()
	s := startGranted(t, served(), served())
	hub := s.listener(t, hubListener)
	s.seen(t, "ses_a", "p1")
	for _, name := range []string{"reviewer", "tester"} {
		hub.forSession("ses_a", named("ACME")).takes(t, acme(name))
	}
	_, err := s.stream(t).Publish("$KV."+bus.RoleLeasesBucket+".ACME.later", []byte(`{"v":99}`), nats.ExpectLastSequencePerSubject(0))
	require.NoError(t, err)
	page := hub.holders(t)
	require.Equal(t, map[string]string{"ACME/reviewer": "ses_a", "ACME/tester": "ses_a"}, holdersOf(page))
	require.Equal(t, []native.RoleName{{Project: "ACME", Role: "later"}}, page.Unreadable)
}
