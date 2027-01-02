package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const firstTreeVersionOfASchema = 12

type connSnapshots struct{ conn *pgx.Conn }

func (c connSnapshots) Snapshot(ctx context.Context) (pgx.Tx, error) {
	return c.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}

func storedSchemaDigest(ctx context.Context, db store.Snapshots) (string, error) {
	if err := schemanodes.InstallFromStore(ctx, db); err != nil {
		return "", err
	}
	return pmdoc.ServedSchema().Digest(), nil
}

const imageTreeCursorSQL = `select r.version, r.through, r.done
	from public.text_tree_rebuild r
	where r.version = (
		select b.version from public.text_tree_builds b where b.version is not null
		order by b.last_started desc limit 1)`

var imageTreeCountsSQL = imageTreeEligibleSQL()

func imageTreeEligibleSQL() string {
	window := func(kind, mode, table, text, at string) string {
		return `select '` + kind + `'::text kind, ` + mode + `::smallint mode, ` + text + ` as text
			from public.` + table + ` s where s.` + at + ` < $1 and s.` + at + ` >= $1 - interval '30 days' and ` + text + ` <> ''`
	}
	node := func(kind string, attributes ...string) string {
		quoted := make([]string, len(attributes))
		for i, name := range attributes {
			quoted[i] = `'` + name + `'`
		}
		return `select '` + kind + `'::text, 0::smallint, value.value
			from public.graph_nodes s
			cross join lateral jsonb_each_text(coalesce(s.attributes, '{}')) value
			where s.kind = '` + kind + `' and s.made_at < $1 and s.made_at >= $1 - interval '30 days'
			and value.key in (` + strings.Join(quoted, ",") + `) and value.value <> ''`
	}
	finding := refs.FindingTextSQL("s")
	return `with texts(kind, mode, text) as (
		` + window("comment", "2", "comments", "s.body", "created_at") + `
		union all ` + window("message", "2", "messages", "s.body", "created_at") + `
		union all ` + window("broadcast", "2", "broadcasts", "s.body", "created_at") + `
		union all
		select 'ask', 0::smallint, value.text
		from public.asks s
		cross join lateral (
			select s.question as text
			union all
			select option.value->>'label' from jsonb_array_elements(case when jsonb_typeof(s.options) = 'array' then s.options else '[]'::jsonb end) option(value)
			union all
			select option.value->>'description' from jsonb_array_elements(case when jsonb_typeof(s.options) = 'array' then s.options else '[]'::jsonb end) option(value)
			union all select s.answer->>'text'
			union all select s.resolution->>'reason'
		) value
		where s.created_at < $1 and s.created_at >= $1 - interval '30 days' and value.text <> ''
		union all ` + window("review", "0", "artifact_reviews", "s.reason", "created_at") + `
		union all ` + window("result", "0", "check_results", "s.observed", "created_at") + `
		union all
		select 'component', 0::smallint, s.prose from public.components s
		join public.architecture_snapshots snapshot on snapshot.id = s.snapshot_id
		where snapshot.imported_at < $1 and snapshot.imported_at >= $1 - interval '30 days' and s.prose <> ''
		union all ` + node(graphstore.KindRisk, graphstore.AttributeHeading, graphstore.AttributeEarlyWarning, graphstore.AttributePrevention) + `
		union all ` + node(graphstore.KindConstraint, graphstore.AttributeStandard, graphstore.AttributeReference, graphstore.AttributeMeasurement, graphstore.AttributeValue, graphstore.AttributeTakenWhere) + `
		union all ` + node(graphstore.KindLens, graphstore.AttributeVerdict) + `
		union all ` + node(graphstore.KindInteraction, graphstore.AttributeWords) + `
		union all ` + node(graphstore.KindLensKind, graphstore.AttributeWords) + `
		union all
		select '` + graphstore.KindLensBlock + `', 0::smallint, ` + finding + `
		from public.graph_nodes s
		where s.kind = '` + refs.BlockNodeKind + `' and s.made_at < $1 and s.made_at >= $1 - interval '30 days'
		and ` + graphstore.FindingIDSQL("s.id") + ` and ` + finding + ` <> ''
		and exists (select from public.graph_tuples placed
			join public.graph_nodes lens on lens.kind = '` + graphstore.KindLens + `' and lens.id = placed.to_id
			where placed.from_kind = '` + refs.BlockNodeKind + `' and placed.from_id = s.id
			and placed.kind = '` + graphstore.TuplePartOf + `' and placed.to_kind = '` + graphstore.KindLens + `')
	)
	select texts.kind, count(*), count(*) filter (where tree.sum is null)
	from texts left join public.text_trees tree on tree.version = $2 and tree.mode = texts.mode
		and tree.sum = case when $3 = '' then sha256(convert_to(texts.text, 'UTF8'))
			else sha256(convert_to($3, 'UTF8') || sha256(convert_to(texts.text, 'UTF8'))) end
	group by texts.kind order by texts.kind`
}

// checkImageDisplayTrees checks the target server's thirty-day, non-document fill window;
// on older all-text fills this is a readiness subset, not proof of their whole fill.
func (f seedFinisher) checkImageDisplayTrees(ctx context.Context, db pgSession) error {
	for _, table := range []string{"text_trees", "text_tree_builds", "text_tree_rebuild"} {
		var present bool
		if err := db.QueryRow(ctx, `select to_regclass($1) is not null`, "public."+table).Scan(&present); err != nil {
			return fmt.Errorf("display trees: read whether public.%s exists: %w", table, err)
		}
		if !present {
			f.lg.Printf("display tree check is absent: no public.%s", table)
			return nil
		}
	}
	var version int
	var cutoff time.Time
	var done bool
	if err := db.QueryRow(ctx, imageTreeCursorSQL).Scan(&version, &cutoff, &done); err != nil {
		if err == pgx.ErrNoRows {
			return fmt.Errorf("display trees: the last-started server version has no fill cursor")
		}
		return fmt.Errorf("display trees: read the native fill cursor: %w", err)
	}
	if !done {
		return fmt.Errorf("display trees: version %d is unfinished at cutoff %s", version, cutoff.UTC().Format(time.RFC3339))
	}
	var schema string
	if version >= firstTreeVersionOfASchema {
		digest, err := f.schemaDigest(ctx)
		if err != nil {
			return fmt.Errorf("display trees: read the block schema that names each tree: %w", err)
		}
		schema = pmdoc.DisplaySumDomain + digest
	}
	rows, err := db.Query(ctx, imageTreeCountsSQL, cutoff, version, schema)
	if err != nil {
		return fmt.Errorf("display trees: count eligible texts: %w", err)
	}
	defer rows.Close()
	var eligible, missing []string
	var total int64
	for rows.Next() {
		var kind string
		var count, absent int64
		if err := rows.Scan(&kind, &count, &absent); err != nil {
			return fmt.Errorf("display trees: scan eligible text counts: %w", err)
		}
		total += count
		eligible = append(eligible, fmt.Sprintf("%s=%d", kind, count))
		if absent > 0 {
			missing = append(missing, fmt.Sprintf("%s=%d", kind, absent))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("display trees: count eligible texts: %w", err)
	}
	f.lg.Printf("display trees: version=%d cutoff=%s eligible=%d [%s]", version, cutoff.UTC().Format(time.RFC3339), total, strings.Join(eligible, " "))
	if len(missing) > 0 {
		return fmt.Errorf("display trees: version %d has missing eligible trees at cutoff %s: %s", version, cutoff.UTC().Format(time.RFC3339), strings.Join(missing, ", "))
	}
	return nil
}
