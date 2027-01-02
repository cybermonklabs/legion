package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

var errCrash = errors.New("the process died at this write")

var errRefused = errors.New("the bucket refused this write")

// crashBucket dies or refuses at a numbered write, or at the write whose key dieAt or refuseAt
// picks. A base push renews its records up to keysAtOnce at once, so the writes reach the bucket in
// no set order: the lock numbers them as they arrive, and the bucket keeps the key of each record
// write that landed, the key it died at and the key it refused, for a test to say which records a
// crash or refusal left owed.
type crashBucket struct {
	Bucket
	mu             sync.Mutex
	crashAt        int
	crashAtReceipt bool
	failAt         int
	dieAt          func(key string) bool
	refuseAt       func(key string) bool
	writes         int
	dead           bool
	died           bool
	diedAt         string
	refused        string
	landed         []string
	afterWrite     func(key string)
	ttls           map[string]time.Duration
}

func (c *crashBucket) write(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return errCrash
	}
	c.writes++
	if c.writes == c.crashAt || c.dieAt != nil && c.dieAt(key) {
		c.dead, c.died, c.diedAt = true, true, key
		return errCrash
	}
	if c.writes == c.failAt || c.refuseAt != nil && c.refuseAt(key) {
		c.refused = key
		return errRefused
	}
	return nil
}

// die ends the process once the write to key has landed: every later write fails, and the delivery
// it was answering is never answered.
func (c *crashBucket) die(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dead, c.died, c.diedAt = true, true, key
}

func (c *crashBucket) wrote(key string) {
	c.mu.Lock()
	c.landed = append(c.landed, key)
	c.mu.Unlock()
	if c.afterWrite != nil {
		c.afterWrite(key)
	}
}

func (c *crashBucket) Create(key string, value []byte) (uint64, error) {
	if err := c.write(key); err != nil {
		return 0, err
	}
	revision, err := c.Bucket.Create(key, value)
	if err == nil {
		c.wrote(key)
	}
	return revision, err
}

func (c *crashBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := c.write(key); err != nil {
		return 0, err
	}
	revision, err := c.Bucket.Update(key, value, last)
	if err == nil {
		c.wrote(key)
	}
	return revision, err
}

func (c *crashBucket) Delete(key string, revision uint64) error {
	c.mu.Lock()
	dead := c.dead
	c.mu.Unlock()
	if dead {
		return errCrash
	}
	return c.Bucket.Delete(key, revision)
}

// PutExpiring is the receipt write. It reaches the bucket below through an assertion, so this
// file builds where Bucket has no such write too.
func (c *crashBucket) PutExpiring(key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	if c.crashAtReceipt && !c.dead {
		c.dead, c.died, c.diedAt = true, true, key
	}
	c.mu.Unlock()
	if err := c.write(key); err != nil {
		return err
	}
	put, ok := c.Bucket.(interface {
		PutExpiring(string, []byte, time.Duration) error
	})
	if !ok {
		return errors.New("the bucket below takes no expiring write")
	}
	c.mu.Lock()
	if c.ttls == nil {
		c.ttls = map[string]time.Duration{}
	}
	c.ttls[key] = ttl
	c.mu.Unlock()
	return put.PutExpiring(key, value, ttl)
}

func (c *crashBucket) restart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dead, c.crashAt, c.crashAtReceipt, c.dieAt = false, 0, false, nil
}

// landedSet is the set of record keys whose write landed.
func (c *crashBucket) landedSet() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	landed := map[string]bool{}
	for _, key := range c.landed {
		landed[key] = true
	}
	return landed
}

// recordWrites is how many record writes landed: every landed write but those of the push notes. A
// receipt's write is no landed write (PutExpiring).
func (c *crashBucket) recordWrites() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, key := range c.landed {
		if !isPushKey(key) {
			n++
		}
	}
	return n
}

// nthOf picks the nth key that of picks, once.
func nthOf(n int, of func(key string) bool) func(key string) bool {
	seen := 0
	return func(key string) bool {
		if !of(key) {
			return false
		}
		seen++
		return seen == n
	}
}

func isRecordKey(key string) bool { return !isPushKey(key) && !strings.HasPrefix(key, "receipt.") }

// pushCost is what a run asked of the merge state: the reads each pull request owes (OwedSeq), each
// a read of GitHub, and the record writes that landed.
type pushCost struct {
	owed   map[PullRequest]uint64
	writes int
}

func costOf(t *testing.T, mem *memBucket, prs []PullRequest, writers ...*crashBucket) pushCost {
	t.Helper()
	cost := pushCost{owed: map[PullRequest]uint64{}}
	for _, p := range prs {
		cost.owed[p] = owedSeq(t, mem, p)
	}
	for _, c := range writers {
		cost.writes += c.recordWrites()
	}
	return cost
}

func (c pushCost) reads() uint64 {
	var n uint64
	for _, owed := range c.owed {
		n += owed
	}
	return n
}

// requireNoMoreThanMain fails where a run with delivery GUIDs owes more reads of GitHub, or lands
// more record writes, than main's listener on the same path. Main's Observe took no delivery, and
// Observe with no GUID takes no receipt and holds no token, so the same run with no GUIDs is main's
// run. equal asks for as many, where main's notes of a base push decide both runs (#19943). The
// runs may reach the records in different orders, so the reads are compared in total.
func requireNoMoreThanMain(t *testing.T, path string, merged, main pushCost, equal bool) {
	t.Helper()
	want := "no more"
	if equal {
		want = "as many"
	}
	if merged.reads() > main.reads() || equal && merged.reads() != main.reads() {
		t.Errorf("%s: the pull requests owe %d reads, main's listener %d: want %s", path, merged.reads(), main.reads(), want)
	}
	if merged.writes > main.writes || equal && merged.writes != main.writes {
		t.Errorf("%s: %d record writes landed, main's listener's %d: want %s", path, merged.writes, main.writes, want)
	}
}

func guidOr(receipts bool, guid string) string {
	if receipts {
		return guid
	}
	return ""
}

func syncOf(p PullRequest, number float64) map[string]any {
	return map[string]any{
		"action":       "synchronize",
		"repository":   map[string]any{"name": p.Repo, "owner": map[string]any{"login": p.Owner}},
		"pull_request": map[string]any{"number": number, "state": "open", "base": map[string]any{"ref": "main"}},
	}
}

type countingPublisher struct {
	Publisher
	sent int
}

func (p *countingPublisher) Publish(env contracts.Envelope) error {
	p.sent++
	return p.Publisher.Publish(env)
}

func onMain(n int) PullRequest {
	return PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: strconv.Itoa(n)}
}

func seedOnMain(t *testing.T, b Bucket, prs ...PullRequest) {
	t.Helper()
	for _, p := range prs {
		if _, _, err := update(b, p, true, func(r *Record) error {
			r.Base = "main"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func owedSeq(t *testing.T, b *memBucket, p PullRequest) uint64 {
	t.Helper()
	r, kept := readRecord(t, b, p)
	if !kept {
		t.Fatalf("UNKNOWN: %s has no record", Key(p))
	}
	return r.OwedSeq
}

func receiptAt(t *testing.T, b Bucket, guid string) (int64, bool) {
	t.Helper()
	value, _, err := b.Get("receipt." + guid)
	if err != nil {
		return 0, false
	}
	var receipt struct {
		At int64 `json:"at"`
	}
	if err := json.Unmarshal(value, &receipt); err != nil {
		t.Fatalf("the receipt of %s holds %q: %v", guid, value, err)
	}
	return receipt.At, true
}

func encodedBytes(t *testing.T, b *memBucket, p PullRequest) int {
	t.Helper()
	value, _, err := b.Get(Key(p))
	if err != nil {
		t.Fatalf("UNKNOWN: %s has no record: %v", Key(p), err)
	}
	return len(value)
}

// A ref that returns to an earlier tip is a new GitHub event: A to B, B to A and A to B again are
// three pushes, and the third carries the same before and after as the first, so no identity read
// off the payload tells them apart. GitHub gives each event its own GUID (X-GitHub-Delivery, the
// `guid` its delivery API shares across every webhook of one event), which is what the merge state
// keys a delivery by. Here a base push and a pull request's synchronize each go A to B, B to A and
// A to B under three GUIDs, then each is told again under its own GUID: three reads are owed, not
// one or six.
func TestAReturnToAnEarlierTipOwesANewRead(t *testing.T) {
	const a, b = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	moves := [][2]string{{a, b}, {b, a}, {a, b}}
	for _, tc := range []struct {
		event string
		body  func(before, after string) map[string]any
	}{
		{"push", func(before, after string) map[string]any {
			body := basePushBody()
			body["before"], body["after"] = before, after
			return body
		}},
		{"pull_request", func(before, after string) map[string]any {
			body := pullRequestBody("synchronize", "open", "main")
			body["before"], body["after"] = before, after
			body["pull_request"].(map[string]any)["head"] = map[string]any{"sha": after}
			return body
		}},
	} {
		t.Run(tc.event, func(t *testing.T) {
			l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
			seedOnMain(t, mem, testPR)
			for range 2 {
				for i, move := range moves {
					if err := errors.Join(l.Observe(context.Background(), fmt.Sprintf("guid-%s-%d", tc.event, i), tc.event, tc.body(move[0], move[1])), l.WorkPushes(context.Background())); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := owedSeq(t, mem, testPR); got != uint64(len(moves)) {
				t.Fatalf("A to B, B to A and A to B, each told twice under its GUID, owe %d reads, want %d", got, len(moves))
			}
		})
	}
}

// A delivery whose receipt exists is done: its repeat writes no record, owes no read and renews the
// receipt for three more days. Here a push to main reaches three pull requests' records, and
// GitHub's redelivery of it comes an hour later.
func TestAReplayAfterTheReceiptWritesNoRecord(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l, mem, _ := newTestListener(staticSubscribers{})
	c := &crashBucket{Bucket: mem}
	l.Bucket, l.Now = c, func() time.Time { return now }
	prs := []PullRequest{onMain(1), onMain(2), onMain(3)}
	seedOnMain(t, mem, prs...)
	if err := errors.Join(l.Observe(context.Background(), "guid-push", "push", basePushBody()), l.WorkPushes(context.Background())); err != nil {
		t.Fatal(err)
	}
	at, written := receiptAt(t, mem, "guid-push")
	if !written || at != ms(now) || c.ttls["receipt.guid-push"] != 73*time.Hour {
		t.Fatalf("the push left a receipt %t taken at %d for %s, want one taken at %d for 73h", written, at, c.ttls["receipt.guid-push"], ms(now))
	}
	revisions := map[PullRequest]uint64{}
	for _, p := range prs {
		_, revisions[p], _ = mem.Get(Key(p))
	}
	writes := c.writes
	now = now.Add(time.Hour)
	if err := errors.Join(l.Observe(context.Background(), "guid-push", "push", basePushBody()), l.WorkPushes(context.Background())); err != nil {
		t.Fatal(err)
	}
	for _, p := range prs {
		if _, revision, _ := mem.Get(Key(p)); revision != revisions[p] || owedSeq(t, mem, p) != 1 {
			t.Errorf("the replay moved %s from revision %d to %d and left it owing %d reads, want no write and 1 read", Key(p), revisions[p], revision, owedSeq(t, mem, p))
		}
	}
	if c.writes != writes+1 {
		t.Errorf("the replay made %d writes, want 1: the receipt's renewal", c.writes-writes)
	}
	if at, _ := receiptAt(t, mem, "guid-push"); at != ms(now) {
		t.Errorf("the replay left the receipt taken at %d, want it renewed to %d", at, ms(now))
	}
}

// A process that dies before a delivery's effect is written leaves the delivery to GitHub's
// redelivery, which applies it once. Here the listener dies at the first write of a synchronize.
func TestACrashBeforeTheEffectLeavesTheDeliveryToItsReplay(t *testing.T) {
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	c := &crashBucket{Bucket: mem, crashAt: 1}
	l.Bucket = c
	sync := pullRequestBody("synchronize", "open", "main")
	if err := l.Observe(context.Background(), "guid-sync", "pull_request", sync); !errors.Is(err, errCrash) {
		t.Fatalf("the delivery whose first write the process died at answered %v, want the crash", err)
	}
	if r, kept := readRecord(t, mem, testPR); kept && r.OwedSeq != 0 {
		t.Fatalf("UNKNOWN: the write the process died at landed: the record owes %d reads", r.OwedSeq)
	}
	c.restart()
	for range 2 {
		if err := l.Observe(context.Background(), "guid-sync", "pull_request", sync); err != nil {
			t.Fatal(err)
		}
	}
	if got := owedSeq(t, mem, testPR); got != 1 {
		t.Fatalf("the redelivery after the crash, told twice, left %d reads owed, want 1", got)
	}
}

// A push to a base is noted and answered, and the open pull requests on the base owe their reads
// when the note is worked (main #19943): the note's write, the receipt's, one write per record, up
// to keysAtOnce at once, and the note's end. A process can die at any of them. One that dies before
// it answers leaves the push to GitHub's redelivery, whose receipt keeps a second redelivery from
// noting it again. One that dies after it answers leaves its note to another listener's scan, which
// works the note again whole: the note names no delivery, so a record the dead process reached owes
// a second read, as main's does. Here a push to main reaches five pull requests, the process dies at
// each of those writes in turn, whichever record a write is for, and once the note has landed; a
// synchronize of the first pull request comes after the restart, GitHub's redelivery, where the
// push was not answered, comes twice, and another listener works the notes the bucket keeps. Main's
// listener on the same path owes no fewer reads and lands no fewer record writes, and as many where
// the process answered.
func TestACrashAtAnyWriteOfABasePushLeavesTheRestToItsReplayOrItsNote(t *testing.T) {
	prs := []PullRequest{onMain(1), onMain(2), onMain(3), onMain(4), onMain(5)}
	first := prs[0]
	type crash struct {
		name      string
		dieAt     func() func(string) bool
		afterNote bool
		answered  bool
		noteEnd   bool
	}
	crashes := []crash{
		{name: "at the note", dieAt: func() func(string) bool { return nthOf(1, isPushKey) }},
		{name: "once the note landed", afterNote: true},
	}
	for k := 1; k <= len(prs); k++ {
		crashes = append(crashes, crash{name: fmt.Sprintf("at record write %d of %d", k, len(prs)),
			dieAt: func() func(string) bool { return nthOf(k, isRecordKey) }, answered: true})
	}
	crashes = append(crashes, crash{name: "at the note's end", dieAt: func() func(string) bool { return nthOf(2, isPushKey) }, answered: true, noteEnd: true})
	run := func(t *testing.T, receipts bool, at crash) (pushCost, map[string]bool) {
		t.Helper()
		ctx := context.Background()
		l, mem, _ := newTestListener(staticSubscribers{first: {"s1"}})
		c := &crashBucket{Bucket: mem}
		if at.dieAt != nil {
			c.dieAt = at.dieAt()
		}
		if at.afterNote {
			noted := false
			c.afterWrite = func(key string) {
				if isPushKey(key) && !noted {
					noted = true
					c.die(key)
				}
			}
		}
		l.Bucket = c
		seedOnMain(t, mem, prs...)
		err := l.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody())
		if answered := !c.died; answered != at.answered || answered && err != nil {
			t.Fatalf("UNKNOWN: the push answered %v with the process dead %t, want it answered %t", err, c.died, at.answered)
		}
		if at.answered {
			if err := l.WorkPushes(ctx); !errors.Is(err, errCrash) {
				t.Fatalf("UNKNOWN: the work on the push returned %v, want the crash", err)
			}
		}
		landed := c.landedSet()
		if _, written := receiptAt(t, mem, "guid-push"); written != (receipts && at.answered) {
			t.Fatalf("UNKNOWN: before the restart the push has a receipt %t, want %t: it is written once the note is stored, before the push is answered", written, receipts && at.answered)
		}
		c.restart()
		restarted := &Listener{Bucket: c, Subscribers: l.Subscribers, Publisher: l.Publisher, Log: l.Log}
		if err := restarted.Observe(ctx, guidOr(receipts, "guid-sync-1"), "pull_request", syncOf(first, 1)); err != nil {
			t.Fatal(err)
		}
		if !at.answered {
			for range 2 {
				if err := errors.Join(restarted.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()), restarted.WorkPushes(ctx)); err != nil {
					t.Fatal(err)
				}
			}
		}
		scan := &Listener{Bucket: c, Subscribers: l.Subscribers, Publisher: l.Publisher, Log: l.Log}
		if _, err := scan.workPushes(ctx, notesIn(t, c)); err != nil {
			t.Fatal(err)
		}
		if notes := notesIn(t, c); len(notes) != 0 {
			t.Errorf("the push left the notes %v, want none once it is worked", notes)
		}
		if receipts {
			if _, written := receiptAt(t, mem, "guid-push"); !written {
				t.Error("the push has no receipt")
			}
		}
		return costOf(t, mem, prs, c), landed
	}
	for _, at := range crashes {
		t.Run(at.name, func(t *testing.T) {
			merged, landed := run(t, true, at)
			for _, p := range prs {
				want := uint64(1)
				if at.noteEnd || at.answered && landed[Key(p)] {
					want = 2
				}
				if p == first {
					want++
				}
				if got := merged.owed[p]; got != want {
					t.Errorf("%s owes %d reads, want %d: one for the push, one more where the dead process's work landed and its note was worked again, and one for the first pull request's synchronize", Key(p), got, want)
				}
			}
			main, _ := run(t, false, at)
			requireNoMoreThanMain(t, at.name, merged, main, at.answered)
		})
	}
}

// A record write the bucket refuses, while the process lives on, fails the work on a base push's
// note and keeps the note for the next work, which owes every open pull request on the base again:
// the note names no delivery, as main's does (#19943). The delivery itself was answered, with its
// receipt, once its note was stored, so GitHub's redelivery of it notes nothing. Here a push to main
// reaches three pull requests, the bucket refuses the second record write to reach them, whichever
// record that is, the listener works the kept note again, and GitHub redelivers the push. Main's
// listener owes as many reads and lands as many record writes up to the redelivery, which it notes
// and works again.
func TestARefusedRecordWriteLeavesTheNoteForItsNextWork(t *testing.T) {
	prs := []PullRequest{onMain(1), onMain(2), onMain(3)}
	run := func(t *testing.T, receipts bool) (worked, replayed pushCost) {
		t.Helper()
		ctx := context.Background()
		l, mem, _ := newTestListener(staticSubscribers{})
		c := &crashBucket{Bucket: mem, refuseAt: nthOf(2, isRecordKey)}
		l.Bucket = c
		seedOnMain(t, mem, prs...)
		if err := l.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()); err != nil {
			t.Fatalf("the push answered %v, want it answered once its note is stored", err)
		}
		if _, written := receiptAt(t, mem, "guid-push"); written != receipts {
			t.Fatalf("the answered push has a receipt %t, want %t", written, receipts)
		}
		if err := l.WorkPushes(ctx); !errors.Is(err, errRefused) {
			t.Fatalf("the work on the push whose second record write was refused returned %v, want that refusal", err)
		}
		if c.refused == "" {
			t.Fatal("UNKNOWN: the bucket refused no write")
		}
		if notes := notesIn(t, c); len(notes) != 1 {
			t.Fatalf("the failed work left the notes %v, want the push's", notes)
		}
		for _, p := range prs {
			want := uint64(1)
			if Key(p) == c.refused {
				want = 0
			}
			if got := owedSeq(t, mem, p); got != want {
				t.Fatalf("UNKNOWN: %s owes %d reads after the work whose write to %s was refused, want %d: the refused write lands nothing and the others land", Key(p), got, c.refused, want)
			}
		}
		if err := l.WorkPushes(ctx); err != nil {
			t.Fatal(err)
		}
		if notes := notesIn(t, c); len(notes) != 0 {
			t.Errorf("the second work left the notes %v, want none", notes)
		}
		for _, p := range prs {
			want := uint64(2)
			if Key(p) == c.refused {
				want = 1
			}
			if got := owedSeq(t, mem, p); got != want {
				t.Errorf("%s owes %d reads after the note was worked again, want %d", Key(p), got, want)
			}
		}
		worked = costOf(t, mem, prs, c)
		if err := errors.Join(l.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()), l.WorkPushes(ctx)); err != nil {
			t.Fatal(err)
		}
		return worked, costOf(t, mem, prs, c)
	}
	worked, replayed := run(t, true)
	if replayed.reads() != worked.reads() || replayed.writes != worked.writes {
		t.Errorf("GitHub's redelivery of the answered push owed %d reads and landed %d record writes, want none: its receipt exists",
			replayed.reads()-worked.reads(), replayed.writes-worked.writes)
	}
	mainWorked, mainReplayed := run(t, false)
	requireNoMoreThanMain(t, "the note worked twice", worked, mainWorked, true)
	requireNoMoreThanMain(t, "the redelivery", replayed, mainReplayed, false)
}

// The scan retires a merged pull request's record, and the listener drops a delivery of it while it
// remembers the retirement, which a restart forgets. A record that holds the token of a delivery
// with no receipt stays until the receipt exists, so GitHub's redelivery after a restart finds the
// token, and the scan after that retires the record. Here the merging close of a pull request with
// a record that owed five reads, and no session subscribed now, is written and the process dies at
// its receipt, the scan runs, the next process takes GitHub's redelivery, and the scan runs again.
func TestAMergedRecordStaysWhileADeliveryIsInFlight(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	subs := staticSubscribers{}
	l, mem, _ := newTestListener(subs)
	c := &crashBucket{Bucket: mem, crashAtReceipt: true}
	l.Bucket, l.Now = c, func() time.Time { return now }
	if _, _, err := update(mem, testPR, true, func(r *Record) error {
		r.Base, r.OwedSeq = "main", 5
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	merged := pullRequestBody("closed", "closed", "main")
	merged["pull_request"].(map[string]any)["merged"] = true
	// A process that dies at the receipt answers nothing, and a receipt that cannot be written fails
	// nothing (Listener.receive), so the death is read off the bucket.
	if err := l.Observe(context.Background(), "guid-merge", "pull_request", merged); err != nil || !c.died {
		t.Fatalf("UNKNOWN: the merging close answered %v with the process dead %t, want it dead at its receipt: the listener wrote no receipt to die at", err, c.died)
	}
	c.restart()
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if r, kept := readRecord(t, mem, testPR); !kept || r.OwedSeq != 6 {
		t.Fatalf("the scan left the merged record kept %t owing %d reads, want it kept, owing 6: the merging close has no receipt", kept, r.OwedSeq)
	}
	next := &Listener{Bucket: c, Subscribers: subs, Publisher: l.Publisher, Log: l.Log, Now: l.Now}
	if err := next.Observe(context.Background(), "guid-merge", "pull_request", merged); err != nil {
		t.Fatal(err)
	}
	if r, kept := readRecord(t, mem, testPR); !kept || r.OwedSeq != 6 {
		t.Fatalf("the next process's redelivery of the merging close left the record kept %t owing %d reads, want kept, owing 6", kept, r.OwedSeq)
	}
	if err := next.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, kept := readRecord(t, mem, testPR); kept {
		t.Fatal("the scan after the receipt kept the merged record")
	}
}

// A process that dies after a delivery's effect is written and before its receipt leaves its token
// in the record, so GitHub's redelivery owes no read, Dispatch's reader reads GitHub no more, and
// no session is told twice. Here a synchronize of a subscribed pull request is written and the
// process dies at the receipt; the reader confirms a conflict, the listener publishes it, and then
// GitHub's redelivery comes, the reader passes again and the listener publishes again.
func TestACrashAfterTheEffectOwesTheReplayNoReadAndNotifiesNobodyTwice(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	l, mem, stream := newTestListener(staticSubscribers{testPR: {"s1"}})
	c := &crashBucket{Bucket: mem, crashAtReceipt: true}
	published := &countingPublisher{Publisher: stream}
	l.Bucket, l.Publisher, l.Now = c, published, func() time.Time { return now }
	github := &countingGitHub{}
	reader := &Reader{Bucket: func() (Bucket, error) { return c, nil }, GitHub: github, Installation: byOwner, Now: l.Now, Log: slog.New(slog.DiscardHandler)}
	sync := pullRequestBody("synchronize", "open", "main")
	if err := l.Observe(context.Background(), "guid-sync", "pull_request", sync); err != nil || !c.died {
		t.Fatalf("UNKNOWN: the synchronize answered %v with the process dead %t, want it dead at its receipt: the listener wrote no receipt to die at", err, c.died)
	}
	if got := owedSeq(t, mem, testPR); got != 1 {
		t.Fatalf("UNKNOWN: the synchronize's effect is not written: %d reads owed, want 1", got)
	}
	c.restart()
	reader.Pass(context.Background())
	now = now.Add(ConfirmWait)
	reader.Pass(context.Background())
	if err := l.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	reads, sent := len(github.asked), published.sent
	if reads != 2 || sent != 1 {
		t.Fatalf("UNKNOWN: the conflict took %d reads and %d publishes, want 2 and 1", reads, sent)
	}
	before, _ := readRecord(t, mem, testPR)
	now = now.Add(time.Minute)
	for range 2 {
		if err := l.Observe(context.Background(), "guid-sync", "pull_request", sync); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := readRecord(t, mem, testPR)
	if after.OwedSeq != before.OwedSeq || after.Owed || after.Due(now) {
		t.Fatalf("the redelivery after the crash owes %d more reads, owed %t, due %t; want none", after.OwedSeq-before.OwedSeq, after.Owed, after.Due(now))
	}
	if _, written := receiptAt(t, mem, "guid-sync"); !written {
		t.Error("the redelivery left the synchronize with no receipt")
	}
	now = now.Add(ConfirmWait)
	reader.Pass(context.Background())
	if err := l.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(github.asked) != reads || published.sent != sent {
		t.Fatalf("after the redelivery the reader read GitHub %d more times and the listener published %d more, want none", len(github.asked)-reads, published.sent-sent)
	}
}

// GitHub can redeliver a delivery while the listener still answers the first: a redelivery the
// sweep asks for comes when the first answered late. A base push is answered once its note and then
// its receipt are stored (main #19943), so a redelivery that comes between the two finds no receipt
// and notes the push again, as main's listener notes every delivery. A note replaces the earlier
// one of its branch, and the notes that one listener works together owe each open pull request on
// the branch one read. Here the redelivery and then a synchronize of the second pull request run as
// the first delivery's note lands, and the listener then works its notes. It owes as many reads, and
// lands as many record writes, as main's listener on the same path.
func TestARedeliveryBeforeTheFirstReceiptNotesThePushAsMainDoes(t *testing.T) {
	prs := []PullRequest{onMain(1), onMain(2)}
	second := prs[1]
	run := func(t *testing.T, receipts bool) pushCost {
		t.Helper()
		ctx := context.Background()
		l, mem, _ := newTestListener(staticSubscribers{second: {"s2"}})
		c := &crashBucket{Bucket: mem}
		l.Bucket = c
		seedOnMain(t, mem, prs...)
		interleaved := false
		c.afterWrite = func(key string) {
			if interleaved || !isPushKey(key) {
				return
			}
			interleaved = true
			if _, written := receiptAt(t, mem, "guid-push"); written {
				t.Error("the first delivery's receipt was written before its note landed, want it after")
			}
			if err := l.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()); err != nil {
				t.Errorf("the redelivery: %v", err)
			}
			if err := l.Observe(ctx, guidOr(receipts, "guid-sync-2"), "pull_request", syncOf(second, 2)); err != nil {
				t.Errorf("the synchronize: %v", err)
			}
		}
		if err := l.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()); err != nil {
			t.Fatal(err)
		}
		if !interleaved {
			t.Fatal("UNKNOWN: the first delivery wrote no note the redelivery could run after")
		}
		if err := l.WorkPushes(ctx); err != nil {
			t.Fatal(err)
		}
		if notes := notesIn(t, c); len(notes) != 0 {
			t.Errorf("the work left the notes %v, want none", notes)
		}
		return costOf(t, mem, prs, c)
	}
	merged := run(t, true)
	if got := merged.owed[prs[0]]; got != 1 {
		t.Errorf("%s owes %d reads after the push and its redelivery, whose notes one listener worked together, want 1", Key(prs[0]), got)
	}
	if got := merged.owed[second]; got != 2 {
		t.Errorf("%s owes %d reads after the push, its redelivery and a synchronize, want 2", Key(second), got)
	}
	main := run(t, false)
	requireNoMoreThanMain(t, "a redelivery between the note and the receipt", merged, main, true)
}

// A record holds the tokens of the deliveries still in flight, not of every delivery in GitHub's
// three days, so its size does not grow with the deliveries it takes. Here a pull request takes
// 1,000 synchronizes a minute apart, and its record's size is read after each: it moves only by
// the three digits its read count gains.
func TestARecordStaysTheSameSizeAcrossAThousandTriggers(t *testing.T) {
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	now := start
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	sync := pullRequestBody("synchronize", "open", "main")
	smallest, largest := 0, 0
	for i := range 1000 {
		now = start.Add(time.Duration(i) * time.Minute)
		if err := l.Observe(context.Background(), githubGUID(i), "pull_request", sync); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
		size := encodedBytes(t, mem, testPR)
		if i == 0 || size < smallest {
			smallest = size
		}
		largest = max(largest, size)
	}
	if got := owedSeq(t, mem, testPR); got != 1000 {
		t.Fatalf("UNKNOWN: 1,000 synchronizes owe %d reads, want 1,000", got)
	}
	t.Logf("triggers=1000 record_bytes_min=%d record_bytes_max=%d", smallest, largest)
	if largest-smallest > 3 {
		t.Fatalf("across 1,000 synchronizes the record grew from %d to %d bytes, want at most the 3 bytes of its read count's digits", smallest, largest)
	}
}

// Nothing bounds how many deliveries reach one record in GitHub's three days: each push to a base
// is one for every open pull request on it. Past 4,096 of them, GitHub's redelivery of the oldest
// one it can still redeliver owes no read and is applied once, and the record's size stays that of
// one delivery in flight. Here a pull request takes 5,000 synchronizes 50 seconds apart, 69 hours
// 26 minutes in all, and GitHub redelivers the first, 72 hours after it, twice.
func TestAReplayOfTheOldestLiveGUIDPastFourThousandNinetySixTriggersOwesNoRead(t *testing.T) {
	const triggers = 5000
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	now := start
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	sync := pullRequestBody("synchronize", "open", "main")
	smallest, largest := 0, 0
	for i := range triggers {
		now = start.Add(time.Duration(i) * 50 * time.Second)
		if err := l.Observe(context.Background(), githubGUID(i), "pull_request", sync); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
		size := encodedBytes(t, mem, testPR)
		if i == 0 || size < smallest {
			smallest = size
		}
		largest = max(largest, size)
	}
	if span := now.Sub(start); span >= 72*time.Hour {
		t.Fatalf("UNKNOWN: the %d synchronizes span %s, past GitHub's three days", triggers, span)
	}
	before := owedSeq(t, mem, testPR)
	if before != triggers {
		t.Fatalf("UNKNOWN: %d synchronizes owe %d reads, want %d", triggers, before, triggers)
	}
	now = start.Add(72 * time.Hour)
	for range 2 {
		if err := l.Observe(context.Background(), githubGUID(0), "pull_request", sync); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("triggers=%d span=%s replay_at=%s record_bytes_min=%d record_bytes_max=%d", triggers, start.Add((triggers-1)*50*time.Second).Sub(start), now.Sub(start), smallest, largest)
	if after := owedSeq(t, mem, testPR); after != before {
		t.Fatalf("GitHub's redelivery of the first of %d synchronizes, 72 hours after it, owes %d more reads, want none", triggers, after-before)
	}
	if largest-smallest > 3 {
		t.Fatalf("across %d synchronizes the record grew from %d to %d bytes, want at most the 3 bytes of its read count's digits", triggers, smallest, largest)
	}
}

// A receipt says nothing once its lifetime has passed, as the bucket would have removed it: the
// in-memory bucket keeps it, and the listener's read of its time stands in for the removal. Here a
// synchronize comes, a second one drops its token from the record once its receipt exists, and a
// delivery under the first one's GUID comes 74 hours after it, past what GitHub redelivers.
func TestAReceiptPastItsLifetimeSaysNothing(t *testing.T) {
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	now := start
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	sync := pullRequestBody("synchronize", "open", "main")
	for _, step := range []struct {
		guid string
		at   time.Duration
	}{{"guid-1", 0}, {"guid-2", time.Hour}, {"guid-1", 74 * time.Hour}} {
		now = start.Add(step.at)
		if err := l.Observe(context.Background(), step.guid, "pull_request", sync); err != nil {
			t.Fatal(err)
		}
	}
	if _, kept := receiptAt(t, mem, "guid-1"); !kept {
		t.Fatal("UNKNOWN: the first synchronize left no receipt")
	}
	if got := owedSeq(t, mem, testPR); got != 3 {
		t.Fatalf("a delivery under a GUID whose receipt is 74 hours old owes %d reads in all, want 3: the receipt is past its lifetime", got)
	}
}

// The scan reads the records alone: a receipt shares their bucket under a key of two tokens, which
// the records' filter does not name.
func TestTheRecordsFilterNamesNoReceipt(t *testing.T) {
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	if err := l.Observe(context.Background(), "guid-sync", "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatal(err)
	}
	if _, written := receiptAt(t, mem, "guid-sync"); !written {
		t.Fatal("UNKNOWN: the synchronize left no receipt to leave out")
	}
	var keys []string
	if err := mem.Scan(context.Background(), AllKeys, func(key string, _ []byte) error {
		keys = append(keys, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{Key(testPR)}) {
		t.Fatalf("the records' filter %q names %v, want the record alone", AllKeys, keys)
	}
}

type laggingReceipts struct{ Bucket }

func (b laggingReceipts) Get(key string) ([]byte, uint64, error) {
	if strings.HasPrefix(key, "receipt.") {
		return nil, 0, nats.ErrKeyNotFound
	}
	return b.Bucket.Get(key)
}

func (b laggingReceipts) GetFromLeader(key string) ([]byte, uint64, error) {
	leader, ok := b.Bucket.(interface {
		GetFromLeader(string) ([]byte, uint64, error)
	})
	if !ok {
		return nil, 0, errors.New("the bucket below takes no read from the leader")
	}
	return leader.GetFromLeader(key)
}

// A base push writes no token on the records it reaches (main #19943): its receipt alone keeps
// GitHub's redelivery of it from noting it again, and the note's work from owing each open pull
// request on the base a second read. So the read of that receipt must find every receipt the bucket
// acknowledged, and it is read from the streams leader (received): a copy that lags would say the
// receipt is missing. Here one listener notes, answers and works a push to main that reaches two
// pull requests; another listener, whose direct gets a copy that stores no receipt answers, takes
// GitHub's redelivery of the push and then a synchronize of the second pull request. The
// redelivery notes nothing, owes no read and lands no record write, where main's listener notes and
// works it again.
func TestALaggingCopyDoesNotHideABasePushsReceiptFromItsRedelivery(t *testing.T) {
	prs := []PullRequest{onMain(1), onMain(2)}
	second := prs[1]
	subs := staticSubscribers{second: {"s2"}}
	run := func(t *testing.T, receipts bool) (pushCost, int) {
		t.Helper()
		ctx := context.Background()
		first, mem, stream := newTestListener(subs)
		c := &crashBucket{Bucket: mem}
		first.Bucket = c
		lagging := &crashBucket{Bucket: laggingReceipts{Bucket: mem}}
		other := &Listener{Bucket: lagging, Subscribers: subs, Publisher: stream, Log: first.Log}
		seedOnMain(t, mem, prs...)
		if err := errors.Join(first.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()), first.WorkPushes(ctx)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := lagging.Get("receipt.guid-push"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("UNKNOWN: the lagging copy answers the push's receipt with %v, want no receipt", err)
		}
		if err := errors.Join(other.Observe(ctx, guidOr(receipts, "guid-push"), "push", basePushBody()), other.WorkPushes(ctx)); err != nil {
			t.Fatal(err)
		}
		if err := other.Observe(ctx, guidOr(receipts, "guid-sync-2"), "pull_request", syncOf(second, 2)); err != nil {
			t.Fatal(err)
		}
		notes := 0
		for _, key := range lagging.landed {
			if isPushKey(key) {
				notes++
			}
		}
		return costOf(t, mem, prs, c, lagging), notes
	}
	merged, noted := run(t, true)
	if noted != 0 {
		t.Errorf("the listener behind the lagging copy wrote %d push notes for the redelivery, want none: the push's receipt exists", noted)
	}
	if got := merged.owed[prs[0]]; got != 1 {
		t.Errorf("%s owes %d reads after the push and its redelivery, want 1", Key(prs[0]), got)
	}
	if got := merged.owed[second]; got != 2 {
		t.Errorf("%s owes %d reads after the push, its redelivery and a synchronize, want 2: a copy without the receipt hid it", Key(second), got)
	}
	main, _ := run(t, false)
	requireNoMoreThanMain(t, "a redelivery read through a lagging copy", merged, main, false)
}
