package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// BenchmarkTheIndexOfAnEditedVersion times the index step of an agent edit's version write
// (indexDocument with the write's own rendering, its writes queued and then sent, as
// writeVersionTx runs it) on 100 KiB and 1 MiB of prose (proseMarkdown). Version 1 is written
// and indexed outside the timer; version 2 changes one word of the middle section's paragraph
// and keeps every block id, and each iteration indexes it in a transaction that is rolled back,
// so every iteration does the same work over the same stored rows.
func BenchmarkTheIndexOfAnEditedVersion(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		var fixture *versionIndexFixture
		var cleanups []func()
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			if fixture == nil {
				fixture = newVersionIndexFixture(roomLoadFixtureTB{TB: b, cleanups: &cleanups}, size)
			}
			fixture.run(b)
		})
		for index := len(cleanups) - 1; index >= 0; index-- {
			cleanups[index]()
		}
	}
}

type versionIndexFixture struct {
	database   *store.Store
	service    *Service
	artifactID string
	versionAt  time.Time
	rendered   renderedTree
}

func newVersionIndexFixture(tb testing.TB, size int) *versionIndexFixture {
	tb.Helper()
	ctx := context.Background()
	database := storetest.Open(tb)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(tb, func() {
		drainToGiveUp(tb, service)
		if err := docstest.Shutdown(tb, context.Background(), service); err != nil {
			tb.Errorf("shutdown version index benchmark service: %v", err)
		}
	})
	before := proseMarkdown(tb, size)
	middle := strings.Count(before, "## Section ") / 2
	edited := fmt.Sprintf("Paragraph %d holds", middle)
	if strings.Count(before, edited) != 1 {
		tb.Fatalf("the prose holds %q %d times, want once", edited, strings.Count(before, edited))
	}
	after := strings.Replace(before, edited, fmt.Sprintf("Paragraph %d now holds", middle), 1)
	first, second := versionIndexRendering(tb, before), versionIndexRendering(tb, after)
	if len(first.offsets) != len(second.offsets) {
		tb.Fatalf("the edit changed the block count from %d to %d, want one paragraph's text changed", len(first.offsets), len(second.offsets))
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		tb.Fatalf("create the benchmark's issue: %v", err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('DOC-1', 'DOC', 'document', 'document.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		tb.Fatalf("create the benchmark's document: %v", err)
	}
	fixture := &versionIndexFixture{database: database, service: service, artifactID: artifactID}
	fixture.versionAt = fixture.writeVersion(tb, 1, first.markdown)
	if err := fixture.index(ctx, 1, first, func(tx pgx.Tx) error { return tx.Commit(ctx) }); err != nil {
		tb.Fatalf("index version 1 of the benchmark's document: %v", err)
	}
	fixture.versionAt, fixture.rendered = fixture.writeVersion(tb, 2, second.markdown), second
	if err := fixture.index(ctx, 2, second, fixture.wonTheFence); err != nil {
		tb.Fatalf("index version 2 of the benchmark's document: %v", err)
	}
	return fixture
}

func versionIndexRendering(tb testing.TB, markdown string) renderedTree {
	tb.Helper()
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b-%08d", minted)
	})
	if err != nil {
		tb.Fatalf("parse the benchmark's prose: %v", err)
	}
	rendered, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		tb.Fatalf("render the benchmark's prose: %v", err)
	}
	return renderedTree{tree: tree, markdown: rendered, offsets: offsets}
}

func (f *versionIndexFixture) writeVersion(tb testing.TB, number int, markdown string) time.Time {
	tb.Helper()
	var at time.Time
	if err := f.database.Pool.QueryRow(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
		returning created_at
	`, f.artifactID, number, markdown).Scan(&at); err != nil {
		tb.Fatalf("write version %d of the benchmark's document: %v", number, err)
	}
	return at
}

func (f *versionIndexFixture) index(ctx context.Context, version int, rendered renderedTree, end func(pgx.Tx) error) error {
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	queued, ledger := queueWrites(ctx, tx)
	if _, err := f.service.indexDocument(queued, tx, f.artifactID, version, f.versionAt, rendered.markdown, rendered, nil, indexWhole); err != nil {
		return err
	}
	if err := ledger.writes.Send(queued); err != nil {
		return err
	}
	return end(tx)
}

func (f *versionIndexFixture) wonTheFence(tx pgx.Tx) error {
	var stands *int
	if err := tx.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1`, f.artifactID).Scan(&stands); err != nil {
		return err
	}
	if stands == nil || *stands != 2 {
		return fmt.Errorf("the index of version 2 left the blocks standing at %v, want 2: it lost the revision fence and measures nothing", stands)
	}
	return nil
}

func (f *versionIndexFixture) run(b *testing.B) {
	ctx := context.Background()
	rollBack := func(pgx.Tx) error { return nil }
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := f.index(ctx, 2, f.rendered, rollBack); err != nil {
			b.Fatalf("index version 2 of the benchmark's document: %v", err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(len(f.rendered.offsets)), "blocks/op")
}
