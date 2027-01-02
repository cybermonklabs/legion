package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/meaningwork"
)

type askComparisonSite struct {
	Project           string `json:"project"`
	OpenIssues        int    `json:"open_issues"`
	Answered          int    `json:"answered_questions"`
	AnsweredInProject int    `json:"answered_questions_in_project"`
	open              []string
}

type askComparisonDB struct {
	conn    *pgx.Conn
	settled func(ctx context.Context) (bool, error)
}

func openAskComparisonDB(ctx context.Context, pg string) (askComparisonDB, error) {
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return askComparisonDB{}, errors.New("connect to the Postgres -pg-file names: the URL or the server refused it")
	}
	return askComparisonDB{conn: conn, settled: func(ctx context.Context) (bool, error) {
		database, err := store.Open(ctx, pg)
		if err != nil {
			return false, errors.New("open the database -pg-file names as Dispatch does: the URL or the server refused it")
		}
		defer database.Pool.Close()
		return meaningwork.Settled(ctx, database.Pool, meaningwork.Conditions{
			PartitionOwed: store.MeaningPartitionOwedSQL, PartitionMustGo: store.MeaningPartitionMustGoSQL, AwaitsGraph: store.MeaningPartitionAwaitsGraphSQL,
		})
	}}, nil
}

const askComparisonSiteStatement = `
	with largest as (select project_key from issues group by project_key order by count(*) desc, project_key limit 1),
	     answered as (
		select coalesce(i.project_key, d.project_key) as project_key
		  from asks a
		  left join issues i on i.key = a.issue_key
		  left join artifacts d on d.id = a.artifact_id
		 where a.kind = 'question' and a.state = 'answered')
	select l.project_key,
	       array(select i.key from issues i where i.project_key = l.project_key and i.closed_at is null order by i.number),
	       (select count(*) from answered),
	       (select count(*) from answered a where a.project_key = l.project_key)
	  from largest l`

func (d askComparisonDB) site(ctx context.Context) (askComparisonSite, error) {
	var site askComparisonSite
	if err := d.conn.QueryRow(ctx, askComparisonSiteStatement).
		Scan(&site.Project, &site.open, &site.Answered, &site.AnsweredInProject); err != nil {
		return site, fmt.Errorf("read the largest project, its open issues and the answered questions: %w", err)
	}
	site.OpenIssues = len(site.open)
	return site, nil
}

const askComparisonUnvectoredStatement = `
	select count(*) from asks a
	 where a.kind = 'question' and a.state = 'answered' and not exists (
	       select 1 from embeddings e
	        where e.kind = $1 and split_part(e.id, '#', 1) = $2 || a.id::text and e.model = $3 and e.embedding is not null)`

const askComparisonWaitingStatement = `
	select count(*) from (
		select kind, id, dead from embedding_queue
		union
		select kind, id, false from embeddings where embedded_hash is distinct from content_hash) w
	 where w.dead or not exists (
	       select 1 from asks a
	        where a.id = case when w.kind = $1 then split_part(split_part(w.id, '#', 1), '/', 2)::uuid end
	          and starts_with(a.author->>'id', $2))`

func (d askComparisonDB) ready(ctx context.Context, embedder string) error {
	var unvectored, waiting int
	if err := d.conn.QueryRow(ctx, askComparisonUnvectoredStatement,
		refs.ItemAsk.WindowKind(), refs.ItemAsk.WindowOwnerKey(""), embedder).Scan(&unvectored); err != nil {
		return fmt.Errorf("count the answered questions with no vector: %w", err)
	}
	if unvectored > 0 {
		return fmt.Errorf("%s no vector of the embedder %s, so no comparison would find them: seed with --embedder-identity %s",
			counted(unvectored, "answered question has", "answered questions have"), embedder, embedder)
	}
	if err := d.conn.QueryRow(ctx, askComparisonWaitingStatement, refs.ItemAsk.WindowKind(), askComparisonSession).Scan(&waiting); err != nil {
		return fmt.Errorf("count the texts that wait for a vector: %w", err)
	}
	if waiting > 0 {
		return fmt.Errorf("%s for a vector, so the server would embed them during the block",
			counted(waiting, "text that no block wrote waits", "texts that no block wrote wait"))
	}
	settled, err := d.settled(ctx)
	if err != nil {
		return err
	}
	if !settled {
		return errors.New(askComparisonUnsettled + ", which the server would do during the block")
	}
	return nil
}

const askComparisonUnsettled = "the meaning vectors have work left: a project without its partition, a fill that is neither paused nor done, or a graph to build"

func (d askComparisonDB) busy(ctx context.Context) ([]string, error) {
	settled, err := d.settled(ctx)
	if err != nil {
		return nil, err
	}
	active, err := continuationDB{conn: d.conn}.active(ctx)
	if !settled {
		active = append(active, askComparisonUnsettled)
	}
	return active, err
}

func counted(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return num(float64(n), 0) + " " + more
}

func (d askComparisonDB) relatedChecks(ctx context.Context, asks []string) (map[string]int64, error) {
	rows, err := d.conn.Query(ctx, `
		select source_ask_id::text, max(total_ms)::bigint from related_checks
		 where source_ask_id = any($1::text[]::uuid[]) group by source_ask_id`, asks)
	if err != nil {
		return nil, fmt.Errorf("read related_checks: %w", err)
	}
	took := make(map[string]int64, len(asks))
	var ask string
	var ms int64
	if _, err := pgx.ForEachRow(rows, []any{&ask, &ms}, func() error {
		took[ask] = ms
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read related_checks: %w", err)
	}
	return took, nil
}
