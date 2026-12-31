package upkeep_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

var coveragePaths = []string{"/api/v1/search/coverage", "/api/v2/search-coverage"}

func openCoverageFixture(t *testing.T, dropped bool) *fixture {
	t.Helper()
	f := openFixture(t, dropped)
	f.Store = storetest.WithCoverageClock(t, f.Store)
	return f
}

func sourceCoverage(t *testing.T, f *fixture, id string) map[string]model.SearchCoverageCounts {
	t.Helper()
	sql, err := os.ReadFile("../embedqueue/testdata/head_coverage_query.sql")
	must(t, err)
	rows, err := f.Pool.Query(t.Context(), string(sql), id)
	must(t, err)
	defer rows.Close()
	counts := make(map[string]model.SearchCoverageCounts)
	for rows.Next() {
		var kind string
		var indexed bool
		var n model.SearchCoverageCounts
		must(t, rows.Scan(&kind, &indexed, &n.Items, &n.Current, &n.Failed, &n.OldestLackingSeconds))
		if indexed {
			n.Lacking = n.Items - n.Current - n.Failed
		}
		if n.OldestLackingSeconds != nil {
			*n.OldestLackingSeconds = max(*n.OldestLackingSeconds, 0)
		}
		counts[kind] = n
	}
	must(t, rows.Err())
	return counts
}

func compareCoverage(t *testing.T, marker string, report model.SearchCoverage, source map[string]model.SearchCoverageCounts) {
	t.Helper()
	got := map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock,
		"comment_block": report.Kinds.CommentBlock, "message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	}
	for _, n := range report.NotIndexed {
		got[n.Kind] = model.SearchCoverageCounts{Items: n.Items}
	}
	for kind := range source {
		if _, ok := got[kind]; !ok {
			t.Errorf("%s: did not return %s", marker, kind)
		}
	}
	for kind, actual := range got {
		compareCoverageCounts(t, marker+" "+kind, actual, source[kind])
	}
	var total model.SearchCoverageCounts
	for _, kind := range []string{"issue", "document_block", "comment_block", "message_block", "ask_part"} {
		n := source[kind]
		total.Items += n.Items
		total.Current += n.Current
		total.Lacking += n.Lacking
		total.Failed += n.Failed
		if n.OldestLackingSeconds != nil && (total.OldestLackingSeconds == nil || *n.OldestLackingSeconds > *total.OldestLackingSeconds) {
			total.OldestLackingSeconds = n.OldestLackingSeconds
		}
	}
	compareCoverageCounts(t, marker+" total", report.Total, total)
}

func compareCoverageCounts(t *testing.T, marker string, actual, want model.SearchCoverageCounts) {
	t.Helper()
	a, b := actual.OldestLackingSeconds, want.OldestLackingSeconds
	actual.OldestLackingSeconds, want.OldestLackingSeconds = nil, nil
	if actual != want || (a == nil) != (b == nil) || a != nil && b != nil && *a != *b {
		t.Errorf("%s: counts %+v age %v, source %+v age %v", marker, actual, ageText(a), want, ageText(b))
	}
}

func ageText(n *int64) string {
	if n == nil {
		return "none"
	}
	return fmt.Sprint(*n)
}

func requireCoverageRoutes(t *testing.T, f *fixture, identity string) {
	t.Helper()
	storetest.WithCoverageComparison(t, f.Store, true, func(time.Time) {
		gate, err := upkeep.ReadGate(t.Context(), f.Pool)
		must(t, err)
		if !gate.On {
			t.Fatal("the source oracle requires the upkeep coverage path to remain active")
		}
		for _, path := range coveragePaths {
			var report model.SearchCoverage
			must(t, json.Unmarshal(f.request(t, http.MethodGet, path, nil, http.StatusOK), &report))
			if identity == "" && report.Identity != nil || identity != "" && (report.Identity == nil || *report.Identity != identity) {
				t.Fatalf("%s named identity %v, want %q", path, report.Identity, identity)
			}
			compareCoverage(t, path, report, sourceCoverage(t, f, identity))
		}
	})
}

func requireDirectCoverage(t *testing.T, f *fixture, marker, identity string) {
	t.Helper()
	storetest.WithCoverageComparison(t, f.Store, true, func(time.Time) {
		gate, err := upkeep.ReadGate(t.Context(), f.Pool)
		must(t, err)
		if !gate.On {
			t.Fatal("the source oracle requires the upkeep coverage path to remain active")
		}
		report, err := embedqueue.Coverage(t.Context(), f.Store, identity)
		must(t, err)
		compareCoverage(t, marker, report, sourceCoverage(t, f, identity))
	})
}

func TestAPlainSQLWriteOfAVectorRowIsCountedOnce(t *testing.T) {
	f := openCoverageFixture(t, true)
	dev := embed.NewDev()
	f.api(t, func(input *api.DepsInput) { input.Embedder = dev })
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Current issue", "Its current spec")
	saveVector(t, f, issue.Key, currentText(t, f, issue.Key))
	exec(t, f.Pool, `update embeddings set model=$1 where kind='issue' and id=$2`, dev.Identity(), issue.Key)
	drain(t, w, f)
	const storeWindow = `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
		values ('document_block',$1,'current','hash','hash',$2,$3::text::vector,'2025-02-01')`
	const first, second = "plain#1", "plain#2"
	assert := func(label string) {
		t.Helper()
		requireDirectCoverage(t, f, label, dev.Identity())
	}

	exec(t, f.Pool, `delete from embeddings where kind='issue' and id=$1`, issue.Key)
	assert("deleted the current issue vector")
	exec(t, f.Pool, storeWindow, first, "older-model", vector)
	assert("inserted a window")
	exec(t, f.Pool, `update embeddings set model=$1 where kind='document_block'`, dev.Identity())
	assert("updated the stored window")
	tx := begin(t, f, pgx.RepeatableRead)
	_, err := tx.Exec(t.Context(), `update embeddings set model='older-model' where kind='document_block' and id=$1`, first)
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "25001" {
		t.Fatalf("a vector row's model changed under REPEATABLE READ: %v, want SQLSTATE 25001", err)
	}
	must(t, tx.Rollback(t.Context()))
	tx = begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `update embeddings set model='older-model' where kind='document_block' and id=$1`, first)
	must(t, tx.Commit(t.Context()))
	requireCoverageRoutes(t, f, dev.Identity())

	exec(t, f.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
		values ('document_block',$1,'current','hash','2025-02-01')`, second)
	tx = begin(t, f, pgx.ReadCommitted)
	exec(t, tx, storeWindow, second, dev.Identity(), vector)
	exec(t, tx, `delete from embedding_queue where kind='document_block' and id=$1`, second)
	must(t, tx.Commit(t.Context()))
	assert("stored a queued window")
	drain(t, w, f)
	assert("worker drained every own-source mark")
	requireCoverageRoutes(t, f, dev.Identity())
}

func TestAKeywordBacklogLeavesBothRoutesAnswering(t *testing.T) {
	f := openCoverageFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	exec(t, f.Pool, `insert into search_upkeep_marks (source) select 'keyword' from generate_series(1,100001)`)
	f.create(t, "Title", "A committed spec")
	requireCoverageRoutes(t, f, "")
	if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); n == 0 || n > 5 {
		t.Fatalf("the API write left %d owned marks, want one small write's marks", n)
	}
}

func TestTheOldestLackingOfAWindowStoredUnderAnotherModel(t *testing.T) {
	dev := embed.NewDev()
	for _, id := range []string{dev.Identity(), ""} {
		t.Run(fmt.Sprintf("identity=%q", id), func(t *testing.T) {
			f := openCoverageFixture(t, true)
			f.api(t, func(input *api.DepsInput) {
				if id != "" {
					input.Embedder = dev
				}
			})
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			exec(t, f.Pool, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
				values ('document_block','oldest#b1','original','old','old','other-model',$1::text::vector,'2025-01-02')`, vector)
			requireCoverageRoutes(t, f, id)
			from := 1
			for _, n := range []int{20, 40} {
				tx := begin(t, f, pgx.ReadCommitted)
				exec(t, tx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
					select 'document_block','shadowed#'||g,'original','old','old','other-model',$3::text::vector,'2025-01-01'
					from generate_series($1::int,$2::int) g`, from, n, vector)
				exec(t, tx, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
					select 'document_block','shadowed#'||g,'new','new','2025-01-03'
					from generate_series($1::int,$2::int) g`, from, n)
				must(t, tx.Commit(t.Context()))
				requireCoverageRoutes(t, f, id)
				from = n + 1
			}
			exec(t, f.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
				values ('document_block','oldest#b1','new','new','2025-01-02 12:00:00Z')`)
			requireCoverageRoutes(t, f, id)
		})
	}
}
