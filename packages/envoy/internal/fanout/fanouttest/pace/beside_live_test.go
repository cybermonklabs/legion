//go:build natslive

package pace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// standingServices are the log, the mailboxes and fan-out's bucket on servers that stand, the list of session a
// of each set as a read service writes it, a fan-out that reads on until the test ends, and another writer in
// the log. The mailboxes let the test delete a copy.
func standingServices(t *testing.T, sets int) *nats.Conn {
	t.Helper()
	ctx, stop := context.WithCancel(testnats.Context(t))
	cluster := testnats.StartCluster(t, 3)
	if err := fanouttest.MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, cluster.URL())
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	mailboxes := fanouttest.MailboxStream(1<<20, strings.Repeat("b", 32))
	mailboxes.DenyDelete = false
	if err := js.DeleteStream(mailboxes.Name, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&mailboxes, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	for set := range sets {
		session := fanouttest.SetName("a", set, sets)
		body, err := json.Marshal(fanouttest.FixtureListEntry{Session: session, Kind: fanouttest.ListKind, Topics: []string{"notifications.agent." + session}, Context: rightsOf(session), Change: 1})
		if err != nil {
			t.Fatal(err)
		}
		list := &nats.Msg{Subject: native.SessionListPrefix + session, Data: body, Header: nats.Header{fanouttest.FixtureListWriteHeader: {fmt.Sprintf("%032x", set+1)}}}
		if _, err := js.PublishMsg(list, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	var running sync.WaitGroup
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
	running.Go(func() {
		_, err := fanouttest.RunReplica(ctx, fanouttest.ReplicaConfig{URLs: cluster.URLs(), Process: "beside", LogFirst: 1, LogLast: 1 << 40, InstructionsFrom: time.Now(), GiveUp: 5 * time.Minute})
		if err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	if err := fanouttest.AwaitPlaces(ctx, cluster.URLs(), uint64(sets)); err != nil {
		t.Fatal(err)
	}
	running.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			id, topic := fmt.Sprintf("another-%d", i), "notifications.agent."+[]string{"elsewhere", "a-0"}[i%2]
			data, err := json.Marshal(listenerwire.Envelope{EventID: id, Source: "agent", SourceEventID: id, Topic: topic, DedupeKey: id, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "x", TraceID: id})
			if err == nil {
				_, err = js.Publish(topic, data, nats.Context(ctx))
			}
			if err != nil && ctx.Err() == nil {
				t.Error(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	return conn
}

func TestAPlayBesideServicesThatRunNamesTheOneCopyThatIsGone(t *testing.T) {
	t.Parallel()
	const sets, messages = 2, 4
	ctx, conn := testnats.Context(t), standingServices(t, sets)
	a := fanouttest.Arrangement{Name: "beside", From: time.Minute, Lead: time.Second, Span: 2 * time.Second, Sets: sets, Paced: true, NoConditions: true}
	records := []fanouttest.ReplayRecord{{List: &fanouttest.ReplayList{Time: stagedFrom, Session: "a", Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.a"}}}}
	for i := range messages {
		at := a.From - 500*time.Millisecond + time.Duration(i)*500*time.Millisecond
		records = append(records, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: uint64(7 + i), Time: stagedFrom.Add(at), Subject: "notifications.agent.a", Source: "agent", DataBytes: 600, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}})
	}
	rec, out := &Record{}, t.TempDir()
	Play(ctx, PlayConfig{Arrangement: a, Log: conn, Mailboxes: conn, NoLists: true, Replay: stagedDay(t, []string{"a"}, records...), Out: out, Ends: time.Now().Add(time.Hour)}, rec)
	if r := rec.Result; r.Ended != "" || r.NotPlayed || !rec.Read || !rec.LogRead {
		t.Fatalf("the play ended with %q, played nothing: %v, was read: %v, its log too: %v", r.Ended, r.NotPlayed, rec.Read, rec.LogRead)
	}
	l := rec.Loaded
	if len(l.Seqs) != sets*messages || l.LastSeq-l.FirstSeq < sets*messages || l.Lists != 0 {
		t.Fatalf("the load took the numbers %v, %d to %d, with %d lists; want %d numbers with those of the other writer between them, and no list", l.Seqs, l.FirstSeq, l.LastSeq, l.Lists, sets*messages)
	}
	if told, err := os.ReadFile(filepath.Join(out, BeganFile)); err != nil || string(told) != l.Began.Format(time.RFC3339Nano)+"\n" {
		t.Fatalf("the driver hears that the play began at %q, %v; want %s", told, err, l.Began)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if list, err := js.GetLastMsg(bus.Stream, native.SessionListPrefix+"a-0", nats.Context(ctx)); err != nil || list.Sequence != 1 {
		t.Fatalf("a-0's list after the play: %+v, %v; want the read service's alone", list, err)
	}
	var ours []fanouttest.StoredCopy
	for _, c := range rec.Stored {
		for _, seq := range l.Seqs {
			if c.LogSeq == seq {
				ours = append(ours, c)
			}
		}
	}
	if err := rec.ReadHosts([]string{driversRecord(t, sets, ours)}); err != nil {
		t.Fatal(err)
	}
	summary, err := rec.Judge(runProcesses, t.TempDir())
	if err != nil || !strings.Contains(summary, "\npace PASS ") || !strings.Contains(summary, fmt.Sprintf("each of %d copies reached its host", sets*messages)) || strings.Contains(summary, "nothing is said: 0\n") {
		t.Fatalf("beside services that did their part: %v, want a pass that counts the copies of the other writer's messages apart:\n%s", err, summary)
	}

	gone := ours[len(ours)-1]
	if err := js.DeleteMsg(native.MailboxStream, gone.Seq, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	beside, err := fanouttest.OpenBeside(ctx, conn, conn)
	if err != nil {
		t.Fatal(err)
	}
	over, end := context.WithCancel(ctx)
	end()
	if rec.Stored, err = beside.AwaitCopies(ctx, over, rec.window, l, 0); err != nil {
		t.Fatal(err)
	}
	summary, err = rec.Judge(runProcesses, t.TempDir())
	if named := fmt.Sprintf("has no copy of %d\n", gone.LogSeq); err == nil || !strings.Contains(summary, "\npace MISS ") || !strings.Contains(summary, gone.Session+" of slice ") || !strings.Contains(summary, named) {
		t.Fatalf("with %s's copy of %d gone: %v, want a miss that names it:\n%s", gone.Session, gone.LogSeq, err, summary)
	}
}
