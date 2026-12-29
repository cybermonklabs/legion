package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const copyRemapCandidate = `[A-Z][A-Z0-9]{1,9}-[0-9]|dispatch://|https?://|agent/|[0-9a-f]{8}-[0-9a-f]{4}-`

const (
	copyTextWorkers     = 16
	copyTextShardBlocks = 25
	copyTextShards      = copyScratchSchema + ".text_shards"
)

func copyTextsTable(table string) string { return copyScratchSchema + "." + quoteIdent("texts_"+table) }

// copyStoredRows names, by table, the source rows a replica takes as they are stored, with the
// table's row triggers off and no reference rewritten. Of a document's versions only the newest
// with a text and the newest without one leave anything that a later version's triggers do not
// write over, and the server parses the text of the newest alone. All versions together hold about
// 40 times the text of the newest, and each of those triggers rewrites its document's rows.
var copyStoredRows = map[string]struct{ where, rewritten, then string }{
	"artifact_versions": {
		where: `exists (select from artifact_versions l where l.artifact_id = t.artifact_id and l.number > t.number and (l.markdown is null) = (t.markdown is null))`,
		// A result is compared with the words of its check at the version it names.
		rewritten: `exists (select from check_results c where c.check_artifact_id = t.artifact_id and c.check_version = t.number)`,
		then:      `insert into question_version_revisions (artifact_id, number, weight) select loadtest_copy.uid(t.artifact_id, $1), t.number, 1`,
	},
}

// copyTextVectors names, by table, the search vector the copy computes beside the text it rewrites,
// in place of the row trigger named: a vector takes longer than its row, and the triggers of one
// insert run on one core.
var copyTextVectors = map[string]struct{ column, of, sql, trigger string }{
	"artifact_versions": {column: "search", of: "markdown", sql: "search_vector('', search_document_text(%s))", trigger: "artifact_versions_search"},
}

func copyTextColumns(meta *copyTableMeta, rule copyTableRule) []copyColumn {
	if len(meta.PK) == 0 {
		return nil
	}
	var columns []copyColumn
	for _, name := range rule.TextCols {
		if c := meta.column(name); c.UDT == "text" || c.UDT == "varchar" || c.UDT == "_text" {
			columns = append(columns, c)
		}
	}
	return columns
}

type copyTextShard struct {
	table      string
	number     int
	from, upto int64
}

// writeTexts reads each text a replica names its own rows in once, and writes it as every replica
// holds it, so that a parse serves them all and runs on as many cores as there are.
func (mp *copyMultiplier) writeTexts(ctx context.Context, logger *log.Logger, opts copyOptions, tables []string) error {
	if done, err := mp.progress.done(ctx, copyStepTexts, "", 0); err != nil || done || mp.rec.Multiple < 2 {
		return err
	}
	if err := mp.loadRemapper(ctx); err != nil {
		return err
	}
	if _, err := mp.db.Pool.Exec(ctx, "create table if not exists "+copyTextShards+" (table_name text, number integer, from_block bigint, upto_block bigint)"); err != nil {
		return err
	}
	var shards []copyTextShard
	for _, table := range tables {
		cut, err := mp.cutTexts(ctx, opts, table)
		if err != nil {
			return fmt.Errorf("cut the texts of %s into shards: %w", table, err)
		}
		shards = append(shards, cut...)
	}
	workers := min(copyTextWorkers, runtime.GOMAXPROCS(0))
	began := time.Now()
	logger.Printf("%s: rewriting the texts of %d shards for %d replicas with %d workers", copyStepTexts, len(shards), mp.rec.Multiple-1, workers)
	var lock sync.Mutex
	took := map[string]time.Duration{}
	if err := inParallel(ctx, workers, shards, func(ctx context.Context, shard copyTextShard) error {
		at := time.Now()
		if err := mp.writeTextShard(ctx, shard); err != nil {
			return fmt.Errorf("rewrite shard %d of the texts of %s: %w", shard.number, shard.table, err)
		}
		lock.Lock()
		defer lock.Unlock()
		took[shard.table] += time.Since(at)
		return nil
	}); err != nil {
		return err
	}
	for _, table := range sortedKeys(took) {
		logger.Printf("%s: %s took %s of one worker's time", copyStepTexts, table, took[table].Round(time.Second))
	}
	logger.Printf("%s: rewrote them in %s", copyStepTexts, time.Since(began).Round(time.Millisecond))
	_, err := mp.runStep(ctx, copyStepTexts, "", 0, func(tx pgx.Tx) error {
		for _, table := range tables {
			if len(copyTextColumns(mp.meta[table], copyRules[table])) == 0 {
				continue
			}
			if _, err := tx.Exec(ctx, "analyze "+copyTextsTable(table)); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) cutTexts(ctx context.Context, opts copyOptions, table string) ([]copyTextShard, error) {
	columns := copyTextColumns(mp.meta[table], copyRules[table])
	if len(columns) == 0 {
		return nil, nil
	}
	blocks := int64(copyTextShardBlocks)
	if opts.TextShardBlocks > 0 {
		blocks = opts.TextShardBlocks
	}
	if _, err := mp.runStep(ctx, copyStepTexts+" shards", table, 0, func(tx pgx.Tx) error {
		defs := []string{"r integer not null", "k text not null"}
		for i, c := range columns {
			kind := "text"
			if c.UDT == "_text" {
				kind = "text[]"
			}
			defs = append(defs, fmt.Sprintf("c%d %s", i, kind))
			if v, ok := copyTextVectors[table]; ok && v.of == c.Name {
				defs = append(defs, fmt.Sprintf("vector tsvector generated always as ("+v.sql+") stored", fmt.Sprintf("c%d", i)))
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("create table %s (%s) partition by list (r)", copyTextsTable(table), strings.Join(defs, ", "))); err != nil {
			return err
		}
		for r := 1; r < mp.rec.Multiple; r++ {
			if _, err := tx.Exec(ctx, fmt.Sprintf("create table %s.%s partition of %s for values in (%d)",
				copyScratchSchema, quoteIdent(fmt.Sprintf("texts_%s_%d", table, r)), copyTextsTable(table), r)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `insert into `+copyTextShards+` select $1, n, n * $2::bigint, (n + 1) * $2::bigint
			from generate_series(0, (pg_relation_size($3::regclass) / current_setting('block_size')::bigint - 1) / $2::bigint) n
			where pg_relation_size($3::regclass) > 0`, table, blocks, mp.meta[table].sourceList())
		return err
	}); err != nil {
		return nil, err
	}
	rows, err := mp.db.Pool.Query(ctx, `select k.number, k.from_block, k.upto_block from `+copyTextShards+` k where k.table_name = $3
		and not exists (select from public.loadtest_copy_progress p where p.copy_id = $1 and p.step = $2 and p.table_name = k.table_name and p.replica = k.number + 1)
		order by k.number`, mp.progress.copyID, copyStepTexts, table)
	if err != nil {
		return nil, err
	}
	var shards []copyTextShard
	shard := copyTextShard{table: table}
	_, err = pgx.ForEachRow(rows, []any{&shard.number, &shard.from, &shard.upto}, func() error {
		shards = append(shards, shard)
		return nil
	})
	return shards, err
}

func (meta *copyTableMeta) sourceList() string {
	if meta.Name == "events" {
		return "public.events"
	}
	return copyScratchSchema + "." + quoteIdent("src_"+meta.Name)
}

func (s copyTextShard) read(meta *copyTableMeta, columns []copyColumn) string {
	selects, candidates := []string{meta.sourceKey() + "::text"}, []string{}
	for _, c := range columns {
		selects = append(selects, "t."+quoteIdent(c.Name))
		candidates = append(candidates, "t."+quoteIdent(c.Name)+"::text ~ $1")
	}
	where := strings.Join(candidates, " or ")
	if stored, ok := copyStoredRows[s.table]; ok {
		// A case, since the planner would test the pattern on every text before it reads another table.
		where = fmt.Sprintf("case when not (%s) or %s then %s else false end", stored.where, stored.rewritten, where)
	}
	from, list := quoteIdent(meta.Name)+" t", "t"
	if source := meta.sourceList(); meta.Name != "events" {
		on := make([]string, len(meta.PK))
		for i, pk := range meta.PK {
			on[i] = fmt.Sprintf("s.%s = t.%s", quoteIdent(pk), quoteIdent(pk))
		}
		from, list = fmt.Sprintf("%s s join %s on %s", source, from, strings.Join(on, " and ")), "s"
	}
	return fmt.Sprintf("select %s from %s where %s.ctid >= '(%d,0)'::tid and %s.ctid < '(%d,0)'::tid and (%s)",
		strings.Join(selects, ", "), from, list, s.from, list, s.upto, where)
}

type copyText struct {
	key    string
	values []any
}

func (mp *copyMultiplier) writeTextShard(ctx context.Context, shard copyTextShard) error {
	meta := mp.meta[shard.table]
	columns := copyTextColumns(meta, copyRules[shard.table])
	_, err := mp.runStep(ctx, copyStepTexts, shard.table, shard.number+1, func(tx pgx.Tx) error {
		read := shard.read(meta, columns)
		rows, err := tx.Query(ctx, read, copyRemapCandidate)
		if err != nil {
			return fmt.Errorf("%w\n%s", err, read)
		}
		texts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyText, error) {
			values, err := row.Values()
			if err != nil {
				return copyText{}, err
			}
			key, ok := values[0].(string)
			if !ok {
				return copyText{}, errors.New("a source row's key is no text")
			}
			return copyText{key: key, values: values[1:]}, nil
		})
		if err != nil {
			return fmt.Errorf("%w\n%s", err, read)
		}
		names := []string{"r", "k"}
		for i := range columns {
			names = append(names, fmt.Sprintf("c%d", i))
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{copyScratchSchema, "texts_" + shard.table}, names, &copyReplicaTexts{mp: mp, texts: texts})
		return err
	})
	return err
}

// copyReplicaTexts gives COPY one row for each replica whose text differs from its source's.
type copyReplicaTexts struct {
	mp    *copyMultiplier
	texts []copyText
	rows  [][]any
	at    int
}

func (c *copyReplicaTexts) Next() bool {
	c.at++
	for c.at >= len(c.rows) {
		if len(c.texts) == 0 {
			return false
		}
		c.rows, c.at = c.mp.replicaTexts(c.texts[0]), 0
		c.texts = c.texts[1:]
	}
	return true
}

func (c *copyReplicaTexts) Values() ([]any, error) { return c.rows[c.at], nil }

func (c *copyReplicaTexts) Err() error { return nil }

func (mp *copyMultiplier) replicaTexts(text copyText) [][]any {
	rows := make([][]any, mp.rec.Multiple-1)
	differs := make([]bool, len(rows))
	for i := range rows {
		rows[i] = make([]any, len(text.values)+2)
		rows[i][0], rows[i][1] = int32(i+1), text.key
	}
	for c, value := range text.values {
		switch old := value.(type) {
		case string:
			spans := mp.remap.spans(old)
			for i := range rows {
				if now := mp.remap.replaced(old, spans, i+1); now != old {
					rows[i][c+2], differs[i] = now, true
				}
			}
		case []any:
			elements := make([]string, len(old))
			spans := make([][]copySpan, len(old))
			for j, e := range old {
				elements[j], _ = e.(string)
				spans[j] = mp.remap.spans(elements[j])
			}
			for i := range rows {
				now := make([]string, len(elements))
				changed := false
				for j, e := range elements {
					now[j] = mp.remap.replaced(e, spans[j], i+1)
					changed = changed || now[j] != e
				}
				if changed {
					rows[i][c+2], differs[i] = now, true
				}
			}
		}
	}
	kept := rows[:0]
	for i, row := range rows {
		if differs[i] {
			kept = append(kept, row)
		}
	}
	return kept
}

// inParallel runs do on each item with that many workers, and stops at the first error.
func inParallel[T any](ctx context.Context, workers int, items []T, do func(context.Context, T) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	queue := make(chan T)
	var running sync.WaitGroup
	for range workers {
		running.Go(func() {
			for item := range queue {
				if err := do(ctx, item); err != nil {
					stop(err)
					return
				}
			}
		})
	}
	for _, item := range items {
		select {
		case queue <- item:
		case <-ctx.Done():
		}
	}
	close(queue)
	running.Wait()
	return context.Cause(ctx)
}
