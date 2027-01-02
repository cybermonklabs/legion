//go:build natslive

package pace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func writesList(ctx context.Context, js nats.JetStreamContext, set, sets int, topics ...string) (seq uint64, err error) {
	session := fanouttest.SetName("a", set, sets)
	entry := fanouttest.FixtureListEntry{Session: session, Kind: fanouttest.ListKind, Topics: append(topics, "notifications.agent."+session), Context: rightsOf(session), Change: uint64(1 + len(topics))}
	if len(topics) > 0 {
		entry.WriteBefore = fmt.Sprintf("%032x", set+1)
	}
	return storesEntry(ctx, js, entry, sets*len(topics)+set+1)
}

func storesEntry(ctx context.Context, js nats.JetStreamContext, entry fanouttest.FixtureListEntry, write int) (seq uint64, err error) {
	body, err := json.Marshal(entry)
	if err != nil {
		return 0, err
	}
	list := &nats.Msg{Subject: native.SessionListPrefix + entry.Session, Data: body, Header: nats.Header{fanouttest.FixtureListWriteHeader: {fmt.Sprintf("%032x", write)}}}
	stored, err := js.PublishMsg(list, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return stored.Sequence, nil
}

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
		if _, err := writesList(ctx, js, set, sets); err != nil {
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
	const sets, messages, topic = 2, 6, "notifications.dispatch.issue.DEMO"
	ctx, conn := testnats.Context(t), standingServices(t, sets)
	a := fanouttest.Arrangement{Name: "beside", From: time.Minute, Lead: time.Second, Span: 2 * time.Second, Sets: sets, Paced: true, NoConditions: true}
	records := []fanouttest.ReplayRecord{{List: &fanouttest.ReplayList{Time: stagedFrom, Session: "a", Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.a"}}}}
	message := func(at time.Duration, subject, source string) {
		records = append(records, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: uint64(7 + len(records)), Time: stagedFrom.Add(a.From + at), Subject: subject, Source: source, DataBytes: 900, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}})
	}
	for i := range messages - 2 {
		message(time.Duration(i-1)*500*time.Millisecond, "notifications.agent.a", "agent")
	}
	records = append(records, fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: stagedFrom.Add(a.From + 1100*time.Millisecond), Session: "a", Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.a", topic + ".>"}}})
	message(1200*time.Millisecond, topic+".DEMO-1.comment.created", "dispatch")
	message(1900*time.Millisecond, topic+".DEMO-1.comment.created", "dispatch")
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var wrote [sets]uint64
	var writing sync.WaitGroup
	for set := range sets {
		writing.Go(func() {
			project := fmt.Sprintf("%sS%d.", topic, set)
			for ctx.Err() == nil {
				if _, err := js.GetLastMsg(bus.Stream, project+fmt.Sprintf("DEMOS%d-1.comment.created", set), nats.Context(ctx)); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			var err error
			if wrote[set], err = writesList(ctx, js, set, sets, project+">"); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}
	rec, out := &Record{}, t.TempDir()
	Play(ctx, PlayConfig{Arrangement: a, Log: conn, Mailboxes: conn, Lists: fanouttest.FixtureLists{}, Replay: stagedDay(t, []string{"a"}, records...), Out: out, Ends: time.Now().Add(time.Hour), secondWithin: time.Millisecond}, rec)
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
	writing.Wait()
	if list, err := js.GetLastMsg(bus.Stream, native.SessionListPrefix+"a-0", nats.Context(ctx)); err != nil || list.Sequence != wrote[0] || !slices.Equal(l.ListSeqs, wrote[:]) {
		t.Fatalf("a-0's list after the play: %+v, %v, and the lists' places %v; want the read service's alone, at %v", list, err, l.ListSeqs, wrote)
	}
	for set, seq := range wrote {
		at := slices.IndexFunc(rec.Lists, func(list fanouttest.StoredList) bool { return list.Seq == seq })
		if list, err := js.GetMsg(bus.Stream, seq, nats.Context(ctx)); err != nil || len(rec.Lists) != sets || at < 0 || rec.Lists[at].Subject != list.Subject || !slices.Equal(rec.Lists[at].Body, list.Data) ||
			rec.Lists[at].Header.Get(fanouttest.FixtureListWriteHeader) != list.Header.Get(fanouttest.FixtureListWriteHeader) || rec.Lists[at].StoredAt != list.Time.UnixNano() {
			t.Fatalf("the record holds the lists' entries %+v, %v; want that of set %d as the log has it at %d, and no other than the sets' own", rec.Lists, err, set, seq)
		}
	}
	clear(l.ListSeqs)
	if err := rec.findLists(fanouttest.FixtureLists{}); err != nil || !slices.Equal(l.ListSeqs, wrote[:]) {
		t.Fatalf("a later judge finds the lists of the record at %v, %v; want them at %v", l.ListSeqs, err, wrote)
	}
	var ours []fanouttest.StoredCopy
	for _, c := range rec.Stored {
		for _, seq := range l.Seqs {
			if c.LogSeq == seq {
				ours = append(ours, c)
			}
		}
	}
	if err := rec.ReadHosts([]string{driversRecord(t, sets, ours, time.Millisecond, time.Time{})}); err != nil {
		t.Fatal(err)
	}
	summary, err := rec.Judge(runProcesses, t.TempDir())
	if err != nil || !strings.Contains(summary, "\npace PASS ") || !strings.Contains(summary, fmt.Sprintf("each of %d copies reached its host", len(ours))) || strings.Contains(summary, "nothing is said: 0\n") ||
		!strings.Contains(summary, "the day's 2 list changes count from where") || len(ours) > sets*(messages-1) {
		t.Fatalf("beside services that did their part, and lists that came after the first message on their topic: %v with %d copies, want a pass that owes nobody that message, and counts the copies of the other writer's messages apart:\n%s", err, len(ours), summary)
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
	if rec.Stored, err = beside.AwaitCopies(ctx, over, rec.window, l, 0, nil); err != nil {
		t.Fatal(err)
	}
	summary, err = rec.Judge(runProcesses, t.TempDir())
	if named := fmt.Sprintf("has no copy of %d\n", gone.LogSeq); err == nil || !strings.Contains(summary, "\npace MISS ") || !strings.Contains(summary, gone.Session+" of slice ") || !strings.Contains(summary, named) {
		t.Fatalf("with %s's copy of %d gone: %v, want a miss that names it:\n%s", gone.Session, gone.LogSeq, err, summary)
	}
}

type beforeWrites struct {
	net.Conn
	of   string
	then func()
}

func (c beforeWrites) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(c.of)) {
		c.then()
	}
	return c.Conn.Write(p)
}

func (c beforeWrites) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	return &beforeWrites{conn, c.of, c.then}, err
}

type mailing = func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error

func storesCopies(copies int) mailing {
	return func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error {
		for range copies {
			if _, err := js.PublishMsg(mail, nats.Context(ctx)); err != nil {
				return err
			}
		}
		return nil
	}
}

const shortWait = 4 * time.Second

func playsOneMessage(play context.Context, t *testing.T, listed, secondWithin time.Duration, lists route.ListDecoder, onMessage, onLogTimes mailing, changes ...func(*PlayConfig)) *Record {
	t.Helper()
	_, url := testnats.Start(t)
	ctx, conn := testnats.Context(t), testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for name, subjects := range map[string][]string{bus.Stream: {"notifications.agent.>", native.SessionListPrefix + ">"}, native.MailboxStream: {native.SessionMailboxPrefix + ">"}} {
		if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: subjects}, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	copied := make(chan *nats.Msg, 1)
	if _, err := js.Subscribe("notifications.agent.a", func(message *nats.Msg) {
		of, err := message.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		header, err := native.CopyHeader{MailboxID: "mailboxes", LogSeq: of.Sequence.Stream, LogID: "log", ListSeq: 1, MessageID: fanouttest.FixtureContext("message"), Kind: native.SessionMailCopyKindMessage, LogTime: of.Timestamp.UnixNano()}.Encode()
		if err != nil {
			t.Error(err)
			return
		}
		mail := &nats.Msg{Subject: native.SessionMailboxPrefix + "a." + rightsOf("a"), Header: header}
		if err := onMessage(ctx, js, mail); err != nil {
			t.Error(err)
		}
		copied <- mail
	}, nats.OrderedConsumer()); err != nil {
		t.Fatal(err)
	}
	reads := sync.OnceFunc(func() {
		if err := onLogTimes(ctx, js, <-copied); err != nil {
			t.Error(err)
		}
	})
	log := testnats.Connect(t, url, nats.SetCustomDialer(beforeWrites{of: `"headers_only":true`, then: reads}))
	records := []fanouttest.ReplayRecord{
		{List: &fanouttest.ReplayList{Time: stagedFrom.Add(listed), Session: "a", Kind: fanouttest.ListKind, Topics: []string{"notifications.agent.a"}}},
		{Message: &fanouttest.ReplayMessage{Seq: 8, Time: stagedFrom.Add(time.Minute), Subject: "notifications.agent.a", Source: "agent", DataBytes: 900, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}},
	}
	if listed > time.Minute {
		slices.Reverse(records)
		records[0].Message.To = nil
		records[1].List.Topics = []string{followed}
	}
	day := stagedDay(t, []string{"a"}, records...)
	rec := &Record{}
	cfg := PlayConfig{Arrangement: fanouttest.Arrangement{Name: "beside", From: time.Minute, Span: time.Second, Sets: 1, Paced: true, NoConditions: true}, Log: log, Mailboxes: conn,
		Lists: lists, Replay: day, Out: t.TempDir(), Ends: time.Now().Add(time.Hour), secondWithin: secondWithin}
	for _, change := range changes {
		change(&cfg)
	}
	Play(play, cfg, rec)
	return rec
}

func TestASecondCopyThatComesAfterAllOwedOnesIsNamed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                string
		after, secondWithin time.Duration
	}{
		{"while the play reads the log", 0, shortWait},
		{"later, from a slice that was taken", fanouttest.TakeoverWithin, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var writing sync.WaitGroup
			rec := playsOneMessage(testnats.Context(t), t, 0, c.secondWithin, fanouttest.FixtureLists{}, storesCopies(1), func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error {
				if c.after == 0 {
					return storesCopies(1)(ctx, js, mail)
				}
				writing.Go(func() {
					time.Sleep(c.after)
					if err := storesCopies(1)(ctx, js, mail); err != nil {
						t.Error(err)
					}
				})
				return nil
			})
			writing.Wait()
			if r := rec.Result; r.Ended != "" || !rec.Read || !rec.LogRead {
				t.Fatalf("the play ended with %q, was read: %v, its log too: %v", r.Ended, rec.Read, rec.LogRead)
			}
			if summary, err := rec.Judge(runProcesses, t.TempDir()); err == nil || !strings.Contains(summary, "1 of 1 copies were stored twice") {
				t.Errorf("a second copy that came after all owed ones were read, and before the play's end: %v, want a miss that names it:\n%s", err, summary)
			}
		})
	}
}

const (
	listedLate = time.Minute + 100*time.Millisecond
	followed   = "notifications.dispatch.issue.DEMO.>"
)

func lateList(topics ...string) fanouttest.FixtureListEntry {
	return fanouttest.FixtureListEntry{Session: "a", Kind: fanouttest.ListKind, Topics: topics, Context: rightsOf("a"), Change: 1}
}

func TestAFirstListThatComesLateStillOwesTheMailThatWaited(t *testing.T) {
	t.Parallel()
	for _, list := range []struct {
		name string
		last int
	}{{"the day's list", 0}, {"the day's list behind one without its topic", 1}} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			var writing sync.WaitGroup
			var entry uint64
			rec := playsOneMessage(testnats.Context(t), t, listedLate, time.Millisecond, fanouttest.FixtureLists{}, storesCopies(0), func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error {
				lists := func(at int) (err error) {
					listed := lateList()
					if at > 0 {
						listed.WriteBefore = fmt.Sprintf("%032x", at)
					}
					if at == list.last {
						listed.Topics = []string{followed}
					}
					entry, err = storesEntry(ctx, js, listed, at+1)
					return err
				}
				writing.Go(func() {
					time.Sleep(time.Second)
					for at := 1; at <= list.last; at++ {
						if err := lists(at); err != nil {
							t.Error(err)
						}
					}
					if err := storesCopies(1)(ctx, js, mail); err != nil {
						t.Error(err)
					}
				})
				return lists(0)
			})
			writing.Wait()
			if r := rec.Result; r.Ended != "" || !rec.Read || !slices.Equal(rec.Loaded.ListSeqs, []uint64{entry}) || len(rec.Stored) != 1 {
				t.Fatalf("a first list that came once the play read the log's times, and its mail a second later: the play ended with %q, was read: %v, with the lists at %v and %d copies; want the list at %d and the copy", r.Ended, rec.Read, rec.Loaded.ListSeqs, len(rec.Stored), entry)
			}
			copies := rec.Stored
			for _, c := range []struct {
				name   string
				says   []string
				stored []fanouttest.StoredCopy
			}{{"the copy is there", []string{"\npace NO RESULT "}, copies}, {"the copy is lost", []string{"\npace MISS ", fmt.Sprintf("has no copy of %d\n", copies[0].LogSeq)}, nil}} {
				rec.Stored = c.stored
				if err := rec.ReadHosts([]string{driversRecord(t, 1, rec.Stored, time.Millisecond, time.Time{})}); err != nil {
					t.Fatal(err)
				}
				summary, err := rec.Judge(runProcesses, t.TempDir())
				for _, says := range c.says {
					if err == nil || !strings.Contains(summary, says) {
						t.Errorf("%s: the judge gives %v, want a summary with %q:\n%s", c.name, err, says, summary)
					}
				}
				if !strings.Contains(summary, ", the latest ") || strings.Contains(summary, ", the latest 0.") {
					t.Errorf("%s: the summary says nothing of the two seconds that the play waited before the list came:\n%s", c.name, summary)
				}
			}
		})
	}
}

func TestCopiesStayReadWhereALateListsMailCannotBe(t *testing.T) {
	t.Parallel()
	play, stop := context.WithCancel(testnats.Context(t))
	defer stop()
	rec := playsOneMessage(play, t, listedLate, time.Millisecond, fanouttest.FixtureLists{}, storesCopies(1), func(ctx context.Context, js nats.JetStreamContext, _ *nats.Msg) error {
		_, err := storesEntry(ctx, js, lateList(followed), 1)
		time.AfterFunc(2*time.Second, stop)
		return errors.Join(err, js.DeleteStream(native.MailboxStream, nats.Context(ctx)))
	})
	if rec.Read || len(rec.Lists) != 1 || len(rec.Stored) != 1 {
		t.Errorf("the mailboxes went once a late list stood: the play was read: %v, with %d lists and %d copies; want it unread, since the mail of that list would count as lost, and both kept", rec.Read, len(rec.Lists), len(rec.Stored))
	}
}

func TestListsThatKeepComingDoNotKeepAPlayWithAMissingCopy(t *testing.T) {
	t.Parallel()
	play, stop := context.WithTimeout(testnats.Context(t), time.Minute)
	defer stop()
	var writing sync.WaitGroup
	ended := make(chan struct{})
	rec := playsOneMessage(play, t, listedLate, time.Millisecond, fanouttest.FixtureLists{}, storesCopies(0), func(ctx context.Context, js nats.JetStreamContext, _ *nats.Msg) error {
		_, err := storesEntry(ctx, js, lateList(followed), 1)
		writing.Go(func() {
			for write := 2; ; write++ {
				select {
				case <-time.After(200 * time.Millisecond):
				case <-ended:
					return
				}
				if _, err := storesEntry(ctx, js, lateList(followed), write); err != nil {
					t.Error(err)
					return
				}
			}
		})
		return err
	}, func(cfg *PlayConfig) { cfg.againWithin = 3 * time.Second })
	close(ended)
	writing.Wait()
	if r := rec.Result; r.Ended != "" || r.Run.Stopped != "" || !rec.Read || len(rec.Lists) < 10 || len(rec.Stored) != 0 {
		t.Errorf("a play with a missing copy, whose log went on getting lists: it ended with %q, was stopped with %q, was read: %v, with %d lists and %d copies; want it read whole, without the copy and with the lists of three seconds", r.Ended, r.Run.Stopped, rec.Read, len(rec.Lists), len(rec.Stored))
	}
}

func TestAPlayWhoseLaterReadingFailsIsJudgedByWhatItRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, gone string
		listed     time.Duration
		copies     int
		says       []string
	}{
		{"the last one, with nothing missed", native.MailboxStream, 0, 1, []string{"\npace NO RESULT ", "read the copies once more: "}},
		{"the last one, with a second copy", native.MailboxStream, 0, 2, []string{"\npace MISS ", "1 of 1 copies were stored twice", "read the copies once more: "}},
		{"the log's times, with a second copy", bus.Stream, 0, 2, []string{"\npace MISS ", "1 of 1 copies were stored twice", "read the log's times: "}},
		{"the last one of the lists, with a second copy", bus.Stream, listedLate, 2, []string{"\npace MISS ", "1 of 1 copies were stored twice", "read the lists once more: "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := playsOneMessage(testnats.Context(t), t, c.listed, shortWait, fanouttest.FixtureLists{}, func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) (err error) {
				if c.listed != 0 {
					_, err = storesEntry(ctx, js, lateList(followed), 1)
				}
				return errors.Join(err, storesCopies(c.copies)(ctx, js, mail))
			}, func(ctx context.Context, js nats.JetStreamContext, _ *nats.Msg) error {
				return js.DeleteStream(c.gone, nats.Context(ctx))
			})
			if !rec.Read || rec.LogRead != (c.gone != bus.Stream) || len(rec.Stored) != c.copies {
				t.Errorf("the play ended with %q, was read: %v, its log too: %v, with %d copies; want all that the other readings gave", rec.Result.Ended, rec.Read, rec.LogRead, len(rec.Stored))
			}
			if err := rec.ReadHosts([]string{driversRecord(t, 1, rec.Stored, time.Millisecond, time.Time{})}); err != nil {
				t.Fatal(err)
			}
			summary, err := rec.Judge(runProcesses, t.TempDir())
			for _, says := range c.says {
				if err == nil || !strings.Contains(summary, says) {
					t.Errorf("the judge gives %v, want an error and a summary with %q:\n%s", err, says, summary)
				}
			}
		})
	}
}

type failsOnce struct {
	fanouttest.FixtureLists
	failed atomic.Bool
}

func (f *failsOnce) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	if !f.failed.Swap(true) {
		return route.ListEntry{}, errors.New("no answer")
	}
	return f.FixtureLists.DecodeList(subject, header, body)
}

func TestListsThatOnlyTheSecondReadingGaveCountAsRead(t *testing.T) {
	t.Parallel()
	rec := playsOneMessage(testnats.Context(t), t, listedLate, time.Millisecond, &failsOnce{}, func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error {
		_, err := storesEntry(ctx, js, lateList(followed), 1)
		return errors.Join(err, storesCopies(1)(ctx, js, mail))
	}, func(context.Context, nats.JetStreamContext, *nats.Msg) error { return nil })
	if r := rec.Result; r.Ended != "" || !rec.Read || len(rec.Lists) != 1 || len(rec.Stored) != 1 {
		t.Errorf("a play that could read the lists only the second time ended with %q, was read: %v, with %d lists and %d copies; want it judged by the one list and its copy", r.Ended, rec.Read, len(rec.Lists), len(rec.Stored))
	}
}

type stopsAtAList struct {
	fanouttest.FixtureLists
	stop func()
}

func (s stopsAtAList) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	s.stop()
	return s.FixtureLists.DecodeList(subject, header, body)
}

func TestAPlayStoppedWhileItReadsTheListsAgainNamesNoCopyAsLost(t *testing.T) {
	t.Parallel()
	play, end := context.WithCancelCause(testnats.Context(t))
	defer end(nil)
	stop := func() { end(Signal{Name: "terminated", At: time.Now()}) }
	rec := playsOneMessage(play, t, listedLate, time.Millisecond, stopsAtAList{stop: stop}, storesCopies(0), func(ctx context.Context, js nats.JetStreamContext, _ *nats.Msg) error {
		_, err := storesEntry(ctx, js, lateList(followed), 1)
		return err
	})
	if r := rec.Result; r.Ended != "" || r.Signal == nil || r.Run.Stopped == "" || !rec.Read || len(rec.Lists) != 1 || len(rec.Stored) != 0 {
		t.Fatalf("a play that was stopped as it read a late list: it ended with %q, stopped for %q, was read: %v, with %d lists and %d copies; want it stopped and read, with the list", r.Ended, r.Run.Stopped, rec.Read, len(rec.Lists), len(rec.Stored))
	}
	if err := rec.ReadHosts([]string{driversRecord(t, 1, rec.Stored, time.Millisecond, time.Time{})}); err != nil {
		t.Fatal(err)
	}
	if summary, err := rec.Judge(runProcesses, t.TempDir()); err == nil || !strings.Contains(summary, "\npace NO RESULT ") || strings.Contains(summary, "has no copy of") {
		t.Errorf("the judge gives %v, want no result and no copy named as lost:\n%s", err, summary)
	}
}

func TestCopiesThatOnlyTheLastReadingGaveCountAsRead(t *testing.T) {
	t.Parallel()
	play, stop := context.WithCancel(testnats.Context(t))
	defer stop()
	rec := playsOneMessage(play, t, 0, shortWait, fanouttest.FixtureLists{}, func(ctx context.Context, js nats.JetStreamContext, mail *nats.Msg) error {
		time.AfterFunc(2*time.Second, stop)
		_, err := js.PublishMsg(&nats.Msg{Subject: mail.Subject, Data: []byte("no copy")}, nats.Context(ctx))
		return errors.Join(err, storesCopies(1)(ctx, js, mail))
	}, func(ctx context.Context, js nats.JetStreamContext, _ *nats.Msg) error {
		return js.DeleteMsg(native.MailboxStream, 1, nats.Context(ctx))
	})
	if r := rec.Result; r.Ended != "" || r.Run.Stopped == "" || !rec.Read || len(rec.Stored) != 1 {
		t.Errorf("a play that could not read the copies until it was stopped, and then could, ended with %q, stopped for %q, was read: %v, with %d copies; want the one copy, read", r.Ended, r.Run.Stopped, rec.Read, len(rec.Stored))
	}
}

func TestAPlayWhoseListsCannotBeReadStillReadsTheRest(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx, conn := testnats.Context(t), testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []nats.StreamConfig{
		{Name: bus.Stream, Subjects: []string{"notifications.agent.>", native.SessionListPrefix + ">"}, MaxMsgSize: 1500},
		{Name: native.MailboxStream, Subjects: []string{native.SessionMailboxPrefix + ">"}},
	} {
		if _, err := js.AddStream(&stream, nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	writing, stop := context.WithCancel(ctx)
	var lists sync.WaitGroup
	lists.Go(func() {
		for writing.Err() == nil {
			if _, err := js.Publish(native.SessionListPrefix+"a", []byte("no list"), nats.Context(writing)); err != nil && writing.Err() == nil {
				t.Error(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	t.Cleanup(lists.Wait)
	t.Cleanup(stop)
	message := func(seq uint64, at time.Duration, size int) fanouttest.ReplayRecord {
		return fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: seq, Time: stagedFrom.Add(at), Subject: "notifications.agent.a", Source: "agent", DataBytes: size, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}}
	}
	list := func(at time.Duration, topics ...string) fanouttest.ReplayRecord {
		return fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: stagedFrom.Add(at), Session: "a", Kind: fanouttest.ListKind, Topics: topics}}
	}
	day := stagedDay(t, []string{"a"}, list(0, "notifications.agent.a"), message(8, time.Minute, 900), list(time.Minute+100*time.Millisecond, "notifications.dispatch.issue.DEMO.>"), message(9, time.Minute+200*time.Millisecond, 2000))
	rec := &Record{}
	Play(ctx, PlayConfig{Arrangement: fanouttest.Arrangement{Name: "beside", From: time.Minute, Span: time.Second, Sets: 1, Paced: true, NoConditions: true}, Log: conn, Mailboxes: conn,
		Lists: fanouttest.FixtureLists{}, Replay: day, Out: t.TempDir(), Ends: time.Now().Add(time.Hour), secondWithin: time.Millisecond}, rec)
	if r := rec.Result; !strings.Contains(r.Ended, "read the lists: ") || rec.Read || !rec.LogRead || len(r.Run.LogTimes) == 0 {
		t.Errorf("a play whose lists cannot be read ends with %q, was read: %v, its log: %v, with the times of %d entries; want the lists' fault and the log's times", r.Ended, rec.Read, rec.LogRead, len(r.Run.LogTimes))
	}
}
