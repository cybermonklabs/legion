package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCopySearchFillReportsTimesAndRates(t *testing.T) {
	for _, items := range []int{1000, 5000} {
		t.Run(fmt.Sprintf("items=%d", items), func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, "f860341")
			if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `set local session_replication_role=replica;
				insert into public.issues(key,project_key,number,title,created_by,rank,created_at)
				select 'FILL-'||n,'FILL',n,'orchard survey','{"kind":"user","id":"fixture@example.invalid"}',lpad(n::text,8,'0'),'2026-12-01' from generate_series(3,$1::int) n;
				insert into public.artifacts(id,issue_key,project_key,slug,name,kind,is_primary,created_by,ref_key)
				select md5('document'||n)::uuid,'FILL-'||n,'FILL','survey-'||n,'Survey.md','doc',true,'{"kind":"user","id":"fixture@example.invalid"}','FILL-'||n||'/survey-'||n from generate_series(3,$1::int) n;
				insert into public.artifact_versions(id,artifact_id,number,markdown,created_at)
				select md5('version'||n)::uuid,md5('document'||n)::uuid,1,'glacier orchard survey','2026-12-01' from generate_series(3,$1::int) n;
				insert into public.document_search(artifact_id,number,created_at,search)
				select md5('document'||n)::uuid,1,'2026-12-01','orchard'::tsvector from generate_series(3,$1::int) n;
				insert into public.comments(id,issue_key,author,body)
				select md5('comment'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}','harbour comment' from generate_series(3,$1::int) n;
				insert into public.asks(id,issue_key,author,question)
				select md5('ask'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}','orchard question' from generate_series(3,$1::int) n;
				insert into public.messages(id,issue_key,author,body)
				select md5('message'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}','violin message' from generate_series(3,$1::int) n`, pgx.QueryExecModeSimpleProtocol, items/5)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			prepareFillFixture(t, db)
			baseline := fmt.Sprintf(`{"multiple":1,"search_sources":{"issue":%d,"document":%d,"comment":%d,"ask":%d,"message":%d}}`, items/5, items/5, items/5, items/5, items/5)
			fillFixtureExec(t, db, `update public.loadtest_copy_progress set record=$1 where copy_id='fixture' and step='census'`, baseline)
			out := t.TempDir()
			if err := runCopySearchFill(t.Context(), db, "fixture", out); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(out, "copy-fills.json"))
			if err != nil {
				t.Fatal(err)
			}
			var record struct {
				StartedAt     time.Time          `json:"started_at"`
				EndedAt       time.Time          `json:"ended_at"`
				RowsPerSecond float64            `json:"rows_per_second"`
				Rates         map[string]float64 `json:"rows_per_second_by_kind"`
			}
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if record.StartedAt.IsZero() || !record.EndedAt.After(record.StartedAt) || record.RowsPerSecond <= 0 || len(record.Rates) != 5 {
				t.Fatalf("missing timing or rate: %s", raw)
			}
			t.Logf("items=%d seconds=%.6f rows_per_second=%.2f", items, record.EndedAt.Sub(record.StartedAt).Seconds(), record.RowsPerSecond)
			for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
				if record.Rates[kind] <= 0 {
					t.Errorf("%s has no positive rate", kind)
				}
				t.Logf("items=%d kind=%s rows_per_second=%.2f", items, kind, record.Rates[kind])
			}
		})
	}
}
