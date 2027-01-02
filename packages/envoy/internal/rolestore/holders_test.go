package rolestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The listener reads the fence of a review's copy from the subject on which the service marks the holder.
func TestAMarkOfTheHolderIsTheFenceOfTheListener(t *testing.T) {
	r := start(t)
	r.empty(t, bus.Stream)
	marks := r.open(t, r.client(t, r.cluster.URL())).Holders
	listener := bustest.Client(t, r.cluster.URL())
	const role = "legion-acme-reviewer"
	fence := func() bus.HolderFence {
		t.Helper()
		got, err := listener.ReadHolderFence(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	copyUnder := func(fence bus.HolderFence) error {
		_, err := r.js.PublishMsg(&nats.Msg{Subject: storetest.NoticeSubject, Data: []byte("a review"), Header: nats.Header{
			nats.ExpectedLastSubjSeqHdr:             []string{strconv.FormatUint(fence.Sequence, 10)},
			jetstream.ExpectedLastSubjSeqSubjHeader: []string{fence.Subject},
		}})
		return err
	}
	none := fence()
	if err := copyUnder(none); none.Sequence != 0 || err != nil {
		t.Fatalf("before the first mark the fence is %+v and a copy under it answers %v, want sequence 0 and stored", none, err)
	}
	at := time.UnixMilli(time.Now().UnixMilli())
	move := roleservice.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", At: at, GiveUpAt: at.Add(15 * time.Second)}
	sequence, err := marks.Write(t.Context(), move, 0)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.js.GetLastMsg(bus.Stream, bus.HolderFenceSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	var body bus.HolderMove
	want := bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: at.UnixMilli(), GiveUpAt: at.Add(15 * time.Second).UnixMilli()}
	if err := json.Unmarshal(stored.Data, &body); err != nil || body != want || stored.Sequence != sequence {
		t.Errorf("the mark is %s at %d (%v), want %+v at %d", stored.Data, stored.Sequence, err, want, sequence)
	}
	marked := fence()
	if marked != (bus.HolderFence{Subject: bus.HolderFenceSubject(role), Sequence: sequence, Next: "ses_b", GiveUpAt: want.GiveUpAt}) {
		t.Errorf("after the mark the listener reads the fence %+v, want the mark at %d", marked, sequence)
	}
	if err := copyUnder(none); !wrongLastSequence(err) {
		t.Errorf("a copy under the fence read before the mark answers %v, want the wrong last sequence", err)
	}
	if err := copyUnder(marked); err != nil {
		t.Errorf("a copy under the fence read after the mark answers %v, want it stored", err)
	}
	next, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: role, Previous: "ses_b", Next: "ses_c"}, sequence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := marks.Write(t.Context(), move, sequence); !errors.Is(err, roleservice.ErrHolderMoved) {
		t.Errorf("a mark after the one that the listener followed answers %v, want %v", err, roleservice.ErrHolderMoved)
	}
	if last, err := marks.Last(t.Context(), role); err != nil || last.Sequence != next || last.Next != "ses_c" {
		t.Errorf("the service reads the last mark %+v (%v), want the listener's at %d", last, err, next)
	}
}

// A login that may change any consumer of the notification stream can turn the reader's filter to
// another subject while the reader is bound, so the reader's own name and stream on a delivery do
// not make it a mark: only a message of the role's own mark subject is one.
func TestAReadOfAMarkTakesOnlyAMessageOfTheRolesMarkSubject(t *testing.T) {
	t.Parallel()
	const role, reader = "legion-acme-reviewer", "role-storage-mark-0"
	subject := bus.HolderFenceSubject(role)
	body, err := json.Marshal(bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", GiveUpAt: 1767312000000})
	if err != nil {
		t.Fatal(err)
	}
	delivered := func(on string) *nats.Msg {
		return &nats.Msg{Subject: on, Reply: "$JS.ACK." + bus.Stream + "." + reader + ".1.7.1.1767312000000000000.0", Data: body, Sub: &nats.Subscription{}}
	}
	if mark, err := rolestore.MarkOf(delivered(subject), reader, subject); err != nil || mark.Sequence != 7 || mark.Next != "ses_b" {
		t.Fatalf("the reader's delivery of the role's mark reads %+v (%v), want sequence 7 naming ses_b", mark, err)
	}
	for _, other := range []string{bus.HolderFenceSubject("legion-acme-other"), storetest.NoticeSubject} {
		if mark, err := rolestore.MarkOf(delivered(other), reader, subject); err == nil {
			t.Errorf("a delivery of %s under the reader's name reads as the mark %+v of %s", other, mark, subject)
		}
	}
}

// The storage login, with exactly its grant, may make a consumer on the notification stream only under
// one of its own names, on the subject of one holder mark and with that subject as the consumer's one
// filter: a create whose filter lies outside the marks, whose filter differs from the one its subject
// names, that adds a second filter, or that names another consumer is refused and leaves no consumer. Its read of the last mark gives the mark's sequence and body,
// and the consumer it reads through ends within moments of the read.
func TestTheStorageLoginReadsTheLastMarkAlone(t *testing.T) {
	r := start(t)
	r.empty(t, bus.Stream)
	storage := storageLogin(t, r)
	listener := bustest.Client(t, r.cluster.URL())
	const role, other = "legion-acme-reviewer", "legion-acme-architect"
	mark, outside := bus.HolderFenceSubject(role), "notifications.agent.ses_a"
	for _, row := range []struct {
		what, consumer, filter string
		config                 map[string]any
	}{
		{"a filter outside the marks", natsgrant.RoleStorageMarkReaders()[0], outside, map[string]any{"filter_subject": outside}},
		{"a filter apart from the subject's", natsgrant.RoleStorageMarkReaders()[1], mark, map[string]any{"filter_subject": outside}},
		{"a second filter beside the subject's", natsgrant.RoleStorageMarkReaders()[2], mark, map[string]any{"filter_subjects": []string{mark, outside}}},
		{"another consumer's name", "fanout-log-0", mark, map[string]any{"filter_subject": mark}},
	} {
		t.Run(row.what, func(t *testing.T) {
			config := map[string]any{
				"name": row.consumer, "deliver_subject": natsgrant.RoleStorageMarkInbox + "." + row.consumer, "ack_policy": "none",
				"inactive_threshold": time.Second, "direct": true,
			}
			maps.Copy(config, row.config)
			body, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": config, "action": "create"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reply, err := bus.RequestConfirmedOnConn(ctx, storage, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+row.consumer+"."+row.filter, body)
			var answer struct {
				Error *jetstream.APIError `json:"error"`
			}
			if err == nil {
				err = json.Unmarshal(reply.Data, &answer)
			}
			if err == nil && answer.Error == nil {
				t.Errorf("the storage login made consumer %s", row.consumer)
			}
			if made := markReaders(t, r); len(made) != 0 {
				t.Errorf("after the refused create (%v, %v) the stream holds the readers %v", err, answer.Error, made)
			}
		})
	}
	t.Run("the last mark", func(t *testing.T) {
		read := func(of string) roleservice.HolderMark {
			t.Helper()
			got, err := rolestore.LastHolderMark(t.Context(), storage, of)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if none := read(role); none.Sequence != 0 || none.Next != "" {
			t.Errorf("before the first mark the read gives %+v, want none", none)
		}
		at := time.UnixMilli(time.Now().UnixMilli())
		first, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: at.UnixMilli(), GiveUpAt: at.Add(time.Minute).UnixMilli()}, 0)
		if err != nil {
			t.Fatal(err)
		}
		second, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: role, Previous: "ses_b", Next: "ses_c", MovedAt: at.UnixMilli(), GiveUpAt: at.Add(2 * time.Minute).UnixMilli()}, first)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: other, Previous: "ses_c", Next: "ses_d"}, 0); err != nil {
			t.Fatal(err)
		}
		if got := read(role); got.Sequence != second || got.Next != "ses_c" || !got.GiveUpAt.Equal(at.Add(2*time.Minute)) {
			t.Errorf("the read gives %+v, want the mark at %d to ses_c, given up at %s", got, second, at.Add(2*time.Minute))
		}
	})
	t.Run("no reader stays", func(t *testing.T) {
		for end := time.Now().Add(4 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			left := markReaders(t, r)
			if len(left) == 0 {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("the readers %v stay on %s after the reads", left, bus.Stream)
			}
		}
	})
}

// More reads at once than the storage login has readers each give the last mark: a read that finds the
// name of every reader in use asks again until one is free.
func TestReadsBeyondTheReadersEachGiveTheLastMark(t *testing.T) {
	r := start(t)
	r.empty(t, bus.Stream)
	storage := storageLogin(t, r)
	listener := bustest.Client(t, r.cluster.URL())
	const role = "legion-acme-reviewer"
	at := time.UnixMilli(time.Now().UnixMilli())
	mark, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: at.UnixMilli(), GiveUpAt: at.Add(time.Minute).UnixMilli()}, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	reads := 3 * len(natsgrant.RoleStorageMarkReaders())
	failures := make(chan error, reads)
	var all sync.WaitGroup
	for range reads {
		all.Go(func() {
			got, err := rolestore.LastHolderMark(ctx, storage, role)
			if err == nil && (got.Sequence != mark || got.Next != "ses_b") {
				err = fmt.Errorf("the read gives %+v, want the mark at %d to ses_b", got, mark)
			}
			failures <- err
		})
	}
	all.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Error(err)
		}
	}
}

func storageLogin(t *testing.T, r *rig) *nats.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, r.cluster.URL(), r.storage, nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	if err != nil {
		t.Fatalf("the storage login could not connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func markReaders(t *testing.T, r *rig) []string {
	t.Helper()
	query := url.Values{"acc": {"$G"}, "streams": {"true"}, "consumers": {"true"}, "direct-consumers": {"true"}, "config": {"true"}}
	var readers []string
	for _, server := range r.cluster.Servers {
		answer, err := http.Get(server.MonitorURL() + "/jsz?" + query.Encode())
		if err != nil {
			t.Fatal(err)
		}
		var info natsserver.JSInfo
		err = json.NewDecoder(answer.Body).Decode(&info)
		_ = answer.Body.Close()
		if err != nil {
			t.Fatalf("read the consumers of %s on %s: %v", bus.Stream, server.Name(), err)
		}
		for _, account := range info.AccountDetails {
			for _, stream := range account.Streams {
				if stream.Name != bus.Stream {
					continue
				}
				for _, consumer := range slices.Concat(stream.Consumer, stream.DirectConsumer) {
					if consumer.Config != nil && strings.HasPrefix(consumer.Config.DeliverSubject, natsgrant.RoleStorageMarkInbox+".") {
						readers = append(readers, server.Name()+"/"+consumer.Name)
					}
				}
			}
		}
	}
	return readers
}

func wrongLastSequence(err error) bool {
	var refused *nats.APIError
	return errors.As(err, &refused) &&
		(refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequence || refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant)
}

// A refusal at 0 of the first mark is the leader's failed read, and no other writer's mark.
func TestARefusedMarkOfTheHolder(t *testing.T) {
	const subject = bus.HolderFenceSubjectPrefix + "legion-acme-reviewer"
	refusal := func(code jetstream.ErrorCode, description string) error {
		return &jetstream.APIError{Code: 400, ErrorCode: code, Description: description}
	}
	for _, row := range []struct {
		what   string
		after  uint64
		err    error
		moved  bool
		unread bool
	}{
		{"the first mark, refused at 0", 0, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 0"), false, true},
		{"the first mark, refused at another's", 0, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 7"), true, false},
		{"a later mark, refused at 0", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 0"), true, false},
		{"a later mark, refused at another's", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 7"), true, false},
		{"a later mark, refused without a number", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequenceConstant, "wrong last sequence"), true, false},
		{"a mark without an answer", 3, nats.ErrTimeout, false, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			err := rolestore.HolderMarkRefusal(subject, row.after, row.err)
			var unread *bus.UnreadableSubjectError
			if moved, unreadable := errors.Is(err, roleservice.ErrHolderMoved), errors.As(err, &unread); moved != row.moved || unreadable != row.unread {
				t.Errorf("the refusal is %v: moved %t and unreadable %t, want %t and %t", err, moved, unreadable, row.moved, row.unread)
			}
		})
	}
}
