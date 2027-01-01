//go:build natslive

package state

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type withoutDeadline struct{ testing.TB }

func (withoutDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }

// The bucket keeps its keys in memory here: the server's file storage reads its clock ten times a second,
// which a clock of nine days cannot pay for.
func TestARowStandsUntil144HoursAfterItsLastWrite(t *testing.T) {
	testwait.Bubble(t, func(bubble testing.TB) {
		t := withoutDeadline{bubble}
		server, _ := testnats.StartOptions(t, &natsserver.Options{DontListen: true, NoSigs: true, JetStream: true, StoreDir: t.TempDir()})
		conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		js, err := conn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		stores := topology.Declared()
		at := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == "KV_"+native.FanoutBucket })
		if at < 0 {
			t.Fatal("topology declares no bucket of fan-out")
		}
		config := *stores[at].Stream
		config.Storage, config.Replicas, config.MaxBytes = nats.MemoryStorage, 1, -1
		if _, err := js.AddStream(&config); err != nil {
			t.Fatal(err)
		}
		kv, err := js.KeyValue(native.FanoutBucket)
		if err != nil {
			t.Fatal(err)
		}
		wrapped, err := bus.WrapKeyValue(conn, kv)
		if err != nil {
			t.Fatal(err)
		}
		s, ctx := New(wrapped), t.Context()

		owner, answer, err := s.TakeOwner(ctx, 0, "process", 0)
		if err != nil || answer.Outcome != Stored {
			t.Fatalf("owner: %+v, %v", answer, err)
		}
		mark := native.FanoutBehind{
			LogID: "log", LogSeq: 7, List: []byte(`{"session":"held"}`), ListLogSeq: 2, ListLogID: "log",
			ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine,
		}
		if answer, err := s.WriteBehind(ctx, 0, "session", mark, owner); err != nil || answer.Outcome != Stored {
			t.Fatalf("behind mark: %+v, %v", answer, err)
		}
		first, renewal, behind := strings.Repeat("1a", 16), strings.Repeat("2b", 16), strings.Repeat("3c", 16)
		ordinary := &native.FanoutListEntry{LogSeq: 10, WriteID: first, FirstSeq: 10, StoredAt: 1798000000000000001, LogID: "log", RecordsID: "records"}
		copied := native.FanoutRow{
			Copy: 1, StoredAt: 1798000000000000000, MailboxID: "mailbox", MessageID: strings.Repeat("7c", 32),
			LogID: "log", LogSeq: 1, LogTime: 1797999999000000000, Steps: []uint64{1},
		}
		listed := func(list, previous *native.FanoutListEntry) *native.FanoutRow {
			row := copied
			row.List, row.PreviousList = list, previous
			return &row
		}
		rows := []struct {
			session     string
			first, last *native.FanoutRow
		}{
			{"copied", &copied, nil},
			{"listed", &copied, listed(ordinary, nil)},
			{"renewed", listed(ordinary, nil), listed(&native.FanoutListEntry{LogSeq: 20, WriteID: renewal, FirstSeq: 10, WriteBefore: first, StoredAt: 1798000000000000002, LogID: "log", RecordsID: "records"}, ordinary)},
			{"behind", listed(ordinary, nil), listed(&native.FanoutListEntry{LogSeq: 30, WriteID: behind, FirstSeq: 30, WriteBefore: first, StoredAt: 1798000000000000003, LogID: "log", RecordsID: "records"}, ordinary)},
		}
		start, revisions := time.Now(), map[string]uint64{}
		write := func(session string, row *native.FanoutRow) {
			t.Helper()
			answer, err := s.WriteRow(ctx, 0, session, *row, revisions[session])
			if err != nil || answer.Outcome != Stored {
				t.Fatalf("write %s: %+v, %v", session, answer, err)
			}
			revisions[session] = answer.Seq
		}
		expect := func(age time.Duration, session string, want *native.FanoutRow) {
			t.Helper()
			if left := time.Until(start.Add(age)); left > 0 {
				testwait.Idle(t, left, "a row's own time to live is 144 hours")
			}
			read, revision, err := s.ReadRow(ctx, 0, session)
			switch {
			case want == nil && !errors.Is(err, nats.ErrKeyNotFound):
				t.Fatalf("a row of %s %s after the first write: %+v, %v", session, age, read, err)
			case want != nil && (err != nil || revision != revisions[session] || !reflect.DeepEqual(read, *want)):
				t.Fatalf("no row of %s %s after the first write: %+v at %d, %v", session, age, read, revision, err)
			}
		}
		const life, second = 144 * time.Hour, 73 * time.Hour
		for _, row := range rows {
			write(row.session, row.first)
		}
		for _, row := range rows {
			expect(second, row.session, row.first)
			if row.last != nil {
				write(row.session, row.last)
			}
		}
		expect(life-time.Minute, "copied", &copied)
		expect(life+time.Minute, "copied", nil)
		for _, age := range []time.Duration{life + time.Minute, second + life - time.Minute} {
			for _, row := range rows[1:] {
				expect(age, row.session, row.last)
			}
		}
		for _, row := range rows[1:] {
			expect(second+life+time.Minute, row.session, nil)
		}
		if _, err := wrapped.GetFromLeader(ctx, "behind.0.session"); err != nil {
			t.Fatalf("the behind mark is gone: %v", err)
		}
	})
}
