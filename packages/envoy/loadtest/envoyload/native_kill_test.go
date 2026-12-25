package envoyload

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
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
	"github.com/sjawhar/envoy/topology"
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
// both and the partition run's kill takes both. Each kill names the slots whose owner it kills:
// each partition the target owns, and the router's slot where it routes. The scanning arm's
// partition kill keeps its target, the owner of the most recipients in flight. A target no running
// replica is fails.
func TestTheReadOnceArmsKillsTakeTheRouterAndTheLargerPartitionShare(t *testing.T) {
	t.Parallel()
	running := []ReplicaProcess{{InstanceID: "fanoutproto-0"}, {InstanceID: "fanoutproto-1"}}
	a, b := "fanoutproto-0", "fanoutproto-1"
	router := store.RouterSlot
	for _, row := range []struct {
		name     string
		layout   string
		owner    string
		owners   map[string]string
		weight   map[string]int
		target   string
		heldBoth bool
		affected []uint32
		killed   []uint32
	}{
		{"the router arm's partition kill, the larger share apart from the router", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(b, a, a, a, b), nil, a, false, []uint32{0, 1, 2}, []uint32{0, 1, 2}},
		{"the router arm's router kill, apart from the larger share", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(b, a, a, a, b), nil, b, false, []uint32{0, 1, 2, 3}, []uint32{3, router}},
		{"the router arm's partition kill, of the replica that also routes", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(a, a, a, a, b), nil, a, true, []uint32{0, 1, 2, 3}, []uint32{0, 1, 2, router}},
		{"the router arm's router kill, of the replica that also holds the larger share", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(a, a, a, a, b), nil, a, true, []uint32{0, 1, 2, 3}, []uint32{0, 1, 2, router}},
		{"the router arm's partition kill on a tie takes the replica that does not route", NativeLayoutRouter, killOwnerPartitions,
			killTestOwners(a, a, a, b, b), nil, b, false, []uint32{2, 3}, []uint32{2, 3}},
		{"the router arm's router kill on a tie", NativeLayoutRouter, killOwnerRouter,
			killTestOwners(a, a, a, b, b), nil, a, false, []uint32{0, 1, 2, 3}, []uint32{0, 1, router}},
	} {
		t.Run(row.name, func(t *testing.T) {
			kill, err := killTargetOf(row.layout, row.owner, 4, row.owners, running, row.weight)
			if err != nil {
				t.Fatal(err)
			}
			if kill.target != row.target || kill.role != row.owner || kill.heldOtherRole != row.heldBoth || !slices.Equal(kill.affected, row.affected) || !slices.Equal(kill.killed, row.killed) {
				t.Errorf("the kill is %+v, want %s for the role %s, holding the other %t, affecting %v and killing the owners of %v", kill, row.target, row.owner, row.heldBoth, row.affected, row.killed)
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
	if kill.target != b || kill.heldOtherRole || !slices.Equal(kill.affected, []uint32{p}) || !slices.Equal(kill.killed, []uint32{p}) {
		t.Errorf("the scanning arm's kill is %+v, want %s, the owner of the recipients in flight, alone", kill, b)
	}

	if _, err := killTargetOf(NativeLayoutRouter, killOwnerRouter, 4, killTestOwners("fanoutproto-9", a, a, b, b), running, nil); err == nil || !strings.Contains(err.Error(), "no running fanoutproto replica") {
		t.Errorf("a router held by no running replica answers %v, want a refusal", err)
	}
}

// Each replica's delay proxies keep every request its program sends from its first start, and the
// driver takes them into the run's trace as the run goes on. A kill's window answers, by survivor,
// the requests read after it opened: here the survivor's mailbox fence delete through its proxy,
// with the time the proxy read the server's answer. At the run's end the trace's file holds every
// request of every replica, and the record counts those that name envoy_admission, each of which
// fails the run.
func TestTheRunsTraceKeepsEveryRequestAndAKillsWindowTheSurvivors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	answered := make(chan struct{}, 8)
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
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{Setup: NativeSetup{Layout: NativeLayoutScan, Partitions: 1},
		RouteRTT: nativeTestRouteRTT}}}
	w.startNativeCluster()
	if err := w.startRequestTrace(ctx); err != nil {
		t.Fatal(err)
	}
	trigger := filepath.Join(t.TempDir(), "trigger")
	const admissionRead = "$JS.API.DIRECT.GET.KV_envoy_admission.$KV.envoy_admission.x"
	for _, id := range []string{"fanoutproto-0", "fanoutproto-1"} {
		dir := w.replicaControlDir(id)
		listen := freeLoopbackAddr(t)
		writeTestFiles(t, dir, map[string][]byte{
			"env":        []byte(`{}`),
			"proxy.json": []byte(`{"round_trip_ms":20,"record":true,"routes":[{"server":"nats-0","listen":"` + listen + `","target":"` + server.Addr().String() + `"}]}`),
		})
		after := `printf 'PUB $JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES _INBOX.f.7 0\r\n\r\n' >&3; `
		if id == "fanoutproto-0" {
			after += `printf 'PUB ` + admissionRead + ` _INBOX.f.8 0\r\n\r\n' >&3; `
		}
		program := `exec 3<>/dev/tcp/` + strings.Replace(listen, ":", "/", 1) + `; printf 'PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.f.1 0\r\n\r\n' >&3; ` +
			`while [ ! -e ` + trigger + ` ]; do sleep 0.02; done; ` + after + `sleep 30`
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
	await := func(n int) {
		t.Helper()
		for range n {
			select {
			case <-answered:
			case <-ctx.Done():
				t.Fatal("the server answered too few requests")
			}
		}
		// The proxy reads the server's answer as it comes, before the delay it adds.
		time.Sleep(100 * time.Millisecond)
	}
	await(2)
	window := w.native.trace.open(time.Now())
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	await(3)
	takeover, err := w.takeWindow(ctx, window, []string{"fanoutproto-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(takeover) != 1 || takeover[0].Replica != "fanoutproto-1" || len(takeover[0].Requests) != 1 {
		t.Fatalf("the window's requests are %s, want fanoutproto-1's one after it opened", workloadRaw(takeover))
	}
	r := takeover[0].Requests[0]
	if r.Server != "nats-0" || r.Subject != "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES" || r.ReplyAt == nil || r.ReplyAt.Before(r.ReadAt) {
		t.Errorf("the survivor's request is %+v, want the fence delete to nats-0 with its answer after it", r)
	}
	failures := w.finishRequestTrace(ctx)
	if !slices.ContainsFunc(failures, func(f FailureRecord) bool { return strings.Contains(f.Detail, "1 requests naming envoy_admission") }) {
		t.Errorf("the trace's failures are %+v, want one naming the request to envoy_admission", failures)
	}
	if got, want := w.cluster["fanout_requests"], (FanoutRequestTrace{Layout: NativeLayoutScan, Artifact: fanoutTraceFile, Requests: 5, AdmissionRequests: 1}); got != want {
		t.Errorf("the record's trace is %+v, want %+v", got, want)
	}
	file, err := os.Open(filepath.Join(w.oc.WorkDir, fanoutTraceFile))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	traced := map[string][]string{}
	for dec := json.NewDecoder(unzipped); ; {
		var line TracedRequest
		if err := dec.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		traced[line.Replica] = append(traced[line.Replica], line.Subject)
	}
	if want := map[string][]string{
		"fanoutproto-0": {"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES", admissionRead},
		"fanoutproto-1": {"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES"},
	}; !reflect.DeepEqual(traced, want) {
		t.Errorf("the trace holds %v, want every request of each replica %v", traced, want)
	}
}

// A write of fan-out's that ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES or ENVOY_CONTROL refused for room
// outside the full-store phase fails the run, and the record counts each; a refusal inside the
// phase, from its step's preparation to its settle's end, or by a stream fan-out writes besides
// them, such as a key-value bucket's, fails nothing and counts none, and neither does a write each
// stream stored.
func TestAStreamsRefusalForRoomOutsideTheFullStorePhaseFailsTheRun(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	excused := []ProxyRequest{
		{Subject: native.SessionMailboxPrefix + "ses_hold.ctx", ReadAt: at(15 * time.Minute), RefusedForRoom: native.MailboxStream},
		{Subject: "$KV.envoy_fanout.owner.0", ReadAt: at(2 * time.Minute), RefusedForRoom: "KV_envoy_fanout"},
		{Subject: native.SessionMailboxPrefix + "ses_stored.ctx", ReadAt: at(3 * time.Minute)},
	}
	for _, c := range []struct {
		name     string
		requests []ProxyRequest
		refused  int
		failures []string
	}{
		{"outside the phase", append(slices.Clone(excused),
			ProxyRequest{Subject: native.SessionMailboxPrefix + "ses_before.ctx", ReadAt: at(time.Minute), RefusedForRoom: native.MailboxStream},
			ProxyRequest{Subject: "notifications.envoy.control.fanout.pass", ReadAt: at(21 * time.Minute), RefusedForRoom: topology.ControlStream},
			ProxyRequest{Subject: native.CopyFencePrefix + "0", ReadAt: at(30 * time.Minute), RefusedForRoom: bus.Stream},
		), 3, []string{"fan-out's streams refused 3 of its writes for room outside the full-store phase: ENVOY_CONTROL 1, ENVOY_MAILBOXES 1, ENVOY_NOTIFICATIONS 1 (" + fanoutTraceFile + ")"}},
		{"inside the phase or by another stream", excused, 0, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{Setup: NativeSetup{Layout: NativeLayoutRouter, Partitions: 2},
				RouteRTT: nativeTestRouteRTT}}}
			w.startNativeCluster()
			if err := w.startRequestTrace(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.native.trace.excuseRoomRefusals(at(10*time.Minute), at(20*time.Minute))
			if err := w.native.trace.add("fanoutproto-0", c.requests); err != nil {
				t.Fatal(err)
			}
			failures := w.finishRequestTrace(t.Context())
			var details []string
			for _, f := range failures {
				details = append(details, f.Detail)
			}
			if !slices.Equal(details, c.failures) {
				t.Errorf("the trace's failures are %q, want %q", details, c.failures)
			}
			record := w.cluster["fanout_requests"]
			if want := (FanoutRequestTrace{Layout: NativeLayoutRouter, Artifact: fanoutTraceFile, Requests: len(c.requests), RoomRefusals: c.refused}); record != want {
				t.Errorf("the record's trace is %+v, want %+v", record, want)
			}
			validatesAs(t, "#/$defs/cluster/properties/fanout_requests", record)
		})
	}
}

// A native kill's takeover is measured per affected partition from the latest last renewal among
// the liveness keys its first copy waits for, as the liveness stream's leader stored each, to the
// partition's first copy after the kill: its own key where the kill took its owner, and the
// router's key where the kill took the router. A copy the killed owner wrote under its own mailbox
// fence that the stream stored after the kill is not the takeover's, nor is a marker, which names
// no source; on a partition whose owner survived a router kill, its own first copy after the kill
// counts, from the router's renewal; a partition no copy reached has none; and the maximum is over
// the partitions measured.
func TestAKillsTakeoverRunsFromTheLatestRenewalItsFirstCopyWaitsFor(t *testing.T) {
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
	router := store.RouterSlot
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
	renew(router, target)
	write(sessions[1][0], 1, held[1], true)
	renew(0, target)
	killed := time.Now()
	write(sessions[0][0], 0, held[0], true)
	client := &bus.Client{Conn: conn}
	renewals, err := readRenewals(ctx, client, client, []uint32{0, 1, 2, router})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := renewals[router]; !ok || r.holder != target || r.fence != 0 {
		t.Errorf("the router's renewal is %+v, want the target's with no mailbox fence", r)
	}
	takeover := fence(0)
	write(sessions[0][1], 0, takeover, false)
	first0 := write(sessions[0][1], 0, takeover, true)
	write(sessions[0][0], 0, takeover, true)
	first1 := write(sessions[1][1], 1, held[1], true)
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
	type want struct {
		waits           []string
		holder          string
		renewed, copied time.Time
		reached         bool
	}
	own := func(p uint32) string { return store.LivenessKey(p) }
	for _, kill := range []struct {
		name       string
		partitions []uint32
		killed     []uint32
		want       []want
	}{
		{"a kill of the owner of partitions 0 and 2 that routes", []uint32{0, 1, 2}, []uint32{0, 2, router}, []want{
			{[]string{own(0), own(router)}, target, renewedAt(0), storedAt(first0), true},
			{[]string{own(router)}, target, renewedAt(router), storedAt(first1), true},
			{[]string{own(2), own(router)}, target, renewedAt(router), time.Time{}, false},
		}},
		{"a kill of the owner of partitions 0 and 2 alone", []uint32{0, 2}, []uint32{0, 2}, []want{
			{[]string{own(0)}, target, renewedAt(0), storedAt(first0), true},
			{[]string{own(2)}, target, renewedAt(2), time.Time{}, false},
		}},
	} {
		t.Run(kill.name, func(t *testing.T) {
			rows, longest, err := partitionTakeovers(ctx, client, kill.partitions, renewals, sessions, kill.killed, killed)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != len(kill.want) {
				t.Fatalf("the takeover's rows are %s, want one for each of partitions %v", workloadRaw(rows), kill.partitions)
			}
			var wantLongest *float64
			for i, w := range kill.want {
				row, p := rows[i], kill.partitions[i]
				if row.Partition != p || !slices.Equal(row.WaitsFor, w.waits) || row.RenewedAt == nil || !row.RenewedAt.Equal(w.renewed) || row.RenewedBy != w.holder {
					t.Errorf("partition %d's renewal is %s, want %s's at %s, the latest of %v", p, workloadRaw(row), w.holder, w.renewed, w.waits)
				}
				switch {
				case !w.reached && (row.FirstCopyAt != nil || row.MS != nil):
					t.Errorf("partition %d, which no copy reached, has %s", p, workloadRaw(row))
				case w.reached && (row.FirstCopyAt == nil || !row.FirstCopyAt.Equal(w.copied) || row.MS == nil || *row.MS != ms(w.renewed, w.copied)):
					t.Errorf("partition %d's first copy is %s, want the copy stored at %s, %v ms after the renewal", p, workloadRaw(row), w.copied, ms(w.renewed, w.copied))
				}
				if w.reached && (wantLongest == nil || ms(w.renewed, w.copied) > *wantLongest) {
					wantLongest = new(ms(w.renewed, w.copied))
				}
			}
			if longest == nil || *longest != *wantLongest {
				t.Errorf("the longest takeover is %v, want %v ms", longest, *wantLongest)
			}
		})
	}
}

// A kill's report names, for each liveness key whose holder it killed, the router's among them:
// its last renewal before the kill and the replica that made it, the liveness read of each
// survivor that first found it gone after the kill (answered 404) with the time its answer came,
// and the start of its takeover, the first request after the kill of a survivor that reads or
// writes the slot's owner key. A read before the kill, a read that found the key held, and a
// request about another slot's key count for nothing.
func TestAKillsReportNamesEachKilledKeysRenewalItsDiscoveryAndItsTakeover(t *testing.T) {
	t.Parallel()
	killed := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return killed.Add(time.Duration(ms) * time.Millisecond) }
	router := store.RouterSlot
	read := func(slot uint32) string {
		return "$JS.API.DIRECT.GET." + fanoutLivenessStream + ".$KV." + topology.FanoutLivenessBucket + "." + store.LivenessKey(slot)
	}
	ownerKey := func(slot uint32) string { return "$KV." + topology.FanoutStateBucket + "." + store.OwnerKey(slot) }
	request := func(subject string, readMS, replyMS int, status string) ProxyRequest {
		return ProxyRequest{Server: "nats-0", Subject: subject, ReadAt: at(readMS), ReplyAt: new(at(replyMS)), ReplyStatus: status}
	}
	survivors := []takeoverRequests{
		{Replica: "fanoutproto-1", Requests: []ProxyRequest{
			request(read(0), -500, -499, "404"),
			request(read(0), 1000, 1001, ""),
			request(read(router), 1002, 1003, ""),
			request("$JS.API.DIRECT.GET.KV_"+topology.FanoutStateBucket+"."+ownerKey(1), 1500, 1501, ""),
			request(read(0), 9000, 9001, "404"),
			request(read(router), 9002, 9004, "404"),
			request("$JS.API.DIRECT.GET.KV_"+topology.FanoutStateBucket+"."+ownerKey(0), 9010, 9011, "404"),
			request(ownerKey(0), 9020, 9022, ""),
			request(read(0), 10000, 10001, "404"),
		}},
		{Replica: "fanoutproto-2", Requests: []ProxyRequest{
			request(read(router), 8900, 8903, "404"),
			request(ownerKey(router), 8950, 8952, ""),
		}},
	}
	renewals := map[uint32]partitionRenewal{0: {at: at(-3000), holder: "fanoutproto-0", fence: 7}, router: {at: at(-1000), holder: "fanoutproto-0"}}
	got := killedKeys([]uint32{0, router}, renewals, survivors, killed)
	wantRouterRenewal, wantZeroRenewal := at(-1000), at(-3000)
	want := []KilledKey{
		{Key: store.LivenessKey(0), RenewedAt: &wantZeroRenewal, RenewedBy: "fanoutproto-0",
			FoundGone:         []KeyGoneRead{{Replica: "fanoutproto-1", ReadAt: at(9000), ReplyAt: new(at(9001))}},
			TakeoverStartedAt: new(at(9010)), TakenBy: "fanoutproto-1"},
		{Key: store.LivenessKey(router), RenewedAt: &wantRouterRenewal, RenewedBy: "fanoutproto-0",
			FoundGone: []KeyGoneRead{{Replica: "fanoutproto-1", ReadAt: at(9002), ReplyAt: new(at(9004))},
				{Replica: "fanoutproto-2", ReadAt: at(8900), ReplyAt: new(at(8903))}},
			TakeoverStartedAt: new(at(8950)), TakenBy: "fanoutproto-2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the killed keys are\n%s\nwant\n%s", workloadRaw(got), workloadRaw(want))
	}
	if none := killedKeys([]uint32{2}, renewals, survivors, killed); len(none) != 1 || none[0].RenewedAt != nil || len(none[0].FoundGone) != 0 || none[0].TakeoverStartedAt != nil {
		t.Errorf("a key no read found gone and no takeover touched is %s, want it with nothing", workloadRaw(none))
	}
}

// Each partition's largest count of unsettled sources is the largest any replica's counts line
// reported for it (fanoutproto's max_unsettled), and so are its largest commit rate, live nonces and
// nonce markers (max_commits_per_second, max_live_nonces, max_nonce_markers); a map fan-out reports
// for no partition records none.
func TestEachPartitionsLargestCountsAreTheLargestAnyReplicaReported(t *testing.T) {
	t.Parallel()
	first := `{"time":"2026-12-20T20:00:00Z","level":"INFO","msg":"fan-out prototype started","holder":"fanoutproto-0"}
{"time":"2026-12-20T20:00:30Z","level":"INFO","msg":"fan-out prototype counts","partitions":[0,1],"max_unsettled":{"0":12,"1":3},"max_commits_per_second":{"0":2.5,"1":7}}
a line that is no JSON
{"time":"2026-12-20T20:01:00Z","level":"INFO","msg":"fan-out prototype counts","partitions":[0,1],"max_unsettled":{"0":9,"1":5},"max_live_nonces":{"0":30},"max_commits_per_second":{"0":4}}
`
	second := `{"time":"2026-12-20T20:00:30Z","level":"INFO","msg":"fan-out prototype counts","partitions":[2],"max_unsettled":{"1":4,"2":40},"max_live_nonces":{"0":31,"2":2}}
{"time":"2026-12-20T20:00:31Z","level":"INFO","msg":"another line","max_unsettled":{"2":99},"max_nonce_markers":{"2":99}}
{"time":"2026-12-20T20:00:32Z","level":"INFO","msg":"fan-out prototype counts","partitions":[2]}`
	got := fanoutMaxima([]byte(first), []byte(second))
	want := map[string]map[string]float64{
		"max_unsettled":          {"0": 12, "1": 5, "2": 40},
		"max_commits_per_second": {"0": 4, "1": 7},
		"max_live_nonces":        {"0": 31, "2": 2},
		"max_nonce_markers":      nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the largest counts are %v, want %v", got, want)
	}
	none := fanoutMaxima([]byte(`{"msg":"fan-out prototype counts","partitions":[0],"stored":3}` + "\n"))
	for _, key := range fanoutCountMaxima {
		if m, ok := none[key]; !ok || m != nil {
			t.Errorf("counts that name no %s give %v (held %t), want it null", key, m, ok)
		}
	}
}
