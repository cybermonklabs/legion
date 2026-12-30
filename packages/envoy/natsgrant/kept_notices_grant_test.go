package natsgrant_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

type keptNoticeCall struct {
	name, subject string
	holders       []string
}

func keptNoticeMismatches(table map[string]natsgrant.Permissions, call keptNoticeCall) []string {
	var wrong []string
	for name, grant := range table {
		fn, _, _ := strings.Cut(name, "(")
		if publishes(grant, call.subject) != slices.Contains(call.holders, fn) {
			wrong = append(wrong, name)
		}
	}
	slices.Sort(wrong)
	return wrong
}

func keptNoticeEntries(grant natsgrant.Permissions) []string {
	var held []string
	for _, entry := range grant.Publish {
		if strings.HasPrefix(entry, topology.KeptNoticesSubjectPrefix) || strings.Contains(entry, topology.KeptNoticesStream) {
			held = append(held, entry)
		}
	}
	return held
}

// Every grant natsgrant.Grants builds is held to the calls of ENVOY_KEPT_NOTICES: the sets built on
// the listener grant publish a notice and make no other call of the stream, the role service's
// storage identity publishes an expiry notice alone, Dispatch alone pulls and
// acknowledges its durable and creates it on the subject that names no filter token, and the
// topology Job's grant makes the stream and the durable. The controls break the table on purpose:
// an edge grant given the publish and a Dispatch grant without the pull each fail the walk by name.
func TestOnlyTheListenerSetsAndTheRoleServicePublishAKeptNoticeAndOnlyDispatchPullsOne(t *testing.T) {
	const durable = topology.KeptNoticesStream + "." + topology.KeptNoticesDurable
	listeners := []string{"Listener", "ListenerHost", "Host", "WebhookListener", "WebhookListenerHost", "Dispatch"}
	expiry := keptNoticeCall{"an expiry notice", topology.KeptNoticesSubjectPrefix + "expired.example-role", append(slices.Clone(listeners), "RoleStorage")}
	pull := keptNoticeCall{"the durable's pull", "$JS.API.CONSUMER.MSG.NEXT." + durable, []string{"Dispatch"}}
	calls := []keptNoticeCall{
		expiry,
		{"a given-up notice", topology.KeptNoticesSubjectPrefix + "given-up.example-role", listeners},
		pull,
		{"an acknowledgement of the durable", "$JS.ACK." + durable + ".1.7.7.1766640000000000000.0", []string{"Dispatch"}},
		{"the durable's create", "$JS.API.CONSUMER.CREATE." + durable, []string{"Dispatch", "Topology"}},
		{"the durable's create with a filter token", "$JS.API.CONSUMER.CREATE." + durable + "." + expiry.subject, []string{"Topology"}},
		{"the durable's info", "$JS.API.CONSUMER.INFO." + durable, []string{"Dispatch", "Topology", "Measure", "JSRead"}},
		{"the stream's info", "$JS.API.STREAM.INFO." + topology.KeptNoticesStream, []string{"Topology", "Measure", "JSRead"}},
		{"the stream's stored-message get", "$JS.API.STREAM.MSG.GET." + topology.KeptNoticesStream, nil},
		{"the stream's create", "$JS.API.STREAM.CREATE." + topology.KeptNoticesStream, []string{"Topology"}},
		{"control: a subject outside the family", "envoy.kept.noticesX.expired.example-role", nil},
	}
	table := grantTable(t)
	var built []string
	for name := range table {
		fn, _, _ := strings.Cut(name, "(")
		built = append(built, fn)
	}
	require.Subset(t, built, append([]string{"Edge", "Topology", "Measure", "JSRead"}, listeners...), "the grants the walk reads")
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			require.Empty(t, keptNoticeMismatches(table, call), "the grants that publish %s are not %q", call.subject, call.holders)
		})
	}
	t.Run("the calls of the stream each grant holds", func(t *testing.T) {
		for name, grant := range table {
			fn, _, _ := strings.Cut(name, "(")
			var want []string
			switch {
			case fn == "Dispatch":
				want = []string{topology.KeptNoticesSubjects, "$JS.API.CONSUMER.INFO." + durable, "$JS.API.CONSUMER.CREATE." + durable,
					"$JS.API.CONSUMER.MSG.NEXT." + durable, "$JS.ACK." + durable + ".>"}
			case slices.Contains(listeners, fn):
				want = []string{topology.KeptNoticesSubjects}
			case fn == "RoleStorage":
				want = []string{topology.KeptNoticesSubjectPrefix + "expired.*", topology.KeptNoticesSubjectPrefix + "expired.*.*"}
			case fn == "Topology":
				want = []string{"$JS.API.STREAM.INFO." + topology.KeptNoticesStream, "$JS.API.STREAM.CREATE." + topology.KeptNoticesStream,
					"$JS.API.STREAM.UPDATE." + topology.KeptNoticesStream, "$JS.API.CONSUMER.INFO." + durable,
					"$JS.API.CONSUMER.CREATE." + durable, "$JS.API.CONSUMER.CREATE." + durable + ".>"}
			}
			require.Equal(t, want, keptNoticeEntries(grant), "%s's calls of %s", name, topology.KeptNoticesStream)
		}
	})
	t.Run("control: a grant that gains the publish or loses the pull fails the walk", func(t *testing.T) {
		broken := maps.Clone(table)
		var edgeName, dispatchName string
		for name := range table {
			switch {
			case strings.HasPrefix(name, "Edge(") && edgeName == "":
				edgeName = name
			case strings.HasPrefix(name, "Dispatch(") && dispatchName == "":
				dispatchName = name
			}
		}
		require.NotEmpty(t, edgeName, "the table holds no edge grant")
		require.NotEmpty(t, dispatchName, "the table holds no Dispatch grant")
		edge := broken[edgeName]
		edge.Publish = append(slices.Clone(edge.Publish), topology.KeptNoticesSubjects)
		broken[edgeName] = edge
		dispatch := broken[dispatchName]
		dispatch.Publish = slices.DeleteFunc(slices.Clone(dispatch.Publish), func(entry string) bool { return entry == pull.subject })
		require.Len(t, dispatch.Publish, len(table[dispatchName].Publish)-1, "%s holds no %s to take out", dispatchName, pull.subject)
		broken[dispatchName] = dispatch
		require.Equal(t, []string{edgeName}, keptNoticeMismatches(broken, expiry))
		require.Equal(t, []string{dispatchName}, keptNoticeMismatches(broken, pull))
		require.Empty(t, keptNoticeMismatches(table, expiry), "the clone changed the table it was taken from")
	})
}
