//go:build natslive

package records_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/records"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func (r *rig) compared(recordsID string, open ...string) {
	r.t.Helper()
	at, _, err := r.store.ReadDuty(r.ctx, stores.DutyLists)
	if err != nil {
		r.t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: r.logID, RecordsID: recordsID, LogLast: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	duty := stores.Duty{Holder: strings.Repeat("0a", 16), Since: 1, DoneFor: done, Open: open}
	if written, err := r.store.WriteDuty(r.ctx, 5*time.Second, at, duty, false); err != nil || written.WriteError != nil {
		r.t.Fatalf("the comparison of the lists: %v %v", err, written.WriteError)
	}
}

func (r *rig) handled(session, mailboxID string, own, others uint64) {
	r.t.Helper()
	at, _, err := r.store.ReadSession(r.ctx, session)
	if err != nil {
		r.t.Fatal(err)
	}
	place, err := json.Marshal(stores.CopyPosition{Seq: others, LogSeq: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	record := stores.Session{MailboxID: mailboxID, LogID: r.logID, RecordsID: "earlier", FanoutID: "fanout", Place: stores.CopyPosition{Seq: own, LogSeq: 1}, OthersPlace: place}
	if written, err := r.store.WriteSession(r.ctx, 5*time.Second, at, record, false); err != nil || written.WriteError != nil {
		r.t.Fatalf("the record of %s: %v %v", session, err, written.WriteError)
	}
}

func TestLiveASessionsRecordSaysItsNewestEntryAndWhatIsHandled(t *testing.T) {
	r, name := newRig(t), named(3, true)
	listed, bare, open, restored, unread := name(), name(), name(), name(), name()
	r.list(listed)
	newest := r.list(listed)
	r.record(listed)
	now := look.Identity{Stream: "mailboxes", Loss: "now"}
	sessions := records.NewSessions(func() (*stores.Store, error) { return r.store, nil }, look.Ancestry{Now: now, LossBefore: "before", LossThrough: 40})
	recorded := func(session string) string {
		t.Helper()
		got, err := sessions.Recorded(r.ctx, session)
		switch {
		case errors.Is(err, records.ErrNotCompared):
			return "not compared"
		case err != nil:
			return "unreadable"
		case got.Newest == nil:
			return fmt.Sprintf("no entry, %d and %d", got.Place, got.OthersPlace)
		}
		return fmt.Sprintf("entry %d of %s, %d and %d", got.Newest.Seq, got.Newest.Session, got.Place, got.OthersPlace)
	}
	want := func(what, session, want string) {
		t.Helper()
		if got := recorded(session); got != want {
			t.Errorf("%s: the records say %q, want %q", what, got, want)
		}
	}
	entry := fmt.Sprintf("entry %d of %s, ", newest, listed)

	want("no record before any comparison", bare, "not compared")
	r.compared("earlier")
	want("no record since the records came back", bare, "not compared")
	at, held, err := r.store.ReadListCopy(r.ctx, listed)
	if err != nil {
		t.Fatal(err)
	}
	r.compared(at.StoreID, open)
	want("no record after the comparison", bare, "no entry, 0 and 0")
	want("no record of a list that could not be compared", open, "not compared")

	want("a session that has handled nothing", listed, entry+"0 and 0")
	r.handled(listed, now.String(), 50, 60)
	want("places under the present mailboxes", listed, entry+"50 and 60")
	r.handled(listed, "mailboxes.before", 30, 60)
	want("places from before the mailboxes lost their end", listed, entry+"30 and 40")
	r.handled(listed, "others.before", 30, 60)
	want("places in mailboxes that nobody knows", listed, entry+"0 and 0")

	again, _, err := r.store.ReadListCopy(r.ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	held.RecordsID = "earlier"
	if written, err := r.store.WriteListCopy(r.ctx, 5*time.Second, again, held, false); err != nil || written.WriteError != nil {
		t.Fatal(err, written.WriteError)
	}
	want("an entry from before the records came back", restored, "not compared")
	if _, err := r.js.Publish(fmt.Sprintf("$KV.%s.list.%s", topology.SessionRecordsBucket, unread), []byte("no form")); err != nil {
		t.Fatal(err)
	}
	want("a record without its form", unread, "unreadable")
}

func TestLiveASessionWithoutAListIsLookedForInTheIndexTwice(t *testing.T) {
	t.Parallel()
	r, name := newRig(t), named(3, true)
	duty, _, err := r.store.ReadDuty(r.ctx, stores.DutyLists)
	if err != nil {
		t.Fatal(err)
	}
	r.compared(duty.StoreID)
	asked := make(chan *nats.Msg, 64)
	if _, err := r.conn.ChanSubscribe("$JS.API.STREAM.INFO.KV_"+topology.SessionRecordsBucket, asked); err != nil {
		t.Fatal(err)
	}
	if got, err := records.NewSessions(r.cfg.Records, look.Ancestry{}).Recorded(r.ctx, name()); err != nil || got.Newest != nil {
		t.Fatalf("a session without a list: %+v %v", got, err)
	}
	if err := r.conn.FlushWithContext(r.ctx); err != nil {
		t.Fatal(err)
	}
	var looks int
	for range len(asked) {
		if strings.Contains(string((<-asked).Data), "subjects_filter") {
			looks++
		}
	}
	if looks != 2 {
		t.Errorf("fan-out asked the index of the session records %d times, want 2: its second look goes by no earlier answer", looks)
	}
}
