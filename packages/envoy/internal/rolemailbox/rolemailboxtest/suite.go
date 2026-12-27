package rolemailboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Room is the number of bytes that a store under test holds. NATS cuts a stream of this size into
// blocks of 32,000 bytes, so that the suite knows which copies share one.
const Room = 120_000

// Rig is one empty store under test with the faults that the suite makes in it.
type Rig struct {
	Store rolemailbox.Store
	// Prefix is the first four words of each subject of this store, with the last dot.
	Prefix string
	// Others are the same store seen through each of its servers.
	Others []rolemailbox.Store
	// Break makes two stored copies unreadable at the leader: the first since its block cannot be
	// opened, the second since its own bytes are damaged. mend repairs the first.
	Break func(t *testing.T, unopenable, damaged string) (mend func())
	// StopLeader leaves the stream without a leader until start is called. It returns once a
	// server that is left would answer alone. It is nil for a store on one server.
	StopLeader func(t *testing.T) (start func())
	// StandStill keeps every request waiting until goOn is called.
	StandStill func(t *testing.T) (goOn func())
}

// Run runs every case on a store of its own.
func Run(t *testing.T, start func(t *testing.T) Rig) {
	for _, c := range []struct {
		name string
		run  func(*testing.T, Rig)
	}{
		{"a message comes back as it was", comesBack},
		{"a second copy is refused", secondCopy},
		{"one of many puts at once is stored", putsAtOnce},
		{"an end takes one copy", endTakesOne},
		{"an end without one exact copy is not sent", endIsExact},
		{"a listing knows mailboxes and copies", listing},
		{"a full store refuses and loses nothing", fullStore},
		{"an expiry makes room in a full store", expiryMakesRoom},
		{"a copy that cannot be read is never gone", unreadable},
		{"a store that stands still makes a call late and no more", standsStill},
		{"no leader", noLeader},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, start(t)) })
	}
}

func (r Rig) subject(owner, id string) string { return r.Prefix + owner + "." + id }

func (r Rig) barrier() string { return r.Prefix + "hold.barrier" }

func (r Rig) put(t *testing.T, subject, body string) rolemailbox.Stored {
	t.Helper()
	stored, err := r.Store.Put(t.Context(), subject, nil, []byte(body))
	if err != nil {
		t.Fatalf("put %s: %v", subject, err)
	}
	return stored
}

func (r Rig) read(t *testing.T, subject string) rolemailbox.Copy {
	t.Helper()
	c, err := r.Store.Read(t.Context(), subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	return c
}

func (r Rig) all(t *testing.T) []string {
	t.Helper()
	subjects, err := r.Store.Subjects(t.Context(), "")
	if err != nil {
		t.Fatalf("list the store: %v", err)
	}
	return subjects
}

func (r Rig) box(now func() time.Time) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: r.Store, Now: now, MaxAge: 72 * time.Hour, PageBytes: Room,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
	}
}

func comesBack(t *testing.T, r Rig) {
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	moved := time.Date(2026, 12, 20, 1, 2, 3, 456789, time.UTC)
	var last uint64
	for i, c := range []rolemailbox.New{
		{Body: every, Meta: map[string]string{"Envoy-Projects": `["ACME","ÅNGSTRÖM"]`, "envoy-lower": "a: b", "Envoy-Empty": ""}},
		{Body: []byte("moved"), First: moved},
		{},
	} {
		header, err := rolemailbox.Header(c)
		if err != nil {
			t.Fatal(err)
		}
		subject := r.subject("a.b", fmt.Sprint(i))
		before := time.Now().Add(-time.Second)
		stored, err := r.Store.Put(t.Context(), subject, header, c.Body)
		if err != nil || stored.Found || stored.ID != rolemailbox.ID(fmt.Sprint(i)) || stored.Sequence <= last {
			t.Fatalf("put %d after sequence %d: %+v, %v", i, last, stored, err)
		}
		last = stored.Sequence
		got := r.read(t, subject)
		if got.Ref != stored.Ref || !bytes.Equal(got.Body, c.Body) || !maps.Equal(got.Meta, c.Meta) {
			t.Errorf("message %d came back as %+v", i, got)
		}
		if c.First.IsZero() && (got.First.Before(before) || got.First.After(time.Now().Add(time.Second))) || !c.First.IsZero() && !got.First.Equal(c.First) {
			t.Errorf("message %d has the first time %s", i, got.First)
		}
	}
	if _, err := r.Store.Read(t.Context(), r.subject("a.b", "none")); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("a message that was never stored: %v", err)
	}
	identity, err := r.Store.Identity(t.Context())
	if again, _ := r.Store.Identity(t.Context()); err != nil || identity == "" || again != identity {
		t.Errorf("the store calls itself %q, then %q, %v", identity, again, err)
	}
}

func secondCopy(t *testing.T, r Rig) {
	subject := r.subject("a.b", "1")
	first := r.put(t, subject, "first")
	if again := r.put(t, subject, "second"); !again.Found || again.Ref != first.Ref {
		t.Errorf("the second put answered %+v, want the first copy %+v", again, first)
	}
	if got := r.read(t, subject); string(got.Body) != "first" {
		t.Errorf("the copy holds %q", got.Body)
	}
	if err := r.Store.End(t.Context(), subject, first.Sequence); err != nil {
		t.Fatal(err)
	}
	if after := r.put(t, subject, "third"); after.Found || after.Sequence <= first.Sequence {
		t.Errorf("a put after the end answered %+v", after)
	}
}

func putsAtOnce(t *testing.T, r Rig) {
	subject := r.subject("a.b", "1")
	var mu sync.Mutex
	var wrote, found []rolemailbox.Ref
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			stored, err := r.Others[i%len(r.Others)].Put(t.Context(), subject, nil, fmt.Append(nil, i))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, rolemailbox.ErrTryAgain):
			case err != nil:
				t.Errorf("put %d: %v", i, err)
			case stored.Found:
				found = append(found, stored.Ref)
			default:
				wrote = append(wrote, stored.Ref)
			}
		})
	}
	group.Wait()
	if len(wrote) != 1 || slices.ContainsFunc(found, func(ref rolemailbox.Ref) bool { return ref != wrote[0] }) {
		t.Fatalf("stored %v, and found %v", wrote, found)
	}
	if got := r.read(t, subject); got.Ref != wrote[0] {
		t.Errorf("the store holds %+v, not %+v", got.Ref, wrote[0])
	}
}

func endTakesOne(t *testing.T, r Rig) {
	subject := r.subject("a.b", "1")
	r.put(t, r.subject("a.b", "0"), "x")
	first := r.put(t, subject, "x")
	r.put(t, r.subject("a.b", "2"), "x")
	r.put(t, r.subject("a.c", "1"), "x")
	before := r.all(t)
	for _, step := range []struct {
		name     string
		sequence uint64
		want     error
		stays    bool
	}{
		{"a lower sequence", first.Sequence - 1, rolemailbox.ErrGone, true},
		{"its own", first.Sequence, nil, false},
		{"the same again", first.Sequence, rolemailbox.ErrGone, false},
	} {
		if err := r.Store.End(t.Context(), subject, step.sequence); !errors.Is(err, step.want) {
			t.Errorf("%s: %v, want %v", step.name, err, step.want)
		}
		if slices.Contains(r.all(t), subject) != step.stays {
			t.Errorf("%s: the copy stays=%t is wrong", step.name, !step.stays)
		}
	}
	again := r.put(t, subject, "again")
	if err := r.Store.End(t.Context(), subject, first.Sequence); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("an old end of a copy that was stored again: %v", err)
	}
	if after := r.all(t); !slices.Equal(after, before) {
		t.Errorf("the store holds %q, want %q", after, before)
	}
	if err := r.Store.End(t.Context(), subject, again.Sequence+5); err != nil {
		t.Errorf("a sequence above the copy's: %v", err)
	}
	if left := r.all(t); len(left) != len(before)-1 || slices.Contains(left, subject) {
		t.Errorf("the store holds %q", left)
	}
}

func endIsExact(t *testing.T, r Rig) {
	copies := []string{r.subject("a.b", "1"), r.subject("a.b", "2"), r.subject("c.d", "1"), r.barrier()}
	var last uint64
	for _, subject := range copies {
		last = r.put(t, subject, "x").Sequence
	}
	slices.Sort(copies)
	for _, request := range []struct {
		subject  string
		sequence uint64
	}{
		{"", last}, {">", last}, {r.Prefix + ">", last}, {r.Prefix + "a.b", last}, {r.subject("a.b", "*"), last},
		{r.subject("a.b", ">"), last}, {r.subject("*.b", "1"), last}, {r.subject("a.b", ""), last}, {r.barrier(), last},
		{r.subject("a.b", "1"), 0},
	} {
		if err := r.Store.End(t.Context(), request.subject, request.sequence); !errors.Is(err, rolemailbox.ErrInvalid) {
			t.Errorf("an end of %q at %d: %v", request.subject, request.sequence, err)
		}
		if left := r.all(t); !slices.Equal(left, copies) {
			t.Fatalf("an end of %q at %d left %q", request.subject, request.sequence, left)
		}
	}
}

func listing(t *testing.T, r Rig) {
	r.put(t, r.barrier(), "hold")
	good := r.put(t, r.subject("a.b", "1"), "x")
	box := r.box(time.Now)
	want := []rolemailbox.Mailbox{{Name: rolemailbox.Name(r.Prefix + "a.b"), First: good.Ref}}
	if got, err := box.Waiting(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Errorf("one copy and the operator's message: %+v, %v", got, err)
	}
	for _, name := range []string{"a.b", "hold"} {
		page, err := box.Page(t.Context(), rolemailbox.Name(r.Prefix+name), reader{}, 0)
		if copies := strings.Count(name, "."); err != nil || len(page.Copies) != copies || page.Unreadable != 0 || page.Unsure {
			t.Errorf("a page of %s: %+v, %v", name, page, err)
		}
	}
	r.put(t, r.subject("a.b", "2"), "x")
	r.put(t, r.subject("a.bc", "3"), "x")
	r.put(t, r.subject("a.b.c", "4"), "x")
	for name, want := range map[string][]string{
		"a.b":  {r.subject("a.b", "1"), r.subject("a.b", "2")},
		"a.bc": {r.subject("a.bc", "3")},
		"a.d":  nil,
	} {
		if got, err := r.Store.Subjects(t.Context(), rolemailbox.Name(r.Prefix+name)); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s holds %q, %v; want %q", name, got, err, want)
		}
	}
	if got := len(r.all(t)); got != 5 {
		t.Errorf("the store holds %d subjects, want 5", got)
	}
}

// RunBehind runs the case of a server that is behind the others: no read through it is old. store
// and behind are one empty store, seen through a server that goes on and through one that cut takes
// away from the others. cut returns once that one is alone and still holds the message of a subject.
func RunBehind(t *testing.T, prefix string, store, behind rolemailbox.Store, cut func(held string)) {
	r := Rig{Store: store, Prefix: prefix}
	ended, later := r.subject("a.b", "ended"), r.subject("a.b", "later")
	old := r.put(t, ended, "x")
	cut(ended)
	if err := store.End(t.Context(), ended, old.Sequence); err != nil {
		t.Fatal(err)
	}
	wrote := r.put(t, later, "x")
	answers := func(through rolemailbox.Store) (certain int) {
		judge := func(what string, right bool, got any, err error) {
			if right {
				certain++
			} else if !errors.Is(err, rolemailbox.ErrTryAgain) {
				t.Errorf("%s: %+v, %v", what, got, err)
			}
		}
		got, err := through.Read(t.Context(), later)
		judge("the copy that was stored later", err == nil && got.Ref == wrote.Ref, got, err)
		got, err = through.Read(t.Context(), ended)
		judge("the copy that had ended", errors.Is(err, rolemailbox.ErrGone), got, err)
		listed, err := through.Subjects(t.Context(), rolemailbox.Name(prefix+"a.b"))
		judge("the list", err == nil && slices.Equal(listed, []string{later}), listed, err)
		return certain
	}
	if got := answers(store); got != 3 {
		t.Errorf("a server that goes on gave %d of 3 answers", got)
	}
	answers(behind)
}

func large(i int) []byte { return bytes.Repeat(fmt.Append(nil, i%10), 10_000) }

func (r Rig) fill(t *testing.T, from int) (stored []rolemailbox.Ref) {
	t.Helper()
	for i := from; ; i++ {
		got, err := r.Store.Put(t.Context(), r.subject("a.b", fmt.Sprint(i)), nil, large(i))
		if errors.Is(err, rolemailbox.ErrFull) {
			return stored
		}
		if err != nil || len(stored)*len(large(i)) > Room {
			t.Fatalf("copy %d into a store with room for %d bytes: %v", i, Room, err)
		}
		stored = append(stored, got.Ref)
	}
}

func fullStore(t *testing.T, r Rig) {
	stored := r.fill(t, 0)
	if len(stored) < 2 {
		t.Fatalf("the store is full after %d copies", len(stored))
	}
	for i, ref := range stored {
		if got := r.read(t, r.subject("a.b", fmt.Sprint(i))); got.Ref != ref || !bytes.Equal(got.Body, large(i)) {
			t.Errorf("copy %d changed in the full store: %+v", i, got.Ref)
		}
	}
	first := r.subject("a.b", "0")
	if again := r.put(t, first, "again"); !again.Found {
		t.Errorf("a copy that the full store holds was put again: %+v", again)
	}
	if err := r.Store.End(t.Context(), first, stored[0].Sequence); err != nil {
		t.Fatalf("end a copy of the full store: %v", err)
	}
	r.put(t, r.subject("a.b", "new"), string(large(0)))
}

func expiryMakesRoom(t *testing.T, r Rig) {
	const old = 3
	for i := range old {
		r.put(t, r.subject("a.b", fmt.Sprint(i)), string(large(i)))
	}
	between := time.Now()
	young := len(r.fill(t, old))
	box := r.box(nil)
	box.Now = func() time.Time { return between.Add(box.MaxAge) }
	of, refused := rolemailbox.Name(r.Prefix+"a.b"), rolemailbox.New{ID: rolemailbox.ID(fmt.Sprint(old + young)), Body: large(0)}
	if got, err := box.Put(t.Context(), of, refused); !errors.Is(err, rolemailbox.ErrFull) {
		t.Fatalf("a put into the full store: %+v, %v", got, err)
	}
	if ended, broken, err := box.Expire(t.Context(), of, ender{}); ended != old || broken != 0 || err != nil {
		t.Fatalf("expire: %d ended, %d unreadable, %v; want %d ended", ended, broken, err, old)
	}
	if got, err := box.Put(t.Context(), of, refused); err != nil || got.Found {
		t.Errorf("the same put after the expiry: %+v, %v", got, err)
	}
	if left := len(r.all(t)); left != young+1 {
		t.Errorf("the store holds %d copies, want %d", left, young+1)
	}
}

func unreadable(t *testing.T, r Rig) {
	const name = "a.b"
	unopenable, damaged := r.subject(name, "unopenable"), r.subject(name, "damaged")
	fill := func(from int) {
		for i := range 4 {
			r.put(t, r.subject("other.box", fmt.Sprint(from+i)), strings.Repeat("f", 10_000))
		}
	}
	closed := r.put(t, unopenable, "in a block that cannot be opened")
	fill(0)
	bad := r.put(t, damaged, "with bytes that are damaged")
	fill(4)
	good := r.put(t, r.subject(name, "good"), "good")
	before := r.all(t)
	mend := r.Break(t, unopenable, damaged)

	box, of := r.box(time.Now), rolemailbox.Name(r.Prefix+name)
	for _, ref := range []rolemailbox.Ref{closed.Ref, bad.Ref} {
		subject := r.subject(name, string(ref.ID))
		if got, err := r.Store.Read(t.Context(), subject); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("read %s: %+v, %v", ref.ID, got, err)
		}
		if got, err := r.Store.Put(t.Context(), subject, nil, []byte("second")); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("put %s again: %+v, %v", ref.ID, got, err)
		}
		if got, err := box.Confirm(t.Context(), of, reader{}, ref); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("confirm %s: %d, %v", ref.ID, got, err)
		}
	}
	if err := r.Store.End(t.Context(), damaged, bad.Sequence); !errors.Is(err, rolemailbox.ErrUnreadable) {
		t.Errorf("end the damaged copy: %v", err)
	}
	page, err := box.Page(t.Context(), of, reader{}, 0)
	if err != nil || len(page.Copies) != 1 || page.Copies[0].Ref != good.Ref || page.Unreadable != 2 || page.More || page.Next != good.Sequence {
		t.Errorf("the page around them: %+v, %v", page, err)
	}
	waiting, err := box.Waiting(t.Context())
	want := rolemailbox.Mailbox{Name: of, First: good.Ref, Unreadable: 2}
	if err != nil || !slices.Contains(waiting, want) {
		t.Errorf("waiting: %+v, %v; want %+v in it", waiting, err, want)
	}
	late := r.box(func() time.Time { return time.Now().Add(73 * time.Hour) })
	if ended, broken, err := late.Expire(t.Context(), of, ender{}); ended != 1 || broken != 2 || err != nil {
		t.Errorf("expire: %d ended, %d unreadable, %v", ended, broken, err)
	}
	if after, want := r.all(t), slices.DeleteFunc(before, func(s string) bool { return s == r.subject(name, "good") }); !slices.Equal(after, want) {
		t.Errorf("the store holds %q, want %q", after, want)
	}

	mend()
	if got := r.read(t, unopenable); got.Ref != closed.Ref || string(got.Body) != "in a block that cannot be opened" {
		t.Errorf("once its block opens again the copy is %+v", got)
	}
}

func standsStill(t *testing.T, r Rig) {
	const still = 3 * time.Second
	kept, ends := r.subject("a.b", "kept"), r.subject("a.b", "ends")
	want := r.put(t, kept, "x")
	ending := r.put(t, ends, "x")
	var stored rolemailbox.Stored
	var got rolemailbox.Copy
	goOn := r.StandStill(t)
	began := time.Now()
	var group sync.WaitGroup
	for name, call := range map[string]func() error{
		"put": func() (err error) {
			stored, err = r.Store.Put(t.Context(), r.subject("a.b", "new"), nil, []byte("x"))
			return err
		},
		"read": func() (err error) { got, err = r.Store.Read(t.Context(), kept); return err },
		"end":  func() error { return r.Store.End(t.Context(), ends, ending.Sequence) },
	} {
		group.Go(func() {
			if err := call(); err != nil || time.Since(began) < still {
				t.Errorf("%s: %v after %s", name, err, time.Since(began))
			}
		})
	}
	testwait.Until(t, "the store to have stood still for three seconds", func() (time.Duration, bool) {
		stood := time.Since(began)
		return stood, stood >= still
	})
	goOn()
	group.Wait()
	if stored.Found || stored.Sequence != ending.Sequence+1 || got.Ref != want.Ref {
		t.Errorf("stored %+v after %d, read %+v, want %+v", stored, ending.Sequence, got.Ref, want.Ref)
	}
	if left := r.all(t); !slices.Equal(left, []string{kept, r.subject("a.b", "new")}) {
		t.Errorf("the store holds %q", left)
	}
	if next := r.put(t, r.subject("a.b", "next"), "x"); next.Sequence != stored.Sequence+1 {
		t.Errorf("the next copy is %+v: the put before it stored more than one", next)
	}
}

func noLeader(t *testing.T, r Rig) {
	if r.StopLeader == nil {
		t.Skip("this store runs on one server, which leads alone")
	}
	stays, ends := r.subject("a.b", "stays"), r.subject("a.b", "ends")
	kept := r.put(t, stays, "x")
	ending := r.put(t, ends, "x")
	calls := []struct {
		name string
		call func(context.Context) error
	}{
		{"identity", func(ctx context.Context) error { _, err := r.Store.Identity(ctx); return err }},
		{"put", func(ctx context.Context) error {
			_, err := r.Store.Put(ctx, r.subject("a.b", "new"), nil, nil)
			return err
		}},
		{"read", func(ctx context.Context) error { _, err := r.Store.Read(ctx, stays); return err }},
		{"subjects", func(ctx context.Context) error {
			_, err := r.Store.Subjects(ctx, rolemailbox.Name(r.Prefix+"a.b"))
			return err
		}},
		{"all subjects", func(ctx context.Context) error { _, err := r.Store.Subjects(ctx, ""); return err }},
		{"end", func(ctx context.Context) error {
			err := r.Store.End(ctx, ends, ending.Sequence)
			if errors.Is(err, rolemailbox.ErrGone) {
				return nil
			}
			return err
		}},
	}
	start := r.StopLeader(t)
	const limit, busyMachine = 5 * time.Second, 500 * time.Millisecond
	var group sync.WaitGroup
	for _, c := range calls {
		group.Go(func() {
			began := time.Now()
			err := c.call(t.Context())
			if took := time.Since(began); !errors.Is(err, rolemailbox.ErrTryAgain) || took > limit+busyMachine {
				t.Errorf("%s without a leader: %v after %s", c.name, err, took)
			}
		})
	}
	group.Wait()
	start()
	for _, c := range calls {
		testwait.Until(t, c.name+" to work again with a leader", func() (error, bool) {
			err := c.call(t.Context())
			return err, !errors.Is(err, rolemailbox.ErrTryAgain)
		})
		if err := c.call(t.Context()); err != nil {
			t.Errorf("%s with a leader again: %v", c.name, err)
		}
	}
	if got := r.read(t, stays); got.Ref != kept.Ref {
		t.Errorf("the copy from before is %+v, want %+v", got.Ref, kept.Ref)
	}
	if left := r.all(t); !slices.Equal(left, []string{r.subject("a.b", "new"), stays}) {
		t.Errorf("the store holds %q", left)
	}
}

type reader struct{}

func (reader) MayAct(context.Context, rolemailbox.Act) error               { return nil }
func (reader) MaySee(context.Context, rolemailbox.Copy) rolemailbox.Answer { return rolemailbox.Yes }

type ender struct{}

func (ender) Tell(context.Context, rolemailbox.Copy, rolemailbox.End) error { return nil }
func (ender) NoteGap(context.Context, rolemailbox.Copy) error               { return nil }
