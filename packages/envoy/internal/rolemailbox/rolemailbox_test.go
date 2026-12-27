package rolemailbox_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
)

const (
	inbox   rolemailbox.Name = "notifications.envoy.mailbox.test.owner.one"
	other   rolemailbox.Name = "notifications.envoy.mailbox.test.owner.onetwo"
	barrier                  = "notifications.envoy.mailbox.test.hold.barrier"
	maxAge                   = 72 * time.Hour
)

var errOwner = errors.New("the owner's own error")

type fixture struct {
	*rolemailbox.Box
	store *rolemailboxtest.Store
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{now: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	f.store = rolemailboxtest.NewStore(clock, 1<<20)
	f.Box = &rolemailbox.Box{
		Store: f.store, Now: clock, MaxAge: maxAge, PageBytes: 1 << 20,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
	}
	if _, err := f.store.Put(t.Context(), barrier, nil, []byte("hold")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) put(t *testing.T, to rolemailbox.Name, id rolemailbox.ID, body string) rolemailbox.Ref {
	t.Helper()
	stored, err := f.Put(t.Context(), to, rolemailbox.New{ID: id, Body: []byte(body)})
	if err != nil || stored.Found {
		t.Fatalf("put %s: %+v, %v", id, stored, err)
	}
	return stored.Ref
}

func (f *fixture) breakCopy(of rolemailbox.Name, id rolemailbox.ID) {
	f.store.Break(string(of)+"."+string(id), true)
}

func (f *fixture) ids(t *testing.T, of rolemailbox.Name) string {
	t.Helper()
	subjects, err := f.store.Subjects(t.Context(), of)
	if err != nil {
		t.Fatal(err)
	}
	for i, subject := range subjects {
		subjects[i] = strings.TrimPrefix(subject, string(of)+".")
	}
	return strings.Join(subjects, " ")
}

type owner struct {
	act   func(rolemailbox.Act) error
	see   map[rolemailbox.ID]rolemailbox.Answer
	fails map[string]error
	still func(rolemailbox.ID) bool
	log   []string
}

func (o *owner) MayAct(_ context.Context, do rolemailbox.Act) error {
	if o.act == nil {
		return nil
	}
	return o.act(do)
}

func (o *owner) MaySee(_ context.Context, c rolemailbox.Copy) rolemailbox.Answer {
	if answer, ok := o.see[c.ID]; ok {
		return answer
	}
	return rolemailbox.Yes
}

func (o *owner) Tell(_ context.Context, c rolemailbox.Copy, e rolemailbox.End) error {
	if e.Expired {
		return o.note("told expired", c)
	}
	return o.note("told "+string(e.Reason), c)
}

func (o *owner) NoteGap(_ context.Context, c rolemailbox.Copy) error { return o.note("gap", c) }

func (o *owner) note(what string, c rolemailbox.Copy) error {
	if o.still != nil && !o.still(c.ID) {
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
	const base = 1
	hidden := map[rolemailbox.ID]rolemailbox.Answer{}
	for _, id := range strings.Fields(numbered(1, 100)) {
		hidden[rolemailbox.ID(id)] = rolemailbox.No
	}
	type want struct {
		ids                string
		next               uint64
		more, unsure       bool
		hidden, unreadable int
	}
	for _, row := range []struct {
		name   string
		put    string
		see    map[rolemailbox.ID]rolemailbox.Answer
		broken string
		after  uint64
		bytes  int
		want   want
	}{
		{name: "an empty mailbox", want: want{}},
		{name: "an empty rest keeps its place", put: "a", after: base + 7, want: want{next: base + 7}},
		{name: "stored order, not the order of the ids", put: "c a b", want: want{ids: "c a b", next: base + 3}},
		{name: "after a sequence", put: "c a b", after: base + 1, want: want{ids: "a b", next: base + 3}},
		{name: "a hundred and no more", put: numbered(1, 150), want: want{ids: numbered(1, 100), next: base + 100, more: true}},
		{name: "exactly a hundred is the end", put: numbered(1, 100), want: want{ids: numbered(1, 100), next: base + 100}},
		{name: "the rest", put: numbered(1, 150), after: base + 100, want: want{ids: numbered(101, 150), next: base + 150}},
		{name: "a hidden copy is passed over", put: "a b c", see: map[rolemailbox.ID]rolemailbox.Answer{"b": rolemailbox.No, "c": rolemailbox.No},
			want: want{ids: "a", next: base + 3, hidden: 2}},
		{name: "a hundred hidden ones give an empty page and more", put: numbered(1, 101), see: hidden,
			want: want{next: base + 100, more: true, hidden: 100}},
		{name: "a copy that nobody can judge ends the page before it", put: "a b c d",
			see:  map[rolemailbox.ID]rolemailbox.Answer{"b": rolemailbox.No, "c": rolemailbox.Unknown},
			want: want{ids: "a", next: base + 2, unsure: true, hidden: 1}},
		{name: "the first one that nobody can judge", put: "a b", see: map[rolemailbox.ID]rolemailbox.Answer{"a": rolemailbox.Unknown}, want: want{unsure: true}},
		{name: "unsure is no more, also with a hundred behind it", put: numbered(1, 150), see: map[rolemailbox.ID]rolemailbox.Answer{"002": rolemailbox.Unknown},
			want: want{ids: "001", next: base + 1, unsure: true}},
		{name: "the bytes of a page", put: "aa bb cc", bytes: 5, want: want{ids: "aa bb", next: base + 2, more: true}},
		{name: "the bytes to the last one", put: "aa bb cc", bytes: 6, want: want{ids: "aa bb cc", next: base + 3}},
		{name: "a hidden copy takes no bytes", put: "aa bb cc", bytes: 4, see: map[rolemailbox.ID]rolemailbox.Answer{"bb": rolemailbox.No},
			want: want{ids: "aa cc", next: base + 3, hidden: 1}},
		{name: "a copy that cannot be read is counted and passed over", put: "a b c", broken: "a b", want: want{ids: "c", next: base + 3, unreadable: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			for _, id := range strings.Fields(row.put) {
				f.put(t, inbox, rolemailbox.ID(id), id)
			}
			f.put(t, other, "a", "of another mailbox")
			for _, id := range strings.Fields(row.broken) {
				f.breakCopy(inbox, rolemailbox.ID(id))
			}
			if row.bytes > 0 {
				f.PageBytes = row.bytes
			}
			page, err := f.Page(t.Context(), inbox, &owner{see: row.see}, row.after)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, c := range page.Copies {
				if string(c.Body) != string(c.ID) || !c.First.Equal(f.now) {
					t.Errorf("copy %s holds %q of %s", c.ID, c.Body, c.First)
				}
				ids = append(ids, string(c.ID))
			}
			got := want{strings.Join(ids, " "), page.Next, page.More, page.Unsure, page.Hidden, page.Unreadable}
			if got != row.want {
				t.Errorf("got  %+v\nwant %+v", got, row.want)
			}
		})
	}
}

func TestReadingOnReachesEachCopyOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.PageBytes = 7
	want := strings.Fields(numbered(1, 250))
	for _, id := range want {
		f.put(t, inbox, rolemailbox.ID(id), id)
	}
	var got []string
	var after uint64
	for {
		page, err := f.Page(t.Context(), inbox, &owner{}, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Copies {
			got = append(got, string(c.ID))
		}
		if !page.More {
			break
		}
		if page.Next <= after {
			t.Fatalf("a page after %d ends at %d and says that there is more", after, page.Next)
		}
		after = page.Next
	}
	if !slices.Equal(got, want) {
		t.Fatalf("read %q", got)
	}
}

func TestEndings(t *testing.T) {
	t.Parallel()
	const reason rolemailbox.Reason = "agent_input_refused"
	told := "told " + string(reason) + " a"
	for _, row := range []struct {
		name     string
		id       rolemailbox.ID
		later    uint64
		answer   rolemailbox.Answer
		broken   bool
		stopped  bool
		tellFail error
		want     rolemailbox.Outcome
		err      error
		left     string
		told     bool
	}{
		{name: "a copy ends", id: "a", answer: rolemailbox.Yes, want: rolemailbox.Ended, left: "b", told: true},
		{name: "a copy that is gone", id: "c", answer: rolemailbox.Yes, want: rolemailbox.Gone, left: "a b"},
		{name: "another sequence is another copy", id: "a", later: 1, answer: rolemailbox.Yes, want: rolemailbox.Gone, left: "a b"},
		{name: "a hidden copy stays", id: "a", answer: rolemailbox.No, want: rolemailbox.NotAllowed, left: "a b"},
		{name: "a copy that nobody can judge stays", id: "a", answer: rolemailbox.Unknown, err: rolemailbox.ErrTryAgain, left: "a b"},
		{name: "a copy that cannot be read stays", id: "a", answer: rolemailbox.Yes, broken: true, err: rolemailbox.ErrUnreadable, left: "a b"},
		{name: "a store without an answer", id: "a", answer: rolemailbox.Yes, stopped: true, err: rolemailbox.ErrTryAgain, left: "a b"},
		{name: "an id that names many", id: "*", answer: rolemailbox.Yes, err: rolemailbox.ErrInvalid, left: "a b"},
		{name: "a sender that cannot be told", id: "a", answer: rolemailbox.Yes, tellFail: errOwner, err: rolemailbox.ErrTryAgain, left: "a b", told: true},
	} {
		for _, refuse := range []bool{false, true} {
			if row.tellFail != nil && !refuse {
				continue
			}
			t.Run(fmt.Sprintf("%s/refuse=%t", row.name, refuse), func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				f.put(t, inbox, "a", "x")
				f.put(t, inbox, "b", "x")
				o := &owner{see: map[rolemailbox.ID]rolemailbox.Answer{"a": row.answer}, fails: map[string]error{told: row.tellFail}}
				o.still = func(id rolemailbox.ID) bool { return strings.Contains(f.ids(t, inbox), string(id)) }
				ref := rolemailbox.Ref{ID: row.id, Sequence: 2 + row.later}
				if row.broken {
					f.breakCopy(inbox, "a")
				}
				f.store.StopLeader(row.stopped)
				var got rolemailbox.Outcome
				var err error
				if refuse {
					got, err = f.Refuse(t.Context(), inbox, o, o, ref, reason)
				} else {
					got, err = f.Confirm(t.Context(), inbox, o, ref)
				}
				f.store.StopLeader(false)
				if got != row.want || !errors.Is(err, row.err) {
					t.Errorf("got outcome %d, %v; want %d, %v", got, err, row.want, row.err)
				}
				if left := f.ids(t, inbox); left != row.left {
					t.Errorf("%q is left, want %q", left, row.left)
				}
				var log []string
				if refuse && row.told {
					log = []string{told}
				}
				if !slices.Equal(o.log, log) {
					t.Errorf("the owner heard %q, want %q", o.log, log)
				}
			})
		}
	}
}

func TestTheOwnerDecidesWhoActs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ref := f.put(t, inbox, "a", "x")
	calls := map[rolemailbox.Act]func(o *owner) error{
		rolemailbox.Read: func(o *owner) error {
			page, err := f.Page(t.Context(), inbox, o, 0)
			if len(page.Copies) > 0 {
				t.Error("a request that may not read got a copy")
			}
			return err
		},
		rolemailbox.ConfirmCopy: func(o *owner) error {
			_, err := f.Confirm(t.Context(), inbox, o, ref)
			return err
		},
		rolemailbox.RefuseCopy: func(o *owner) error {
			_, err := f.Refuse(t.Context(), inbox, o, o, ref, "no")
			return err
		},
	}
	for refused, call := range calls {
		o := &owner{act: func(do rolemailbox.Act) error {
			if do == refused {
				return errOwner
			}
			return nil
		}}
		if err := call(o); err != errOwner {
			t.Errorf("act %d: got %v, want the owner's error as it is", refused, err)
		}
		if len(o.log) > 0 || f.ids(t, inbox) != "a" {
			t.Errorf("act %d did something after its refusal: %q", refused, o.log)
		}
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	moved := rolemailbox.New{ID: "moved", First: f.now.Add(-maxAge), Body: []byte("x")}
	if _, err := f.Put(t.Context(), inbox, moved); err != nil {
		t.Fatal(err)
	}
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
	o.still = func(id rolemailbox.ID) bool {
		_, err := f.Find(t.Context(), inbox, id)
		return err == nil
	}
	ended, unreadable, err := f.Expire(t.Context(), inbox, o)
	if ended != 2 || unreadable != 2 || !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("ended %d, unreadable %d, %v", ended, unreadable, err)
	}
	if left := f.ids(t, inbox); left != "broken gapless unknown untold young" {
		t.Errorf("%q is left", left)
	}
	want := []string{"told expired gapless", "gap gapless", "told expired moved", "gap moved", "told expired old", "gap old", "told expired unknown", "told expired untold"}
	if !slices.Equal(o.log, want) {
		t.Errorf("the owner heard %q\nwant %q", o.log, want)
	}

	f.store.StopLeader(true)
	if _, _, err := f.Expire(t.Context(), inbox, o); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("without a leader: %v", err)
	}
}

type counted struct {
	rolemailbox.Store
	mu    sync.Mutex
	read  []string
	fails string
}

func (c *counted) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	c.mu.Lock()
	c.read = append(c.read, subject[strings.LastIndexByte(subject, '.')+1:])
	c.mu.Unlock()
	if c.fails != "" && strings.HasSuffix(subject, c.fails) {
		return rolemailbox.Copy{}, rolemailbox.ErrTryAgain
	}
	return c.Store.Read(ctx, subject)
}

func TestWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reads := &counted{Store: f.store}
	f.Store = reads
	expect := func(step, read string, want ...rolemailbox.Mailbox) {
		t.Helper()
		reads.read = nil
		got, err := f.Waiting(t.Context())
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %+v, %v\nwant %+v", step, got, err, want)
		}
		slices.Sort(reads.read)
		if got := strings.Join(reads.read, " "); got != read {
			t.Errorf("%s: read %q, want %q", step, got, read)
		}
	}
	end := func(ref rolemailbox.Ref) {
		t.Helper()
		if got, err := f.Confirm(t.Context(), inbox, &owner{}, ref); got != rolemailbox.Ended || err != nil {
			t.Fatalf("confirm %s: %d, %v", ref.ID, got, err)
		}
	}

	expect("an empty store", "")
	z := f.put(t, inbox, "z", "x")
	far := f.put(t, other, "a", "x")
	b := f.put(t, inbox, "b", "x")
	one, two := rolemailbox.Mailbox{Name: inbox, First: z}, rolemailbox.Mailbox{Name: other, First: far}
	expect("the first pass", "a b z", one, two)
	expect("the second pass", "", one, two)
	c := f.put(t, inbox, "c", "x")
	expect("a new copy", "c", one, two)
	end(z)
	one.First = b
	expect("a copy that ended", "", one, two)
	z = f.put(t, inbox, "z", "x")
	expect("one stored again after a pass that did not list it", "z", one, two)
	end(z)

	f.breakCopy(inbox, "broken")
	if _, err := f.store.Put(t.Context(), string(inbox)+".broken", nil, nil); err != nil {
		t.Fatal(err)
	}
	one.Unreadable = 1
	expect("a copy that cannot be read", "broken", one, two)
	expect("and is still there", "broken", one, two)

	f.now = f.now.Add(maxAge)
	end(b)
	again := f.put(t, inbox, "b", "x")
	one.Due, two.Due, one.First = true, true, c
	expect("copies that look due are read again", "a b broken c", one, two)
	end(c)
	one.Due, one.First = false, again
	expect("one stored again under its id is young", "a broken", one, two)

	if _, err := f.Put(t.Context(), other, rolemailbox.New{ID: "moved", First: f.now.Add(-maxAge)}); err != nil {
		t.Fatal(err)
	}
	f.put(t, other, "young", "x")
	f.store.StopLeader(true)
	if got, err := f.Waiting(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) || got != nil {
		t.Errorf("without a leader: %+v, %v", got, err)
	}
	f.store.StopLeader(false)
	expect("a leader again", "a broken moved young", one, two)
	expect("a copy that a move brought keeps its age", "a broken moved", one, two)
}

func TestAMailboxWithNoReadableCopyIsListed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, inbox, "a", "x")
	f.breakCopy(inbox, "a")
	got, err := f.Waiting(t.Context())
	if err != nil || !slices.Equal(got, []rolemailbox.Mailbox{{Name: inbox, Unreadable: 1}}) {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestPutAndFind(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.PageBytes = 4
	put := func(id rolemailbox.ID, body string) (rolemailbox.Stored, error) {
		return f.Put(t.Context(), inbox, rolemailbox.New{ID: id, Meta: map[string]string{"Envoy-Projects": "ACME"}, Body: []byte(body)})
	}
	first, err := put("a", "four")
	if err != nil || first.Found || first.ID != "a" {
		t.Fatalf("a copy of the largest size: %+v, %v", first, err)
	}
	if again, err := put("a", "two"); err != nil || !again.Found || again.Ref != first.Ref {
		t.Errorf("the same id again: %+v, %v", again, err)
	}
	if stored, err := put("b", "fives"); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("one byte more: %+v, %v", stored, err)
	}
	if stored, err := put("b.c", ""); !errors.Is(err, rolemailbox.ErrInvalid) {
		t.Errorf("an id of two words: %+v, %v", stored, err)
	}
	if _, err := f.Put(t.Context(), inbox, rolemailbox.New{ID: "b", Meta: map[string]string{"Nats-TTL": "1s"}}); !errors.Is(err, rolemailbox.ErrInvalid) {
		t.Errorf("a record that sets a time to live: %v", err)
	}
	if left := f.ids(t, inbox); left != "a" {
		t.Errorf("the mailbox holds %q", left)
	}
	if found, err := f.Find(t.Context(), inbox, "a"); err != nil || found.Ref != first.Ref || string(found.Body) != "four" || found.Meta["Envoy-Projects"] != "ACME" {
		t.Errorf("found %+v, %v", found, err)
	}
	if _, err := f.Find(t.Context(), inbox, "b"); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("an id that is not there: %v", err)
	}
	if _, err := f.Find(t.Context(), inbox, "*"); !errors.Is(err, rolemailbox.ErrInvalid) {
		t.Errorf("an id that names many: %v", err)
	}
	if identity, err := f.Identity(t.Context()); err != nil || identity == "" {
		t.Errorf("identity %q, %v", identity, err)
	}
}

func TestALostStoreIsANewOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.put(t, inbox, "a", "x")
	f.breakCopy(inbox, "a")
	before, err := f.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.store.Lose()
	if after, err := f.Identity(t.Context()); err != nil || after == before {
		t.Errorf("the store called itself %q before the loss, and %q, %v after it", before, after, err)
	}
	if left, err := f.store.Subjects(t.Context(), ""); err != nil || len(left) != 0 {
		t.Errorf("after the loss the store holds %q, %v", left, err)
	}
	if again := f.put(t, inbox, "a", "y"); again.Sequence != 1 {
		t.Errorf("the first copy after the loss has the sequence %d", again.Sequence)
	}
	if got, err := f.Find(t.Context(), inbox, "a"); err != nil || string(got.Body) != "y" {
		t.Errorf("the copy after the loss: %+v, %v", got, err)
	}
}

func TestStoreContract(t *testing.T) {
	t.Parallel()
	rolemailboxtest.Run(t, func(t *testing.T) rolemailboxtest.Rig {
		store := rolemailboxtest.NewStore(time.Now, rolemailboxtest.Room)
		return rolemailboxtest.Rig{
			Store:  store,
			Prefix: "notifications.envoy.mailbox.test.",
			Others: []rolemailbox.Store{store},
			Break: func(_ *testing.T, unopenable, damaged string) func() {
				store.Break(unopenable, true)
				store.Break(damaged, true)
				return func() { store.Break(unopenable, false) }
			},
			StopLeader: func(*testing.T) func() {
				store.StopLeader(true)
				return func() { store.StopLeader(false) }
			},
			StandStill: func(*testing.T) func() { return store.Hold() },
		}
	})
}

func TestStoreContractBehind(t *testing.T) {
	t.Parallel()
	store, alone := rolemailboxtest.NewStore(time.Now, rolemailboxtest.Room), rolemailboxtest.NewStore(time.Now, rolemailboxtest.Room)
	alone.StopLeader(true)
	rolemailboxtest.RunBehind(t, "notifications.envoy.mailbox.test.", store, alone, func(string) {})
}

func TestEachGivesEveryCopyOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reads := &counted{Store: f.store}
	f.Store = reads
	for _, id := range strings.Fields(numbered(1, 250)) {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	f.breakCopy(inbox, "100")
	reads.read = nil
	var given []string
	take := func(c rolemailbox.Copy, unreadable error) {
		if unreadable != nil {
			given = append(given, fmt.Sprintf("unreadable %t", errors.Is(unreadable, rolemailbox.ErrUnreadable)))
			return
		}
		given = append(given, string(c.ID))
	}
	err := f.Each(t.Context(), inbox, take)
	slices.Sort(given)
	want := numbered(1, 99) + " " + numbered(101, 250) + " unreadable true"
	if got := strings.Join(given, " "); err != nil || got != want || len(reads.read) != 250 {
		t.Errorf("%d reads gave %q, %v\nwant %q", len(reads.read), got, err, want)
	}
	given = nil
	f.store.StopLeader(true)
	if err := f.Each(t.Context(), inbox, take); !errors.Is(err, rolemailbox.ErrTryAgain) || given != nil {
		t.Errorf("without a leader: %q, %v", given, err)
	}
}

func TestAPassThatFailsKeepsWhatItRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reads := &counted{Store: f.store, fails: ".999"}
	f.Store = reads
	for _, id := range strings.Fields(numbered(1, 100) + " 999") {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	if got, err := f.Waiting(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Fatalf("a pass with a read that got no answer: %+v, %v", got, err)
	}
	reads.read, reads.fails = nil, ""
	if got, err := f.Waiting(t.Context()); err != nil || len(got) != 1 {
		t.Fatalf("the next pass: %+v, %v", got, err)
	}
	if len(reads.read) >= 50 {
		t.Errorf("the next pass read %d of 101 copies again", len(reads.read))
	}
}

type ending struct {
	rolemailbox.Store
	end context.CancelFunc
}

func (e ending) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	e.end()
	return e.Store.Read(context.WithoutCancel(ctx), subject)
}

func TestARequestThatEndsWhileItReadsGivesNoPart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, id := range strings.Fields(numbered(1, 50)) {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	for name, call := range map[string]func(context.Context) (any, error){
		"page":    func(ctx context.Context) (any, error) { return f.Page(ctx, inbox, &owner{}, 0) },
		"waiting": func(ctx context.Context) (any, error) { return f.Waiting(ctx) },
	} {
		ctx, end := context.WithCancel(t.Context())
		f.Store = ending{f.store, end}
		if got, err := call(ctx); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
