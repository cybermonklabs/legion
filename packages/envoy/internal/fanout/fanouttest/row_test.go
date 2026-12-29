package fanouttest

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRowNeverMovesBackForCoveredCopyResults(t *testing.T) {
	standing := copywrite.Result{
		Copy:   route.Copy{MessageID: "queued-10", Change: 1},
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 2},
		Before: 1, At: 200,
		Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: 20, MessageID: "standing-20", Change: 2},
	}
	row := &rowSession{}
	row.apply(rowChange{seq: 10, copy: &standing})
	if row.row.Copy != 2 || row.row.MessageID != "standing-20" || row.row.Change != 2 {
		t.Fatalf("row used queued identity instead of standing copy: %+v", row.row)
	}
	row.apply(rowChange{seq: 15, copy: &copywrite.Result{
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, Before: 2, At: 300,
		Header: native.CopyHeader{MailboxID: "mailbox", Kind: native.CopyKindGap},
	}})
	before := row.row
	before.Steps = slices.Clone(row.row.Steps)
	history := slices.Clone(row.history)
	row.apply(rowChange{seq: 20, copy: &standing})
	if !reflect.DeepEqual(row.row, before) || !slices.Equal(row.history, history) {
		t.Fatalf("covered copy moved row back or changed history: row=%+v history=%v", row.row, row.history)
	}
	row.apply(rowChange{seq: 21, copy: &copywrite.Result{Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 3}, Header: standing.Header}})
	if !reflect.DeepEqual(row.row, before) || !slices.Equal(row.history, history) {
		t.Fatalf("equal copy rewrote row or history: row=%+v history=%v", row.row, row.history)
	}
	row.apply(rowChange{seq: 30, copy: &copywrite.Result{
		Answer: copywrite.Answer{Outcome: copywrite.Stored, Seq: 4}, Before: 3, At: 400,
		Header: native.CopyHeader{MailboxID: "mailbox", LogID: "log", LogSeq: 30, MessageID: "later-30", Change: 4},
	}})
	if row.row.Copy != 4 || row.row.LogSeq != 30 || row.row.MessageID != "later-30" || !slices.Equal(row.history, []uint64{3, 2}) {
		t.Fatalf("later copy did not advance row: %+v history=%v", row.row, row.history)
	}
}
