//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
)

const mostOwedNotices = 252

func largestRecordTable() string {
	best, rows := fitted(recordTable)
	for ; ; rows++ {
		made := canonical(recordTable(rows + 1))
		if !storable(made) {
			return best
		}
		best = made
	}
}

func TestMeasureOwedEditNotices(t *testing.T) {
	table := largestRecordTable()
	edited := smallEdit(table)
	t.Logf("MEASURE input | table like INFRA-4518's plan | bytes %d, %d | limit %d", len(table), len(edited), pmdoc.MaxDocumentBytes)
	for _, size := range []struct {
		name string
		owed int
	}{{"today", mostOwedNotices}, {"ten times", 10 * mostOwedNotices}} {
		t.Run(size.name, func(t *testing.T) {
			r := newNoticeRig(t)
			for index := range size.owed {
				before, after := "First words of the plan.\n", "First words of the second plan.\n"
				if index == 0 {
					before, after = table, edited
				}
				document := createIssueDocument(t, r.database, 1000+index, "First.")
				r.store(t, document, 2, before)
				r.store(t, document, 3, after)
				holdmeasure.Seed(t, r.database.Pool, `insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
					values ($1, 2, 3, '["alice"]', '{"kind":"user","id":"alice"}', now() - interval '1 hour' + $2::int * interval '1 millisecond')`, document, index)
			}
			holdmeasure.Settle(t, r.database.Pool)
			r.tracer.Reset()
			sent, passes := 0, 0
			for {
				now, err := r.service.sendDueEditNotices(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if now == 0 {
					break
				}
				sent, passes = sent+now, passes+1
			}
			holds := r.tracer.Holds()
			if sent != size.owed || len(holds) != size.owed {
				t.Fatalf("MEASURE failed | sent %d, holds %d, want %d", sent, len(holds), size.owed)
			}
			label := fmt.Sprintf("edit-notices, %s: %d owed, one of them for a document of %d B", size.name, size.owed, len(edited))
			holds[0].Report(t, label+", the hold for the large document", noticeSections)
			longest := holds[0]
			for _, hold := range holds {
				if hold.Held() > longest.Held() {
					longest = hold
				}
			}
			t.Logf("MEASURE holds | %s | %d in %d passes", label, len(holds), passes)
			longest.Report(t, label+", the longest hold", noticeSections)
			longest.List(t, "edit-notices, "+size.name, 8)
		})
	}
}
