package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheKVObserverRecordsARevisionThatANewerWriteReplacesAtOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("legacy JetStream: %v", err)
	}
	ctx := testnats.Context(t)
	if err := crProvisionBuckets(ctx, conn); err != nil {
		t.Fatalf("CI bucket: %v", err)
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	path := filepath.Join(t.TempDir(), "kv.jsonl")
	out, err := crCreateJSONL(path)
	if err != nil {
		t.Fatalf("kv.jsonl: %v", err)
	}
	t.Cleanup(func() { _ = out.close() })
	kv, err := startCrKVObserver(ctx, conn, js, out)
	if err != nil {
		t.Fatalf("attach the KV observer: %v", err)
	}
	t.Cleanup(kv.stop)

	const writers, headsEach = 8, 200
	acknowledged := make([]map[uint64]*nats.Msg, writers)
	failures := make(chan error, writers)
	var wrote sync.WaitGroup
	for w := range writers {
		wrote.Go(func() {
			acknowledged[w] = map[uint64]*nats.Msg{}
			for i := range headsEach {
				n := w*headsEach + i + 1
				key := crKVSubjectPrefix + crFixtureKey(n)
				writes := []*nats.Msg{{Subject: key, Data: observedRecord(t, n, false)}, {Subject: key, Data: observedRecord(t, n, true)}}
				if n%4 == 0 {
					read := crKVSubjectPrefix + "read." + crFixtureKey(n)
					del := nats.NewMsg(read)
					del.Header.Set("KV-Operation", "DEL")
					writes = append(writes, &nats.Msg{Subject: read, Data: []byte(`{"kind":"read"}`)}, del)
				}
				acks := make([]nats.PubAckFuture, len(writes))
				for j, m := range writes {
					ack, err := legacy.PublishMsgAsync(m)
					if err != nil {
						failures <- fmt.Errorf("write %s: %w", m.Subject, err)
						return
					}
					acks[j] = ack
				}
				for j, ack := range acks {
					select {
					case stored := <-ack.Ok():
						acknowledged[w][stored.Sequence] = writes[j]
					case err := <-ack.Err():
						failures <- fmt.Errorf("write %s: %w", writes[j].Subject, err)
						return
					case <-ctx.Done():
						failures <- fmt.Errorf("acknowledge %s: %w", writes[j].Subject, ctx.Err())
						return
					}
				}
			}
		})
	}
	testwait.Returns(t, "all KV writers to receive their acknowledgements", wrote.Wait)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if t.Failed() {
		t.FailNow()
	}

	written := map[uint64]*nats.Msg{}
	for _, each := range acknowledged {
		for rev, m := range each {
			written[rev] = m
		}
	}
	stream, err := js.Stream(ctx, crKVStream)
	if err != nil {
		t.Fatalf("stream %s: %v", crKVStream, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream %s: %v", crKVStream, err)
	}
	if info.Config.MaxMsgsPerSubject != 1 || info.Config.Storage != jetstream.FileStorage {
		t.Fatalf("the CI bucket must keep history 1 in file storage: %+v", info.Config)
	}
	last := info.State.LastSeq
	if uint64(len(written)) != last {
		t.Fatalf("%d writes were acknowledged, and the stream's last revision is %d", len(written), last)
	}
	testwait.Until(t, fmt.Sprintf("the KV observer to write revision %d, the stream's last", last), func() (uint64, bool) {
		at := kv.last()
		return at, at >= last
	})
	if target, caught := kv.catchUp(ctx, time.Minute); !caught || target != last {
		t.Fatalf("catch-up answered %d, %t; want %d, true", target, caught, last)
	}
	kv.stop()
	select {
	case err := <-kv.failed:
		t.Fatalf("the observer failed: %v", err)
	default:
	}
	record := kv.record(crKVSubjectPrefix + ">")
	if len(record.Gaps) != 0 || len(record.Errors) != 0 {
		t.Fatalf("the observer recorded %d gaps, %+v, and errors %q", len(record.Gaps), record.Gaps, record.Errors)
	}
	if record.FirstSeq != 1 || record.LastSeq != last || record.Lines != int64(last) {
		t.Fatalf("the observer read revisions %d to %d in %d lines, want 1 to %d in %d", record.FirstSeq, record.LastSeq, record.Lines, last, last)
	}
	if err := out.close(); err != nil {
		t.Fatalf("kv.jsonl: %v", err)
	}
	lines, err := crReadJSONL[crKVEntry](path)
	if err != nil {
		t.Fatalf("read kv.jsonl: %v", err)
	}
	if uint64(len(lines)) != last {
		t.Fatalf("kv.jsonl holds %d lines, want %d", len(lines), last)
	}
	for i, line := range lines {
		rev := uint64(i + 1)
		m := written[rev]
		key, op := strings.TrimPrefix(m.Subject, crKVSubjectPrefix), "put"
		if m.Header.Get("KV-Operation") == "DEL" {
			op = "del"
		}
		if line.Rev != rev || line.Key != key || line.Op != op || line.Bytes != len(m.Data) || line.Error != "" || line.T.IsZero() {
			t.Fatalf("line %d is revision %d, %s %s of %d bytes at %s (error %q); want revision %d, %s %s of %d bytes", i+1, line.Rev, line.Op, line.Key, line.Bytes, line.T, line.Error, rev, op, key, len(m.Data))
		}
		if line.Kind != crKeyKind(key) || !bytes.Equal(line.Value, m.Data) {
			t.Fatalf("revision %d decoded as kind %q, value %s; want kind %q, value %s", rev, line.Kind, line.Value, crKeyKind(key), m.Data)
		}
		if op != "del" {
			continue
		}
		marker, err := stream.GetLastMsgForSubject(ctx, m.Subject)
		if err != nil {
			t.Fatalf("read the delete of %s: %v", key, err)
		}
		if marker.Sequence != rev || !line.T.Equal(marker.Time) {
			t.Fatalf("revision %d, the delete of %s, is written at %s; the stream holds it at revision %d, stored at %s", rev, key, line.T, marker.Sequence, marker.Time)
		}
	}
}

func observedRecord(t *testing.T, n int, webhook bool) []byte {
	t.Helper()
	b, err := json.Marshal(cistore.State{Owner: crOwner, Repo: crRepo, Number: strconv.Itoa(n), SHA: crHeadSHA(n), Generation: 1, Webhook: webhook})
	if err != nil {
		t.Errorf("record of head %d: %v", n, err)
	}
	return b
}

func TestCIRequestedAnOutputThatFailsAfterOLeavesTheRunErrorsUnchanged(t *testing.T) {
	t.Parallel()
	writeFails := func(t *testing.T, out *crJSONL, file *os.File) time.Time {
		out.write(map[string]string{"row": "lost"})
		at := out.fault().At
		if at.IsZero() {
			t.Fatal("the failed write recorded no time")
		}
		return at
	}
	for _, row := range []struct {
		name          string
		end           func(t *testing.T, out *crJSONL, file *os.File) time.Time
		errors, after int
	}{
		{"a write that fails after O", func(t *testing.T, out *crJSONL, file *os.File) time.Time {
			return writeFails(t, out, file).Add(-time.Nanosecond)
		}, 1, 1},
		{"a write that fails at O", writeFails, 2, 0},
		{"a close that fails after O with no failed write before it", func(t *testing.T, out *crJSONL, file *os.File) time.Time {
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			return time.Now().UTC()
		}, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file, err := os.Create(filepath.Join(t.TempDir(), "cold-arrivals.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			close(release)
			out := &crJSONL{path: file.Name(), f: file, w: bufio.NewWriter(crHeldRow{w: file, row: []byte("lost"), release: release, err: crNoSpace})}
			record := crRunRecord{ObservationEnd: row.end(t, out, file), Errors: []string{"a fault before O"}}
			crCloseLogs(&record, []*crJSONL{out})
			if len(record.Errors) != row.errors || record.Errors[0] != "a fault before O" || len(record.ErrorsAfterEnd) != row.after {
				t.Errorf("O %s, output failure %+v: errors %q, after O %q; want %d errors, the first unchanged, and %d after O", record.ObservationEnd, out.fault(), record.Errors, record.ErrorsAfterEnd, row.errors, row.after)
			}
		})
	}
}
