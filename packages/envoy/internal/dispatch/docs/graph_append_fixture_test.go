package docs

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGraphAppendFixtureRows(t *testing.T) {
	for _, fixture := range []struct {
		name                        string
		batch, versions, background int
	}{
		{"small", 16, 3, 0},
		{"large", 1000, 4, 100_000},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			database := storetest.Open(t)
			service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
			t.Cleanup(func() {
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Error(err)
				}
			})
			seedGraphAppendFixture(t, database, fixture.background)
			for version := 1; version <= fixture.versions; version++ {
				markdown := strings.Repeat("# a\n", version*fixture.batch)
				rendered := versionIndexRendering(t, markdown)
				writeGraphAppendFixtureVersion(t, database, service, version, rendered)
			}
			storetest.RequireNoMarkedCause(t, database, "every committed fixture version")
			var indexed int
			if err := database.Pool.QueryRow(t.Context(), `select version from document_block_versions where artifact_id = $1`, graphAppendFixtureID).Scan(&indexed); err != nil || indexed != fixture.versions {
				t.Fatalf("the index stands at version %d with error %v, want %d", indexed, err, fixture.versions)
			}
			for _, table := range []struct {
				name, query string
				minimum     int
			}{
				{"graph_nodes", `select to_jsonb(n)::text from graph_nodes n where n.project_key = 'APPND' or n.id like 'APPND-1/spec%' or n.id like 'append-background-%' order by n.kind, n.id`, fixture.batch*fixture.versions + fixture.background},
				{"graph_tuples", `select to_jsonb(g)::text from graph_tuples g where g.from_id like 'APPND-1/spec%' or g.source_event between 99000001 and 99000004 order by g.seq`, fixture.batch * fixture.versions},
				{"artifact_versions", `select to_jsonb(v)::text from artifact_versions v where v.artifact_id = '66b25e4a-d729-4f63-8484-dbf9ef0d3997' order by v.number`, fixture.versions},
				{"events", `select to_jsonb(e)::text from events e where e.issue_key = 'APPND-1' or e.artifact_id = '66b25e4a-d729-4f63-8484-dbf9ef0d3997' order by e.id`, fixture.versions},
			} {
				file := fixture.name + "-" + table.name + ".jsonl"
				count := writeGraphAppendFixtureRows(t, database, file, table.query)
				if count < table.minimum {
					t.Fatalf("%s contains %d rows, want at least %d", file, count, table.minimum)
				}
				t.Logf("graph append fixture %s rows=%d", file, count)
			}
		})
	}
}

const graphAppendFixtureID = "66b25e4a-d729-4f63-8484-dbf9ef0d3997"

func seedGraphAppendFixture(t *testing.T, database *store.Store, background int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('APPND', 'Append fixture', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		values ('APPND-1', 'APPND', 1, 'Headings', '{"kind":"user","id":"alice"}', 'U', '2026-11-10T00:00:00Z', '2026-11-10T00:00:00Z');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ('66b25e4a-d729-4f63-8484-dbf9ef0d3997', 'APPND-1', 'APPND', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}', '2026-11-10T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		select 'interaction', 'append-background-' || lpad(n::text, 8, '0'), 'interaction', 'project', 'live',
		       '2026-11-10T00:00:00Z'::timestamptz, '{"kind":"user","id":"alice"}'::jsonb, 0, 'APPND'
		from generate_series(1, $1::int) n
		union all select 'interaction', 'APPND-1/spec#b-00000001', 'interaction', 'project', 'live',
		       '2026-11-10T00:00:00Z', '{"kind":"user","id":"alice"}', 42, 'APPND'
	`, background); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `analyze graph_nodes`); err != nil {
		t.Fatal(err)
	}
}

func writeGraphAppendFixtureVersion(t *testing.T, database *store.Store, service *Service, version int, rendered renderedTree) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	queued, ledger := queueWrites(ctx, tx)
	at := time.Date(2026, 11, 10, 0, version, 0, 0, time.UTC)
	ledger.SeedNow(at)
	id := fmt.Sprintf("6d3f5400-9405-4235-bd38-%012d", version)
	cause := int64(99_000_000 + version)
	if _, opened, err := lockArtifactOwner(queued, tx, graphAppendFixtureID); err != nil || !opened {
		t.Fatalf("lock the open fixture document: opened=%t, err=%v", opened, err)
	}
	if _, err := tx.Exec(queued, `insert into artifact_versions (id, artifact_id, number, markdown, authors, created_at)
		values ($1, $2, $3, $4, '[{"kind":"user","id":"alice"}]', $5)`, id, graphAppendFixtureID, version, rendered.markdown, at); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, staged, err := service.indexDocument(queued, tx, graphAppendFixtureID, version, at, rendered.markdown, rendered, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := write(queued, tx, func(b *store.WriteBatch) error {
		b.Queue("record the fixture version's cause", `
			insert into events (id, issue_key, seq, type, actor, payload, notify, created_at, published_at)
			values ($1, 'APPND-1', $2, 'artifact.version', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('artifact_id', $3::text, 'version', jsonb_build_object('number', $2::int)), false, $4, $4)
		`, cause, version, graphAppendFixtureID, at)
		graphstore.QueueCaused(b, staged, cause)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.writes.Send(queued); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("graph append version=%d blocks=%d write=%.6fs", version, len(rendered.offsets), time.Since(began).Seconds())
	var attributed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = 'block' and id like 'APPND-1/spec#%' and source_event = $1`, cause).Scan(&attributed); err != nil || attributed == 0 {
		t.Fatalf("fixture version %d attributed %d blocks to event %d, error %v", version, attributed, cause, err)
	}
}

func writeGraphAppendFixtureRows(t *testing.T, database *store.Store, name, query string) int {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Fatal("Bazel did not provide an output directory for row comparison")
	}
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	writer := bufio.NewWriter(file)
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.WriteString(row + "\n"); err != nil {
			t.Fatal(err)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	return count
}
