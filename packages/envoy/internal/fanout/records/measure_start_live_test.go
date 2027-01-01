//go:build natslive

package records_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	measuredSessions = 20000
	measuredReplaced = 2000
	measuredFill     = 300000
	measuredFillSize = 20000
)

func TestMeasureAStartAfterARestore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	cluster := testnats.StartCluster(t, 3)
	if err := fanouttest.MakeStores(ctx, cluster.URLs(), 4<<30); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitBucket(t, native.FanoutBucket)
	admin := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
	defer admin.Close()
	config := topology.SessionRecords().Config()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, admin, config)
	async, err := admin.JetStream(nats.PublishAsyncMaxPending(2048), nats.MaxWait(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	info, err := async.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.MaxBytes, info.Config.MaxMsgs = -1, -1
	info.Config.Subjects = append(info.Config.Subjects, "fillings.>")
	if _, err := async.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	stream := func(what string, n int, make func(i int) *nats.Msg) {
		began := time.Now()
		for i := range n {
			future, err := async.PublishMsgAsync(make(i))
			if err != nil {
				t.Fatal(what, err)
			}
			if i%997 == 0 {
				go func() {
					if err := <-future.Err(); err != nil {
						t.Log(what, err)
					}
				}()
			}
		}
		select {
		case <-async.PublishAsyncComplete():
		case <-time.After(20 * time.Minute):
			t.Fatal(what, "not stored")
		}
		t.Logf("%s: %d in %.1f s", what, n, time.Since(began).Seconds())
	}
	name := func(i int) string { return fmt.Sprintf("ses_%08x%04d", uint32(i)*2654435761, i%10000) }
	scopes := scope(t, native.TokenMemberFull)
	topics := make([]string, 40)
	for i := range topics {
		topics[i] = "notifications.github.example-org.example-repository.pull_request." + strconv.Itoa(1000+i)
	}
	type entry struct {
		header nats.Header
		body   []byte
		write  string
	}
	entryOf := func(count uint64, before uint64, writeBefore string, set func(*listentry.List)) entry {
		e := listentry.Entry{Write: id.New(), Count: count, Before: before, WriteBefore: writeBefore, List: listentry.List{
			ContextID: rights, Scope: scopes, Topics: topics, ListID: "list-measured", TakenOff: map[string][]string{}, CameBy: at(1),
		}}
		set(&e.List)
		header, body, err := listentry.Encode(e)
		if err != nil {
			t.Fatal(err)
		}
		return entry{header, body, e.Write}
	}
	random, filling := rand.New(rand.NewPCG(1, 2)), bytes.Repeat([]byte("x"), measuredFillSize)
	order := random.Perm(measuredSessions)
	writes := make([]entry, measuredSessions)
	every := measuredFill / measuredSessions
	stream("log", measuredFill+measuredSessions, func(i int) *nats.Msg {
		if i%(every+1) == 0 && i/(every+1) < measuredSessions {
			of := order[i/(every+1)]
			writes[of] = entryOf(1, 0, "", func(*listentry.List) {})
			return &nats.Msg{Subject: native.SessionListPrefix + name(of), Header: writes[of].header, Data: writes[of].body}
		}
		return &nats.Msg{Subject: "fillings." + strconv.Itoa(i%5000), Data: filling}
	})
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	log := look.NewStreamLeader(js, bus.Stream)
	stands, err := log.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, admin, async, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	kept := state.New(kv)
	loss := native.FanoutLoss{Value: id.New(), At: uint64(time.Now().UnixMilli()), StreamID: stands.LogID}
	if answer, err := kept.WriteLoss(ctx, native.FanoutLossStoreLog, loss, 0); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("%+v %v", answer, err)
	}
	logID := look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String()
	seqs := make([]uint64, measuredSessions)
	for i, of := range order {
		seqs[of] = uint64(i*(every+1) + 1)
	}
	if got, err := log.Get(ctx, seqs[7]); err != nil || got.Subject != native.SessionListPrefix+name(7) {
		t.Fatalf("session 7 is not at %d: %s %v", seqs[7], got.Subject, err)
	}
	stream("records", measuredSessions, func(i int) *nats.Msg {
		held := stores.ListCopy{RecordsID: "earlier", LogID: logID, Newest: &stores.FinishedList{Seq: seqs[i], FirstSeq: seqs[i], Write: writes[i].write, FirstWrite: writes[i].write, Count: 1, LoggedAt: 1, List: json.RawMessage(writes[i].body)}}
		body, err := stores.EncodeListCopy(held)
		if err != nil {
			t.Fatal(err)
		}
		return &nats.Msg{Subject: "$KV." + topology.SessionRecordsBucket + ".list." + name(i), Data: body}
	})
	stream("rows", measuredSessions, func(i int) *nats.Msg {
		row := native.FanoutRow{LogID: logID, List: &native.FanoutListEntry{LogSeq: seqs[i], WriteID: writes[i].write, FirstSeq: seqs[i], StoredAt: 1, LogID: logID, RecordsID: "earlier"}}
		body, err := row.Encode()
		if err != nil {
			t.Fatal(err)
		}
		key, err := native.FanoutRowKey(topology.FanoutSliceOf(name(i)), name(i))
		if err != nil {
			t.Fatal(err)
		}
		return &nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + key, Data: body}
	})
	stream("handovers", measuredReplaced, func(i int) *nats.Msg {
		e := entryOf(2, seqs[i], writes[i].write, func(l *listentry.List) {
			l.Topics, l.Handover = nil, &listentry.HandoverTo{To: name(i + measuredReplaced), Since: 1, OfList: 1}
		})
		return &nats.Msg{Subject: native.SessionListPrefix + name(i), Header: e.header, Data: e.body}
	})
	stands, err = log.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	place := stands.Last
	state1, _ := async.StreamInfo(bus.Stream)
	t.Logf("log: %d messages, %.1f GB, list bodies of %d bytes", state1.State.Msgs, float64(state1.State.Bytes)/1e9, len(writes[0].body))
	compared := func(recordsID string) {
		store, err := stores.New(stores.Conns{Log: admin, Native: admin}, stores.NewPlaces(), stores.SignIn, new(bus.LeaderAsks))
		if err != nil {
			t.Fatal(err)
		}
		at, _, err := store.ReadDuty(ctx, stores.DutyLists)
		if err != nil {
			t.Fatal(err)
		}
		if recordsID == "" {
			recordsID = at.StoreID
		}
		done, err := stores.EncodeCompared(stores.Compared{LogID: logID, RecordsID: recordsID, LogLast: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.WriteDuty(ctx, 5*time.Second, at, stores.Duty{Holder: strings.Repeat("0a", 16), Since: 1, DoneFor: done}, false); err != nil {
			t.Fatal(err)
		}
	}
	starts := func(what string, processes int) {
		var all sync.WaitGroup
		began := time.Now()
		var mu sync.Mutex
		took, entries := make([]float64, native.FanoutSlices), make([]int, native.FanoutSlices)
		for p := range processes {
			conn := testnats.Connect(t, cluster.URL(), nats.ReconnectBufSize(-1))
			defer conn.Close()
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			nc, err := bus.JetStreamOn(conn)
			if err != nil {
				t.Fatal(err)
			}
			kv, err := bus.OpenKeyValue(ctx, conn, nc, native.FanoutBucket)
			if err != nil {
				t.Fatal(err)
			}
			places, handovers := stores.NewPlaces(), records.NewHandovers()
			open := func() (*stores.Store, error) {
				return stores.New(stores.Conns{Log: conn, Native: conn}, places, stores.SignIn, new(bus.LeaderAsks))
			}
			for of := range native.FanoutSlices {
				if of%processes != p {
					continue
				}
				all.Go(func() {
					reader := records.New(records.Config{Records: open, LogLists: open, Log: look.NewStreamLeader(js, bus.Stream), State: state.New(kv), Handovers: handovers})
					lists, err := reader.Entries(ctx, of, logID, place)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						t.Errorf("%s: slice %d: %v", what, of, err)
					}
					took[of], entries[of] = time.Since(began).Seconds(), len(lists)
				})
			}
		}
		all.Wait()
		t.Logf("MEASURED %s, %d processes: all slices after %.1f s, each %.1f, entries %v", what, processes, time.Since(began).Seconds(), took, entries)
		time.Sleep(15 * time.Second)
	}
	for range 2 {
		for _, processes := range []int{2, 1} {
			compared("")
			starts("without the pass", processes)
			compared("earlier")
			starts("with the pass", processes)
		}
	}
}
