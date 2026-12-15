package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// Every grant of grantTable, and each machine-id grant built for a dotted id (evidenceGrantTable),
// reaches exactly its listed routes of the CI evidence bucket, by nats-server's collision rule, so
// a wildcard counts and a lost entry fails as a new one does.
// Payload routes belong only to the two readers, with their calls, and to Topology, which makes the
// declared row. The metadata and management routes listed for other grants are the reach they
// already hold over every stream. Two indirect routes stay outside this matrix. A grant that can
// create or update a stream outside the table can source this bucket into that stream until the
// production cut that takes every stream create and update from the serving grants. In the single
// account $G, any JetStream request can name a reply subject a stream captures (operatorReleased's
// comment).
func TestOnlyTheWebhookListenerAndDispatchReachTheEvidenceBucket(t *testing.T) {
	routes := []struct {
		class, name, subject string
		subscribe            bool
	}{
		{"payload", "key subscription", "$KV.envoy_ci_evidence.>", true},
		{"payload", "key write", "$KV.envoy_ci_evidence.>", false},
		{"payload", "unnamed consumer create", "$JS.API.CONSUMER.CREATE.KV_envoy_ci_evidence", false},
		{"payload", "named consumer create", "$JS.API.CONSUMER.CREATE.KV_envoy_ci_evidence.*", false},
		{"payload", "filtered consumer create", "$JS.API.CONSUMER.CREATE.KV_envoy_ci_evidence.*.>", false},
		{"payload", "durable consumer create", "$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_ci_evidence.*", false},
		{"payload", "pull", "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_ci_evidence.*", false},
		{"payload", "stored-message get", "$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence", false},
		{"payload", "direct get", "$JS.API.DIRECT.GET.KV_envoy_ci_evidence", false},
		{"payload", "subject direct get", "$JS.API.DIRECT.GET.KV_envoy_ci_evidence.>", false},
		{"payload", "snapshot", "$JS.API.STREAM.SNAPSHOT.KV_envoy_ci_evidence", false},
		{"payload", "snapshot acknowledgement", "$JS.SNAPSHOT.ACK.KV_envoy_ci_evidence.>", false},
		{"payload", "restore", "$JS.API.STREAM.RESTORE.KV_envoy_ci_evidence", false},
		{"payload", "restore chunk", "$JS.SNAPSHOT.RESTORE.KV_envoy_ci_evidence.*", false},
		{"payload", "stream create", "$JS.API.STREAM.CREATE.KV_envoy_ci_evidence", false},
		{"payload", "stream update", "$JS.API.STREAM.UPDATE.KV_envoy_ci_evidence", false},
		{"metadata", "stream info", "$JS.API.STREAM.INFO.KV_envoy_ci_evidence", false},
		{"metadata", "stream names", "$JS.API.STREAM.NAMES", false},
		{"metadata", "stream list", "$JS.API.STREAM.LIST", false},
		{"metadata", "consumer names", "$JS.API.CONSUMER.NAMES.KV_envoy_ci_evidence", false},
		{"metadata", "consumer list", "$JS.API.CONSUMER.LIST.KV_envoy_ci_evidence", false},
		{"metadata", "consumer info", "$JS.API.CONSUMER.INFO.KV_envoy_ci_evidence.*", false},
		{"management", "stream delete", "$JS.API.STREAM.DELETE.KV_envoy_ci_evidence", false},
		{"management", "stream purge", "$JS.API.STREAM.PURGE.KV_envoy_ci_evidence", false},
		{"management", "message delete", "$JS.API.STREAM.MSG.DELETE.KV_envoy_ci_evidence", false},
		{"management", "consumer delete", "$JS.API.CONSUMER.DELETE.KV_envoy_ci_evidence.*", false},
		{"management", "stream step-down", "$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_ci_evidence", false},
		{"management", "consumer step-down", "$JS.API.CONSUMER.LEADER.STEPDOWN.KV_envoy_ci_evidence.*", false},
		{"management", "flow control", "$JS.FC.KV_envoy_ci_evidence.>", false},
		{"management", "acknowledgement", "$JS.ACK.KV_envoy_ci_evidence.>", false},
	}
	listener := []string{"metadata:stream names"}
	webhook := []string{
		"payload:key write", "payload:named consumer create", "payload:filtered consumer create",
		"payload:stored-message get", "payload:subject direct get", "metadata:stream info",
		"metadata:stream names", "management:consumer delete", "management:flow control",
	}
	monitor := []string{
		"metadata:stream info", "metadata:stream names", "metadata:stream list",
		"metadata:consumer names", "metadata:consumer list", "metadata:consumer info",
	}
	want := map[string][]string{
		"Listener": listener, "ListenerHost": listener, "Host": listener, "Edge": listener,
		"WebhookListener": webhook, "WebhookListenerHost": webhook,
		"Dispatch": {"payload:key write", "payload:stored-message get", "metadata:stream info", "metadata:stream names"},
		"Measure":  monitor, "JSRead": monitor,
		"Topology":           {"payload:stream create", "payload:stream update", "metadata:stream info"},
		"Operator(held)":     {"metadata:stream names", "metadata:stream list", "metadata:consumer list", "management:stream delete", "management:consumer delete"},
		"Operator(released)": {}, "Operator(prepare)": {}, "SessionPattern": {}, "Session": {},
		"Daemon": {}, "StepDown": {}, "OSSVFind": {}, "OSSVFindConsumers": {}, "HoldProbe": {}, "ProofFrontier": {},
	}
	walked := map[string]bool{}
	for name, grant := range evidenceGrantTable(t) {
		key, _, _ := strings.Cut(name, "(")
		if key == "Operator" {
			key = name
		}
		walked[key] = true
		t.Run(name, func(t *testing.T) {
			expected, named := want[key]
			require.True(t, named, "no expected route set for %s", name)
			var got []string
			for _, route := range routes {
				if evidenceRouteReached(t, grant, route.subject, route.subscribe) {
					got = append(got, route.class+":"+route.name)
				}
			}
			require.ElementsMatch(t, expected, got, "%s's evidence routes", name)
		})
	}
	for key := range want {
		require.True(t, walked[key], "grantTable holds no %s row", key)
	}
	t.Run("control: a broad grant and a covering deny", func(t *testing.T) {
		for _, route := range routes {
			grant := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"> queue"}}
			require.True(t, evidenceRouteReached(t, grant, route.subject, route.subscribe), "%s", route.name)
			grant.PublishDeny = []string{route.subject}
			grant.SubscribeDeny = []string{route.subject + " queue"}
			require.False(t, evidenceRouteReached(t, grant, route.subject, route.subscribe), "%s", route.name)
		}
		key := "$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.key"
		grant := natsgrant.Permissions{Publish: []string{key}}
		require.True(t, evidenceRouteReached(t, grant, "$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.>", false))
		grant.PublishDeny = []string{key}
		require.False(t, evidenceRouteReached(t, grant, "$JS.API.DIRECT.GET.KV_envoy_ci_evidence.$KV.envoy_ci_evidence.>", false),
			"an allow entry its deny covers whole reaches nothing")
	})
}

// evidenceRouteReached reports whether grant reaches subject in one direction: an allow entry
// collides with it and no deny entry covers it. An allow entry that a deny entry covers whole is
// refused by the server, so it reaches nothing.
func evidenceRouteReached(t *testing.T, grant natsgrant.Permissions, subject string, subscribe bool) bool {
	t.Helper()
	allow, deny := grant.Publish, grant.PublishDeny
	if subscribe {
		plain := withoutQueueGroups(t, grant)
		allow, deny = plain.Subscribe, plain.SubscribeDeny
	}
	if admits(deny, subject) {
		return false
	}
	allowed := slices.DeleteFunc(slices.Clone(allow), func(entry string) bool { return admits(deny, entry) })
	return len(collisions(natsgrant.Permissions{Publish: allowed}, []string{subject})) > 0
}

// withoutQueueGroups is grant with each subscribe entry's queue group cut off. An entry with a
// queue group admits only that group, so a refusal check that reads it without the group is the
// stricter one.
func withoutQueueGroups(t *testing.T, grant natsgrant.Permissions) natsgrant.Permissions {
	t.Helper()
	plain := func(entries []string) []string {
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			fields := strings.Fields(entry)
			require.NotEmpty(t, fields, "blank subscribe entry")
			out = append(out, fields[0])
		}
		return out
	}
	grant.Subscribe = plain(grant.Subscribe)
	grant.SubscribeDeny = plain(grant.SubscribeDeny)
	return grant
}

// The machine-id rows of grantTable name ids with no dot. A BROKER_NATS_SERVICES entry may name a
// dotted one, which each grant spells as one token, so the evidence matrices walk such an id too.
func evidenceGrantTable(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	grants := grantTable(t)
	const id = "host.example.internal"
	grants["Listener("+id+")"] = natsgrant.Listener(id)
	grants["WebhookListener("+id+")"] = natsgrant.WebhookListener(id)
	grants["WebhookListenerHost("+id+")"] = natsgrant.WebhookListenerHost(id)
	grants["ListenerHost("+id+")"] = natsgrant.ListenerHost(id)
	grants["Dispatch("+id+")"] = natsgrant.Dispatch(id)
	grants["Host("+id+")"] = natsgrant.Host(id)
	grants["Edge("+id+", PRIV)"] = edge(t, id, "PRIV")
	return grants
}

// Only the webhook listener's two grants subscribe the listener's evidence prefix, and only
// Dispatch's subscribes Dispatch's. A reply under a prefix, a request mux's subscription and the
// whole prefix are each admitted by its reader's grant. Every other grant admits none of them and
// overlaps none, the other reader's grant, Host, Edge, Daemon and each session's grant among them.
// Both readers keep _INBOX.> for their other connections.
func TestEachEvidenceReaderSubscribesOnlyItsOwnPrefix(t *testing.T) {
	for name, grant := range evidenceGrantTable(t) {
		t.Run(name, func(t *testing.T) {
			fn, _, _ := strings.Cut(name, "(")
			webhook := fn == "WebhookListener" || fn == "WebhookListenerHost"
			dispatch := fn == "Dispatch"
			plain := withoutQueueGroups(t, grant)
			for _, reader := range []struct {
				prefix string
				owns   bool
			}{
				{"_INBOX_envoy._listener_ci_evidence", webhook},
				{"_INBOX_envoy._dispatch_ci_evidence", dispatch},
			} {
				for _, suffix := range []string{".Fq3kZ.7", ".Fq3kZ.*", ".>"} {
					subject := reader.prefix + suffix
					require.Equal(t, reader.owns, subscribes(t, plain, subject), "%s subscribe %s", name, subject)
					if !reader.owns {
						require.False(t, evidenceRouteReached(t, grant, subject, true), "%s overlaps %s", name, subject)
					}
				}
			}
			if webhook || dispatch {
				require.True(t, subscribes(t, plain, "_INBOX.>"), "%s still needs its other connections' replies", name)
			}
		})
	}
}
