//go:build odatrace

package hooktest

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A restart of every member (forcedorder.Servers.Restart) can start one whose Raft messages all go
// nowhere, as nats-server v2.10.29 can (testnats.Cluster.AwaitReady says how). Restarted, such a
// member is counted online by the meta leader and current by its own recovered log, so it passes
// every other check of the cluster's wait, while no leader ever hears it acknowledge an append, and
// once it campaigns it turns away every leader's appends and stores nothing more. Held here: the
// start of the last member Restart starts that Campaign does not start first (not the least peer
// ID), at SystemAccountStore until its send queue has registered (SendQRegistered), which leaves
// the queue's client with no account. That member hears each group's new leader before its own
// election timeout, so it stays a quiet follower, and only the wait for every member to be heard
// since its start finds it. The restart returns with every copy of the stream current with its
// leader, and every copy stores a message published after it. The control: the member's first
// start after the mark registered its send queue with no account.
func TestForcedOrderARestartReturnsWithEveryCopyHeardByItsLeader(t *testing.T) {
	if ok, why := testnats.SystemAccountStore.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.SystemAccountStore, why)
	}
	servers := forcedorder.Start(t, forcedorder.Topologies[2])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "MUTE", Subjects: []string{"mute.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := js.Publish("mute.before", nil); err != nil {
		t.Fatalf("publish before the restart: %v", err)
	}
	servers.AwaitEveryCopyStored(t, conn, "MUTE")
	ids := make([]string, len(servers.Servers))
	for i, member := range servers.Servers {
		ids[i] = metaPeerID(t, member)
	}
	mute := servers.Servers[len(ids)-1]
	if ids[len(ids)-1] == slices.Min(ids) {
		mute = servers.Servers[len(ids)-2]
	}

	mark := servers.Hooks.Mark()
	hold := servers.Hooks.Hold(testnats.SystemAccountStore, testnats.OnServer(mute), testnats.After(mark))
	registered := func() []testnats.Event {
		return servers.Hooks.Events(testnats.SendQRegistered, testnats.OnServer(mute), testnats.After(mark))
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	// The hold pauses the member's Start, and so the test's goroutine, which Restart starts it on:
	// the release comes from here, once the send queue's goroutine has registered.
	go func() {
		for len(registered()) == 0 {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
		hold.Release()
	}()
	conn = servers.Restart(t, "MUTE")
	if starts := registered(); len(starts) == 0 || starts[0].Account != "" {
		t.Fatalf("control: %s's send queue registered %v after the mark, want its first registration with no account", mute.Name(), starts)
	}

	js, err = conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream after the restart: %v", err)
	}
	info, err := js.StreamInfo("MUTE")
	if err != nil {
		t.Fatalf("read the stream after the restart: %v", err)
	}
	for _, peer := range info.Cluster.Replicas {
		if !peer.Current {
			t.Fatalf("the restart returned with the stream's copy on %s not current with its leader %s (active %s ago); %s started with its send queue's client registered with no account",
				peer.Name, info.Cluster.Leader, peer.Active, mute.Name())
		}
	}
	ack, err := js.Publish("mute.after", nil)
	if err != nil {
		t.Fatalf("publish after the restart: %v", err)
	}
	servers.Cluster.AwaitStreamStored(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, "MUTE", 3, ack.Sequence)
}

// metaPeerID is the ID member goes by in every Raft group it is in, read from its meta group
// (/raftz).
func metaPeerID(t *testing.T, member *testnats.Server) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, member.MonitorURL()+"/raftz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read %s's Raft groups: %v", member.Name(), err)
	}
	defer resp.Body.Close()
	var accounts map[string]map[string]struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&accounts); err != nil {
		t.Fatalf("decode %s's Raft groups: %v", member.Name(), err)
	}
	id := accounts[natsserver.DEFAULT_SYSTEM_ACCOUNT]["_meta_"].ID
	if id == "" {
		t.Fatalf("%s's Raft groups name no meta group: %v", member.Name(), accounts)
	}
	return id
}
