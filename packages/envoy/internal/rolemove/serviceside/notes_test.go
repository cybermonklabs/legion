package serviceside

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/roles"
)

func (f *fixture) notes() *Notes {
	f.Helper()
	notes, err := NewNotes(f.Context(), f.conn)
	if err != nil {
		f.Fatal(err)
	}
	ask := notes.request
	notes.request = func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if fault := f.fault.Load(); fault != nil {
			return (*fault)(ask, ctx, message)
		}
		return ask(ctx, message)
	}
	return notes
}

func smallGroup(number uint64) roles.Group {
	return roles.Group{Side: roles.GroupListener, Number: number, Roles: []string{reviewer.Key()}}
}

func (f *fixture) note(store int, g roles.Group) uint64 {
	f.Helper()
	value, err := roles.EncodeGroup(bus.RoleGroupSmall, g)
	if err != nil {
		f.Fatal(err)
	}
	return f.raw(store, nil, value)
}

func (f *fixture) raw(store int, header nats.Header, value []byte) uint64 {
	f.Helper()
	return f.store("$KV."+noteStores[store]+"."+bus.RoleGroupSmall, header, value)
}

func TestARecordIsJudgedAsTheServiceJudgesIt(t *testing.T) {
	later := []byte(`{"v":99}`)
	for _, row := range []struct {
		name   string
		write  func(f *fixture) uint64
		said   roles.GroupSaid
		number uint64
		read   uint64
	}{
		{"absent", func(*fixture) uint64 { return 0 }, roles.GroupAbsent, 0, 0},
		{"good", func(f *fixture) uint64 { f.note(0, smallGroup(1)); return f.note(0, smallGroup(2)) }, roles.GroupGood, 2, 2},
		{"good behind a spoiled value", func(f *fixture) uint64 { f.note(0, smallGroup(4)); return f.raw(0, nil, []byte("an answer")) }, roles.GroupGood, 4, 4},
		{"spoiled", func(f *fixture) uint64 { return f.raw(0, nil, []byte("an answer")) }, roles.GroupSpoiled, 0, 0},
		{"of a later release", func(f *fixture) uint64 { f.note(0, smallGroup(4)); return f.raw(0, nil, later) }, roles.GroupNewer, 0, 4},
		{"older than one before it", func(f *fixture) uint64 { f.note(0, smallGroup(4)); return f.note(0, smallGroup(3)) }, roles.GroupOlder, 3, 4},
		{"deleted", func(f *fixture) uint64 {
			f.note(0, smallGroup(4))
			return f.raw(0, nats.Header{"KV-Operation": {"DEL"}}, nil)
		}, roles.GroupSpoiled, 0, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := start(t)
			revision := row.write(f)
			read := f.notes().Read(t.Context())
			got := read.Small[0]
			if got.State != rolemove.ReadFound || got.Answer.Said != row.said || got.Revision != revision || got.At.IsZero() {
				t.Fatalf("the record is %+v, want the answer %d at %d", got, row.said, revision)
			}
			if got.Answer.Group.Number != row.number || got.Answer.Read.Number != row.read {
				t.Errorf("the record has the number %d and %d was read, want %d and %d", got.Answer.Group.Number, got.Answer.Read.Number, row.number, row.read)
			}
			if other := read.Small[1]; other.State != rolemove.ReadFound || other.Answer.Said != roles.GroupAbsent || other.Revision != 0 {
				t.Errorf("the other store says %+v", other)
			}
			if rest := read.Rest[0]; rest.State != rolemove.ReadFound || rest.Answer.Said != roles.GroupAbsent || rest.Revision != 0 {
				t.Errorf("the other group's record is %+v", rest)
			}
		})
	}
}

func TestARecordIsWrittenOverTheNamedValueAlone(t *testing.T) {
	f := start(t)
	notes := f.notes()
	write := rolemove.NoteWrite{Group: bus.RoleGroupSmall, Record: smallGroup(1)}
	first := f.done("the first record", notes.Write(t.Context(), write))
	f.refused("a second first record", notes.Write(t.Context(), write), "", "wrong last sequence")
	write.Revision, write.Record = first, smallGroup(2)
	second := f.done("the second record", notes.Write(t.Context(), write))
	f.refused("a write over a value that is gone", notes.Write(t.Context(), write), "", "wrong last sequence")
	rest := rolemove.NoteWrite{Group: bus.RoleGroupRest, Record: roles.Group{Side: roles.GroupService, Number: 1}}
	f.done("the other group's record", notes.Write(t.Context(), rest))

	read := notes.Read(t.Context())
	if got := read.Small[0]; got.Revision != second || !got.Answer.Group.Equal(smallGroup(2)) {
		t.Errorf("the record is %+v", got)
	}
	if got := read.Small[1]; got.Answer.Said != roles.GroupAbsent {
		t.Errorf("the write went into the other store too: %+v", got)
	}
	if got := read.Rest[0]; got.Answer.Group.Side != roles.GroupService {
		t.Errorf("the other group's record is %+v", got)
	}

	for what, change := range map[string]func(*rolemove.NoteWrite){
		"no such group": func(w *rolemove.NoteWrite) { w.Group = "other" }, "no such store": func(w *rolemove.NoteWrite) { w.Store = 2 },
		"no such store below": func(w *rolemove.NoteWrite) { w.Store = -1 }, "no number": func(w *rolemove.NoteWrite) { w.Record.Number = 0 },
	} {
		refused := rolemove.NoteWrite{Group: bus.RoleGroupSmall, Revision: second, Record: smallGroup(3)}
		change(&refused)
		f.refused(what, notes.Write(t.Context(), refused), "", "")
	}
	if got := notes.Read(t.Context()).Small[0]; got.Revision != second {
		t.Errorf("a refused write left the record %+v", got)
	}
}

func TestAStoreOfRecordsThatIsNotThereIsMissing(t *testing.T) {
	f := start(t)
	f.note(1, smallGroup(5))
	if err := f.js.DeleteKeyValue(bus.RoleGroupsBucket); err != nil {
		t.Fatal(err)
	}
	read := f.notes().Read(t.Context())
	for _, got := range []rolemove.NoteRead{read.Small[0], read.Rest[0]} {
		if got.State != rolemove.ReadMissing || got.Answer.Said != roles.GroupUnread || got.Cause == "" {
			t.Errorf("a store that is not there says %+v", got)
		}
	}
	if got := read.Small[1]; got.State != rolemove.ReadFound || got.Answer.Group.Number != 5 {
		t.Errorf("the store that is there says %+v", got)
	}
}

// TestAFormerLeadersRecordIsNotTaken has a leader that has not heard of a record that the mover wrote.
func TestAFormerLeadersRecordIsNotTaken(t *testing.T) {
	f := start(t)
	notes := f.notes()
	f.done("the record", notes.Write(t.Context(), rolemove.NoteWrite{Group: bus.RoleGroupSmall, Record: smallGroup(1)}))
	var former atomic.Bool
	former.Store(true)
	var fault leaderFault = func(ask atleader.Request, ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if former.Load() && strings.Contains(message.Subject, "MSG.GET") {
			return noMessageFound(), nil
		}
		answer, err := ask(ctx, message)
		if err != nil || !former.Load() || !strings.Contains(message.Subject, "STREAM.INFO") {
			return answer, err
		}
		var said map[string]any
		if err := json.Unmarshal(answer.Data, &said); err != nil {
			return nil, err
		}
		said["state"], said["total"] = map[string]any{"messages": 0, "last_seq": 0}, 0
		answer.Data, err = json.Marshal(said)
		return answer, err
	}
	f.fault.Store(&fault)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	read := notes.Read(ctx)
	if got := read.Small[0]; got.State != rolemove.ReadUnknown || got.Answer.Said != roles.GroupUnread || got.Revision != 0 || !strings.Contains(got.Cause, "confirmed before") {
		t.Errorf("a former leader's answer counts: %+v", got)
	}
	if got := read.Small[1]; got.State != rolemove.ReadFound {
		t.Errorf("the other store says %+v", got)
	}
	former.Store(false)
	if got := notes.Read(t.Context()).Small[0]; got.Answer.Said != roles.GroupGood {
		t.Errorf("the leader's answer is %+v", got)
	}
}

func TestARecordThatNobodyCanReadIsUnread(t *testing.T) {
	f := start(t)
	f.note(0, smallGroup(1))
	f.hides("$KV." + bus.RoleGroupsBucket + "." + bus.RoleGroupSmall)
	read := f.notes().Read(t.Context())
	if got := read.Small[0]; got.State != rolemove.ReadUnknown || got.Answer.Said != roles.GroupUnread || !strings.Contains(got.Cause, "cannot read it") {
		t.Errorf("a record that nobody can read says %+v", got)
	}
	if got := read.Rest[0]; got.State != rolemove.ReadFound || got.Answer.Said != roles.GroupAbsent {
		t.Errorf("the other record says %+v", got)
	}
}

func TestASilentStoreOfRecordsHoldsTheOtherUpForAMomentAlone(t *testing.T) {
	const silent = time.Hour
	for name, row := range map[string]struct {
		answersAfter [2]time.Duration
		found        [2]bool
		atMost       time.Duration
	}{
		"the first store is silent":     {[2]time.Duration{silent, 0}, [2]bool{false, true}, slowerStore},
		"the second store is silent":    {[2]time.Duration{0, silent}, [2]bool{true, false}, slowerStore},
		"both stores are slow alike":    {[2]time.Duration{200 * time.Millisecond, 200 * time.Millisecond}, [2]bool{true, true}, time.Second},
		"neither of them says anything": {[2]time.Duration{silent, silent}, [2]bool{false, false}, atleader.AnswerLimit + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				notes := &Notes{request: func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
					store := 0
					if strings.HasSuffix(message.Subject, ".KV_"+noteStores[1]) {
						store = 1
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(row.answersAfter[store]):
					}
					if strings.HasPrefix(message.Subject, "$JS.API.STREAM.MSG.GET.") {
						return noMessageFound(), nil
					}
					return &nats.Msg{Data: []byte(`{"state":{}}`)}, nil
				}}
				began := time.Now()
				read := notes.Read(t.Context())
				if lasted := time.Since(began); lasted > row.atMost {
					t.Errorf("the reading lasted %s, want at most %s", lasted, row.atMost)
				}
				for store, got := range read.Small {
					if found := got.State == rolemove.ReadFound; found != row.found[store] || found == (got.Cause != "") {
						t.Errorf("the store %d says %+v", store+1, got)
					}
				}
			})
		})
	}
}
