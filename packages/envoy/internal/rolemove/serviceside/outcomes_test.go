package serviceside

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	waiting        = 20
	ofAQuietStream = 2
	questionWait   = 500 * time.Millisecond
	quietReading   = (int(topology.RoleMailStreams)+1)*ofAQuietStream + 1
)

func (f *fixture) counted(reading func()) int {
	f.Helper()
	before := f.fault.Load()
	defer f.fault.Store(before)
	var asked atomic.Int64
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		asked.Add(1)
		if before != nil {
			return (*before)(ask, ctx, message)
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
	reading()
	return int(asked.Load())
}

func (f *fixture) names(ids ...string) rolemove.ReadRequest {
	request := f.ask()
	for _, id := range ids {
		request.Sent = append(request.Sent, rolemove.Sent{Role: reviewer, ID: id})
	}
	return request
}

func (f *fixture) ended(what string, request rolemove.ReadRequest, want ...string) {
	f.Helper()
	read := f.side.Read(f.Context(), request)
	if read.State != rolemove.ReadFound || !slices.Equal(read.Ended, want) {
		f.Errorf("%s: the reading is %d and %q have ended, want %q: %s", what, read.State, read.Ended, want, read.Cause)
	}
}

func endOf(key, why string, sequence uint64) rolelease.Outcome {
	o := stored(key)
	o.Ended, o.Sequence, o.EndedAt = why, sequence, noon
	return o
}

func TestALaterReadingAsksForWhatHasChangedAlone(t *testing.T) {
	f := start(t)
	cutoff := f.cut(mailAt, 7, 0)
	var copies, sent []string
	for i := range waiting {
		id := fmt.Sprint(i)
		copies, sent = append(copies, id), append(sent, "sent-"+id)
		if i%2 == 0 {
			f.noteOutcome("copy-"+id, stored(id))
			f.noteOutcome("sent-"+id, endOf(id, rolelease.EndConfirmed, 1))
		}
	}
	f.copies(cutoff, copies...)
	request := f.names(sent...)
	reads := func(what string, messages, outcomes, most int) {
		t.Helper()
		var read rolemove.SideRead
		asked := f.counted(func() { read = f.side.Read(t.Context(), request) })
		noted := 0
		for _, m := range read.Messages {
			if m.Outcome != nil {
				noted++
			}
		}
		if read.State != rolemove.ReadFound || len(read.Messages) != messages || noted != outcomes || len(read.Ended) != waiting/2 {
			t.Errorf("%s: the reading is %d with %d messages, %d outcomes and %d ends, want %d, %d and %d: %s", what, read.State, len(read.Messages), noted, len(read.Ended), messages, outcomes, waiting/2, read.Cause)
		}
		t.Logf("%s: %d questions", what, asked)
		if most > 0 && asked > most {
			t.Errorf("%s: %d questions, want %d at most", what, asked, most)
		}
	}
	reads("the first reading", waiting, waiting/2, 0)
	reads("a quiet one", waiting, waiting/2, quietReading)
	f.copies(cutoff, "new")
	f.noteOutcome("copy-1", stored("1"))
	reads("one after a message and an outcome", waiting+1, waiting/2+1, quietReading+1+1+questionsForOne)
	reads("a quiet one again", waiting+1, waiting/2+1, quietReading)
	for i := range 5 * waiting {
		f.noteOutcome(fmt.Sprintf("other-%d", i), stored("other"))
	}
	reads("one after more changes than it needs outcomes", waiting+1, waiting/2+1, quietReading+questionsForOne*(2*waiting+1))
}

func TestAFormerLeaderOfTheOutcomesIsNotTaken(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	f.noteOutcome("other", stored("other"))
	f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
	f.ended("before", f.names("copy-a"), "copy-a")
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		reply, err := ask(ctx, message)
		if err == nil && message.Subject == "$JS.API.STREAM.INFO.KV_"+bus.RoleOutcomesBucket {
			reply.Data = []byte(strings.Replace(string(reply.Data), `"last_seq":2`, `"last_seq":1`, 1))
		}
		return reply, err
	}
	f.fault.Store(&fault)
	f.answersAlike()
	f.unread("the state of a former leader", rolemove.ReadUnknown, "ends at message 1, and 2 was read")
	f.fault.Store(nil)
	f.ended("after", f.names("copy-a"), "copy-a")
}

// TestAReadingSaysOfAnOutcomeWhatTheStoreSaysNow changes an outcome that an earlier reading has asked for.
func TestAReadingSaysOfAnOutcomeWhatTheStoreSaysNow(t *testing.T) {
	outcomesIn := "KV_" + bus.RoleOutcomesBucket
	many := func(f *fixture) {
		for i := range waiting {
			f.noteOutcome(fmt.Sprintf("other-%d", i), stored("other"))
		}
	}
	for _, row := range []struct {
		name   string
		before *rolelease.Outcome
		change func(f *fixture)
		want   string
	}{
		{"it ends", new(stored("a")), func(f *fixture) { f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2)) }, rolelease.EndConfirmed},
		{"it comes", nil, func(f *fixture) { f.noteOutcome("copy-a", endOf("a", rolelease.EndExpired, 2)) }, rolelease.EndExpired},
		{"it ends among many", new(stored("a")), func(f *fixture) {
			many(f)
			f.noteOutcome("copy-a", endOf("a", rolelease.EndRefused, 2))
			many(f)
		}, rolelease.EndRefused},
		{"it ends behind one that the leader cannot read", new(stored("a")), func(f *fixture) {
			spoiled := f.noteOutcome("other", stored("other"))
			f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
			f.spoils(outcomesIn, spoiled, spoiled)
		}, rolelease.EndConfirmed},
		{"somebody deletes it", new(endOf("a", rolelease.EndConfirmed, 2)), func(f *fixture) {
			f.store(outcomeSubjects+"copy-a", nats.Header{"KV-Operation": {"DEL"}}, nil)
		}, ""},
		{"its time is over", new(endOf("a", rolelease.EndConfirmed, 2)), func(f *fixture) {
			last := f.noteOutcome("other", stored("other"))
			if err := f.js.PurgeStream(outcomesIn, &nats.StreamPurgeRequest{Sequence: last}); err != nil {
				f.Fatal(err)
			}
		}, ""},
		{"it stays", new(endOf("a", rolelease.EndConfirmed, 2)), func(f *fixture) { f.noteOutcome("other", stored("other")) }, rolelease.EndConfirmed},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			f.copies(f.cut(mailAt, 7, 0), "a", "b")
			if row.before != nil {
				f.noteOutcome("copy-a", *row.before)
			}
			f.read()
			row.change(f)
			read := f.read()
			f.owes(read, "a", "b")
			said := ""
			if o := read.Messages[0].Outcome; o != nil {
				said = o.Ended
			}
			if said != row.want || read.Messages[1].Outcome != nil {
				t.Errorf("the outcomes are %+v and %+v, want the end %q and none", read.Messages[0].Outcome, read.Messages[1].Outcome, row.want)
			}
		})
	}
}

func TestAnEndCountsForTheStreamOfRoleMailThatStandsNow(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	elsewhere := endOf("x", rolelease.EndConfirmed, 2)
	elsewhere.Mailbox = "a stream that was deleted"
	f.noteOutcome("receipt", endOf("x", rolelease.EndConfirmed, 2))
	f.noteOutcome("refusal", endOf("x", rolelease.EndRefused, 2))
	f.noteOutcome("age", endOf("x", rolelease.EndExpired, 2))
	f.noteOutcome("waits", stored("x"))
	f.noteOutcome("elsewhere", elsewhere)
	f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
	f.store(outcomeSubjects+"spoiled", nil, []byte("an answer of the server"))
	all := f.names("receipt", "none", "refusal", "waits", "age", "elsewhere", "spoiled", "copy-a")
	for _, what := range []string{"the first reading", "the second one"} {
		f.ended(what, all, "receipt", "refusal", "age", "copy-a")
	}
}

// TestAnEndIsSeenThoughItsCopyIsGone has a receipt that comes while the mail is read: the service notes the end and deletes
// the copy then.
func TestAnEndIsSeenThoughItsCopyIsGone(t *testing.T) {
	for _, what := range []string{"in the first reading", "between two readings", "during a later reading"} {
		t.Run(what, func(t *testing.T) {
			f := start(t)
			f.copies(f.cut(mailAt, 7, 0), "a", "b")
			request := f.names("copy-a", "copy-b")
			ends := func() {
				f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
				if err := f.js.PurgeStream(number.Name(), &nats.StreamPurgeRequest{Subject: number.Prefix() + reviewer.Key() + ".copy-a"}); err != nil {
					t.Error(err)
				}
			}
			if what != "in the first reading" {
				f.ended("before the end", request)
			}
			if what == "between two readings" {
				ends()
			} else {
				f.before(func(m *nats.Msg) bool {
					return m.Subject == mailState+strings.TrimPrefix(number.Name(), "ENVOY_ROLE_MAILBOXES_")
				}, ends)
			}
			read := f.side.Read(t.Context(), request)
			if f.owes(read, "b"); !slices.Equal(read.Ended, []string{"copy-a"}) {
				t.Errorf("%q have ended, want copy-a: %s", read.Ended, read.Cause)
			}
		})
	}
}

func TestAReadingWithoutTheOutcomesIsNoReading(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	for what, request := range map[string]rolemove.ReadRequest{"the outcome of a message": f.ask(), "the outcome of a name": f.names("copy-x")} {
		f.side = f.newSide("dispatch-test")
		for _, when := range []string{"at first", "later"} {
			var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
				if strings.HasSuffix(message.Subject, ".KV_"+bus.RoleOutcomesBucket) {
					return nil, errors.New("no answer")
				}
				return ask(ctx, message)
			}
			f.fault.Store(&fault)
			ctx, cancel := context.WithTimeout(t.Context(), questionWait)
			if read := f.side.Read(ctx, request); read.State != rolemove.ReadUnknown || read.Messages != nil || read.Ended != nil {
				t.Errorf("%s, %s: the reading is %+v", what, when, read)
			}
			cancel()
			f.fault.Store(nil)
			f.ended(what+", with an answer", request)
		}
	}
}

// TestACopyIsAskedForByItsNameAndItsOwnID has a receipt for a copy. The name is in the copy, so the outcome alone does not show
// it once the copy is gone.
func TestACopyIsAskedForByItsNameAndItsOwnID(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a", "b")
	all := f.names(nameOf("a"), "copy-a", nameOf("b"), "copy-b")
	elsewhere := all
	elsewhere.Sent = []rolemove.Sent{{Role: rolelease.Role{Project: reviewer.Project, Name: "another"}, ID: nameOf("a")}}
	f.ended("before the receipt", all)
	f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
	f.ended("the end is noted", all, nameOf("a"), "copy-a")
	f.ended("the same name for another role", elsewhere)
	if err := f.js.PurgeStream(number.Name(), &nats.StreamPurgeRequest{Subject: number.Prefix() + reviewer.Key() + ".copy-a"}); err != nil {
		t.Fatal(err)
	}
	f.ended("the copy is gone", all, "copy-a")
}

// TestAMessageOfASenderHasItsOwnNameAlone has the header in a message that no mover wrote, and that lies under the id of a later
// attempt of its sender.
func TestAMessageOfASenderHasItsOwnNameAlone(t *testing.T) {
	f := start(t)
	f.cut(mailAt, 7, 0)
	sent := moved
	sent.Move = 0
	meta, err := rolerecord.Meta(sent)
	if err != nil {
		t.Fatal(err)
	}
	header := nats.Header{native.RoleMoveNameHeader: {nameOf("b")}}
	for key, value := range meta {
		header.Set(key, value)
	}
	f.store(number.Prefix()+reviewer.Key()+".copy-a", header, text("a"))
	f.noteOutcome("copy-a", endOf("a", rolelease.EndConfirmed, 2))
	if read := f.read(); len(read.Messages) != 1 || read.Messages[0].Name != "" {
		t.Errorf("the reading has %+v", read.Messages)
	}
	f.ended("by each name", f.names(nameOf("b"), nameOf("a"), "copy-a"), nameOf("a"), "copy-a")
}
