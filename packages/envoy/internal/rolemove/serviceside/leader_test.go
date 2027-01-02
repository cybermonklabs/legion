package serviceside

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolerecord"
)

const mailState = "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_"

func (f *fixture) before(asks func(message *nats.Msg) bool, act func()) {
	var done atomic.Bool
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if asks(message) && done.CompareAndSwap(false, true) {
			act()
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
}

func (f *fixture) answersAlike() {
	before := *f.fault.Load()
	var said sync.Map
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		question := message.Subject + " " + string(message.Data)
		if reply, asked := said.Load(question); asked {
			return reply.(*nats.Msg), nil
		}
		reply, err := before(ask, ctx, message)
		if err == nil {
			said.Store(question, reply)
		}
		return reply, err
	}
	f.fault.Store(&fault)
}

func TestAStateOlderThanTheReadingIsNotTaken(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		reply, err := ask(ctx, message)
		if err == nil && message.Subject == "$JS.API.STREAM.INFO."+number.Name() {
			reply.Data = []byte(strings.Replace(string(reply.Data), `"last_seq":2`, `"last_seq":1`, 1))
		}
		return reply, err
	}
	f.fault.Store(&fault)
	f.answersAlike()
	f.unread("the state of a former leader", rolemove.ReadUnknown, "ends at message 1, and 2 was read")
}

func TestAnAnswerToAnotherQuestionIsNotTaken(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	f.read()
	f.copies(f.cut(mailAt, 8, 1), "b")
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if message.Subject == "$JS.API.STREAM.MSG.GET."+number.Name() {
			message = &nats.Msg{Subject: message.Subject, Data: []byte(`{"seq":1}`)}
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
	f.unread("the first message for each question", rolemove.ReadUnknown, "which was not asked for")
}

func (f *fixture) spoils(stream string, first, last uint64) {
	before := f.fault.Load()
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if before != nil {
			whole := ask
			ask = func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) { return (*before)(whole, ctx, message) }
		}
		reply, err := ask(ctx, message)
		if err != nil || message.Subject != "$JS.API.STREAM.MSG.GET."+stream {
			return reply, err
		}
		var question struct {
			From uint64 `json:"seq"`
		}
		var said struct {
			Message struct {
				Seq uint64 `json:"seq"`
			} `json:"message"`
		}
		if err := errors.Join(json.Unmarshal(message.Data, &question), json.Unmarshal(reply.Data, &said)); err != nil {
			return nil, err
		}
		if said.Message.Seq >= first && (said.Message.Seq <= last || question.From > 0 && question.From <= last) {
			return noMessageFound(), nil
		}
		return reply, nil
	}
	f.fault.Store(&fault)
}

func TestWhatLiesBehindABlockThatTheLeaderCannotReadIsRead(t *testing.T) {
	f := start(t)
	first := f.cut(mailAt, 7, 0)
	f.copies(first, "before", "spoiled")
	behind := f.cut(mailAt, 8, first.Revision)
	f.copies(behind, "behind")
	f.spoils(number.Name(), 3, 3)
	reads := func(what string, after []rolemove.OwnCutoff, last uint64, want ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		read := f.side.Read(ctx, f.ask(after...))
		if got := ids(read); read.State != rolemove.ReadFound || !slices.Equal(got, want) {
			t.Fatalf("%s: the reading is %d with %q, want %q: %s", what, read.State, got, want, read.Cause)
		}
		if len(read.Unreadable) != 1 || read.Unreadable[0].StoredID != "copy-spoiled" {
			t.Errorf("%s: unreadable are %+v, want copy-spoiled alone", what, read.Unreadable)
		}
		if p := read.Positions[number]; p.Sequence != last || p.At.IsZero() || p.Read != len(want) || p.Listed != len(want)+1 {
			t.Errorf("%s: the position is %+v, want %d read up to message %d", what, p, len(want), last)
		}
	}
	reads("from the cutoff behind it", []rolemove.OwnCutoff{behind}, 5, "before", "behind")
	f.side = f.newSide("dispatch-test")
	reads("without a cutoff", nil, 5, "before", "behind")
	f.copies(behind, "after")
	reads("after one more", nil, 6, "before", "behind", "after")
}

// TestAnOlderStateIsNoProofThatACopyIsGone has a former leader that has not heard of the copy.
func TestAnOlderStateIsNoProofThatACopyIsGone(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	copied := number.Prefix() + reviewer.Key() + ".copy-a"
	f.hides(copied)
	hides := *f.fault.Load()
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if strings.HasPrefix(message.Subject, mailState) && strings.Contains(string(message.Data), copied) {
			return &nats.Msg{Data: []byte(`{"state":{"messages":1,"last_seq":1}}`)}, nil
		}
		return hides(ask, ctx, message)
	}
	f.fault.Store(&fault)
	f.answersAlike()
	f.unread("a list without the copy, from before it", rolemove.ReadUnknown, "ends at message 1, and its list before that at 2")
}

// TestACopyThatComesDuringAReadingIsReadOrLeftToTheNext has a send of the other side that lands between the reading and the
// list.
func TestACopyThatComesDuringAReadingIsReadOrLeftToTheNext(t *testing.T) {
	late := number.Prefix() + reviewer.Key() + ".late"
	for name, row := range map[string]struct {
		goes, comesAgain bool
		now, next        []string
		last             uint64
	}{
		"and stays":                {now: []string{"a", "late"}, next: []string{"a", "late"}, last: 3},
		"and goes":                 {goes: true, now: []string{"a"}, next: []string{"a"}, last: 3},
		"and goes and comes again": {goes: true, comesAgain: true, now: []string{"a"}, next: []string{"a", "late"}, last: 3},
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			cutoff := f.cut(mailAt, 7, 0)
			f.copies(cutoff, "a")
			meta, err := rolerecord.Meta(moved)
			if err != nil {
				t.Fatal(err)
			}
			header := nats.Header{}
			for key, value := range meta {
				header.Set(key, value)
			}
			f.before(func(m *nats.Msg) bool {
				return strings.HasPrefix(m.Subject, mailState) && strings.HasSuffix(m.Subject, number.Name())
			}, func() {
				f.store(late, header, text("late"))
				if row.goes {
					f.before(func(m *nats.Msg) bool { return strings.Contains(string(m.Data), `"last_by_subj":"`+late) }, func() {
						if err := f.js.PurgeStream(number.Name(), &nats.StreamPurgeRequest{Subject: late}); err != nil {
							t.Error(err)
						}
						if row.comesAgain {
							f.store(late, header, text("late"))
						}
					})
				}
			})
			read := f.read()
			f.owes(read, row.now...)
			if p := read.Positions[number]; p.Listed != len(row.now) || p.Read != len(row.now) || p.Sequence != row.last || len(read.Unreadable) != 0 {
				t.Errorf("the position is %+v, and unreadable are %+v", p, read.Unreadable)
			}
			f.owes(f.read(), row.next...)
		})
	}
}

func TestACutoffOrALeaseThatNobodyCanReadLeavesTheSideUnread(t *testing.T) {
	for name, subject := range map[string]string{
		"the cutoff of role mail":  contracts.RoleMailboxCutoffSubject(uint64(number), contracts.CutoffSmall, uint64(number), 7),
		"the cutoff of the leases": leaseSubjects + contracts.CutoffKey(contracts.CutoffSmall),
		"a lease":                  leaseSubjects + reviewer.Key(),
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			f.cut(mailAt, 7, 0)
			f.cut(leasesAt, 7, 0)
			f.lease(leaseFor("ses_holder"))
			f.hides(subject)
			f.unread(name, rolemove.ReadUnknown, subject+" and cannot read it")
		})
	}
}

func TestAStreamWithoutAnIdentityIsUnread(t *testing.T) {
	f := start(t)
	gone := f.unreadable("a")
	info, err := f.js.StreamInfo(number.Name())
	if err != nil {
		t.Fatal(err)
	}
	maps.DeleteFunc(info.Config.Metadata, func(key, _ string) bool { return key == bus.StreamIDMetadataKey })
	if _, err := f.js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	f.unread("no identity", rolemove.ReadUnknown, "has no identity")
	f.refused("an end without one", f.side.EndUnread(t.Context(), gone), "", "has no identity")
}

func TestACopyThatSaysNoSenderOrNoIDIsNotPassedOver(t *testing.T) {
	meta, err := rolerecord.Meta(moved)
	if err != nil {
		t.Fatal(err)
	}
	var key, record string
	for key, record = range meta {
	}
	spoiled := base64.StdEncoding.EncodeToString([]byte(`{"v":1}`))
	for _, row := range []struct {
		name, record, cause string
		body                []byte
	}{
		{"a spoiled record", spoiled, "the copy bare for the role " + reviewer.Key(), text("a")},
		{"a text without an id", record, "it names no id", []byte(`{}`)},
		{"no text", record, "the text of the copy bare", []byte("no envelope")},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.store(number.Prefix()+reviewer.Key()+".bare", nats.Header{key: {row.record}}, row.body)
			f.unread(row.name, rolemove.ReadUnknown, row.cause)
		})
	}
}

func TestAQuestionIsAskedAgain(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	var failures atomic.Int64
	failures.Store(20)
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if failures.Add(-1) >= 0 {
			return nil, nats.ErrTimeout
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
	f.owes(f.read(), "a")
}

// TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt is the difference on which the mover waits or goes on.
func TestAWriteIsCalledRefusedOnlyIfNoStoreWillTakeIt(t *testing.T) {
	f := start(t)
	cutoff := f.cut(mailAt, 7, 0)
	write := rolemove.CopyWrite{Cutoff: cutoff, Message: copyOf("a")}
	large := write
	large.Message.Frame = make([]byte, f.conn.MaxPayload()+1)
	f.refused("a copy above the server's limit", f.side.WriteCopy(t.Context(), large), "", "not stored")
	ended, end := context.WithCancel(t.Context())
	end()
	f.refused("a copy after the end", f.side.WriteCopy(ended, write), "", "not sent")

	for name, row := range map[string]struct {
		err   error
		state rolemove.WriteState
	}{
		"nobody listens": {nats.ErrNoResponders, rolemove.WriteRefused}, "no right": {fmt.Errorf("x: %w", bus.ErrPublishDenied), rolemove.WriteRefused},
		"no answer": {context.DeadlineExceeded, rolemove.WriteUnknown}, "the connection is lost": {nats.ErrConnectionClosed, rolemove.WriteUnknown},
	} {
		var fault leaderFault = func(atleader.Request, context.Context, *nats.Msg) (*nats.Msg, error) { return nil, row.err }
		f.fault.Store(&fault)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		if wrote := f.side.WriteCopy(ctx, write); wrote.State != row.state || wrote.Cause == "" {
			t.Errorf("%s: the write is %+v, want the state %d", name, wrote, row.state)
		}
		cancel()
	}
	f.fault.Store(nil)
	subject := number.Prefix() + reviewer.Key() + ".copy-a"
	f.answersTo("$JS.API.STREAM.PURGE."+number.Name(), `{}`)
	if wrote := f.side.Delete(t.Context(), rolemove.MailDelete{Store: mailAt, Subject: subject}); wrote.State != rolemove.WriteUnknown {
		t.Errorf("a deletion whose answer says nothing is %+v", wrote)
	}
	f.answersTo("$JS.API.STREAM.PURGE."+number.Name(), `{"error":{"code":500,"err_code":10110,"description":"the store is sealed"}}`)
	f.refused("a deletion that the store refuses", f.side.Delete(t.Context(), rolemove.MailDelete{Store: mailAt, Subject: subject}), "", "sealed")
	f.fault.Store(nil)
	f.owes(f.read())
}

func TestTheStateComesInPages(t *testing.T) {
	pages := [][]string{{"a.1", "a.2"}, {"a.3"}}
	asked := 0
	from := atleader.Stream{Name: "S", Request: func(_ context.Context, message *nats.Msg) (*nats.Msg, error) {
		var question struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(message.Data, &question); err != nil {
			return nil, err
		}
		subjects := map[string]int{}
		if question.Offset == 2*asked {
			for _, subject := range pages[asked] {
				subjects[subject] = 1
			}
		}
		asked++
		body, err := json.Marshal(map[string]any{"total": 3, "state": map[string]any{"messages": 3, "subjects": subjects}})
		return &nats.Msg{Data: body}, err
	}}
	state, err := from.Count(t.Context(), "a.>")
	if err != nil || len(state.Subjects) != 3 || asked != 2 {
		t.Errorf("after %d questions the list is %v: %v", asked, state.Subjects, err)
	}
}
