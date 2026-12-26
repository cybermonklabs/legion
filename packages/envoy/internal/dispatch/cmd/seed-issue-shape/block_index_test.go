package seedissueshape

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *seeder) indexDocuments(ctx context.Context, tx pgx.Tx, artifacts []writtenArtifact) error {
	started := time.Now()
	defer func() { s.indexTime += time.Since(started) }()
	for _, a := range artifacts {
		if a.Kind != "doc" || a.TextTarget {
			continue
		}
		if err := s.indexDocument(ctx, tx, a); err != nil {
			return fmt.Errorf("index the blocks of %s: %w", a.ref, err)
		}
	}
	return nil
}

func (s *seeder) indexDocument(ctx context.Context, tx pgx.Tx, a writtenArtifact) error {
	var number int
	var markdown string
	var at time.Time
	err := tx.QueryRow(ctx, `
		select number, markdown, created_at from artifact_versions
		where artifact_id = $1 and markdown is not null
		order by number desc limit 1`, a.id).Scan(&number, &markdown, &at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read its newest Markdown version: %w", err)
	}
	located := text.ExtractAt(markdown, text.Origins{})
	_, won, stated, err := refs.IndexBlocks(ctx, tx, s.form, a.id, number, at, markdown, nil, located, nil, text.Origins{}, refs.TypedFacts{})
	switch {
	case err != nil:
		return err
	case !won:
		return fmt.Errorf("the pass at version %d lost the revision fence, so it wrote nothing", number)
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		return fmt.Errorf("record what the block index stated: %w", err)
	}
	if err := refs.WriteDocumentWindows(ctx, tx, a.id, markdown, nil); err != nil {
		return fmt.Errorf("write its windows: %w", err)
	}
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", a.id, text.Refs(located), &at)
	if err != nil {
		return fmt.Errorf("plan its references: %w", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.SettlingForms().Queue(b)
		refs.QueueRecordExcerpts(b, a.id, number, refs.MentionExcerpts(markdown, nil, located, text.Origins{}))
		return nil
	}); err != nil {
		return fmt.Errorf("write its references: %w", err)
	}
	s.written.Indexed++
	return nil
}

func seededDocuments(shapes []Shape) (indexed, owed []string) {
	for _, shape := range shapes {
		artifacts := shape.Artifacts
		if shape.aggregate() {
			artifacts = shape.aggregateArtifacts()
		}
		for _, a := range artifacts {
			if a.Kind != "doc" || !slices.ContainsFunc(a.plannedVersions(), func(v plannedVersion) bool { return v.markdown }) {
				continue
			}
			kind, owner := a.owner(ownerIssue, shape.Key)
			if a.TextTarget {
				owed = append(owed, refKey(kind, owner, a.Name))
			} else {
				indexed = append(indexed, refKey(kind, owner, a.Name))
			}
		}
	}
	slices.Sort(indexed)
	slices.Sort(owed)
	return indexed, owed
}

func checkTheBlockIndex(t *testing.T, database *store.Store, shapes []Shape, wrote written) {
	ctx := t.Context()
	indexed, owed := seededDocuments(shapes)
	if len(indexed) == 0 || len(owed) == 0 {
		t.Fatalf("the shapes give %d documents the seed indexes and %d text targets; the check needs both", len(indexed), len(owed))
	}
	if wrote.Indexed != len(indexed)+wrote.Primaries {
		t.Errorf("the seed wrote the block index of %d documents; the shapes give %d whose newest version it writes, and the shapes' other issues %d primary documents",
			wrote.Indexed, len(indexed), wrote.Primaries)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from public.document_block_versions where version is null)
		     + (select count(*) from public.block_grammar_owed)`).Scan(&count); err != nil {
		t.Fatalf("read what Dispatch owes a block index: %v", err)
	}
	if count != len(owed) {
		t.Errorf("seed-finish's count of what Dispatch owes a block index reads %d after the seed, want %d, the text targets' documents", count, len(owed))
	}
	var unversioned []string
	rows, err := database.Pool.Query(ctx, `
		select a.ref_key from document_block_versions b join artifacts a on a.id = b.artifact_id
		where b.version is null order by a.ref_key`)
	if err == nil {
		unversioned, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the documents owed a block index: %v", err)
	}
	if !slices.Equal(unversioned, owed) {
		t.Errorf("the documents owed a block index after the seed are %q, want the text targets' %q", unversioned, owed)
	}
	if owing := indexedOwing(t, database, indexed); len(owing) > 0 {
		t.Errorf("documents the seed indexed are owed work after the seed: %q", owing)
	}
	windowed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", len(indexed)+len(owed))
	if err != nil {
		t.Fatal(err)
	}
	if len(windowed) > 0 {
		t.Errorf("the window arm lists %d documents owed their windows after the seed, want none: %q", len(windowed), windowed)
	}

	service := docs.New(docs.Deps{Store: database, Origins: text.NewOrigins(checkedServerURL), Settle: time.Hour})
	defer func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	}()
	tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one tick of the block-index duty: %v", err)
	}
	if tick.Documents != len(owed) || tick.OwedDocuments != 0 {
		t.Errorf("one tick of the block-index duty over the seed indexes %d documents and leaves %d owed, want the %d text targets' and none: %+v",
			tick.Documents, tick.OwedDocuments, len(owed), tick)
	}
	if owing := indexedOwing(t, database, indexed); len(owing) > 0 {
		t.Errorf("documents the seed indexed are owed work after a tick of the block-index duty: %q", owing)
	}
}

func indexedOwing(t *testing.T, database *store.Store, indexed []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('%s: at version %s of %s, store mark %s, windows owed %s, whole grammar owed %s, forms owed %s',
		              e.ref, coalesce(b.version::text, 'none'), coalesce(n.newest::text, 'none'),
		              b.store_owed_at is not null, b.windows_owed_at is not null, g.owed, f.owed)
		from unnest($1::text[]) e(ref)
		left join artifacts a on a.ref_key = e.ref
		left join document_block_versions b on b.artifact_id = a.id
		left join lateral (select max(v.number) as newest from artifact_versions v
		                   where v.artifact_id = a.id and v.markdown is not null) n on true
		cross join lateral (select exists (select 1 from refs_grammar_owed o where o.kind = 'artifact' and o.id = a.id) as owed) g
		cross join lateral (select exists (select 1 from refs_forms_owed o where o.kind = 'artifact' and o.id = a.id) as owed) f
		where b.version is distinct from n.newest or b.version is null
		   or b.store_owed_at is not null or b.windows_owed_at is not null or g.owed or f.owed
		order by e.ref`, indexed)
	if err == nil {
		var owing []string
		if owing, err = pgx.CollectRows(rows, pgx.RowTo[string]); err == nil {
			return owing
		}
	}
	t.Fatalf("read what the documents the seed indexed are owed: %v", err)
	return nil
}
