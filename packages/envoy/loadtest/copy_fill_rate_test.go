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
	for _, size := range []struct{ items, sessions int }{{1000, 1}, {5000, 1}, {10000, 4}} {
		items := size.items
		t.Run(fmt.Sprintf("items=%d/sessions=%d", items, size.sessions), func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, "f860341")
			fillFixtureExec(t, db, `begin;
				set local session_replication_role=replica;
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
				select md5('message'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}','violin message' from generate_series(3,$1::int) n;
				commit`, pgx.QueryExecModeSimpleProtocol, items/5)
			prepareFillFixture(t, db)
			baseline := fmt.Sprintf(`{"multiple":1,"search_sources":{"issue":%d,"document":%d,"comment":%d,"ask":%d,"message":%d}}`, items/5, items/5, items/5, items/5, items/5)
			fillFixtureExec(t, db, `update public.loadtest_copy_progress set record=$1 where copy_id='fixture' and step='census'`, baseline)
			out := t.TempDir()
			if err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture", FillWorkers: size.sessions}, out); err != nil {
				t.Fatal(err)
			}
			var ahead float64
			if err := db.Pool.QueryRow(t.Context(), `with placed as (select kind, row_number() over (order by ctid) as place from public.search_items),
				shares as (select p.place, count(*) filter (where p.kind = k.kind) over (partition by k.kind order by p.place)::float8 / k.total as share
					from placed p cross join (select kind, count(*) as total from public.search_items group by kind) k)
				select max(ahead) from (select max(share) - min(share) as ahead from shares group by place) places`).Scan(&ahead); err != nil {
				t.Fatal(err)
			}
			if ahead > 0.5 {
				t.Errorf("at one place of search_items a kind is %.0f%% of its rows ahead of another, want the kinds to take turns", 100*ahead)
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
