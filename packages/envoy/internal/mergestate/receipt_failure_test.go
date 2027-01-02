package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errReceiptFault = errors.New("the bucket failed this receipt call")

// receiptFaultBucket fails the receipt's write, or its read, and passes every other call, each
// record's among them, to the bucket below.
type receiptFaultBucket struct {
	Bucket
	failWrite, failRead bool
}

func (b *receiptFaultBucket) PutExpiring(key string, value []byte, ttl time.Duration) error {
	if b.failWrite {
		return errReceiptFault
	}
	return b.Bucket.PutExpiring(key, value, ttl)
}

func (b *receiptFaultBucket) GetFromLeader(key string) ([]byte, uint64, error) {
	if b.failRead && strings.HasPrefix(key, receiptPrefix) {
		return nil, 0, errReceiptFault
	}
	return b.Bucket.GetFromLeader(key)
}

// A delivery whose receipt cannot be written, or cannot be read, is answered as main answers it
// once its records are written: Observe returns no error, so the webhook answers GitHub 2xx and
// not 503 (internal/webhook/github.go:599-603), and GitHub's redelivery sweep asks for no
// redelivery that main would not. The listener logs a warning instead. A repeat of the delivery
// owes no second read, because the record holds its token in flight, and a delivery never owes
// more reads than main, which applies every delivery. Here a synchronize of a subscribed pull
// request comes twice under one GUID and then once under a second GUID, on a bucket that fails the
// receipt's write and on one that fails its read. On a bucket that fails neither, the control, the
// same deliveries owe the same reads, the receipt is written and nothing is logged.
func TestAReceiptThatCannotBeWrittenOrReadFailsNoDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		failWrite, failRead bool
		// receipt says whether the first GUID's receipt is in the bucket at the end.
		receipt bool
		// warning is the warning the listener logs, "" for none.
		warning string
	}{
		{name: "the receipt's write fails", failWrite: true,
			warning: "merge state answers the delivery without its receipt: the receipt cannot be written"},
		{name: "the receipt's read fails", failRead: true, receipt: true,
			warning: "merge state applies the delivery as if it had no receipt: the receipt cannot be read"},
		{name: "the control, whose receipt calls succeed", receipt: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
			var logged logtest.Recorder
			l.Log = slog.New(&logged)
			l.Bucket = &receiptFaultBucket{Bucket: mem, failWrite: row.failWrite, failRead: row.failRead}
			seedOnMain(t, mem, testPR)
			sync := pullRequestBody("synchronize", "open", "main")
			observe := func(guid string) {
				t.Helper()
				if err := l.Observe(context.Background(), guid, "pull_request", sync); err != nil {
					t.Fatalf("the synchronize %s answered %v, want no error: a receipt that cannot be kept fails no delivery", guid, err)
				}
			}
			for range 2 {
				observe("guid-sync")
			}
			if got := owedSeq(t, mem, testPR); got != 1 {
				t.Errorf("the synchronize, told twice under one GUID, owes %d reads, want 1; main owes 2", got)
			}
			observe("guid-sync-2")
			if got := owedSeq(t, mem, testPR); got != 2 {
				t.Errorf("after a second GUID the pull request owes %d reads, want 2; main owes 3", got)
			}
			if _, written := receiptAt(t, mem, "guid-sync"); written != row.receipt {
				t.Errorf("the first GUID's receipt is written %t, want %t", written, row.receipt)
			}
			warned := 0
			for _, record := range logged.Records() {
				if record.Level == slog.LevelWarn && strings.Contains(record.Message, "receipt cannot be") {
					warned++
					if record.Message != row.warning {
						t.Errorf("the listener warned %q, want %q", record.Message, row.warning)
					}
				}
			}
			if (warned > 0) != (row.warning != "") {
				t.Errorf("the listener logged %d warnings about the receipt, want them %t", warned, row.warning != "")
			}
		})
	}
}

// receiptStallBucket holds each read of a receipt until stalled is closed, as a stream leader that
// does not answer holds it until the bus's request timeout, and passes every other call, each
// record's among them, to the bucket below.
type receiptStallBucket struct {
	Bucket
	stalled chan struct{}
}

func (b *receiptStallBucket) GetFromLeader(key string) ([]byte, uint64, error) {
	if strings.HasPrefix(key, receiptPrefix) {
		<-b.stalled
	}
	return b.Bucket.GetFromLeader(key)
}

// Medium 4: main's Observe read no receipt, so a delivery's record had the webhook's whole work
// time (about 15 s). A receipt read that the stream's leader does not answer waits for the bus's
// request timeout (10 s), and two such reads, or one and the record's write, can pass the webhook's
// deadline and answer GitHub 5xx for a delivery main answered. Here each receipt read stalls, and
// a synchronize comes with 6 s left: Observe must give the receipt up after 1 s (receiptTime),
// owe the pull request's read and answer within 3 s. Fails with the control that reads the receipt
// unbounded again (controls/fd1/fd1-m4-unbounded-receipt.patch): Observe answers only once the read
// is let go.
func TestAStalledReceiptReadLeavesTheDeliveryItsTime(t *testing.T) {
	t.Parallel()
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	stalled := make(chan struct{})
	t.Cleanup(func() { close(stalled) })
	l.Bucket = &receiptStallBucket{Bucket: mem, stalled: stalled}
	seedOnMain(t, mem, testPR)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		answered <- l.Observe(ctx, "guid-sync", "pull_request", pullRequestBody("synchronize", "open", "main"))
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("the synchronize answered %v, want no error: a receipt that cannot be read in time fails no delivery", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Observe did not answer within 3 s of a delivery with 6 s left while its receipt read stalled")
	}
	if got := owedSeq(t, mem, testPR); got != 1 {
		t.Errorf("the synchronize owes %d reads, want 1, as main owes", got)
	}
}

// slowNoteBucket holds each read of a receipt until freed is closed, as receiptStallBucket does,
// takes noteTime over each read of the push notes, and passes every other call to the bucket below.
type slowNoteBucket struct {
	Bucket
	freed    chan struct{}
	noteTime time.Duration
}

func (b *slowNoteBucket) Get(key string) ([]byte, uint64, error) {
	if isPushKey(key) {
		time.Sleep(b.noteTime)
	}
	return b.Bucket.Get(key)
}

func (b *slowNoteBucket) GetFromLeader(key string) ([]byte, uint64, error) {
	if strings.HasPrefix(key, receiptPrefix) {
		<-b.freed
	}
	return b.Bucket.GetFromLeader(key)
}

// fd1 Medium 4: main's Observe noted a base push at once (main listener.go:115-116), so the note
// had all the time the webhook left it. Here a push comes with 6 s left, its receipt read stalls,
// and its note takes 5.5 s, which fits main's time. Observe must store the note and answer no
// error, so the webhook answers 2xx and GitHub's redelivery sweep asks for no redelivery. Fails
// with the control that runs the receipt work before the note again
// (controls/receipt/receipt-m4-receipt-before-note.patch): the receipt takes 1 s, the note then
// passes the deadline, and Observe answers context.DeadlineExceeded, which the webhook answers 503.
func TestAStalledReceiptLeavesASlowBasePushNoteMainsTime(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
		freed := make(chan struct{})
		defer close(freed)
		l.Bucket = &slowNoteBucket{Bucket: mem, freed: freed, noteTime: 5500 * time.Millisecond}
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		if err := l.Observe(ctx, "guid-push", "push", basePushBody()); err != nil {
			t.Fatalf("the push answered %v, want no error: its note fits the time main gave it", err)
		}
		if kept := l.noted.take(); len(kept) != 1 {
			t.Errorf("the listener works %d notes of the push, want 1", len(kept))
		}
	})
}

// A repeat of a base push whose receipt exists stores its note and takes it out again
// (observePush). Its note replaced the first delivery's note of the same branch, which no listener
// has worked yet, so taking it out puts that note back: the push is still worked once, as the build
// that read the receipt before the note worked it. Passes at the base too, which stored no note for
// the repeat. Fails with the control that takes the note out without putting back what it replaced
// (controls/receipt/receipt-m4-unnote-drops-replaced.patch): the bucket keeps no note of the push.
func TestARepeatedBasePushPutsBackTheNoteItReplaced(t *testing.T) {
	t.Parallel()
	l, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	for range 2 {
		if err := l.Observe(t.Context(), "guid-push", "push", basePushBody()); err != nil {
			t.Fatal(err)
		}
	}
	key := pushNote{Owner: testPR.Owner, Repo: testPR.Repo, Branch: "main"}.key()
	value, _, err := mem.Get(key)
	if err != nil {
		t.Fatalf("the bucket keeps no note of the push: %v", err)
	}
	stored, err := decodePushes(key, value)
	if err != nil {
		t.Fatal(err)
	}
	noted := l.noted.take()
	if len(stored) != 1 || len(noted) != 1 || stored[0] != noted[0] {
		t.Errorf("the bucket keeps %v and the listener works %v, want the first delivery's note in both", stored, noted)
	}
}
