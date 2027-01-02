package roleservice_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/sessiontiming"
)

const (
	nobody     = "nobody"
	fromDaemon = "from a daemon"
	deleteKey  = "delete the key"
	writeKey   = "write the key"
	decideEnd  = "decide the end"

	mailbox = "mailbox"
)

var architect = rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}

type step struct {
	Action string
	Now    world
	Acts   []act
	Said   string
	Picks  struct {
		S, M               string
		Holder             int
		Hard, Silent, Over bool
		A                  act
	}
}

type world struct {
	Lease struct {
		Kind, Holder string
		Epoch        int64
		HandedBack   bool
	}
	Key struct {
		Session string
		Epoch   int64
		Mark    uint64
	}
	Mail      byName[message]
	Suspended byName[struct {
		Mark       uint64
		Runs, Kept bool
	}]
	Epochs []int64
}

type message struct {
	Copy            bool
	Stored, EndOf   int64
	Outcome, End    string
	ReadBy, AnewFor string
	ReadAt          int64
	Readers         []string
}

type act struct {
	Of     string
	Number int64
	Mark   uint64
	Todo   []string
	End    string
	By     string
	At     int64
}

type byName[T any] map[string]T

func (m *byName[T]) UnmarshalJSON(raw []byte) error {
	var entries []struct {
		Key   string
		Value T
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	*m = make(byName[T], len(entries))
	for _, e := range entries {
		(*m)[e.Key] = e.Value
	}
	return nil
}

func decode(t *testing.T, state modelreplay.State) step {
	t.Helper()
	picks := map[string]any{}
	for name, value := range state.NondetPicks {
		if pick, ok := value.(modelreplay.Variant); ok && pick.Tag == "Some" {
			picks[name] = pick.Value
		}
	}
	vars := map[string]any{"action": state.Action, "picks": picks}
	for name, value := range state.Vars {
		vars[name[strings.LastIndex(name, ":")+1:]] = value
	}
	raw, err := json.Marshal(vars)
	if err != nil {
		t.Fatal(err)
	}
	var s step
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("state %d: %v", state.Index, err)
	}
	return s
}

func (s step) begun(was step, of string) act {
	var found act
	for _, a := range s.Acts {
		if a.Of != of {
			continue
		}
		found = a
		if !slices.ContainsFunc(was.Acts, func(b act) bool { return reflect.DeepEqual(a, b) }) {
			return a
		}
	}
	return found
}

func (s step) deletedTheKey(was step) bool {
	return was.Now.Key.Session != nobody && s.Now.Key.Session == nobody
}

func at(epoch int64) time.Time { return time.Unix(1_800_000_000+epoch, 0) }

func micros(epoch int64) uint64 {
	if epoch == 0 {
		return 0
	}
	return uint64(at(epoch).UnixMicro())
}

func (w world) facts(silent, over bool) rolelease.Facts {
	now := at(1)
	if n := len(w.Epochs); n > 0 {
		now = at(w.Epochs[n-1] + 1)
	}
	ended := now.Add(-time.Second)
	if over {
		ended = now.Add(-sessiontiming.LiveWindow)
	}
	f := rolelease.Facts{
		Now: now, Lease: rolelease.Lease{Role: architect, Epoch: micros(w.Lease.Epoch)},
		Mark:     rolelease.Mark{Stands: rolelease.No, EndedAt: ended},
		Presence: rolelease.Presence{Read: true, Seen: now, Since: now.Add(-24 * time.Hour)},
	}
	if silent {
		f.Presence.Seen = now.Add(-sessiontiming.LiveWindow - time.Second)
	}
	switch w.Lease.Kind {
	case "gap":
		f.Lease.GapAt = now.Add(-time.Second)
	case "released":
		f.Lease.ReleasedAt = now.Add(-time.Second)
	case "held":
		by := caller(w.Lease.Holder)
		f.Lease.Holder = &rolelease.Holder{
			Session: by.Session, Process: by.Session, Principal: by.Principal, Context: by.Context, Sees: sight, ClaimedAt: at(w.Lease.Epoch),
		}
		if w.Lease.HandedBack {
			f.Lease.Holder.HandedBackAt = ended
		}
	}
	if s := w.Key.Session; s != nobody {
		f.Key = &rolelease.SuspendedRole{
			Role: architect, Session: s, Process: s, Principal: caller(s).Principal, Epoch: micros(w.Key.Epoch), Sees: sight, Mark: markID(w.Key.Mark),
		}
	}
	if named := f.Named(); named != nil && w.Suspended[named.Session].Mark != 0 {
		f.Mark = standing(w.Suspended[named.Session].Mark)
	}
	return f
}

var sight = rolelease.Visibility{Known: true, Projects: []string{architect.Project}}

func standing(mark uint64) rolelease.Mark {
	return rolelease.Mark{Stands: rolelease.Yes, ID: markID(mark)}
}

func markID(mark uint64) string { return fmt.Sprintf("mark-%d", mark) }

func private(string) rolelease.Answer { return rolelease.No }

func caller(session string) rolelease.Caller {
	return rolelease.Caller{
		Kind: rolelease.CallerSession, Principal: "ann", Session: session, Context: "context-of-" + session, Projects: sight.Projects,
	}
}

func sending(f rolelease.Facts, message string) rolelease.SendInput {
	by := caller("sender")
	if message == fromDaemon {
		by = rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "daemon", Projects: sight.Projects}
	}
	return rolelease.SendInput{
		Facts: f, By: by, Mode: rolelease.ModeOrdinary, KnowsStored: true, Mailbox: mailbox, Public: private,
		Copy: rolelease.CopyRecord{
			Mentions: rolelease.Mentions{Projects: sight.Projects, Placed: true}, From: rolelease.Sender{Kind: by.Kind, Principal: by.Principal, Session: by.Session},
		},
	}
}

func recorded(x message) *rolelease.Outcome {
	if x.Outcome == "none" {
		return nil
	}
	o := &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: mailbox}
	if x.Outcome == "refused" {
		o.Answer = rolelease.SendAnswer{Result: rolelease.SendRefused, Reason: rolelease.SendUnclaimed}
	}
	if x.End != "none" {
		o.Ended, o.Sequence, o.EndedAt = x.End, uint64(x.EndOf), endedAt
	}
	if x.End == rolelease.EndConfirmed && x.ReadBy != nobody {
		o.ConfirmedEpoch, o.ConfirmedBy = micros(x.ReadAt), x.ReadBy
	}
	return o
}

// first is the outcome of the first copy of a message whose copy the model replaced by a new one. It names
// the new copy and the sessions whose receipts confirmed the copies before it. The model keeps no more of it,
// so its answer is stored.
func first(x message) *rolelease.Outcome {
	if len(x.Readers) == 0 {
		return nil
	}
	return &rolelease.Outcome{
		Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: mailbox, Ended: rolelease.EndConfirmed,
		Sequence: 1, EndedAt: endedAt, ConfirmedEpoch: micros(1), ConfirmedBy: x.Readers[0],
		Renewed: micros(1), ReadBefore: slices.Clone(x.Readers),
	}
}

var endedAt = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
