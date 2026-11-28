package natsgrant_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// tableEntries are the held grant's publish entries for project's table, read from
// natsgrant.DaemonConsumers: each consumer's info; each consumer's create on its one filter, then
// each probe's create on its consumer's filter; each consumer's pull; and each consumer's
// acknowledgements.
func tableEntries(t *testing.T, project string) (info, creates, next, acks []string) {
	t.Helper()
	consumers, err := natsgrant.DaemonConsumers(project)
	require.NoError(t, err, project)
	var probes []string
	for _, consumer := range consumers {
		info = append(info, heldInfo+consumer.Name)
		creates = append(creates, heldCreate+consumer.Name+"."+consumer.Filter)
		if consumer.Probe != "" {
			probes = append(probes, heldCreate+consumer.Probe+"."+consumer.Filter)
		}
		next = append(next, heldNext+consumer.Name)
		acks = append(acks, heldAck+consumer.Name+".>")
	}
	return info, append(creates, probes...), next, acks
}

// notProjectKeys are values that are no project key (contracts.ProjectKeyPattern): a lower-case
// key, a wildcard, the token of no project, a dot or a space inside, nothing, and a key too short
// and one too long.
var notProjectKeys = []string{"priv", "*", ">", "_", "PRIV.X", "PRIV X", "", "P", "ABCDEFGHIJK"}

// The daemon's consumer table for PRIV is the seven rows of the plan of dispatch://INFRA-6180,
// written out, so the test reads the names and filters rather than the code that builds them. For
// every project key shape (PRIV, the shortest with a digit, the longest), each name is one subject
// token (SessionToken) named for its project, each filter is one subject with no space, a probe is
// named exactly for each consumer that reads Dispatch's events, and each private filter, and no
// public one, begins private.<P>. (contracts.PrivateSubject); a consumer split from an earlier one
// names a consumer before it. No two filters overlap, so each message is one consumer's to handle
// (Holds), and a message of another project's private form or merge-holds document is none's. A
// project that is no project key is refused, naming it.
func TestEveryDaemonConsumerHasOneFilterAndOneTokenName(t *testing.T) {
	priv, err := natsgrant.DaemonConsumers("PRIV")
	require.NoError(t, err)
	require.Equal(t, []natsgrant.DaemonConsumer{
		{Name: "legion-go-PRIV-dispatch", Filter: "notifications.dispatch.issue.>", Dispatch: true, Probe: "legion-go-PRIV-dispatch-probe"},
		{Name: "legion-go-PRIV-merge-holds", Filter: "notifications.dispatch.document.PRIV.merge-holds-md.>", Dispatch: true, Probe: "legion-go-PRIV-merge-holds-probe", SplitFrom: "legion-go-PRIV-dispatch"},
		{Name: "legion-go-PRIV-github", Filter: "notifications.github.>"},
		{Name: "legion-go-PRIV-wake", Filter: "notifications.legion.wake"},
		{Name: "legion-go-PRIV-private-dispatch", Filter: "private.PRIV.notifications.dispatch.issue.>", Dispatch: true, Private: true, Probe: "legion-go-PRIV-private-dispatch-probe"},
		{Name: "legion-go-PRIV-private-merge-holds", Filter: "private.PRIV.notifications.dispatch.document.PRIV.merge-holds-md.>", Dispatch: true, Private: true, Probe: "legion-go-PRIV-private-merge-holds-probe"},
		{Name: "legion-go-PRIV-private-wake", Filter: "private.PRIV.notifications.legion.wake", Private: true},
	}, priv)
	require.Equal(t, "merge-holds-md", natsgrant.MergeHoldsDocument)
	require.Equal(t, contracts.DeliveryDuplicateWindow, natsgrant.NotificationStreamMaxAge)

	for _, project := range []string{"PRIV", "A0", "ABCDEFGHIJ"} {
		consumers, err := natsgrant.DaemonConsumers(project)
		require.NoError(t, err, project)
		require.Len(t, consumers, 7, project)
		names := map[string]bool{}
		for _, consumer := range consumers {
			require.True(t, natsgrant.SessionToken(consumer.Name), "%s's consumer %q is not one subject token", project, consumer.Name)
			require.True(t, strings.HasPrefix(consumer.Name, "legion-go-"+project+"-"), "%s's consumer %q is not named for its project", project, consumer.Name)
			require.False(t, names[consumer.Name], "%s's table names %q twice", project, consumer.Name)
			require.NotEmpty(t, consumer.Filter, consumer.Name)
			require.False(t, strings.ContainsFunc(consumer.Filter, unicode.IsSpace), "%s's filter %q holds a space", consumer.Name, consumer.Filter)
			require.True(t, consumer.Holds(consumer.Filter), "%s does not hold its own filter", consumer.Name)
			require.Equal(t, consumer.Dispatch, consumer.Probe != "", "%s has a probe exactly when it reads Dispatch's events", consumer.Name)
			if consumer.Probe != "" {
				require.True(t, natsgrant.SessionToken(consumer.Probe), "%s's probe %q is not one subject token", consumer.Name, consumer.Probe)
				require.Equal(t, consumer.Name+"-probe", consumer.Probe)
				require.False(t, names[consumer.Probe], "%s's table names %q twice", project, consumer.Probe)
				names[consumer.Probe] = true
			}
			require.Equal(t, consumer.Private, strings.HasPrefix(consumer.Filter, contracts.PrivateSubject(project, "")),
				"%s's filter %q begins %q exactly when it is private", consumer.Name, consumer.Filter, contracts.PrivateSubject(project, ""))
			if !consumer.Private {
				require.True(t, strings.HasPrefix(consumer.Filter, "notifications."), "%s's public filter %q", consumer.Name, consumer.Filter)
			}
			if consumer.SplitFrom != "" {
				require.True(t, names[consumer.SplitFrom], "%s splits from %q, which no consumer before it is", consumer.Name, consumer.SplitFrom)
			}
			names[consumer.Name] = true
		}
		for i, a := range consumers {
			for _, b := range consumers[i+1:] {
				require.False(t, natsserver.SubjectsCollide(a.Filter, b.Filter), "%s's filter %q overlaps %s's %q", a.Name, a.Filter, b.Name, b.Filter)
			}
		}
	}

	for subject, holder := range map[string]string{
		"notifications.dispatch.issue.PRIV-1.updated":                              "legion-go-PRIV-dispatch",
		"notifications.dispatch.issue.OTHER-1.updated":                             "legion-go-PRIV-dispatch",
		"notifications.dispatch.issue.PRIV.>":                                      "legion-go-PRIV-dispatch",
		"notifications.dispatch.document.PRIV.merge-holds-md.updated":              "legion-go-PRIV-merge-holds",
		"notifications.github.o.r.push":                                            "legion-go-PRIV-github",
		"notifications.legion.wake":                                                "legion-go-PRIV-wake",
		"private.PRIV.notifications.dispatch.issue.PRIV-1.updated":                 "legion-go-PRIV-private-dispatch",
		"private.PRIV.notifications.dispatch.document.PRIV.merge-holds-md.updated": "legion-go-PRIV-private-merge-holds",
		"private.PRIV.notifications.legion.wake":                                   "legion-go-PRIV-private-wake",
		"notifications.dispatch.document.OTHER.merge-holds-md.updated":             "",
		"notifications.dispatch.document.PRIV.design-md.updated":                   "",
		"notifications.dispatch.>":                                                 "",
		"private.OTHER.notifications.dispatch.issue.OTHER-1.updated":               "",
		"private.PRIV.notifications.github.o.r.push":                               "",
	} {
		var holders []string
		for _, consumer := range priv {
			if consumer.Holds(subject) {
				holders = append(holders, consumer.Name)
			}
		}
		if holder == "" {
			require.Empty(t, holders, "a consumer of PRIV's table holds %s", subject)
			continue
		}
		require.Equal(t, []string{holder}, holders, "the consumers of PRIV's table that hold %s", subject)
	}

	for _, project := range notProjectKeys {
		consumers, err := natsgrant.DaemonConsumers(project)
		require.ErrorContains(t, err, "project "+strconv.Quote(project), "project %q", project)
		require.Nil(t, consumers, "project %q", project)
	}
}

// Each public consumer of the daemon's table whose family INFRA-6179 gives a private form - every
// one but GitHub's - has one private consumer whose filter is the private form of its filter in the
// project (contracts.PrivateSubject), named as it is with private- before its kind, and reading
// Dispatch's events exactly when it does. GitHub's consumer has none, and no private consumer is
// the twin of no public one.
func TestEachPublicDaemonConsumerHasItsPrivateTwin(t *testing.T) {
	for _, project := range []string{"PRIV", "A0", "ABCDEFGHIJ"} {
		consumers, err := natsgrant.DaemonConsumers(project)
		require.NoError(t, err, project)
		var public, private []natsgrant.DaemonConsumer
		for _, consumer := range consumers {
			if consumer.Private {
				private = append(private, consumer)
			} else {
				public = append(public, consumer)
			}
		}
		require.Len(t, public, 4, project)
		require.Len(t, private, 3, project)
		twinned := map[string]bool{}
		for _, consumer := range public {
			var twins []natsgrant.DaemonConsumer
			for _, other := range private {
				if other.Filter == contracts.PrivateSubject(project, consumer.Filter) {
					twins = append(twins, other)
				}
			}
			if consumer.Filter == "notifications.github.>" {
				require.Empty(t, twins, "%s: GitHub's events have no private form", consumer.Name)
				continue
			}
			require.Len(t, twins, 1, "the private twins of %s", consumer.Name)
			twin := twins[0]
			require.Equal(t, strings.Replace(consumer.Name, "legion-go-"+project+"-", "legion-go-"+project+"-private-", 1), twin.Name)
			require.Equal(t, consumer.Dispatch, twin.Dispatch, "%s and its twin %s", consumer.Name, twin.Name)
			twinned[twin.Name] = true
		}
		for _, consumer := range private {
			require.True(t, twinned[consumer.Name], "%s is the private twin of no public consumer", consumer.Name)
		}
	}
}

// A daemon's reply prefix is "_INBOX." and its account as one subject token, each byte outside
// [A-Za-z0-9-] written '_' and two lower-case hex digits, '_' itself included: a Kubernetes
// service account, a Google address, an underscore, a dot, a space and a non-ASCII byte. Each
// prefix is one nats.go takes (nats.CustomInboxPrefix), its token after "_INBOX." is one subject
// token holding '_', nats.go's own inbox is not under it, and the held grant and the * daemon's
// answer subscribe it. Two accounts never give one prefix: no two rows do, and nor do the pairs the
// rule before the escape (each byte outside [A-Za-z0-9_-] written '_') merged, which the control
// shows it merged.
func TestInboxPrefixIsOneTokenOfTheAccount(t *testing.T) {
	prefixes := map[string]string{}
	for account, want := range map[string]string{
		"system:serviceaccount:legion-priv:legion-daemon": "_INBOX.system_3aserviceaccount_3alegion-priv_3alegion-daemon",
		"daemon@example.iam.gserviceaccount.com":          "_INBOX.daemon_40example_2eiam_2egserviceaccount_2ecom",
		"a_b":                                             "_INBOX.a_5fb",
		"a.b":                                             "_INBOX.a_2eb",
		"a b":                                             "_INBOX.a_20b",
		"é":                                               "_INBOX._c3_a9",
	} {
		got := natsgrant.InboxPrefix(account)
		require.Equal(t, want, got, "InboxPrefix(%q)", account)
		name, found := strings.CutPrefix(got, "_INBOX.")
		require.True(t, found, "InboxPrefix(%q) = %q", account, got)
		require.True(t, natsgrant.SessionToken(name), "InboxPrefix(%q) = %q is one subject token after _INBOX.", account, got)
		require.Contains(t, name, "_", "InboxPrefix(%q)", account)
		options := natsgo.GetDefaultOptions()
		require.NoError(t, natsgo.CustomInboxPrefix(got)(&options), "nats.go takes InboxPrefix(%q)", account)
		require.False(t, natsserver.SubjectMatchesFilter(natsgo.NewInbox(), got+".>"), "nats.go's own inbox is under InboxPrefix(%q)", account)
		held, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, account)
		require.NoError(t, err, account)
		require.Contains(t, held.Subscribe, want+".>", "the held grant subscribes the prefix the daemon uses")
		require.Contains(t, natsgrant.DaemonAnswer(account).Subscribe, want+".>", "the * daemon's answer subscribes the prefix the daemon uses")
		other, twice := prefixes[got]
		require.False(t, twice, "%q and %q give one prefix %q", other, account, got)
		prefixes[got] = account
	}
	// The control is the rule before the escape, not the function under test: each pair must be
	// one that rule merged before its distinct prefixes here say anything.
	before := func(account string) string {
		out := []byte("_INBOX.")
		for i := range len(account) {
			c := account[i]
			if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '-' {
				out = append(out, c)
			} else {
				out = append(out, '_')
			}
		}
		return string(out)
	}
	for _, pair := range [][2]string{{"a.b@x.com", "a_b@x.com"}, {"a.b", "a_b"}, {"daemon@example.com", "daemon_example_com"}} {
		require.Equal(t, before(pair[0]), before(pair[1]), "the rule before the escape merges %q and %q", pair[0], pair[1])
		require.NotEqual(t, natsgrant.InboxPrefix(pair[0]), natsgrant.InboxPrefix(pair[1]), "accounts %q and %q share replies", pair[0], pair[1])
	}
}

// Each kind of entry WithinProjects meets beside the reply inboxes: held to the table's consumers
// and to private.PRIV. (#4161's TestWithinProjectsRewritesOrRefusesEachEntryKind, re-aimed),
// dropped, or refused naming the entry. A refusal is the whole answer, never a grant with the
// entry left out. Refused: a KV bucket's call, a stored-message read of another stream and a
// direct get of any, a consumer create that names no filter (CONSUMER.DURABLE.CREATE among them),
// notifications.>, an entry that reaches the private subjects of more than one project, a deny
// entry, and every entry the held grant does not hold, a family of the public lanes or one
// project's private form among them. The reply inboxes keep each direction from coming out empty,
// which is refused on its own (TestWithinProjectsRefusesAGrantHeldToNothingInADirection).
func TestWithinProjectsRefusesWhatItCannotHold(t *testing.T) {
	info, creates, next, acks := tableEntries(t, "PRIV")
	const lane = "notifications.envoy.exceptions.notifications.role.>"
	for _, row := range []struct {
		entry   string
		want    []string // nil with refused empty: dropped
		refused string   // a word the refusal holds beside the entry
	}{
		{entry: "_INBOX.>", want: []string{heldInbox}},
		{entry: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"},
		{entry: "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"},
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>", want: creates},
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*.>", want: creates},
		{entry: "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>", want: info},
		{entry: "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*", want: info},
		{entry: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>", want: next},
		{entry: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*", want: next},
		{entry: "$JS.ACK.ENVOY_NOTIFICATIONS.>", want: acks},
		{entry: "$JS.ACK.ENVOY_NOTIFICATIONS.*.>", want: acks},
		{entry: lane, want: []string{lane, "private.PRIV." + lane}},
		{entry: lane + " example-queue", want: []string{lane + " example-queue", "private.PRIV." + lane + " example-queue"}},
		// The stored-message reads of any other stream, and direct gets of any stream.
		{entry: "$JS.API.STREAM.MSG.GET.OTHER", refused: "stored message"},
		{entry: "$JS.API.DIRECT.GET.ENVOY_NOTIFICATIONS.>", refused: "stored message"},
		{entry: "$JS.API.DIRECT.GET.ENVOY_NOTIFICATIONS", refused: "stored message"},
		{entry: "$JS.API.DIRECT.GET.OTHER.>", refused: "stored message"},
		// A consumer create whose subject cannot name a filter.
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*", refused: "no filter"},
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-PRIV-dispatch", refused: "no filter"},
		{entry: "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.legion-go-PRIV-dispatch", refused: "no filter"},
		{entry: "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.>", refused: "no filter"},
		// A KV bucket's calls, the private projects bucket's among them.
		{entry: "$KV.envoy_private_projects.>", refused: "KV bucket"},
		{entry: "$KV.envoy_roles.>", refused: "KV bucket"},
		{entry: "$JS.API.STREAM.INFO.KV_envoy_private_projects", refused: "KV bucket"},
		{entry: "$JS.API.STREAM.MSG.GET.KV_envoy_roles", refused: "KV bucket"},
		{entry: "$JS.API.DIRECT.GET.KV_envoy_roles.>", refused: "KV bucket"},
		{entry: "$JS.API.CONSUMER.CREATE.KV_envoy_roles.>", refused: "KV bucket"},
		{entry: "$JS.API.CONSUMER.DELETE.KV_envoy_roles.>", refused: "KV bucket"},
		{entry: "$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_roles.watcher", refused: "KV bucket"},
		{entry: "$JS.API.STREAM.MSG.DELETE.KV_envoy_roles", refused: "KV bucket"},
		{entry: "$JS.FC.KV_envoy_roles.>", refused: "KV bucket"},
		{entry: "$JS.ACK.KV_envoy_roles.>", refused: "KV bucket"},
		// Every project's notifications at once.
		{entry: "notifications.>", refused: "every project"},
		{entry: "notifications.> example-queue", refused: "every project"},
		// The private subjects of more than one project.
		{entry: "private.>", refused: "more than one project"},
		{entry: "private.*.notifications.>", refused: "more than one project"},
		{entry: "private.*." + lane, refused: "more than one project"},
		{entry: "private.>.notifications.>", refused: "more than one project"},
		{entry: "*.>", refused: "more than one project"},
		{entry: "*.*.notifications.>", refused: "more than one project"},
		{entry: ">", refused: "more than one project"},
		// Everything else is refused rather than passed through: an entry this function does not
		// know how to hold to projects is one it cannot vouch for.
		{entry: "private.PRIV.notifications.>", refused: "cannot be held"},
		{entry: "private.OTHER.notifications.dispatch.issue.>", refused: "cannot be held"},
		{entry: "notifications.dispatch.issue.>", refused: "cannot be held"},
		{entry: "notifications.dispatch.>", refused: "cannot be held"},
		{entry: "notifications.github.>", refused: "cannot be held"},
		{entry: "notifications.legion.>", refused: "cannot be held"},
		{entry: "notifications.agent.>", refused: "cannot be held"},
		{entry: "notifications.role.>", refused: "cannot be held"},
		{entry: "_INBOX.abc.>", refused: "cannot be held"},
		{entry: "$JS.API.INFO", refused: "cannot be held"},
		{entry: "$JS.API.STREAM.INFO.OTHER", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-listener-example-host-a", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-PRIV-dispatch.notifications.dispatch.issue.>", refused: "cannot be held"},
		{entry: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*.private.>", refused: "cannot be held"},
		{entry: "$JS.ACK.ENVOY_NOTIFICATIONS.delivery-events.>", refused: "cannot be held"},
		{entry: "$SYS.REQ.USER.AUTH", refused: "cannot be held"},
		{entry: "", refused: "cannot be held"},
	} {
		for _, direction := range []string{"publish", "subscribe"} {
			grant := natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{"_INBOX.>"}}
			if direction == "publish" {
				grant.Publish = append(grant.Publish, row.entry)
			} else {
				grant.Subscribe = append(grant.Subscribe, row.entry)
			}
			got, err := natsgrant.WithinProjects(grant, []string{"PRIV"}, heldAccount)
			name := direction + " " + strconv.Quote(row.entry)
			if row.refused != "" {
				require.ErrorContains(t, err, strconv.Quote(row.entry), name)
				require.ErrorContains(t, err, row.refused, name)
				require.Equal(t, natsgrant.Permissions{}, got, name)
				continue
			}
			require.NoError(t, err, name)
			held, other := got.Publish, got.Subscribe
			if direction == "subscribe" {
				held, other = got.Subscribe, got.Publish
			}
			require.Equal(t, []string{heldInbox}, other, name)
			// A dropped entry (want nil) leaves the reply prefix alone.
			require.Equal(t, slices.Compact(slices.Concat([]string{heldInbox}, row.want)), held, name)
		}
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"a publish deny":   {Publish: natsgrant.Daemon().Publish, Subscribe: natsgrant.Daemon().Subscribe, PublishDeny: []string{"notifications.dispatch.>"}},
		"a subscribe deny": {Publish: natsgrant.Daemon().Publish, Subscribe: natsgrant.Daemon().Subscribe, SubscribeDeny: []string{"private.OTHER.>"}},
	} {
		deny := slices.Concat(grant.PublishDeny, grant.SubscribeDeny)[0]
		got, err := natsgrant.WithinProjects(grant, []string{"PRIV"}, heldAccount)
		require.ErrorContains(t, err, strconv.Quote(deny), name)
		require.ErrorContains(t, err, "deny", name)
		require.Equal(t, natsgrant.Permissions{}, got, name)
	}
}

// The held grant needs the account that names its reply prefix, and names project keys only:
// an empty account, or a project that is no key, would widen a subject the grant names, so each is
// refused, naming the value.
func TestWithinProjectsRefusesAScopeItCannotName(t *testing.T) {
	got, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, "")
	require.ErrorContains(t, err, "account")
	require.Equal(t, natsgrant.Permissions{}, got)

	for _, project := range notProjectKeys {
		got, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV", project}, heldAccount)
		require.ErrorContains(t, err, "project "+strconv.Quote(project), "project %q", project)
		require.Equal(t, natsgrant.Permissions{}, got, "project %q", project)
	}
}

// The order of the projects and a repeat among them change nothing: the held grant names each
// project's entries once, in the projects' sorted order.
func TestWithinProjectsReadsProjectsAsASet(t *testing.T) {
	want, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"OTHER", "PRIV"}, heldAccount)
	require.NoError(t, err)
	got, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV", "OTHER", "PRIV"}, heldAccount)
	require.NoError(t, err)
	require.Equal(t, want, got)

	otherInfo, otherCreates, otherNext, otherAcks := tableEntries(t, "OTHER")
	privInfo, privCreates, privNext, privAcks := tableEntries(t, "PRIV")
	split := func(creates []string) (consumers, probes []string) { return creates[:7], creates[7:] }
	otherConsumers, otherProbes := split(otherCreates)
	privConsumers, privProbes := split(privCreates)
	require.Equal(t, natsgrant.Permissions{
		Publish: slices.Concat(otherInfo, privInfo, otherConsumers, privConsumers, otherProbes, privProbes, otherNext, privNext, otherAcks, privAcks),
		Subscribe: []string{
			"notifications.envoy.exceptions.notifications.role.>",
			"private.OTHER.notifications.envoy.exceptions.notifications.role.>",
			"private.PRIV.notifications.envoy.exceptions.notifications.role.>",
			heldInbox,
		},
	}, got)
}

// With no project the daemon's grant keeps no publish entry. nats-server holds a user to nothing in
// a direction whose allow list is empty, so WithinProjects refuses it naming the direction rather
// than answer a grant that may publish to every subject. A direction whose every entry is dropped,
// or that held no entry to begin with, is refused the same way.
func TestWithinProjectsRefusesAGrantHeldToNothingInADirection(t *testing.T) {
	for name, row := range map[string]struct {
		grant     natsgrant.Permissions
		projects  []string
		direction string
	}{
		"Daemon() of no project": {grant: natsgrant.Daemon(), direction: "publish"},
		"every publish entry dropped": {
			grant: natsgrant.Permissions{
				Publish:   []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"},
				Subscribe: []string{"_INBOX.>"},
			},
			projects:  []string{"PRIV"},
			direction: "publish",
		},
		"no subscribe entry": {grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}}, projects: []string{"PRIV"}, direction: "subscribe"},
	} {
		got, err := natsgrant.WithinProjects(row.grant, row.projects, heldAccount)
		require.ErrorContains(t, err, "no "+row.direction+" entry", name)
		require.Equal(t, natsgrant.Permissions{}, got, name)
	}
}

// Holding a grant to projects changes no other holder's: the grant handed in keeps every entry, and
// the daemon's static grant is still, element for element, what the hub rendered before this
// package (the merge-base fixture), so a hub that renders the daemon's static user keeps it byte
// for byte.
func TestWithinProjectsLeavesTheGrantItNarrows(t *testing.T) {
	grant := natsgrant.Daemon()
	before := natsgrant.Permissions{Publish: slices.Clone(grant.Publish), Subscribe: slices.Clone(grant.Subscribe)}
	_, err := natsgrant.WithinProjects(grant, []string{"PRIV"}, heldAccount)
	require.NoError(t, err)
	require.Equal(t, before, grant)

	var base mergeBase
	readJSON(t, "testdata/merge-base-grants.json", &base)
	requireSet(t, base.Daemon, natsgrant.Daemon(), "Daemon() after WithinProjects")
}
