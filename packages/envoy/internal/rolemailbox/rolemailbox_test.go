package rolemailbox_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	inbox  rolemailbox.Name = "notifications.envoy.mailbox.role.ACME.one"
	other  rolemailbox.Name = "notifications.envoy.mailbox.role.ACME.onetwo"
	broken rolemailbox.Name = "notifications.envoy.mailbox.role.ACME.three"
	maxAge                  = 72 * time.Hour
)

var errOwner = errors.New("the owner's own error")

type fixture struct {
	*rolemailbox.Box
	store *rolemailboxtest.Store
	now   time.Time
	ended []rolemailbox.End
}

func newFixture() *fixture {
	f := &fixture{now: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	f.store = rolemailboxtest.NewStore(clock, 1<<20)
	f.Box = &rolemailbox.Box{
		Store: f.store, Now: clock, MaxAge: maxAge, PageBytes: 1 << 20,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
		Note: func(c rolemailbox.Copy) (string, error) {
			if string(c.Body) == "no note" {
				return "", errOwner
			}
			return c.Meta["record"], nil
		},
		Ended: func(e rolemailbox.End) { f.ended = append(f.ended, e) },
	}
	return f
}

func (f *fixture) put(t *testing.T, to rolemailbox.Name, id rolemailbox.ID, body string) rolemailbox.Ref {
	t.Helper()
	if there, err := f.Put(t.Context(), to, id, map[string]string{"record": string(id)}, []byte(body), rolemailbox.Cutoff{}); err != nil || there != nil {
		t.Fatalf("put %s: %+v, %v", id, there, err)
	}
	c, err := f.store.Read(t.Context(), string(to)+"."+string(id))
	if err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return c.Ref
}

func (f *fixture) breakCopy(of rolemailbox.Name, id rolemailbox.ID) {
	f.store.Break(string(of)+"."+string(id), true)
}

func (f *fixture) ids(t *testing.T) string {
	t.Helper()
	subjects, err := f.store.Subjects(t.Context(), inbox)
	if err != nil {
		t.Fatal(err)
	}
	for i, subject := range subjects {
		subjects[i] = strings.TrimPrefix(subject, string(inbox)+".")
	}
	return strings.Join(subjects, " ")
}

type owner struct {
	act     error
	see     map[rolemailbox.ID]rolemailbox.Answer
	fails   map[string]error
	still   func(rolemailbox.ID) bool
	log     []string
	decided map[rolemailbox.ID]rolemailbox.End
}

func (o *owner) MayAct(context.Context) error { return o.act }

func (o *owner) MaySee(_ context.Context, c rolemailbox.Copy) rolemailbox.Answer {
	if answer, ok := o.see[c.ID]; ok {
		return answer
	}
	return rolemailbox.Yes
}

func (o *owner) Decide(_ context.Context, c rolemailbox.Copy, e rolemailbox.End) (rolemailbox.End, error) {
	if err := o.fails["decide "+string(c.ID)]; err != nil {
		return rolemailbox.End{}, err
	}
	if stands, ok := o.decided[c.ID]; ok {
		if stands.Sequence > c.Sequence {
			return rolemailbox.End{}, rolemailbox.ErrGone
		}
		return stands, nil
	}
	if o.decided == nil {
		o.decided = map[rolemailbox.ID]rolemailbox.End{}
	}
	e.Sequence = c.Sequence
	o.decided[c.ID] = e
	return e, nil
}

func (o *owner) Stands(_ context.Context, c rolemailbox.Ref) (rolemailbox.End, bool, error) {
	if err := o.fails["stands "+string(c.ID)]; err != nil {
		return rolemailbox.End{}, false, err
	}
	stands, ok := o.decided[c.ID]
	return stands, ok && stands.Sequence <= c.Sequence, nil
}

func (o *owner) Tell(_ context.Context, c rolemailbox.Copy, e rolemailbox.End) error {
	if e.Expired {
		return o.note("told expired", c)
	}
	return o.note("told "+e.Reason, c)
}

func (o *owner) NoteGap(_ context.Context, c rolemailbox.Copy, _ rolemailbox.End) error {
	return o.note("gap", c)
}

func (o *owner) note(what string, c rolemailbox.Copy) error {
	if !o.still(c.ID) {
		what = "too late: " + what
	}
	o.log = append(o.log, what+" "+string(c.ID))
	return o.fails[what+" "+string(c.ID)]
}

func numbered(from, to int) string {
	ids := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		ids = append(ids, fmt.Sprintf("%03d", i))
	}
	return strings.Join(ids, " ")
}

func TestPage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		put          string
		see          map[rolemailbox.ID]rolemailbox.Answer
		bytes        int
		after, limit uint64
		ids          string
		next         uint64
		more         bool
		err          error
	}{
		{name: "an empty mailbox gives back the place that was asked for", after: 7, next: 7},
		{name: "exactly a hundred is the end", put: numbered(1, 100), ids: numbered(1, 100), next: 100},
		{name: "a hidden copy is passed over and takes no bytes", put: "aa bb cc dd", bytes: 4,
			see: map[rolemailbox.ID]rolemailbox.Answer{"bb": rolemailbox.No, "dd": rolemailbox.No}, ids: "aa cc", next: 4},
		{name: "a copy that nobody can judge ends the page, with more to read", put: numbered(1, 3),
			see: map[rolemailbox.ID]rolemailbox.Answer{"002": rolemailbox.Unknown}, ids: "001", next: 1, more: true},
		{name: "one behind a hidden copy ends it too", put: "aa bb cc",
			see: map[rolemailbox.ID]rolemailbox.Answer{"aa": rolemailbox.No, "bb": rolemailbox.Unknown}, next: 1, more: true},
		{name: "the next copy is one that nobody can judge", put: "aa bb cc", after: 1,
			see: map[rolemailbox.ID]rolemailbox.Answer{"bb": rolemailbox.Unknown}, err: rolemailbox.ErrTryAgain},
		{name: "the bytes of a page", put: "aa bb cc", bytes: 4, ids: "aa bb", next: 2, more: true},
		{name: "a limit", put: "aa bb cc", limit: 2, ids: "aa bb", next: 2, more: true},
		{name: "a limit counts a hidden copy, which leaves the page empty", put: "aa bb", limit: 1,
			see: map[rolemailbox.ID]rolemailbox.Answer{"aa": rolemailbox.No}, next: 1, more: true},
		{name: "a limit above the most copies", put: numbered(1, 101), limit: 200, ids: numbered(1, 100), next: 100, more: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture()
			for _, id := range strings.Fields(row.put) {
				f.put(t, inbox, rolemailbox.ID(id), id)
			}
			if row.bytes > 0 {
				f.PageBytes = row.bytes
			}
			page, err := f.Page(t.Context(), inbox, &owner{see: row.see}, &owner{}, row.after, row.limit)
			var ids []string
			for _, c := range page.Copies {
				ids = append(ids, string(c.Body))
			}
			if got := strings.Join(ids, " "); !errors.Is(err, row.err) || got != row.ids || page.Next != row.next || page.More != row.more {
				t.Errorf("read %q, next %d, more %t, %v\nwant %q, next %d, more %t, %v", got, page.Next, page.More, err, row.ids, row.next, row.more, row.err)
			}
		})
	}
	f := newFixture()
	f.put(t, inbox, "a", "x")
	if page, err := f.Page(t.Context(), inbox, &owner{act: errOwner}, &owner{}, 0, 0); err != errOwner || page.Copies != nil {
		t.Errorf("a reader that may not act got %+v, %v", page, err)
	}
}

func TestEndings(t *testing.T) {
	t.Parallel()
	const told = "told no form for it a"
	see := func(answer rolemailbox.Answer) func(*fixture, *owner, *rolemailbox.Ref) {
		return func(_ *fixture, o *owner, _ *rolemailbox.Ref) {
			o.see = map[rolemailbox.ID]rolemailbox.Answer{"a": answer}
		}
	}
	for _, row := range []struct {
		name   string
		change func(f *fixture, o *owner, ref *rolemailbox.Ref)
		err    error
		left   string
		log    string
	}{
		{"a copy ends", see(rolemailbox.Yes), nil, "b", told},
		{"a copy that is gone", func(_ *fixture, _ *owner, ref *rolemailbox.Ref) { ref.ID = "c" }, nil, "a b", ""},
		{"another sequence is another copy", func(_ *fixture, _ *owner, ref *rolemailbox.Ref) { ref.Sequence++ }, nil, "a b", ""},
		{"a hidden copy stays", see(rolemailbox.No), nil, "a b", ""},
		{"a copy that nobody can judge stays", see(rolemailbox.Unknown), rolemailbox.ErrTryAgain, "a b", ""},
		{"a copy that cannot be read stays", func(f *fixture, _ *owner, _ *rolemailbox.Ref) { f.breakCopy(inbox, "a") }, rolemailbox.ErrUnreadable, "a b", ""},
		{"an id that names many", func(_ *fixture, _ *owner, ref *rolemailbox.Ref) { ref.ID = "*" }, rolemailbox.ErrInvalid, "a b", ""},
		{"a reader that may not act", func(_ *fixture, o *owner, _ *rolemailbox.Ref) { o.act = errOwner }, errOwner, "a b", ""},
		{"a sender that cannot be told", func(_ *fixture, o *owner, _ *rolemailbox.Ref) { o.fails = map[string]error{told: errOwner} }, rolemailbox.ErrTryAgain, "a b", told},
	} {
		f := newFixture()
		ref := f.put(t, inbox, "a", "x")
		f.put(t, inbox, "b", "x")
		o := &owner{still: func(rolemailbox.ID) bool { return f.ids(t) == "a b" }}
		row.change(f, o, &ref)
		ended, err := f.Refuse(t.Context(), inbox, o, o, ref, "no form for it")
		if left := f.ids(t); ended != (left == "b") || !errors.Is(err, row.err) || left != row.left {
			t.Errorf("%s: ended %t, %v, with %q left; want %v and %q", row.name, ended, err, left, row.err, row.left)
		}
		if log := strings.Join(o.log, ", "); log != row.log {
			t.Errorf("%s: the owner heard %q, want %q", row.name, log, row.log)
		}
	}
	f := newFixture()
	ref := f.put(t, inbox, "a", "x")
	if ended, err := f.Confirm(t.Context(), inbox, &owner{}, &owner{}, ref); !ended || err != nil || f.ids(t) != "" {
		t.Errorf("a receipt: %t, %v, with %q left", ended, err, f.ids(t))
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for _, id := range []rolemailbox.ID{"broken", "gapless", "old", "unknown", "untold"} {
		f.put(t, inbox, id, "x")
	}
	f.now = f.now.Add(time.Nanosecond)
	f.put(t, inbox, "young", "x")
	f.breakCopy(inbox, "broken")
	f.now = f.now.Add(maxAge - time.Nanosecond)

	o := &owner{fails: map[string]error{
		"told expired untold": errOwner, "gap gapless": errOwner,
		"told expired unknown": fmt.Errorf("the owner's record: %w", rolemailbox.ErrUnreadable),
	}}
	o.still = func(id rolemailbox.ID) bool { return slices.Contains(strings.Fields(f.ids(t)), string(id)) }
	unreadable, err := f.Expire(t.Context(), inbox, o)
	if len(f.ended) != 1 || !f.ended[0].Expired || unreadable != 2 || !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("ended %+v, unreadable %d, %v; want one copy by its age", f.ended, unreadable, err)
	}
	if left := f.ids(t); left != "broken gapless unknown untold young" {
		t.Errorf("%q is left", left)
	}
	want := []string{"told expired gapless", "gap gapless", "told expired old", "gap old", "told expired unknown", "told expired untold"}
	if !slices.Equal(o.log, want) {
		t.Errorf("the owner heard %q\nwant %q", o.log, want)
	}
	f.store.StopLeader(true)
	if _, err := f.Expire(t.Context(), inbox, o); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("without a leader: %v", err)
	}
}

func TestTheFirstEndOfACopyStandsAndAPageHidesACopyItsAgeMayEnd(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.Skew = time.Second
	taken := f.put(t, inbox, "taken", "x")
	old := f.put(t, inbox, "old", "x")
	reader := &owner{}
	o := &owner{decided: map[rolemailbox.ID]rolemailbox.End{
		"taken": {Confirmed: true, Sequence: taken.Sequence}, "old": {Expired: true, Sequence: old.Sequence},
	}}
	o.still = func(id rolemailbox.ID) bool { return slices.Contains(strings.Fields(f.ids(t)), string(id)) }

	f.now = f.now.Add(maxAge - 2*f.Skew - time.Nanosecond)
	if page, err := f.Page(t.Context(), inbox, reader, reader, 0, 0); err != nil || len(page.Copies) != 2 {
		t.Errorf("before another clock may end them, a page gives %d copies, %v", len(page.Copies), err)
	}
	if page, err := f.Page(t.Context(), inbox, reader, o, 0, 0); err != nil || len(page.Copies) != 0 || page.Next != old.Sequence {
		t.Errorf("a page gives %d copies whose ends stand, up to %d, %v", len(page.Copies), page.Next, err)
	}
	f.now = f.now.Add(time.Nanosecond)
	if page, err := f.Page(t.Context(), inbox, reader, reader, 0, 0); err != nil || len(page.Copies) != 0 || page.Next != old.Sequence {
		t.Errorf("once another clock may end them, a page gives %d copies up to %d, %v", len(page.Copies), page.Next, err)
	}

	if ended, err := f.Confirm(t.Context(), inbox, o, o, old); ended || err != nil {
		t.Errorf("a receipt of a copy whose age ended it first: %t, %v", ended, err)
	}
	f.now = f.now.Add(2 * f.Skew)
	if unreadable, err := f.Expire(t.Context(), inbox, o); unreadable != 0 || err != nil {
		t.Errorf("the age of a copy whose receipt ended it first: unreadable %d, %v", unreadable, err)
	}
	if left := f.ids(t); left != "" {
		t.Errorf("%q is left", left)
	}
	if want := []string{"told expired old", "gap old"}; !slices.Equal(o.log, want) {
		t.Errorf("the owner heard %q\nwant %q", o.log, want)
	}
	if len(f.ended) != 2 || !f.ended[0].Expired || !f.ended[1].Confirmed {
		t.Errorf("the box heard the ends %+v, want the age of old and the receipt of taken, each once", f.ended)
	}
}

func TestFinishEndsEndsNothingForItsAge(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	o := &owner{decided: map[rolemailbox.ID]rolemailbox.End{}}
	for id, stands := range map[rolemailbox.ID]rolemailbox.End{"old": {Expired: true}, "refused": {Reason: "no form for it"}, "taken": {Confirmed: true}} {
		stands.Sequence = f.put(t, inbox, id, "x").Sequence
		o.decided[id] = stands
	}
	o.still = func(id rolemailbox.ID) bool { return slices.Contains(strings.Fields(f.ids(t)), string(id)) }
	f.put(t, inbox, "broken", "x")
	f.breakCopy(inbox, "broken")
	f.put(t, inbox, "due", "x")
	if _, err := f.Waiting(t.Context(), inbox); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(maxAge)
	store.reads()

	for _, read := range []string{"broken due old refused taken", "broken due"} {
		unreadable, err := f.FinishEnds(t.Context(), inbox, o)
		if got, left := store.reads(), f.ids(t); got != read || left != "broken due" || unreadable != 1 || err != nil {
			t.Errorf("it read %q and left %q, unreadable %d, %v; want %q, %q and 1", got, left, unreadable, err, read, "broken due")
		}
	}
	if want := []string{"told expired old", "gap old", "told no form for it refused"}; !slices.Equal(o.log, want) {
		t.Errorf("the owner heard %q\nwant %q", o.log, want)
	}
	if _, err := f.Expire(t.Context(), inbox, o); err != nil || f.ids(t) != "broken" || !o.decided["due"].Expired {
		t.Errorf("once its age counts, a copy whose end could have stood leaves %q, %v", f.ids(t), err)
	}
}

type watched struct {
	rolemailbox.Store
	before func(id string)
	listed func()
	mu     sync.Mutex
	read   []string
}

func (f *fixture) watch() *watched {
	w := &watched{Store: f.store, before: func(string) {}, listed: func() {}}
	f.Store = w
	return w
}

func (w *watched) Parts(ctx context.Context) []rolemailbox.Part {
	parts := w.Store.Parts(ctx)
	w.listed()
	return parts
}

func (w *watched) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	id := subject[strings.LastIndexByte(subject, '.')+1:]
	w.mu.Lock()
	w.read = append(w.read, id)
	w.mu.Unlock()
	w.before(id)
	return w.Store.Read(context.WithoutCancel(ctx), subject)
}

func (w *watched) reads() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	slices.Sort(w.read)
	read := strings.Join(w.read, " ")
	w.read = nil
	return read
}

func TestExpireReadsOnlyWhatCanBeDue(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	expire := func(step, read string, ended, unreadable int) {
		t.Helper()
		o := &owner{still: func(rolemailbox.ID) bool { return true }}
		f.ended = nil
		gotUnreadable, err := f.Expire(t.Context(), inbox, o)
		if got := store.reads(); err != nil || got != read || len(f.ended) != ended || gotUnreadable != unreadable {
			t.Errorf("%s: read %q, ended %+v, unreadable %d, %v; want %q, %d and %d", step, got, f.ended, gotUnreadable, err, read, ended, unreadable)
		}
	}
	f.put(t, inbox, "old", "x")
	f.now = f.now.Add(time.Nanosecond)
	for _, id := range strings.Fields(numbered(1, 50)) {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	if _, err := f.Waiting(t.Context(), inbox); err != nil {
		t.Fatal(err)
	}
	store.reads()
	f.now = f.now.Add(maxAge - time.Nanosecond)
	expire("one of 51 is due", "old", 1, 0)
	f.put(t, inbox, "broken", "x")
	f.put(t, inbox, "new", "x")
	f.breakCopy(inbox, "broken")
	for range 2 {
		expire("one that cannot be read, and one that nobody has looked at", "broken new", 0, 1)
	}
}

func TestWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	expect := func(step string, of rolemailbox.Name, read string, want ...string) {
		t.Helper()
		var boxes []rolemailbox.Mailbox
		var err error
		if of == "" {
			boxes, _, err = f.All(t.Context())
		} else {
			boxes, err = f.Waiting(t.Context(), of)
		}
		var got []string
		for _, box := range boxes {
			text := strings.TrimPrefix(string(box.Name), "notifications.envoy.mailbox.role.ACME.") + ":"
			for _, w := range box.Copies {
				text += " " + w.Note
				if w.Note != string(w.ID) || !w.First.Equal(f.now) && !w.First.Equal(f.now.Add(-maxAge)) {
					t.Errorf("%s: %+v is remembered", step, w)
				}
			}
			got = append(got, fmt.Sprintf("%s, due %t, unreadable %d", text, box.Due, box.Unreadable))
		}
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v\nwant %q", step, got, err, want)
		}
		if got := store.reads(); got != read {
			t.Errorf("%s: read %q, want %q", step, got, read)
		}
	}
	end := func(ref rolemailbox.Ref) {
		t.Helper()
		if ended, err := f.Confirm(t.Context(), inbox, &owner{}, &owner{}, ref); !ended || err != nil {
			t.Fatalf("confirm %s: %t, %v", ref.ID, ended, err)
		}
		store.reads()
	}
	check := func(names ...rolemailbox.Name) {
		t.Helper()
		for _, of := range names {
			if _, err := f.Expire(t.Context(), of, &owner{}); err != nil {
				t.Fatalf("expire %s: %v", of, err)
			}
		}
		store.reads()
	}
	const far, lost = "onetwo: a, due false, unreadable 0", "three:, due false, unreadable 2"

	z := f.put(t, inbox, "z", "x")
	f.put(t, other, "a", "x")
	b := f.put(t, inbox, "b", "x")
	expect("one mailbox that this box has not checked", inbox, "b z", "one: z b, due true, unreadable 0")
	expect("all of them", "", "a", "one: z b, due true, unreadable 0", "onetwo: a, due true, unreadable 0")
	check(inbox, other)
	expect("copies that this box checked", "", "", "one: z b, due false, unreadable 0", far)
	c := f.put(t, inbox, "c", "x")
	expect("a new copy costs one read", inbox, "c", "one: z b c, due true, unreadable 0")
	check(inbox, other)
	end(z)
	expect("a copy that ended, and the others are still known", "", "", "one: b c, due false, unreadable 0", far)
	z = f.put(t, inbox, "z", "x")
	expect("one stored again after a call that did not list it", inbox, "z", "one: b c z, due true, unreadable 0")
	check(inbox, other)
	f.put(t, broken, "d", "no note")
	f.put(t, broken, "e", "x")
	f.breakCopy(broken, "e")
	expect("copies that cannot be read", "", "d e", "one: b c z, due false, unreadable 0", far, lost)

	f.now = f.now.Add(maxAge)
	end(b)
	f.put(t, inbox, "b", "x")
	const old = "onetwo: a, due true, unreadable 0"
	expect("copies that look due are read again", "", "a b c d e z", "one: c z b, due true, unreadable 0", old, lost)
	end(c)
	end(z)
	expect("one stored again under its id, which this box has not checked", "", "a d e", "one: b, due true, unreadable 0", old, lost)
	check(inbox)
	expect("one stored again under its id is young", inbox, "", "one: b, due false, unreadable 0")
	f.store.StopLeader(true)
	if got, _, err := f.All(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) || got != nil {
		t.Errorf("without a leader: %+v, %v", got, err)
	}
}

func TestAPartWithoutALeaderHidesNoOther(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	f.put(t, inbox, "a", "x")
	f.put(t, other, "b", "x")
	f.put(t, broken, "c", "x")
	list := func(step string, want error, names ...rolemailbox.Name) {
		t.Helper()
		boxes, _, err := f.All(t.Context())
		var got []rolemailbox.Name
		for _, box := range boxes {
			got = append(got, box.Name)
		}
		slices.Sort(got)
		if !errors.Is(err, want) || !slices.Equal(got, names) {
			t.Errorf("%s: %q, %v; want %q and %v", step, got, err, names, want)
		}
	}
	list("all parts", nil, inbox, other, broken)
	store.reads()
	f.put(t, inbox, "d", "x")
	f.store.StopLeader(true, broken)
	list("one part silent", rolemailbox.ErrTryAgain, inbox, other)
	if _, err := f.Page(t.Context(), broken, &owner{}, &owner{}, 0, 0); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a page of a mailbox in the silent part: %v", err)
	}
	if got := f.page(t, inbox, 0); got != "x x, next 3, more false" {
		t.Errorf("a page of another one: %q", got)
	}
	store.reads()
	f.store.StopLeader(false, broken)
	list("all parts again", nil, inbox, other, broken)
	if read := store.reads(); read != "" {
		t.Errorf("once the part answers again %q is read anew", read)
	}
	f.put(t, broken, "e", "x")
	store.before = func(id string) { f.store.StopLeader(id == "e", broken) }
	list("one part that falls silent between its list and a read", rolemailbox.ErrTryAgain, inbox, other)
}

func (f *fixture) page(t *testing.T, of rolemailbox.Name, after uint64) string {
	t.Helper()
	page, err := f.Page(t.Context(), of, &owner{}, &owner{}, after, 0)
	if err != nil {
		t.Fatalf("a page of %s after %d: %v", of, after, err)
	}
	var bodies []string
	for _, c := range page.Copies {
		bodies = append(bodies, string(c.Body))
	}
	return fmt.Sprintf("%s, next %d, more %t", strings.Join(bodies, " "), page.Next, page.More)
}

func TestAPageOfAKnownMailboxReadsOnlyWhatItGives(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	for _, id := range strings.Fields(numbered(1, 150)) {
		f.put(t, inbox, rolemailbox.ID(id), id)
	}
	if _, _, err := f.All(t.Context()); err != nil {
		t.Fatal(err)
	}
	store.reads()
	f.now = f.now.Add(maxAge)
	f.page(t, inbox, 0)
	if read := store.reads(); read != numbered(1, 100) {
		t.Errorf("the first page read %q", read)
	}
	f.page(t, inbox, 100)
	if read := store.reads(); read != numbered(101, 150) {
		t.Errorf("the second page read %q", read)
	}
}

func TestACopyThatWasStoredAgainComesAtItsNewPlace(t *testing.T) {
	t.Parallel()
	f := newFixture()
	a := f.put(t, inbox, "a", "old")
	f.put(t, inbox, "b", "b")
	f.page(t, inbox, 0)
	if ended, err := f.Confirm(t.Context(), inbox, &owner{}, &owner{}, a); !ended || err != nil {
		t.Fatalf("a receipt: %t, %v", ended, err)
	}
	f.put(t, inbox, "a", "new")
	if got := f.page(t, inbox, 0); got != "b new, next 3, more false" {
		t.Errorf("a read from the start gives %q", got)
	}
	if got := f.page(t, inbox, 2); got != "new, next 3, more false" {
		t.Errorf("a read after b gives %q", got)
	}
}

func TestCopiesThatGoWhileAPageReadsThem(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		goes       func(f *fixture, id string)
		unreadable int
	}{
		"ended": {func(f *fixture, id string) {
			_ = f.store.End(context.Background(), string(inbox)+"."+id, math.MaxUint64)
		}, 0},
		"damaged": {func(f *fixture, id string) { f.breakCopy(inbox, rolemailbox.ID(id)) }, 100},
	} {
		f := newFixture()
		store := f.watch()
		for _, id := range strings.Fields(numbered(1, 150)) {
			f.put(t, inbox, rolemailbox.ID(id), id)
		}
		f.page(t, inbox, 0)
		store.before = func(id string) { row.goes(f, id) }
		if got := f.page(t, inbox, 0); got != ", next 100, more true" {
			t.Errorf("a page over copies that are %s: %q", name, got)
		}
		store.before = func(string) {}
		boxes, err := f.Waiting(t.Context(), inbox)
		if err != nil || len(boxes) != 1 || boxes[0].Unreadable != row.unreadable || len(boxes[0].Copies) != 50 {
			t.Errorf("after copies are %s: %+v, %v", name, boxes, err)
		}
		if got := f.page(t, inbox, math.MaxUint64); got != fmt.Sprintf(", next %d, more false", uint64(math.MaxUint64)) {
			t.Errorf("a page after the last number: %q", got)
		}
	}
}

func TestAnOldListTakesNoCopyFromAnotherCall(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	f.put(t, other, "a", "a")
	listed, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	store.listed = func() { close(listed); <-goOn }
	finish := sync.OnceFunc(func() { close(goOn); <-ended })
	store.before = func(id string) {
		if id == "second" {
			finish()
		}
	}
	go func() {
		defer close(ended)
		if _, _, err := f.All(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	<-listed
	f.put(t, inbox, "first", "first")
	f.page(t, inbox, 0)
	f.put(t, inbox, "second", "second")
	if got := f.page(t, inbox, 0); got != "first second, next 3, more false" {
		t.Errorf("a page beside a list that began before both copies gives %q", got)
	}
}

func TestASlowMailboxHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	f.put(t, other, "slow", "x")
	f.put(t, inbox, "a", "a")
	reached, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	store.before = func(id string) {
		if id == "slow" {
			close(reached)
			<-goOn
		}
	}
	go func() {
		defer close(ended)
		if boxes, _, err := f.All(t.Context()); err != nil || len(boxes) != 2 {
			t.Errorf("the slow list: %+v, %v", boxes, err)
		}
	}()
	<-reached
	page := make(chan string, 1)
	go func() { page <- f.page(t, inbox, 0) }()
	if got := testwait.Receive(t, "a page beside a slow mailbox", page); got != "a, next 2, more false" {
		t.Errorf("a page beside a slow mailbox gives %q", got)
	}
	close(goOn)
	<-ended
}

func TestACallThatEndsGivesNoPartAndLeavesOnlyTheRestToRead(t *testing.T) {
	t.Parallel()
	f := newFixture()
	store := f.watch()
	want := numbered(1, 200)
	for _, id := range strings.Fields(want) {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	ctx, end := context.WithCancel(t.Context())
	store.before = func(string) { end() }
	if got, err := f.Page(ctx, inbox, &owner{}, &owner{}, 0, 0); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, context.Canceled) {
		t.Errorf("a page whose request ended: %+v, %v", got, err)
	}
	first := store.reads()
	if _, err := f.Waiting(t.Context(), inbox); err != nil {
		t.Fatal(err)
	}
	both := strings.Fields(first + " " + store.reads())
	slices.Sort(both)
	if got := strings.Join(both, " "); got != want {
		t.Errorf("two calls read %q, the first of them %q", got, first)
	}
}

func TestPutAndFind(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.PageBytes = 4
	f.put(t, inbox, "a", "four")
	if _, err := f.Put(t.Context(), inbox, "b", nil, []byte("fives"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("one byte more than a page takes: %v", err)
	}
	for _, id := range []rolemailbox.ID{"", "*", "b.c", "b c"} {
		_, err := f.Find(t.Context(), inbox, id)
		if _, put := f.Put(t.Context(), inbox, id, nil, nil, rolemailbox.Cutoff{}); !errors.Is(put, rolemailbox.ErrInvalid) || !errors.Is(err, rolemailbox.ErrInvalid) {
			t.Errorf("the id %q: put %v, find %v", id, put, err)
		}
	}
	if there, err := f.Put(t.Context(), inbox, "a", nil, []byte("more"), rolemailbox.Cutoff{}); err != nil || there == nil || string(there.Body) != "four" {
		t.Errorf("a put under an id that is taken gives back %+v, %v, want the copy that is there", there, err)
	}
	if left := f.ids(t); left != "a" {
		t.Errorf("the mailbox holds %q", left)
	}
	if found, err := f.Find(t.Context(), inbox, "a"); err != nil || string(found.Body) != "four" {
		t.Errorf("found %+v, %v", found, err)
	}
}

func TestALostStoreIsANewOne(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.put(t, inbox, "a", "before")
	f.breakCopy(inbox, "a")
	before, _ := f.Identity(t.Context(), inbox)
	f.store.Lose()
	ref := f.put(t, inbox, "a", "after")
	got, err := f.Find(t.Context(), inbox, "a")
	if after, _ := f.Identity(t.Context(), inbox); after == before || ref.Sequence != 1 || err != nil || string(got.Body) != "after" {
		t.Errorf("%q became %q, and the first copy is %+v, %v", before, after, got, err)
	}
}

func TestStoreContract(t *testing.T) {
	t.Parallel()
	rolemailboxtest.Run(t, func(t *testing.T) rolemailboxtest.Rig {
		store := rolemailboxtest.NewStore(time.Now, rolemailboxtest.Room)
		return rolemailboxtest.Rig{
			Store:  store,
			Others: []rolemailbox.Store{store},
			Break: func(_ *testing.T, unopenable, damaged string) func() {
				store.Break(unopenable, true)
				store.Break(damaged, true)
				return func() { store.Break(unopenable, false) }
			},
			Aim: func(_ *testing.T, subject, _ string) { store.Aim(subject) },
			Barriers: func(*testing.T) {
				for n := range topology.RoleMailStreams {
					store.Aim(rolemailboxtest.Barrier(n))
				}
			},
			Stray: func(_ *testing.T, ours map[string]string) (foreign []string, own string) {
				store.Aim("notifications.agent.ses_1")
				store.Aim("notifications.agent.ses_2")
				store.Stray("notifications.agent.ses_3", ours)
				return []string{"notifications.agent.ses_1", "notifications.agent.ses_2"}, "notifications.agent.ses_3"
			},
			Stored: func(*testing.T) []string { return store.Stored() },
			CutOff: func(_ *testing.T, group contracts.CutoffGroup, number uint64) { store.CutOff(group, number) },
			StopLeader: func(*testing.T) func() {
				store.StopLeader(true)
				return func() { store.StopLeader(false) }
			},
			StandStill: func(*testing.T) func() { return store.Hold() },
		}
	})
}
