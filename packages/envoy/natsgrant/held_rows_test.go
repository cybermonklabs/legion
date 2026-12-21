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
)

// The two stream barriers and the other rows only the held operator publishes, as the spec
// writes them.
const (
	holdBarrier    = "notifications.envoy.hold.barrier"
	mailboxBarrier = "notifications.envoy.mailbox.hold.barrier"
	agentInputCut  = "notifications.envoy.agentinput.cut"
	notifMsgGet    = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
)

// The two client-deny forms of the context records' flow control, as the spec writes them: the
// local subject and the one nats-server v2.15.4 writes with the domain token _ for no domain.
const (
	firstForm  = "$JS.FC.KV_envoy_context_records.>"
	secondForm = "$JS.FC._.*.KV_envoy_context_records.>"
)

// serverAllows reports whether entries admit subject by nats-server's own rule for a literal
// subject under a permission entry, an empty list admitting every subject.
func serverAllows(entries []string, subject string) bool {
	if len(entries) == 0 {
		return true
	}
	return slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

// serverDenies reports whether a deny entry of entries refuses subject by the same rule.
func serverDenies(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) })
}

// serverPublishes reports whether grant may publish the literal subject: an allow entry admits it
// and no deny entry refuses it.
func serverPublishes(grant natsgrant.Permissions, subject string) bool {
	return serverAllows(grant.Publish, subject) && !serverDenies(grant.PublishDeny, subject)
}

// heldOperator reports whether name is a row of grantTable that is the held operator's grant or a
// part of it, the one identity that may publish the barriers.
func heldOperator(name string) bool {
	return name == "Operator(held)" || strings.HasPrefix(name, "OperatorHeldIn(")
}

// Each held row of the held operator, both barriers, the agent-input cut and the
// notification stream's stored-message get, is the held phase's alone: Operator(held) publishes
// it, and neither the released nor the prepare phase, nor a phase outside the three, does.
func TestOnlyTheHeldPhaseHoldsTheNewRows(t *testing.T) {
	t.Parallel()
	require.Equal(t, holdBarrier, bus.NotificationsHoldBarrier)
	require.Equal(t, mailboxBarrier, bus.MailboxHoldBarrier)
	require.Equal(t, agentInputCut, native.AgentInputCutSubject)
	for _, row := range []string{holdBarrier, mailboxBarrier, agentInputCut, notifMsgGet} {
		require.True(t, serverPublishes(natsgrant.Operator(natsgrant.OperatorPhaseHeld), row), "Operator(held) does not publish %s", row)
		require.Contains(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish, row, "Operator(held) names %s only through a wider entry", row)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, "paused"} {
			require.False(t, serverPublishes(natsgrant.Operator(phase), row), "Operator(%s) publishes %s, a row of the held phase alone", phase, row)
		}
	}
}

// No grant but the held operator's may publish either barrier: each grant's publish allow admits
// neither barrier, or its publish deny refuses both, judged by nats-server's own matcher. Every
// grant built on the listener grant allows notifications.> and so takes both denies.
func TestEveryOtherGrantIsDeniedTheBarriers(t *testing.T) {
	t.Parallel()
	for name, grant := range grantTable(t) {
		if heldOperator(name) {
			continue
		}
		if !serverAllows(grant.Publish, holdBarrier) && !serverAllows(grant.Publish, mailboxBarrier) {
			continue
		}
		require.True(t, serverDenies(grant.PublishDeny, holdBarrier) && serverDenies(grant.PublishDeny, mailboxBarrier),
			"%s may publish a stream barrier: its allow %q admits one and its deny %q does not refuse both", name, grant.Publish, grant.PublishDeny)
	}
	for _, fn := range []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "Host", "Edge"} {
		grant := grantTable(t)[fn+"(example-hub)"]
		if fn == "Edge" {
			grant = grantTable(t)["Edge(example-hub, PRIV)"]
		}
		require.Contains(t, grant.PublishDeny, holdBarrier, fn)
		require.Contains(t, grant.PublishDeny, mailboxBarrier, fn)
	}
}

// A sample subject of each family the publisher census finds a client publishing today, each
// Legion lane and the agent and role lanes stays as each listener-built grant had it before the
// barrier deny: the deny refuses no subject but the two barriers.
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
		"notifications.agent.ses_a",
		"notifications.agent.PRIV.ses_a",
		"notifications.role.architect",
		"notifications.role.PRIV.architect",
		"notifications.team.deploy",
		"notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"notifications.github.pr.1",
		"notifications.ci.run.1",
	}
	for _, name := range []string{"Listener(example-hub)", "Dispatch(example-hub)", "WebhookListener(example-hub)", "Host(example-hub)", "Edge(example-hub, PRIV)"} {
		grant := grantTable(t)[name]
		before := grant
		before.PublishDeny = slices.DeleteFunc(slices.Clone(grant.PublishDeny), func(entry string) bool {
			return entry == holdBarrier || entry == mailboxBarrier
		})
		require.Len(t, before.PublishDeny, len(grant.PublishDeny)-2, "%s holds no barrier deny to take away", name)
		for _, subject := range samples {
			require.Equal(t, serverPublishes(before, subject), serverPublishes(grant, subject), "%s publishes %s otherwise than before the barrier deny", name, subject)
		}
		for _, barrier := range []string{holdBarrier, mailboxBarrier} {
			require.False(t, serverPublishes(grant, barrier), "%s publishes %s", name, barrier)
		}
	}
}

// heldStreams is every stream and bucket stream an entry of Operator(held) names, written here
// from the approved spec's text rather than read from the code.
var heldStreams = []string{
	"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_HOLD_BARRIER", "ENVOY_MEASURE",
	"KV_envoy_session_consumers", "KV_envoy_interests", "KV_envoy_roles", "KV_envoy_sessions",
	"KV_envoy_known_sessions", "KV_envoy_ci_state", "KV_legion_agents", "KV_envoy_dpop_proofs",
	"KV_envoy_webhook_redelivery", "KV_envoy_role_leases",
}

// operatorHeldShared is the approved spec's list of the held entries that name no stream, which
// every store account's operator user keeps.
var operatorHeldShared = []string{
	"$JS.API.INFO",
	"$JS.API.STREAM.LIST",
	"$JS.API.STREAM.NAMES",
	"$JS.API.CONSUMER.LIST.*",
	"$JS.API.STREAM.DELETE.*",
	"$JS.API.CONSUMER.DELETE.*.*",
}

// Given every stream Operator(held)'s entries name, in any order, OperatorHeldIn is Operator(held)
// itself, entry for entry and in its order.
func TestOperatorHeldInEveryStreamIsTheHeldGrant(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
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
// and the mailbox barrier only with the mailbox stream. Of no stream it is the shared list alone.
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
		require.Equal(t, stream == "ENVOY_NOTIFICATIONS", slices.Contains(got.Publish, holdBarrier) && slices.Contains(got.Publish, agentInputCut),
			"OperatorHeldIn(%s) and the notification barrier and cut", stream)
	}
}

// Every entry of Operator(held) names exactly one stream or is one of the shared entries, never
// both and never neither, so no entry reaches every account unseen. A wildcard over the stream
// token that the shared list does not hold is attributed to nothing, and the rule refuses it.
func TestEveryHeldEntryIsAttributed(t *testing.T) {
	t.Parallel()
	require.Equal(t, operatorHeldShared, natsgrant.OperatorHeldShared())
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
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
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*":       "ENVOY_NOTIFICATIONS",
		"$JS.SNAPSHOT.RESTORE.KV_envoy_roles.*":             "KV_envoy_roles",
		"$KV.envoy_roles.hold.barrier.*":                    "KV_envoy_roles",
		"$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER":          "ENVOY_HOLD_BARRIER",
		"notifications.envoy.mailbox.hold.barrier":          "ENVOY_MAILBOXES",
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

// The hold's census grant is exactly the two PING requests and the KICK pattern, with its own
// inbox under the reply root, and IsHoldCensus takes it.
func TestHoldCensusIsItsExactGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, "_INBOX_envoy._hold_census", natsgrant.HoldCensusInbox)
	require.Equal(t, "$SYS.REQ.SERVER.PING.CONNZ", natsgrant.HoldCensusConnz)
	require.Equal(t, "$SYS.REQ.SERVER.PING.ACCOUNTZ", natsgrant.HoldCensusAccountz)
	require.Equal(t, "$SYS.REQ.SERVER.*.KICK", natsgrant.HoldCensusKick)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.*.KICK"},
		Subscribe: []string{"_INBOX_envoy._hold_census.>"},
	}, natsgrant.HoldCensus())
	require.True(t, natsgrant.IsHoldCensus(natsgrant.HoldCensus()))
	require.True(t, natsserver.SubjectMatchesFilter(natsgrant.HoldCensusInbox+".x", natsgrant.ReplyRoot+".>"))
}

// A grant that is the census's with anything added, or with a deny, is not the census's grant.
func TestIsHoldCensusRefusesAnAddedSubject(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*natsgrant.Permissions){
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

// Until the Session step no grant publishes on a catch-up session's subjects but a native session
// user on its own session id, and the shared session user never does: no grant of the table has a
// publish allow that meets bus.CatchupSessionSubjects outside its own session's, and the deny
// refusing it counts only where it covers that meeting.
func TestNoClientPublishesACatchupSessionButItsOwnSession(t *testing.T) {
	t.Parallel()
	require.Equal(t, "envoy.catchup.v1.*.session.>", bus.CatchupSessionSubjects)
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Publish {
			meet, ok := natsgrant.SubjectsMeet(entry, bus.CatchupSessionSubjects)
			if !ok || serverDenies(grant.PublishDeny, meet) {
				continue
			}
			own := name == "Session(ses_a)" && natsserver.SubjectMatchesFilter(meet, "envoy.catchup.v1.ses_a.session.>")
			require.True(t, own, "%s publishes %q on a catch-up session's subjects", name, meet)
		}
	}
	require.False(t, slices.ContainsFunc(natsgrant.SessionPattern().Publish, func(entry string) bool {
		return natsgrant.SubjectsOverlap(entry, bus.CatchupSessionSubjects)
	}), "SessionPattern() publishes on a catch-up session's subjects")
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

// subjectCorpus is the corpus the overlap rule is held to nats-server's on: both flow-control forms,
// every bucket entry of the grant table, a listener bucket's flow control and the second form
// written out, and literal and wildcard mixes with * and > at each position.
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
