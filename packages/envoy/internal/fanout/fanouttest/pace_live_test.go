//go:build natslive

package fanouttest

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func storedConfig(t *testing.T, ctx context.Context, js jetstream.JetStream, name string) jetstream.StreamConfig {
	t.Helper()
	stream, err := js.Stream(ctx, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return stream.CachedInfo().Config
}

func TestMakeStoresGivesTheLogTheSettingsFanoutRequires(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	js, err := jetstream.New(testnats.Connect(t, cluster.URL()))
	if err != nil {
		t.Fatal(err)
	}
	log := storedConfig(t, ctx, js, bus.Stream)
	if err := logread.CheckSettings(log); err != nil {
		t.Fatalf("the rig's log: %v", err)
	}
	if !slices.Contains(log.Subjects, native.SessionListPrefix+">") || log.Replicas != 3 || log.Metadata[bus.StreamIDMetadataKey] == "" {
		t.Fatalf("the rig's log carries %v on %d copies with identity %q: want the list subjects on 3 copies and an identity", log.Subjects, log.Replicas, log.Metadata[bus.StreamIDMetadataKey])
	}
	mailboxes := storedConfig(t, ctx, js, native.MailboxStream)
	if mailboxes.Discard != jetstream.DiscardOld || mailboxes.MaxBytes != 1<<20 || mailboxes.Replicas != 3 || mailboxes.Metadata[bus.StreamIDMetadataKey] == "" {
		t.Fatalf("the rig's mailboxes: %+v, want the oldest discarded beyond 1 MiB on 3 copies, with an identity", mailboxes)
	}
	bucket := storedConfig(t, ctx, js, "KV_"+native.FanoutBucket)
	if !bucket.AllowMsgTTL || bucket.AllowRollup || !bucket.DenyDelete || bucket.DenyPurge || bucket.MaxMsgsPerSubject != 1 {
		t.Fatalf("the rig's envoy_fanout: %+v, want one value a key, ages on messages, no roll-up and no delete", bucket)
	}
}

func TestTheDayKeepsItsOrderInALogThatTakesTheListsLate(t *testing.T) {
	_, uri := testnats.Start(t)
	ctx := testnats.Context(t)
	js, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatal(err)
	}
	log := jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.dispatch.>", "notifications.github.>"}}
	if _, err := js.CreateStream(ctx, log); err != nil {
		t.Fatal(err)
	}
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	conn := testnats.Connect(t, uri)
	const reads = 2
	quiet := conn.Stats().OutMsgs
	type result struct {
		loaded *Loaded
		err    error
	}
	done := make(chan result, 1)
	go func() {
		loaded, err := Load(ctx, conn, &staged, LoadConfig{})
		done <- result{loaded, err}
	}()
	for conn.Stats().OutMsgs <= quiet+reads {
		select {
		case r := <-done:
			t.Fatalf("Load ended before it wrote: %+v, %v", r.loaded, r.err)
		case <-time.After(time.Millisecond):
		}
	}
	log.Subjects = append(log.Subjects, native.SessionListPrefix+">")
	if _, err := js.UpdateStream(ctx, log); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil {
		t.Fatalf("Load: %v", r.err)
	}
	if r.loaded.FirstSeq != 1 || r.loaded.LastSeq != 14 {
		t.Fatalf("the day took %d to %d of the log, want 1 to 14", r.loaded.FirstSeq, r.loaded.LastSeq)
	}
}

func TestAStagedDayLoadsAtItsStoredSizesAndEverySliceOfTheReplicaPassesIt(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	conn := testnats.Connect(t, cluster.URL())
	border := time.Now()
	loaded, err := Load(ctx, conn, &staged, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Messages != 7 || loaded.Lists != 7 || loaded.LastSeq-loaded.FirstSeq+1 != 14 || loaded.Grown != 0 {
		t.Fatalf("loaded %+v: want 7 messages and 7 list entries in 14 numbers, none grown", loaded)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	log, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	first, err := log.GetMsg(ctx, loaded.Seqs[0])
	if err != nil {
		t.Fatal(err)
	}
	if first.Subject != watched || len(first.Data) != 900 || first.Header.Get("Nats-Msg-Id") != "pace-100" {
		t.Fatalf("the log's first message of the day: %s, %d bytes, Nats-Msg-Id %q; want %s at its 900 stored bytes with its own id", first.Subject, len(first.Data), first.Header.Get("Nats-Msg-Id"), watched)
	}
	a := "notifications.envoy.list.a"
	var writes []string
	for seq := loaded.FirstSeq; seq <= loaded.LastSeq; seq++ {
		raw, err := log.GetMsg(ctx, seq)
		if err != nil {
			t.Fatal(err)
		}
		if raw.Subject != a {
			continue
		}
		entry, err := FixtureLists{}.DecodeList(raw.Subject, raw.Header, raw.Data)
		if err != nil {
			t.Fatal(err)
		}
		if len(writes) > 0 && entry.WriteBefore != writes[len(writes)-1] {
			t.Fatalf("a's list entry %s names %q before it, want %q", entry.WriteID, entry.WriteBefore, writes[len(writes)-1])
		}
		writes = append(writes, entry.WriteID)
	}
	if len(writes) != 4 {
		t.Fatalf("a has %d list entries in the log, want 4", len(writes))
	}

	windows := Windows(loaded, topology.FanoutSliceOf, native.FanoutSlices)
	var marks []uint64
	for _, w := range windows {
		marks = append(marks, w.PrevSeq, w.LastSeq)
	}
	run, err := RunReplica(ctx, ReplicaConfig{
		URLs: cluster.URLs(), Process: t.Name(), LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq,
		Marks: marks, InstructionsFrom: border, GiveUp: time.Minute,
	})
	if err != nil {
		t.Fatalf("RunReplica: %v", err)
	}
	if len(run.Slices) != native.FanoutSlices {
		t.Fatalf("the replica ran %d slices, want %d", len(run.Slices), native.FanoutSlices)
	}
	var copies int64
	for _, s := range run.Slices {
		if !s.Done || s.Err != "" || s.Read != 14 || s.CopyErrors != 0 || s.Places == 0 {
			t.Fatalf("slice %d: %+v, want all 14 numbers read and passed with no error and a stored place", s.Slice, s)
		}
		copies += s.Copies
		for _, m := range s.Marks {
			if m.Seconds < 0 {
				t.Fatalf("slice %d never passed mark %d", s.Slice, m.Seq)
			}
		}
	}
	if copies != 13 {
		t.Fatalf("the replica wrote %d copies, want the listener's 13", copies)
	}
	judged := Judge(windows, run)
	if len(judged.Replica) != len(windows) || judged.Replica[0].Seconds < 0 {
		t.Fatalf("the replica's day was not measured: %+v", judged.Replica)
	}
}
