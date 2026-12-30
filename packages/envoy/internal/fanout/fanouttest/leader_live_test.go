//go:build natslive

package fanouttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

var fanoutStreams = []string{bus.Stream, native.MailboxStream, "KV_" + native.FanoutBucket}

func readerStacks() string {
	all := make([]byte, 1<<24)
	var readers []string
	for _, stack := range strings.Split(string(all[:runtime.Stack(all, true)]), "\n\n") {
		if strings.Contains(stack, "logread.(*Reader)") {
			readers = append(readers, stack)
		}
	}
	return strings.Join(readers, "\n\n")
}

// growingLog is a log that another program still writes while a replica reads it: the numbers of its
// first and last message, and those of each session's mail.
type growingLog struct {
	urls        []string
	first, last uint64
	mail        map[string][]uint64
	border      time.Time
	written     chan error
}

// growLog writes a list and a message for each session, and then more messages, one every pace. A message
// without an answer is sent again under its own id, so that the log holds each once.
func growLog(t *testing.T, ctx context.Context, urls []string, sessions, messages int, pace time.Duration) growingLog {
	t.Helper()
	if err := MakeStores(ctx, urls, 256<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	names := make([]string, sessions)
	var lists, mail []ReplayRecord
	message := func(i int) ReplayMessage {
		return ReplayMessage{Seq: uint64(1000 + i), Time: at(1), Subject: "notifications.agent." + names[i%sessions], Source: "agent", DataBytes: 600, To: []int32{int32(i % sessions)}}
	}
	for i := range names {
		names[i] = fmt.Sprintf("session%d", i)
		first := message(i)
		lists = append(lists, ReplayRecord{List: &ReplayList{Time: stageDay, Session: names[i], Kind: ListKind, Topics: []string{first.Subject}}})
		mail = append(mail, ReplayRecord{Message: &first})
	}
	w := readWindow(t, replayOf(t, names, append(lists, mail...)...), Arrangement{Name: "test", Span: time.Hour, Sets: 1})
	conn, err := nats.Connect(strings.Join(urls, ","), nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	g := growingLog{urls: urls, mail: map[string][]uint64{}, border: time.Now(), written: make(chan error, 1)}
	loaded, err := Load(ctx, conn, w, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	g.first, g.last = loaded.FirstSeq, loaded.LastSeq+uint64(messages)
	for i, seq := range loaded.Seqs {
		g.mail[names[i]] = append(g.mail[names[i]], seq)
	}
	for i := range messages {
		to := names[i%sessions]
		g.mail[to] = append(g.mail[to], loaded.LastSeq+1+uint64(i))
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		pad := bytes.Repeat([]byte{'x'}, 1<<16)
		for i := range messages {
			msg, _, err := dayMessage(message(sessions+i), fmt.Sprintf("grown-%d", i), 0, true, pad)
			for err == nil {
				asked, stop := context.WithTimeout(ctx, time.Second)
				_, failed := js.PublishMsg(asked, msg, jetstream.WithRetryAttempts(0), jetstream.WithExpectLastSequence(loaded.LastSeq+uint64(i)))
				stop()
				// Nobody else writes to the log, so a refused number means that an earlier try is stored.
				var refused *jetstream.APIError
				if failed == nil || errors.As(failed, &refused) && (refused.ErrorCode == 10071 || refused.ErrorCode == 10164) {
					break
				}
				time.Sleep(50 * time.Millisecond)
				err = ctx.Err()
			}
			if err != nil {
				g.written <- err
				return
			}
			time.Sleep(pace)
		}
		g.written <- nil
	}()
	return g
}

// seenPlace is a slice's place with the time at which the bucket stored it.
type seenPlace struct {
	slice  int
	logSeq uint64
	at     time.Time
}

// watchPlaces reads each slice's place again and again until stop, which gives what it saw.
func (g growingLog) watchPlaces(t *testing.T, ctx context.Context) (stop func() []seenPlace) {
	t.Helper()
	conn, err := nats.Connect(strings.Join(g.urls, ","), nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := context.WithCancel(ctx)
	seen := make(chan []seenPlace, 1)
	go func() {
		defer conn.Close()
		var places []seenPlace
		for ctx.Err() == nil {
			for slice := range native.FanoutSlices {
				asked, stop := context.WithTimeout(ctx, time.Second)
				raw, err := js.GetLastMsg("KV_"+native.FanoutBucket, fmt.Sprintf("$KV.%s.place.%d", native.FanoutBucket, slice), nats.Context(asked))
				stop()
				if err != nil {
					continue
				}
				if place, err := native.DecodeFanoutPlace(raw.Data); err == nil {
					places = append(places, seenPlace{slice, place.LogSeq, raw.Time})
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		seen <- places
	}()
	return func() []seenPlace { end(); return <-seen }
}

// play runs a replica on the growing log, starts disturb once each slice reads, and checks what stands
// at the end: each copy once and in its order, and no place ahead of a copy that was not yet stored.
func (g growingLog) play(t *testing.T, ctx context.Context, within time.Duration, disturb func()) ReplicaRun {
	t.Helper()
	places := g.watchPlaces(t, ctx)
	type result struct {
		run ReplicaRun
		err error
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan result, 1)
	go func() {
		run, err := RunReplica(ctx, ReplicaConfig{URLs: g.urls, Process: "own", LogFirst: g.first, LogLast: g.last, InstructionsFrom: g.border, GiveUp: 10 * time.Minute})
		done <- result{run, err}
	}()
	if err := AwaitPlaces(ctx, g.urls, g.first); err != nil {
		t.Fatalf("the slices do not start: %v", err)
	}
	disturb()
	var r result
	select {
	case r = <-done:
	case <-time.After(within):
		stacks := readerStacks()
		cancel()
		for _, s := range (<-done).run.Slices {
			t.Logf("slice %d: read %d of %d, done %v, error %q", s.Slice, s.Read, g.last-g.first+1, s.Done, s.Err)
		}
		t.Fatalf("the replica stands still %s after the disturbance. Its readers:\n%s", within, stacks)
	}
	seen := places()
	if r.err != nil {
		t.Fatalf("RunReplica: %v", r.err)
	}
	for _, s := range r.run.Slices {
		if !s.Done || s.Err != "" || s.Read != int64(g.last-g.first+1) {
			t.Errorf("slice %d: read %d of %d, done %v, error %q", s.Slice, s.Read, g.last-g.first+1, s.Done, s.Err)
		}
	}
	if err := <-g.written; err != nil {
		t.Fatalf("write the log: %v", err)
	}
	stored, err := ReadCopies(ctx, g.urls, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]uint64{}
	for _, c := range stored {
		got[c.Session] = append(got[c.Session], c.LogSeq)
	}
	for session, want := range g.mail {
		if fmt.Sprint(got[session]) != fmt.Sprint(want) {
			t.Errorf("%s's mailbox holds the log's %v, want each of %v once and in order", session, got[session], want)
		}
	}
	for _, p := range seen {
		for _, c := range stored {
			if topology.FanoutSliceOf(c.Session) == p.slice && c.LogSeq <= p.logSeq && time.Unix(0, c.StoredAt).After(p.at) {
				t.Fatalf("slice %d's place %d stood at %s, before the copy of %d to %s at %s", p.slice, p.logSeq, p.at, c.LogSeq, c.Session, time.Unix(0, c.StoredAt))
			}
		}
	}
	if len(seen) == 0 {
		t.Error("no place was seen")
	}
	return r.run
}

// moveLeader makes the server to the leader of stream, or another than now where to is empty.
func moveLeader(ctx context.Context, conn *nats.Conn, stream, to string) error {
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	from := ""
	for {
		info, err := js.StreamInfo(stream, nats.MaxWait(time.Second))
		if err == nil && info.Cluster.Leader != "" {
			switch {
			case info.Cluster.Leader == to, to == "" && from != "" && info.Cluster.Leader != from:
				return nil
			case from == "":
				from = info.Cluster.Leader
			}
			ask := []byte(`{}`)
			if to != "" {
				if ask, err = json.Marshal(map[string]any{"placement": map[string]string{"preferred": to}}); err != nil {
					return err
				}
			}
			_, _ = conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, ask, time.Second)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s has no other leader: %w", stream, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestAReplicaGoesOnWhileEachStoreChangesItsLeader(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	g := growLog(t, ctx, cluster.URLs(), 24, 600, 10*time.Millisecond)
	conn := testnats.Connect(t, cluster.URL())
	g.play(t, ctx, 40*time.Second, func() {
		for range 3 {
			for _, stream := range fanoutStreams {
				if err := moveLeader(ctx, conn, stream, ""); err != nil {
					t.Error(err)
				}
			}
		}
	})
}

func TestAReplicaGoesOnAfterAServerIsKilled(t *testing.T) {
	server := cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: "../../..", Target: "github.com/nats-io/nats-server/v2"})
	for name, leadsMetadata := range map[string]bool{"the leader of the metadata": true, "the leader of the log, the mailboxes and the bucket": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testnats.Context(t)
			rig, err := OpenRig(ctx, RigConfig{Server: server, Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := rig.Stop(); err != nil {
					t.Logf("stop the rig: %v", err)
				}
			})
			if err := rig.Start(ctx); err != nil {
				t.Fatal(err)
			}
			g := growLog(t, ctx, rig.URLs, 24, 1200, 10*time.Millisecond)
			text, ok, err := rig.metaLeader(http.DefaultClient)
			var metadata string
			if _, scanned := fmt.Sscanf(text, "leader %s holds", &metadata); err != nil || !ok || scanned != nil {
				t.Fatalf("the metadata's leader: %q, %v, %v", text, err, scanned)
			}
			names := []string{memberName(0), memberName(1), memberName(2)}
			streams := names[(slices.Index(names, metadata)+1)%members]
			killed := streams
			if leadsMetadata {
				killed = metadata
			}
			conn, err := nats.Connect(rig.URL(), nats.MaxReconnects(-1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			for _, stream := range fanoutStreams {
				if err := moveLeader(ctx, conn, stream, streams); err != nil {
					t.Fatal(err)
				}
			}
			there := 0
			run := g.play(t, ctx, 45*time.Second, func() {
				js, err := jetstream.New(conn)
				if err != nil {
					t.Error(err)
					return
				}
				log, err := js.Stream(ctx, bus.Stream)
				if err != nil {
					t.Error(err)
					return
				}
				consumers := 0
				for info := range log.ListConsumers(ctx).Info() {
					consumers++
					if info.Cluster != nil && info.Cluster.Leader == killed {
						there++
					}
				}
				running, err := rig.own[slices.Index(names, killed)].running()
				if err == nil {
					err = running.cmd.Process.Kill()
				}
				if err != nil {
					t.Error(err)
				}
				t.Logf("killed %s: the metadata's leader is %s, the stores' %s, and %d of the readers' %d consumers stood there", killed, metadata, streams, there, consumers)
			})
			noted := map[string]int{}
			for _, s := range run.Slices {
				for _, n := range s.Notes {
					noted[fmt.Sprintf("%s %s", n.What, n.Kind)]++
				}
			}
			t.Logf("noted: %v", noted)
			if there > 0 && noted["log restart"] == 0 {
				t.Errorf("%d readers lost their consumer and none noted a new start: %v", there, noted)
			}
			// Each store elects its new leader by itself, so which of the writes meet the gap differs from run to run.
			if !leadsMetadata && noted["copy wait"]+noted["row wait"]+noted["place wait"] == 0 {
				t.Errorf("the stores' leader was killed and no write waited: %v", noted)
			}
		})
	}
}
