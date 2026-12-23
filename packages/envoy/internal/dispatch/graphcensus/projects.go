package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var projectKinds = []string{
	graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindMessage,
	graphstore.KindComment, refs.BlockNodeKind,
}

func authorParty(column string) string {
	return `case
		when ` + column + `->>'kind' = 'user' and coalesce(` + column + `->>'id', '') <> ''
			then '` + graphstore.KindPerson + `:' || ` + canonicalLoginSQL(column+`->>'id'`) + `
		when ` + column + `->>'kind' = 'session' and coalesce(` + column + `->>'id', '') <> ''
			then '` + graphstore.KindSession + `:' || (` + column + `->>'id')
		when coalesce(` + column + `->>'owner', '') <> ''
			then '` + graphstore.KindPerson + `:' || ` + canonicalLoginSQL(column+`->>'owner'`) + `
	end`
}

func canonicalLoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + whiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

var whiteSpaceSQL = func() string {
	var set strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	return set.String()
}()

func partiesOf(parties ...string) string {
	return `(select array_agg(party order by party collate "C")
		from (select distinct party from unnest(array[` + strings.Join(parties, ", ") + `]::text[]) as listed(party)
		      where party is not null) as held)`
}

func sessionParties(session string) string {
	return `case when ` + session + ` is not null then array['` + graphstore.KindSession + `:' || ` + session + `] end`
}

const scopedRows = `
	with recursive threads (id, root) as (
		select m.id, m.id from messages m where m.issue_key is null and m.in_reply_to is null
		union all
		select m.id, thread.root from messages m join threads thread on m.in_reply_to = thread.id
		where m.issue_key is null
	),
	scoped (kind, id, project, parties, row_id, owner_key, removable, past_bound, retired) as (
		select 'KIND_ISSUE', i.key, i.project_key, null::text[], null::text, null::text, false, false, false from issues i
		union all
		select 'KIND_ARTIFACT', a.ref_key, a.project_key, ARTIFACT_PARTIES, a.id::text, a.issue_key, REMOVABLE_DOCUMENT,
		       octet_length(a.ref_key) > ADDRESS_BOUND, RETIRED_DOCUMENT
		from artifacts a
		union all
		select 'KIND_ASK', k.id::text, coalesce(i.project_key, a.project_key),
		       case when coalesce(i.project_key, a.project_key) is null then ASK_PARTIES end, null::text, null::text, false, false,
		       false
		from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
		union all
		select 'KIND_MESSAGE', m.id::text, i.project_key,
		       case when m.issue_key is null then MESSAGE_PARTIES end, null::text, null::text, false, false, false
		from messages m
		left join issues i on i.key = m.issue_key
		left join threads thread on thread.id = m.id
		left join messages root on root.id = thread.root
		union all
		select 'KIND_COMMENT', c.id::text, coalesce(i.project_key, owner.project_key),
		       case when coalesce(i.project_key, owner.project_key) is null then COMMENT_PARTIES end, null::text, null::text, false,
		       c.node_kind is null and (coalesce(octet_length(anchor.ref_key) > ADDRESS_BOUND, false)
		                                or coalesce(octet_length(owner.ref_key) > ADDRESS_BOUND, false)),
		       false
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts anchor on anchor.id = (c.anchor->>'artifact_id')::uuid
		left join artifacts owner on owner.id = c.artifact_id
		union all
		select 'KIND_BLOCK', d.node_id, a.project_key, BLOCK_PARTIES, null::text, null::text, false,
		       octet_length(d.node_id) > ADDRESS_BOUND, false
		from document_blocks d join artifacts a on a.id = d.artifact_id
	)`

var scopedRowsSQL = strings.NewReplacer(
	"KIND_ISSUE", graphstore.KindIssue,
	"KIND_ARTIFACT", graphstore.KindArtifact,
	"KIND_ASK", graphstore.KindAsk,
	"KIND_MESSAGE", graphstore.KindMessage,
	"KIND_COMMENT", graphstore.KindComment,
	"KIND_BLOCK", refs.BlockNodeKind,
	"ADDRESS_BOUND", strconv.Itoa(graphstore.MaxAddressBytes),
	"ARTIFACT_PARTIES", sessionParties("a.session_id"),
	"ASK_PARTIES", sessionParties("a.session_id"),
	"MESSAGE_PARTIES", partiesOf(authorParty("root.author"), "root.target"),
	"COMMENT_PARTIES", sessionParties("owner.session_id"),
	"BLOCK_PARTIES", sessionParties("a.session_id"),
	"REMOVABLE_DOCUMENT", removableDocument("a"),
	"RETIRED_DOCUMENT", retiredDocument("a"),
).Replace(scopedRows)

func removableDocument(a string) string {
	return `(` + a + `.issue_key is not null and not ` + a + `.is_primary and ` + a + `.role is null and ` + a + `.kind = 'doc')`
}

func retiredDocument(a string) string {
	return `exists (select 1 from artifact_retirements r where r.artifact_id = ` + a + `.id)`
}

const (
	classMissing  = "missing"
	classGone     = "gone"
	classUnscoped = "unscoped"
	classDiffers  = "differs"
	classOrphaned = "orphaned"
)

var orphanKindList = func() string {
	kinds := make([]string, len(objectKinds))
	for index, kind := range objectKinds {
		kinds[index] = kind.kind
	}
	return store.QuoteLiterals(kinds)
}()

func ownLiveStatement(node, rowID, ownerKey string) string {
	noCreateEvent := `not exists (
				select 1 from events o
				where o.issue_key = ` + ownerKey + `
				  and o.type = 'artifact.created' and o.payload->'artifact'->>'id' = ` + rowID + `)`
	return `coalesce((
		select coalesce(e.payload->'artifact'->>'id' = ` + rowID + `, true)
		from graph_tuples t
		left join events e on e.id = t.source_event and e.payload->'artifact'->>'id' is not null
		where t.from_kind = ` + node + `.kind and t.from_id = ` + node + `.id and t.kind = '` + graphstore.AttributeState + `'
		  and t.to_kind = '` + graphstore.KindValue + `'
		  and (e.id is not null
		       or (t.source_event = ` + strconv.FormatInt(graphstore.NoEvent, 10) + ` and ` + noCreateEvent + `))
		order by t.seq desc limit 1), false)`
}

var rowClass = `case
		when scoped.past_bound then null
		when n.id is null then '` + classMissing + `'
		when n.project_key is not null and n.project_key is distinct from scoped.project then '` + classDiffers + `'
		when scoped.kind in (` + orphanKindList + `) and n.state = '` + graphstore.StateGone + `' and not scoped.retired then '` + classGone + `'
		when scoped.removable and not scoped.retired and not ` + ownLiveStatement("n", "scoped.row_id", "scoped.owner_key") + ` then '` + classGone + `'
		when n.project_key is null and n.parties is null then '` + classUnscoped + `'
		when n.project_key is distinct from scoped.project or n.parties is distinct from scoped.parties then '` + classDiffers + `'
	end`

var classedRows = `,
	classed (kind, id, class, is_row, past_bound, refused) as (
		select scoped.kind, scoped.id, ` + rowClass + `, not scoped.past_bound, scoped.past_bound, ` + refusedPartySQL("scoped.parties") + `
		from scoped
		left join graph_nodes n on n.kind = scoped.kind and n.id = scoped.id and not scoped.past_bound
		union all
		select n.kind, n.id, '` + classOrphaned + `', false, false, false
		from graph_nodes n
		where n.kind in (` + orphanKindList + `) and n.state <> '` + graphstore.StateGone + `'
		  and not exists (select 1 from scoped where scoped.kind = n.kind and scoped.id = n.id)
	)`

func refusedPartySQL(parties string) string {
	return `exists (select 1 from unnest(` + parties + `) as listed(party)
		where party = '' or translate(party, '` + whiteSpaceSQL + `', '') <> party)`
}

// ProjectKindReport is what the project census read of one kind: how many rows it holds, and how
// many of them are in each class, and, for a kind whose rows only its own creates write, how many
// of its rows name a node that is gone and how many of its nodes not gone no row stands behind.
// PastBound is how many of its rows have an address past the store's bound (graphstore.
// MaxAddressBytes): no writer projects them, so they are a class of their own, in no other count
// and no finding, as the store census counts its own (KindReport.PastBound).
type ProjectKindReport struct {
	Kind                                       string
	Rows                                       int64
	Missing, Gone, Differs, Unscoped, Orphaned int64
	PastBound                                  int64
}

// Findings is how many rows and nodes of the kind are incomplete, over the five classes.
func (r ProjectKindReport) Findings() int64 {
	return r.Missing + r.Gone + r.Differs + r.Unscoped + r.Orphaned
}

// ProjectCensus reads, for every project-owned kind, how many rows it holds and how many of them
// have no node, a node that is gone, a node with no project or parties, or a node in another
// project or between other parties than the row's, how many nodes of an orphan kind not gone no row
// stands behind, and how many rows have an address past the store's bound, in one statement over
// q, which the store census runs in its snapshot.
func ProjectCensus(ctx context.Context, q store.Queryer) ([]ProjectKindReport, error) {
	rows, err := q.Query(ctx, scopedRowsSQL+classedRows+`
		select kind, count(*) filter (where is_row),
		       count(*) filter (where class = '`+classMissing+`'),
		       count(*) filter (where class = '`+classGone+`'),
		       count(*) filter (where class = '`+classDiffers+`'),
		       count(*) filter (where class = '`+classUnscoped+`'),
		       count(*) filter (where class = '`+classOrphaned+`'),
		       count(*) filter (where past_bound)
		from classed group by kind
	`)
	if err != nil {
		return nil, fmt.Errorf("read the project census: %w", err)
	}
	defer rows.Close()
	read := map[string]ProjectKindReport{}
	for rows.Next() {
		var kind ProjectKindReport
		if err := rows.Scan(&kind.Kind, &kind.Rows, &kind.Missing, &kind.Gone, &kind.Differs, &kind.Unscoped, &kind.Orphaned,
			&kind.PastBound); err != nil {
			return nil, fmt.Errorf("read the project census: %w", err)
		}
		read[kind.Kind] = kind
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the project census: %w", err)
	}
	reports := make([]ProjectKindReport, 0, len(projectKinds))
	for _, kind := range projectKinds {
		report := read[kind]
		report.Kind = kind
		reports = append(reports, report)
	}
	return reports, nil
}

func writeProjectCensus(w io.Writer, kinds []ProjectKindReport) {
	for _, kind := range kinds {
		fmt.Fprintf(w, "census: project kind=%s rows=%d missing=%d gone=%d differs=%d unscoped=%d orphaned=%d\n",
			kind.Kind, kind.Rows, kind.Missing, kind.Gone, kind.Differs, kind.Unscoped, kind.Orphaned)
		fmt.Fprintf(w, "census: project past_bound kind=%s addresses=%d\n", kind.Kind, kind.PastBound)
	}
}

// ProjectComplete answers every project-owned row whose node is not complete, and every node of an
// orphan kind, at any state but gone, that no row stands behind, as `<kind> <id>: <class>` (missing, gone, unscoped,
// differs or orphaned) and the class's cure, in one read: the rows and the nodes a read limited by
// a node's project would answer wrongly. An empty answer is every row and every node of every kind
// complete. The cure is the backfill for a row with no node, a node that is not the row's, or a
// node naming neither a project nor parties (backfillCure), but for a row that names a party the
// store refuses, which no writer and no pass of the backfill writes a node for (refusedCure); none
// in band for an orphaned node, since no backfill reads a node no row stands behind, unless an
// older build's removal made it during a two-build roll, whose node this build's block-index tick
// then states gone (orphanedCure); and none for a node that names another project or
// other parties than its row, since the backfill walks no node naming either and only a person can
// tell which of the two is wrong (differsCure).
func ProjectComplete(ctx context.Context, q store.Queryer) ([]string, error) {
	return projectIncomplete(ctx, q, nil)
}

const (
	backfillCure = "; run envoy-dispatch backfill-graph-store"
	differsCure  = "; no command cures it: compare the row with its node"
	refusedCure  = "; no command cures it: the row names a party the store refuses, one empty or holding white space"
	orphanedCure = "; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone"
)

func projectIncomplete(ctx context.Context, q store.Queryer, limit *int) ([]string, error) {
	rows, err := q.Query(ctx, scopedRowsSQL+classedRows+`
		select kind, id, class, refused
		from classed
		where class is not null
		order by kind, id
		limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("read the rows whose node names no project: %w", err)
	}
	var incomplete []string
	var kind, id, class string
	var refused bool
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &class, &refused}, func() error {
		line := kind + " " + id + ": " + class
		switch {
		case class == classOrphaned:
			line += orphanedCure
		case class == classDiffers:
			line += differsCure
		case refused:
			line += refusedCure
		default:
			line += backfillCure
		}
		incomplete = append(incomplete, line)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the rows whose node names no project: %w", err)
	}
	return incomplete, nil
}
