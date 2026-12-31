package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copySampleDocuments = 200
	copySampleBlocks    = 100
	copyWritersPoll     = 200 * time.Millisecond
)

type copyTotals struct {
	Copies CopyCounts `json:"copies"`
	Others int64      `json:"others"`
}

type copyPoint struct {
	Seq   int64     `json:"seq"`
	Block string    `json:"block"`
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
	Event int64     `json:"event"`
	Value string    `json:"value"`
	Holds bool      `json:"holds"`
}

type sampledDocument struct {
	Document string      `json:"document"`
	Blocks   []string    `json:"blocks"`
	Now      string      `json:"now"`
	Causes   string      `json:"causes"`
	Readers  string      `json:"readers"`
	Past     []copyPoint `json:"past"`
}

type copiesRecord struct {
	started time.Time
	top     int64
	counted copyTotals
	place   copyPlace
	batches int64
	deleted CopyCounts
	kept    map[string]KeptCopies
	walked  bool
}

func (c copiesRecord) report() CopiesReport {
	return CopiesReport{RunStart: c.started, Batches: c.batches, Goes: c.deleted, Stays: c.kept}
}

func readCopiesRun(ctx context.Context, q store.Queryer, lock string) (run copiesRecord, err error) {
	err = q.QueryRow(ctx, `
		select started_at, top_seq, counted, after_id, after_kind, batches, deleted, kept, walked_at is not null
		from graph_copies_run`+lock).Scan(&run.started, &run.top, &run.counted, &run.place.id, &run.place.kind, &run.batches, &run.deleted, &run.kept, &run.walked)
	if store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return copiesRecord{}, fmt.Errorf("this database lacks graph_copies_run, so apply this build's migrations first: %w", err)
	}
	if err != nil {
		return copiesRecord{}, fmt.Errorf("read the record of the run over the copies: %w", err)
	}
	return run, nil
}

func (r *CopiesRun) start(ctx context.Context) (CopiesReport, error) {
	run, err := readCopiesRun(ctx, r.conn, "")
	if errors.Is(err, pgx.ErrNoRows) {
		return CopiesReport{Goes: CopyCounts{}}, r.keepFirstState(ctx)
	}
	return run.report(), err
}

func (r *CopiesRun) keepFirstState(ctx context.Context) error {
	if err := copiesMayGo(ctx, r.conn); err != nil {
		return err
	}
	top, err := r.settledTop(ctx)
	if err != nil {
		return err
	}
	tx, err := beginCensus(ctx, r.conn, "graph_tuples")
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	counted, err := countCopies(ctx, tx, top)
	if err != nil {
		return err
	}
	sample, err := takeCopySample(ctx, tx, top)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("end the first read of the copies: %w", err)
	}
	if _, err := r.conn.Exec(ctx, `
		insert into graph_copies_run (top_seq, counted, sample) values ($1, $2, $3) on conflict do nothing
	`, top, counted, sample); err != nil {
		return fmt.Errorf("record the start of the run over the copies: %w", err)
	}
	return nil
}

func (r *CopiesRun) settledTop(ctx context.Context) (int64, error) {
	top, err := highestSeq(ctx, r.conn)
	if err != nil {
		return 0, err
	}
	var writers []string
	for {
		if err := r.conn.QueryRow(ctx, graphTupleWriters, writers).Scan(&writers); err != nil {
			return 0, fmt.Errorf("wait for the writers of graph_tuples beside the first start: %w", err)
		}
		if len(writers) == 0 {
			return top, nil
		}
		if err := r.clock.Sleep(ctx, copyWritersPoll); err != nil {
			return 0, err
		}
	}
}

const graphTupleWriters = `
	select coalesce(array_agg(distinct virtualtransaction), '{}') from pg_locks
	where locktype = 'relation' and mode = 'RowExclusiveLock' and granted and relation = 'graph_tuples'::regclass
	  and database = (select oid from pg_database where datname = current_database())
	  and ($1::text[] is null or virtualtransaction = any($1))`

func countCopies(ctx context.Context, q store.Queryer, top int64) (copyTotals, error) {
	totals := copyTotals{Copies: CopyCounts{}}
	rows, err := q.Query(ctx, `
		select case when `+copiedRow+` then kind end, count(*) from graph_tuples where seq <= $1 group by 1`, top)
	if err != nil {
		return totals, fmt.Errorf("count the copies: %w", err)
	}
	var kind *string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		if kind == nil {
			totals.Others = count
		} else {
			totals.Copies[*kind] = count
		}
		return nil
	}); err != nil {
		return totals, fmt.Errorf("count the copies: %w", err)
	}
	return totals, nil
}

func takeCopySample(ctx context.Context, q store.Queryer, top int64) ([]sampledDocument, error) {
	rows, err := q.Query(ctx, `
		select document.id, blocks.ids
		from (select id from graph_nodes where kind = '`+graphstore.KindArtifact+`' order by md5(id) offset 0) document
		cross join lateral (
			select array_agg(block.id) as ids from (
				select n.id from graph_nodes n
				where n.kind = '`+refs.BlockNodeKind+`' and split_part(n.id, '#', 1) collate "C" = document.id
				  and exists (select from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id
				              and t.to_kind = '`+graphstore.KindValue+`' and `+kindIn("t.kind", copiedKinds)+` and t.seq <= $1)
				order by md5(n.id) limit $2
			) block
		) blocks
		where blocks.ids is not null
		limit $3`, top, copySampleBlocks, copySampleDocuments)
	if err != nil {
		return nil, fmt.Errorf("choose the documents of the sample: %w", err)
	}
	sample, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sampledDocument, error) {
		var document sampledDocument
		err := row.Scan(&document.Document, &document.Blocks)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("choose the documents of the sample: %w", err)
	}
	for index := range sample {
		document := &sample[index]
		if document.Now, document.Causes, document.Readers, _, err = document.read(ctx, q, top); err != nil {
			return nil, err
		}
		groups, _, err := copiesWhere(ctx, q, `from_id = any($1::text[]) and seq <= $2`, document.Blocks, top)
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			for _, row := range group.rows {
				document.Past = append(document.Past, copyPoint{Seq: row.seq, Block: group.id, Kind: group.kind,
					At: row.at, Event: row.event, Value: row.value, Holds: row.asserted})
			}
		}
	}
	return sample, nil
}

func newestValueRow(kind, id string) string {
	return `(select row(v.to_id, v.asserted)::text from graph_tuples v
			where v.from_kind = ` + kind + ` and v.from_id = ` + id + ` and v.kind = attribute.kind
			  and v.to_kind = '` + graphstore.KindValue + `'
			order by v.seq desc limit 1)`
}

var sampledDocumentRead = `
	with node as materialized (
		select n.* from graph_nodes n
		where (n.kind = '` + graphstore.KindArtifact + `' and n.id = $1) or (n.kind = '` + refs.BlockNodeKind + `' and n.id = any($2::text[]))
	), said as materialized (
		select t.* from node cross join lateral (
			select * from graph_tuples t where t.from_kind = node.kind and t.from_id = node.id
		) t
	), stated as (
		select node.kind, node.id, attribute.kind as attribute,
		       coalesce(` + newestValueRow("node.kind", "node.id") + `, ` + newestValueRow("'"+graphstore.KindArtifact+"'", "$1") + `) as value
		from node cross join (values ('` + strings.Join(copiedKinds, `'), ('`) + `')) attribute (kind)
	)
	select md5(concat_ws(E'\n',
	           (select string_agg(row(kind, id, supertag, visibility, state, attributes, extract(epoch from made_at), made_by, project_key, parties)::text, E'\n' order by kind, id) from node),
	           (select string_agg(row(seq, kind, to_kind, md5(to_id), extract(epoch from at), who, source_event, legacy_source_seq, asserted)::text, E'\n' order by seq)
	            from said where seq <= $3 and not (` + copiedRow + `)),
	           (select string_agg(row(kind, id, attribute, value)::text, E'\n' order by kind, id, attribute) from stated))),
	       (select md5(string_agg(row(kind, id, source_event)::text, E'\n' order by kind, id)) from node),
	       (select md5(concat_ws(E'\n', string_agg(row(p.key, p.owner, p.visibility)::text, E'\n' order by p.key),
	                   string_agg((select string_agg(row(a.principal_kind, a.principal)::text, E'\n' order by a.principal_kind, a.principal)
	                               from project_access a where a.project_key = p.key), E'\n' order by p.key)))
	        from projects p where p.key in (select project_key from node)),
	       exists (select from said where seq > $3)`

func (d *sampledDocument) read(ctx context.Context, q store.Queryer, top int64) (now, causes, readers string, written bool, err error) {
	if err := q.QueryRow(ctx, sampledDocumentRead, d.Document, d.Blocks, top).Scan(&now, &causes, &readers, &written); err != nil {
		return "", "", "", false, fmt.Errorf("read document %s of the sample: %w", d.Document, err)
	}
	return now, causes, readers, written, nil
}

func (r *CopiesRun) compare(ctx context.Context, report CopiesReport) (CopiesReport, error) {
	tx, err := beginCensus(ctx, r.conn, "graph_tuples")
	if err != nil {
		return report, err
	}
	defer tx.Rollback(ctx)
	run, err := readCopiesRun(ctx, tx, "")
	if err != nil {
		return report, err
	}
	report = run.report()
	now, err := countCopies(ctx, tx, run.top)
	if err != nil {
		return report, err
	}
	differences := run.differences(now)
	var sample []sampledDocument
	if err := tx.QueryRow(ctx, `select sample from graph_copies_run`).Scan(&sample); err != nil {
		return report, fmt.Errorf("read the sample of the run over the copies: %w", err)
	}
	for _, document := range sample {
		report.Sampled++
		found, leftOut, err := document.compare(ctx, tx, run.top)
		if err != nil {
			return report, err
		}
		if leftOut {
			report.LeftOut++
		}
		differences = append(differences, found...)
	}
	if err := tx.Commit(ctx); err != nil {
		return report, fmt.Errorf("end the comparison of the copies: %w", err)
	}
	var differ, uncompared error
	if len(differences) > 0 {
		differ = fmt.Errorf("%w after its last batch: %s", ErrCopiesDiffer, strings.Join(differences, "; "))
	}
	if report.LeftOut == report.Sampled && (report.Sampled > 0 || report.deleted() > 0) {
		uncompared = fmt.Errorf("%w: each of the %d documents of its sample has changed since the first start", ErrNoCopiesCompared, report.Sampled)
	}
	switch {
	case differ != nil && uncompared != nil:
		return report, fmt.Errorf("%w; %w", differ, uncompared)
	case differ != nil:
		return report, differ
	case uncompared != nil:
		return report, fmt.Errorf("%w; the counts of graph_tuples agree", uncompared)
	}
	if _, err := r.conn.Exec(ctx, `update graph_copies_run set compared_at = now()`); err != nil {
		return report, fmt.Errorf("record the comparison of the copies: %w", err)
	}
	return report, nil
}

func (c copiesRecord) differences(now copyTotals) (found []string) {
	for _, kind := range copiedKinds {
		kept := int64(0)
		for _, stays := range c.kept {
			kept += stays.Rows[kind]
		}
		if before := c.counted.Copies[kind]; before != c.deleted[kind]+kept {
			found = append(found, fmt.Sprintf("the first start counted %d %s rows, and %d were deleted and %d kept", before, kind, c.deleted[kind], kept))
		}
		if now.Copies[kind] != kept {
			found = append(found, fmt.Sprintf("%d %s rows were kept, and graph_tuples holds %d", kept, kind, now.Copies[kind]))
		}
	}
	if now.Others != c.counted.Others {
		found = append(found, fmt.Sprintf("the first start counted %d other rows, and graph_tuples holds %d", c.counted.Others, now.Others))
	}
	return found
}

func (d *sampledDocument) compare(ctx context.Context, q store.Queryer, top int64) (found []string, leftOut bool, err error) {
	now, causes, readers, written, err := d.read(ctx, q, top)
	if err != nil {
		return nil, false, err
	}
	if written || causes != d.Causes || readers != d.Readers {
		return nil, true, nil
	}
	if now != d.Now {
		found = append(found, fmt.Sprintf("document %s and its blocks do not read as before the run", d.Document))
	}
	groups, _, err := copiesWhere(ctx, q, `from_id = any($1::text[])`, d.Blocks)
	if err != nil {
		return nil, false, err
	}
	left := map[int64]valueRow{}
	for _, group := range groups {
		for _, row := range group.rows {
			left[row.seq] = row
		}
	}
	documents, err := readDocumentRows(ctx, q, []string{d.Document})
	if err != nil {
		return nil, false, err
	}
	for _, point := range d.Past {
		was := valueRow{seq: point.Seq, at: point.At, event: point.Event, value: point.Value, asserted: point.Holds}
		if row, stays := left[point.Seq]; stays && row.says(was) {
			continue
		}
		rows := slices.SortedFunc(slices.Values(documents[copyPlace{d.Document, point.Kind}].rows), inTime)
		if _, reason := sourceOf(was, rows); reason != "" {
			found = append(found, fmt.Sprintf("the log no longer gives the %s of block %s at %s", point.Kind, point.Block, point.At.UTC().Format(time.RFC3339Nano)))
		}
	}
	return found, false, nil
}
