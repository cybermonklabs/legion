package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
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
