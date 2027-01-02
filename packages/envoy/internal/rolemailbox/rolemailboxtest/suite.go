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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Room is the number of bytes that each part of a store under test holds. NATS cuts a stream of this size into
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
// answer on a subject. Barriers puts into each part what may lie there beside the copies: the message of a hold,
// and in a store with real subjects one of a cutoff. Stray puts messages into the store that lie where no copy
// does, one of them with the header of ours, and says under which subjects. Stored lists the subject of every
// message as it lies in the store, those of Barriers too. CutOff writes a cutoff of a group over the last one into each
// part, as a mover does.
type Rig struct {
	Store      rolemailbox.Store
	Others     []rolemailbox.Store
	Break      func(t *testing.T, unopenable, damaged string) (mend func())
	Aim        func(t *testing.T, subject, answer string)
	Barriers   func(t *testing.T)
	Stray      func(t *testing.T, ours map[string]string) (foreign []string, own string)
	Stored     func(t *testing.T) []string
	CutOff     func(t *testing.T, group contracts.CutoffGroup, number uint64)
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
		{"a cutoff refuses what was written before it", cutOff},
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

func (r Rig) subject(owner, id string) string { return mailbox(owner) + "." + id }

func mailbox(owner string) string { return native.RoleMailboxPrefix + owner }

func beside(project, role string) string {
	for i := 0; ; i++ {
		other := fmt.Sprintf("other%d", i)
		if topology.RoleMailStreamOf(other, "box") == topology.RoleMailStreamOf(project, role) {
			return other + ".box"
		}
	}
}

var ours = map[string]string{"Envoy-Role-Record": "record"}

func (r Rig) put(t *testing.T, subject, body string) rolemailbox.Copy {
	t.Helper()
	if err := r.Store.Put(t.Context(), subject, ours, []byte(body), rolemailbox.Cutoff{}); err != nil {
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
	subjects, err := every(t.Context(), r.Store)
	if err != nil {
		t.Fatalf("list the store: %v", err)
	}
	return subjects
}

func every(ctx context.Context, store rolemailbox.Store) ([]string, error) {
	var subjects []string
	var failed []error
	for _, part := range store.Parts(ctx) {
		subjects, failed = append(subjects, part.Subjects...), append(failed, part.Err)
	}
	slices.Sort(subjects)
	return subjects, errors.Join(failed...)
}

func (r Rig) box() *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: r.Store, Now: time.Now, MaxAge: 72 * time.Hour, PageBytes: Room,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
		Note: func(c rolemailbox.Copy) (string, error) {
			if c.Meta["Envoy-Role-Record"] == "" {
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
		{Body: every, Meta: map[string]string{"Envoy-Role-Record": `{"projects":["ACME","ÅNGSTRÖM"]}`, "envoy-lower": "a: b"}},
		{},
	} {
		subject := r.subject("a.b", fmt.Sprint(i))
		before := time.Now().Add(-time.Second)
		if err := r.Store.Put(t.Context(), subject, c.Meta, c.Body, rolemailbox.Cutoff{}); err != nil {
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
	identities := map[string]bool{}
	for _, owner := range []string{"a.b", "a.c", "other.box", "ACME.three"} {
		of := rolemailbox.Name(mailbox(owner))
		identity, err := r.Store.Identity(t.Context(), of)
		if again, _ := r.Store.Identity(t.Context(), of); err != nil || identity == "" || again != identity {
			t.Errorf("the part of %s calls itself %q, then %q, %v", owner, identity, again, err)
		}
		identities[identity] = true
	}
	if len(identities) != int(topology.RoleMailStreams) {
		t.Errorf("mailboxes in %d parts name the parts %v", topology.RoleMailStreams, identities)
	}
}

func secondCopy(t *testing.T, r Rig) {
	subject := r.subject("a.b", "1")
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			err := r.Others[i%len(r.Others)].Put(t.Context(), subject, nil, fmt.Append(nil, i), rolemailbox.Cutoff{})
			if err != nil && !errors.Is(err, rolemailbox.ErrThere) && !errors.Is(err, rolemailbox.ErrTryAgain) {
				t.Errorf("put %d of 40 at once: %v", i, err)
			}
		})
	}
	group.Wait()
	first := r.read(t, subject)
	if err := r.Store.Put(t.Context(), subject, ours, []byte("again"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrThere) {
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

func cutOff(t *testing.T, r Rig) {
	of := rolemailbox.Name(mailbox("a.b"))
	stands := func(group contracts.CutoffGroup, number uint64) rolemailbox.Cutoff {
		t.Helper()
		got, err := r.Store.Cutoff(t.Context(), of, group)
		if err != nil || got.Group != group || got.Number != number {
			t.Fatalf("the cutoff of %s is %+v (%v), want the number %d", group, got, err, number)
		}
		return got
	}
	put := func(id string, read rolemailbox.Cutoff) error {
		return r.Store.Put(t.Context(), r.subject("a.b", id), ours, []byte(id), read)
	}
	rest, before := stands(contracts.CutoffRest, 0), stands(contracts.CutoffSmall, 0)
	if before.Sequence != 0 {
		t.Errorf("where none stands the cutoff is %+v, want no sequence", before)
	}
	if err := put("0", before); err != nil {
		t.Errorf("a put where none stands: %v", err)
	}
	for _, number := range []uint64{7, 9} {
		r.CutOff(t, contracts.CutoffSmall, number)
		late := fmt.Sprint("late-", number)
		if err := put(late, before); !errors.Is(err, rolemailbox.ErrCutOff) {
			t.Errorf("a put that arrives after cutoff %d: %v, want %v", number, err, rolemailbox.ErrCutOff)
		}
		if got, err := r.Store.Read(t.Context(), r.subject("a.b", late)); !errors.Is(err, rolemailbox.ErrGone) {
			t.Errorf("the refused put left %+v (%v)", got, err)
		}
		if err := put(fmt.Sprint("rest-", number), rest); err != nil {
			t.Errorf("a put of the other group after cutoff %d: %v", number, err)
		}
		before = stands(contracts.CutoffSmall, number)
		if err := put(late, before); err != nil {
			t.Errorf("the same put once it has read cutoff %d: %v", number, err)
		}
		if err := put(late, before); !errors.Is(err, rolemailbox.ErrThere) {
			t.Errorf("a second put: %v, want %v", err, rolemailbox.ErrThere)
		}
	}
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			if err := r.Others[i%len(r.Others)].Put(t.Context(), r.subject("a.b", fmt.Sprint("at-once-", i)), ours, nil, before); err != nil {
				t.Errorf("put %d of 40 at once on one cutoff: %v", i, err)
			}
		})
	}
	group.Wait()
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
	var last uint64
	for _, subject := range []string{r.subject("c.d", "1"), r.subject("a.b", "1"), r.subject("a.b", "2")} {
		last = r.put(t, subject, "x").Sequence
	}
	r.Barriers(t)
	stored := r.Stored(t)
	for _, request := range []struct {
		subject  string
		sequence uint64
	}{
		{"", last}, {">", last}, {mailbox(">"), last}, {mailbox("a.b"), last}, {r.subject("a.b", "*"), last},
		{r.subject("a.b", ">"), last}, {r.subject("*.b", "1"), last}, {r.subject("a.b", ""), last}, {r.subject("a.b", "1.2"), last}, {mailbox("hold.barrier"), last},
		{r.subject("a.b", "1"), 0},
	} {
		if err := r.Store.End(t.Context(), request.subject, request.sequence); !errors.Is(err, rolemailbox.ErrInvalid) {
			t.Errorf("an end of %q at %d: %v", request.subject, request.sequence, err)
		}
		if left := r.Stored(t); !slices.Equal(left, stored) {
			t.Fatalf("an end of %q at %d left %q", request.subject, request.sequence, left)
		}
	}
}

func listing(t *testing.T, r Rig) {
	r.Barriers(t)
	if stored := r.Stored(t); len(stored) < int(topology.RoleMailStreams) || len(r.all(t)) != 0 {
		t.Fatalf("with a barrier in each of the %d parts the store holds %q, and lists %q as copies", topology.RoleMailStreams, stored, r.all(t))
	}
	good := r.put(t, r.subject("a.b", "1"), "x")
	boxes, _, err := r.box().All(t.Context())
	if err != nil || len(boxes) != 1 || boxes[0].Name != rolemailbox.Name(mailbox("a.b")) || boxes[0].Unreadable != 0 ||
		len(boxes[0].Copies) != 1 || boxes[0].Copies[0].Ref != good.Ref {
		t.Errorf("one copy and the barriers: %+v, %v", boxes, err)
	}
	r.put(t, r.subject("a.b", "2"), "x")
	r.put(t, r.subject("a.bc", "3"), "x")
	long := len(r.Stored(t))
	r.Aim(t, r.subject("a.b.c", "4"), NoCopy)
	testwait.Eventually(t, "the message of too many words to be stored", func() bool { return len(r.Stored(t)) > long })
	want := []string{r.subject("a.b", "1"), r.subject("a.b", "2")}
	if got, err := r.Store.Subjects(t.Context(), rolemailbox.Name(mailbox("a.b"))); err != nil || !slices.Equal(got, want) {
		t.Errorf("a.b holds %q, %v; want %q", got, err, want)
	}
	if got := r.all(t); !slices.Equal(got, append(want, r.subject("a.bc", "3"))) {
		t.Errorf("the store lists the copies %q", got)
	}
}

func strays(t *testing.T, r Rig) {
	good := r.put(t, r.subject("a.b", "1"), "x")
	r.Barriers(t)
	kept := r.Stored(t)
	foreign, own := r.Stray(t, ours)
	kept = slices.Sorted(slices.Values(append(kept, own)))
	testwait.Eventually(t, fmt.Sprintf("the strays to be stored under %q and %q", foreign, own), func() bool {
		return len(r.Stored(t)) == len(kept)+len(foreign)
	})
	for _, deleted := range []int{len(foreign), 0} {
		boxes, strays, err := r.box().All(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(boxes) != 1 || boxes[0].Name != rolemailbox.Name(mailbox("a.b")) || boxes[0].Foreign != 0 || len(boxes[0].Copies) != 1 || boxes[0].Copies[0].Ref != good.Ref {
			t.Errorf("the mailboxes are %+v, want the one copy", boxes)
		}
		if strays != (rolemailbox.Strays{Foreign: deleted, Unreadable: 1}) {
			t.Errorf("the strays are %+v, want %d deleted and the one with our header", strays, deleted)
		}
		if left := r.Stored(t); !slices.Equal(left, kept) {
			t.Errorf("the store holds %q, want %q", left, kept)
		}
	}
	no := func(rolemailbox.Copy) bool { return false }
	for part := range r.Store.Parts(t.Context()) {
		if err := r.Store.EndStray(t.Context(), part, foreign[0], no); !errors.Is(err, rolemailbox.ErrGone) {
			t.Errorf("an end of the stray %q, which is gone, in part %d: %v", foreign[0], part, err)
		}
	}
	if err := r.Store.EndStray(t.Context(), 0, native.RoleMailboxPrefix+">", no); !errors.Is(err, rolemailbox.ErrInvalid) {
		t.Errorf("an end of every stray at once: %v", err)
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
		err := r.Store.Put(t.Context(), subject, nil, large(i), rolemailbox.Cutoff{})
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
		boxes, err := r.box().Waiting(t.Context(), rolemailbox.Name(mailbox(name)))
		if err != nil || len(boxes) != 1 || boxes[0].Foreign != foreign || boxes[0].Unreadable != 0 || len(boxes[0].Copies) != 1 || boxes[0].Copies[0].Ref != before.Ref {
			t.Fatalf("the mailbox is %+v, %v, want the one copy and %d messages that were none", boxes, err, foreign)
		}
	}
	if got := r.put(t, empty, "lands"); string(got.Body) != "lands" {
		t.Errorf("the copy with the id of the answer is %+v", got)
	}
	box, to := r.box(), rolemailbox.Name(mailbox(name))
	for i, answer := range []string{NoCopy, WholeCopy, HiddenHeaders, NoHeader} {
		id := rolemailbox.ID(fmt.Sprintf("sent-%d", i))
		subject := r.subject(name, string(id))
		r.aim(t, answer, subject)
		if got, err := box.Find(t.Context(), to, id); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("the answer with %s counts as the copy %+v, %v", answer, got, err)
		}
		if _, err := box.Put(t.Context(), to, id, ours, []byte("lands"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrTryAgain) {
			t.Errorf("put a copy where the answer with %s stands: %v", answer, err)
		}
		if _, _, err := box.All(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := box.Put(t.Context(), to, id, ours, []byte("lands"), rolemailbox.Cutoff{}); err != nil {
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
	filler := beside("a", "b")
	fill := func(from int) {
		for i := range 4 {
			r.put(t, r.subject(filler, fmt.Sprint(from+i)), strings.Repeat("f", 10_000))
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
		if _, err := r.box().Put(t.Context(), rolemailbox.Name(mailbox(name)), c.ID, ours, []byte("second"), rolemailbox.Cutoff{}); !errors.Is(err, rolemailbox.ErrUnreadable) {
			t.Errorf("put %s again: %v", c.ID, err)
		}
	}
	if err := r.Store.End(t.Context(), damaged, bad.Sequence); !errors.Is(err, rolemailbox.ErrUnreadable) {
		t.Errorf("end the damaged copy: %v", err)
	}
	probe := r.subject(filler, "probe")
	r.aim(t, NoCopy, unopenable, damaged, probe)
	if err := r.Store.End(t.Context(), probe, r.read(t, probe).Sequence); err != nil {
		t.Fatal(err)
	}
	page, err := r.box().Page(t.Context(), rolemailbox.Name(mailbox(name)), reader{}, noEnds{}, 0, 0)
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
		"put": func() error {
			return r.Store.Put(t.Context(), r.subject("a.b", "new"), nil, []byte("x"), rolemailbox.Cutoff{})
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
		{"put", func(ctx context.Context) error {
			return r.Store.Put(ctx, r.subject("a.b", "new"), nil, nil, rolemailbox.Cutoff{})
		}},
		{"read", func(ctx context.Context) error { _, err := r.Store.Read(ctx, stays); return err }},
		{"all subjects", func(ctx context.Context) error { _, err := every(ctx, r.Store); return err }},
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
