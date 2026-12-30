//go:build linux

package fencetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (a answer) String() string {
	if a.code != 0 {
		return fmt.Sprintf("refused %d %q", a.code, a.description)
	}
	if a.duplicate {
		return fmt.Sprintf("duplicate of sequence %d", a.seq)
	}
	return fmt.Sprintf("stored at %d", a.seq)
}

func want(t *testing.T, what string, got answer, code int) {
	t.Helper()
	row("%s: %s", what, got)
	if got.code != code {
		t.Errorf("UNEXPECTED %s: %s, want code %d", what, got, code)
	}
}

func (h *hub) settledOnce(t *testing.T, conn *nats.Conn, msg *nats.Msg) answer {
	t.Helper()
	for {
		if got := once(t, conn, msg); got.code != codeBusy {
			return got
		}
		time.Sleep(time.Millisecond)
	}
}

func TestQ1Works(t *testing.T) {
	h := startHub(t, 0)
	h.fresh(t, logConfig())
	f := h.cutoffs(t, 1)[0]
	first := f.seq.Load()
	row("q1 cutoff 1 stored at %d", first)
	for i := range h.members {
		want(t, fmt.Sprintf("q1 through %s, names the current cutoff %d", h.members[i].name, first), h.settledOnce(t, h.conns[i], message(roleSubject(i), fmt.Sprintf("q1-a-%d", i), f.subject, first)), 0)
	}
	h.writeCutoff(t, h.conns[1], f)
	second := f.seq.Load()
	row("q1 cutoff 2 stored at %d by compare and set on %d", second, first)
	for i := range h.members {
		want(t, fmt.Sprintf("q1 through %s, names the old cutoff %d", h.members[i].name, first), h.settledOnce(t, h.conns[i], message(roleSubject(i), fmt.Sprintf("q1-b-%d", i), f.subject, first)), codeStale)
		want(t, fmt.Sprintf("q1 through %s, names the current cutoff %d", h.members[i].name, second), h.settledOnce(t, h.conns[i], message(roleSubject(i), fmt.Sprintf("q1-c-%d", i), f.subject, second)), 0)
	}
	want(t, "q1 a third cutoff by compare and set on the first", h.settledOnce(t, h.conns[2], message(f.subject, "q1-third", f.subject, first)), codeStale)

	codes := map[int]int{}
	for i := range scaled(200, 20) {
		var both sync.WaitGroup
		answers := make([]answer, 2)
		on := f.seq.Load()
		for j := range 2 {
			both.Go(func() {
				answers[j] = once(t, h.conns[j], message(roleSubject(j), fmt.Sprintf("q1-pair-%d-%d", i, j), f.subject, on))
			})
		}
		both.Wait()
		for _, a := range answers {
			codes[a.code]++
		}
	}
	row("q1 pairs of sends on the current cutoff at the same moment, no second try, answers by code (0 is stored): %v", codes)
	h.audit(t, "q1", nil, []*cutoff{f}, true)
}

func TestQ5MissingAndSameID(t *testing.T) {
	h := startHub(t, 0)
	for _, config := range []*nats.StreamConfig{logConfig(), mailConfig()} {
		h.fresh(t, config)
		name := "q5 " + config.Name
		mail := config.Name == native.RoleMailboxStream
		subject := logCutoffs + "0"
		if mail {
			subject = mailCutoffs + "0"
		}
		send := func(i int, id string, on uint64) answer {
			to, msgID := h.address(i, id)
			return h.settledOnce(t, h.conns[i%3], message(to, msgID, subject, on))
		}
		for i := range 3 {
			want(t, name+": no cutoff was ever written, condition 0", send(i, fmt.Sprintf("none-%d", i), 0), 0)
		}
		want(t, name+": no cutoff was ever written, condition 7", send(0, "none-7", 7), codeStale)
		first := h.settledOnce(t, h.conns[0], message(subject, "c1", subject, 0))
		want(t, name+": cutoff 1 on condition 0", first, 0)
		for i := range 3 {
			want(t, name+": cutoff 1 is there, condition 0", send(i, fmt.Sprintf("zero-%d", i), 0), codeStale)
		}
		want(t, name+": cutoff 1 is there, condition cutoff 1", send(0, "one", first.seq), 0)

		again := h.settledOnce(t, h.conns[1], message(subject, "c2", subject, first.seq))
		second := again
		if mail {
			want(t, name+": a second cutoff on the SAME subject, compare and set on cutoff 1", again, codeStoreFull)
			rollup := message(subject, "c2r", subject, first.seq)
			rollup.Header.Set("Nats-Rollup", "sub")
			got := h.settledOnce(t, h.conns[1], rollup)
			row("%s: the same with the header Nats-Rollup: sub: %s", name, got)
		} else {
			want(t, name+": cutoff 2 on condition cutoff 1", again, 0)
			if err := h.js(t, 0).DeleteMsg(h.stream, second.seq); err != nil {
				t.Fatal(err)
			}
			row("%s: cutoff 2 (sequence %d) deleted, cutoff 1 (sequence %d) still in the stream", name, second.seq, first.seq)
			want(t, name+": names the deleted cutoff 2", send(0, "deleted-2", second.seq), codeStale)
			row("%s: names the older cutoff 1 after cutoff 2 was deleted: %s", name, send(1, "older-1", first.seq))
		}
		if err := h.js(t, 0).DeleteMsg(h.stream, first.seq); err != nil {
			t.Fatal(err)
		}
		row("%s: every cutoff deleted", name)
		for i := range 3 {
			want(t, name+": deleted, names cutoff 1", send(i, fmt.Sprintf("gone-%d", i), first.seq), codeStale)
			want(t, name+": deleted, condition 0", send(i, fmt.Sprintf("gone-zero-%d", i), 0), 0)
		}
		if mail {
			next := h.settledOnce(t, h.conns[1], message(subject, "c2b", subject, 0))
			want(t, name+": cutoff 2 on the same subject after the delete, condition 0", next, 0)
			want(t, name+": names cutoff 1 after delete and write", send(0, "after-delete", first.seq), codeStale)
			want(t, name+": condition 0 after delete and write", send(0, "after-delete-0", 0), codeStale)
		}
		if !mail {
			next := h.settledOnce(t, h.conns[1], message(subject, "c3", subject, 0))
			want(t, name+": cutoff 3 after the delete, condition 0", next, 0)
			h.sameID(t, name, subject, next.seq)
		}
	}
}

func (h *hub) sameID(t *testing.T, name, subject string, first uint64) {
	t.Helper()
	send := func(i int, id string, on uint64) answer {
		return h.settledOnce(t, h.conns[i%3], message(roleSubject(7), id, subject, on))
	}
	x := send(0, "X", first)
	want(t, fmt.Sprintf("%s same id: X with cutoff %d, answer thrown away", name, first), x, 0)
	second := h.settledOnce(t, h.conns[1], message(subject, "same-id-c2", subject, first))
	want(t, name+" same id: a new cutoff", second, 0)
	for i := range 3 {
		h.lead(t, i)
		for _, on := range []uint64{second.seq, first} {
			got := send(i, "X", on)
			want(t, fmt.Sprintf("%s same id, leader %s: X again with cutoff %d", name, h.members[i].name, on), got, 0)
			if !got.duplicate || got.seq != x.seq {
				t.Errorf("UNEXPECTED X again: %s, want a duplicate of %d", got, x.seq)
			}
		}
		want(t, fmt.Sprintf("%s same id, leader %s: Y, never stored, with the old cutoff %d", name, h.members[i].name, first), send(i, "Y", first), codeStale)
	}
	y := send(0, "Y", second.seq)
	want(t, name+" same id: Y, refused before, with the new cutoff", y, 0)
}

type pairs struct {
	first, last, other     map[string]int
	busy, unanswered       int
	twoStored, noneStored  int
	before, refused, after int
}

func newPairs() *pairs {
	return &pairs{first: map[string]int{}, last: map[string]int{}, other: map[string]int{}}
}

func (p *pairs) add(got pushed) {
	p.first[strconv.Itoa(got.first.code)]++
	p.last[strconv.Itoa(got.last.code)]++
	p.busy += got.busy
	p.unanswered += got.unanswered
	for what, n := range got.other {
		p.other[what] += n
	}
}

func (p *pairs) String() string {
	return fmt.Sprintf("first answers by code (0 is stored, -1 none) %v, last answers by code %v, answers 10164=%d, tries with no answer=%d, other %v", p.first, p.last, p.busy, p.unanswered, p.other)
}

func (h *hub) together(t *testing.T, moving bool, each ...func()) {
	t.Helper()
	if moving {
		h.settled(t)
		each = append(each, func() {
			time.Sleep(rand.N(1500 * time.Microsecond))
			_, _ = h.conns[2].Request("$JS.API.STREAM.LEADER.STEPDOWN."+h.stream, nil, tryTimeout)
		})
	}
	start := make(chan struct{})
	var all sync.WaitGroup
	for i, do := range each {
		all.Go(func() {
			<-start
			if moving && i < 2 {
				time.Sleep(rand.N(1500 * time.Microsecond))
			}
			do()
		})
	}
	close(start)
	all.Wait()
}

func (h *hub) copySubject(id string) string {
	subject, _ := h.address(1, id)
	return subject
}

func (h *hub) mailboxPairs(t *testing.T, f *cutoff, moving bool) {
	t.Helper()
	label := fmt.Sprintf("mailbox pairs, leader steps down in each round: %t", moving)
	rounds := scaled(200, 15)

	race := newPairs()
	for i := range rounds {
		old := f.seq.Load()
		var copied pushed
		var wrote *outcome
		h.together(t, moving,
			func() {
				copied = h.push(h.conns[i%3], message(h.copySubject(fmt.Sprintf("race-%t-%d", moving, i)), "", f.on(), old))
			},
			func() { wrote = h.writeCutoff(t, h.conns[(i+1)%3], f) })
		race.add(copied)
		switch {
		case copied.last.code == codeStale:
			race.refused++
		case copied.last.code == 0 && copied.last.seq < wrote.seq:
			race.before++
		case copied.last.code == 0:
			race.after++
			t.Errorf("LANDED LATE %s: a copy that names %d is at %d, the new cutoff at %d", label, old, copied.last.seq, wrote.seq)
		}
	}
	row("%s (1) %d rounds of a copy and a new cutoff at the same moment through two servers: stored before the cutoff=%d, refused=%d, STORED AFTER THE NEW CUTOFF=%d | the copy's %s", label, rounds, race.before, race.refused, race.after, race)

	twins := newPairs()
	on := f.seq.Load()
	for i := range rounds {
		subject := h.copySubject(fmt.Sprintf("twin-%t-%d", moving, i))
		got := make([]pushed, 2)
		h.together(t, moving,
			func() { got[0] = h.push(h.conns[i%3], message(subject, "", f.on(), on)) },
			func() { got[1] = h.push(h.conns[(i+1)%3], message(subject, "", f.on(), on)) })
		stored := 0
		for _, one := range got {
			twins.add(one)
			if one.last.code == 0 {
				stored++
			}
		}
		if stored > 1 {
			twins.twoStored++
			t.Errorf("STORED TWICE %s: %s at %d and %d", label, subject, got[0].last.seq, got[1].last.seq)
		}
		if stored == 0 {
			twins.noneStored++
		}
	}
	row("%s (2) %d rounds of two writes of one copy subject at the same moment through two servers: both answered as stored=%d, neither answered as stored=%d | %s", label, rounds, twins.twoStored, twins.noneStored, twins)
	h.audit(t, label, nil, []*cutoff{f}, true)
}

func TestMailbox(t *testing.T) {
	h := startHub(t, 0)
	h.fresh(t, mailConfig())
	f := h.cutoffs(t, 1)[0]
	first := f.seq.Load()
	row("mailbox: cutoff 1 on %s at %d, every condition names %s", f.at(1), first, f.on())
	copyTo := func(i int, id string, on uint64) answer {
		return h.settledOnce(t, h.conns[i], message(h.copySubject(id), "", f.on(), on))
	}
	want(t, "mailbox: a copy on the current cutoff", copyTo(0, "one", first), 0)
	for i := range h.members {
		want(t, "mailbox: the same copy subject again through "+h.members[i].name, copyTo(i, "one", first), codeStoreFull)
	}
	second := h.settledOnce(t, h.conns[1], message(f.at(2), "", f.on(), first))
	want(t, "mailbox: cutoff 2 on "+f.at(2), second, 0)
	f.wrote(second.seq)
	both := func(when string) {
		for i := range h.members {
			through := " through " + h.members[i].name
			want(t, "mailbox "+when+": a new copy names cutoff 2"+through, copyTo(i, fmt.Sprintf("%s-new-%d", when[:3], i), second.seq), 0)
			want(t, "mailbox "+when+": a new copy names cutoff 1"+through, copyTo(i, fmt.Sprintf("%s-old-%d", when[:3], i), first), codeStale)
			want(t, "mailbox "+when+": a new copy says none"+through, copyTo(i, fmt.Sprintf("%s-none-%d", when[:3], i), 0), codeStale)
		}
		want(t, "mailbox "+when+": a copy that is there, names cutoff 2", copyTo(0, "one", second.seq), codeStoreFull)
		want(t, "mailbox "+when+": a copy that is there, names cutoff 1", copyTo(0, "one", first), codeStale)
	}
	both("while cutoff 1 and 2 are there")
	deleted := &outcome{}
	h.deleteCutoff(h.conns[2], f.at(1), first, deleted)
	row("mailbox (5): cutoff 1 deleted by its subject and sequence, notes %v", deleted.other)
	both("after cutoff 1 was deleted")

	h.mailboxPairs(t, f, false)
	h.mailboxPairs(t, f, true)

	l := load{label: "mail", cutoffs: []*cutoff{f}, again: random}
	stop := h.keepWriting(t, f, 250*time.Millisecond)
	sent, span := h.steady(50, time.Duration(scaled(20, 3))*time.Second, l)
	cutoffs := stop()
	row("mailbox steady 50/s, a new cutoff each 250 ms, the older one deleted: %s in %.1f s", sent, span.Seconds())
	row("mailbox the cutoffs' own writes: %s", cutoffs)
	h.audit(t, "mailbox steady", sent, []*cutoff{f}, true)

	full := mailConfig()
	full.MaxBytes = 20_000
	h.fresh(t, full)
	var got answer
	for i := range 20 {
		if got = once(t, h.conns[0], message(h.copySubject(fmt.Sprintf("full-%d", i)), "", "", 0)); got.code != 0 {
			break
		}
	}
	want(t, "mailbox: a stream at its max_bytes, the same code as for a copy that is there", got, codeStoreFull)
}

func (h *hub) fill(t *testing.T, n int, name string) {
	t.Helper()
	from := time.Now()
	var all sync.WaitGroup
	for w := range 30 {
		all.Go(func() {
			for i := w; i < n; i += 30 {
				to, id := h.address(i%roles, fmt.Sprintf("%s-%d", name, i))
				if got := h.push(h.conns[i%3], message(to, id, "", 0)); got.last.code != 0 {
					t.Errorf("fill %d: %s", i, got.last)
				}
			}
		})
	}
	all.Wait()
	row("%s: %d messages stored in %.1f s", name, n, time.Since(from).Seconds())
}

func TestDepth(t *testing.T) {
	h := startHub(t, 0)
	deep := scaled(60_000, 1500)
	idle := time.Duration(scaled(150, 1)) * time.Second
	for _, config := range []*nats.StreamConfig{mailConfig(), logConfig()} {
		for _, where := range []string{"no other messages", "after the cutoff", "before the cutoff"} {
			h.fresh(t, config)
			label := fmt.Sprintf("depth %s, %d messages %s", config.Name, deep, where)
			if where == "no other messages" {
				label = "depth " + config.Name + ", " + where
			}
			if where == "before the cutoff" {
				h.fill(t, deep, "before")
			}
			f := h.cutoffs(t, 1)[0]
			h.writeCutoff(t, h.conns[0], f)
			if where == "after the cutoff" {
				h.fill(t, deep, "after")
			}
			h.settled(t)
			one := func(id string, l load) outcomes {
				var out outcomes
				for i := range scaled(300, 20) {
					out = append(out, h.send(i%3, i%roles, fmt.Sprintf("%s-%d", id, i), l, time.Now()))
				}
				return out
			}
			with := load{cutoffs: []*cutoff{f}, again: random}
			row("%s | no condition, one after another | %s", label, one("bare", load{again: random}))
			row("%s | with the condition, one after another | %s", label, one("with", with))
			if where == "no other messages" {
				h.audit(t, label, nil, []*cutoff{f}, false)
				continue
			}
			time.Sleep(idle)
			row("%s | with the condition, the FIRST after %s with no write | %s", label, idle, outcomes{h.send(0, 0, "cold", with, time.Now())})
			row("%s | with the condition, the ones after it | %s", label, one("warm", with))
			time.Sleep(idle)
			row("%s | no condition, the FIRST after %s with no write | %s", label, idle, outcomes{h.send(0, 0, "cold-bare", load{again: random}, time.Now())})
			h.audit(t, label, nil, []*cutoff{f}, false)
		}
	}
}

func (h *hub) blockWith(t *testing.T, i int, subject string) string {
	t.Helper()
	blocks, err := filepath.Glob(filepath.Join(h.members[i].dir, "jetstream", "$G", "streams", h.stream, "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range blocks {
		data, err := os.ReadFile(block)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(subject)) {
			row("unopenable: %s of %s holds %s, %d blocks in all", filepath.Base(block), h.members[i].name, subject, len(blocks))
			return block
		}
	}
	t.Fatalf("no block of %q holds %s", blocks, subject)
	return ""
}

func TestUnopenableBlock(t *testing.T) {
	h := startHub(t, 0)
	for _, config := range []*nats.StreamConfig{logConfig(), mailConfig()} {
		config.MaxBytes = 100_000
		h.fresh(t, config)
		f := h.cutoffs(t, 1)[0]
		for i := range 20 {
			to, id := h.address(i, fmt.Sprintf("filler-%d", i))
			if got := h.push(h.conns[0], message(to, id, "", 0)); got.last.code != 0 {
				t.Fatalf("filler %d: %s", i, got.last)
			}
		}
		down := h.victim(t, false, 0)
		block := h.blockWith(t, down, f.at(1))
		h.members[down].restart(t, func() {
			if os.Geteuid() == 0 {
				return
			}
			if err := os.Chmod(block, 0); err != nil {
				t.Fatal(err)
			}
		})
		if os.Geteuid() == 0 {
			if err := os.Rename(block, block+".away"); err != nil {
				t.Fatal(err)
			}
		}
		_, err := os.ReadFile(block)
		row("unopenable: %s restarted, a read of its block says: %v", h.members[down].name, err)
		h.lead(t, down)
		name := fmt.Sprintf("unopenable %s, the leader %s cannot open the cutoff's block", config.Name, h.members[down].name)
		send := func(id string, on uint64) answer {
			to, msgID := h.address(1, id)
			return h.settledOnce(t, h.conns[(down+1)%3], message(to, msgID, f.on(), on))
		}
		row("%s: names the cutoff %d: %s", name, f.seq.Load(), send("named", f.seq.Load()))
		none := send("none", 0)
		row("%s: says none (condition 0): %s", name, none)
		if none.code == 0 {
			row("%s: A WRITE THAT SAYS NONE IS STORED at %d, after the cutoff at %d", name, none.seq, f.seq.Load())
		}
		next := h.settledOnce(t, h.conns[(down+1)%3], message(f.at(2), "", f.on(), 0))
		row("%s: a second cutoff that says none is there: %s", name, next)
		h.lead(t, (down+1)%3)
		row("unopenable %s, a leader that can open it, %s: names the cutoff: %s", config.Name, h.members[(down+1)%3].name, send("healthy", f.seq.Load()))
		row("unopenable %s, a leader that can open it, %s: says none: %s", config.Name, h.members[(down+1)%3].name, send("healthy-none", 0))
		if os.Geteuid() == 0 {
			_ = os.Rename(block+".away", block)
		} else {
			_ = os.Chmod(block, 0o640)
		}
	}
}

func (h *hub) keepWriting(t *testing.T, f *cutoff, every time.Duration) func() outcomes {
	t.Helper()
	conn := h.connect(t, h.members[0])
	return h.keepWritingBy(t, conn, f, every)
}

func (h *hub) keepWritingBy(t *testing.T, conn *nats.Conn, f *cutoff, every time.Duration) func() outcomes {
	done := make(chan struct{})
	ended := make(chan struct{})
	var out outcomes
	go func() {
		defer close(ended)
		for {
			select {
			case <-done:
				return
			case <-time.After(every):
				out = append(out, h.writeCutoff(t, conn, f))
			}
		}
	}()
	return func() outcomes {
		close(done)
		<-ended
		conn.Close()
		return out
	}
}

func TestAccounts(t *testing.T) {
	h := startHub(t, 0, twoAccounts)
	for _, config := range []*nats.StreamConfig{logConfig(), mailConfig()} {
		h.fresh(t, config)
		f := h.cutoffs(t, 1)[0]
		first := f.seq.Load()
		h.writeCutoff(t, h.conns[0], f)
		for i, m := range h.members {
			sender := h.connect(t, m, nats.UserInfo("clients", "clients"))
			name := fmt.Sprintf("accounts %s, sender in CLIENTS through %s", config.Name, m.name)
			to, id := h.address(i, fmt.Sprintf("a-%d", i))
			want(t, name+", names the old cutoff", h.settledOnce(t, sender, message(to, id, f.on(), first)), codeStale)
			want(t, name+", names the current cutoff", h.settledOnce(t, sender, message(to, id, f.on(), f.seq.Load())), 0)
			got := h.settledOnce(t, sender, message(to, id, f.on(), f.seq.Load()))
			if id == "" {
				want(t, name+", the same copy again", got, codeStoreFull)
			} else {
				want(t, name+", the same id again", got, 0)
				if !got.duplicate {
					t.Errorf("UNEXPECTED the same id again: %s", got)
				}
			}
			codes := map[int]int{}
			var mu sync.Mutex
			var all sync.WaitGroup
			for j := range 50 {
				all.Go(func() {
					to, id := h.address(j, fmt.Sprintf("b-%d-%d", i, j))
					a := once(t, sender, message(to, id, f.on(), f.seq.Load()))
					mu.Lock()
					defer mu.Unlock()
					codes[a.code]++
				})
			}
			all.Wait()
			row("%s, 50 sends at the same moment, no second try, answers by code: %v", name, codes)
			sender.Close()
		}
	}
}

type variant struct {
	name  string
	split int
	again policy
}

var (
	bare      = variant{"no condition", 0, atOnce}
	oneOnce   = variant{"1 cutoff, at once", 1, atOnce}
	oneRandom = variant{"1 cutoff, 1-5 ms", 1, random}
)

func (v variant) load(h *hub, t *testing.T, label string) load {
	t.Helper()
	l := load{label: label, again: v.again}
	if v.split > 0 {
		l.cutoffs = h.cutoffs(t, v.split)
	}
	return l
}

func (h *hub) contention(t *testing.T, label string, rates []int) {
	t.Helper()
	variants := []variant{
		bare, oneOnce, oneRandom,
		{"4 cutoffs, at once", 4, atOnce}, {"4 cutoffs, 1-5 ms", 4, random},
		{"16 cutoffs, 1-5 ms", 16, random},
	}
	for _, v := range variants {
		h.fresh(t, logConfig())
		l := v.load(h, t, "")
		var all outcomes
		for _, shape := range []struct{ n, full int }{{1, 200}, {5, 60}, {20, 30}, {50, 30}, {200, 15}} {
			var sent outcomes
			var busy time.Duration
			var drained []time.Duration
			for i := range scaled(shape.full, 3) {
				l.label = fmt.Sprintf("b%d-%d", shape.n, i)
				out, span := h.burst(shape.n, l)
				sent = append(sent, out...)
				busy += span
				drained = append(drained, span)
				time.Sleep(20 * time.Millisecond)
			}
			slices.Sort(drained)
			row("%s | %s | burst %d x%d | stored/s=%.0f last-of-a-burst p50=%sms longest=%sms | %s", label, v.name, shape.n, len(drained), float64(len(sent))/busy.Seconds(), ms(quantile(drained, .5)), ms(quantile(drained, 1)), sent)
			all = append(all, sent...)
		}
		for _, rate := range rates {
			l.label = fmt.Sprintf("s%d", rate)
			sent, span := h.steady(rate, time.Duration(scaled(20, 2))*time.Second, l)
			row("%s | %s | steady %d/s | stored/s=%.1f | %s", label, v.name, rate, float64(len(sent))/span.Seconds(), sent)
			all = append(all, sent...)
		}
		h.audit(t, label+" "+v.name, all, l.cutoffs, false)
	}
	row("%s routes %s", label, h.routeRTTs())

	for _, rate := range []int{50, 200} {
		for _, v := range []variant{oneOnce, oneRandom} {
			h.fresh(t, logConfig())
			l := v.load(h, t, fmt.Sprintf("w%d", rate))
			stop := h.keepWriting(t, l.cutoffs[0], 250*time.Millisecond)
			sent, span := h.steady(rate, time.Duration(scaled(20, 2))*time.Second, l)
			cutoffs := stop()
			row("%s | %s | steady %d/s, a new cutoff each 250 ms | stored/s=%.1f | %s", label, v.name, rate, float64(len(sent))/span.Seconds(), sent)
			row("%s | %s | the cutoffs' own writes beside %d/s | %s", label, v.name, rate, cutoffs)
			h.audit(t, fmt.Sprintf("%s cutoffs beside %d/s %s", label, rate, v.name), sent, l.cutoffs, false)
		}
	}
}

func TestQ2Contention(t *testing.T) {
	startHub(t, 0).contention(t, "q2 loopback", []int{10, 50, 200})
}

func TestQ2ContentionOneMillisecondApart(t *testing.T) {
	startHub(t, time.Millisecond).contention(t, "q2 1 ms apart", []int{10, 50, 200})
}

func TestStepDown(t *testing.T) {
	h := startHub(t, 0)
	for _, c := range []struct {
		variant
		renew bool
	}{{bare, false}, {oneOnce, false}, {oneRandom, false}, {oneRandom, true}} {
		var all, cutoffs outcomes
		var longest []time.Duration
		moves := 0
		for i := range scaled(3, 1) {
			h.fresh(t, logConfig())
			l := c.load(h, t, fmt.Sprintf("down%d", i))
			stop := func() outcomes { return nil }
			if c.renew {
				stop = h.keepWriting(t, l.cutoffs[0], 100*time.Millisecond)
			}
			done := make(chan int)
			go func() {
				moved := 0
				for range 5 {
					time.Sleep(3 * time.Second)
					reply, err := h.conns[0].Request("$JS.API.STREAM.LEADER.STEPDOWN."+h.stream, nil, 5*time.Second)
					var answer struct {
						Success bool `json:"success"`
					}
					if err == nil && json.Unmarshal(reply.Data, &answer) == nil && answer.Success {
						moved++
					}
				}
				done <- moved
			}()
			sent, _ := h.steady(50, time.Duration(scaled(20, 17))*time.Second, l)
			moves += <-done
			cutoffs = append(cutoffs, stop()...)
			for _, o := range sent {
				longest = append(longest, o.took)
			}
			h.audit(t, fmt.Sprintf("step-down %s renew=%t %d", c.name, c.renew, i), sent, l.cutoffs, true)
			all = append(all, sent...)
		}
		slices.Sort(longest)
		row("step-down | %s | new cutoff each 100 ms: %t | steady 50/s | leader moves=%d | ten longest=%v | %s", c.name, c.renew, moves, roundAll(longest[max(0, len(longest)-10):]), all)
		if c.renew {
			row("step-down | the cutoffs' own writes | %s", cutoffs)
		}
	}
}

func roundAll(took []time.Duration) []string {
	out := make([]string, len(took))
	for i, d := range took {
		out[i] = ms(d)
	}
	return out
}

func by(all outcomes, via int, same bool) outcomes {
	return slices.DeleteFunc(slices.Clone(all), func(o *outcome) bool { return (o.via == via) != same })
}

func (h *hub) victim(t *testing.T, leader bool, i int) int {
	t.Helper()
	lead := h.leader(t)
	if leader {
		return lead
	}
	return (lead + 1 + i%2) % 3
}

func TestQ3Stopped(t *testing.T) {
	h := startHub(t, 0)
	for _, leader := range []bool{false, true} {
		who := map[bool]string{false: "a follower", true: "the leader"}[leader]
		for _, shape := range []struct {
			name        string
			rate, burst int
			reads       bool
		}{{"steady 10/s", 10, 0, false}, {"steady 50/s", 50, 0, false}, {"burst 10", 0, 10, false}, {"burst 50", 0, 50, false}} {
			for _, c := range []struct {
				variant
				renew bool
			}{{bare, false}, {oneOnce, false}, {oneRandom, false}, {oneRandom, true}} {
				if c.renew && shape.rate != 50 {
					continue
				}
				var through, beside, cutoffs outcomes
				led := map[bool]int{}
				for i := range scaled(3, 1) {
					h.fresh(t, logConfig())
					l := c.load(h, t, fmt.Sprintf("stop%d", i))
					down := h.victim(t, leader, i)
					stop := func() outcomes { return nil }
					if c.renew {
						stop = h.keepWritingBy(t, h.connect(t, h.members[(down+1)%3]), l.cutoffs[0], 250*time.Millisecond)
					}
					before := h.leader(t)
					var sent outcomes
					paused := make(chan struct{})
					pause := func(after time.Duration) {
						defer close(paused)
						time.Sleep(after)
						_ = h.members[down].cmd.Process.Signal(syscall.SIGSTOP)
						time.Sleep(5 * time.Second)
						_ = h.members[down].cmd.Process.Signal(syscall.SIGCONT)
					}
					if shape.rate > 0 {
						go pause(2 * time.Second)
						sent, _ = h.steady(shape.rate, time.Duration(scaled(16, 9))*time.Second, l)
					} else {
						go pause(0)
						time.Sleep(50 * time.Millisecond)
						sent, _ = h.burst(shape.burst, l)
					}
					<-paused
					cutoffs = append(cutoffs, stop()...)
					led[h.leader(t) != before]++
					through = append(through, by(sent, down, true)...)
					beside = append(beside, by(sent, down, false)...)
					h.audit(t, fmt.Sprintf("q3 stopped %s, %s, %s renew=%t %d", who, shape.name, c.name, c.renew, i), sent, l.cutoffs, true)
				}
				label := fmt.Sprintf("q3 %s stopped 5 s | %s | %s | new cutoff each 250 ms: %t", who, shape.name, c.name, c.renew)
				row("%s | sends through the stopped server | %s", label, through)
				row("%s | sends through the other two | %s", label, beside)
				row("%s | leader changed in %d of %d runs", label, led[true], led[true]+led[false])
				if c.renew {
					row("%s | the cutoffs' own writes | %s", label, cutoffs)
				}
			}
		}
	}
}

func TestQ3SlowLog(t *testing.T)     { slow(t, logConfig()) }
func TestQ3SlowMailbox(t *testing.T) { slow(t, mailConfig()) }

func slow(t *testing.T, config *nats.StreamConfig) {
	h := startHub(t, 0)
	const bar = time.Second
	for _, shape := range []struct {
		name              string
		rate, burst, full int
	}{{"burst 10", 0, 10, 60}, {"burst 50", 0, 50, 20}, {"steady 10/s", 10, 0, 1}} {
		for _, who := range []string{"no server", "a follower", "the leader"} {
			for _, v := range []variant{bare, oneRandom, {"4 cutoffs, 1-5 ms", 4, random}, {"16 cutoffs, 1-5 ms", 16, random}} {
				h.fresh(t, config)
				l := v.load(h, t, "")
				l.readFirst = v.split > 0
				down := h.victim(t, who == "the leader", 0)
				before := h.leader(t)
				done := make(chan struct{})
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					for who != "no server" {
						_ = h.members[down].cmd.Process.Signal(syscall.SIGSTOP)
						time.Sleep(80 * time.Millisecond)
						_ = h.members[down].cmd.Process.Signal(syscall.SIGCONT)
						select {
						case <-done:
							return
						case <-time.After(20 * time.Millisecond):
						}
					}
				}()
				time.Sleep(300 * time.Millisecond)
				var sent outcomes
				if shape.rate > 0 {
					l.label = "slow"
					sent, _ = h.steady(shape.rate, time.Duration(scaled(20, 2))*time.Second, l)
				} else {
					for i := range scaled(shape.full, 2) {
						l.label = fmt.Sprintf("slow%d", i)
						out, _ := h.burst(shape.burst, l)
						sent = append(sent, out...)
						time.Sleep(rand.N(100 * time.Millisecond))
					}
				}
				close(done)
				<-ended
				took := make([]time.Duration, len(sent))
				for i, o := range sent {
					took[i] = o.took
				}
				slices.Sort(took)
				p99 := quantile(took, .99)
				row("q3 slow | %s | %s slow | %s | %s | read of the cutoff in it: %t | p99=%sms bar 1000ms met: %t | leader moved: %t | %s", config.Name, who, shape.name, v.name, l.readFirst, ms(p99), p99 <= bar, h.leader(t) != before, sent)
				h.audit(t, fmt.Sprintf("q3 slow %s, %s, %s, %s", config.Name, who, shape.name, v.name), sent, l.cutoffs, false)
			}
		}
	}
}

func TestQ4Held(t *testing.T) {
	h := startHub(t, 0)
	for _, c := range []struct {
		config  *nats.StreamConfig
		leader  bool
		direct  bool
		held    bool
		repeats int
	}{
		{logConfig(), false, true, true, 20},
		{logConfig(), true, true, true, 20},
		{logConfig(), true, false, true, 20},
		{logConfig(), false, true, false, 40},
		{logConfig(), true, true, false, 40},
		{logConfig(), true, false, false, 20},
		{mailConfig(), false, true, true, 10},
		{mailConfig(), true, true, true, 10},
		{mailConfig(), true, true, false, 20},
	} {
		label := fmt.Sprintf("q4 %s, %s stopped, sent through %s, stop %s the send", c.config.Name,
			map[bool]string{false: "a follower", true: "the leader"}[c.leader],
			map[bool]string{false: "another server", true: "the stopped server"}[c.direct],
			map[bool]string{false: "0-1 ms after", true: "before"}[c.held])
		h.fresh(t, c.config)
		f := h.cutoffs(t, 1)[0]
		const writes = 5
		codes := map[string]int{}
		places := map[string]int{}
		var sent outcomes
		var waits []time.Duration
		moved := 0
		repeats := scaled(c.repeats, 2)
		for i := range repeats {
			lead := h.leader(t)
			down := h.victim(t, c.leader, i)
			via, other := down, (down+1)%3
			if !c.direct {
				via = (down + 2) % 3
			}
			conn := h.connect(t, h.members[via])
			inbox := conn.NewRespInbox()
			replies, err := conn.SubscribeSync(inbox + ".*")
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			old := f.seq.Load()
			if c.held {
				h.members[down].stop(t)
			}
			batch := make(outcomes, writes)
			for j := range writes {
				subject, id := h.address(j, fmt.Sprintf("held-%d-%d", i, j))
				msg := message(subject, id, f.on(), old)
				msg.Reply = fmt.Sprintf("%s.%d", inbox, j)
				batch[j] = &outcome{id: id, via: via}
				if id == "" {
					batch[j].id = subject
				}
				if err := conn.PublishMsg(msg); err != nil {
					t.Fatal(err)
				}
			}
			for n, _ := conn.Buffered(); n > 0; n, _ = conn.Buffered() {
			}
			if !c.held {
				for end := time.Now().Add(rand.N(time.Millisecond)); time.Now().Before(end); {
				}
				h.members[down].stop(t)
			}
			wrote := h.writeCutoff(t, h.conns[other], f)
			waits = append(waits, wrote.took)
			h.members[down].cont(t)
			for range writes {
				reply, err := replies.NextMsg(3 * time.Second)
				if errors.Is(err, nats.ErrTimeout) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := decode(reply.Data)
				if err != nil {
					t.Fatal(err)
				}
				j, _ := strconv.Atoi(reply.Subject[len(inbox)+1:])
				batch[j].tries++
				if got.code == 0 {
					batch[j].seq = got.seq
				}
				codes[strconv.Itoa(got.code)]++
			}
			conn.Close()
			info := h.settled(t)
			at := map[string]uint64{}
			for seq := old + 1; seq <= info.State.LastSeq; seq++ {
				msg, err := h.js(t, other).GetMsg(h.stream, seq)
				if errors.Is(err, nats.ErrMsgNotFound) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				id := msg.Header.Get(nats.MsgIdHdr)
				if id == "" {
					id = msg.Subject
				}
				at[id] = seq
			}
			for _, o := range batch {
				if o.tries == 0 {
					codes["no answer"]++
				}
				switch seq, held := at[o.id]; {
				case !held:
					places["not stored"]++
				case seq < wrote.seq:
					places["stored before the new cutoff"]++
				default:
					places["STORED AFTER THE NEW CUTOFF"]++
					row("%s: STORED AFTER THE NEW CUTOFF: %s names cutoff %d, sits at %d, the new cutoff is at %d", label, o.id, old, seq, wrote.seq)
				}
			}
			if h.leader(t) != lead {
				moved++
			}
			sent = append(sent, batch...)
		}
		slices.Sort(waits)
		row("%s | repeats=%d held writes=%d | in the stream: %v | answers by code (0 is stored): %v | leader moved in %d | the new cutoff took p50=%sms longest=%sms",
			label, repeats, len(sent), places, codes, moved, ms(quantile(waits, .5)), ms(quantile(waits, 1)))
		h.audit(t, label, sent, []*cutoff{f}, true)
	}
}
