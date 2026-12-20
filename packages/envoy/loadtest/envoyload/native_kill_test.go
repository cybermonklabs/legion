package envoyload

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

// A native kill's takeover is measured per affected partition from that partition's liveness key's
// last renewal, as the liveness stream's leader stored it, to the partition's first copy after the
// kill. A copy the killed owner wrote under its own mailbox fence that the stream stored after the
// kill is not the takeover's, nor is a marker, which names no source; on a partition whose owner
// survived, its own first copy after the kill counts; a partition no copy reached has none; and the
// maximum is over the partitions measured.
func TestAKillsTakeoverRunsFromEachPartitionsLastRenewalToItsFirstCopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	mailboxes, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: native.MailboxStream, Subjects: []string{native.SessionMailboxPrefix + ">", native.MailboxFencePrefix + ">"}})
	if err != nil {
		t.Fatal(err)
	}
	liveness, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: strings.TrimPrefix(fanoutLivenessStream, "KV_")})
	if err != nil {
		t.Fatal(err)
	}
	const target, survivor = "fanoutproto-0", "fanoutproto-1"
	sessions := map[uint32][]string{}
	for i := 0; len(sessions[0]) < 2 || len(sessions[1]) < 2 || len(sessions[2]) < 1; i++ {
		sid := fmt.Sprintf("ses_takeover_%d", i)
		if p := native.FanoutPartition(sid, 3); len(sessions[p]) < 2 {
			sessions[p] = append(sessions[p], sid)
		}
	}
	renew := func(p uint32, holder string) {
		value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: holder, Term: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := liveness.Put(ctx, store.LivenessKey(p), value); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(subject string, header nats.Header) uint64 {
		ack, err := js.PublishMsg(ctx, &nats.Msg{Subject: subject, Header: header, Data: []byte("copy")})
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	fence := func(p uint32) uint64 { return publish(native.MailboxFenceSubject(uint64(p)), nil) }
	// write stores a fan-out write to sid's mailbox under partition p's fence at fenceSeq: a copy,
	// which names its source, or a marker, which names none.
	write := func(sid string, p uint32, fenceSeq uint64, copied bool) uint64 {
		subject, err := native.SessionMailboxSubject(sid, strings.Repeat("ab", 32))
		if err != nil {
			t.Fatal(err)
		}
		header := nats.Header{native.HeaderNatsExpectedLastSubjectSequence: {native.FormatSequence(fenceSeq)},
			native.HeaderNatsExpectedLastSubjectSequenceSubject: {native.MailboxFenceSubject(uint64(p))}}
		if copied {
			header[native.HeaderSourceSeq] = []string{"7"}
		}
		return publish(subject, header)
	}
	held := []uint64{fence(0), fence(1), fence(2)}
	renew(0, target)
	renew(1, survivor)
	renew(2, target)
	write(sessions[1][0], 1, held[1], true)
	renew(0, target)
	killed := time.Now()
	write(sessions[0][0], 0, held[0], true)
	client := &bus.Client{Conn: conn}
	renewals, err := readPartitionRenewals(ctx, client, client, []uint32{0, 1, 2})
	if err != nil {
		t.Fatal(err)
	}
	takeover := fence(0)
	write(sessions[0][1], 0, takeover, false)
	first0 := write(sessions[0][1], 0, takeover, true)
	write(sessions[0][0], 0, takeover, true)
	first1 := write(sessions[1][1], 1, held[1], true)

	rows, longest, err := partitionTakeovers(ctx, client, []uint32{0, 1, 2}, renewals, sessions, target, killed)
	if err != nil {
		t.Fatal(err)
	}
	renewedAt := func(p uint32) time.Time {
		entry, err := liveness.Get(ctx, store.LivenessKey(p))
		if err != nil {
			t.Fatal(err)
		}
		return entry.Created()
	}
	storedAt := func(seq uint64) time.Time {
		msg, err := mailboxes.GetMsg(ctx, seq)
		if err != nil {
			t.Fatal(err)
		}
		return msg.Time
	}
	ms := func(from, to time.Time) float64 { return float64(to.Sub(from)) / float64(time.Millisecond) }
	want := []struct {
		holder          string
		renewed, copied time.Time
		reached         bool
	}{
		{target, renewedAt(0), storedAt(first0), true},
		{survivor, renewedAt(1), storedAt(first1), true},
		{target, renewedAt(2), time.Time{}, false},
	}
	if len(rows) != len(want) {
		t.Fatalf("the takeover's rows are %s, want one for each of partitions 0, 1 and 2", workloadRaw(rows))
	}
	for p, w := range want {
		row := rows[p]
		if row.Partition != uint32(p) || row.RenewedAt == nil || !row.RenewedAt.Equal(w.renewed) || row.RenewedBy != w.holder {
			t.Errorf("partition %d's renewal is %s, want %s's at %s", p, workloadRaw(row), w.holder, w.renewed)
		}
		switch {
		case !w.reached && (row.FirstCopyAt != nil || row.MS != nil):
			t.Errorf("partition %d, which no copy reached, has %s", p, workloadRaw(row))
		case w.reached && (row.FirstCopyAt == nil || !row.FirstCopyAt.Equal(w.copied) || row.MS == nil || *row.MS != ms(w.renewed, w.copied)):
			t.Errorf("partition %d's first copy is %s, want the copy stored at %s, %v ms after the renewal", p, workloadRaw(row), w.copied, ms(w.renewed, w.copied))
		}
	}
	if wantLongest := max(ms(want[0].renewed, want[0].copied), ms(want[1].renewed, want[1].copied)); longest == nil || *longest != wantLongest {
		t.Errorf("the longest takeover is %v, want %v ms", longest, wantLongest)
	}
}

// Each partition's largest count of unsettled sources is the largest any replica's counts line
// reported for it (fanoutproto's max_unsettled); a run whose fan-out reports none records none.
func TestEachPartitionsLargestUnsettledCountIsTheLargestAnyReplicaReported(t *testing.T) {
	t.Parallel()
	first := `{"time":"2026-12-20T20:00:00Z","level":"INFO","msg":"fan-out prototype started","holder":"fanoutproto-0"}
{"time":"2026-12-20T20:00:30Z","level":"INFO","msg":"fan-out prototype counts","partitions":[0,1],"max_unsettled":{"0":12,"1":3}}
a line that is no JSON
{"time":"2026-12-20T20:01:00Z","level":"INFO","msg":"fan-out prototype counts","partitions":[0,1],"max_unsettled":{"0":9,"1":5}}
`
	second := `{"time":"2026-12-20T20:00:30Z","level":"INFO","msg":"fan-out prototype counts","partitions":[2],"max_unsettled":{"1":4,"2":40}}
{"time":"2026-12-20T20:00:31Z","level":"INFO","msg":"another line","max_unsettled":{"2":99}}
{"time":"2026-12-20T20:00:32Z","level":"INFO","msg":"fan-out prototype counts","partitions":[2]}`
	got := fanoutMaxUnsettled([]byte(first), []byte(second))
	if want := map[string]uint64{"0": 12, "1": 5, "2": 40}; !maps.Equal(got, want) {
		t.Errorf("the largest unsettled counts are %v, want %v", got, want)
	}
	if got := fanoutMaxUnsettled([]byte(`{"msg":"fan-out prototype counts","partitions":[0],"stored":3}` + "\n")); got != nil {
		t.Errorf("counts that name no max_unsettled give %v, want none", got)
	}
}
