package embedqueue

import (
	"context"
	_ "embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These are the identities the synthetic corpus uses for current and foreign vectors.
const (
	configuredIdentity = "azure:example.services.ai.azure.com/embed-v-4-0"
	foreignIdentity    = embed.BedrockModel
)

//go:embed measuredata/coverage_corpus.sql
var coverageCorpusSQL string

const coverageScaleTables = "issues, artifacts, artifact_versions, embeddings, embedding_issue_sources"

// updateOneRowOfPages clears the all-visible bits on the selected heap pages without changing
// the coverage answer. where selects page numbers using (ctid::text::point)[0].
func updateOneRowOfPages(where string) string {
	return `update embeddings e set pending_since = e.pending_since
		from (select distinct on ((ctid::text::point)[0]) ctid from embeddings ` + where + `
		      order by (ctid::text::point)[0], ctid) s
		where e.ctid = s.ctid`
}

// coverageVisibleShare reads the share PostgreSQL's statistics record, not the visibility map.
const coverageVisibleShare = `select case when relpages > 0 then relallvisible::float8 / relpages else 1 end
	from pg_class where oid = 'embeddings'::regclass`

// laggingVisibleShare is the minimum recorded share for the case where the statistics still
// describe embeddings as partly all-visible even though every page has since been written.
const laggingVisibleShare = 0.3

// repositoryProse reads Markdown under docs/ and skills/ in walk order, keeping the text and
// its line number for the corpus's COPY. Real prose makes the corpus compress as Dispatch's does.
func repositoryProse(repository string) ([][]any, error) {
	var rows [][]any
	for _, dir := range []string{"docs", "skills"} {
		root := filepath.Join(repository, dir)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".md") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				line = strings.TrimSuffix(line, "\r")
				if strings.TrimSpace(line) == "" || !utf8.ValidString(line) || strings.ContainsRune(line, 0) {
					continue
				}
				rows = append(rows, []any{int64(len(rows) + 1), line})
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read the prose under %s: %w", root, err)
		}
	}
	// The corpus script cuts specs of up to 100 KB, each from a start of its own.
	if len(rows) < 10000 {
		return nil, fmt.Errorf("found %d lines of prose under docs/ and skills/ of %s; the corpus needs at least 10,000", len(rows), repository)
	}
	return rows, nil
}

// loadCoverageCorpus copies the prose and loads the embedded corpus SQL on one session. The
// script runs as one simple-protocol statement and commits once.
func loadCoverageCorpus(ctx context.Context, databaseURL, scale string, prose [][]any) error {
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse the corpus database URL: %w", err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("connect to load the corpus: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return fmt.Errorf("remove the corpus load's statement timeout: %w", err)
	}
	if _, err := conn.Exec(ctx, `create temp table coverage_corpus_prose (n bigint not null, line text not null)`); err != nil {
		return fmt.Errorf("create the corpus prose table: %w", err)
	}
	if copied, err := conn.CopyFrom(ctx, pgx.Identifier{"coverage_corpus_prose"}, []string{"n", "line"}, pgx.CopyFromRows(prose)); err != nil || copied != int64(len(prose)) {
		return fmt.Errorf("copy the prose: %d of %d lines, %v", copied, len(prose), err)
	}
	if _, err := conn.Exec(ctx, `select set_config('coverage_corpus.scale', $1, false), set_config('coverage_corpus.identity', $2, false),
		set_config('coverage_corpus.foreign_identity', $3, false)`, scale, configuredIdentity, foreignIdentity); err != nil {
		return fmt.Errorf("set the corpus scale and embedding identities: %w", err)
	}
	if _, err := conn.Exec(ctx, coverageCorpusSQL); err != nil {
		return fmt.Errorf("build the corpus at scale %s: %w", scale, err)
	}
	return nil
}
