package natsgrant_test

import (
	"fmt"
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
	consumers := daemonTable(t, project)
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

// The table lists seven durables, each with a distinct filter and a one-token name.
// Each Dispatch consumer has one probe. A private filter names only its own project, and the
// private project update consumer that project's own update alone. The one row that starts after
// another consumer names a Dispatch consumer of the same table.
// The table rejects invalid project keys and names them in the error.
func TestEveryDaemonConsumerHasOneFilterAndOneTokenName(t *testing.T) {
	priv := daemonTable(t, "PRIV")
	require.Equal(t, []natsgrant.DaemonConsumer{
		{Name: "legion-go-PRIV-dispatch", Filter: "notifications.dispatch.issue.>", Dispatch: true, Probe: "legion-go-PRIV-dispatch-probe"},
		{Name: "legion-go-PRIV-project", Filter: "notifications.dispatch.project.*.project.updated", Dispatch: true, Probe: "legion-go-PRIV-project-probe", StartsAfter: "legion-go-PRIV-dispatch"},
		{Name: "legion-go-PRIV-github", Filter: "notifications.github.>"},
		{Name: "legion-go-PRIV-wake", Filter: "notifications.legion.wake"},
		{Name: "legion-go-PRIV-private-dispatch", Filter: "private.PRIV.notifications.dispatch.issue.>", Dispatch: true, Private: true, Probe: "legion-go-PRIV-private-dispatch-probe"},
		{Name: "legion-go-PRIV-private-project", Filter: "private.PRIV.notifications.dispatch.project.PRIV.project.updated", Dispatch: true, Private: true, Probe: "legion-go-PRIV-private-project-probe"},
		{Name: "legion-go-PRIV-private-wake", Filter: "private.PRIV.notifications.legion.wake", Private: true},
	}, priv)
	require.Equal(t, contracts.DeliveryDuplicateWindow, natsgrant.NotificationStreamMaxAge)

	for _, project := range []string{"PRIV", "A0", "ABCDEFGHIJ"} {
		consumers := daemonTable(t, project)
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
			if consumer.StartsAfter != "" {
				at := slices.IndexFunc(consumers, func(other natsgrant.DaemonConsumer) bool { return other.Name == consumer.StartsAfter })
				require.GreaterOrEqual(t, at, 0, "%s starts after %s, which the table does not hold", consumer.Name, consumer.StartsAfter)
				require.True(t, consumers[at].Dispatch && consumer.Dispatch && !consumer.Private, "%s starts after %s: both public Dispatch consumers", consumer.Name, consumer.StartsAfter)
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
		"notifications.dispatch.issue.PRIV-1.updated":                         "legion-go-PRIV-dispatch",
		"notifications.dispatch.issue.OTHER-1.updated":                        "legion-go-PRIV-dispatch",
		"notifications.dispatch.issue.PRIV.>":                                 "legion-go-PRIV-dispatch",
		"notifications.github.o.r.push":                                       "legion-go-PRIV-github",
		"notifications.legion.wake":                                           "legion-go-PRIV-wake",
		"private.PRIV.notifications.dispatch.issue.PRIV-1.updated":            "legion-go-PRIV-private-dispatch",
		"private.PRIV.notifications.dispatch.document.PRIV.design-md.updated": "",
		"private.PRIV.notifications.legion.wake":                              "legion-go-PRIV-private-wake",
		"notifications.dispatch.project.PRIV.project.updated":                 "legion-go-PRIV-project",
		"notifications.dispatch.project.OTHER.project.updated":                "legion-go-PRIV-project",
		"private.PRIV.notifications.dispatch.project.PRIV.project.updated":    "legion-go-PRIV-private-project",
		"private.PRIV.notifications.dispatch.project.OTHER.project.updated":   "",
		"private.OTHER.notifications.dispatch.project.OTHER.project.updated":  "",
		"notifications.dispatch.project.PRIV.settings.repo_project.updated":   "",
		"notifications.dispatch.document.PRIV.design-md.updated":              "",
		"notifications.dispatch.>":                                            "",
		"private.OTHER.notifications.dispatch.issue.OTHER-1.updated":          "",
		"private.PRIV.notifications.github.o.r.push":                          "",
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

// Each public consumer of the daemon's table whose family has a private form - every
// one but GitHub's - has one private consumer whose filter is the private form of its filter in the
// project (contracts.PrivateSubject), a wildcard in a project's place narrowed to the project
// itself (a project reads its own update in the private form, never another's), named as it is
// with private- before its kind, and reading Dispatch's events exactly when it does. GitHub's
// consumer has none, and no private consumer is the twin of no public one.
func TestEachPublicDaemonConsumerHasItsPrivateTwin(t *testing.T) {
	for _, project := range []string{"PRIV", "A0", "ABCDEFGHIJ"} {
		consumers := daemonTable(t, project)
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
			own := strings.Replace(consumer.Filter, "notifications.dispatch.project.*.", "notifications.dispatch.project."+project+".", 1)
			var twins []natsgrant.DaemonConsumer
			for _, other := range private {
				if other.Filter == contracts.PrivateSubject(project, own) {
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
// token holding '_', nats.go's own inbox is not under it, and the held grant subscribes it. Two
// accounts never give one prefix: no two rows do, and nor do the pairs the rule before the escape
// (each byte outside [A-Za-z0-9_-] written '_') merged, which the control shows it merged.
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

// WithinProjects narrows entries to the table's consumers and the allowed projects' private subjects.
// It drops unneeded calls and rejects an input grant if it cannot safely narrow an entry.
// It names the offending entry in the refusal.
// The test includes an inbox entry so that an empty permission direction does not cause a separate refusal.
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
			deletes := []string{heldDelete + "legion-go-PRIV-dispatch-server"}
			wantPublish, wantSubscribe := []string{heldInbox}, []string{heldInbox}
			if direction == "publish" {
				wantPublish = slices.Compact(slices.Concat(wantPublish, row.want))
			} else {
				wantSubscribe = slices.Compact(slices.Concat(wantSubscribe, row.want))
			}
			require.Equal(t, slices.Concat(wantPublish, deletes), got.Publish, name)
			require.Equal(t, wantSubscribe, got.Subscribe, name)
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
// refused, naming the value. The empty account is refused first, before a project that is no key,
// a deny entry and an _INBOX.> the grant holds: a held grant builds nothing without it.
func TestWithinProjectsRefusesAScopeItCannotName(t *testing.T) {
	got, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, "")
	require.ErrorContains(t, err, "account")
	require.Equal(t, natsgrant.Permissions{}, got)

	faulty := natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.>"}}
	got, err = natsgrant.WithinProjects(faulty, []string{"priv"}, "")
	require.EqualError(t, err, "natsgrant: the held grant's account is empty, and the account names its reply prefix (InboxPrefix)")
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
	otherConsumers, otherProbes := otherCreates[:len(otherInfo)], otherCreates[len(otherInfo):]
	privConsumers, privProbes := privCreates[:len(privInfo)], privCreates[len(privInfo):]
	require.Equal(t, natsgrant.Permissions{
		Publish: slices.Concat(otherInfo, privInfo, otherConsumers, privConsumers, otherProbes, privProbes, otherNext, privNext, otherAcks, privAcks, []string{
			heldDelete + "legion-go-OTHER-dispatch-server",
			heldDelete + "legion-go-PRIV-dispatch-server",
		}),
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

// daemonOfProject is natsgrant.DaemonOfProject(project), which must take the key.
func daemonOfProject(t *testing.T, project string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.DaemonOfProject(project)
	require.NoError(t, err, "DaemonOfProject(%q)", project)
	return grant
}

// consumerReachFaults is each entry of grant, in either direction, that can reach every consumer
// of a stream or reads a stream: a $JS.API.CONSUMER. or $JS.ACK. subject with a wildcard in the
// consumer's place or before it, a subject that can reach a $JS.API.STREAM. call (nats-server's
// SubjectsCollide), which reads a stream, and one that can reach a $JS.API.DIRECT.GET., which reads
// a stored message.
func consumerReachFaults(grant natsgrant.Permissions) []string {
	wildcard := func(token string) bool { return token == "*" || token == ">" }
	var faults []string
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		subject, _, _ := strings.Cut(entry, " ")
		tokens := strings.Split(subject, ".")
		// place is the index of the token that names the consumer: $JS.ACK.<stream>.<consumer>.…,
		// $JS.API.CONSUMER.<verb>.<stream>.<consumer>…, and one token later after a verb of two
		// tokens (MSG.NEXT, DURABLE.CREATE).
		place := -1
		switch {
		case strings.HasPrefix(subject, "$JS.ACK."):
			place = 3
		case strings.HasPrefix(subject, "$JS.API.CONSUMER."):
			place = 5
			if len(tokens) > 3 && (tokens[3] == "MSG" || tokens[3] == "DURABLE") {
				place = 6
			}
		}
		if place >= 0 && slices.ContainsFunc(tokens[:min(place+1, len(tokens))], wildcard) {
			faults = append(faults, fmt.Sprintf("%q holds a wildcard in a consumer's place", entry))
		}
		if natsserver.SubjectsCollide(subject, "$JS.API.STREAM.>") {
			faults = append(faults, fmt.Sprintf("%q reads a stream", entry))
		}
		if natsserver.SubjectsCollide(subject, "$JS.API.DIRECT.GET.>") {
			faults = append(faults, fmt.Sprintf("%q reads a stored message", entry))
		}
	}
	return faults
}

// The grant a hub renders for ACME's daemon, DaemonOfProject("ACME"):
//
//   - (a) its publish list is, in this order, the info of each consumer of ACME's table, the create
//     of each on its one filter and then of each probe on its consumer's filter, the pull of each,
//     the acknowledgements of each, and the delete of ACME's earlier name; it subscribes the public
//     exception lane and _INBOX.>, and denies nothing;
//   - (b) that publish list is the held grant's for ACME (WithinProjects of Daemon()), whatever the
//     account;
//   - (b2) it holds no create whose subject names no filter, the legacy create that takes the
//     consumer's name from the body (nats-server 2.15.1 jetstream_api.go:5106-5109), and no
//     CONSUMER.DURABLE.CREATE;
//   - (c) no entry of either direction has a wildcard in a consumer's place of a $JS.API.CONSUMER.
//     or $JS.ACK. subject, none can reach a $JS.API.STREAM. call, which reads a stream, and none a
//     $JS.API.DIRECT.GET., which reads a stored message;
//   - (d) a value that is no project key is refused, with no grant.
//
// The control of (c) is Daemon(), every publish entry of which (c) names.
func TestTheDaemonGrantNamesItsProjectsConsumersAlone(t *testing.T) {
	grant := daemonOfProject(t, "ACME")

	t.Run("(a) it names ACME's table, its probes and its earlier name, the public exception lane and _INBOX.>", func(t *testing.T) {
		require.Equal(t, natsgrant.Permissions{
			Publish: []string{
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-project",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-github",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-private-dispatch",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-private-project",
				"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch.notifications.dispatch.issue.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-project.notifications.dispatch.project.*.project.updated",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-github.notifications.github.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake.notifications.legion.wake",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-dispatch.private.ACME.notifications.dispatch.issue.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-project.private.ACME.notifications.dispatch.project.ACME.project.updated",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake.private.ACME.notifications.legion.wake",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch-probe.notifications.dispatch.issue.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-project-probe.notifications.dispatch.project.*.project.updated",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-dispatch-probe.private.ACME.notifications.dispatch.issue.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-project-probe.private.ACME.notifications.dispatch.project.ACME.project.updated",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-project",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-github",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-private-dispatch",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-private-project",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-project.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-github.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-wake.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-private-dispatch.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-private-project.>",
				"$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake.>",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-dispatch-server",
			},
			Subscribe: []string{
				"notifications.envoy.exceptions.notifications.role.>",
				"_INBOX.>",
			},
		}, grant)
	})

	t.Run("(b) its publish list is the held grant's for ACME, whatever the account", func(t *testing.T) {
		for _, account := range []string{heldAccount, "daemon@example.iam.gserviceaccount.com"} {
			held, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"ACME"}, account)
			require.NoError(t, err, account)
			require.Equal(t, held.Publish, grant.Publish, "the held grant's publish list for %s", account)
		}
	})

	t.Run("(b2) it holds no create whose subject names no filter", func(t *testing.T) {
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			rest, create := strings.CutPrefix(entry, heldCreate)
			require.False(t, create && !strings.Contains(rest, "."), "%q is the create that takes the consumer's name from the body", entry)
			require.NotContains(t, entry, "CONSUMER.DURABLE.CREATE")
		}
		for _, consumer := range daemonTable(t, "ACME") {
			for _, name := range []string{consumer.Name, consumer.Probe} {
				if name == "" {
					continue
				}
				for _, subject := range []string{heldCreate + name, "$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS." + name} {
					require.False(t, publishes(grant, subject), "the grant publishes %s", subject)
				}
			}
		}
	})

	t.Run("(c) no entry reaches every consumer or reads a stream", func(t *testing.T) {
		require.Empty(t, consumerReachFaults(grant))
	})

	t.Run("control: Daemon()'s every publish entry reaches every consumer or reads the stream", func(t *testing.T) {
		require.Equal(t, []string{
			`"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS" reads a stream`,
			`"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS" reads a stream`,
			`"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>" holds a wildcard in a consumer's place`,
			`"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>" holds a wildcard in a consumer's place`,
			`"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>" holds a wildcard in a consumer's place`,
			`"$JS.ACK.ENVOY_NOTIFICATIONS.>" holds a wildcard in a consumer's place`,
		}, consumerReachFaults(natsgrant.Daemon()))
	})

	t.Run("(d) a value that is no project key is refused", func(t *testing.T) {
		for _, project := range []string{"", "acme", "A", "ACME.X", "AC*", ">", "ABCDEFGHIJK", "ACME "} {
			got, err := natsgrant.DaemonOfProject(project)
			require.ErrorContains(t, err, "project "+strconv.Quote(project), "project %q", project)
			require.Equal(t, natsgrant.Permissions{}, got, "project %q", project)
		}
	})
}
