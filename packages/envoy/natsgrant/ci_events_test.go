package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const ciSubjects = topology.CIEventsSubjectPrefix + ">"

// withoutCIPublishDeny copies deny without the CI events subjects, leaving the original list intact.
func withoutCIPublishDeny(deny []string) []string {
	return slices.DeleteFunc(slices.Clone(deny), func(entry string) bool { return entry == ciSubjects })
}

// ciEventsCall is one call a client can send on the CI events stream (topology.CIEventsStream):
// its name in the rows of ciEventsRows, and each subject nats-server sees for it, with a concrete
// token where the call names a consumer, a chunk or a stored subject, and a snapshot chunk's answer
// at the depth nats-server gives it (snapshotAck), so a grant reaches the call when it may publish
// any of them.
type ciEventsCall struct {
	name     string
	subjects []string
}

// ciEventsCalls are every call on the CI events stream: the stream and consumer lists, which name
// no stream or name it in a token of their own, so they reach every stream; the stream's info, its
// stored-message get, its direct get by sequence and by a stored subject under
// topology.CIEventsSubjectPrefix, a stored message's delete, its snapshot and the acknowledgement of
// a snapshot's chunk (snapshotAck), its restore and a restore's chunk, its create, update, delete
// and purge, its leader step-down and peer removal; and every consumer call on it: names, list,
// info, create with no name, with a name and with a filter subject, the durable create of
// nats-server's older API, delete, pull, leader step-down, pause, unpin, an acknowledgement and a
// flow-control reply.
func ciEventsCalls() []ciEventsCall {
	stream := topology.CIEventsStream
	stored := topology.CIEventsSubjectPrefix + "acme.widget.workflow_job"
	consumer := stream + ".reader"
	call := func(name string, subjects ...string) ciEventsCall { return ciEventsCall{name, subjects} }
	return []ciEventsCall{
		call("STREAM.NAMES", "$JS.API.STREAM.NAMES"),
		call("STREAM.LIST", "$JS.API.STREAM.LIST"),
		call("STREAM.INFO", "$JS.API.STREAM.INFO."+stream),
		call("STREAM.MSG.GET", "$JS.API.STREAM.MSG.GET."+stream),
		call("DIRECT.GET", "$JS.API.DIRECT.GET."+stream, "$JS.API.DIRECT.GET."+stream+"."+stored),
		call("STREAM.MSG.DELETE", "$JS.API.STREAM.MSG.DELETE."+stream),
		call("STREAM.SNAPSHOT", "$JS.API.STREAM.SNAPSHOT."+stream),
		call("SNAPSHOT.ACK", snapshotAck(stream)),
		call("STREAM.RESTORE", "$JS.API.STREAM.RESTORE."+stream),
		call("SNAPSHOT.RESTORE", "$JS.SNAPSHOT.RESTORE."+stream+".chunk"),
		call("STREAM.CREATE", "$JS.API.STREAM.CREATE."+stream),
		call("STREAM.UPDATE", "$JS.API.STREAM.UPDATE."+stream),
		call("STREAM.DELETE", "$JS.API.STREAM.DELETE."+stream),
		call("STREAM.PURGE", "$JS.API.STREAM.PURGE."+stream),
		call("STREAM.LEADER.STEPDOWN", "$JS.API.STREAM.LEADER.STEPDOWN."+stream),
		call("STREAM.PEER.REMOVE", "$JS.API.STREAM.PEER.REMOVE."+stream),
		call("CONSUMER.NAMES", "$JS.API.CONSUMER.NAMES."+stream),
		call("CONSUMER.LIST", "$JS.API.CONSUMER.LIST."+stream),
		call("CONSUMER.INFO", "$JS.API.CONSUMER.INFO."+consumer),
		call("CONSUMER.CREATE", "$JS.API.CONSUMER.CREATE."+stream, "$JS.API.CONSUMER.CREATE."+consumer, "$JS.API.CONSUMER.CREATE."+consumer+"."+stored),
		call("CONSUMER.DURABLE.CREATE", "$JS.API.CONSUMER.DURABLE.CREATE."+consumer),
		call("CONSUMER.DELETE", "$JS.API.CONSUMER.DELETE."+consumer),
		call("CONSUMER.MSG.NEXT", "$JS.API.CONSUMER.MSG.NEXT."+consumer),
		call("CONSUMER.LEADER.STEPDOWN", "$JS.API.CONSUMER.LEADER.STEPDOWN."+consumer),
		call("CONSUMER.PAUSE", "$JS.API.CONSUMER.PAUSE."+consumer),
		call("CONSUMER.UNPIN", "$JS.API.CONSUMER.UNPIN."+consumer),
		call("ACK", "$JS.ACK."+consumer+".1.1.1.1.0"),
		call("FC", "$JS.FC."+consumer+".fc"),
	}
}

// ciEventsCallsReached are the names of the calls of ciEventsCalls grant may send, in their order,
// as nats-server decides a publish: an allow entry matches one of the call's subjects, wildcards
// resolved, and no deny entry matches that subject.
func ciEventsCallsReached(grant natsgrant.Permissions) []string {
	allowed := func(subject string) bool {
		matches := func(entry string) bool { return natsserver.SubjectMatchesFilter(subject, entry) }
		return slices.ContainsFunc(grant.Publish, matches) && !slices.ContainsFunc(grant.PublishDeny, matches)
	}
	var reached []string
	for _, call := range ciEventsCalls() {
		if slices.ContainsFunc(call.subjects, allowed) {
			reached = append(reached, call.name)
		}
	}
	return reached
}

// ciEventsRow is what one grant keeps of the CI events stream: the calls it may send (keeps), and
// of those the calls it reaches today (holds), so that the reader is shown to resolve the
// wildcards each of those reaches through.
type ciEventsRow struct {
	keeps, holds []string
}

// ciEventsRows are the calls each grant keeps of the CI events stream, keyed by grantTable's name
// and, for the grant the auth service answers through ForCallout, by "ForCallout(<name>)"
// (withCalloutAnswers); every grant they do not name keeps none. The list calls, STREAM.NAMES,
// STREAM.LIST and CONSUMER.LIST, reach every stream, and only JSRead, Measure and the held operator
// keep all three. JSRead keeps exactly what its lists reach: the lists, the stream's info and its
// consumers' names and infos. Measure keeps the lists and its consumers' names and infos, and not
// the stream's info, which its deny takes off its STREAM.INFO.*. Topology keeps the info, create,
// update and restore of the stream with a restore's chunks, the stream being a row of the table,
// and so reaches it only before the cut: through ForCallout, after it, it keeps the info and the
// chunk subject, which carries nothing without the restore. Backup keeps the stream's info, its
// snapshot and the snapshot's acknowledgements, the row being marked for backup. The held operator
// keeps and reaches the census's lists, the delete of every stream and of every consumer, the
// stream's info, create, update and restore with a restore's chunks, and its snapshot with the
// snapshot's acknowledgements, which a store restore takes of the stream it restored to check it:
// after the cut it is the provisioning step, and its create, update and snapshot name the stream
// exactly. The CI reader's grant is no grant of this package yet: the change that adds it adds its
// row, the stream's info and stored-message get. Each set built on the listener grant, Listener,
// ListenerHost, WebhookListener, WebhookListenerHost, Dispatch, Host and Edge, for each machine
// grantTable builds it for, and its callout answer keep and reach STREAM.NAMES alone, which the
// bus reads to classify a write no stream took (internal/bus, streamAssigned): it answers the
// account's stream names, its filter matched against the subjects each stream declares, and no
// CI message, configuration record or per-stream total. They keep no other call: STREAM.LIST,
// which answers each stream's configuration and totals, the stream's info, its stored-message and
// direct gets, its snapshot and every consumer call stay refused to them, as their deny refuses
// every CI publication.
func ciEventsRows() map[string]ciEventsRow {
	lists := []string{"STREAM.NAMES", "STREAM.LIST", "CONSUMER.LIST"}
	jsread := append(slices.Clone(lists), "STREAM.INFO", "CONSUMER.NAMES", "CONSUMER.INFO")
	measure := append(slices.Clone(lists), "CONSUMER.NAMES", "CONSUMER.INFO")
	backup := []string{"STREAM.INFO", "STREAM.SNAPSHOT", "SNAPSHOT.ACK"}
	held := append(slices.Clone(lists), "STREAM.DELETE", "CONSUMER.DELETE", "STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE", "STREAM.RESTORE", "SNAPSHOT.RESTORE", "STREAM.SNAPSHOT", "SNAPSHOT.ACK")
	rows := map[string]ciEventsRow{
		"JSRead()":               {keeps: jsread, holds: jsread},
		"ForCallout(JSRead())":   {keeps: jsread, holds: jsread},
		"Measure()":              {keeps: measure, holds: measure},
		"ForCallout(Measure())":  {keeps: measure, holds: measure},
		"Topology()":             {keeps: []string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE", "STREAM.RESTORE", "SNAPSHOT.RESTORE"}},
		"ForCallout(Topology())": {keeps: []string{"STREAM.INFO", "SNAPSHOT.RESTORE"}},
		"Backup()":               {keeps: backup},
		"ForCallout(Backup())":   {keeps: backup},
		"Operator(held)":         {keeps: held, holds: held},
	}
	names := ciEventsRow{keeps: []string{"STREAM.NAMES"}, holds: []string{"STREAM.NAMES"}}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener(" + id + ")", "ListenerHost(" + id + ")", "WebhookListener(" + id + ")", "WebhookListenerHost(" + id + ")", "Dispatch(" + id + ")", "Host(" + id + ")", "Edge(" + id + ", PRIV)"} {
			rows[grant] = names
			rows["ForCallout("+grant+")"] = names
		}
	}
	return rows
}

// withCalloutAnswers is grants with, beside each grant but the operator's, the grant the auth
// service answers it with once streams are operator-made, ForCallout's, named
// "ForCallout(<name>)". The operator's is answered whole in every phase (Operator).
func withCalloutAnswers(grants map[string]natsgrant.Permissions) map[string]natsgrant.Permissions {
	walked := make(map[string]natsgrant.Permissions, 2*len(grants))
	for name, grant := range grants {
		walked[name] = grant
		if !strings.HasPrefix(name, "Operator(") {
			walked["ForCallout("+name+")"] = natsgrant.ForCallout(grant)
		}
	}
	return walked
}

// ciEventsReachFaults is each call on the CI events stream a grant of grants reaches outside its
// row of rows, each call a row holds that its grant does not reach, each row that names no grant,
// and each publish allow overlapping the CI subjects without a deny covering that whole family,
// sorted.
func ciEventsReachFaults(grants map[string]natsgrant.Permissions, rows map[string]ciEventsRow) []string {
	var faults []string
	for name := range rows {
		if _, ok := grants[name]; !ok {
			faults = append(faults, "the table names "+name+", which is no grant")
		}
	}
	for name, grant := range grants {
		row := rows[name]
		reached := ciEventsCallsReached(grant)
		for _, call := range reached {
			if !slices.Contains(row.keeps, call) {
				faults = append(faults, name+" reaches "+call)
			}
		}
		for _, call := range row.holds {
			if !slices.Contains(reached, call) {
				faults = append(faults, name+" does not reach "+call+", which its row holds")
			}
		}
		for _, entry := range grant.Publish {
			if topology.SubjectsOverlap(entry, ciSubjects) && !admits(grant.PublishDeny, ciSubjects) {
				faults = append(faults, name+" publishes "+entry+" without a deny covering "+ciSubjects)
			}
		}
	}
	slices.Sort(faults)
	return faults
}

// No grant reaches the CI events stream, ENVOY_CI_EVENTS on notifications.ci.>, but the ones its
// requirement names, each with the calls it keeps (ciEventsRows): the provisioning step's
// (Topology), the JetStream reader's (JSRead), the backup's (Backup), the measurement job's
// stream-list census (Measure) and the held operator's (Operator(held)); each set built on the
// listener grant and its callout answer reach the account's stream names (STREAM.NAMES) alone,
// which answer no CI message, configuration record or per-stream total. The inventory walks every
// grant the package's files declare, read by go/ast (requireTheTableNamesEveryGrant), the sets the
// auth service answers each service kind with among them, Listener, ListenerHost, WebhookListener,
// WebhookListenerHost, Dispatch, Host and Edge, and each of them as the auth service answers it
// once streams are operator-made (withCalloutAnswers). For each it resolves every wildcard allow
// and every deny against each call on the stream (ciEventsCalls) and fails on a call outside the
// grant's row, or on one of its row's held calls it does not reach: each set built on the listener
// grant reaches STREAM.NAMES, and the held operator reaches each call its row keeps, the stream's
// create, update, snapshot and restore among them, by the stream's exact name, and acknowledges a
// snapshot's chunk on the reply subject nats-server gives the chunk (snapshotAck), which an entry
// ending in * after the stream's name does not reach. The controls are the plants that must each
// fail the inventory, naming only what was planted: the Listener set given the stream's
// stored-message get, Measure without its deny of the stream's info, the prepare operator given
// the stream's info, then its update, then its snapshot, the held operator given the stream's
// direct get, the held operator whose acknowledgement entry for the stream's snapshot chunks ends
// in * rather than >, the Listener set given the stream list beside its stream names, the Listener
// set without its stream names, and the daemon's set given the stream names.
// Each publish allow that overlaps notifications.ci.> also needs a deny covering that entire
// family. Removing that deny from every listener-based set must name exactly the six sets with
// broad notification allows and their callout answers, not Edge, whose allows remain narrow.
func TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream(t *testing.T) {
	require.Equal(t, "ENVOY_CI_EVENTS", topology.CIEventsStream)
	require.Equal(t, "notifications.ci.", topology.CIEventsSubjectPrefix)
	grants := grantTable(t)
	requireTheTableNamesEveryGrant(t, grants)
	for _, name := range []string{"Listener(example-hub)", "ListenerHost(example-hub)", "WebhookListener(example-hub)", "WebhookListenerHost(example-hub)", "Dispatch(example-hub)", "Host(example-hub)", "Edge(example-hub, PRIV)"} {
		_, walked := grants[name]
		require.True(t, walked, "grantTable lists no %s, so the inventory would not read it", name)
	}
	require.Empty(t, ciEventsReachFaults(withCalloutAnswers(grants), ciEventsRows()),
		"a grant reaches the CI events stream past the calls its requirement names for it")

	stream := topology.CIEventsStream
	for _, plant := range []struct {
		name  string
		grant string
		plant func(*natsgrant.Permissions)
		want  []string
	}{
		{
			"control: the Listener set given the stream's stored-message get", "Listener(example-hub)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.STREAM.MSG.GET."+stream)
			},
			[]string{"ForCallout(Listener(example-hub)) reaches STREAM.MSG.GET", "Listener(example-hub) reaches STREAM.MSG.GET"},
		},
		{
			"control: Measure without its deny of the stream's info", "Measure()",
			func(p *natsgrant.Permissions) {
				p.PublishDeny = slices.DeleteFunc(slices.Clone(p.PublishDeny), func(entry string) bool { return entry == "$JS.API.STREAM.INFO."+stream })
			},
			[]string{"ForCallout(Measure()) reaches STREAM.INFO", "Measure() reaches STREAM.INFO"},
		},
		{
			"control: the prepare operator given the stream's info", "Operator(prepare)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.STREAM.INFO."+stream)
			},
			[]string{"Operator(prepare) reaches STREAM.INFO"},
		},
		{
			"control: the prepare operator given the stream's update", "Operator(prepare)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.STREAM.UPDATE."+stream)
			},
			[]string{"Operator(prepare) reaches STREAM.UPDATE"},
		},
		{
			"control: the prepare operator given the stream's snapshot", "Operator(prepare)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.STREAM.SNAPSHOT."+stream)
			},
			[]string{"Operator(prepare) reaches STREAM.SNAPSHOT"},
		},
		{
			"control: the held operator given the stream's direct get", "Operator(held)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.DIRECT.GET."+stream)
			},
			[]string{"Operator(held) reaches DIRECT.GET"},
		},
		{
			"control: the held operator acknowledging the stream's snapshot chunks on one token", "Operator(held)",
			func(p *natsgrant.Permissions) {
				p.Publish = slices.Clone(p.Publish)
				for at, entry := range p.Publish {
					if entry == "$JS.SNAPSHOT.ACK."+stream+".>" {
						p.Publish[at] = "$JS.SNAPSHOT.ACK." + stream + ".*"
					}
				}
			},
			[]string{"Operator(held) does not reach SNAPSHOT.ACK, which its row holds"},
		},
		{
			"control: the Listener set given the stream list beside its stream names", "Listener(example-hub)",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), "$JS.API.STREAM.LIST")
			},
			[]string{"ForCallout(Listener(example-hub)) reaches STREAM.LIST", "Listener(example-hub) reaches STREAM.LIST"},
		},
		{
			"control: the Listener set without its stream names", "Listener(example-hub)",
			func(p *natsgrant.Permissions) {
				p.Publish = slices.DeleteFunc(slices.Clone(p.Publish), func(entry string) bool { return entry == streamNames })
			},
			[]string{"ForCallout(Listener(example-hub)) does not reach STREAM.NAMES, which its row holds", "Listener(example-hub) does not reach STREAM.NAMES, which its row holds"},
		},
		{
			"control: the daemon's set given the stream names", "Daemon()",
			func(p *natsgrant.Permissions) {
				p.Publish = append(slices.Clone(p.Publish), streamNames)
			},
			[]string{"Daemon() reaches STREAM.NAMES", "ForCallout(Daemon()) reaches STREAM.NAMES"},
		},
	} {
		t.Run(plant.name, func(t *testing.T) {
			planted := grantTable(t)
			grant, ok := planted[plant.grant]
			require.True(t, ok, "grantTable lists no %s", plant.grant)
			plant.plant(&grant)
			planted[plant.grant] = grant
			faults := ciEventsReachFaults(withCalloutAnswers(planted), ciEventsRows())
			require.Equal(t, plant.want, faults)
			t.Logf("inventory rejects the control:\n%s", strings.Join(faults, "\n"))
		})
	}

	t.Run("control: the listener grant without its CI publish deny", func(t *testing.T) {
		planted := grantTable(t)
		for name, grant := range planted {
			grant.PublishDeny = withoutCIPublishDeny(grant.PublishDeny)
			planted[name] = grant
		}
		var want []string
		for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
			for _, kind := range []string{"Listener", "ListenerHost", "Host", "WebhookListener", "WebhookListenerHost", "Dispatch"} {
				name := kind + "(" + id + ")"
				for _, answer := range []string{name, "ForCallout(" + name + ")"} {
					want = append(want, answer+" publishes notifications.> without a deny covering "+ciSubjects)
				}
			}
		}
		slices.Sort(want)
		faults := ciEventsReachFaults(withCalloutAnswers(planted), ciEventsRows())
		require.Equal(t, want, faults)
		t.Logf("inventory rejects the control:\n%s", strings.Join(faults, "\n"))
	})

	for _, row := range []struct {
		name, allow string
		deny        []string
		refused     bool
	}{
		{"a wildcard token overlaps CI", "notifications.*.acme.>", nil, false},
		{"a narrow CI allow still needs the whole-family deny", "notifications.ci.acme.>", []string{"notifications.ci.acme.>"}, false},
		{"a concrete subject deny leaves other CI subjects open", "notifications.>", []string{"notifications.ci.acme.widget.workflow_job"}, false},
		{"a single-token deny leaves deeper CI subjects open", "notifications.>", []string{"notifications.ci.*"}, false},
		{"a CI deny covers the whole family", "notifications.>", []string{ciSubjects}, true},
		{"a broader wildcard deny covers the whole family", "notifications.*.>", []string{"notifications.*.>"}, true},
		{"a disjoint allow needs no CI deny", "notifications.agent.>", nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := natsgrant.Permissions{Publish: []string{row.allow}, PublishDeny: row.deny}
			faults := ciEventsReachFaults(map[string]natsgrant.Permissions{"control": grant}, nil)
			if row.refused {
				require.Empty(t, faults)
			} else {
				require.Equal(t, []string{"control publishes " + row.allow + " without a deny covering " + ciSubjects}, faults)
			}
		})
	}
}
