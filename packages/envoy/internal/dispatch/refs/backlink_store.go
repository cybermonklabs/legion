package refs

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// StoredBacklinkCount is an issue's stored backlink count for one reader under one definition:
// the count, and whether one is stored. Nothing is stored where the definition has no empty part
// row of the issue, a claim with no count among them, and where the catalog no longer reads as
// the definition was registered over; a count of 0 is a stored count.
type StoredBacklinkCount struct {
	Count  int
	Stored bool
}

var backlinkKeysFunction = newBacklinkFunction("issue_backlink_count_keys_", "p_credential jsonb", "jsonb", "text[]", "immutable",
	`select array['', '`+backlinkAuthorPart+`' || (`+graphstore.BoundAuthorKeySQL("p_credential")+`)::text, '`+
		backlinkCredentialPart+`' || (`+graphstore.BoundCredentialKeySQL("p_credential")+`)::text, case when `+
		personScopeSQL("p_credential")+` then '`+backlinkScopedAuthorPart+`' || (`+graphstore.BoundAuthorKeySQL("p_credential")+`)::text end]`)

var backlinkStoredSQL = `
	select parts.total
	from public.issue_backlink_count_definitions d
	cross join lateral (
		select pg_catalog.sum(c.count)::bigint as total, pg_catalog.bool_or(c.part = '') as has_empty
		from public.issue_backlink_counts c
		where c.issue_key = $1 and c.definition_id = d.id and c.part = any((` + backlinkKeysFunction.call("$3::jsonb") + `)[1:2] || (` + backlinkKeysFunction.call("$3::jsonb") + `)[4:4])
	) parts
	where d.id = $2 and case
		when parts.has_empty is not true then false
		when d.catalog_rows = ` + backlinkCatalogRowsFunction.call("$4, $5, $6") + ` then true
		else d.catalog_fingerprint = public.issue_backlink_count_fingerprint_of($4, $5, $6) end`

var backlinkStoredColumnSQL = `(` + backlinkStoredSQL + `)`

// StoredBacklinkCountRow is a statement of one issue's row that carries the stored read of the
// issue's count as its last column: one WithStoredBacklinkCount made, which
// QueueStoredBacklinkCountRow queues with the stored read's arguments.
type StoredBacklinkCountRow struct {
	statement string
}

// WithStoredBacklinkCount is the statement row makes with the stored read's column: row takes the
// column, led by the comma that puts it after the row's own columns, and answers a statement of
// one issue's row whose $1 is the issue's key, where the stored read binds $2 to $6, and whose own
// arguments past $1, if any, start at StoredBacklinkCountRowParam. The text never differs, so a
// caller makes it once, at start.
func WithStoredBacklinkCount(row func(column string) string) StoredBacklinkCountRow {
	return StoredBacklinkCountRow{statement: row(",\n\t\t       " + backlinkStoredColumnSQL)}
}

// StoredBacklinkCountRowParam is the placeholder of the first of a row's own arguments past $1:
// QueueStoredBacklinkCountRow binds them, in order, after the stored read's six.
const StoredBacklinkCountRowParam = "$7"

func storedBacklinkCountStatement(key, definition string, build *backlinkBuild, credential any) (string, []any) {
	return backlinkStoredSQL, []any{key, definition, credential, build.relations, build.views, build.functions}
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
