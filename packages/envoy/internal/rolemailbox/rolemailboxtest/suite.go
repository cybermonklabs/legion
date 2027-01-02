package rolemailboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox"
)

// Room is the number of bytes that a store under test holds. NATS cuts a stream of this size into
// blocks of 32,000 bytes, so that the suite knows which copies share one.
const Room = 120_000

// The answers of a server that Aim can have stored: one of no copy, and three to a direct read of a message
// that has the header of a copy. HiddenHeaders has bytes after an empty line of that header, which hide what
// the server adds to it, and NoHeader is asked for without the header.
const (
	NoCopy        = "no copy"
	WholeCopy     = "a whole copy"
	HiddenHeaders = "a copy with hidden headers"
	NoHeader      = "a copy without its header"
)

// Rig is one empty store under test with the faults that the suite makes in it. Aim has the server store an
// answer on a subject. Pull has it deliver a message of another stream into the store, and says where that lies.
type Rig struct {
	Store      rolemailbox.Store
	Prefix     string
	Others     []rolemailbox.Store
	Break      func(t *testing.T, unopenable, damaged string) (mend func())
	Aim        func(t *testing.T, subject, answer string)
	Pull       func(t *testing.T) (subject string)
	StopLeader func(t *testing.T) (start func())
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
		{"an end takes one copy", endTakesOne},
		{"an end without one exact copy is not sent", endIsExact},
		{"a listing knows mailboxes and copies", listing},
		{"a full store refuses and loses nothing", fullStore},
		{"a copy that cannot be read is never gone", unreadable},
		{"an answer that is aimed at a mailbox covers no copy", aimed},
		{"a message under no copy's subject is deleted", strays},
		{"a store that stands still makes a call late and no more", standsStill},
		{"no leader", noLeader},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, start(t)) })
	}
}

func (r Rig) subject(owner, id string) string { return r.Prefix + owner + "." + id }

func (r Rig) barrier() string { return r.Prefix + "hold.barrier" }

var ours = map[string]string{"Envoy-Role-Copy": "record"}

func (r Rig) put(t *testing.T, subject, body string) rolemailbox.Copy {
	t.Helper()
	if err := r.Store.Put(t.Context(), subject, ours, []byte(body)); err != nil {
		t.Fatalf("put %s: %v", subject, err)
	}
	return r.read(t, subject)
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

func (r Rig) box() *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: r.Store, Barrier: r.barrier(), Now: time.Now, MaxAge: 72 * time.Hour, PageBytes: Room,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
		Note: func(c rolemailbox.Copy) (string, error) {
			if c.Meta["Envoy-Role-Copy"] == "" {
				return "", rolemailbox.ErrForeign
			}
			return "", nil
		},
	}
}

func comesBack(t *testing.T, r Rig) {
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	var last uint64
	for i, c := range []rolemailbox.Copy{
		{Body: every, Meta: map[string]string{"Envoy-Role-Copy": `{"projects":["ACME","ÅNGSTRÖM"]}`, "envoy-lower": "a: b"}},
		{},
	} {
		subject := r.subject("a.b", fmt.Sprint(i))
		before := time.Now().Add(-time.Second)
		if err := r.Store.Put(t.Context(), subject, c.Meta, c.Body); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
		got := r.read(t, subject)
		for name, value := range c.Meta {
			if got.Meta[name] != value {
				t.Errorf("field %s of message %d came back as %q", name, i, got.Meta[name])
			}
		}
		if got.ID != rolemailbox.ID(fmt.Sprint(i)) || got.Sequence <= last || !bytes.Equal(got.Body, c.Body) ||
			got.First.Before(before) || got.First.After(time.Now().Add(time.Second)) {
			t.Errorf("message %d after sequence %d came back as %+v", i, last, got)
		}
		last = got.Sequence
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
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			err := r.Others[i%len(r.Others)].Put(t.Context(), subject, nil, fmt.Append(nil, i))
			if err != nil && !errors.Is(err, rolemailbox.ErrThere) && !errors.Is(err, rolemailbox.ErrTryAgain) {
				t.Errorf("put %d of 40 at once: %v", i, err)
			}
		})
	}
	group.Wait()
	first := r.read(t, subject)
	if err := r.Store.Put(t.Context(), subject, ours, []byte("again")); !errors.Is(err, rolemailbox.ErrThere) {
		t.Errorf("a later put: %v", err)
	}
	if again := r.read(t, subject); again.Ref != first.Ref || !bytes.Equal(again.Body, first.Body) {
		t.Errorf("a later put made %+v of %+v", again, first)
	}
	if next := r.put(t, r.subject("a.b", "2"), "x"); first.Sequence != 1 || next.Sequence != 2 {
		t.Errorf("the copy has the sequence %d and the next one %d: a second copy was stored", first.Sequence, next.Sequence)
	}
	if err := r.Store.End(t.Context(), subject, first.Sequence); err != nil {
		t.Fatal(err)
	}
	if after := r.put(t, subject, "after"); string(after.Body) != "after" {
		t.Errorf("a put after the end left %+v", after)
	}
}

func endTakesOne(t *testing.T, r Rig) {
	subject := r.subject("a.b", "1")
	r.put(t, r.subject("a.b", "0"), "x")
	first := r.put(t, subject, "x")
	r.put(t, r.subject("a.b", "2"), "x")
	r.put(t, r.subject("a.c", "1"), "x")
	before := r.all(t)
	if err := r.Store.End(t.Context(), subject, first.Sequence); err != nil {
		t.Fatalf("an end: %v", err)
	}
	if left := r.all(t); len(left) != len(before)-1 || slices.Contains(left, subject) {
		t.Errorf("an end of %s left %q", subject, left)
	}
	if err := r.Store.End(t.Context(), subject, first.Sequence); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("the same end again: %v", err)
	}
	r.put(t, subject, "stored again")
	if err := r.Store.End(t.Context(), subject, first.Sequence); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("an old end of a copy that was stored again: %v", err)
	}
	if after := r.all(t); !slices.Equal(after, before) {
		t.Errorf("the store holds %q, want %q", after, before)
	}
}

func endIsExact(t *testing.T, r Rig) {
	copies := []string{r.subject("a.b", "1"), r.subject("a.b", "2"), r.subject("c.d", "1")}
	var last uint64
	for _, subject := range copies {
		last = r.put(t, subject, "x").Sequence
	}
	slices.Sort(copies)
	for _, request := range []struct {
		subject  string
		sequence uint64
	}{
		{"", last}, {">", last}, {r.Prefix + ">", last}, {r.subject("a.b", "*"), last},
		{r.subject("a.b", ">"), last}, {r.subject("*.b", "1"), last}, {r.subject("a.b", ""), last},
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
	boxes, err := r.box().Waiting(t.Context(), "")
	if err != nil || len(boxes) != 1 || boxes[0].Name != rolemailbox.Name(r.Prefix+"a.b") || boxes[0].Unreadable != 0 ||
		len(boxes[0].Copies) != 1 || boxes[0].Copies[0].Ref != good.Ref {
		t.Errorf("one copy and the operator's message: %+v, %v", boxes, err)
	}
	r.put(t, r.subject("a.b", "2"), "x")
	r.put(t, r.subject("a.bc", "3"), "x")
	r.put(t, r.subject("a.b.c", "4"), "x")
	want := []string{r.subject("a.b", "1"), r.subject("a.b", "2")}
	if got, err := r.Store.Subjects(t.Context(), rolemailbox.Name(r.Prefix+"a.b")); err != nil || !slices.Equal(got, want) {
		t.Errorf("a.b holds %q, %v; want %q", got, err, want)
	}
	if got := len(r.all(t)); got != 5 {
		t.Errorf("the store holds %d subjects, want 5", got)
	}
}

func strays(t *testing.T, r Rig) {
	good := r.put(t, r.subject("a.b", "1"), "x")
	r.put(t, r.barrier(), "hold")
	r.put(t, r.subject("a.b.c", "2"), "x")
	pulled := r.Pull(t)
	testwait.Eventually(t, "the pulled message to be stored on "+pulled, func() bool { return slices.Contains(r.all(t), pulled) })
	boxes, err := r.box().Waiting(t.Context(), "")
	if err != nil || len(boxes) != 2 || boxes[0].Name != "" || boxes[0].Foreign != 2 || boxes[0].Unreadable != 0 || len(boxes[1].Copies) != 1 || boxes[1].Copies[0].Ref != good.Ref {
		t.Errorf("the mailboxes are %+v, %v, want 2 messages of none and the one copy", boxes, err)
	}
	if left := r.all(t); !slices.Equal(left, []string{r.subject("a.b", "1"), r.barrier()}) {
		t.Errorf("the store holds %q, want the copy and the operator's message", left)
	}
	for _, none := range []string{r.Prefix + "a.b", r.subject("a.b", "1.2")} {
		if err := r.Store.End(t.Context(), none, 100); !errors.Is(err, rolemailbox.ErrGone) {
			t.Errorf("an end of %q, where nothing lies: %v", none, err)
		}
	}
	if got := r.read(t, r.subject("a.b", "1")); got.Ref != good.Ref {
		t.Errorf("the copy is %+v after them, and was %+v", got.Ref, good.Ref)
	}
}

func large(i int) []byte { return bytes.Repeat(fmt.Append(nil, i%10), 10_000) }

func fullStore(t *testing.T, r Rig) {
	var stored []rolemailbox.Ref
	for i := 0; ; i++ {
		subject := r.subject("a.b", fmt.Sprint(i))
		err := r.Store.Put(t.Context(), subject, nil, large(i))
		if errors.Is(err, rolemailbox.ErrFull) && i > 0 {
			break
		}
		if err != nil || i*len(large(i)) > Room {
			t.Fatalf("copy %d into a store with room for %d bytes: %v", i, Room, err)
		}
		stored = append(stored, r.read(t, subject).Ref)
	}
	for i, ref := range stored {
		if got := r.read(t, r.subject("a.b", fmt.Sprint(i))); got.Ref != ref || !bytes.Equal(got.Body, large(i)) {
			t.Errorf("copy %d changed in the full store: %+v", i, got.Ref)
		}
	}
	if err := r.Store.End(t.Context(), r.subject("a.b", "0"), stored[0].Sequence); err != nil {
		t.Fatalf("end a copy of the full store: %v", err)
	}
	r.put(t, r.subject("a.b", "new"), string(large(0)))
}

func (r Rig) aim(t *testing.T, answer string, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		r.Aim(t, subject, answer)
	}
	last := subjects[len(subjects)-1]
	testwait.Eventually(t, "the answer to be stored on "+last, func() bool { return slices.Contains(r.all(t), last) })
}

func aimed(t *testing.T, r Rig) {
	const name = "a.b"
	waits, empty := r.subject(name, "waits"), r.subject(name, "empty")
	before := r.put(t, waits, "waits")
	r.aim(t, NoCopy, waits, empty)
	if after := r.read(t, waits); after.Ref != before.Ref || string(after.Body) != "waits" {
		t.Errorf("the copy that waits is %+v after the answer, and was %+v", after, before)
	}
	for _, foreign := range []int{1, 0} {
		boxes, err := r.box().Waiting(t.Context(), rolemailbox.Name(r.Prefix+name))
		if err != nil || len(boxes) != 1 || boxes[0].Foreign != foreign || boxes[0].Unreadable != 0 || len(boxes[0].Copies) != 1 || boxes[0].Copies[0].Ref != before.Ref {
			t.Fatalf("the mailbox is %+v, %v, want the one copy and %d messages that were none", boxes, err, foreign)
		}
	}
	if got := r.put(t, empty, "lands"); string(got.Body) != "lands" {
		t.Errorf("the copy with the id of the answer is %+v", got)
	}
	box, to := r.box(), rolemailbox.Name(r.Prefix+name)
	for i, answer := range []string{NoCopy, WholeCopy, HiddenHeaders, NoHeader} {
		id := rolemailbox.ID(fmt.Sprintf("sent-%d", i))
		subject := r.subject(name, string(id))
		r.aim(t, answer, subject)
		if got, err := box.Find(t.Context(), to, id); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("the answer with %s counts as the copy %+v, %v", answer, got, err)
		}
		if err := box.Put(t.Context(), to, id, ours, []byte("lands")); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("put a copy where the answer with %s stands: %v", answer, err)
		}
		if _, err := box.Waiting(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if err := box.Put(t.Context(), to, id, ours, []byte("lands")); err != nil {
			t.Errorf("the same put once the answer with %s is deleted: %v", answer, err)
		}
		if got := r.read(t, subject); string(got.Body) != "lands" {
			t.Errorf("the put is a success, and the message there is %+v", got)
		}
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

	for _, c := range []rolemailbox.Copy{closed, bad} {
		subject := r.subject(name, string(c.ID))
		if got, err := r.Store.Read(t.Context(), subject); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("read %s: %+v, %v", c.ID, got, err)
		}
		if err := r.box().Put(t.Context(), rolemailbox.Name(r.Prefix+name), c.ID, ours, []byte("second")); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("put %s again: %v", c.ID, err)
		}
	}
	if err := r.Store.End(t.Context(), damaged, bad.Sequence); !errors.Is(err, rolemailbox.ErrUnreadable) {
		t.Errorf("end the damaged copy: %v", err)
	}
	probe := r.subject("other.box", "probe")
	r.aim(t, NoCopy, unopenable, damaged, probe)
	if err := r.Store.End(t.Context(), probe, r.read(t, probe).Sequence); err != nil {
		t.Fatal(err)
	}
	page, err := r.box().Page(t.Context(), rolemailbox.Name(r.Prefix+name), reader{}, noEnds{}, 0)
	if err != nil || len(page.Copies) != 1 || page.Copies[0].Ref != good.Ref || page.More || page.Next != good.Sequence {
		t.Errorf("the page around them: %+v, %v", page, err)
	}
	if after := r.all(t); !slices.Equal(after, before) {
		t.Errorf("the store holds %q, want %q", after, before)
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
	var got rolemailbox.Copy
	goOn := r.StandStill(t)
	began := time.Now()
	var group sync.WaitGroup
	for name, call := range map[string]func() error{
		"put":  func() error { return r.Store.Put(t.Context(), r.subject("a.b", "new"), nil, []byte("x")) },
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
	if got.Ref != want.Ref {
		t.Errorf("read %+v, want %+v", got.Ref, want.Ref)
	}
	if left := r.all(t); !slices.Equal(left, []string{kept, r.subject("a.b", "new")}) {
		t.Errorf("the store holds %q", left)
	}
	if next := r.put(t, r.subject("a.b", "next"), "x"); next.Sequence != ending.Sequence+2 {
		t.Errorf("the next copy has the sequence %d after %d: the put before it stored more than one", next.Sequence, ending.Sequence)
	}
}

func noLeader(t *testing.T, r Rig) {
	stays, ends := r.subject("a.b", "stays"), r.subject("a.b", "ends")
	kept := r.put(t, stays, "x")
	ending := r.put(t, ends, "x")
	calls := []struct {
		name string
		call func(context.Context) error
	}{
		{"put", func(ctx context.Context) error { return r.Store.Put(ctx, r.subject("a.b", "new"), nil, nil) }},
		{"read", func(ctx context.Context) error { _, err := r.Store.Read(ctx, stays); return err }},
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
		if err := c.call(t.Context()); err != nil && !errors.Is(err, rolemailbox.ErrThere) {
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

func (reader) MayAct(context.Context) error                                { return nil }
func (reader) MaySee(context.Context, rolemailbox.Copy) rolemailbox.Answer { return rolemailbox.Yes }

type noEnds struct{}

func (noEnds) Decide(_ context.Context, c rolemailbox.Copy, e rolemailbox.End) (rolemailbox.End, error) {
	e.Sequence = c.Sequence
	return e, nil
}

func (noEnds) Stands(context.Context, rolemailbox.Ref) (rolemailbox.End, bool, error) {
	return rolemailbox.End{}, false, nil
}

func (noEnds) Tell(context.Context, rolemailbox.Copy, rolemailbox.End) error    { return nil }
func (noEnds) NoteGap(context.Context, rolemailbox.Copy, rolemailbox.End) error { return nil }
