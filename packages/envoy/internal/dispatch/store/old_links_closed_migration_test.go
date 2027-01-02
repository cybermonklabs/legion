package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestTheOldLinkTablesCloseOnlyWithEveryOpenTextBuilt(t *testing.T) {
	t.Parallel()
	const (
		closedVersion = 20270102083500
		text          = `'00000000-0000-4000-8000-000000000001'`
		link          = `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`
		open          = `insert into table_copy_open (copy, kind, id, why, detail) values ('text_links', 'comment', ` + text + `, `
	)
	for _, row := range []struct {
		name, plant, ended, refusal string
		links                       int
	}{
		{name: "no link at all"},
		{name: "a text that a save left to the job", plant: linksCompared + `;` + link + `;` + open + `'to_build', 'commit')`, links: 1},
		{
			name: "a text too large for one call",
			plant: linksCompared + `;` + open + `'to_build', 'large');
				insert into refs (from_kind, from_id, to_kind, to_id, kind)
				select 'comment', ` + text + `, 'issue', 'CORE-' || n, 'mentions' from generate_series(1, 4500) n`,
			links: 4500,
		},
		{name: "a text whose first try failed", plant: linksCompared + `;` + link + `;` + open + `'failed', '42703')`, links: 1},
		{
			name: "a text that fails again",
			plant: linksCompared + `;` + link + `;` + open + `'failed', '42703');
				alter table text_links add constraint no_core check (to_id <> 'CORE-1')`,
			refusal: "text_links does not hold every link of these texts: comment 00000000-0000-4000-8000-000000000001 23514 no_core", ended: `alter table text_links drop constraint no_core`, links: 1,
		},
		{
			name:    "a text whose two places differ",
			plant:   linksCompared + `;` + link + `;` + open + `'differs', 'created_at')`,
			refusal: "nothing shows that text_links holds every link", ended: `update table_copy_open set why = 'to_build'`, links: 1,
		},
		{
			name:    "a comparison that found a difference",
			plant:   linksCompared + `;` + link + `; update table_copies set compared_at = null where copy = 'text_links'`,
			refusal: "nothing shows that text_links holds every link", ended: linksCompared + `;` + open + `'to_build', 'commit')`, links: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			before := migrationBefore(t, closedVersion)
			database := openMigratedTestStore(t, before)
			if row.plant != "" {
				execFixture(t, ctx, database, "plant "+row.name, `set session_replication_role = replica; `+row.plant+`; reset session_replication_role`)
			}
			err := database.Migrate(ctx)
			if row.refusal != "" {
				if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("migrate answered %v, want SQLSTATE 55000 and %q", err, row.refusal)
				}
				if version := schemaVersion(t, database); version != before {
					t.Fatalf("the refused migration left schema version %d, want %d", version, before)
				}
				execFixture(t, ctx, database, "repair the text", row.ended)
				err = database.Migrate(ctx)
			}
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			var links, left int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from text_links where from_kind = 'comment' and from_id = `+text+`), (select count(*) from table_copy_open where copy = 'text_links')`).Scan(&links, &left); err != nil {
				t.Fatalf("read the links of the text: %v", err)
			}
			if links != row.links || left != 0 {
				t.Errorf("text_links holds %d links of the text and %d texts stand open, want %d and 0", links, left, row.links)
			}
		})
	}
}
