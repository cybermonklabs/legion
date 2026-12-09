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

// ciRevisionsStream is the stream of the CI store's revisions, one message for each change of a
// head's record. internal/bus names no constant for it yet, so this test names it by its string.
const ciRevisionsStream = "ENVOY_CI_REVISIONS"

// ciLane is every subject of the CI event lane, notifications.ci.<owner>.<repo>.<kind>.
const ciLane = "notifications.ci.>"

// ciStoreWrites is each subject a write of the CI store or of the revisions stream is sent on: a
// write of a key of the CI store's bucket (bus.CIStateBucket), and, for the bucket's stream and
// for the revisions stream, the JetStream calls that make, change, remove or restore the stream or
// remove its messages. A publish on the revisions' own subjects is not among them, since no name
// of this module says yet which subjects the stream takes.
func ciStoreWrites() []string {
	writes := []string{"$KV." + bus.CIStateBucket + ".>"}
	for _, stream := range []string{"KV_" + bus.CIStateBucket, ciRevisionsStream} {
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

// mayWriteTheCIStore reports whether the row call of grantTable is one of the two grants that may
// write the CI store and the revisions stream, each for its reason:
//   - IntakeProcessor, the grant of webhook intake's processor, which folds every CI observation
//     into the store and publishes each revision: the one writer of CI evidence. It joins the table
//     with the intake programs, so this test names it by its row's prefix;
//   - Operator(held), the operator's grant while a writer hold is set: the deployment's recovery
//     identity, which makes, snapshots and restores the CI store's bucket, and can remove any
//     stream, while the hold refuses every other client. The CI lane and its store admit the
//     authorized management and recovery identities beside their writer, and this is the one.
func mayWriteTheCIStore(call string) bool {
	return strings.HasPrefix(call, "IntakeProcessor(") || call == "Operator(held)"
}

// sessionListenerGrants are the grants, by function name, of the program that serves sessions,
// in each of its modes, and of webhook intake's receiver. None may publish on the CI lane: the
// receiver stores each delivery and publishes no notification, and the processor publishes the CI
// lane in place of the listener. The lane's other publishers' grants, Dispatch's and the hosts',
// are no rule of this test's.
var sessionListenerGrants = []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Edge", "IntakeReceiver"}

// Only webhook intake's processor writes CI evidence: no grant but the processor's and the held
// operator's (mayWriteTheCIStore) may write a key of the CI store or make, change, remove or
// restore its bucket's stream or the revisions stream, and no grant of the listener, in any mode,
// or of intake's receiver may publish on the CI lane. A second writer of the store would fold an
// observation the processor did not, and a revision the processor did not publish would reach the
// store's readers as if it had. It walks every row of grantTable, so a grant added later is held
// to it with no edit here. The controls are a grant of every subject, which reaches each write and
// the lane, and one deny entry over the bucket's keys, which refuses their write alone.
func TestOnlyIntakesProcessorMayWriteTheCIStore(t *testing.T) {
	grants := grantTable(t)
	require.NotEmpty(t, grants, "the grant table lists no grant, so the walk read nothing")
	walked := 0
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		name, _, _ := strings.Cut(call, "(")
		var found []string
		if !mayWriteTheCIStore(call) {
			walked++
			found = append(found, publishReaches(grants[call], ciStoreWrites())...)
		}
		if slices.Contains(sessionListenerGrants, name) {
			found = append(found, publishReaches(grants[call], []string{ciLane})...)
		}
		t.Run(call, func(t *testing.T) {
			if len(found) > 0 {
				t.Errorf("%s writes CI evidence, which only webhook intake's processor may write:\n%s", call, strings.Join(found, "\n"))
			}
		})
	}
	require.NotZero(t, walked, "every row of the grant table may write the CI store, so the walk held none")
	t.Run("control: a grant of every subject reaches each write and the lane", func(t *testing.T) {
		every := natsgrant.Permissions{Publish: []string{">"}}
		require.Len(t, publishReaches(every, ciStoreWrites()), len(ciStoreWrites()))
		require.Len(t, publishReaches(every, []string{ciLane}), 1)
	})
	t.Run("control: a deny entry over the bucket's keys refuses their write alone", func(t *testing.T) {
		denied := natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$KV." + bus.CIStateBucket + ".>"}}
		require.Len(t, publishReaches(denied, ciStoreWrites()), len(ciStoreWrites())-1)
		require.NotEmpty(t, publishReaches(natsgrant.Permissions{Publish: []string{"$KV." + bus.CIStateBucket + ".pr.7"}}, ciStoreWrites()),
			"a publish of one key of the CI store's bucket")
	})
}
