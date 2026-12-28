package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestCanonicalForeignKeysRetainTheirOriginalCatalogIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, original := range rowSecurityOriginalForeignKeys {
		var columns, parentColumns []string
		var parent, update, delete, match string
		var deferrable, deferred, validated bool
		err := database.Pool.QueryRow(ctx, `select
			array(select a.attname::text from unnest(c.conkey) with ordinality k(attnum, ordinal)
				join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum order by k.ordinal),
			p.relname::text,
			array(select a.attname::text from unnest(c.confkey) with ordinality k(attnum, ordinal)
				join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum order by k.ordinal),
			c.confupdtype::text, c.confdeltype::text, c.confmatchtype::text,
			c.condeferrable, c.condeferred, c.convalidated
			from pg_constraint c join pg_class p on p.oid = c.confrelid
			where c.conrelid = ('public.' || $1)::regclass and c.conname = $2 and c.contype = 'f'`, original.Table, original.Name).
			Scan(&columns, &parent, &parentColumns, &update, &delete, &match, &deferrable, &deferred, &validated)
		if err != nil {
			t.Errorf("original %s.%s: %v", original.Table, original.Name, err)
			continue
		}
		if !slices.Equal(columns, original.Columns) || parent != original.Parent || !slices.Equal(parentColumns, original.ParentColumns) || update != original.OnUpdate || delete != original.OnDelete || match != original.Match || deferrable != original.Deferrable || deferred != original.InitiallyDeferred || validated != original.Validated {
			t.Errorf("%s.%s catalog identity/actions differ from canonical original", original.Table, original.Name)
		}
	}
	if _, err := RowSecurityForeignKeys(RowSecurityClasses, "absent_relation"); err == nil {
		t.Fatal("unknown relation returned foreign key metadata")
	}
	for name := range RowSecurityClasses {
		keys, err := RowSecurityForeignKeys(RowSecurityClasses, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, key := range keys {
			if !key.Eligible && key.Reason == "" {
				t.Errorf("%s has no protection binding or exclusion", key.Name)
			}
		}
	}
}

func TestCanonicalForeignKeyBindingsDoNotDependOnLiveConstraints(t *testing.T) {
	t.Parallel()
	keys, err := RowSecurityForeignKeys(RowSecurityClasses, "messages")
	if err != nil {
		t.Fatal(err)
	}
	var home, quote bool
	for _, key := range keys {
		if key.Name == "messages_issue_key_fkey" {
			home = key.Eligible && slices.Equal(key.ProtectionColumns, []string{"project_key"}) && slices.Equal(key.ParentProtectionColumns, []string{"project_key"}) && key.OnDelete == "a"
		}
		if key.Name == "messages_in_reply_to_fkey" {
			quote = !key.Eligible && key.Reason != ""
		}
	}
	if !home || !quote {
		t.Fatalf("home binding=%t quoted-source exclusion=%t; metadata=%+v", home, quote, keys)
	}
	keys[0].Columns[0] = "changed_by_caller"
	fresh, err := RowSecurityForeignKeys(RowSecurityClasses, "messages")
	if err != nil || fresh[0].Columns[0] == "changed_by_caller" {
		t.Fatalf("caller changed canonical identity: %+v (%v)", fresh, err)
	}
}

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

func TestCanonicalFillScheduleContainsEachTableOnce(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for index, fill := range rowSecurityKeyFills() {
		progress := fill.progress
		if progress == "" {
			progress = fill.table
		}
		if seen[progress] {
			t.Errorf("duplicate fill progress for %s", progress)
		}
		seen[progress] = true
		if index == 0 && (fill.table != "agent_sessions" || fill.over != "events" || fill.statement != sessionsOfEvents) {
			t.Errorf("first fill = %+v, want historical sessions", fill)
		}
		if index == 1 && progress != "agent_sessions_projects" {
			t.Errorf("second fill = %+v, want the projects of the historical sessions before each table that takes them", fill)
		}
	}
	if !seen["search_records"] || !seen["search_opened_hits"] || !seen["messages"] || !seen["agent_sessions_keys"] {
		t.Fatalf("active content fills missing: %v", seen)
	}
}

func TestTheGraphsTuplesAreFilledAfterEveryOtherTable(t *testing.T) {
	t.Parallel()
	joined := maps.Clone(RowSecurityClasses)
	for name, table := range joined {
		if table.Surface != "" {
			table.Unkeyed, table.Activated = false, true
			joined[name] = table
		}
	}
	for name, table := range map[string]RowSecurityTable{"graph_nodes": joined["graph_nodes"], "graph_tuples": joined["graph_tuples"]} {
		if !table.installed() {
			t.Fatalf("%s is not installed in the joined list, so the test proves nothing", name)
		}
	}
	fills := joined.keyFills()
	if last := fills[len(fills)-1].table; last != "graph_tuples" {
		t.Errorf("the last fill is %s, want graph_tuples", last)
	}
	at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == "graph_tuples" })
	if after := slices.IndexFunc(fills[at:], func(fill keyFill) bool { return fill.table != "graph_tuples" }); after >= 0 {
		t.Errorf("graph_tuples is filled at place %d of %d, before %s: a table that is filled earlier takes its keys from it", at, len(fills), fills[at+after].table)
	}
}

// firstFills is the place of each table's first fill, the one that gives its rows their keys.
func firstFills(classes RowSecurityList) map[string]int {
	place := map[string]int{}
	for index, fill := range classes.keyFills() {
		if _, placed := place[fill.table]; !placed {
			place[fill.table] = index
		}
	}
	return place
}

// copiesFilledTooEarly leaves out the keys that come through an undelivered event, because a later fill gives them.
func copiesFilledTooEarly(classes RowSecurityList) []string {
	place := firstFills(classes)
	var early []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		at, filled := place[name]
		if !filled {
			continue
		}
		for _, source := range classes[name].edges() {
			from, sourceFilled := place[source.Table]
			if source.Copy && !undeliveredSource(name, source) && sourceFilled && source.Table != name && from > at &&
				!classes.changeStamps(source.Table, name) {
				early = append(early, name+" before "+source.Table)
			}
		}
	}
	return slices.Compact(early)
}

// TestEachCopiedTableIsFilledBeforeItsCopy: a copy whose source is filled after it and does not stamp it again would
// keep no keys for good, because its own fill has ended by then. The control is a loop of tables.
func TestEachCopiedTableIsFilledBeforeItsCopy(t *testing.T) {
	t.Parallel()
	if early := copiesFilledTooEarly(RowSecurityClasses); len(early) != 0 {
		t.Errorf("filled before the table that they copy from: %v", early)
	}
	later := map[string]bool{}
	for _, fill := range liveRowSecurityKeyFills(RowSecurityClasses.keyFills()) {
		later[fill.progress] = true
	}
	for name, change := range liveRowSecurityChanges {
		if len(change.addedTargets) != 0 && !later[name+"_undelivered_copies"] && !later[name+"_copies"] {
			t.Errorf("%s takes keys through an undelivered event, and no later fill gives them", name)
		}
	}
	copies := func(from string) RowSecurityTable {
		return RowSecurityTable{Class: RowSecurityLink, Parents: []RowSecurityParent{{Table: from, On: "p.id = t.id", Copy: true}}}
	}
	loop := RowSecurityList{"first": copies("second"), "second": copies("third"), "third": copies("first")}
	if early := copiesFilledTooEarly(loop); !slices.Equal(early, []string{"third before first"}) {
		t.Errorf("a loop of three copies gives %v, want its one edge that stands the wrong way round", early)
	}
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
