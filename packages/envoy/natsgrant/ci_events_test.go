package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ciEventsSubjects are the subjects on which a client reaches the CI events stream: its events'
// own, and each JetStream call of nats-server v2.15.4 that names the stream or answers for every
// stream of the account.
func ciEventsSubjects() []string {
	const stream = topology.CIEventsStream
	subjects := []string{
		topology.CIEventsSubjects,
		streamNames,
		"$JS.API.STREAM.LIST",
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.CONSUMER.NAMES." + stream,
		"$JS.API.CONSUMER.LIST." + stream,
		"$JS.API.CONSUMER.CREATE." + stream,
		"$JS.SNAPSHOT.ACK." + stream + ".>",
		"$JS.SNAPSHOT.RESTORE." + stream + ".>",
		"$JS.ACK." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
	for _, call := range []string{"INFO", "CREATE", "UPDATE", "DELETE", "PURGE", "SNAPSHOT", "RESTORE", "MSG.GET", "MSG.DELETE",
		"LEADER.STEPDOWN", "PEER.REMOVE", "PEER.EVACUATE", "CANCEL_MOVE"} {
		subjects = append(subjects, "$JS.API.STREAM."+call+"."+stream)
	}
	for _, call := range []string{"INFO", "CREATE", "DURABLE.CREATE", "DELETE", "MSG.NEXT", "PAUSE", "RESET", "UNPIN",
		"LEADER.STEPDOWN", "PEER.REMOVE", "PEER.EVACUATE"} {
		subjects = append(subjects, "$JS.API.CONSUMER."+call+"."+stream+".>")
	}
	return subjects
}

// ciEventsReach is what grant may publish of ciEventsSubjects, each wildcard of an allow entry
// narrowed to the stream. A deny takes a subject off only where it covers the whole of it.
func ciEventsReach(grant natsgrant.Permissions) []string {
	var reached []string
	for _, subject := range ciEventsSubjects() {
		for _, allow := range grant.Publish {
			meet, ok := natsgrant.SubjectsMeet(allow, subject)
			if ok && !admits(grant.PublishDeny, meet) && !slices.Contains(reached, meet) {
				reached = append(reached, meet)
			}
		}
	}
	return reached
}

// Each grant of natsgrant.Grants reaches the CI events stream by exactly the subjects of its row,
// and a grant with no row by none, so a grant added there reaches the stream only once a row here
// says so.
func TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream(t *testing.T) {
	const (
		stream  = topology.CIEventsStream
		durable = stream + "." + topology.ClickHouseCIDurable
		info    = "$JS.API.STREAM.INFO." + stream
	)
	lists := []string{streamNames, "$JS.API.STREAM.LIST", "$JS.API.CONSUMER.LIST." + stream}
	census := append(slices.Clone(lists), "$JS.API.CONSUMER.NAMES."+stream, "$JS.API.CONSUMER.INFO."+stream+".*")
	shared := append(slices.Clone(lists), "$JS.API.STREAM.DELETE."+stream, "$JS.API.CONSUMER.DELETE."+stream+".*")
	held := append(slices.Clone(shared), info, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
	createOnly := []string{info, "$JS.API.STREAM.CREATE." + stream,
		"$JS.API.CONSUMER.INFO." + durable, "$JS.API.CONSUMER.CREATE." + durable, "$JS.API.CONSUMER.CREATE." + durable + ".>"}
	rows := map[string][]string{
		"Measure()":                           census,
		"JSRead()":                            append(slices.Clone(census), info),
		"Topology()":                          append(slices.Clone(createOnly), "$JS.API.STREAM.UPDATE."+stream),
		"ClickHouse()":                        {"$JS.API.CONSUMER.INFO." + durable, "$JS.API.CONSUMER.MSG.NEXT." + durable, "$JS.ACK." + durable + ".>"},
		"ConsumerAge()":                       {"$JS.API.CONSUMER.INFO." + durable, "$JS.API.STREAM.MSG.GET." + stream},
		"Operator(held)":                      held,
		"OperatorHeldIn(ENVOY_NOTIFICATIONS)": shared,
	}
	webhook := append(slices.Clone(createOnly), streamNames, topology.CIEventsSubjects)
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, name := range []string{"Listener(" + id + ")", "ListenerHost(" + id + ")", "Host(" + id + ")", "Edge(" + id + ", PRIV)"} {
			rows[name] = []string{streamNames}
		}
		rows["Dispatch("+id+")"] = []string{streamNames, topology.CIEventsSubjects}
		rows["WebhookListener("+id+")"], rows["WebhookListenerHost("+id+")"] = webhook, webhook
	}

	grants := grantTable(t)
	for name := range rows {
		require.Contains(t, grants, name, "grantTable lists no %s, so this walk would not read it", name)
	}
	for name, grant := range grants {
		require.ElementsMatch(t, rows[name], ciEventsReach(grant), "%s reaches the CI events stream by other subjects than its row", name)
	}
	narrowed := []string{info, "$JS.API.CONSUMER.INFO." + durable, streamNames, topology.CIEventsSubjects}
	for _, name := range []string{"WebhookListener(example-hub)", "WebhookListenerHost(example-hub)"} {
		require.ElementsMatch(t, narrowed, ciEventsReach(natsgrant.ForCallout(grants[name])), "%s, narrowed, reaches the CI events stream by other subjects", name)
	}
	for _, name := range []string{"ClickHouse()", "ConsumerAge()"} {
		require.ElementsMatch(t, rows[name], ciEventsReach(natsgrant.ForCallout(grants[name])), "%s, narrowed, lost a call it reads the CI events stream by", name)
	}

	measure := natsgrant.Measure()
	measure.PublishDeny = nil
	listener := natsgrant.Listener("example-hub", storeWords)
	listener.Publish = append(listener.Publish, "$JS.API.STREAM.MSG.GET."+stream)
	prepare := natsgrant.Operator(natsgrant.OperatorPhasePrepare)
	prepare.Publish = append(prepare.Publish, "$JS.API.STREAM.UPDATE."+stream)
	for _, control := range []struct {
		name  string
		grant natsgrant.Permissions
		want  []string
	}{
		{"Measure without its deny", measure, append(slices.Clone(census), info)},
		{"Listener with the stored-message get", listener, []string{streamNames, "$JS.API.STREAM.MSG.GET." + stream}},
		{"the prepare operator with the update", prepare, []string{"$JS.API.STREAM.UPDATE." + stream}},
		{"a deny of a part of the lane", natsgrant.Permissions{Publish: []string{"notifications.>"}, PublishDeny: []string{"notifications.ci.*"}},
			[]string{topology.CIEventsSubjects}},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			require.ElementsMatch(t, control.want, ciEventsReach(control.grant))
		})
	}
}
