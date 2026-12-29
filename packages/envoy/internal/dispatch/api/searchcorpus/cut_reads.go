package searchcorpus

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func CutReadsCounts() SyntheticCounts {
	return SyntheticCounts{
		Projects: 2, Issues: 1_600,
		Documents: 1_400, Files: 1, Images: 1, Versions: 1, VersionedDocuments: 1,
		IssueComments: 1_500, DocumentComments: 20,
		Messages: 900, MessageAnswers: 50,
		Asks: 600, AskAnswers: 100, AskEdits: 50, AskResolutions: 50,
		IssueUpdates: 500, IssueCloses: 100, IssueClaims: 50, IssueReleases: 20,
		Results: 50, ChildStatuses: 20, Handoffs: 20,
		IssueWindows: 1_600, DocumentWindows: 3_000, CommentWindows: 3_000,
		MessageWindows: 1_800, AskWindows: 1_800,
	}
}

const CutReadsReachMargin = 50 * time.Millisecond

type CutReadsOptions struct {
	Ties, Compact, Unindexed bool
}

const cutReadsWindowStream = 3 << 32

func loadCutReadsWindows(ctx context.Context, database *store.Store, corpus *asOfSyntheticCorpus, identity string, compact bool) error {
	kinds := corpus.windowKinds()
	random := rand.New(rand.NewPCG(asOfSyntheticSeed, cutReadsWindowStream))
	components := make([]float64, embed.Dimension-1)
	// COPY encodes a row while the next one is drawn, so vectors cannot share a buffer.
	drawn, stop := make(chan []any, 256), make(chan struct{})
	defer close(stop)
	go func() {
		defer close(drawn)
		for _, of := range kinds {
			for index := range of.count {
				window := of.window(index%of.owners, index/of.owners+1, random)
				similarity := 0.3 + 0.65*random.Float64()
				asOfSyntheticUnit(random, components)
				vector := make([]byte, 4+4*embed.Dimension)
				binary.BigEndian.PutUint16(vector, embed.Dimension)
				binary.BigEndian.PutUint32(vector[4:], math.Float32bits(float32(similarity)))
				rest := math.Sqrt(1 - similarity*similarity)
				for component, value := range components {
					binary.BigEndian.PutUint32(vector[8+4*component:], math.Float32bits(float32(rest*value)))
				}
				select {
				case drawn <- corpus.windowRow(random, of.kind, window, identity, vector):
				case <-stop:
					return
				}
			}
		}
	}()
	rows := pgx.CopyFromFunc(func() ([]any, error) { return <-drawn, nil })
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the load of the windows: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var before int
	if err := tx.QueryRow(ctx, `select count(*) from public.embeddings`).Scan(&before); err != nil {
		return fmt.Errorf("count the rows of embeddings before the load of the windows: %w", err)
	}
	if before != 0 {
		return fmt.Errorf("embeddings holds %d rows before the load of the windows, want none, so that truncating it drops nothing", before)
	}
	if !compact {
		if _, err := tx.Exec(ctx, `truncate public.embeddings`); err != nil {
			return fmt.Errorf("truncate embeddings before the load of the windows: %w", err)
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"public", "embeddings"}, asOfSyntheticWindowColumns, rows); err != nil {
		return fmt.Errorf("load the windows: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the load of the windows: %w", err)
	}
	if !compact {
		if _, err := database.Pool.Exec(ctx, `vacuum full public.embeddings`); err != nil {
			return fmt.Errorf("rewrite embeddings after the load of the windows: %w", err)
		}
	}
	return nil
}

var cutReadsMirrorTriggers = []string{"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_clear"}

func BuildCutReadsCorpus(ctx context.Context, database *store.Store, counts SyntheticCounts, options CutReadsOptions, clock Clock) error {
	database.TextVersionsReachMargin = CutReadsReachMargin
	corpus, err := newAsOfSyntheticCorpus(counts.Scaled(1))
	if err != nil {
		return err
	}
	if err := corpus.copyEvents(ctx, database); err != nil {
		return err
	}
	derived, _, err := DeriveAsOfCorpus(ctx, database)
	if err != nil {
		return err
	}
	if !derived {
		return fmt.Errorf("derived no present table from corpus.events")
	}
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project); err != nil {
		return fmt.Errorf("read the project with the most issues: %w", err)
	}
	if !options.Compact {
		if err := dropAsOfSyntheticVectorIndexes(ctx, database); err != nil {
			return err
		}
	}
	if err := SetEmbeddingsTriggers(ctx, database, "disable", cutReadsMirrorTriggers...); err != nil {
		return err
	}
	if err := loadCutReadsWindows(ctx, database, corpus, embed.BedrockModel, options.Compact); err != nil {
		return err
	}
	if options.Ties {
		const similarity = 0.99
		vector := make([]float32, embed.Dimension)
		vector[0], vector[2] = similarity, float32(math.Sqrt(1-similarity*similarity))
		for _, kind := range []string{"issue", "ask_part", "message_block"} {
			if _, err := database.Pool.Exec(ctx, `update public.embeddings set embedding = $2::vector
				where kind = $1 and id in (select id from public.embeddings where kind = $1 and project_key = $3
					order by id limit 40)`, kind, embed.Literal(vector), project); err != nil {
				return fmt.Errorf("tie the first 40 %s windows: %w", kind, err)
			}
		}
	}
	if err := SetEmbeddingsTriggers(ctx, database, "enable", cutReadsMirrorTriggers...); err != nil {
		return err
	}
	if err := FillMeaningVectors(ctx, database); err != nil {
		return err
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		return fmt.Errorf("make the corpus's meaning_vectors partitions: %w", err)
	}
	if !options.Compact {
		cut := asof.CutAt(time.UnixMicro(corpus.newest).Add(time.Hour))
		if err := FillOfflineTextVersionsPast(ctx, database, cut, clock); err != nil {
			return err
		}
		if !options.Unindexed {
			if _, err := AsOfSyntheticFinish(ctx, database, "128MB", 0); err != nil {
				return err
			}
		}
	}
	var retiredGraphPresent bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_index
		where indexrelid = to_regclass('public.embeddings_cosine') and indrelid = 'public.embeddings'::regclass)`).Scan(&retiredGraphPresent); err != nil {
		return fmt.Errorf("read whether the retired embeddings_cosine index exists: %w", err)
	}
	if retiredGraphPresent {
		return fmt.Errorf("the historical corpus rebuilt the retired embeddings_cosine index")
	}
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		return fmt.Errorf("turn autovacuum off for the corpus database's tables: %w", err)
	}
	if !options.Compact {
		maintenance := "vacuum analyze"
		if options.Unindexed {
			maintenance += " public.embeddings, public.search_text_versions"
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, maintenance); err != nil {
			return fmt.Errorf("vacuum the corpus database: %w", err)
		}
	}
	return nil
}

func CutReadsPoint(ctx context.Context, database *store.Store) (project string, issues int, cut asof.Cut, err error) {
	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select project_key, count(*), (select max(created_at) from corpus.events)
		from public.issues group by 1 order by count(*) desc, 1 limit 1`).Scan(&project, &issues, &newest); err != nil {
		return "", 0, asof.Cut{}, fmt.Errorf("read the project with the most issues and the newest event: %w", err)
	}
	return project, issues, asof.CutAt(newest.Add(time.Hour)), nil
}
