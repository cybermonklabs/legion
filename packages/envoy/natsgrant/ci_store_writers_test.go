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
	"github.com/sjawhar/envoy/natsgrant"
)

// The names of the CI evidence contract (package cievidence) that this test needs and no package
// of this module holds yet. Each is written out as its string, and its comment names the
// cievidence name it equals.
const (
	// ciEvidenceBucket is the bucket of the CI evidence store, which holds each head's evidence
	// record apart from the CI store's bucket (cievidence.EvidenceBucketName).
	ciEvidenceBucket = "envoy_ci_evidence"
	// ciRevisionsStream is the stream of the revisions of each head's record, one message for each
	// change of it (cievidence.RevisionsStream).
	ciRevisionsStream = "ENVOY_CI_REVISIONS"
	// ciRevisionsSubjects is every subject the revisions stream takes, one for each head
	// (cievidence.RevisionsSubjects).
	ciRevisionsSubjects = "envoy.ci.revisions.>"
	// ciAskKeys is the subject of every read request's key in the CI store's bucket
	// (bus.CIStateBucket): the keys under cievidence's askKeyPrefix, ci.ask.
	ciAskKeys = "$KV." + bus.CIStateBucket + ".ci.ask.>"
)

// ciLane is every subject of the CI event lane, notifications.ci.<owner>.<repo>.<kind>.
const ciLane = "notifications.ci.>"

// ciStoreWrites is each subject a write of CI evidence or settlement state is sent on: a write of
// any key of the CI store's bucket (bus.CIStateBucket), which holds each pull request's CI record,
// or of the evidence bucket; a publish on the revisions stream's subjects; and, for each bucket's
// stream and for the revisions stream, the JetStream calls that make, change, remove or restore the
// stream or remove its messages. The keys of the CI store's bucket hold the read requests' keys
// too, which are no write (ciStoreWritesOf).
func ciStoreWrites() []string {
	writes := []string{"$KV." + bus.CIStateBucket + ".>", "$KV." + ciEvidenceBucket + ".>", ciRevisionsSubjects}
	for _, stream := range []string{"KV_" + bus.CIStateBucket, "KV_" + ciEvidenceBucket, ciRevisionsStream} {
		writes = append(writes,
			"$JS.API.STREAM.CREATE."+stream,
			"$JS.API.STREAM.UPDATE."+stream,
			"$JS.API.STREAM.DELETE."+stream,
			"$JS.API.STREAM.PURGE."+stream,
			"$JS.API.STREAM.MSG.DELETE."+stream,
			"$JS.API.STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
	}
	return writes
}

// publishReaches is each way grant can publish a subject of targets: a publish allow entry that
// collides with it by nats-server's own rule for two subjects one literal subject could both match
// (SubjectsCollide), unless a deny entry refuses every subject of it.
func publishReaches(grant natsgrant.Permissions, targets []string) []string {
	var found []string
	for _, target := range targets {
		if slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return bus.SubjectContains(deny, target) }) {
			continue
		}
		for _, allow := range grant.Publish {
			if natsserver.SubjectsCollide(allow, target) {
				found = append(found, fmt.Sprintf("publishes %s, which reaches %s", allow, target))
			}
		}
	}
	return found
}

// ciStoreWritesOf is each way grant can write CI evidence or settlement state: publishReaches of
// ciStoreWrites, with every publish allow entry that lies wholly inside the read requests' keys
// (ciAskKeys) left out. Dispatch asks for a head's evidence for its backfill by creating that
// head's key there, and reads the key's last value when the create is refused: the key is a
// request, not evidence or settlement state. An entry that only overlaps those keys is a write all
// the same: $KV.envoy_ci_state.ci.> can write every key under ci., not only the requests', and
// $KV.envoy_ci_state.> every key of the bucket, each pull request's record among them. The
// evidence bucket has no such keys, so any of its keys is a write.
func ciStoreWritesOf(grant natsgrant.Permissions) []string {
	writes := grant
	writes.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(allow string) bool {
		return bus.SubjectContains(ciAskKeys, allow)
	})
	return publishReaches(writes, ciStoreWrites())
}

// isProcessorGrant reports whether the row call of grantTable is the grant of webhook intake's
// processor, which folds every CI observation into the stores and publishes each revision: the one
// serving grant that writes CI evidence and settlement state. It joins the table with the intake
// programs, so this test names it by its row's prefix.
func isProcessorGrant(call string) bool {
	return strings.HasPrefix(call, "IntakeProcessor(")
}

// isProvisioningGrant reports whether a grantTable row names a provisioning or recovery grant.
// It includes the operator's grant (Operator) in each phase of the writer hold.
// In the held phase, the operator makes, changes, removes, snapshots and restores the CI
// store's bucket while the hold refuses every other client.
// It includes the writer hold's probe (HoldProbe), which only shows whether the hub admits
// a connection.
// It also includes the topology service's grant, Topology().
// The provisioning Job uses it to make and update the stores of topology.Declared(),
// including ENVOY_CI_REVISIONS.
// The broker (internal/cipher/natscallout) answers it only for a topology service entry.
// That entry's token reaches no serving process.
// TestTheTopologyGrantChangesOnlyTheDeclaredStreams holds Topology()'s publish list entry for entry.
// TestOperatorIsExactly holds the operator's and the probe's lists entry for entry.
// A subject added to any of these grants fails in those tests rather than here.
func isProvisioningGrant(call string) bool {
	return strings.HasPrefix(call, "Operator(") || call == "HoldProbe()" || call == "Topology()"
}

// sessionListenerGrants are the grants, by function name, of the program that serves sessions,
// in each of its modes, and of webhook intake's receiver. None may publish on the CI lane: the
// receiver stores each delivery and publishes no notification, and the processor publishes the CI
// lane in place of the listener. The lane's other publishers' grants, Dispatch's and the hosts',
// are no rule of this test's.
var sessionListenerGrants = []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Edge", "IntakeReceiver"}

// Only webhook intake's processor writes CI evidence: no serving grant but the processor's may
// write a key of the CI store's bucket or of the evidence bucket, make, change, remove or restore
// either bucket's stream or the revisions stream, or publish a revision (ciStoreWritesOf), and no
// grant of the listener, in any mode, or of intake's receiver may publish on the CI lane. A second
// writer would fold an observation the processor did not, and a revision the processor did not
// publish would reach the stores' readers as if it had. A read request is not a write: Dispatch
// keeps the put of a key under ci.ask. and the reads of that key and of the bucket stream's info,
// none of which can write an evidence or a settlement key, so this test holds the evidence to one
// writer without refusing a request. An Edge grant is held for the writes it takes from the
// listener's grant like any other.
//
// It walks every serving grant of grantTable, so a grant added later is held to it with no edit
// here. The operator's, hold probe's and topology Job's grants are provisioning and recovery,
// not serving grants.
// They stay out of the walk (isProvisioningGrant). The controls are a grant of every subject,
// which reaches each write and the lane; Dispatch's request-only calls, which write nothing; a
// settlement key, keys wider than the read requests', an evidence key and the revisions' subjects,
// each a write; and one deny entry over a bucket's keys, which refuses that bucket's write alone.
func TestOnlyIntakesProcessorMayWriteTheCIStore(t *testing.T) {
	grants := grantTable(t)
	require.NotEmpty(t, grants, "the grant table lists no grant, so the walk read nothing")
	walked := 0
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		if isProvisioningGrant(call) {
			continue
		}
		name, _, _ := strings.Cut(call, "(")
		var found []string
		if !isProcessorGrant(call) {
			walked++
			found = append(found, ciStoreWritesOf(grants[call])...)
		}
		if slices.Contains(sessionListenerGrants, name) {
			found = append(found, publishReaches(grants[call], []string{ciLane})...)
		}
		t.Run(call, func(t *testing.T) {
			if len(found) > 0 {
				t.Errorf("%s writes CI evidence or publishes on the CI lane, which only webhook intake's processor may do:\n%s", call, strings.Join(found, "\n"))
			}
		})
	}
	require.NotZero(t, walked, "every serving grant of the grant table is the processor's, so the walk held none")
	t.Run("control: a grant of every subject reaches each write and the lane", func(t *testing.T) {
		every := natsgrant.Permissions{Publish: []string{">"}}
		require.Len(t, ciStoreWritesOf(every), len(ciStoreWrites()))
		require.Len(t, publishReaches(every, []string{ciLane}), 1)
	})
	t.Run("control: Dispatch's request-only calls write no evidence or settlement key", func(t *testing.T) {
		requests := natsgrant.Permissions{Publish: []string{
			"$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket,
			ciAskKeys,
			"$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + "." + ciAskKeys,
			"$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket,
		}}
		require.Empty(t, ciStoreWritesOf(requests))
		require.Len(t, publishReaches(requests, ciStoreWrites()), 1,
			"without the read requests' exception the put of a request alone reaches the CI store's keys: the exception, not a gap in the writes, lets it pass")
	})
	t.Run("control: a settlement key, or keys wider than the read requests', is a write", func(t *testing.T) {
		for _, allow := range []string{
			"$KV." + bus.CIStateBucket + ".>",
			"$KV." + bus.CIStateBucket + ".ci.>",
			"$KV." + bus.CIStateBucket + ".example-org.example-repo.pr42.0123abcd",
		} {
			require.NotEmpty(t, ciStoreWritesOf(natsgrant.Permissions{Publish: []string{allow}}), "a publish of %s", allow)
		}
	})
	t.Run("control: an evidence key, or the revisions' subjects, is a write", func(t *testing.T) {
		for _, allow := range []string{
			"$KV." + ciEvidenceBucket + ".example-org.example-repo.0123abcd",
			"$KV." + ciEvidenceBucket + ".ci.ask.example-org.example-repo.0123abcd",
			ciRevisionsSubjects,
		} {
			require.NotEmpty(t, ciStoreWritesOf(natsgrant.Permissions{Publish: []string{allow}}), "a publish of %s", allow)
		}
	})
	t.Run("control: a deny entry over one bucket's keys refuses that bucket's write alone", func(t *testing.T) {
		for _, bucket := range []string{bus.CIStateBucket, ciEvidenceBucket} {
			denied := natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$KV." + bucket + ".>"}}
			require.Len(t, ciStoreWritesOf(denied), len(ciStoreWrites())-1, "a deny of the keys of %s", bucket)
		}
	})
}
