package serviceside

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/rolelease"
)

// answersTo has a server that answers a request on subject with body, and does not carry it out.
func (f *fixture) answersTo(subject, body string) {
	before := f.fault.Load()
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if message.Subject == subject {
			return &nats.Msg{Data: []byte(body)}, nil
		}
		if before != nil {
			return (*before)(ask, ctx, message)
		}
		return ask(ctx, message)
	}
	f.fault.Store(&fault)
}

func TestTheHolderHearsOfACopyWhoseOutcomeIsGone(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	gone := f.unreadable("a")
	f.done("the end", f.side.EndUnread(t.Context(), gone))
	if letters := f.letters("notifications.agent.ses_holder"); len(letters) != 1 || f.logged() != 1 {
		t.Errorf("the holder reads %+v, and the log has %d letters", letters, f.logged())
	}
	if read := f.read(); len(read.Unreadable) != 1 || !read.Unreadable[0].Ended {
		t.Errorf("the copy is not ended: %+v", read.Unreadable)
	}
}

func TestAnEndThatWasToldAndNotWrittenIsToldOnce(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	f.noteOutcome("copy-a", stored("a"))
	gone := f.unreadable("a")
	hides := f.fault.Load()
	f.answersTo(outcomeSubjects+"copy-a", `{"error":{"code":503,"err_code":10077,"description":"the store is full"}}`)
	f.refused("an end that no store takes", f.side.EndUnread(t.Context(), gone), "", "the store is full")
	if read := f.read(); read.Unreadable[0].Ended || f.logged() != 2 {
		t.Fatalf("after the refusal the copy is %+v, and the log has %d letters", read.Unreadable, f.logged())
	}
	f.fault.Store(hides)
	f.done("the end again", f.side.EndUnread(t.Context(), gone))
	if read := f.read(); !read.Unreadable[0].Ended || f.logged() != 2 {
		t.Errorf("after the repeat the copy is %+v, and the log has %d letters", read.Unreadable, f.logged())
	}
}

func TestAnEndNeedsAnOutcomeThatCanBeRead(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	f.noteOutcome("copy-a", stored("a"))
	gone := f.unreadable("a")
	hides := *f.fault.Load()
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if strings.HasPrefix(message.Subject, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleOutcomesBucket) {
			return noMessageFound(), nil
		}
		return hides(ask, ctx, message)
	}
	f.fault.Store(&fault)
	f.refused("an end over an outcome that nobody can read", f.side.EndUnread(t.Context(), gone), "", "lists the outcome")
	if told := f.logged(); told != 0 {
		t.Errorf("%d people are told of an end that is not written", told)
	}
}

func TestOnlyACopyOfRoleMailCanEndUnread(t *testing.T) {
	f := start(t)
	f.lease(leaseFor("ses_holder"))
	gone := f.unreadable("a")
	for what, change := range map[string]func(*rolemove.Unreadable){
		"a lease": func(u *rolemove.Unreadable) { u.Store = leasesAt }, "no stream": func(u *rolemove.Unreadable) { u.Store.Number = 200 },
		"no stored id": func(u *rolemove.Unreadable) { u.StoredID = "" }, "no number": func(u *rolemove.Unreadable) { u.Sequence = 0 },
	} {
		other := gone
		change(&other)
		f.refused("the end of "+what, f.side.EndUnread(t.Context(), other), rolemove.FailureWrongSide, "")
	}
	other := gone
	other.Subject += "x"
	f.refused("the end of a copy that is gone", f.side.EndUnread(t.Context(), other), "", "no copy")
	if told := f.logged(); told != 0 {
		t.Errorf("%d people are told", told)
	}
}

func TestACopyThatTheServerCannotDeleteIsNotCalledDeleted(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a")
	f.answersTo("$JS.API.STREAM.PURGE."+number.Name(), `{"success":true,"purged":0}`)
	gone := rolemove.MailDelete{Store: mailAt, Subject: number.Prefix() + reviewer.Key() + ".copy-a"}
	f.refused("a deletion that took nothing", f.side.Delete(t.Context(), gone), "", "cannot delete it")
}

func TestABusyCutoffIsNamed(t *testing.T) {
	f := start(t)
	cutoff := f.cut(mailAt, 7, 0)
	m := copyOf("a")
	f.answersTo(number.Prefix()+reviewer.Key()+"."+m.StoredID, fmt.Sprintf(`{"error":{"code":400,"err_code":%d,"description":"wrong last sequence"}}`, nats.JSErrCodeStreamWrongLastSequenceConstant))
	f.refused("a copy behind another write", f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: m}), rolemove.FailureCutoffBusy, "")
	f.answersTo(number.Prefix()+reviewer.Key()+"."+m.StoredID, `{}`)
	if wrote := f.side.WriteCopy(t.Context(), rolemove.CopyWrite{Cutoff: cutoff, Message: m}); wrote.State != rolemove.WriteUnknown {
		t.Errorf("an answer that says nothing is %+v", wrote)
	}
}

func TestAMessageWithASpoiledOutcomeGoesAlong(t *testing.T) {
	f := start(t)
	f.copies(f.cut(mailAt, 7, 0), "a", "b")
	f.store(outcomeSubjects+"copy-a", nil, []byte("an answer of the server"))
	f.noteOutcome("copy-b", stored("b"))
	read := f.read()
	f.owes(read, "a", "b")
	if a, b := read.Messages[0].Outcome, read.Messages[1].Outcome; a != nil || b == nil || b.Answer.Result != rolelease.SendStored {
		t.Errorf("the outcomes are %+v and %+v", a, b)
	}
}
