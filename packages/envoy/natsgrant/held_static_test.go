package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// The JetStream API's requests and the acknowledgements, which no held grant publishes, and the
// reply inboxes, which the held session grant does not publish.
const (
	jetStreamAPI  = "$JS.API.>"
	jetStreamAcks = "$JS.ACK.>"
	replyInboxes  = "_INBOX.>"
	// prefixedReplies is the session pattern's publish of replies under Dispatch's inbox prefixes.
	prefixedReplies = "_INBOX_envoy.dispatch.*.session.*.>"
)

// explicitDaemonDelete is the consumer delete a daemon user configured through explicit
// permissions adds to Daemon()'s rules for its project, as the hub's docs permit (nats-hub.md,
// daemon).
const explicitDaemonDelete = "$JS.API.CONSUMER.DELETE." + bus.Stream + ".legion-go-PROJ-dispatch-server"

// explicitDaemon is a daemon's grant configured through explicit permissions: Daemon()'s rules
// and its project's consumer delete.
func explicitDaemon() natsgrant.Permissions {
	grant := natsgrant.Daemon()
	grant.Publish = append(grant.Publish, explicitDaemonDelete)
	return grant
}

// wildcardAllow is a grant that publishes every subject but the four every static user of a hub
// is refused: the least a hub renders for a user that publishes > (nats-hub.md's example-operator
// denies more).
func wildcardAllow() natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish:       []string{">"},
		PublishDeny:   []string{holdBarrier, mailboxBarrier, firstForm, secondForm},
		Subscribe:     []string{">"},
		SubscribeDeny: []string{"$SYS.>"},
	}
}

// jetStreamProbes are literal JetStream requests and an acknowledgement, each of which a held
// grant is refused by the server's matcher.
var jetStreamProbes = []string{
	"$JS.API.INFO",
	"$JS.API.STREAM.INFO." + bus.Stream,
	"$JS.API.STREAM.MSG.GET." + bus.Stream,
	"$JS.API.CONSUMER.CREATE." + bus.Stream + ".held",
	"$JS.API.STREAM.LEADER.STEPDOWN." + bus.Stream,
	explicitDaemonDelete,
	"$JS.ACK." + bus.Stream + ".held.1.1.1.1700000000000000000.0",
}

// admitsWithin reports whether grant's publish rules admit some subject within space: an allow
// entry meets it (SubjectsMeet) and no deny entry covers that meet whole, by the server's matcher.
func admitsWithin(grant natsgrant.Permissions, space string) bool {
	return slices.ContainsFunc(grant.Publish, func(entry string) bool {
		meet, ok := natsgrant.SubjectsMeet(entry, space)
		return ok && !serverDenies(grant.PublishDeny, meet)
	})
}

// underJetStream reports whether entry is a JetStream request or acknowledgement by its prefix.
func underJetStream(entry string) bool {
	return strings.HasPrefix(entry, "$JS.API.") || strings.HasPrefix(entry, "$JS.ACK.")
}

// heldDaemonCut is what a held daemon grant leaves out of the grant it replaces: every JetStream
// request and acknowledgement, and the daemon's github_rate lane, which the notification stream
// stores.
func heldDaemonCut(entry string) bool {
	return underJetStream(entry) || strings.HasPrefix(entry, "notifications.envoy.github_rate.")
}

// Each held grant against the grant it replaces: the held daemon grant against Daemon(), the held
// session grant against SessionPattern(), and HeldAPI of each static grant that holds a JetStream
// request, a daemon configured through explicit permissions (Daemon()'s rules and its project's
// consumer delete) and the measuring job's, the JetStream reader's and the step-down tool's among
// them. No held grant admits a JetStream request or an acknowledgement, judged by overlap and by
// literal subjects on the server's matcher, the held daemon grants publish no github_rate subject,
// the held session grant admits no reply inbox, every
// other rule the replaced grant holds stays, a held grant publishes nothing it did not, but
// HeldNoPublish when it keeps no publish, and HeldAPI leaves the grant it was given as it was, so
// the release render restores that exact custom grant. Row wildcard-allow: HeldAPI of a grant
// publishing > with the four protected denies keeps its > and its four denies and adds the denies
// of $JS.API.> and $JS.ACK.>.
func TestTheHeldGrantsHoldNoJetStreamRequest(t *testing.T) {
	t.Parallel()
	daemon := func(natsgrant.Permissions) natsgrant.Permissions { return natsgrant.HeldDaemon() }
	session := func(natsgrant.Permissions) natsgrant.Permissions { return natsgrant.HeldSession() }
	for _, row := range []struct {
		name  string
		given func() natsgrant.Permissions
		held  func(natsgrant.Permissions) natsgrant.Permissions
		// dropped is the entry of given's publish allow the held grant leaves out.
		dropped func(string) bool
		// exact is the whole held grant, where the row states it.
		exact *natsgrant.Permissions
	}{
		{"daemon", natsgrant.Daemon, daemon, heldDaemonCut, &natsgrant.Permissions{
			Publish: []string{natsgrant.HeldNoPublish}, Subscribe: natsgrant.Daemon().Subscribe,
		}},
		{"session", natsgrant.SessionPattern, session, func(entry string) bool { return entry == replyInboxes || entry == prefixedReplies }, &natsgrant.Permissions{
			Publish: []string{contracts.AgentStreamFramesSubject("*")}, Subscribe: natsgrant.SessionPattern().Subscribe,
		}},
		{"explicit-daemon", explicitDaemon, natsgrant.HeldAPI, heldDaemonCut, &natsgrant.Permissions{
			Publish: []string{natsgrant.HeldNoPublish}, PublishDeny: []string{jetStreamAPI, jetStreamAcks}, Subscribe: natsgrant.Daemon().Subscribe,
		}},
		{"measure", natsgrant.Measure, natsgrant.HeldAPI, underJetStream, nil},
		{"jsread", natsgrant.JSRead, natsgrant.HeldAPI, underJetStream, nil},
		{"stepdown", natsgrant.StepDown, natsgrant.HeldAPI, underJetStream, nil},
		{"wildcard-allow", wildcardAllow, natsgrant.HeldAPI, underJetStream, &natsgrant.Permissions{
			Publish:       []string{">"},
			PublishDeny:   []string{holdBarrier, mailboxBarrier, firstForm, secondForm, jetStreamAPI, jetStreamAcks},
			Subscribe:     []string{">"},
			SubscribeDeny: []string{"$SYS.>"},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			given := row.given()
			held := row.held(given)
			require.Equal(t, row.given(), given, "the held grant changed the grant it was given")
			if row.exact != nil {
				require.Equal(t, *row.exact, held)
			}
			space := jetStreamAPI
			if row.name == "session" {
				space = replyInboxes
			}
			require.True(t, admitsWithin(given, space) || admitsWithin(given, jetStreamAcks), "the replaced grant admits nothing the held grant cuts")

			_, open := natsgrant.OpenDirection(held)
			require.False(t, open, "the held grant has an open direction")
			for _, cut := range []string{jetStreamAPI, jetStreamAcks, replyInboxes} {
				if cut == replyInboxes && row.name != "session" {
					continue
				}
				require.False(t, admitsWithin(held, cut), "the held grant admits a subject within %s: allow %q, deny %q", cut, held.Publish, held.PublishDeny)
			}
			for _, probe := range jetStreamProbes {
				require.False(t, serverPublishes(held, probe), "the held grant publishes %s", probe)
			}
			if row.name == "session" {
				require.True(t, serverPublishes(given, "_INBOX.held.ses_a"))
				require.False(t, serverPublishes(held, "_INBOX.held.ses_a"), "the held session grant publishes a reply inbox")
				require.True(t, serverPublishes(given, "_INBOX_envoy.dispatch.held.session.ses_a.token"))
				require.False(t, serverPublishes(held, "_INBOX_envoy.dispatch.held.session.ses_a.token"), "the held session grant publishes a prefixed reply inbox")
			}

			for _, entry := range given.Publish {
				if !row.dropped(entry) {
					require.Contains(t, held.Publish, entry, "the held grant drops %s, which no hold cuts", entry)
				}
			}
			for _, entry := range held.Publish {
				require.True(t, entry == natsgrant.HeldNoPublish || slices.Contains(given.Publish, entry), "the held grant publishes %s, which the replaced grant does not", entry)
			}
			require.Subset(t, held.PublishDeny, given.PublishDeny, "the held grant drops a deny")
			require.Equal(t, given.Subscribe, held.Subscribe, "the held grant changes the subscribe allow")
			require.Equal(t, given.SubscribeDeny, held.SubscribeDeny, "the held grant changes the subscribe deny")
		})
	}
}
