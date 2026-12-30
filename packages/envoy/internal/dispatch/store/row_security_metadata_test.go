package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWriterPlacementDistinguishesCredentialRecipientAndUnknownProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, key := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": key})
	}
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ('recipient', 'BETA', true, '{}')`)
	for _, row := range []struct {
		actor     string
		recorded  bool
		held      *string
		wantHome  string
		wantKnown bool
		wantActor *string
		wantFrom  string
	}{
		{`{"kind":"user","id":"carol","project":"ALPHA"}`, false, nil, "ALPHA", true, new("ALPHA"), "legacy-actor"},
		{`{"kind":"user","id":"carol"}`, true, nil, "BETA", true, nil, "recipient"},
		{`null`, false, nil, "BETA", false, nil, "recipient"},
	} {
		var home, origin string
		var writerProject, recipientProject *string
		var known bool
		if err := database.Pool.QueryRow(ctx, `select project_key, writer_project, writer_project_known, writer_origin, recipient_project
			from public.dispatch_writer_keys($1::jsonb, $2, 'carol', $3, 'person:carol', 'session:recipient')`, row.actor, row.held, row.recorded).
			Scan(&home, &writerProject, &known, &origin, &recipientProject); err != nil {
			t.Fatal(err)
		}
		if home != row.wantHome || known != row.wantKnown || origin != row.wantFrom || !sameStringPointer(writerProject, row.wantActor) || recipientProject == nil || *recipientProject != "BETA" {
			t.Errorf("actor=%s recorded=%t: home=%s writer=%v known=%t origin=%s recipient=%v", row.actor, row.recorded, home, writerProject, known, origin, recipientProject)
		}
	}
	changeRow(t, database, `insert into messages (author, target, body) values
		('{"kind":"user","id":"carol","project":"ALPHA"}', 'session:recipient', 'writer placement')`)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "messages")
	if err != nil {
		t.Fatal(err)
	}
	var decides, known bool
	var writerProject, recipientProject, origin string
	statement := fmt.Sprintf(`select %s, %s, %s, %s, %s from public.messages t where t.body = 'writer placement'`, metadata.Placement.WriterDecides, metadata.Placement.WriterProject, metadata.Placement.WriterProjectKnown, metadata.Placement.WriterOrigin, metadata.Placement.RecipientProject)
	if err := database.Pool.QueryRow(ctx, statement).Scan(&decides, &writerProject, &known, &origin, &recipientProject); err != nil {
		t.Fatal(err)
	}
	if !decides || !known || writerProject != "ALPHA" || recipientProject != "BETA" || origin != "legacy-actor" {
		t.Fatalf("stored provenance decides=%t project=%s known=%t origin=%s recipient=%s", decides, writerProject, known, origin, recipientProject)
	}
	if _, err := RowSecurityMetadataFor(RowSecurityClasses, "absent_relation"); err == nil {
		t.Fatal("unknown relation returned metadata")
	}
}

// TestARowOfAPersonsOwnTokenIsThatPersons: such a token writes as a session that has no id and names the person as its
// owner. A row without a project is then the person's, by the rule of a table and by the keys of a writer alike, and a
// restricted member reads their own. The control gives the row to the session without an id, and its writer reads nothing.
func TestARowOfAPersonsOwnTokenIsThatPersons(t *testing.T) {
	t.Parallel()
	const token = `{"kind":"session","id":"","owner":"carol"}`
	database, classes := openLateLinkStore(t)
	predicate, err := RowSecurityPredicate(classes, "graph_nodes", "t", RowSecurityViewer{Projects: "'{}'::text[]", Open: "false", Parties: "'{person:carol}'::text[]"})
	if err != nil {
		t.Fatal(err)
	}
	nodes := 0
	nodeOf := func(actor string) (owner string, carolReads bool) {
		t.Helper()
		nodes++
		id := fmt.Sprintf("6e000000-0000-4000-8000-0000000003%02d", nodes)
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('comment', $1, 'comment', 'project', 'live', now(), $2, 0)`, id, actor)
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(owner, ''), coalesce((`+predicate+`), false) from graph_nodes t where kind = 'comment' and id = $1`, id).
			Scan(&owner, &carolReads); err != nil {
			t.Fatalf("read the node of %s: %v", actor, err)
		}
		return owner, carolReads
	}
	for _, row := range []struct {
		actor, owner, writer string
		person, carolReads   bool
	}{
		{actor: `{"kind":"user","id":"carol"}`, owner: "person:carol", writer: "person:carol", person: true, carolReads: true},
		{actor: token, owner: "person:carol", writer: "person:carol", person: true, carolReads: true},
		{actor: `{"kind":"session","owner":"carol"}`, owner: "person:carol", writer: "person:carol", person: true, carolReads: true},
		{actor: `{"kind":"user","id":"Carol"}`, owner: "person:Carol", writer: "person:Carol", person: true},
		{actor: `{"kind":"session","id":"","owner":"Carol"}`, owner: "person:Carol", writer: "person:Carol", person: true},
		{actor: `{"kind":"session","id":"a-session","owner":"carol"}`, owner: "session:a-session", writer: "session:a-session"},
		{actor: `{"kind":"session","id":"","owner":""}`, owner: "session:", writer: "session:talk"},
		{actor: `{"kind":"session","id":""}`, owner: "session:", writer: "session:talk"},
		{actor: `{"kind":"session"}`, owner: "", writer: "session:talk"},
	} {
		if owner, reads := nodeOf(row.actor); owner != row.owner || reads != row.carolReads {
			t.Errorf("the node of %s is held by %q and read by carol: %t, want %q and %t", row.actor, owner, reads, row.owner, row.carolReads)
		}
		parties := []string{}
		if row.person {
			parties = []string{row.writer}
		}
		var writer string
		var held []string
		if err := database.Pool.QueryRow(t.Context(), `select owner, parties from public.dispatch_writer_keys($1::jsonb, null, null, false, 'session:talk', null)`, row.actor).
			Scan(&writer, &held); err != nil {
			t.Fatalf("the keys of the writer %s: %v", row.actor, err)
		}
		if writer != row.writer || !slices.Equal(held, parties) {
			t.Errorf("a file that %s writes in a conversation is held by %q with the parties %q, want %q and %q", row.actor, writer, held, row.writer, parties)
		}
	}

	entry := classes["graph_nodes"]
	entry.Owner = `'session:' || (t.made_by ->> 'id')`
	classes["graph_nodes"] = entry
	stamp, err := classes.stampSQL("graph_nodes")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	if owner, reads := nodeOf(token); owner != "session:" || reads {
		t.Errorf("control: the node of a token is held by %q and read by carol: %t, want the session without an id and false", owner, reads)
	}
}

func TestCanonicalPlacementReadsParentAndKnownAbsentProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	messagesAlone(t, database)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	changeRow(t, database, `insert into messages (issue_key, target, author, body) values
		('ALPHA-1', null, '{"kind":"user","id":"carol"}', 'parent placement'),
		(null, 'person:carol', '{"kind":"user","id":"carol"}', 'known absent project')`)
	rows, err := database.Pool.Query(ctx, `select body, writer_decides, writer_project_known, writer_project from messages order by body`)
	if err != nil {
		t.Fatal(err)
	}
	type placed struct {
		Body    string
		Decides bool
		Known   bool
		Project *string
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[placed])
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].Body != "known absent project" || !stored[0].Decides || !stored[0].Known || stored[0].Project != nil || stored[1].Body != "parent placement" || stored[1].Decides || !stored[1].Known || stored[1].Project != nil {
		t.Fatalf("stored placement %+v", stored)
	}
}

func TestLaterSurfaceActivationDoesNotRewriteTheContentMigration(t *testing.T) {
	t.Parallel()
	classes := maps.Clone(RowSecurityClasses)
	entry := classes["refs"]
	entry.Surface, entry.Unkeyed = "fixture-later-surface", true
	classes["refs"] = entry
	RegisterRowSecuritySurface(classes, "fixture-later-surface")
	if classes["refs"].Unkeyed {
		t.Fatal("surface registration did not activate its canonical relation")
	}
	if classes["messages"].Unkeyed != RowSecurityClasses["messages"].Unkeyed {
		t.Fatal("registering another surface changed content activation")
	}
}

func TestInactiveBaselineParentPropagatesOnlyToInstalledChildren(t *testing.T) {
	t.Parallel()
	classes := contentSQLRegistry()
	database := openTestStore(t)
	ctx := context.Background()
	for _, parent := range []string{"issues", "graph_nodes", "artifacts"} {
		statement, err := classes.propagateSQL(parent, contentSQLTables())
		if err != nil {
			t.Fatal(err)
		}
		if statement != "" {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("install propagation from %s: %v", parent, err)
			}
		}
	}
	seedRowSecurityFile(t, database)
	changeRow(t, database, rowSecurityInsertRetirement, rowSecurityFile)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, rowSecurityReadRetirement), rowSecurityAlphaRetirement)
	contentCredentialWrite(t, database, "carol", "BETA", rowSecurityNewVersion, rowSecurityFile)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from artifacts t`), rowSecurityMovedFile)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, rowSecurityReadRetirement), rowSecurityBetaRetirement)
}

func TestRetirablePartitionRemainsClassifiedBeforeAndAfterRetention(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	var retirable []string
	for name, table := range RowSecurityClasses {
		if table.Retirable {
			if table.PartitionOf == "" {
				t.Errorf("%s is marked Retirable without PartitionOf", name)
			}
			retirable = append(retirable, name)
		}
	}
	if !slices.Equal(retirable, []string{"text_trees_legacy"}) {
		t.Fatalf("retirable relations = %v, want [text_trees_legacy]", retirable)
	}
	before := readCatalogRelations(t, database)
	if _, ok := before["text_trees_legacy"]; !ok {
		t.Fatal("fresh migrated database lacks text_trees_legacy")
	}
	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, database.Pool, 10)
	if err != nil || len(skipped) != 0 || !slices.Contains(dropped, "text_trees_legacy") {
		t.Fatalf("retention pass dropped=%v skipped=%v err=%v, want text_trees_legacy dropped", dropped, skipped, err)
	}
	after := readCatalogRelations(t, database)
	if _, ok := after["text_trees_legacy"]; ok {
		t.Fatal("text_trees_legacy remains present after normal retention")
	}
	if _, ok := after["text_trees"]; !ok {
		t.Fatal("partitioned parent text_trees disappeared after retention")
	}
}

func sameStringPointer(left, right *string) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}
