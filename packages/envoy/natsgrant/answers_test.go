package natsgrant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// heldAccount is the account a held daemon's token names in these tests: a Kubernetes service
// account, as the daemon's projected token names it.
const heldAccount = "system:serviceaccount:legion-priv:legion-daemon"

// heldInbox is heldAccount's reply prefix (natsgrant.InboxPrefix) and every reply under it, which
// the held grant subscribes in place of _INBOX.>.
const heldInbox = "_INBOX.system_3aserviceaccount_3alegion-priv_3alegion-daemon.>"

// heldGrant is natsgrant.Daemon() held to projects for heldAccount, which WithinProjects must take.
func heldGrant(t *testing.T, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), projects, heldAccount)
	require.NoError(t, err, "WithinProjects(Daemon(), %v, %q)", projects, heldAccount)
	return grant
}

// privateSubjects is every subject in the private form, of every project.
const privateSubjects = "private.>"

// The JetStream API calls of a held daemon on the notification stream, each before the name of the
// consumer it names.
const (
	heldInfo   = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS."
	heldCreate = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."
	heldNext   = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."
	heldDelete = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."
	heldAck    = "$JS.ACK.ENVOY_NOTIFICATIONS."
)

// heldFaults is each fault of grant, a daemon's grant held to projects, against what such a grant
// may hold: an entry, or the filter a consumer create names (its subject after the stream and the
// consumer's name), that can reach a subject in the private form (nats-server's SubjectsCollide
// with private.>) without beginning private.<P>. of one of projects; a project of projects whose
// private subjects no entry names; a deny entry, since a held grant reaches only what its allow
// entries name; a consumer call whose consumer's place holds a wildcard, or a create that names no
// filter; a create whose filter is in the private form of a project and whose consumer is not named
// for that project (legion-go-<P>-), or whose filter reads in that form a project's update that is
// not the project's own (private.<P>.notifications.dispatch.project.<Q>. with Q not P, a wildcard
// included); a stream call on the notification stream (STREAM.INFO, STREAM.MSG.GET, DIRECT.GET);
// and a subscribe that admits another client's replies under _INBOX.
func heldFaults(t *testing.T, grant natsgrant.Permissions, projects ...string) []string {
	t.Helper()
	var faults []string
	named := map[string]bool{}
	// private records the fault of subject, entry's subject or the filter it names, when it can
	// reach a private subject that is not of one of projects.
	private := func(entry, subject string) {
		if !natsserver.SubjectsCollide(subject, privateSubjects) {
			return
		}
		for _, project := range projects {
			if strings.HasPrefix(subject, "private."+project+".") {
				named[project] = true
				return
			}
		}
		faults = append(faults, fmt.Sprintf("%q reaches a private subject of no project of %v", entry, projects))
	}
	for _, entry := range slices.Concat(grant.PublishDeny, grant.SubscribeDeny) {
		faults = append(faults, fmt.Sprintf("%q is a deny entry", entry))
	}
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		fields := strings.Fields(entry)
		require.NotEmpty(t, fields, "the grant holds a blank entry")
		subject := fields[0]
		private(entry, subject)
		consumer := ""
		switch {
		case strings.HasPrefix(subject, heldCreate):
			name, filter, found := strings.Cut(strings.TrimPrefix(subject, heldCreate), ".")
			if !found {
				faults = append(faults, fmt.Sprintf("%q creates a consumer with no filter", entry))
			}
			private(entry, filter)
			if owner, public, inPrivate := strings.Cut(strings.TrimPrefix(filter, "private."), "."); strings.HasPrefix(filter, "private.") && inPrivate {
				if !strings.HasPrefix(name, "legion-go-"+owner+"-") {
					faults = append(faults, fmt.Sprintf("%q creates a consumer not named for %s on %s's private subjects", entry, owner, owner))
				}
				if of, update := strings.CutPrefix(public, "notifications.dispatch.project."); update && !strings.HasPrefix(of, owner+".") {
					faults = append(faults, fmt.Sprintf("%q reads in %s's private form an update that is not %s's own", entry, owner, owner))
				}
			}
			consumer = name
		case strings.HasPrefix(subject, heldInfo):
			consumer = strings.TrimPrefix(subject, heldInfo)
		case strings.HasPrefix(subject, heldNext):
			consumer = strings.TrimPrefix(subject, heldNext)
		case strings.HasPrefix(subject, heldDelete):
			consumer = strings.TrimPrefix(subject, heldDelete)
		case strings.HasPrefix(subject, heldAck):
			consumer, _, _ = strings.Cut(strings.TrimPrefix(subject, heldAck), ".")
		}
		if strings.ContainsAny(consumer, "*>") {
			faults = append(faults, fmt.Sprintf("%q holds a wildcard in a consumer's place", entry))
		}
		for _, call := range []string{"$JS.API.STREAM.>", "$JS.API.DIRECT.GET.>"} {
			if natsserver.SubjectsCollide(subject, call) {
				faults = append(faults, fmt.Sprintf("%q is a stream call (%s)", entry, call))
			}
		}
	}
	for _, entry := range grant.Subscribe {
		if natsserver.SubjectsCollide(strings.Fields(entry)[0], "_INBOX.Fq3kZ.7") {
			faults = append(faults, fmt.Sprintf("%q admits another client's replies", entry))
		}
	}
	for _, project := range projects {
		if !named[project] {
			faults = append(faults, fmt.Sprintf("no entry names a private subject of %s", project))
		}
	}
	return faults
}

// privateLaneForms are the two lanes of notifications.> that one user alone publishes, each with
// its private form.
var privateLaneForms = map[string]string{
	"notifications.dispatch.>": "private.*.notifications.dispatch.>",
	"notifications.github.>":   "private.*.notifications.github.>",
}

// laneFaults is each lane grant denies the publish of in its public form and not in its private
// form.
func laneFaults(grant natsgrant.Permissions) []string {
	var faults []string
	for public, private := range privateLaneForms {
		if slices.Contains(grant.PublishDeny, public) && !slices.Contains(grant.PublishDeny, private) {
			faults = append(faults, fmt.Sprintf("denies %q and not %q", public, private))
		}
	}
	slices.Sort(faults)
	return faults
}

// privateEntries is each entry of grant, in any list, that can reach a subject in the private form.
func privateEntries(grant natsgrant.Permissions) []string {
	var found []string
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe, grant.PublishDeny, grant.SubscribeDeny) {
		if fields := strings.Fields(entry); len(fields) > 0 && natsserver.SubjectsCollide(fields[0], privateSubjects) {
			found = append(found, entry)
		}
	}
	return found
}

// answerOfTheAuthService reports whether call, a key of grantTable, is an answer the auth service
// gives a connection: each *Answer builder, WithinProjects, Session and HoldProbe. Every other row
// is a set a hub renders for a static user.
func answerOfTheAuthService(call string) bool {
	name, _, _ := strings.Cut(call, "(")
	return strings.HasSuffix(name, "Answer") || name == "WithinProjects" || name == "Session" || name == "HoldProbe"
}

// renderedSet reports whether call, a key of grantTable, is a set a hub renders, which names no
// private subject: every row but the answers that add the private forms (each *Answer builder and
// WithinProjects). The daemon has two: DaemonOfProject, which a hub of this release renders, and
// Daemon(), which an older hub renders and a deployment's hand-written hub user copies.
func renderedSet(call string) bool {
	name, _, _ := strings.Cut(call, "(")
	return !strings.HasSuffix(name, "Answer") && name != "WithinProjects"
}

// The bucket envoy_private_projects: the calls a reader of it makes (natsgrant.KVRead), the calls
// its writer makes (natsgrant.KVWrite), and the publish deny of every JetStream API call on its
// stream.
var (
	privateProjectsReads = []string{
		"$JS.API.STREAM.INFO.KV_envoy_private_projects",
		"$JS.API.DIRECT.GET.KV_envoy_private_projects.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		"$JS.FC.KV_envoy_private_projects.>",
	}
	privateProjectsWrites = []string{
		"$JS.API.STREAM.INFO.KV_envoy_private_projects",
		"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
		"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
		"$JS.API.DIRECT.GET.KV_envoy_private_projects.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
		"$KV.envoy_private_projects.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.>",
		"$JS.FC.KV_envoy_private_projects.>",
	}
	privateProjectsStreamDeny = []string{
		"$JS.API.*.*.KV_envoy_private_projects",
		"$JS.API.*.*.KV_envoy_private_projects.>",
		"$JS.API.*.*.*.KV_envoy_private_projects",
		"$JS.API.*.*.*.KV_envoy_private_projects.>",
	}
)

// Check c-grants-private. The held grant for PRIV holds each consumer of the daemon's table by its
// whole name and its one filter, and each probe's create alone, and names, in each entry that can
// reach a private subject (an entry's subject, or the filter a consumer create names),
// private.PRIV. alone, and in the private form of a project's update PRIV's own update alone (the
// private project update consumer reads PRIV's, never another's); two projects' held grant names
// each one's and no other; a held grant holds
// no deny entry, no stream call on the notification stream and no _INBOX.>, and subscribes its
// account's inbox prefix. It grants only the delete of legion-go-<P>-dispatch-server for each of its
// projects, and so does the hub's grant for ACME's daemon (DaemonOfProject) for ACME, which names,
// in each entry that can reach a private subject, private.ACME. alone, and subscribes Daemon()'s
// public exception lane and _INBOX.>. The answers for the listener, the webhook listener and
// Dispatch hold every project's private notifications and private role lanes, and the bucket
// envoy_private_projects, which Dispatch writes and the listeners only read; the answers for the
// measure job, the JetStream reader and the operator in each phase deny every JetStream API call on
// that bucket's stream. Every answer of the auth service that denies the public form of Dispatch's
// lane or GitHub's lane denies its private form too, and every set a hub renders names no private
// subject.
// The control rows check that a grant with a fault gets the expected diagnosis.
func TestTheGrantsReachAPrivateProjectOnlyByAnEntryThatNamesIt(t *testing.T) {
	const priv = "PRIV"
	const privDelete = heldDelete + "legion-go-PRIV-dispatch-server"
	kinds := []string{"dispatch", "project", "github", "wake", "private-dispatch", "private-project", "private-wake"}
	each := func(call, after string) []string {
		out := make([]string, len(kinds))
		for i, kind := range kinds {
			out[i] = call + "legion-go-PRIV-" + kind + after
		}
		return out
	}

	t.Run("the held grant for PRIV is the table's entries in order", func(t *testing.T) {
		held := heldGrant(t, priv)
		require.Equal(t, natsgrant.Permissions{
			Publish: slices.Concat(each(heldInfo, ""), []string{
				heldCreate + "legion-go-PRIV-dispatch.notifications.dispatch.issue.>",
				heldCreate + "legion-go-PRIV-project.notifications.dispatch.project.*.project.updated",
				heldCreate + "legion-go-PRIV-github.notifications.github.>",
				heldCreate + "legion-go-PRIV-wake.notifications.legion.wake",
				heldCreate + "legion-go-PRIV-private-dispatch.private.PRIV.notifications.dispatch.issue.>",
				heldCreate + "legion-go-PRIV-private-project.private.PRIV.notifications.dispatch.project.PRIV.project.updated",
				heldCreate + "legion-go-PRIV-private-wake.private.PRIV.notifications.legion.wake",
				heldCreate + "legion-go-PRIV-dispatch-probe.notifications.dispatch.issue.>",
				heldCreate + "legion-go-PRIV-project-probe.notifications.dispatch.project.*.project.updated",
				heldCreate + "legion-go-PRIV-private-dispatch-probe.private.PRIV.notifications.dispatch.issue.>",
				heldCreate + "legion-go-PRIV-private-project-probe.private.PRIV.notifications.dispatch.project.PRIV.project.updated",
			}, each(heldNext, ""), each(heldAck, ".>"), []string{privDelete}),
			Subscribe: []string{
				"notifications.envoy.exceptions.notifications.role.>",
				"private.PRIV.notifications.envoy.exceptions.notifications.role.>",
				heldInbox,
			},
		}, held)

		// The same entries read from the table the daemon's intake reads, so the grant and the
		// intake cannot disagree: each consumer's info, create on its one filter, pull and
		// acknowledgements, and each probe's create on its consumer's filter. The earlier durable
		// names come from the list the daemon deletes at startup.
		info, creates, next, acks := tableEntries(t, priv)
		var deletes []string
		for _, name := range natsgrant.DaemonEarlierConsumers(priv) {
			deletes = append(deletes, heldDelete+name)
		}
		require.Equal(t, slices.Concat(info, creates, next, acks, deletes), held.Publish)
		consumers, err := natsgrant.DaemonConsumers(priv)
		require.NoError(t, err)
		probes := 0
		for _, consumer := range consumers {
			if consumer.Probe == "" {
				continue
			}
			probes++
			var naming []string
			for _, entry := range slices.Concat(held.Publish, held.Subscribe) {
				if slices.Contains(strings.Split(entry, "."), consumer.Probe) {
					naming = append(naming, entry)
				}
			}
			require.Equal(t, []string{heldCreate + consumer.Probe + "." + consumer.Filter}, naming, "the entries naming the probe %s", consumer.Probe)
		}
		require.Equal(t, 4, probes, "the public and private Dispatch consumers, of the issues and of the project updates, each have a probe")
	})

	t.Run("each entry of a held grant that reaches a private subject names one of its projects", func(t *testing.T) {
		require.Empty(t, heldFaults(t, heldGrant(t, priv), priv))
		require.Empty(t, heldFaults(t, heldGrant(t, priv, "OTHER"), priv, "OTHER"), "the held grant for PRIV and OTHER names each one's")
		require.NotEmpty(t, heldFaults(t, heldGrant(t, priv, "OTHER"), priv), "the held grant for PRIV and OTHER names a project beside PRIV")
		require.NotEmpty(t, heldFaults(t, heldGrant(t, priv), "OTHER"), "the held grant for PRIV names PRIV's subjects, not OTHER's")
	})

	t.Run("each daemon grant deletes only the earlier durable of each of its projects", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			grant natsgrant.Permissions
			want  []string
		}{
			{"held to PRIV", heldGrant(t, priv), []string{privDelete}},
			{"held to PRIV and OTHER", heldGrant(t, priv, "OTHER"), []string{heldDelete + "legion-go-OTHER-dispatch-server", privDelete}},
			{"the hub's for ACME", daemonOfProject(t, "ACME"), []string{heldDelete + "legion-go-ACME-dispatch-server"}},
		} {
			var deletes []string
			for _, entry := range row.grant.Publish {
				subject, _, _ := strings.Cut(entry, " ")
				if natsserver.SubjectsCollide(subject, "$JS.API.CONSUMER.DELETE.>") {
					deletes = append(deletes, entry)
				}
			}
			require.Equal(t, row.want, deletes, "the daemon grant %s", row.name)
		}
	})

	t.Run("the held grant makes no stream call and takes its replies under its account's prefix alone", func(t *testing.T) {
		held := heldGrant(t, priv)
		require.Equal(t, natsgrant.InboxPrefix(heldAccount)+".>", heldInbox)
		require.Contains(t, held.Subscribe, heldInbox)
		require.True(t, subscribes(t, held, natsgrant.InboxPrefix(heldAccount)+".Fq3kZ.7"), "the held grant admits its own replies")
		require.False(t, subscribes(t, held, "_INBOX.Fq3kZ.7"), "the held grant admits another client's replies")
		for _, entry := range slices.Concat(held.Publish, held.Subscribe) {
			require.NotEqual(t, "_INBOX.>", entry)
			for _, call := range []string{"STREAM.INFO", "STREAM.MSG.GET", "DIRECT.GET"} {
				require.NotContains(t, entry, call)
			}
		}
		require.Empty(t, slices.Concat(held.PublishDeny, held.SubscribeDeny), "the held grant holds a deny entry")
	})

	t.Run("the hub's grant for ACME names private.ACME. alone and subscribes Daemon()'s lane and _INBOX.>", func(t *testing.T) {
		hub := daemonOfProject(t, "ACME")
		require.Equal(t, []string{"notifications.envoy.exceptions.notifications.role.>", "_INBOX.>"}, natsgrant.Daemon().Subscribe)
		require.Equal(t, natsgrant.Daemon().Subscribe, hub.Subscribe)
		require.Equal(t, []string{`"_INBOX.>" admits another client's replies`}, heldFaults(t, hub, "ACME"),
			"the hub's grant differs from a held grant in its _INBOX.> alone")
		require.NotEmpty(t, heldFaults(t, hub, "OTHER"), "the hub's grant for ACME names ACME's subjects, not OTHER's")
	})

	t.Run("the listeners and Dispatch hold the private forms and the private projects bucket", func(t *testing.T) {
		for _, machine := range []string{"example-host-a", "example-dispatch", "example-hub"} {
			privateLanes := []string{
				"private.*.notifications.role.> " + bus.ListenerQueue(machine),
				"private.*.notifications.role.> envoy-roles",
			}
			listener := natsgrant.Listener(machine)
			require.Equal(t, natsgrant.Permissions{
				Publish:     slices.Concat(listener.Publish, []string{"private.*.notifications.>"}, privateProjectsReads),
				Subscribe:   slices.Concat(listener.Subscribe, privateLanes),
				PublishDeny: []string{"notifications.dispatch.>", "notifications.github.>", "private.*.notifications.dispatch.>", "private.*.notifications.github.>"},
			}, natsgrant.ListenerAnswer(machine), "ListenerAnswer(%s)", machine)

			webhook := natsgrant.WebhookListener(machine)
			require.Equal(t, natsgrant.Permissions{
				Publish:     slices.Concat(webhook.Publish, []string{"private.*.notifications.>"}, privateProjectsReads),
				Subscribe:   slices.Concat(webhook.Subscribe, privateLanes),
				PublishDeny: []string{"notifications.dispatch.>", "private.*.notifications.dispatch.>"},
			}, natsgrant.WebhookListenerAnswer(machine), "WebhookListenerAnswer(%s)", machine)

			dispatch := natsgrant.Dispatch(machine)
			require.Equal(t, natsgrant.Permissions{
				Publish:     slices.Concat(dispatch.Publish, []string{"private.*.notifications.>"}, privateProjectsWrites),
				Subscribe:   slices.Concat(dispatch.Subscribe, privateLanes),
				PublishDeny: []string{"notifications.github.>", "notifications.envoy.resume.>", "private.*.notifications.github.>", "private.*.notifications.envoy.resume.>"},
			}, natsgrant.DispatchAnswer(machine), "DispatchAnswer(%s)", machine)

			for name, answer := range map[string]natsgrant.Permissions{
				"ListenerAnswer": natsgrant.ListenerAnswer(machine), "WebhookListenerAnswer": natsgrant.WebhookListenerAnswer(machine),
			} {
				for _, entry := range answer.Publish {
					for _, write := range []string{"$KV.envoy_private_projects.k", "$JS.API.STREAM.CREATE.KV_envoy_private_projects", "$JS.API.STREAM.UPDATE.KV_envoy_private_projects"} {
						require.False(t, natsserver.SubjectsCollide(entry, write), "%s(%s) holds %q, which writes the private projects bucket (%s)", name, machine, entry, write)
					}
				}
			}
			require.True(t, publishes(natsgrant.DispatchAnswer(machine), "$KV.envoy_private_projects.k"), "Dispatch writes a key of the private projects bucket")
		}
	})

	t.Run("the measure job, the JetStream reader and the operator deny every call on the private projects bucket's stream", func(t *testing.T) {
		rows := map[string]struct{ answer, base natsgrant.Permissions }{
			"MeasureAnswer()": {natsgrant.MeasureAnswer(), natsgrant.Measure()},
			"JSReadAnswer()":  {natsgrant.JSReadAnswer(), natsgrant.JSRead()},
		}
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
			rows["OperatorAnswer("+string(phase)+")"] = struct{ answer, base natsgrant.Permissions }{natsgrant.OperatorAnswer(phase), natsgrant.Operator(phase)}
		}
		for name, row := range rows {
			require.Empty(t, row.base.PublishDeny, "%s's set denies nothing yet", name)
			want := row.base
			want.PublishDeny = privateProjectsStreamDeny
			require.Equal(t, want, row.answer, name)
			for _, call := range []string{
				"$JS.API.STREAM.INFO.KV_envoy_private_projects",
				"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
				"$JS.API.DIRECT.GET.KV_envoy_private_projects.$KV.envoy_private_projects.k",
				"$JS.API.CONSUMER.INFO.KV_envoy_private_projects.c",
				"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_private_projects.c",
				"$JS.API.STREAM.DELETE.KV_envoy_private_projects",
			} {
				require.False(t, publishes(row.answer, call), "%s publishes %s", name, call)
			}
		}
		require.True(t, publishes(natsgrant.Measure(), "$JS.API.STREAM.INFO.KV_envoy_private_projects"), "Measure()'s STREAM.INFO.* reaches the bucket's stream, which the deny takes back")
	})

	answers, rendered := map[string]natsgrant.Permissions{}, map[string]natsgrant.Permissions{}
	for call, grant := range grantTable(t) {
		if answerOfTheAuthService(call) {
			answers[call] = grant
		}
		if renderedSet(call) {
			rendered[call] = grant
		}
	}

	t.Run("each answer that denies a lane denies its private form", func(t *testing.T) {
		builders := map[string]bool{}
		for call, grant := range answers {
			name, _, _ := strings.Cut(call, "(")
			builders[name] = true
			require.Empty(t, laneFaults(grant), call)
		}
		for _, name := range []string{"ListenerAnswer", "WebhookListenerAnswer", "DispatchAnswer", "WithinProjects", "MeasureAnswer", "JSReadAnswer", "OperatorAnswer", "Session", "HoldProbe"} {
			require.True(t, builders[name], "the answers read from grantTable hold no %s", name)
		}
	})

	t.Run("each set a hub renders names no private subject", func(t *testing.T) {
		require.Contains(t, rendered, "Listener(example-host-a)")
		require.Contains(t, rendered, "Daemon()")
		require.Contains(t, rendered, "DaemonOfProject(ACME)")
		for call, grant := range rendered {
			require.Empty(t, privateEntries(grant), "%s, a set a hub renders, names a private subject", call)
		}
	})

	t.Run("control: private.> added to the held grant", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.Subscribe = append(held.Subscribe, privateSubjects)
		require.Equal(t, []string{`"private.>" reaches a private subject of no project of [PRIV]`}, heldFaults(t, held, priv))
	})

	t.Run("control: a * in a consumer's place", func(t *testing.T) {
		held := heldGrant(t, priv)
		at := slices.Index(held.Publish, heldCreate+"legion-go-PRIV-wake.notifications.legion.wake")
		require.GreaterOrEqual(t, at, 0)
		held.Publish[at] = heldCreate + "*.notifications.legion.wake"
		require.Equal(t, []string{`"` + held.Publish[at] + `" holds a wildcard in a consumer's place`}, heldFaults(t, held, priv))
	})

	t.Run("control: a deny entry added to the held grant", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.PublishDeny = []string{"notifications.>"}
		require.Equal(t, []string{`"notifications.>" is a deny entry`}, heldFaults(t, held, priv))
	})

	t.Run("control: a create with no filter added to the held grant", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.Publish = append(held.Publish, heldCreate+"legion-go-PRIV-wake")
		require.Equal(t, []string{`"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-PRIV-wake" creates a consumer with no filter`}, heldFaults(t, held, priv))
	})

	t.Run("control: the private project update consumer reading another project's update", func(t *testing.T) {
		const own = heldCreate + "legion-go-PRIV-private-project.private.PRIV.notifications.dispatch.project.PRIV.project.updated"
		for _, of := range []string{"OTHER", "*"} {
			held := heldGrant(t, priv)
			at := slices.Index(held.Publish, own)
			require.GreaterOrEqual(t, at, 0)
			held.Publish[at] = heldCreate + "legion-go-PRIV-private-project.private.PRIV.notifications.dispatch.project." + of + ".project.updated"
			require.Equal(t, []string{`"` + held.Publish[at] + `" reads in PRIV's private form an update that is not PRIV's own`}, heldFaults(t, held, priv), "the update of %s", of)
		}
	})

	t.Run("control: another project's consumer on PRIV's private subjects", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.Publish = append(held.Publish, heldCreate+"legion-go-OTHER-private-project.private.PRIV.notifications.dispatch.project.PRIV.project.updated")
		require.Equal(t, []string{`"` + held.Publish[len(held.Publish)-1] + `" creates a consumer not named for PRIV on PRIV's private subjects`}, heldFaults(t, held, priv))
	})

	t.Run("control: a stream call added to the held grant", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.Publish = append(held.Publish, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS")
		require.Equal(t, []string{`"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS" is a stream call ($JS.API.STREAM.>)`}, heldFaults(t, held, priv))
	})

	t.Run("control: all inboxes added to the held grant", func(t *testing.T) {
		held := heldGrant(t, priv)
		held.Subscribe = append(held.Subscribe, "_INBOX.>")
		require.Equal(t, []string{`"_INBOX.>" admits another client's replies`}, heldFaults(t, held, priv))
	})

	t.Run("control: private.*.notifications.dispatch.> taken out of ListenerAnswer's deny", func(t *testing.T) {
		answer := natsgrant.ListenerAnswer("example-host-a")
		answer.PublishDeny = slices.DeleteFunc(answer.PublishDeny, func(entry string) bool { return entry == "private.*.notifications.dispatch.>" })
		require.Equal(t, []string{`denies "notifications.dispatch.>" and not "private.*.notifications.dispatch.>"`}, laneFaults(answer))
	})

	t.Run("control: a private entry added to natsgrant.Listener", func(t *testing.T) {
		listener := natsgrant.Listener("example-host-a")
		listener.Publish = append(listener.Publish, "private.*.notifications.>")
		require.Equal(t, []string{"private.*.notifications.>"}, privateEntries(listener))
	})
}
