package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoredBacklinkCount is an issue's stored backlink count for one reader under one definition:
// the count, and whether one is stored. Nothing is stored where the definition has no empty part
// row of the issue, a claim with no count among them, and where the catalog no longer reads as
// the definition was registered over; a count of 0 is a stored count.
type StoredBacklinkCount struct {
	Count  int
	Stored bool
}

// backlinkStoredSQL is the stored read, in one statement: the issue's empty part plus the reader's
// own two parts, each found by the bound side of the comparison its key was made by, over the
// reader's credential: the author part by the author rule's (graphstore.BoundAuthorKeySQL), which
// names the key the worker stores that author's part under (graphstore.AuthorKeySQL) exactly when
// the visibility predicate lets the reader see that author's nodes, and the credential part by the
// credential comparison's (graphstore.BoundCredentialKeySQL), which names the key the worker stores
// the part of that credential's interactions under (graphstore.CredentialKeySQL) exactly when the
// predicate lets the reader see them. A part with no row counts 0, and a reader who proves no
// author binds null, which names no part of either. The kinds whose nodes the two comparisons read
// are apart, so the sum is the count the issue read's statement gives that reader. It answers no
// row where the definition holds no empty part row of the issue, and otherwise none unless
// catalog_rows matches G2 over the build's lists in this statement or, where it differs, the full
// fingerprint over those lists is the definition's. The case tests the empty part first, so a read
// that finds no stored count, such as each read before the fill reaches the issue, computes neither
// G2 nor the fingerprint: G2 is an uncorrelated subquery, which Postgres runs only when the case
// reaches it. The fast path deparses nothing and depends on no worker state. The fallback keeps
// reads answering the stored count between a change that moves only G2 and the identity tick that
// refreshes the stamp.
var backlinkStoredSQL = `
	select (select c.count from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id and c.part = '')
		+ coalesce((select c.count from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id
			and c.part = '` + backlinkAuthorPart + `' || (` + graphstore.BoundAuthorKeySQL("$3") + `)::text), 0)
		+ coalesce((select c.count from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id
			and c.part = '` + backlinkCredentialPart + `' || (` + graphstore.BoundCredentialKeySQL("$3") + `)::text), 0)
	from public.issue_backlink_count_definitions d
	where d.id = $2 and case
		when not exists (select from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id and c.part = '') then false
		when d.catalog_rows = (` + backlinkCatalogRowsSQL("$4", "$5", "$6") + `) then true
		else d.catalog_fingerprint = public.issue_backlink_count_fingerprint_of($4, $5, $6) end`

// StoredBacklinkCountStatement is the stored read of issue key's count under definition, a
// definition of this build, for who: the statement and its arguments, $3 who's credential as every
// visibility predicate binds it (VisibilityArg). ScanStoredBacklinkCount reads its rows.
func StoredBacklinkCountStatement(key, definition string, who model.Actor) (string, []any) {
	return storedBacklinkCountStatement(key, definition, thisBacklinkBuild(), who)
}

// storedBacklinkCountStatement is the stored read of a definition made of build, which reads the
// catalog's G2 stamp first and, where it differs, the full fingerprint over build's lists.
func storedBacklinkCountStatement(key, definition string, build *backlinkBuild, who model.Actor) (string, []any) {
	return backlinkStoredSQL, []any{key, definition, VisibilityArg(who), build.relations, build.views, build.functions}
}

// QueueStoredBacklinkCount queues the stored read in b and reads its answer into into, for a read
// that sends it beside its other statements.
func QueueStoredBacklinkCount(b *pgx.Batch, key, definition string, who model.Actor, into *StoredBacklinkCount) {
	statement, args := StoredBacklinkCountStatement(key, definition, who)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return ScanStoredBacklinkCount(rows, into)
	})
}

// ReadStoredBacklinkCount sends the stored read alone.
func ReadStoredBacklinkCount(ctx context.Context, q store.Queryer, key, definition string, who model.Actor) (StoredBacklinkCount, error) {
	statement, args := StoredBacklinkCountStatement(key, definition, who)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return StoredBacklinkCount{}, fmt.Errorf("read the stored backlink count of %s: %w", key, err)
	}
	defer rows.Close()
	var stored StoredBacklinkCount
	if err := ScanStoredBacklinkCount(rows, &stored); err != nil {
		return StoredBacklinkCount{}, err
	}
	return stored, nil
}

// ScanStoredBacklinkCount reads the stored read's rows into into: no row, or a null, is no stored
// count.
func ScanStoredBacklinkCount(rows pgx.Rows, into *StoredBacklinkCount) error {
	*into = StoredBacklinkCount{}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the stored backlink count: %w", err)
	}
	for rows.Next() {
		var count *int
		if err := rows.Scan(&count); err != nil {
			return fmt.Errorf("scan the stored backlink count: %w", err)
		}
		if count != nil {
			*into = StoredBacklinkCount{Count: *count, Stored: true}
		}
	}
	return rows.Err()
}
