package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const copyRemapCandidate = `[A-Z][A-Z0-9]{1,9}-[0-9]|dispatch://|https?://|agent/|[0-9a-f]{8}-[0-9a-f]{4}-`

const (
	copyTextWorkers     = 16
	copyTextShardBlocks = 25
	// A block lists some 185 files, each with up to 1 MiB of text, and a worker holds the texts of its
	// whole shard in memory.
	copyFileTextShardBlocks = 1
)

func copyTextsTable(table string) string { return copyScratchSchema + "." + quoteIdent("texts_"+table) }

// copyStoredTexts names, by table, the source rows whose texts a replica takes as they are stored,
// and those of them it does not. All of a document's versions hold about 40 times the text of its
// newest, which is the one the server parses, searches and embeds. A check's result is compared
// with the words of its check at the version it names. A design's checks apply, by the branches they
// name, at its standing approved version. The version that the newest approval of a kind names is
// compared with the text of each later one, and a person's is where the terms of a spec are read.
var copyStoredTexts = map[string]struct{ where, rewritten string }{
	"artifact_versions": {
		where: `exists (select from artifact_versions l where l.artifact_id = t.artifact_id and l.number > t.number and ` + versions.IsDocument("l") + ` = ` + versions.IsDocument("t") + `)`,
		rewritten: `(exists (select from check_results c where c.check_artifact_id = t.artifact_id and c.check_version = t.number)
			or t.number = (` + docs.StandingDesignVersionSQL("t.artifact_id") + `)
			or t.number in (select distinct on (kind) version from artifact_reviews where artifact_id = t.artifact_id and state = 'approved' order by kind, ` + docs.ReviewOrder + `))`,
	},
}

// copyTextReads is, by table and column, the read of a text that its column does not hold on every
// row: a packed version's is built from its delta.
var copyTextReads = map[string]map[string]string{
	"artifact_versions": {"markdown": copyReadableText("t")},
}

// copyTextVectors names, by table, the search vector the copy computes beside the text it rewrites,
// in place of the row trigger named, which would compute it again for each version whose text is
// its source's.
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

// rewriteTexts reads each text a replica names its own rows in once, and writes it as every replica
// holds it, so that a parse serves them all and runs on as many cores as there are.
func (mp *copyMultiplier) rewriteTexts(ctx context.Context, logger *log.Logger, opts copyOptions, tables []string) error {
	if done, err := mp.progress.done(ctx, copyStepTexts, "", 0); err != nil || done || mp.rec.Multiple < 2 {
		return err
	}
	if err := mp.loadRemapper(ctx); err != nil {
		return err
	}
	var shards []copyShard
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
	if err := inParallel(ctx, workers, shards, func(ctx context.Context, shard copyShard) error {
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

func (mp *copyMultiplier) cutTexts(ctx context.Context, opts copyOptions, table string) ([]copyShard, error) {
	columns := copyTextColumns(mp.meta[table], copyRules[table])
	if len(columns) == 0 {
		return nil, nil
	}
	blocks := int64(copyTextShardBlocks)
	if table == "file_text" {
		blocks = copyFileTextShardBlocks
	}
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
		return mp.cutShards(ctx, tx, copyStepTexts, table, blocks)
	}); err != nil {
		return nil, err
	}
	return mp.shards(ctx, copyStepTexts, table)
}

func (s copyShard) readTexts(meta *copyTableMeta, columns []copyColumn) string {
	selects, candidates := []string{meta.sourceKey() + "::text"}, []string{}
	for _, c := range columns {
		read := cmp.Or(copyTextReads[s.table][c.Name], "t."+quoteIdent(c.Name))
		selects = append(selects, read)
		candidates = append(candidates, "("+read+")::text ~ $1")
	}
	where := strings.Join(candidates, " or ")
	if stored, ok := copyStoredTexts[s.table]; ok {
		// A case, since the planner would test the pattern on every text before it reads another table.
		where = fmt.Sprintf("case when not (%s) or %s then %s else false end", stored.where, stored.rewritten, where)
	}
	from := quoteIdent(meta.Name) + " t"
	if meta.listAlias() == "s" {
		on := make([]string, len(meta.PK))
		for i, pk := range meta.PK {
			on[i] = fmt.Sprintf("s.%s = t.%s", quoteIdent(pk), quoteIdent(pk))
		}
		from = fmt.Sprintf("%s s join %s on %s", meta.sourceList(), from, strings.Join(on, " and "))
	}
	return fmt.Sprintf("select %s from %s where %s and (%s)", strings.Join(selects, ", "), from, s.where(meta.listAlias()), where)
}

type copyText struct {
	key    string
	values []any
}

func (mp *copyMultiplier) writeTextShard(ctx context.Context, shard copyShard) error {
	meta := mp.meta[shard.table]
	columns := copyTextColumns(meta, copyRules[shard.table])
	_, err := mp.runStep(ctx, copyStepTexts, shard.table, shard.number+1, func(tx pgx.Tx) error {
		read := shard.readTexts(meta, columns)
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
