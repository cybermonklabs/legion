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
}

func newFixture() *fixture {
	f := &fixture{now: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	f.store = rolemailboxtest.NewStore(clock, 1<<20)
	f.Box = &rolemailbox.Box{
		Store: f.store, Now: clock, MaxAge: maxAge, PageBytes: 1 << 20,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
		Note: func(c rolemailbox.Copy) (string, error) { return c.Meta["record"], nil },
	}
	return f
}

func (f *fixture) put(t *testing.T, to rolemailbox.Name, id rolemailbox.ID, body string) rolemailbox.Ref {
	t.Helper()
	if err := f.Put(t.Context(), to, id, map[string]string{"record": string(id)}, []byte(body)); err != nil {
		t.Fatalf("put %s: %v", id, err)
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
	act   error
	see   map[rolemailbox.ID]rolemailbox.Answer
	fails map[string]error
	still func(rolemailbox.ID) bool
	log   []string
}

func (o *owner) MayAct(context.Context) error { return o.act }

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
	return o.note("told "+e.Reason, c)
}

func (o *owner) NoteGap(_ context.Context, c rolemailbox.Copy) error { return o.note("gap", c) }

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
		name  string
		put   string
		see   map[rolemailbox.ID]rolemailbox.Answer
		after uint64
		bytes int
		ids   string
		next  uint64
		more  bool
	}{
		{name: "an empty rest keeps its place", put: "a", after: 8, next: 8},
		{name: "after a sequence, in stored order", put: "c b a", after: 1, ids: "b a", next: 3},
		{name: "a hundred and no more", put: numbered(1, 150), ids: numbered(1, 100), next: 100, more: true},
		{name: "exactly a hundred is the end", put: numbered(1, 100), ids: numbered(1, 100), next: 100},
		{name: "a hidden copy is passed over and takes no bytes", put: "aa bb cc dd", bytes: 4,
			see: map[rolemailbox.ID]rolemailbox.Answer{"bb": rolemailbox.No, "dd": rolemailbox.No}, ids: "aa cc", next: 4},
		{name: "a copy that nobody can judge ends the page, with no more to read now", put: numbered(1, 150),
			see: map[rolemailbox.ID]rolemailbox.Answer{"002": rolemailbox.Unknown}, ids: "001", next: 1},
		{name: "the bytes of a page", put: "aa bb cc", bytes: 4, ids: "aa bb", next: 2, more: true},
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
			page, err := f.Page(t.Context(), inbox, &owner{see: row.see}, row.after)
			var ids []string
			for _, c := range page.Copies {
				ids = append(ids, string(c.Body))
			}
			if got := strings.Join(ids, " "); err != nil || got != row.ids || page.Next != row.next || page.More != row.more {
				t.Errorf("read %q, next %d, more %t, %v\nwant %q, next %d, more %t", got, page.Next, page.More, err, row.ids, row.next, row.more)
			}
		})
	}
	f := newFixture()
	f.put(t, inbox, "a", "x")
	if page, err := f.Page(t.Context(), inbox, &owner{act: errOwner}, 0); err != errOwner || page.Copies != nil {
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
	if ended, err := f.Confirm(t.Context(), inbox, &owner{}, ref); !ended || err != nil || f.ids(t) != "" {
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
	ended, unreadable, err := f.Expire(t.Context(), inbox, o)
	if ended != 1 || unreadable != 2 || !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("ended %d, unreadable %d, %v", ended, unreadable, err)
	}
	if left := f.ids(t); left != "broken gapless unknown untold young" {
		t.Errorf("%q is left", left)
	}
	want := []string{"told expired gapless", "gap gapless", "told expired old", "gap old", "told expired unknown", "told expired untold"}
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
	f := newFixture()
	reads := &counted{Store: f.store}
	f.Store = reads
	expect := func(step, read string, want ...string) {
		t.Helper()
		reads.read = nil
		boxes, err := f.Waiting(t.Context(), "")
		var got []string
		for _, box := range boxes {
			text := strings.TrimPrefix(string(box.Name), "notifications.envoy.mailbox.role.ACME.") + ":"
			for _, c := range box.Copies {
				text += " " + c.Note
				if c.Note != string(c.ID) || c.First.IsZero() {
					t.Errorf("%s: %+v is remembered", step, c)
				}
			}
			got = append(got, fmt.Sprintf("%s, due %t, unreadable %d", text, box.Due, box.Unreadable))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v\nwant %q", step, got, err, want)
		}
		slices.Sort(reads.read)
		if got := strings.Join(reads.read, " "); got != read {
			t.Errorf("%s: read %q, want %q", step, got, read)
		}
	}
	end := func(ref rolemailbox.Ref) {
		t.Helper()
		if ended, err := f.Confirm(t.Context(), inbox, &owner{}, ref); !ended || err != nil {
			t.Fatalf("confirm %s: %t, %v", ref.ID, ended, err)
		}
	}
	const far, lost = "onetwo: a, due false, unreadable 0", "three:, due false, unreadable 1"

	expect("an empty store", "")
	z := f.put(t, inbox, "z", "x")
	f.put(t, other, "a", "x")
	b := f.put(t, inbox, "b", "x")
	expect("the first pass", "a b z", "one: z b, due false, unreadable 0", far)
	expect("a pass without a change reads nothing", "", "one: z b, due false, unreadable 0", far)
	c := f.put(t, inbox, "c", "x")
	expect("a new copy costs one read", "c", "one: z b c, due false, unreadable 0", far)
	end(z)
	expect("a copy that ended", "", "one: b c, due false, unreadable 0", far)
	z = f.put(t, inbox, "z", "x")
	expect("one stored again after a pass that did not list it", "z", "one: b c z, due false, unreadable 0", far)
	f.put(t, broken, "e", "x")
	f.breakCopy(broken, "e")
	expect("a copy that cannot be read", "e", "one: b c z, due false, unreadable 0", far, lost)

	f.now = f.now.Add(maxAge)
	end(b)
	f.put(t, inbox, "b", "x")
	const old = "onetwo: a, due true, unreadable 0"
	expect("copies that look due are read again", "a b c e z", "one: c z b, due true, unreadable 0", old, lost)
	end(c)
	end(z)
	expect("one stored again under its id is young", "a e", "one: b, due false, unreadable 0", old, lost)
	f.store.StopLeader(true)
	if got, err := f.Waiting(t.Context(), ""); !errors.Is(err, rolemailbox.ErrTryAgain) || got != nil {
		t.Errorf("without a leader: %+v, %v", got, err)
	}
}

func TestAPassThatFailsKeepsWhatItRead(t *testing.T) {
	t.Parallel()
	f := newFixture()
	reads := &counted{Store: f.store, fails: ".999"}
	f.Store = reads
	for _, id := range strings.Fields(numbered(1, 100) + " 999") {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	if got, err := f.Waiting(t.Context(), ""); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Fatalf("a pass with a read that got no answer: %+v, %v", got, err)
	}
	reads.read, reads.fails = nil, ""
	if got, err := f.Waiting(t.Context(), ""); err != nil || len(got) != 1 {
		t.Fatalf("the next pass: %+v, %v", got, err)
	}
	if len(reads.read) >= 50 {
		t.Errorf("the next pass read %d of 101 copies again", len(reads.read))
	}
}

func TestPutAndFind(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.PageBytes = 4
	f.put(t, inbox, "a", "four")
	if err := f.Put(t.Context(), inbox, "b", nil, []byte("fives")); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("one byte more than a page takes: %v", err)
	}
	for _, id := range []rolemailbox.ID{"", "*", "b.c", "b c"} {
		_, err := f.Find(t.Context(), inbox, id)
		if put := f.Put(t.Context(), inbox, id, nil, nil); !errors.Is(put, rolemailbox.ErrInvalid) || !errors.Is(err, rolemailbox.ErrInvalid) {
			t.Errorf("the id %q: put %v, find %v", id, put, err)
		}
	}
	if left := f.ids(t); left != "a" {
		t.Errorf("the mailbox holds %q", left)
	}
	if found, err := f.Find(t.Context(), inbox, "a"); err != nil || string(found.Body) != "four" {
		t.Errorf("found %+v, %v", found, err)
	}
}

func (f *fixture) reads(t *testing.T, of rolemailbox.Name, after uint64) (texts string, page rolemailbox.Page) {
	t.Helper()
	page, err := f.Page(t.Context(), of, &owner{}, after)
	if err != nil {
		t.Fatalf("a page of %s after %d: %v", of, after, err)
	}
	var bodies []string
	for _, c := range page.Copies {
		bodies = append(bodies, string(c.Body))
	}
	return strings.Join(bodies, " "), page
}

func TestAPageOfAKnownMailboxReadsOnlyWhatItGives(t *testing.T) {
	t.Parallel()
	f := newFixture()
	reads := &counted{Store: f.store}
	f.Store = reads
	for i, id := range strings.Fields(numbered(1, 250)) {
		f.put(t, inbox, rolemailbox.ID(id), id)
		if i < 3 {
			f.put(t, other, rolemailbox.ID(id), id)
		}
	}
	for _, step := range []struct {
		of    rolemailbox.Name
		after uint64
		gives string
		reads int
	}{
		{inbox, 0, numbered(1, 100), 250 + 100},
		{inbox, 103, numbered(101, 200), 100},
		{other, 0, numbered(1, 3), 3 + 3},
		{inbox, 203, numbered(201, 250), 50},
	} {
		reads.read = nil
		if got, _ := f.reads(t, step.of, step.after); got != step.gives || len(reads.read) != step.reads {
			t.Errorf("a page of %s after %d makes %d reads, want %d, and gives %q", step.of, step.after, len(reads.read), step.reads, got)
		}
	}
	reads.read = nil
	if boxes, err := f.Waiting(t.Context(), ""); err != nil || len(boxes) != 2 || len(reads.read) != 0 {
		t.Errorf("after the pages, a list of all makes %d reads: %v", len(reads.read), err)
	}
}

// The box remembers a and b, and then a ends and is stored again: its old place is wrong, and only a read
// of a shows that.
func TestACopyThatWasStoredAgainComesAtItsNewPlace(t *testing.T) {
	t.Parallel()
	f := newFixture()
	a := f.put(t, inbox, "a", "old")
	f.put(t, inbox, "b", "b")
	f.reads(t, inbox, 0)
	if ended, err := f.Confirm(t.Context(), inbox, &owner{}, a); !ended || err != nil {
		t.Fatalf("a receipt: %t, %v", ended, err)
	}
	f.put(t, inbox, "a", "new")
	if got, page := f.reads(t, inbox, 0); got != "b new" || page.Next != 3 {
		t.Errorf("a read from the start gives %q up to %d", got, page.Next)
	}
	if got, _ := f.reads(t, inbox, 2); got != "new" {
		t.Errorf("a read after b gives %q", got)
	}
}

func TestCopiesThatGoWhileAPageReadsEndNoReader(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for _, id := range strings.Fields(numbered(1, 150)) {
		f.put(t, inbox, rolemailbox.ID(id), id)
	}
	f.reads(t, inbox, 0)
	for _, id := range strings.Fields(numbered(1, 100)) {
		f.breakCopy(inbox, rolemailbox.ID(id))
	}
	if got, page := f.reads(t, inbox, 0); got != "" || !page.More || page.Next != 100 {
		t.Errorf("a page over copies that can no longer be read gives %q, next %d, more %t", got, page.Next, page.More)
	}
}

// slow holds each read of one mailbox until it may go on.
type slow struct {
	rolemailbox.Store
	of     rolemailbox.Name
	begun  chan struct{}
	goOn   chan struct{}
	inWait sync.Once
}

func (s *slow) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	if strings.HasPrefix(subject, string(s.of)+".") {
		s.inWait.Do(func() { close(s.begun) })
		<-s.goOn
	}
	return s.Store.Read(ctx, subject)
}

func TestASlowMailboxHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.put(t, inbox, "a", "a")
	f.put(t, other, "b", "b")
	s := &slow{Store: f.store, of: other, begun: make(chan struct{}), goOn: make(chan struct{})}
	f.Store = s
	all := make(chan int)
	go func() {
		boxes, _ := f.Waiting(t.Context(), "")
		all <- len(boxes)
	}()
	<-s.begun
	if got, _ := f.reads(t, inbox, 0); got != "a" {
		t.Errorf("a page beside a slow mailbox gives %q", got)
	}
	close(s.goOn)
	if n := <-all; n != 2 {
		t.Errorf("the slow list holds %d mailboxes, want 2", n)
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
	f := newFixture()
	for _, id := range strings.Fields(numbered(1, 50)) {
		f.put(t, inbox, rolemailbox.ID(id), "x")
	}
	ctx, end := context.WithCancel(t.Context())
	f.Store = ending{f.store, end}
	if got, err := f.Page(ctx, inbox, &owner{}, 0); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, context.Canceled) {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestALostStoreIsANewOne(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.put(t, inbox, "a", "before")
	f.breakCopy(inbox, "a")
	before, _ := f.Identity(t.Context())
	f.store.Lose()
	ref := f.put(t, inbox, "a", "after")
	got, err := f.Find(t.Context(), inbox, "a")
	if after, _ := f.Identity(t.Context()); after == before || ref.Sequence != 1 || err != nil || string(got.Body) != "after" {
		t.Errorf("%q became %q, and the first copy is %+v, %v", before, after, got, err)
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
