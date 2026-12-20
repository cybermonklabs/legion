package envoyload

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// killTestOwners is the owner records of partitions 0 to n-1, holders[p] each, with router as the
// holder of owner.router, none where it is empty.
func killTestOwners(router string, holders ...string) map[string]string {
	owners := map[string]string{}
	for p, holder := range holders {
		owners[store.OwnerKey(uint32(p))] = holder
	}
	if router != "" {
		owners[store.OwnerKey(store.RouterSlot)] = router
	}
	return owners
}

// The read-once arm's two named kills take the router's replica and the replica that holds the
// larger partition share, each in its own run: the partition kill takes the replica with the most
// owner.<p> keys, a replica that holds no owner.router on a tie, and each kill records the role it
// took its target for and whether that replica held the other role too, as where one replica holds
// both and the partition run's kill takes both. The scanning arm's partition kill keeps its target,
// the owner of the most recipients in flight. A target no running replica is fails.
func TestTheReadOnceArmsKillsTakeTheRouterAndTheLargerPartitionShare(t *testing.T) {
	t.Parallel()
	running := []ReplicaProcess{{InstanceID: "fanoutproto-0"}, {InstanceID: "fanoutproto-1"}}
	a, b := "fanoutproto-0", "fanoutproto-1"
	for _, row := range []struct {
		name     string
		layout   string
		owner    string
		owners   map[string]string
		weight   map[string]int
		target   string
		heldBoth bool
		affected []uint32
	}{
		{"the router arm's partition kill, the larger share apart from the router", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(b, a, a, a, b), nil, a, false, []uint32{0, 1, 2}},
		{"the router arm's router kill, apart from the larger share", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(b, a, a, a, b), nil, b, false, []uint32{0, 1, 2, 3}},
		{"the router arm's partition kill, of the replica that also routes", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(a, a, a, a, b), nil, a, true, []uint32{0, 1, 2, 3}},
		{"the router arm's router kill, of the replica that also holds the larger share", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(a, a, a, a, b), nil, a, true, []uint32{0, 1, 2, 3}},
		{"the router arm's partition kill on a tie takes the replica that does not route", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(a, a, a, b, b), nil, b, false, []uint32{2, 3}},
		{"the router arm's router kill on a tie", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(a, a, a, b, b), nil, a, false, []uint32{0, 1, 2, 3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			kill, err := killTargetOf(row.layout, row.owner, 4, row.owners, running, row.weight)
			if err != nil {
				t.Fatal(err)
			}
			if kill.target != row.target || kill.role != row.owner || kill.heldOtherRole != row.heldBoth || !slices.Equal(kill.affected, row.affected) {
				t.Errorf("the kill is %+v, want %s for the role %s, holding the other %t, affecting %v", kill, row.target, row.owner, row.heldBoth, row.affected)
			}
		})
	}

	// On the scanning arm the target owns the partitions of the most recipients in flight, which the
	// replica with fewer partitions does here.
	heavy := "session-heavy"
	p := native.FanoutPartition(heavy, 4)
	holders := []string{a, a, a, a}
	holders[p] = b
	kill, err := killTargetOf(NativeLayoutScan, killOwnerPartitions, 4, killTestOwners("", holders...), running, map[string]int{heavy: 5})
	if err != nil {
		t.Fatal(err)
	}
	if kill.target != b || kill.heldOtherRole || !slices.Equal(kill.affected, []uint32{p}) {
		t.Errorf("the scanning arm's kill is %+v, want %s, the owner of the recipients in flight, alone", kill, b)
	}

	if _, err := killTargetOf(NativeLayoutRouter, killOwnerRouter, 4, killTestOwners("fanoutproto-9", a, a, b, b), running, nil); err == nil || !strings.Contains(err.Error(), "no running fanoutproto replica") {
		t.Errorf("a router held by no running replica answers %v, want a refusal", err)
	}
}

// Before a native kill, each other running replica's delay proxies start keeping the requests its
// program sends, and after the takeover's window the driver takes them by replica: here the
// survivor's mailbox fence delete through its proxy, with the time the proxy read the server's
// answer. The killed replica's proxies are asked for nothing.
func TestAKillsSurvivorsRecordTheTakeoversRequests(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	answered := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				lines := bufio.NewReader(conn)
				for {
					line, err := lines.ReadString('\n')
					if err != nil {
						return
					}
					if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "PUB" {
						_, _ = lines.ReadString('\n')
						_, _ = io.WriteString(conn, "MSG "+fields[2]+" 1 2\r\n{}\r\n")
						answered <- struct{}{}
					}
				}
			}()
		}
	}()
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{}}
	trigger := filepath.Join(t.TempDir(), "trigger")
	for _, id := range []string{"fanoutproto-0", "fanoutproto-1"} {
		dir := w.replicaControlDir(id)
		listen := freeLoopbackAddr(t)
		writeTestFiles(t, dir, map[string][]byte{
			"env":        []byte(`{}`),
			"proxy.json": []byte(`{"round_trip_ms":20,"routes":[{"server":"nats-0","listen":"` + listen + `","target":"` + server.Addr().String() + `"}]}`),
		})
		program := `exec 3<>/dev/tcp/` + strings.Replace(listen, ":", "/", 1) + `; while [ ! -e ` + trigger + ` ]; do sleep 0.02; done; ` +
			`printf 'PUB $JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES _INBOX.f.7 0\r\n\r\n' >&3; sleep 30`
		s := &NodeSupervisor{Args: []string{"/bin/bash", "-c", program}, EnvFile: filepath.Join(dir, "env"), ProxyFile: filepath.Join(dir, "proxy.json"), Grace: time.Second}
		t.Cleanup(func() {
			_, _ = s.Shutdown(context.Background())
			s.closeProxies()
		})
		go func() { _ = s.serveControl(ctx, dir, "", 10*time.Millisecond) }()
		if _, err := w.replicaRequest(ctx, id, "start"); err != nil {
			t.Fatal(err)
		}
		w.native.replicas = append(w.native.replicas, id)
	}
	survivors, err := w.recordTakeover(ctx, "fanoutproto-0")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(survivors, []string{"fanoutproto-1"}) {
		t.Fatalf("the survivors are %v, want fanoutproto-1 alone", survivors)
	}
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-answered:
		case <-ctx.Done():
			t.Fatal("the server answered no fence delete")
		}
	}
	// The proxy reads the server's answer as it comes, before the delay it adds.
	time.Sleep(100 * time.Millisecond)
	takeover, err := w.takeTakeover(ctx, survivors)
	if err != nil {
		t.Fatal(err)
	}
	if len(takeover) != 1 || takeover[0].Replica != "fanoutproto-1" || len(takeover[0].Requests) != 1 {
		t.Fatalf("the takeover's requests are %s, want fanoutproto-1's one", workloadRaw(takeover))
	}
	r := takeover[0].Requests[0]
	if r.Server != "nats-0" || r.Subject != "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES" || r.ReplyAt == nil || r.ReplyAt.Before(r.ReadAt) {
		t.Errorf("the survivor's request is %+v, want the fence delete to nats-0 with its answer after it", r)
	}
}
