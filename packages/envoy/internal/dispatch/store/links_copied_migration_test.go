package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const (
	linksCopiedVersion = 20270102083000

	linksCompared = `update table_copies set copied_at = now(), compared_at = now(), place = '{"stage": "both-ways"}' where copy = 'text_links'`
)

func TestTheLinksMoveOnlyAfterTheirCopyHasEnded(t *testing.T) {
	t.Parallel()
	const text = `'00000000-0000-4000-8000-000000000001'`
	for _, row := range []struct {
		name, holds, then, ended, refusal string
	}{
		{name: "no link and no copy"},
		{
			name:    "a comment's link",
			holds:   `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name: "a link of a document's block",
			holds: `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				values (` + text + `, 'b1', 'CORE/notes#b1', 'issue', 'CORE-1', 'mentions', 1)`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name: "a link of a comment's block",
			holds: `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				values (` + text + `, 'b1', 'comment/1#b1', 'issue', 'CORE-1', 'mentions')`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name: "a link of a question's part",
			holds: `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
				values (` + text + `, 'question', 'ask/1#question', 'issue', 'CORE-1', 'mentions')`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name:    "a copy that no comparison has checked",
			holds:   `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			then:    `update table_copies set copied_at = now(), place = '{"stage": "both-ways"}' where copy = 'text_links'`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name:    "a comparison beside servers of an older build",
			holds:   `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			then:    `update table_copies set copied_at = now(), compared_at = now() where copy = 'text_links'`,
			ended:   linksCompared,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name:  "a text whose two places differ",
			holds: `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			then: linksCompared + `;
				insert into table_copy_open (copy, kind, id, why, detail) values ('text_links', 'comment', ` + text + `, 'differs', 'created_at')`,
			ended:   `delete from table_copy_open where copy = 'text_links'`,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name:  "a link to a part of a question under its older kind",
			holds: `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			then: linksCompared + `;
				insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
				values ('comment', ` + text + `, '', 'mentions', 'ask_block', 'ask/1#question', now())`,
			ended:   `set session_replication_role = replica; update text_links set to_kind = 'block'; reset session_replication_role`,
			refusal: "nothing shows that text_links holds every link",
		},
		{
			name:  "texts that the job does again after this file",
			holds: `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', ` + text + `, 'issue', 'CORE-1', 'mentions')`,
			then: linksCompared + `;
				insert into table_copy_open (copy, kind, id, why, detail) values
				('text_links', 'comment', ` + text + `, 'to_build', 'large'),
				('text_links', 'comment', '00000000-0000-4000-8000-000000000002', 'failed', '23514')`,
		},
		{
			name: "a message that no comment holds yet",
			holds: `insert into messages (id, issue_key, author, body) values (` + text + `, 'CORE-1', '{"kind":"user","id":"alice"}', 'A message');
				update moved_posts_copy set done = false`,
			ended:   `update moved_posts_copy set done = true`,
			refusal: "comments does not hold every message",
		},
		{
			name: "a message whose copy has ended",
			holds: `insert into messages (id, issue_key, author, body) values (` + text + `, 'CORE-1', '{"kind":"user","id":"alice"}', 'A message');
				update moved_posts_copy set done = true`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migratesOnlyOnceEnded(t, linksCopiedVersion, []string{row.holds, row.then}, row.refusal, row.ended)
		})
	}
}

// migratesOnlyOnceEnded migrates a database that stands before the version and holds the planted rows. With a refusal,
// the first try changes nothing and says it, and the next one passes once ended has run.
func migratesOnlyOnceEnded(t *testing.T, version int, plants []string, refusal, ended string) {
	t.Helper()
	ctx := t.Context()
	before := migrationBefore(t, version)
	database := openMigratedTestStore(t, before)
	for _, plant := range plants {
		if plant != "" {
			execFixture(t, ctx, database, "plant the rows", `set session_replication_role = replica; `+plant+`; reset session_replication_role`)
		}
	}
	err := database.Migrate(ctx)
	if refusal == "" {
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		return
	}
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("migrate answered %v, want SQLSTATE 55000 and %q", err, refusal)
	}
	if stands := schemaVersion(t, database); stands != before {
		t.Fatalf("the refused migration left schema version %d, want %d", stands, before)
	}
	execFixture(t, ctx, database, "end the copy as the release before does", ended)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate once the copy has ended: %v", err)
	}
}
