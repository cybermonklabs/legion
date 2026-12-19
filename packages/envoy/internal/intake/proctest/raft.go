//go:build unix

package proctest

import (
	"reflect"
	"sync"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

// HoldRaftViews parks the named streams' Raft loops without changing their
// leaderState or knowledge of a leader. A cut-route former leader can answer a
// message get from its stale store while the other two servers elect and commit.
// This is the unbounded delayed-stepdown case, not a fabricated JetStream response.
// Metadata stays an observer follower, retaining a known leader without campaigning.
// Its mutex stays free: NATS's startup orphan check holds the JetStream mutex while
// calling metadata.Healthy, so parking metadata's mutex would block every API read.
// Like testnats' connection-lock fixture, it reads a dependency's private lock
// through checked reflection and fails by name if that dependency changes.
func HoldRaftViews(t *testing.T, srv *natsserver.Server, streams ...string) func() {
	t.Helper()
	detail, err := srv.JszAccount(&natsserver.JSzOptions{Account: "$G", Streams: true, RaftGroups: true})
	if err != nil {
		t.Fatal(err)
	}
	groups := make(map[string]string, len(detail.Streams))
	for _, info := range detail.Streams {
		groups[info.Name] = info.RaftGroup
	}
	// nats-server v2.15.1's private defaultMetaGroupName.
	const metadataGroup = "_meta_"
	groups[metadataGroup] = metadataGroup
	server := reflect.ValueOf(srv).Elem()
	muField, nodesField := server.FieldByName("rnMu"), server.FieldByName("raftNodes")
	if !muField.IsValid() || muField.Type() != reflect.TypeFor[sync.RWMutex]() || !nodesField.IsValid() || nodesField.Type() != reflect.TypeFor[map[string]natsserver.RaftNode]() {
		t.Fatal("nats-server Server has no rnMu sync.RWMutex and raftNodes map[string]RaftNode (server/server.go)")
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	var releases []func()
	for _, stream := range append([]string{metadataGroup}, streams...) {
		group := groups[stream]
		if group == "" {
			t.Fatalf("no raft group of %s", stream)
		}
		mu.RLock()
		nodes := *(*map[string]natsserver.RaftNode)(unsafe.Pointer(nodesField.UnsafeAddr()))
		node := nodes[group]
		mu.RUnlock()
		if node == nil {
			t.Fatalf("no raft node of %s", stream)
		}
		if stream == metadataGroup {
			observing := node.IsObserver()
			node.SetObserver(true)
			release := sync.OnceFunc(func() { node.SetObserver(observing) })
			t.Cleanup(release)
			releases = append(releases, release)
			if node.Leader() {
				if err := node.StepDown(); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Until(t, "metadata to follow a leader on another member", func() (string, bool) {
				leader := node.GroupLeader()
				return leader, !node.Leader() && !node.Leaderless() && leader != node.ID()
			})
			continue
		}
		lock, ok := node.(interface {
			TryLock() bool
			Unlock()
		})
		if !ok {
			t.Fatalf("raft group %s has no embedded lock (server/raft.go)", group)
		}
		testwait.Until(t, "the fixture to take "+stream+"'s raft lock", func() (bool, bool) { held := lock.TryLock(); return held, held })
		if node.Leaderless() {
			lock.Unlock()
			t.Fatalf("%s has no known leader", stream)
		}
		var once sync.Once
		release := func() { once.Do(lock.Unlock) }
		t.Cleanup(release)
		releases = append(releases, release)
	}
	return func() {
		for _, release := range releases {
			release()
		}
	}
}
