package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
)

func (s sender) callSubject(t *testing.T, verb string) string {
	t.Helper()
	_, own, _ := native.ParseRoleServiceSubject(s.subject)
	subject, err := native.RoleServiceSubject(verb, own.Kind, own.Identity, own.ContextID)
	require.NoError(t, err)
	return subject
}

func ask[Q, A any](t *testing.T, s sender, verb string, question Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) A {
	t.Helper()
	request, err := encode(question)
	require.NoError(t, err)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	require.NoError(t, err)
	ctx, reply := testwait.Context(t), s.replies+"."+id.New()
	answers, err := s.conn.SubscribeSync(reply)
	require.NoError(t, err)
	defer func() { _ = answers.Unsubscribe() }()
	require.NoError(t, s.conn.PublishMsg(&nats.Msg{
		Subject: s.callSubject(t, verb), Reply: reply, Data: request, Header: nats.Header{native.RoleAuthorityHeader: {string(authority)}},
	}))
	require.NoError(t, s.conn.FlushWithContext(ctx))
	require.NoError(t, s.conn.LastError(), "the hub's grant for a %s of %s %s", verb, s.kind, s.identity)
	message, err := answers.NextMsgWithContext(ctx)
	require.NoError(t, err)
	answer, err := decode(message.Data)
	require.NoError(t, err, "%s", message.Data)
	return answer
}

func TestTheBuiltProgramsServeARole(t *testing.T) {
	t.Parallel()
	p := startPrograms(t, roles.GroupService)
	holder, other := p.open, p.newSession(t, "ses_other", openWorkerAccount, daemonAccount)
	const process = "p1"
	_, err := presence.Write(testwait.Context(t), p.admin, holder.identity, native.Presence{
		SessionID: holder.identity, ClientInstanceID: process, Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
	})
	require.NoError(t, err)
	contextID, err := holder.scope.ContextID(holder.identity)
	require.NoError(t, err)
	live, err := native.SessionLiveSubject(holder.identity, contextID)
	require.NoError(t, err)
	pushes, err := holder.conn.SubscribeSync(live)
	require.NoError(t, err)
	p.listen(t, other)

	// The service has a right of its own on each stream of role mail, so one role has its mail in each.
	var names [topology.RoleMailStreams]string
	for slices.Contains(names[:], "") {
		name := p.role(openProject)
		names[topology.RoleMailStreamOf(openProject, name)] = name
	}
	var held [topology.RoleMailStreams]native.HeldRole
	for n, row := range [topology.RoleMailStreams]struct {
		sending
		confirms bool
		notice   string
	}{
		{sending: sending{"refuses-a-session", other.sender, messageOf(other)}},
		{sending: sending{"refuses-dispatch", p.dispatch, issueEvent}, notice: bus.KeptExpiredSubject(names[1])},
		{sending: sending{"refuses-the-daemon", p.daemon, notice}, notice: bus.KeptDaemonPrefix + openProject + "." + names[2]},
		{sending: sending{"confirms", other.sender, messageOf(other)}, confirms: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			claim := ask(t, holder.sender, native.RoleCallVerbClaim,
				native.RoleClaimRequest{Role: names[n], Project: openProject, ClientInstanceID: process, Mode: native.RoleClaimModeSoft},
				native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
			require.Equal(t, native.RoleClaimResultHeld, claim.Result, "%+v", claim)
			role := native.HeldRole{Role: names[n], Project: openProject, HolderEpoch: claim.HolderEpoch}
			held[n] = role
			lease := ask(t, holder.sender, native.RoleCallVerbRead, native.RoleLeaseReadRequest{Role: role.Role, Project: role.Project},
				native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
			require.NotNil(t, lease.Holder, "%+v", lease)
			require.Equal(t, holder.identity, lease.Holder.Session)

			item := row.item(t, role.Role)
			answer := row.from.send(t, item)
			require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%+v", answer)
			// The minute pass can push for a role before this one too.
			for push := (native.RolePush{}); push.Role != role.Role; {
				message, err := pushes.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				push, err = native.DecodeRolePush(message.Data)
				require.NoError(t, err)
			}

			page := ask(t, holder.sender, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: role},
				native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
			require.Len(t, page.Copies, 1, "%+v", page)
			require.Contains(t, page.Copies[0].Body, item.PayloadSummary)
			handled := native.RoleReceiptRequest{HeldRole: role, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}
			if row.confirms {
				end := ask(t, holder.sender, native.RoleCallVerbReceipt, handled, native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
				require.Equal(t, native.RoleEndResultDone, end.Result)
				return
			}
			end := ask(t, holder.sender, native.RoleCallVerbRefuse,
				native.RoleRefuseRequest{RoleReceiptRequest: handled, Reason: native.DeadLetterReason{Kind: "agent_input_refused", Case: "malformed"}},
				native.EncodeRoleRefuseRequest, native.DecodeRoleEndAnswer)
			require.Equal(t, native.RoleEndResultDone, end.Result)
			if row.notice == "" {
				heard := testwait.Receive(t, "the listener to send "+other.identity+" its notice", other.frames).item
				require.Equal(t, answer.EventID, heard.SourceEventID, "%+v", heard)
				require.Contains(t, heard.PayloadSummary, "the session that held the role refused it")
				return
			}
			message, err := p.stream.GetLastMsg(bus.Stream, row.notice)
			require.NoError(t, err, "a notice on %s", row.notice)
			require.Contains(t, string(message.Data), strings.TrimPrefix(item.DedupeKey, bus.PublishDedupePrefix))
		})
	}

	t.Run("releases", func(t *testing.T) {
		end := ask(t, holder.sender, native.RoleCallVerbRelease, native.RoleReleaseRequest{HeldRole: held[0], Mode: native.RoleReleaseModeRelease},
			native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
		require.Equal(t, native.RoleEndResultDone, end.Result)
	})
	t.Run("dispatch-lists-the-holders", func(t *testing.T) {
		var want []native.RoleHeldBy
		for _, role := range held[1:] {
			want = append(want, native.RoleHeldBy{HeldRole: role, Session: holder.identity, ClientInstanceID: process})
		}
		list := ask(t, p.dispatch, "holders", native.RoleHoldersRequest{}, native.EncodeRoleHoldersRequest, native.DecodeRoleHoldersAnswer)
		require.ElementsMatch(t, want, list.Holders, "%+v", list)
	})
	t.Run("heartbeat", func(t *testing.T) {
		beat, err := native.SessionServiceSubject(native.HeartbeatVerb, holder.identity, contextID)
		require.NoError(t, err)
		replies, err := native.SessionReplyPrefix(holder.identity, contextID)
		require.NoError(t, err)
		conn, reply := p.connect(t, holder.credential), replies+"."+native.CatchupReplyToken+"."+id.New()
		_, err = conn.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, conn.PublishRequest(beat, reply, nil))
		require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
		require.NoError(t, conn.LastError())
	})
	t.Run("subjects-of-others", func(t *testing.T) {
		conn, catchup := p.connect(t, other.credential), native.RoleCallVerbCatchup
		for _, subject := range []string{
			holder.callSubject(t, catchup),
			// A right for every session under the caller's own context would open this one alone.
			strings.Replace(other.callSubject(t, catchup), other.identity, holder.identity, 1),
			p.dispatch.callSubject(t, "holders"),
			"$KV." + bus.RoleLeasesBucket + "." + names[0],
			topology.RoleMailStream(0).Prefix() + openProject + "." + names[0] + ".forged",
		} {
			require.NoError(t, conn.Publish(subject, nil))
			require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
			require.ErrorContains(t, conn.LastError(), fmt.Sprintf("Permissions Violation for Publish to %q", subject))
		}
	})
	t.Run("log-of-the-service", func(t *testing.T) {
		for line := range strings.Lines(p.service.Output.String()) {
			require.NotContains(t, line, "Permissions Violation")
			require.NotContains(t, line, `"level":"ERROR"`)
		}
	})
}
