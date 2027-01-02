//go:build natslive

package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func kernelDrops(t *testing.T, dir string) bool {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, "cached"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := dropCached(file, 1<<20); err != nil {
		t.Fatal(err)
	}
	cached, _, err := cachedBytes(file, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("of 1 MiB that was dropped from the file cache %d bytes are in it", cached)
	return cached == 0
}

func startedRig(t *testing.T, ctx context.Context, dir string) (*Rig, *nats.Conn, Leads) {
	t.Helper()
	server := cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: "../../..", Target: "github.com/nats-io/nats-server/v2"})
	rig, err := OpenRig(ctx, RigConfig{Server: server, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rig.Stop() })
	if err := rig.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := MakeStores(ctx, rig.URLs, 1<<30); err != nil {
		t.Fatal(err)
	}
	made, err := rig.MoveLeads(ctx, "n2")
	if err != nil {
		t.Fatal(err)
	}
	return rig, testnats.Connect(t, rig.URL()), made
}

func onLists(t *testing.T, ctx context.Context, conn *nats.Conn, w *Window, fill func() error) error {
	t.Helper()
	filled := errors.New("filled")
	_, err := Load(ctx, conn, w, LoadConfig{Standing: func(context.Context, uint64) error { return errors.Join(filled, fill()) }})
	if !errors.Is(err, filled) {
		t.Fatalf("the load ended before the filling: %v", err)
	}
	if err.Error() == filled.Error() {
		return nil
	}
	return err
}

// filledRig fills new servers where a lead moved by itself. It ends such a filling at once: an answer that the
// move lost would hold it for a minute.
func filledRig(t *testing.T, ctx context.Context, w *Window, f *Filling) (*Rig, *nats.Conn, *Filled, *FillRecord) {
	t.Helper()
	for try := 1; ; try++ {
		rig, conn, made := startedRig(t, ctx, t.TempDir())
		rec := f.Record()
		filling, void := context.WithCancelCause(ctx)
		done, watched := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(watched)
			for {
				select {
				case <-done:
					return
				case <-time.After(250 * time.Millisecond):
				}
				if leads, err := rig.ReadLeads(ctx); err == nil && leads.MovedSince(made) != "" {
					void(fmt.Errorf("%w: %s", ErrVoid, leads.MovedSince(made)))
					return
				}
			}
		}()
		var filled *Filled
		err := onLists(t, ctx, conn, w, func() (err error) { filled, _, err = f.Write(filling, oneSet(rig), "n2", made, rec); return err })
		close(done)
		<-watched
		if err == nil {
			void(nil)
			return rig, conn, filled, rec
		}
		err = errors.Join(err, context.Cause(filling))
		if !errors.Is(err, ErrVoid) || try == 3 {
			t.Fatalf("the filling: %v", err)
		}
		t.Logf("filling new servers, since a lead moved by itself: %v", err)
		if err := rig.Stop(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFillingGivesTheStoresThatItPlanned(t *testing.T) {
	t.Parallel()
	ctx := testnats.Context(t)
	drops := kernelDrops(t, t.TempDir())
	w, day := fillWindow(t)
	f, err := PlanFilling(w, day, smallFill)
	if err != nil {
		t.Fatal(err)
	}
	rig, conn, filled, rec := filledRig(t, ctx, w, f)
	if len(filled.Rows) != 40 || filled.LastCopy != uint64(len(f.Copies)) || rec.LargestRow < 2000 || rec.RowBytes < 500 || rec.MailboxBytes < 13*8<<20 {
		t.Fatalf("the filling: %d rows up to copy %d, %+v", len(filled.Rows), filled.LastCopy, rec)
	}
	if lists := filled.Rows[SetName("never", 1, 2)].Row.List; lists == nil || lists.LogSeq == 0 || len(lists.WriteID) != 32 {
		t.Errorf("the row of a session of the load names the list %+v, want its own", lists)
	}

	before, err := rig.ReadCache(ctx, smallFill.Newest, filled)
	if err != nil {
		t.Fatal(err)
	}
	if before.OverShare() == "" {
		t.Errorf("a filling that nobody dropped from the file caches is not in them: %+v", before.Servers)
	}
	var after CacheReading
	const dropsAgain = 3
	for range 1 + dropsAgain {
		if err := rig.DropCache(ctx, smallFill.Newest); err != nil {
			t.Fatal(err)
		}
		if after, err = rig.ReadCache(ctx, smallFill.Newest, filled); err != nil {
			t.Fatal(err)
		}
		if !drops || after.OverShare() == "" {
			break
		}
		t.Logf("dropped again: %s", after.OverShare())
	}
	for i, streams := range after.Servers {
		mail := streams[1]
		t.Logf("n%d after the drop: %+v", i+1, mail)
		if mail.Stream != native.MailboxStream || mail.Blocks < 14 || mail.OldBlocks < 12 || mail.LargestBlock > 8<<20 || mail.RaftBlocks == 0 || len(mail.Regions) != 3 {
			t.Errorf("n%d's files: %+v, want 14 blocks or more of at most 8 MiB in three parts, and a Raft log", i+1, mail)
		}
		if drops && (mail.Share() > OldCachedShare || mail.NewCached < smallFill.Newest*9/10) {
			t.Errorf("after the drop n%d's machine holds %.2f%% of the old blocks and %d of the newest %d bytes, want none and nearly all", i+1, 100*mail.Share(), mail.NewCached, smallFill.Newest)
		}
	}
	if over := after.OverShare(); (over == "") != drops {
		t.Errorf("after the drop, on a kernel that drops files %v: %q", drops, over)
	}

	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	again := *filled.written
	again.states = state.New(kv)
	if again.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := again.js.Publish(ctx, native.SessionMailboxPrefix+"one.more", nil); err != nil {
		t.Fatal(err)
	}
	if err := again.compare(ctx, filled.firsts); err == nil || !strings.Contains(err.Error(), "copies from 1 to") {
		t.Fatalf("mailboxes with one copy more than the filling planned: %v, want a refusal", err)
	}
}

func TestAFillingIsVoidOnceALeadLeftItsServer(t *testing.T) {
	t.Parallel()
	ctx := testnats.Context(t)
	rig, conn, made := startedRig(t, ctx, t.TempDir())
	w, day := fillWindow(t)
	f, err := PlanFilling(w, day, smallFill)
	if err != nil {
		t.Fatal(err)
	}
	moved := make(chan error, 1)
	go func() {
		js, err := conn.JetStream()
		for err == nil {
			if info, _ := js.StreamInfo(native.MailboxStream, nats.MaxWait(time.Second)); info != nil && info.State.LastSeq > 0 {
				break
			}
			err = ctx.Err()
		}
		moved <- errors.Join(err, moveLeader(ctx, conn, "KV_"+native.FanoutBucket, "n3"))
	}()
	rec := f.Record()
	err = onLists(t, ctx, conn, w, func() error { _, _, err := f.Write(ctx, oneSet(rig), "n2", made, rec); return err })
	if err := <-moved; err != nil {
		t.Fatal(err)
	}
	if !errors.Is(err, ErrVoid) || len(rec.Void) != 1 || !strings.Contains(rec.Void[0], "moved from n2 to n3") {
		t.Fatalf("a lead left its server during the filling: %v, void %q; want the filling void", err, rec.Void)
	}
}

func TestTheBucketRefusesARowPastItsCapAndKeepsTheOldOnes(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	conn := testnats.Connect(t, cluster.URL())
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	cfg := FanoutBucket("fanout")
	if cfg.MaxBytes != 1200<<20 {
		t.Errorf("the bucket's cap is %d bytes, want 1200 MiB", cfg.MaxBytes)
	}
	cfg.MaxBytes = 64 << 10
	if _, err := legacy.AddStream(&cfg, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	states := state.New(kv)
	row := native.FanoutRow{LogID: "l", MailboxID: "m", MessageID: filledMessageID, Copy: 1 << 20, StoredAt: 1, LogSeq: 1, LogTime: 1, Change: 1}
	for i := range native.FanoutStepsMax {
		row.Steps = append(row.Steps, uint64(1<<20-1-i))
	}
	f := &Filling{}
	var order []int32
	for i := range 64 {
		f.Sessions = append(f.Sessions, FillSession{Name: FixtureContext(string(rune('a' + i)))[:32]})
		order = append(order, int32(i))
	}
	rows, revisions := make([]native.FanoutRow, 64), make([]uint64, 64)
	for i := range rows {
		rows[i] = row
	}
	if err := f.writeRows(ctx, states, rows, order, revisions); err == nil || !strings.Contains(err.Error(), "did not take the row of") || !strings.Contains(err.Error(), jetstreamFull) {
		t.Fatalf("64 rows into 64 KiB: %v, want the refusal of one", err)
	}
	stored := 0
	for i, revision := range revisions {
		if revision == 0 {
			continue
		}
		stored++
		name := f.Sessions[i].Name
		if _, at, err := states.ReadRow(ctx, topology.FanoutSliceOf(name), name); err != nil || at != revision {
			t.Errorf("a row that the bucket took is gone after the refusal: at %d, %v", at, err)
		}
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	var has jetstream.StreamState
	testwait.Eventually(t, "the bucket to hold the rows that were on their way at the refusal", func() bool {
		has, err = holds(ctx, js, rigStreams[2])
		return err != nil || has.Msgs >= 10
	})
	if err != nil || has.Msgs < uint64(stored) || has.FirstSeq != 1 || has.NumDeleted != 0 || has.Bytes > 64<<10 {
		t.Fatalf("%d rows were answered, and the bucket holds %d in %d bytes, from %d on and without %d, %v; want each row that it took, within the cap", stored, has.Msgs, has.Bytes, has.FirstSeq, has.NumDeleted, err)
	}
}

const jetstreamFull = "maximum bytes exceeded"
