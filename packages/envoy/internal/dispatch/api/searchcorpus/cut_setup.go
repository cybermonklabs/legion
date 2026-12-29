package searchcorpus

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

//go:embed asof_corpus_derive.test.sql
var corpusDerivation string

var derivedTables = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages",
}

func DeriveAsOfCorpus(ctx context.Context, database *store.Store) (bool, map[string]int64, error) {
	var filled, copied bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		return false, nil, fmt.Errorf("read whether the event copy is derived: %w", err)
	}
	if !copied {
		return false, nil, nil
	}
	if !filled {
		if _, err := database.Pool.Exec(ctx, corpusDerivation); err != nil {
			return false, nil, fmt.Errorf("derive the present tables from the copy: %w", err)
		}
		for _, table := range derivedTables {
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public."+table); err != nil {
				return false, nil, fmt.Errorf("vacuum public.%s: %w", table, err)
			}
		}
	}
	counts := make(map[string]int64, len(derivedTables))
	for _, table := range derivedTables {
		var rows int64
		if err := database.Pool.QueryRow(ctx, "select count(*) from public."+table).Scan(&rows); err != nil {
			return false, nil, fmt.Errorf("count public.%s: %w", table, err)
		}
		counts[table] = rows
	}
	return true, counts, nil
}

func FillOfflineTextVersionsPast(ctx context.Context, database *store.Store, cut asof.Cut, clock Clock) error {
	if err := clock.Past(ctx, database, cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second))); err != nil {
		return err
	}
	for {
		// Only the builder owns the database, so the pause between batches would protect no readers.
		if err := textversions.FillToHorizonUnpaced(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			return fmt.Errorf("fill the keyword table: %w", err)
		}
		var reach *time.Time
		if err := database.Pool.QueryRow(ctx, `select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)`, store.TextVersionsRules).Scan(&reach); err != nil {
			return fmt.Errorf("read the keyword table's stored reach: %w", err)
		}
		if reach != nil && !reach.Before(cut.Time()) {
			return nil
		}
		if err := clock.Tick(ctx, database); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the keyword table's stored reach %v did not reach the cut %s: %w", reach, cut, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func SetEmbeddingsTriggers(ctx context.Context, database *store.Store, action string, triggers ...string) error {
	actions := make([]string, len(triggers))
	for at, trigger := range triggers {
		actions[at] = action + " trigger " + trigger
	}
	if _, err := database.Pool.Exec(ctx, "alter table public.embeddings "+strings.Join(actions, ", ")); err != nil {
		return fmt.Errorf("%s the triggers %s of embeddings: %w", action, strings.Join(triggers, ", "), err)
	}
	return nil
}

func FillMeaningVectors(ctx context.Context, database *store.Store) error {
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill
		set kind = '', id = '', done = false, paused = false, requires_backup = false, backup_ref = null`); err != nil {
		return fmt.Errorf("start the fill of meaning_vectors from the first row of embeddings: %w", err)
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			return fmt.Errorf("fill meaning_vectors: %w", err)
		}
		if batch.Done {
			return nil
		}
	}
}

var syntheticVectorIndexes = []string{
	"embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block",
}

func dropAsOfSyntheticVectorIndexes(ctx context.Context, database *store.Store) error {
	for _, index := range syntheticVectorIndexes {
		if _, err := database.Pool.Exec(ctx, `drop index if exists public.`+index); err != nil {
			return fmt.Errorf("drop %s before the load: %w", index, err)
		}
	}
	return nil
}

func AsOfSyntheticFinish(ctx context.Context, database *store.Store, memory string, workers int) ([]string, error) {
	steps, err := buildSyntheticVectorIndexes(ctx, database, memory, workers)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.embeddings`); err != nil {
		return nil, fmt.Errorf("vacuum embeddings: %w", err)
	}
	return append(steps, fmt.Sprintf("vacuum of embeddings %v", time.Since(started).Round(time.Millisecond))), nil
}

func buildSyntheticVectorIndexes(ctx context.Context, database *store.Store, memory string, workers int) (_ []string, err error) {
	held, err := database.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the builds of the vector indexes: %w", err)
	}
	// Some index definitions use CONCURRENTLY, so settings cannot be scoped to a transaction.
	conn := held.Hijack()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, conn.Close(cleanup))
	}()
	if _, err := conn.Exec(ctx, `select set_config('maintenance_work_mem', $1, false), set_config('max_parallel_maintenance_workers', $2, false), set_config('statement_timeout', '0', false)`,
		memory, strconv.Itoa(workers)); err != nil {
		return nil, fmt.Errorf("set the memory, workers and timeout of the vector index builds: %w", err)
	}
	var steps []string
	for _, index := range syntheticVectorIndexes {
		var present bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, index).Scan(&present); err != nil {
			return nil, fmt.Errorf("read whether %s exists: %w", index, err)
		}
		if present {
			continue
		}
		statement, err := asOfMigrationIndex(index)
		if err != nil {
			return nil, err
		}
		started := time.Now()
		if _, err := conn.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("build %s: %w", index, err)
		}
		steps = append(steps, fmt.Sprintf("%s build %v (maintenance_work_mem %s, %d parallel maintenance workers)",
			index, time.Since(started).Round(time.Millisecond), memory, workers))
	}
	return steps, nil
}

var asOfMigrations = sync.OnceValues(store.EmbeddedVersions)

var sqlComment = regexp.MustCompile(`--[^\n]*`)

func asOfMigrationIndex(name string) (string, error) {
	migrations, err := asOfMigrations()
	if err != nil {
		return "", err
	}
	creates := regexp.MustCompile(`(?is)create index (?:concurrently )?(?:if not exists )?` + regexp.QuoteMeta(name) + `\s.*?;`)
	for _, migration := range slices.Backward(migrations) {
		if migration.Baseline != nil || !strings.Contains(strings.ToLower(migration.SQL), name) {
			continue
		}
		if found := creates.FindString(sqlComment.ReplaceAllString(migration.SQL, "")); found != "" {
			return found, nil
		}
	}
	return "", fmt.Errorf("no embedded migration creates the index %s", name)
}
