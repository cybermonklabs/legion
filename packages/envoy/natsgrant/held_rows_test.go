package natsgrant_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	holdBarrier    = "notifications.envoy.hold.barrier"
	mailboxBarrier = "notifications.envoy.mailbox.hold.barrier"
	agentInputCut  = "notifications.envoy.agentinput.cut"
)

var roleBarriers = []string{
	"notifications.envoy.mailbox.role.0.hold.barrier",
	"notifications.envoy.mailbox.role.1.hold.barrier",
	"notifications.envoy.mailbox.role.2.hold.barrier",
	"notifications.envoy.mailbox.role.3.hold.barrier",
}

var rolePurges = []string{
	"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_0",
	"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_1",
	"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_2",
	"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES_3",
}

const (
	firstForm  = "$JS.FC.KV_envoy_context_records.>"
	secondForm = "$JS.FC._.*.KV_envoy_context_records.>"
)

func serverAllows(entries []string, subject string) bool {
	if len(entries) == 0 {
		return true
	}
	return slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

func serverDenies(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

func serverPublishes(grant natsgrant.Permissions, subject string) bool {
	return serverAllows(grant.Publish, subject) && !serverDenies(grant.PublishDeny, subject)
}

func heldOperator(name string) bool {
	return name == "Operator(held)" || strings.HasPrefix(name, "OperatorHeldIn")
}

<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
// Each held row of the held operator, the three barriers and the agent-input cut, is the held
// phase's alone: Operator(held) publishes it, and neither the released nor the prepare phase, nor a
// phase outside the three, does.
=======
// Each held row of the held operator, the six barriers, the purge of each stream of role mail, the
// agent-input cut and the notification stream's stored-message get, is the held phase's alone: Operator(held) publishes
// it, and neither the released nor the prepare phase, nor a phase outside the three, does.
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
func TestOnlyTheHeldPhaseHoldsTheNewRows(t *testing.T) {
	t.Parallel()
	require.Equal(t, holdBarrier, bus.NotificationsHoldBarrier)
	require.Equal(t, mailboxBarrier, bus.MailboxHoldBarrier)
	require.Equal(t, agentInputCut, native.AgentInputCutSubject)
<<<<<<< 616ba38d3b96766bd8a7cc5d02dbac222d4d765f
	for _, row := range []string{holdBarrier, mailboxBarrier, roleBarrier, agentInputCut} {
=======
	for _, row := range append(slices.Concat(roleBarriers, rolePurges), holdBarrier, mailboxBarrier, agentInputCut, notifMsgGet) {
>>>>>>> 482b7d13d1daee8dc0b627815267e551cb4dc0b3
		require.True(t, serverPublishes(natsgrant.Operator(natsgrant.OperatorPhaseHeld), row), "Operator(held) does not publish %s", row)
		require.Contains(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish, row, "Operator(held) names %s only through a wider entry", row)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, "paused"} {
			require.False(t, serverPublishes(natsgrant.Operator(phase), row), "Operator(%s) publishes %s, a row of the held phase alone", phase, row)
		}
	}
}

// In every phase the operator can do the four things that the check of fan-out's notes of a loss needs,
// and it can call, read and write nothing else of fan-out's bucket.
func TestTheOperatorReachesOnlyTheSignsOfFanout(t *testing.T) {
	t.Parallel()
	const (
		keys  = "$KV.envoy_fanout."
		gets  = "$JS.API.DIRECT.GET.KV_envoy_fanout"
		leads = "$JS.API.STREAM.LEADER.STEPDOWN."
		reads = "$JS.API.STREAM.MSG.GET."
	)
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld, "paused"} {
		operator := natsgrant.Operator(phase)
		for _, subject := range []string{
			leads + "ENVOY_NOTIFICATIONS", leads + "ENVOY_MAILBOXES", reads + "ENVOY_NOTIFICATIONS", reads + "ENVOY_MAILBOXES",
			gets + "." + keys + "sign.0", keys + "sign.7",
		} {
			require.True(t, serverPublishes(operator, subject), "Operator(%s) does not publish %s", phase, subject)
		}
		for _, subject := range []string{
			keys + "readiness", keys + "wake-key", keys + "slice.0", keys + "place.0", keys + "checkpoint.0", keys + "newest.s1", keys + "sign", keys + "sign.0.1",
			gets, gets + "." + keys + "readiness", gets + "." + keys + "place.0", gets + "." + keys + "sign.0.1",
			leads + "KV_envoy_fanout", reads + "KV_envoy_fanout", leads + "ENVOY_ROLE_MAILBOXES_0", reads + "ENVOY_ROLE_MAILBOXES_0",
			"$JS.API.STREAM.INFO.KV_envoy_fanout", "$JS.API.STREAM.PURGE.KV_envoy_fanout", "$JS.API.STREAM.MSG.DELETE.KV_envoy_fanout",
			"$JS.API.CONSUMER.CREATE.KV_envoy_fanout.x", "$JS.API.STREAM.INFO.ENVOY_MAILBOXES",
		} {
			require.False(t, serverPublishes(operator, subject), "Operator(%s) publishes %s", phase, subject)
		}
	}
}

// No entry of natsgrant.Builders but the held operator's may publish a barrier: its publish allow
// does not admit it, or its publish deny refuses it, judged by nats-server's own matcher. An entry
// lacks the protected-consumer denies that an issued grant also takes, and those only refuse more.
func TestEveryOtherGrantIsDeniedTheBarriers(t *testing.T) {
	t.Parallel()
	for _, builder := range natsgrant.Builders() {
		name, grant := builder.Name, builder.Grant
		if heldOperator(name) {
			continue
		}
		for _, barrier := range append(slices.Clone(roleBarriers), holdBarrier, mailboxBarrier) {
			require.False(t, serverPublishes(grant, barrier), "%s may publish %s: its allow %q admits it and its deny %q does not refuse it", name, barrier, grant.Publish, grant.PublishDeny)
		}
	}
}

// For a sample subject of each family the publisher census finds a client publishing, each Legion
// lane and the agent and role lanes, each listener-built entry of natsgrant.Builders publishes it
// exactly as that entry without the denies of a barrier does: they refuse no such subject.
func TestTheBarrierDenyRefusesNoLaneAClientPublishesToday(t *testing.T) {
	t.Parallel()
	samples := []string{
		"notifications.envoy.kept.role.architect",
		"notifications.envoy.kept.for.30.role.architect",
		"notifications.envoy.kept.cursor.architect",
		"notifications.envoy.kept.expired.architect",
		"notifications.envoy.resume.ses_a",
		"notifications.envoy.takeover.architect",
		"notifications.envoy.exceptions.notifications.agent.ses_a",
		"notifications.envoy.exceptions.notifications.team.deploy",
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.relayreply.example-hub.n1.ses_a.t",
		"notifications.legion.wake",
		"notifications.legion.PRIV.wake",
		"notifications.legion.PRIV.state",
		"notifications.legion.PRIV.agents.a1",
		"notifications.legion.PRIV.controller",
		"notifications.legion.PRIV.reports",
		"notifications.agent.ses_a",
		"notifications.agent.PRIV.ses_a",
		"notifications.role.architect",
		"notifications.role.PRIV.architect",
		"notifications.team.deploy",
		"notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"notifications.github.pr.1",
		"notifications.ci.run.1",
	}
	for _, name := range []string{"Listener", "Dispatch", "WebhookListener", "Host", "Edge"} {
		grant := earlyFamilyBuilder(t, name)
		before := grant
		before.PublishDeny = slices.DeleteFunc(slices.Clone(grant.PublishDeny), func(entry string) bool {
			return serverDenies([]string{entry}, holdBarrier) || serverDenies([]string{entry}, mailboxBarrier)
		})
		require.LessOrEqual(t, len(before.PublishDeny), len(grant.PublishDeny)-2, "%s holds no barrier deny to take away", name)
		for _, subject := range samples {
			require.Equal(t, serverPublishes(before, subject), serverPublishes(grant, subject), "%s publishes %s otherwise than before the barrier deny", name, subject)
		}
	}
}

var heldStreams = []string{
	"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_HOLD_BARRIER", "ENVOY_MEASURE",
	"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
	"KV_envoy_session_consumers", "KV_envoy_interests", "KV_envoy_roles", "KV_envoy_sessions",
	"KV_envoy_known_sessions", "KV_envoy_ci_state", "KV_legion_agents", "KV_envoy_dpop_proofs",
	"KV_envoy_webhook_redelivery", "KV_envoy_role_leases", "ENVOY_CI_COPIES", "KV_envoy_fanout",
}

var operatorHeldShared = []string{
	"$JS.API.INFO",
	"$JS.API.STREAM.LIST",
	"$JS.API.STREAM.NAMES",
	"$JS.API.CONSUMER.LIST.*",
	"$JS.API.STREAM.DELETE.*",
	"$JS.API.CONSUMER.DELETE.*.*",
}

func asksTheReadService(entry string) bool {
	return slices.Contains(natsgrant.CatchupOperatorCalls(), entry)
}

// Given every stream Operator(held)'s entries name, in any order, OperatorHeldIn is Operator(held)
// without its calls to the read service, entry for entry and in its order.
func TestOperatorHeldInEveryStreamIsTheHeldGrant(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	held.Publish = slices.DeleteFunc(held.Publish, asksTheReadService)
	require.Equal(t, held, natsgrant.OperatorHeldIn(heldStreams))
	reversed := slices.Clone(heldStreams)
	slices.Reverse(reversed)
	require.Equal(t, held, natsgrant.OperatorHeldIn(reversed))
	named := map[string]bool{}
	for _, entry := range held.Publish {
		if stream := natsgrant.HeldEntryStream(entry); stream != "" {
			named[stream] = true
		}
	}
	require.ElementsMatch(t, heldStreams, slices.Collect(maps.Keys(named)), "the streams Operator(held)'s entries name")
}

// OperatorHeldIn of one stream holds that stream's entries and the shared ones, and no entry that
// names another stream: the barrier stream's create and delete sit only with the barrier stream,
// and each mailbox barrier only with its mailbox stream. Of no stream it is the shared list alone.
func TestOperatorHeldInNamesNoOtherAccountsStream(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	require.Equal(t, natsgrant.Permissions{Publish: operatorHeldShared, Subscribe: []string{"_INBOX_envoy._operator.>"}}, natsgrant.OperatorHeldIn(nil))
	for _, stream := range heldStreams {
		got := natsgrant.OperatorHeldIn([]string{stream})
		require.Equal(t, held.Subscribe, got.Subscribe, stream)
		var want []string
		for _, entry := range held.Publish {
			if slices.Contains(operatorHeldShared, entry) || natsgrant.HeldEntryStream(entry) == stream {
				want = append(want, entry)
			}
		}
		require.Equal(t, want, got.Publish, "OperatorHeldIn(%s)", stream)
		for _, entry := range got.Publish {
			named := natsgrant.HeldEntryStream(entry)
			require.True(t, named == stream || (named == "" && slices.Contains(operatorHeldShared, entry)),
				"OperatorHeldIn(%s) holds %q, which names %q", stream, entry, named)
		}
		barrierRows := slices.Contains(got.Publish, "$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER") || slices.Contains(got.Publish, "$JS.API.STREAM.DELETE.ENVOY_HOLD_BARRIER")
		require.Equal(t, stream == "ENVOY_HOLD_BARRIER", barrierRows, "OperatorHeldIn(%s) and the barrier stream's rows", stream)
		require.Equal(t, stream == "ENVOY_MAILBOXES", slices.Contains(got.Publish, mailboxBarrier), "OperatorHeldIn(%s) and the mailbox barrier", stream)
		for n, barrier := range roleBarriers {
			holds := stream == fmt.Sprint("ENVOY_ROLE_MAILBOXES_", n)
			require.Equal(t, holds, slices.Contains(got.Publish, barrier), "OperatorHeldIn(%s) and %s", stream, barrier)
			require.Equal(t, holds, slices.Contains(got.Publish, rolePurges[n]), "OperatorHeldIn(%s) and %s", stream, rolePurges[n])
		}
		require.Equal(t, stream == "ENVOY_NOTIFICATIONS", slices.Contains(got.Publish, holdBarrier) && slices.Contains(got.Publish, agentInputCut),
			"OperatorHeldIn(%s) and the notification barrier and cut", stream)
	}
}

// Every entry of Operator(held) but its calls to the read service names exactly one stream or is one of the shared
// entries, never both and never neither, so no entry reaches every account unseen. A wildcard over the stream
// token that the shared list does not hold is attributed to nothing, and the rule refuses it.
func TestEveryHeldEntryIsAttributed(t *testing.T) {
	t.Parallel()
	require.Equal(t, operatorHeldShared, natsgrant.OperatorHeldShared())
	held := slices.DeleteFunc(natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish, asksTheReadService)
	attributed := func(entry string) bool {
		return (natsgrant.HeldEntryStream(entry) != "") != slices.Contains(natsgrant.OperatorHeldShared(), entry)
	}
	for _, entry := range held {
		require.True(t, attributed(entry), "Operator(held)'s %q is attributed to %q and shared=%v", entry, natsgrant.HeldEntryStream(entry), slices.Contains(natsgrant.OperatorHeldShared(), entry))
	}
	for _, entry := range natsgrant.OperatorHeldShared() {
		require.Contains(t, held, entry, "the shared list holds %q, which Operator(held) does not", entry)
	}
	for entry, stream := range map[string]string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS":           "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS":        "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_MAILBOXES":    "ENVOY_MAILBOXES",
		"$KV.envoy_fanout.sign.*":                           "KV_envoy_fanout",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*":       "ENVOY_NOTIFICATIONS",
		"$JS.SNAPSHOT.RESTORE.KV_envoy_roles.*":             "KV_envoy_roles",
		"$KV.envoy_roles.hold.barrier.*":                    "KV_envoy_roles",
		"$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER":          "ENVOY_HOLD_BARRIER",
		"notifications.envoy.mailbox.hold.barrier":          "ENVOY_MAILBOXES",
		"notifications.envoy.mailbox.role.0.hold.barrier":   "ENVOY_ROLE_MAILBOXES_0",
		"notifications.envoy.mailbox.role.3.hold.barrier":   "ENVOY_ROLE_MAILBOXES_3",
		"notifications.envoy.mailbox.role.4.hold.barrier":   "",
		"notifications.envoy.agentinput.cut":                "ENVOY_NOTIFICATIONS",
		"notifications.envoy.hold.barrier":                  "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.PURGE.*":                            "",
		"$JS.API.CONSUMER.CREATE.*.*":                       "",
		"notifications.envoy.writer.x":                      "",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers": "KV_envoy_session_consumers",
	} {
		require.Equal(t, stream, natsgrant.HeldEntryStream(entry), "the stream %q names", entry)
	}
	require.False(t, attributed("$JS.API.STREAM.PURGE.*"), "an unlisted wildcard over the stream token reads as attributed")
}

// The hold's census grant is exactly the three PING requests and the KICK pattern, with its own
// inbox under the reply root, and IsHoldCensus takes it.
func TestHoldCensusIsItsExactGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, "_INBOX_envoy._hold_census", natsgrant.HoldCensusInbox)
	require.Equal(t, "$SYS.REQ.SERVER.PING.CONNZ", natsgrant.HoldCensusConnz)
	require.Equal(t, "$SYS.REQ.SERVER.PING.ACCOUNTZ", natsgrant.HoldCensusAccountz)
	require.Equal(t, "$SYS.REQ.SERVER.PING.JSZ", natsgrant.HoldCensusJsz)
	require.Equal(t, "$SYS.REQ.SERVER.*.KICK", natsgrant.HoldCensusKick)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "$SYS.REQ.SERVER.*.KICK"},
		Subscribe: []string{"_INBOX_envoy._hold_census.>"},
	}, natsgrant.HoldCensus())
	require.True(t, natsgrant.IsHoldCensus(natsgrant.HoldCensus()))
	require.True(t, natsserver.SubjectMatchesFilter(natsgrant.HoldCensusInbox+".x", natsgrant.ReplyRoot+".>"))
}

// A grant that is the census's with anything added, without its JSZ, or with a deny, is not the
// census's grant.
func TestIsHoldCensusRefusesAnAddedSubject(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*natsgrant.Permissions){
		"without-jsz": func(p *natsgrant.Permissions) {
			p.Publish = []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.*.KICK"}
		},
		"nrg-subscribe":         func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, "$NRG.>") },
		"inbox-subscribe":       func(p *natsgrant.Permissions) { p.Subscribe = append(p.Subscribe, "_INBOX.>") },
		"ldm-publish":           func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.*.LDM") },
		"ping-wildcard-publish": func(p *natsgrant.Permissions) { p.Publish = append(p.Publish, "$SYS.REQ.SERVER.PING.*") },
		"publish-deny":          func(p *natsgrant.Permissions) { p.PublishDeny = []string{"$SYS.REQ.SERVER.*.LDM"} },
		"subscribe-deny":        func(p *natsgrant.Permissions) { p.SubscribeDeny = []string{"_INBOX.>"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := natsgrant.HoldCensus()
			change(&grant)
			require.False(t, natsgrant.IsHoldCensus(grant), "%v", grant)
		})
	}
}

func catchupPublishers(step natslayout.Layout, later []natslayout.Layout, grants map[string]natsgrant.Permissions, identities map[string]natslayout.Occupant) []string {
	elsewhereLater := func(name string) bool {
		o, named := identities[name]
		if !named {
			return false
		}
		row := func(p natslayout.Placement) bool { return p.Occupant == o }
		inClients := func(p natslayout.Placement) bool { return row(p) && p.Account == natslayout.ClientsAccount }
		var rows []natslayout.Placement
		for _, l := range later {
			rows = append(rows, l.Placements...)
		}
		return !slices.ContainsFunc(step.Placements, row) && slices.ContainsFunc(rows, row) && !slices.ContainsFunc(rows, inClients)
	}
	var publishers []string
	for name, grant := range grants {
		if elsewhereLater(name) {
			continue
		}
		for _, entry := range grant.Publish {
			if meet, ok := natsgrant.SubjectsMeet(entry, "envoy.catchup.v1.*.session.>"); ok && !serverDenies(grant.PublishDeny, meet) {
				publishers = append(publishers, name+": "+entry)
			}
		}
	}
	return publishers
}

// Where no step is declared, NativeSession alone publishes on catch-up's session subjects. The auth
// service puts an identity that a step does not place in CLIENTS, so with a step each grant is judged as
// one of CLIENTS, NativeSession too. The one exception at the first hold and at the containment cut is an
// identity that the step does not place and that later steps place outside CLIENTS alone, as the
// fixture's native session. A deny counts only if it covers the whole meeting.
func TestNoClientsGrantPublishesACatchupSession(t *testing.T) {
	t.Parallel()
	require.Equal(t, "envoy.catchup.v1.*.session.>", bus.CatchupSessionSubjects)
	const name = "NativeSession(ses_a)"
	grant := map[string]natsgrant.Permissions{name: {Publish: []string{"envoy.catchup.v1.ses_a.session.>"}}}
	refused := []string{name + ": envoy.catchup.v1.ses_a.session.>"}
	session := natslayout.Occupant{Kind: natslayout.KindSession}
	nativeSession := natslayout.Occupant{Kind: natslayout.KindSession, User: "fixture-native"}
	placed := func(o natslayout.Occupant, account string) []natslayout.Layout {
		return []natslayout.Layout{{CalloutAccount: "CLIENTS", Placements: []natslayout.Placement{{Occupant: o, Account: account}}}}
	}
	contextID, otherContext := strings.Repeat("0", 64), strings.Repeat("1", 64)
	alone := "NativeSession(ses_a, " + contextID + ")"
	own := []string{
		alone + ": envoy.catchup.v1.heartbeat.session.ses_a." + contextID,
		alone + ": envoy.catchup.v1.list.session.ses_a." + contextID,
		alone + ": envoy.catchup.v1.mail.session.ses_a." + contextID,
		alone + ": envoy.catchup.v1.receipt.session.ses_a." + contextID,
		alone + ": envoy.catchup.v1.refuse.session.ses_a." + contextID,
		alone + ": envoy.catchup.v1.read.session.ses_a." + contextID,
	}
	require.Equal(t, own, catchupPublishers(natslayout.Layout{}, nil, grantTable(t), nil))
	for _, row := range []struct{ name, holder, subject string }{
		{"any verb", alone, "*.session.ses_a." + contextID},
		{"a verb that it has not", alone, "delete.session.ses_a." + contextID},
		{"another session", alone, "heartbeat.session.ses_b." + contextID},
		{"any session", alone, "heartbeat.session.*." + contextID},
		{"its own id under another context", alone, "heartbeat.session.ses_a." + otherContext},
		{"its own id under any context", alone, "heartbeat.session.ses_a.*"},
		{"a session of the old path", "Session(ses_a)", "heartbeat.session.ses_a." + contextID},
		{"the additions to a session of the old path", "RoleSession(ses_a, " + contextID + ")", "heartbeat.session.ses_a." + contextID},
	} {
		grants, entry := grantTable(t), "envoy.catchup.v1."+row.subject
		held := grants[row.holder]
		require.NotEmpty(t, held.Publish, row.holder)
		held.Publish = append(slices.Clone(held.Publish), entry)
		grants[row.holder] = held
		require.ElementsMatch(t, append(slices.Clone(own), row.holder+": "+entry), catchupPublishers(natslayout.Layout{}, nil, grants, nil), row.name)
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l, err := natslayout.Declared(step, natslayout.Inputs{})
			require.NoError(t, err)
			for _, row := range []struct {
				name       string
				later      []natslayout.Layout
				identities map[string]natslayout.Occupant
				want       []string
			}{
				{"no-identity", placed(nativeSession, "SESSION"), nil, refused},
				{"placed-by-no-step", nil, map[string]natslayout.Occupant{name: nativeSession}, refused},
				{"later-in-clients", placed(nativeSession, "CLIENTS"), map[string]natslayout.Occupant{name: nativeSession}, refused},
				{"placed-by-this-step", placed(session, "SESSION"), map[string]natslayout.Occupant{name: session}, refused},
				{"later-in-session", placed(nativeSession, "SESSION"), map[string]natslayout.Occupant{name: nativeSession}, nil},
			} {
				require.Equal(t, row.want, catchupPublishers(l, row.later, grant, row.identities), row.name)
			}
			require.Equal(t, own, catchupPublishers(l, nil, grantTable(t), nil), "a step that does not place the native session")
		})
	}
}

// The flow-control rule: a grant whose publish allow overlaps either form of the context records'
// flow control denies both, and every grant this package builds keeps to it.
func TestEveryGrantOverlappingAFlowControlFormDeniesBoth(t *testing.T) {
	t.Parallel()
	t.Run("forms", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, []string{firstForm, secondForm}, natsgrant.FlowControlDenyForms())
		forms := natsgrant.FlowControlDenyForms()
		forms[0] = "changed"
		require.Equal(t, firstForm, natsgrant.FlowControlDenyForms()[0], "FlowControlDenyForms hands out the list it keeps")
	})
	t.Run("census", func(t *testing.T) {
		t.Parallel()
		for name, grant := range grantTable(t) {
			if !slices.ContainsFunc(grant.Publish, natsgrant.OverlapsFlowControlForm) {
				continue
			}
			require.Subset(t, grant.PublishDeny, []string{firstForm, secondForm}, "%s overlaps a flow-control form without both denies", name)
		}
	})
	t.Run("kv-write", func(t *testing.T) {
		t.Parallel()
		for _, bucket := range bus.ListenerBuckets() {
			flow := "$JS.FC.KV_" + bucket + ".>"
			require.Contains(t, natsgrant.KVWrite(bucket), flow)
			require.False(t, natsgrant.OverlapsFlowControlForm(flow), "%s overlaps a flow-control form", flow)
			require.Empty(t, natsgrant.WithFlowControlDeny(natsgrant.Permissions{Publish: natsgrant.KVWrite(bucket)}).PublishDeny, "KVWrite(%s)", bucket)
		}
	})
	for name, allow := range map[string]string{
		"one-consumer": "$JS.FC.KV_envoy_context_records.epoch-7.>",
		"broad-allow":  ">",
		"domain-token": "$JS.FC._.Hh1.KV_envoy_context_records.epoch-7.1.2",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			allows := []string{allow}
			if name == "broad-allow" {
				allows = append(allows, "$JS.FC.>")
			}
			for _, allow := range allows {
				require.True(t, natsgrant.OverlapsFlowControlForm(allow), "%s overlaps no flow-control form", allow)
				got := natsgrant.WithFlowControlDeny(natsgrant.Permissions{Publish: []string{allow}, Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.dispatch.>"}})
				require.Equal(t, natsgrant.Permissions{
					Publish:     []string{allow},
					Subscribe:   []string{"_INBOX.>"},
					PublishDeny: []string{"notifications.dispatch.>", firstForm, secondForm},
				}, got, "WithFlowControlDeny of an allow of %s", allow)
			}
		})
	}
}

// The rule adds each missing deny once and keeps every entry a grant has, so a grant it already
// went through, or one a derived builder sends through it again, comes back unchanged, and the
// grant it was given is not changed.
func TestFlowControlDenyIsIdempotent(t *testing.T) {
	t.Parallel()
	given := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.dispatch.>", secondForm}}
	once := natsgrant.WithFlowControlDeny(given)
	require.Equal(t, []string{"notifications.dispatch.>", secondForm, firstForm}, once.PublishDeny)
	require.Equal(t, []string{"notifications.dispatch.>", secondForm}, given.PublishDeny, "the rule changed the grant it was given")
	require.Equal(t, once, natsgrant.WithFlowControlDeny(once))
	derived := once
	derived.Publish = append(slices.Clone(once.Publish), "$JS.FC.KV_envoy_context_records.epoch-8.>")
	require.Equal(t, once.PublishDeny, natsgrant.WithFlowControlDeny(natsgrant.WithFlowControlDeny(derived)).PublishDeny)
	for name, grant := range grantTable(t) {
		require.Equal(t, grant, natsgrant.WithFlowControlDeny(grant), "%s changes when the rule runs again", name)
		seen := map[string]bool{}
		for _, entry := range grant.PublishDeny {
			require.False(t, seen[entry], "%s denies %q twice", name, entry)
			seen[entry] = true
		}
	}
}

func subjectCorpus(t *testing.T) []string {
	t.Helper()
	corpus := append(natsgrant.FlowControlDenyForms(), "$JS.FC.KV_envoy_listener.>", "$JS.FC._.*.KV_envoy_context_records.>")
	for _, grant := range grantTable(t) {
		for _, entry := range slices.Concat(grant.Publish, grant.PublishDeny) {
			if strings.Contains(entry, "KV_") || strings.HasPrefix(entry, "$KV.") || strings.HasPrefix(entry, "$JS.FC.") {
				corpus = append(corpus, entry)
			}
		}
	}
	tokens := []string{"a", "ab", "*"}
	var mixes func(prefix []string)
	mixes = func(prefix []string) {
		if len(prefix) > 0 {
			corpus = append(corpus, strings.Join(prefix, "."), strings.Join(append(slices.Clone(prefix), ">"), "."))
		}
		if len(prefix) == 3 {
			return
		}
		for _, token := range tokens {
			mixes(append(slices.Clone(prefix), token))
		}
	}
	mixes(nil)
	corpus = append(corpus, ">", "$JS.FC.>", "$JS.FC._.a.KV_envoy_context_records.c.1", "$JS.FC.KV_envoy_context_records.c.>", "$JS.FC.*.*.KV_envoy_context_records.>")
	corpus = slices.AppendSeq(append(corpus, natsgrant.RoleLeaseKeys()...), maps.Values(roleLeaseAllows))
	corpus = append(corpus, rolesBarrier, "$KV.envoy_role_leases.hold.barrier.g1", "$KV.envoy_role_leases.dropped")
	slices.Sort(corpus)
	return slices.Compact(corpus)
}

// natsgrant's overlap is nats-server's: SubjectsOverlap equals server.SubjectsCollide for every
// pair of the corpus, and SubjectsMeet's answer is that relation with a pattern every input
// contains, which is the first input itself exactly when it lies inside the second
// (server.SubjectMatchesFilter); bus.SubjectContains, which the layout judges an input's row by,
// is server.SubjectMatchesFilter for every pair; the table pins the whole intersection of each
// shape, in both operand orders.
func TestSubjectsOverlapIsTheServersRelation(t *testing.T) {
	t.Parallel()
	corpus := subjectCorpus(t)
	require.Greater(t, len(corpus), 100, "the corpus is too small to hold the rule to anything")
	t.Run("overlap", func(t *testing.T) {
		t.Parallel()
		for _, a := range corpus {
			for _, b := range corpus {
				require.Equal(t, natsserver.SubjectsCollide(a, b), natsgrant.SubjectsOverlap(a, b), "SubjectsOverlap(%q, %q)", a, b)
			}
		}
	})
	t.Run("meet", func(t *testing.T) {
		t.Parallel()
		for _, a := range corpus {
			for _, b := range corpus {
				meet, ok := natsgrant.SubjectsMeet(a, b)
				require.Equal(t, natsserver.SubjectsCollide(a, b), ok, "SubjectsMeet(%q, %q)", a, b)
				require.Equal(t, natsserver.SubjectMatchesFilter(a, b), ok && meet == a,
					"SubjectsMeet(%q, %q) = %q: it must be %q exactly when %q lies inside %q", a, b, meet, a, a, b)
				if !ok {
					require.Empty(t, meet, "SubjectsMeet(%q, %q)", a, b)
					continue
				}
				require.True(t, natsserver.SubjectMatchesFilter(meet, a) && natsserver.SubjectMatchesFilter(meet, b),
					"SubjectsMeet(%q, %q) = %q, which one of them does not contain", a, b, meet)
			}
		}
	})
	t.Run("contains", func(t *testing.T) {
		t.Parallel()
		for _, a := range corpus {
			for _, b := range corpus {
				require.Equal(t, natsserver.SubjectMatchesFilter(a, b), bus.SubjectContains(b, a), "SubjectContains(%q, %q)", b, a)
			}
		}
	})
	t.Run("intersections", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, a, b, want string
			ok               bool
		}{
			{"literal-vs-star", "a.b.c", "a.*.c", "a.b.c", true},
			{"literal-vs-terminal-gt", "a.b.c", "a.>", "a.b.c", true},
			{"star-vs-terminal-gt", "a.*", "a.>", "a.*", true},
			{"star-tail-vs-terminal-gt", "a.*.c.*", "a.>", "a.*.c.*", true},
			{"stars-vs-literals", "a.*.c", "*.b.*", "a.b.c", true},
			{"equal-wildcard-suffixes", "a.*.>", "a.*.>", "a.*.>", true},
			{"gt-vs-star-gt", ">", "*.>", "*.>", true},
			{"disjoint-lengths", "a.b", "a.b.c", "", false},
			{"disjoint-star-lengths", "a.*", "a.*.*", "", false},
			{"disjoint-literals", "a.b", "a.c", "", false},
		} {
			for _, order := range [][2]string{{row.a, row.b}, {row.b, row.a}} {
				t.Run(fmt.Sprintf("%s/%s", row.name, strings.ReplaceAll(order[0], ">", "gt")), func(t *testing.T) {
					meet, ok := natsgrant.SubjectsMeet(order[0], order[1])
					require.Equal(t, row.ok, ok, "SubjectsMeet(%q, %q)", order[0], order[1])
					require.Equal(t, row.want, meet, "SubjectsMeet(%q, %q)", order[0], order[1])
				})
			}
		}
	})
}
