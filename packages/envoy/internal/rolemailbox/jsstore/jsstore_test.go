package jsstore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestStoreContract(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	rolemailboxtest.Run(t, func(t *testing.T) rolemailboxtest.Rig {
		t.Cleanup(func() {
			for n := range topology.RoleMailStreams {
				if err := cluster.JetStream(t).DeleteStream(n.Name()); err != nil {
					t.Error(err)
				}
			}
		})
		for n := range topology.RoleMailStreams {
			cluster.CreateStream(t, streamConfig(n, 3))
			testnats.AwaitStreamCopies(t, cluster.JetStream(t), n.Name(), 3)
		}
		stream := ofAB.Name()
		rig := rolemailboxtest.Rig{Store: jsstore.New(connect(t, cluster.URL()))}
		for _, server := range cluster.Servers {
			rig.Others = append(rig.Others, jsstore.New(connect(t, server.URL())))
		}
		rig.Break = func(t *testing.T, unopenable, damaged string) func() {
			const broken = 2
			last := streamState(t, cluster.JetStream(t), stream).LastSeq
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			mend := breakCopies(t, cluster.Servers[broken], stream, placed(unopenable), placed(damaged))
			cluster.AwaitReady(t)
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			cluster.MoveStreamLeader(t, stream, broken)
			return mend
		}
		asker := connect(t, cluster.URL())
		other := stream + "_OTHER"
		cluster.CreateStream(t, nats.StreamConfig{Name: other, Subjects: []string{"other." + native.RoleMailboxPrefix + ">"}, Replicas: 1, AllowDirect: true})
		t.Cleanup(func() {
			if err := cluster.JetStream(t).DeleteStream(other); err != nil {
				t.Error(err)
			}
		})
		rig.Aim = func(t *testing.T, subject, answer string) {
			ask, request := "$JS.API.DIRECT.GET."+other, `{"last_by_subj":"other.`+subject+`"}`
			block := "NATS/1.0\r\nEnvoy-Role-Record: record\r\n\r\n"
			switch answer {
			case rolemailboxtest.NoCopy:
				ask, request = "$JS.API.STREAM.INFO."+stream, ""
			case rolemailboxtest.HiddenHeaders:
				block += "After: the empty line\r\n\r\n"
			case rolemailboxtest.NoHeader:
				request = strings.Replace(request, "}", `,"no_hdr":true}`, 1)
			}
			last := streamState(t, cluster.JetStream(t), other).LastSeq
			cluster.AwaitInterest(t, "other."+subject)
			testnats.PublishHeaderBlock(t, cluster.Servers[0].URL(), "", "other."+subject, []byte(block), []byte("planted"))
			testwait.Until(t, "the message to be stored that the answer copies", func() (uint64, bool) {
				now := streamState(t, cluster.JetStream(t), other).LastSeq
				return now, now > last
			})
			if err := asker.PublishRequest(ask, placed(subject), []byte(request)); err != nil {
				t.Fatal(err)
			}
		}
		rig.Barriers = func(t *testing.T) {
			for n := range topology.RoleMailStreams {
				for _, subject := range []string{n.HoldBarrier(), contracts.RoleMailboxCutoffSubject(uint64(n), contracts.CutoffSmall, 0, 1)} {
					if _, err := cluster.JetStream(t).Publish(subject, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		rig.Stray = func(t *testing.T, ours map[string]string) (foreign []string, own string) {
			pulled, js := "other."+native.RoleMailboxPrefix+"pulled", cluster.JetStream(t)
			elsewhere := ((ofAB + 1) % topology.RoleMailStreams).Prefix() + "a.b."
			header := nats.Header{}
			for name, value := range ours {
				header.Set(name, value)
			}
			if _, err := js.AddConsumer(other, &nats.ConsumerConfig{Durable: "pull", AckPolicy: nats.AckNonePolicy, DeliverPolicy: nats.DeliverNewPolicy}); err != nil {
				t.Fatal(err)
			}
			next := "$JS.API.CONSUMER.MSG.NEXT." + other + ".pull"
			testwait.Until(t, "the asker's server to know the consumer", func() (error, bool) {
				_, err := asker.Request(next, []byte(`{"batch":1,"no_wait":true}`), time.Second)
				return err, err == nil
			})
			for subject, header := range map[string]nats.Header{pulled: nil, elsewhere + "foreign": nil, elsewhere + "own": header} {
				if _, err := js.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: []byte("a stray")}); err != nil {
					t.Fatal(err)
				}
			}
			if err := asker.PublishRequest(next, ofAB.Prefix()+"a.b.pulled", []byte("1")); err != nil {
				t.Fatal(err)
			}
			return []string{pulled, elsewhere + "foreign"}, elsewhere + "own"
		}
		rig.Stored = func(t *testing.T) []string {
			var stored []string
			for n := range topology.RoleMailStreams {
				info, err := cluster.JetStream(t).StreamInfo(n.Name(), &nats.StreamInfoRequest{SubjectsFilter: ">"})
				if err != nil {
					t.Fatal(err)
				}
				stored = slices.AppendSeq(stored, maps.Keys(info.State.Subjects))
			}
			slices.Sort(stored)
			return stored
		}
		rig.CutOff = func(t *testing.T, group contracts.CutoffGroup, number uint64) {
			for n := range topology.RoleMailStreams {
				writeCutoff(t, cluster.JetStream(t), n, group, number, contracts.CutoffValue(number))
			}
		}
		rig.StopLeader = func(t *testing.T) func() {
			info := testnats.AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
			stopped := []int{cluster.Member(info.Cluster.Replicas[0].Name), cluster.Member(info.Cluster.Leader)}
			left := cluster.MemberJetStream(t, cluster.Member(info.Cluster.Replicas[1].Name))
			for _, member := range stopped {
				cluster.Servers[member].Stop(t)
			}
			for n := range topology.RoleMailStreams {
				testwait.Until(t, "the server left alone to answer although nobody leads "+n.Name(), func() (string, bool) {
					info, err := left.StreamInfo(n.Name(), nats.MaxWait(200*time.Millisecond))
					if err != nil {
						return err.Error(), false
					}
					return "led by " + info.Cluster.Leader, info.Cluster.Leader == ""
				})
			}
			return func() {
				for _, member := range stopped {
					cluster.Servers[member].Start(t)
				}
				cluster.AwaitReady(t)
			}
		}
		rig.StandStill = func(t *testing.T) func() {
			var thaws []func()
			for _, server := range cluster.Servers {
				thaws = append(thaws, server.Freeze(t))
			}
			return func() {
				for _, thaw := range thaws {
					thaw()
				}
			}
		}
		return rig
	})
}

func writeCutoff(t *testing.T, js nats.JetStreamContext, n topology.RoleMailStream, group contracts.CutoffGroup, message uint64, value []byte) {
	t.Helper()
	all := contracts.RoleMailboxCutoffFilter(uint64(n), group, uint64(n))
	var last uint64
	stands, err := js.GetLastMsg(n.Name(), all)
	switch {
	case err == nil:
		last = stands.Sequence
	case !errors.Is(err, nats.ErrMsgNotFound):
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: contracts.RoleMailboxCutoffSubject(uint64(n), group, uint64(n), message), Data: value, Header: nats.Header{
		nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(last, 10)}, jetstream.ExpectedLastSubjSeqSubjHeader: {all},
	}}
	if _, err := js.PublishMsg(msg); err != nil {
		t.Fatalf("write cutoff %d of %s into %s: %v", message, group, n.Name(), err)
	}
}

func TestAMovedCopyKeepsTheTimeOfItsMessage(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := connect(t, url)
	testnats.CreateStreamOn(t, conn, streamConfig(ofAB, 1))
	store := jsstore.New(conn)
	cutoff, err := store.Cutoff(testwait.Context(t), mailboxAB, contracts.CutoffRest)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first := time.UnixMilli(now.Add(-5 * time.Hour).UnixMilli())
	for id, row := range map[string]struct {
		since string
		moved bool
	}{
		"moved":   {strconv.FormatInt(first.UnixMilli(), 10), true},
		"stored":  {"", false},
		"spoiled": {"yesterday", false},
		"ahead":   {strconv.FormatInt(now.Add(5*time.Hour).UnixMilli(), 10), false},
	} {
		if err := store.Put(testwait.Context(t), mailboxAB+"."+id, map[string]string{bus.KeptSinceHeader: row.since}, []byte(id), cutoff); err != nil {
			t.Fatal(err)
		}
		got, err := store.Read(testwait.Context(t), mailboxAB+"."+id)
		if err != nil {
			t.Fatal(err)
		}
		if apart := got.First.Sub(now).Abs(); got.First.Equal(first) != row.moved || !row.moved && apart > time.Hour {
			t.Errorf("the copy %q has the first time %v, want that of its message: %t", id, got.First, row.moved)
		}
	}
}

// A value that no mover wrote counts as no cutoff, and a put rests on it all the same. An answer of the server that
// somebody has stored over a cutoff carries no condition, whatever its text says. Once it lies there, or the cutoffs are
// lost, a put that rests on the cutoff from before is refused, and the next one rests on what is there now.
func TestACutoffThatNobodyWroteAndOneThatIsLost(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := connect(t, url)
	js := jetStream(t, conn)
	testnats.CreateStreamOn(t, conn, streamConfig(ofAB, 1))
	store := jsstore.New(conn)
	put := func(id string, read rolemailbox.Cutoff) error {
		return store.Put(testwait.Context(t), mailboxAB+"."+id, nil, []byte(id), read)
	}
	read := func() rolemailbox.Cutoff {
		t.Helper()
		got, err := store.Cutoff(testwait.Context(t), mailboxAB, contracts.CutoffRest)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for message, value := range map[uint64]string{1: "spoiled", 2: `{"v":1}`} {
		writeCutoff(t, js, ofAB, contracts.CutoffRest, message, []byte(value))
		if got := read(); got.Number != 0 || got.Sequence == 0 {
			t.Errorf("the cutoff %s is read as %+v, want the number 0 and its sequence", value, got)
		}
		if err := put(fmt.Sprint("on-", message), read()); err != nil {
			t.Errorf("a put on the cutoff %s: %v", value, err)
		}
	}
	writeCutoff(t, js, ofAB, contracts.CutoffRest, 3, contracts.CutoffValue(7))
	stood := read()
	if stood.Number != 7 {
		t.Fatalf("the cutoff of a mover is read as %+v, want the number 7", stood)
	}
	if _, err := js.Publish(contracts.RoleMailboxCutoffSubject(uint64(ofAB), contracts.CutoffRest, uint64(ofAB), 4), contracts.CutoffValue(9)); err != nil {
		t.Fatal(err)
	}
	if err := put("late", stood); !errors.Is(err, rolemailbox.ErrCutOff) {
		t.Errorf("a put on the cutoff that a foreign value covers: %v, want %v", err, rolemailbox.ErrCutOff)
	}
	lost := read()
	if lost.Number != 0 || lost.Sequence <= stood.Sequence {
		t.Errorf("the foreign value over the cutoff %+v is read as %+v, want the number 0 and its own sequence", stood, lost)
	}
	if err := put("late", lost); err != nil {
		t.Errorf("the next put: %v", err)
	}
	if err := js.PurgeStream(ofAB.Name(), &nats.StreamPurgeRequest{Subject: contracts.RoleMailboxCutoffFilter(uint64(ofAB), contracts.CutoffRest, uint64(ofAB))}); err != nil {
		t.Fatal(err)
	}
	if err := put("a", lost); !errors.Is(err, rolemailbox.ErrCutOff) {
		t.Errorf("a put on a lost cutoff: %v, want %v", err, rolemailbox.ErrCutOff)
	}
	if got, want := read(), (rolemailbox.Cutoff{Group: contracts.CutoffRest}); got != want {
		t.Errorf("after the loss the cutoff is %+v, want %+v", got, want)
	}
	if err := put("a", read()); err != nil {
		t.Errorf("a put after the loss: %v", err)
	}
}

const mailboxAB = native.RoleMailboxPrefix + "a.b"

var ofAB = topology.RoleMailStreamOf("a", "b")

func placed(subject string) string {
	return ofAB.Prefix() + strings.TrimPrefix(subject, native.RoleMailboxPrefix)
}

func streamConfig(n topology.RoleMailStream, replicas int) nats.StreamConfig {
	metadata := n.Metadata()
	metadata[bus.StreamIDMetadataKey] = n.Name() + "-identity"
	return nats.StreamConfig{
		Name: n.Name(), Subjects: []string{n.Prefix() + ">"}, Replicas: replicas, Storage: nats.FileStorage,
		MaxBytes: rolemailboxtest.Room, Discard: nats.DiscardNew, AllowDirect: true, MaxMsgsPerSubject: 1, DiscardNewPerSubject: true,
		Metadata: metadata,
	}
}

func connect(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, url, func(o *nats.Options) error {
		o.AllowReconnect, o.MaxReconnect, o.ReconnectWait = true, -1, 50*time.Millisecond
		return nil
	})
	t.Cleanup(conn.Close)
	return conn
}

func streamState(t *testing.T, js nats.JetStreamContext, stream string) nats.StreamState {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State
}

func breakCopies(t *testing.T, server *testnats.Server, stream, unopenable, damaged string) (mend func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens a file without permissions")
	}
	server.Stop(t)
	blocks, err := filepath.Glob(filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(blocks)
	holding := func(subject string) (string, []byte, int) {
		for _, block := range blocks {
			data, err := os.ReadFile(block)
			if err != nil {
				t.Fatal(err)
			}
			if at := bytes.Index(data, []byte(subject)); at >= 0 {
				return block, data, at + len(subject)
			}
		}
		t.Fatalf("no block of %s holds %s", stream, subject)
		return "", nil, 0
	}
	closed, _, _ := holding(unopenable)
	bad, data, body := holding(damaged)
	if bad == closed || bad == blocks[len(blocks)-1] {
		t.Fatalf("%s holds %s and %s holds %s, of %q", closed, unopenable, bad, damaged, blocks)
	}
	data[body+5] ^= 0xff
	if err := errors.Join(os.WriteFile(bad, data, 0o640), os.Chmod(closed, 0)); err != nil {
		t.Fatal(err)
	}
	open := func() {
		if err := os.Chmod(closed, 0o640); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(open)
	server.Start(t)
	return open
}

func TestALostAnswerIsNeverARefusal(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	stream := ofAB.Name()
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(ofAB, 1))
	store := jsstore.New(direct)
	proxy := testnats.StartProxy(t, url)
	through := jsstore.New(connect(t, proxy.URL()))

	const second, limit, busyMachine = time.Second, 5 * time.Second, 500 * time.Millisecond
	withheld := proxy.WithholdPublishAck(stream, 1)
	began := time.Now()
	if err := through.Put(t.Context(), subject, nil, []byte("x"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTryAgain) || time.Since(began) > limit+busyMachine {
		t.Fatalf("a put whose answer was lost: %v after %s", err, time.Since(began))
	}
	withheld.Release()
	if err := through.Put(t.Context(), subject, nil, []byte("x"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrThere) {
		t.Fatalf("the same put again: %v", err)
	}
	if last := streamState(t, jetStream(t, direct), stream).LastSeq; last != 1 {
		t.Fatalf("the stream ends at %d: the put was sent more than once", last)
	}

	read := func(s *jsstore.Store) error { _, err := s.Read(t.Context(), subject); return err }
	list := func(s *jsstore.Store) error { return s.Parts(t.Context())[ofAB].Err }
	end := func(s *jsstore.Store) error { return s.End(t.Context(), subject, 1) }
	var group sync.WaitGroup
	leaderless := testnats.StartUnansweredSubjectInfoRelayOn(t, url, stream, ">")
	leaderless.Arm(100)
	silent := jsstore.New(connect(t, leaderless.URL()))
	group.Go(func() {
		began := time.Now()
		err := list(silent)
		if took := time.Since(began); !errors.Is(err, rolemailbox.ErrTryAgain) || leaderless.Sent() != 1 || took > limit+busyMachine {
			t.Errorf("a list whose stream answered the small question and then no more: %v after %d requests and %s", err, leaderless.Sent(), took)
		}
	})
	for _, row := range []struct {
		name, api  string
		call       func(*jsstore.Store) error
		lost, sent int
		within     time.Duration
		want       error
	}{
		{"a read whose first answer is lost", "STREAM.MSG.GET.", read, 1, 2, second, nil},
		{"a read without an answer", "STREAM.MSG.GET.", read, 100, 5, limit, rolemailbox.ErrTryAgain},
		{"a list of the whole stream without an answer", "STREAM.INFO.", list, 100, 5, limit, rolemailbox.ErrTryAgain},
		{"an end whose answer is lost", "STREAM.PURGE.", end, 1, 1, limit, rolemailbox.ErrTryAgain},
	} {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API."+row.api+stream)
		lossy := jsstore.New(connect(t, relay.URL()))
		relay.Arm(row.lost)
		group.Go(func() {
			began := time.Now()
			err := row.call(lossy)
			if took := time.Since(began); !errors.Is(err, row.want) || relay.Sent() != row.sent || took > row.within+busyMachine {
				t.Errorf("%s: %v after %d requests and %s, want %v after %d and %s", row.name, err, relay.Sent(), took, row.want, row.sent, row.within)
			}
		})
	}
	group.Wait()
	if got, err := store.Read(t.Context(), subject); err != nil || string(got.Body) != "x" {
		t.Errorf("the copy after an end that never arrived: %+v, %v", got, err)
	}
}

func TestTheAnswerAboutAnotherStreamOrCopyIsNoAnswer(t *testing.T) {
	t.Parallel()
	other := (ofAB + 1) % topology.RoleMailStreams
	anotherBox := native.RoleMailboxPrefix + roleIn(t, ofAB)
	subject, another := mailboxAB+".1", anotherBox+".1"
	_, url := testnats.Start(t)
	direct := connect(t, url)
	for n := range topology.RoleMailStreams {
		testnats.CreateStreamOn(t, direct, streamConfig(n, 1))
	}
	for _, of := range []string{subject, another} {
		if err := jsstore.New(direct).Put(testwait.Context(t), of, nil, []byte(of), rolemailbox.Cutoff{}); err != nil {
			t.Fatalf("put %s: %v", of, err)
		}
	}
	info := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+ofAB.Name())
	info.Misdirect(0, math.MaxInt, "$JS.API.STREAM.INFO."+other.Name())
	ofAnother := func(request []byte) ([]byte, error) {
		return bytes.Replace(request, []byte(placed(mailboxAB)), []byte(placed(anotherBox)), 1), nil
	}
	get := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+ofAB.Name(), ofAnother)
	list := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+ofAB.Name(), ofAnother)
	identity, err := jsstore.New(connect(t, info.URL())).Identity(testwait.Context(t), mailboxAB)
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the identity of %s, answered with %s, is %q, %v", ofAB.Name(), other.Name(), identity, err)
	}
	got, err := jsstore.New(connect(t, get.URL())).Read(testwait.Context(t), subject)
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the read of %s, answered with %s, is %+v, %v", subject, another, got, err)
	}
	listed, err := jsstore.New(connect(t, list.URL())).Subjects(testwait.Context(t), mailboxAB)
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the copies of %s, answered with those of %s, are %q, %v", mailboxAB, anotherBox, listed, err)
	}
	literal := placed(mailboxAB) + ".>"
	if _, err := jetStream(t, direct).Publish(literal, nil); err != nil {
		t.Fatalf("publish on %s: %v", literal, err)
	}
	if err := jsstore.New(direct).EndStray(testwait.Context(t), int(ofAB), literal, func(rolemailbox.Copy) bool { return false }); !errors.Is(err, rolemailbox.ErrInvalid) {
		t.Errorf("an end of the stray %s: %v, want %v, since it is a filter for the whole mailbox", literal, err, rolemailbox.ErrInvalid)
	}
	if listed, err := jsstore.New(direct).Subjects(testwait.Context(t), mailboxAB); err != nil || !slices.Equal(listed, []string{subject}) {
		t.Errorf("the copies of %s, with a message on %s, are %q, %v", mailboxAB, literal, listed, err)
	}
	if part := jsstore.New(direct).Parts(testwait.Context(t))[ofAB]; part.Err != nil || !slices.Equal(part.Strays, []string{literal}) {
		t.Errorf("the strays of %s, with a message on %s, are %q, %v", ofAB.Name(), literal, part.Strays, part.Err)
	}
}

// Such a member has no Raft node yet, names itself as the leader and holds nothing.
func TestAMemberThatIsStillStartingDoesNotEmptyAMailbox(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	testnats.CreateStreamOn(t, connect(t, url), streamConfig(ofAB, 1))
	member := testnats.StartStartingMember(t, url, ofAB.Name())
	store := jsstore.New(connect(t, member.URL()))
	if err := store.Put(testwait.Context(t), mailboxAB+".1", nil, []byte("mail"), rolemailbox.Cutoff{}); err != nil {
		t.Fatal(err)
	}
	member.Answers(func(bool) bool { return true })
	for call, answered := range map[string]func(ctx context.Context) (any, error){
		"list the mailbox":       func(ctx context.Context) (any, error) { return store.Subjects(ctx, mailboxAB) },
		"list the stream":        func(ctx context.Context) (any, error) { part := store.Parts(ctx)[ofAB]; return part, part.Err },
		"read what no get found": func(ctx context.Context) (any, error) { return store.Read(ctx, mailboxAB+".2") },
		"read the identity":      func(ctx context.Context) (any, error) { return store.Identity(ctx, mailboxAB) },
	} {
		if got, err := answered(testwait.Context(t)); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrNotFromLeader) {
			t.Errorf("%s: %v, %v; the leader did not answer", call, got, err)
		}
	}
	if stored, err := store.Read(testwait.Context(t), mailboxAB+".1"); err != nil || string(stored.Body) != "mail" {
		t.Errorf("read the copy that waits: %+v, %v", stored, err)
	}
	member.Answers(nil)
	if got, err := store.Subjects(testwait.Context(t), mailboxAB); err != nil || len(got) != 1 {
		t.Errorf("the leader's list after it: %v, %v", got, err)
	}
}

// Such a member had a write error, and answers the first asking of each question until its server is restarted.
// Where no answer of the leader comes, a call ends after the second for which the leader is asked, and not after
// five. It then says that nobody knows, and stores nothing.
func TestTheMailWorksBesideAMemberThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	_, url := testnats.Start(t)
	testnats.CreateStreamOn(t, connect(t, url), streamConfig(ofAB, 1))
	store := jsstore.New(connect(t, testnats.StartLeaderlessMember(t, url, ofAB.Name()).URL()))
	if err := store.Put(testwait.Context(t), subject, nil, []byte("mail"), rolemailbox.Cutoff{}); err != nil {
		t.Fatalf("store the mail: %v", err)
	}
	stored, err := store.Read(testwait.Context(t), subject)
	if err != nil || string(stored.Body) != "mail" {
		t.Errorf("read the mail: %+v, %v", stored, err)
	}
	if got := store.Parts(testwait.Context(t))[ofAB]; got.Err != nil || !slices.Equal(got.Subjects, []string{subject}) {
		t.Errorf("list the mail: %+v", got)
	}

	const absent, limit = mailboxAB + ".2", 3 * time.Second
	for name, how := range map[string]testnats.Answering{
		"it answers each question":                  testnats.AnswersAlone,
		"it answers once, and nobody does later":    testnats.AnswersOnce,
		"it says late that JetStream has no leader": testnats.AnswersLate,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			testnats.CreateStreamOn(t, connect(t, url), streamConfig(ofAB, 1))
			direct := jsstore.New(connect(t, url))
			if err := direct.Put(testwait.Context(t), subject, nil, []byte("mail"), rolemailbox.Cutoff{}); err != nil {
				t.Fatalf("store the mail: %v", err)
			}
			member := testnats.StartLeaderlessMember(t, url, ofAB.Name())
			store := jsstore.New(connect(t, member.URL()))
			for call, answered := range map[string]func(ctx context.Context) (any, error){
				"read the mail":              func(ctx context.Context) (any, error) { return store.Read(ctx, subject) },
				"read a copy that is absent": func(ctx context.Context) (any, error) { return store.Read(ctx, absent) },
				"list the mailbox":           func(ctx context.Context) (any, error) { return store.Subjects(ctx, mailboxAB) },
				"list the stream":            func(ctx context.Context) (any, error) { part := store.Parts(ctx)[ofAB]; return part, part.Err },
				"read the identity":          func(ctx context.Context) (any, error) { return store.Identity(ctx, mailboxAB) },
				"write a copy": func(ctx context.Context) (any, error) {
					return nil, store.Put(ctx, absent, nil, []byte("more"), rolemailbox.Cutoff{})
				},
				"write the mail again": func(ctx context.Context) (any, error) {
					return nil, store.Put(ctx, subject, nil, []byte("more"), rolemailbox.Cutoff{})
				},
			} {
				member.Answers(how, how)
				began := time.Now()
				got, err := answered(testwait.Context(t))
				if took := time.Since(began); !errors.Is(err, rolemailbox.ErrTryAgain) || errors.Is(err, context.DeadlineExceeded) || took > limit {
					t.Errorf("%s: %v, %v after %s, want %v within %s", call, got, err, took, rolemailbox.ErrTryAgain, limit)
				}
			}
			if got, err := direct.Subjects(testwait.Context(t), mailboxAB); err != nil || !slices.Equal(got, []string{subject}) {
				t.Errorf("the mailbox after it: %v, %v", got, err)
			}
			if stored, err := direct.Read(testwait.Context(t), subject); err != nil || string(stored.Body) != "mail" {
				t.Errorf("the mail after it: %+v, %v", stored, err)
			}
		})
	}
}

func TestACallThatEndsWhileItAsksForTheLeaderSaysTryAgain(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	_, url := testnats.Start(t)
	testnats.CreateStreamOn(t, connect(t, url), streamConfig(ofAB, 1))
	member := testnats.StartLeaderlessMember(t, url, ofAB.Name())
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	store := jsstore.New(connect(t, member.URL()))
	for call, ask := range map[string]func(ctx context.Context) error{
		"a read": func(ctx context.Context) error { _, err := store.Read(ctx, subject); return err },
		"a list": func(ctx context.Context) error { _, err := store.Subjects(ctx, mailboxAB); return err },
	} {
		ctx, cancel := context.WithTimeout(testwait.Context(t), bus.LeaderAskLimit/2)
		if err := ask(ctx); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want %v and %v", call, err, rolemailbox.ErrTryAgain, context.DeadlineExceeded)
		}
		cancel()
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachRefusedRequestOfTheMailboxWritesItsLine(t *testing.T) {
	const gone, noMessage = 10059, 10037
	absent := rolemailbox.Name(native.RoleMailboxPrefix + roleIn(t, (ofAB+1)%topology.RoleMailStreams))
	_, url := testnats.Start(t)
	conn := connect(t, url)
	config := streamConfig(ofAB, 1)
	config.MaxMsgSize = 100
	testnats.CreateStreamOn(t, conn, config)
	store := jsstore.New(conn)
	for _, row := range []struct {
		name    string
		request func(ctx context.Context) error
		want    []eventlinetest.APIError
	}{
		{"a list", func(ctx context.Context) error { _, err := store.Subjects(ctx, absent); return err },
			[]eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "stream.send", Code: gone}}},
		{"a read", func(ctx context.Context) error { _, err := store.Read(ctx, string(absent)+".1"); return err },
			[]eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "stream.send", Code: gone}}},
		{"an end", func(ctx context.Context) error { return store.End(ctx, string(absent)+".1", 1) },
			[]eventlinetest.APIError{{Family: "STREAM.PURGE", Caller: "stream.send", Code: gone}}},
		{"a read of a copy that is gone", func(ctx context.Context) error { _, err := store.Read(ctx, mailboxAB+".1"); return err },
			[]eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "stream.send", Code: noMessage}}},
		{"control: a write, whose answer is no answer of the API", func(ctx context.Context) error {
			return store.Put(ctx, mailboxAB+".1", nil, make([]byte, 200), rolemailbox.Cutoff{})
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.RoleService, "mailbox-errors", time.Hour)
			if err := row.request(testwait.Context(t)); err == nil {
				t.Fatal("the request was not refused")
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Errorf("the request wrote the lines %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestACrossedAnswerIsNoAnswer(t *testing.T) {
	t.Parallel()
	empty := (ofAB + 1) % topology.RoleMailStreams
	beside := native.RoleMailboxPrefix + roleIn(t, ofAB)
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(ofAB, 1))
	testnats.CreateStreamOn(t, direct, streamConfig(empty, 1))
	for _, box := range []string{beside, mailboxAB} {
		if err := jsstore.New(direct).Put(testwait.Context(t), box+".1", nil, []byte(box), rolemailbox.Cutoff{}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(ctx context.Context, s *jsstore.Store) (string, error) {
		got, err := s.Read(ctx, mailboxAB+".1")
		return string(got.Body), err
	}
	list := func(ctx context.Context, s *jsstore.Store) (string, error) {
		got, err := s.Subjects(ctx, mailboxAB)
		return strings.Join(got, " "), err
	}
	identity := func(ctx context.Context, s *jsstore.Store) (string, error) { return s.Identity(ctx, mailboxAB) }
	for _, row := range []struct {
		name, api, other, want string
		call                   func(context.Context, *jsstore.Store) (string, error)
	}{
		{"a read answered for another copy", "STREAM.MSG.GET.", "", mailboxAB, read},
		{"a list answered for another mailbox", "STREAM.INFO.", "", mailboxAB + ".1", list},
		{"a list answered by an empty stream", "STREAM.INFO.", empty.Name(), mailboxAB + ".1", list},
		{"an identity answered by another stream", "STREAM.INFO.", empty.Name(), ofAB.Name() + "-identity", identity},
	} {
		for others, fails := range map[int]error{1: nil, 2: bus.ErrOtherAnswer} {
			left := others
			relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API."+row.api+ofAB.Name(), func(request []byte) ([]byte, error) {
				if row.other != "" || left == 0 {
					return request, nil
				}
				left--
				return bytes.Replace(request, []byte(placed(mailboxAB)), []byte(placed(beside)), 1), nil
			})
			if row.other != "" {
				relay.Misdirect(0, others, "$JS.API."+row.api+row.other)
			}
			got, err := row.call(testwait.Context(t), jsstore.New(connect(t, relay.URL())))
			switch {
			case fails == nil && (err != nil || got != row.want):
				t.Errorf("%s once: %q, %v; want %q", row.name, got, err, row.want)
			case fails != nil && (!errors.Is(err, fails) || !errors.Is(err, rolemailbox.ErrTryAgain)):
				t.Errorf("%s twice: %q, %v; want %v and %v", row.name, got, err, rolemailbox.ErrTryAgain, fails)
			}
			if relay.Sent() != 2 {
				t.Errorf("%s: %d requests, want 2", row.name, relay.Sent())
			}
		}
	}
}

// A newer nats-server can answer the read of a message that it cannot load with its store's error, and not
// with "no message found".
func TestACopyThatTheStoreFailsToReadIsUnreadableAndNoOutage(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(ofAB, 1))
	if err := jsstore.New(direct).Put(testwait.Context(t), mailboxAB+".1", nil, []byte("mail"), rolemailbox.Cutoff{}); err != nil {
		t.Fatal(err)
	}
	failing := testnats.AnswerStoreFailure(t, direct)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+ofAB.Name())
	store := jsstore.New(connect(t, relay.URL()))
	for _, row := range []struct {
		id       string
		failures int
		want     error
	}{{"1", 1, nil}, {"1", 2, rolemailbox.ErrUnreadable}, {"2", 1, rolemailbox.ErrGone}} {
		relay.Misdirect(0, row.failures, failing)
		got, err := store.Read(testwait.Context(t), mailboxAB+"."+row.id)
		if !errors.Is(err, row.want) || (err == nil) != (row.want == nil) || (err == nil) != (string(got.Body) == "mail") {
			t.Errorf("after %d failed reads of %s Read = %q, %v; want the error %v", row.failures, row.id, got.Body, err, row.want)
		}
	}

	lists := 0
	crossed := testnats.StartPublishRewriteRelayOn(t, relay.URL(), "$JS.API.STREAM.INFO."+ofAB.Name(), func(request []byte) ([]byte, error) {
		if lists++; lists > 1 {
			return request, nil
		}
		return bytes.Replace(request, []byte(placed(mailboxAB+".1")), []byte(placed(mailboxAB+".2")), 1), nil
	})
	store = jsstore.New(connect(t, crossed.URL()))
	relay.Misdirect(0, 1, failing)
	if got, err := store.Read(testwait.Context(t), mailboxAB+".1"); err != nil || string(got.Body) != "mail" {
		t.Errorf("after a failed read and a list that names another copy Read = %q, %v; want the copy", got.Body, err)
	}
}

func TestAListThatCountsLessThanItsStreamIsNoAnswer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	direct := connect(t, url)
	for n := range topology.RoleMailStreams {
		testnats.CreateStreamOn(t, direct, streamConfig(n, 1))
	}
	beside := native.RoleMailboxPrefix + roleIn(t, ofAB) + ".1"
	for _, subject := range []string{mailboxAB + ".1", beside} {
		if err := jsstore.New(direct).Put(testwait.Context(t), subject, nil, []byte("x"), rolemailbox.Cutoff{}); err != nil {
			t.Fatal(err)
		}
	}
	for others, fails := range map[int]error{0: nil, 1: nil, 2: bus.ErrOtherAnswer} {
		left := others
		relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+ofAB.Name(), func(request []byte) ([]byte, error) {
			if left == 0 || !bytes.Contains(request, []byte(`"\u003e"`)) {
				return request, nil
			}
			left--
			return bytes.Replace(request, []byte(`\u003e`), []byte(placed(beside)), 1), nil
		})
		part := jsstore.New(connect(t, relay.URL())).Parts(testwait.Context(t))[ofAB]
		if !errors.Is(part.Err, fails) || part.Err == nil && len(part.Subjects) != 2 || left != 0 {
			t.Errorf("after %d answers for one copy the list is %q, %v; want both copies, or %v", others, part.Subjects, part.Err, fails)
		}
	}
}

func TestAPutWritesNothingBehindOneEmptyList(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	direct := connect(t, url)
	for n := range topology.RoleMailStreams {
		testnats.CreateStreamOn(t, direct, streamConfig(n, 1))
	}
	const subject = mailboxAB + ".1"
	if err := jsstore.New(direct).Put(testwait.Context(t), subject, nil, []byte("the copy"), rolemailbox.Cutoff{}); err != nil {
		t.Fatal(err)
	}
	writes, err := direct.SubscribeSync(placed(subject))
	if err != nil {
		t.Fatal(err)
	}
	if err := direct.Flush(); err != nil {
		t.Fatal(err)
	}
	lists := 0
	relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+ofAB.Name(), func(request []byte) ([]byte, error) {
		lists++
		if lists > 1 {
			return request, nil
		}
		return bytes.Replace(request, []byte(placed(subject)), []byte(placed(mailboxAB+".2")), 1), nil
	})
	if err := jsstore.New(connect(t, relay.URL())).Put(testwait.Context(t), subject, nil, []byte("another copy"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrThere) {
		t.Errorf("a put on a subject with a copy ends with %v, want %v", err, rolemailbox.ErrThere)
	}
	if err := direct.Flush(); err != nil {
		t.Fatal(err)
	}
	if sent, _, err := writes.Pending(); err != nil || sent != 0 {
		t.Errorf("behind one empty list the put sent %d writes (%v), want none", sent, err)
	}
}

func TestACrossedAnswerOfAPutIsNoAnswer(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(ofAB, 1))
	relay := testnats.StartUnansweredRelayOn(t, url, placed(subject))
	store := jsstore.New(connect(t, relay.URL()))
	for name, answer := range map[string]string{
		"acknowledgement": `{"stream":"OTHER","seq":1}`,
		"empty-answer":    `{"stream":"` + ofAB.Name() + `"}`,
		"refusal":         `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 1"},"stream":"OTHER","seq":0}`,
	} {
		testnats.RespondOn(t, direct, "crossed."+name, answer)
		relay.Misdirect(0, 1, "crossed."+name)
		err := store.Put(testwait.Context(t), subject, nil, []byte("x"), rolemailbox.Cutoff{})
		if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) || errors.Is(err, rolemailbox.ErrThere) || relay.Sent() != 1 {
			t.Errorf("a put that hears the %s of another request: %v after %d sends, want %v and %v after 1", name, err, relay.Sent(), rolemailbox.ErrTryAgain, bus.ErrOtherAnswer)
		}
	}
	if err := store.Put(testwait.Context(t), subject, nil, []byte("x"), rolemailbox.Cutoff{}); err != nil {
		t.Errorf("the same put with its own answer: %v", err)
	}
	if got, err := store.Read(testwait.Context(t), subject); err != nil || string(got.Body) != "x" {
		t.Errorf("then the copy is %+v, %v", got, err)
	}
}

func TestACrossedAnswerOfAPurgeEndsNoCopy(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(ofAB, 1))
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.PURGE."+ofAB.Name())
	store := jsstore.New(connect(t, relay.URL()))
	if err := store.Put(testwait.Context(t), subject, nil, []byte("x"), rolemailbox.Cutoff{}); err != nil {
		t.Fatal(err)
	}
	testnats.RespondOn(t, direct, "crossed.purge", `{"success":true,"purged":1}`)
	relay.Misdirect(0, 1, "crossed.purge")
	if err := store.End(testwait.Context(t), subject, 1); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) || relay.Sent() != 1 {
		t.Errorf("an end that hears of another purge: %v after %d sends, want %v and %v after 1", err, relay.Sent(), rolemailbox.ErrTryAgain, bus.ErrOtherAnswer)
	}
	if got, err := store.Read(testwait.Context(t), subject); err != nil || string(got.Body) != "x" {
		t.Errorf("then the copy is %+v, %v; want it unchanged", got, err)
	}
	if err := store.End(testwait.Context(t), subject, 1); err != nil {
		t.Errorf("the same end with its own answer: %v", err)
	}
	if got, err := store.Read(testwait.Context(t), subject); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("then the copy is %+v, %v; want %v", got, err, rolemailbox.ErrGone)
	}
}

func TestWhatTheServerRefuses(t *testing.T) {
	t.Parallel()
	const subject = mailboxAB + ".1"
	_, url := testnats.Start(t)
	conn := connect(t, url)
	store := jsstore.New(conn)
	if _, err := store.Identity(t.Context(), mailboxAB); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a stream that is not there: %v", err)
	}
	config := streamConfig(ofAB, 1)
	config.MaxBytes, config.MaxMsgSize, config.Metadata = -1, 1000, ofAB.Metadata()
	testnats.CreateStreamOn(t, conn, config)
	if identity, err := store.Identity(t.Context(), mailboxAB); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a stream without an identity calls itself %q, %v", identity, err)
	}
	config.Metadata = streamConfig(ofAB, 1).Metadata
	testnats.UpdateStream(t, jetStream(t, conn), config)
	for name, body := range map[string]int{"the stream's limit": 2_000, "the server's limit": int(conn.MaxPayload()) + 1} {
		if err := store.Put(t.Context(), subject, nil, make([]byte, body), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := map[string]string{"Envoy-Role-Record": strings.Repeat("x", 70_000)}
	config.MaxMsgSize = -1
	testnats.UpdateStream(t, jetStream(t, conn), config)
	if err := store.Put(t.Context(), subject, long, nil, rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("a header above the server's limit: %v", err)
	}
	conn.Close()
	if err := store.Put(t.Context(), subject, nil, nil, rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a closed connection: %v", err)
	}
}

func TestAStreamWithoutAnAnswerStopsItsOwnRoles(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := connect(t, url)
	for n := range topology.RoleMailStreams {
		testnats.CreateStreamOn(t, conn, streamConfig(n, 1))
	}
	silence := func(url string, n topology.RoleMailStream) string {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+n.Name())
		relay.Arm(1000)
		return relay.URL()
	}
	store := jsstore.New(connect(t, silence(url, ofAB)))
	var group sync.WaitGroup
	group.Go(func() {
		if err := store.Check(t.Context()); err != nil {
			t.Errorf("the check with one silent stream: %v", err)
		}
	})
	group.Go(func() {
		if err := store.Put(t.Context(), mailboxAB+".1", nil, nil, rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("a put into the silent stream: %v", err)
		}
	})
	for n := range topology.RoleMailStreams {
		if n == ofAB {
			continue
		}
		if err := store.Put(t.Context(), native.RoleMailboxPrefix+roleIn(t, n)+".1", nil, nil, rolemailbox.Cutoff{}); err != nil {
			t.Errorf("a put into %s: %v", n.Name(), err)
		}
	}
	group.Wait()
	for n, part := range store.Parts(t.Context()) {
		if topology.RoleMailStream(n) == ofAB {
			if !errors.Is(part.Err, rolemailbox.ErrTryAgain) {
				t.Errorf("the silent stream lists %+v", part)
			}
		} else if part.Err != nil || len(part.Subjects) != 1 {
			t.Errorf("stream %d lists %+v", n, part)
		}
	}

	for n := range topology.RoleMailStreams {
		url = silence(url, n)
	}
	none := jsstore.New(connect(t, url))
	group.Go(func() {
		if err := none.Check(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("the check with four silent streams: %v", err)
		}
	})
	const oneAlone = 5 * time.Second
	began := time.Now()
	none.Parts(t.Context())
	if took := time.Since(began); took > 3*oneAlone {
		t.Errorf("four silent streams are listed after %v, want them asked side by side", took)
	}
	group.Wait()
}

func TestARestoredSnapshotHasEachCopy(t *testing.T) {
	t.Parallel()
	const header = "Envoy-Role-Record"
	_, url := testnats.Start(t)
	conn := connect(t, url)
	js := jetStream(t, conn)
	for n := range topology.RoleMailStreams {
		testnats.CreateStreamOn(t, conn, streamConfig(n, 1))
	}
	store := jsstore.New(conn)
	stored := func(id string) rolemailbox.Copy {
		t.Helper()
		c, err := store.Read(t.Context(), mailboxAB+"."+id)
		if err != nil {
			t.Fatalf("read copy %s: %v", id, err)
		}
		return c
	}
	put := func(id string) rolemailbox.Copy {
		t.Helper()
		if err := store.Put(t.Context(), mailboxAB+"."+id, map[string]string{header: "record of " + id}, []byte("text of "+id), rolemailbox.Cutoff{}); err != nil {
			t.Fatal(err)
		}
		return stored(id)
	}
	first := put("1")
	if _, err := js.Publish(ofAB.HoldBarrier(), nil); err != nil {
		t.Fatal(err)
	}
	second := put("2")

	snapshot, err := testnats.SnapshotStream(testwait.Context(t), conn, ofAB.Name())
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(ofAB.Name()); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(testwait.Context(t), conn, ofAB.Name(), snapshot); err != nil {
		t.Fatal(err)
	}
	config := streamConfig(ofAB, 1)
	config.Metadata[bus.StreamIDMetadataKey] = "restored"
	testnats.UpdateStream(t, js, config)

	box := &rolemailbox.Box{
		Store: store, Now: time.Now, MaxAge: 72 * time.Hour,
		Note: func(c rolemailbox.Copy) (string, error) {
			if c.Meta[header] == "" {
				return "", rolemailbox.ErrForeign
			}
			return c.Meta[header], nil
		},
	}
	want := []rolemailbox.Mailbox{{Name: mailboxAB, Due: true, Copies: []rolemailbox.Waits{
		{Ref: first.Ref, First: first.First, Note: "record of 1"}, {Ref: second.Ref, First: second.First, Note: "record of 2"},
	}}}
	if boxes, _, err := box.All(t.Context()); err != nil || !reflect.DeepEqual(boxes, want) {
		t.Errorf("the restored mailboxes are %+v (%v), want %+v", boxes, err, want)
	}
	if left := streamState(t, js, ofAB.Name()).Msgs; left != 3 {
		t.Errorf("then the stream has %d messages, want both copies and the barrier", left)
	}
	for _, c := range []rolemailbox.Copy{first, second} {
		if got := stored(string(c.ID)); !reflect.DeepEqual(got, c) {
			t.Errorf("the restored copy is %+v, want %+v", got, c)
		}
	}
}

func roleIn(t *testing.T, n topology.RoleMailStream) string {
	t.Helper()
	for i := range 100 {
		if role := fmt.Sprintf("role%d", i); topology.RoleMailStreamOf("ACME", role) == n {
			return "ACME." + role
		}
	}
	t.Fatalf("the mail of none of 100 roles lies in %s", n.Name())
	return ""
}

func jetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}
