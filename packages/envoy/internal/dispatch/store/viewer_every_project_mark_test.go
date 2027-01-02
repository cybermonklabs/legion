//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const markedNotice, noticeAuthor = "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a11", `{"kind":"system","id":"dispatch-outbox"}`

const blockOfMessage = `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
	values ($1::uuid, 'b1', 'n1', 1, 'paragraph', 'sum', 'Words.', now(), now())`

// writeNotice stores the outbox's notice about a role on an issue of the public project, with a block of its text.
func writeNotice(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPUB-1', 'DIRPUB', 1, 'open', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'DIRPUB-1', $2, 'Dispatch did not deliver 1 event.')`, markedNotice, noticeAuthor)
	changeRow(t, database, blockOfMessage, markedNotice)
	if held := storedKeys(t, database, "message_blocks", "t.message_id = '"+markedNotice+"'"); !strings.HasSuffix(held, " {*}") {
		t.Fatalf("the notice's block holds the keys %q, want the mark for readers of every project", held)
	}
}

// tablesForEveryProject are the tables of which a request reads a row that can hold the mark for readers of every project.
// A table whose rule no migration has installed gets it here.
func tablesForEveryProject(t *testing.T, database *Store) []string {
	t.Helper()
	var tables, unruled []string
	for name, markers := range RowSecurityClasses.reachableMarkers() {
		if !slices.Contains(markers, EveryProjectTarget) || RowSecurityClasses[name].Class == RowSecurityServer {
			continue
		}
		tables = append(tables, name)
		var ruled bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_policies where schemaname = 'public' and tablename = $1 and policyname = $2)`, name, RowSecurityPolicyName).Scan(&ruled); err != nil {
			t.Fatal(err)
		}
		if !ruled {
			unruled = append(unruled, name)
		}
	}
	slices.Sort(tables)
	slices.Sort(unruled)
	closing, err := RowSecurityClosingSQLForTest(unruled...)
	if err != nil {
		t.Fatalf("render the rules of %v: %v", unruled, err)
	}
	changeRow(t, database, closing)
	return tables
}

// plantForEveryProject stores a row of the public project with the mark. Its other columns hold any value of their type, so
// the table's checks are taken away: they say which words a column takes, and nothing about who reads the row.
func plantForEveryProject(t *testing.T, database *Store, name string) {
	t.Helper()
	const run = "7e000000-0000-4000-8000-000000000001"
	changeRow(t, database, `do $$ declare one record; begin
		for one in select conname from pg_constraint where conrelid = 'public.`+name+`'::regclass and contype = 'c' loop
			execute format('alter table public.`+name+` drop constraint %I', one.conname);
		end loop;
	end $$`)
	table := RowSecurityClasses[name]
	values := map[string]any{"target_owner_required": false, "target_parties": []string{}, table.TargetColumn(): EveryProjectTarget}
	if table.EachTarget {
		values[table.TargetColumn()] = []string{EveryProjectTarget}
	}
	if !table.TargetOnly {
		values[table.KeyColumn()] = directPublic
	}
	maps.Copy(values, map[string]map[string]any{"going_requests": {"id": run}, "going_request_posts": {"request_id": run}}[name])
	plant(t, database, name, values)
}

// TestARowForReadersOfEveryProjectIsReadByThem asks each table of the registry that can hold the mark. While nothing is
// private every full member sees every project. Once something is, a member whose list lacks a private project reads no such
// row, and nor does an agent whose list lacks one, although its person sees them all. A limited person never does, whatever
// projects are on their list. A project beside the mark opens the row to nobody else: it asks for both.
func TestARowForReadersOfEveryProjectIsReadByThem(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	tables := tablesForEveryProject(t, database)
	for _, name := range []string{"events", "graph_tuples", "message_blocks", "priority_tuples", "refs"} {
		if !slices.Contains(tables, name) {
			t.Errorf("the registry gives %s no mark for readers of every project, so this test says nothing about it", name)
		}
	}
	for _, name := range tables {
		plantForEveryProject(t, database, name)
	}
	reads := func(viewer Viewer, name string) (found bool) {
		t.Helper()
		table, role := RowSecurityClasses[name], ""
		if err := request.QueryRow(WithViewer(t.Context(), viewer), "select current_user::text, exists (select from public."+name+" t where "+
			table.holdsMarker("t."+table.TargetColumn(), []string{EveryProjectTarget})+")").Scan(&role, &found); err != nil || role != RequestRole {
			t.Fatalf("read %s as %q: %v", name, role, err)
		}
		return found
	}
	for _, state := range []struct {
		name, visibility string
		readers          map[string]Viewer
		others           map[string]Viewer
	}{
		{"with a private project", "private", map[string]Viewer{
			"a member who sees every project":                         {Person: "dave", Open: true, Sees: everyDirectProject},
			"an agent whose credential names the one private project": {Session: agentOfPublic, Open: true, Sees: everyDirectProject},
		}, map[string]Viewer{
			"a member who does not see the private project": {Person: "erin", Open: true, Sees: publicProjectAlone},
			// The viewer of an agent is open as its person is. The projects are those of its credential.
			"an agent of dave whose credential names the public project": {Person: "dave", Session: agentOfPublic, Open: true, Sees: publicProjectAlone},
			"a limited person with every project":                        {Person: "frank", Sees: everyDirectProject},
		}},
		{"with nothing private", "public", map[string]Viewer{
			"a member":                         {Person: "erin", Open: true, Sees: publicProjectAlone},
			"a member with no project in hand": {Person: "erin", Open: true},
		}, map[string]Viewer{
			"a limited person with every project": {Person: "frank", Sees: everyDirectProject},
		}},
	} {
		changeRow(t, database, `update projects set visibility = $1 where key = 'DIRPRIV'`, state.visibility)
		for _, name := range tables {
			for who, viewer := range state.readers {
				if !reads(viewer, name) {
					t.Errorf("%s, %s does not read the row of %s for readers of every project", state.name, who, name)
				}
			}
			for who, viewer := range state.others {
				if reads(viewer, name) {
					t.Errorf("%s, %s reads the row of %s for readers of every project", state.name, who, name)
				}
			}
		}
	}

	changeRow(t, database, `update projects set visibility = 'private' where key = 'DIRPRIV'`)
	for _, name := range tables {
		table := RowSecurityClasses[name]
		if !table.EachTarget {
			continue
		}
		for _, beside := range everyDirectProject {
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `update public.`+name+` set `+table.TargetColumn()+` = array['*', $1]`, beside)
				return err
			}); err != nil {
				t.Fatalf("add %s to the row of %s: %v", beside, name, err)
			}
			if reads(Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, name) {
				t.Errorf("a member who does not see the private project reads the row of %s with the mark and %s", name, beside)
			}
			if !reads(Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, name) {
				t.Errorf("a member who sees every project does not read the row of %s with the mark and %s", name, beside)
			}
		}
	}
}

// TestOnlyWhoSeesEveryProjectAnswersANoticeWithItsWords: an answer that quotes the notice holds its words, so it is for the
// same readers, and so is each block of it. The rules judge what a request writes too. messages has a rule of its own for the
// mark, so the block is also written alone, below an answer that the tables' owner has stored.
func TestOnlyWhoSeesEveryProjectAnswersANoticeWithItsWords(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	writeNotice(t, database)
	const answer = `insert into messages (issue_key, author, body, in_reply_to, replies_to_quote)
		values ('DIRPUB-1', jsonb_build_object('kind', 'user', 'id', $1::text), 'Seen.', $2::uuid, 'Dispatch did not deliver 1 event.') returning id::text`
	for _, row := range []struct {
		name   string
		viewer Viewer
		writes bool
	}{
		{"a member who sees every project", Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, true},
		{"a member who does not see the private project", Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, false},
		{"a limited person with every project", Viewer{Person: "frank", Sees: everyDirectProject}, false},
	} {
		ctx := WithViewer(t.Context(), row.viewer)
		var stored string
		if err := database.Pool.QueryRow(t.Context(), answer, row.viewer.Person, markedNotice).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		_, block := request.Exec(ctx, blockOfMessage, stored)
		whole := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			var written string
			if err := tx.QueryRow(ctx, answer, row.viewer.Person, markedNotice).Scan(&written); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, blockOfMessage, written)
			return err
		})
		for what, err := range map[string]error{"a block of an answer with the notice's words": block, "the whole answer": whole} {
			if row.writes && err != nil {
				t.Errorf("%s cannot write %s: %v", row.name, what, err)
			}
			if !row.writes && !refusedByPolicy(err) {
				t.Errorf("%s writes %s: %v, want it refused", row.name, what, err)
			}
		}
		if _, err := request.Exec(ctx, `insert into messages (issue_key, author, body) values ('DIRPUB-1', jsonb_build_object('kind', 'user', 'id', $1::text), 'A word.')`, row.viewer.Person); err != nil {
			t.Errorf("control: %s cannot write a message that quotes nothing: %v", row.name, err)
		}
	}
}

// TestOnlyAViewerOfEveryProjectCarriesTheirMark reads the list that the rules compare a row with. A session without a viewer
// has no project at all, and the mark of a row that nobody reads is in no list.
func TestOnlyAViewerOfEveryProjectCarriesTheirMark(t *testing.T) {
	t.Parallel()
	database, _ := openDirectPostStore(t)
	for _, state := range []struct {
		visibility string
		want       map[string]string
	}{
		{"private", map[string]string{"true DIRPUB,DIRPRIV": "*,DIRPRIV,DIRPUB", "true DIRPUB": "DIRPUB", "true ": "", "false DIRPUB,DIRPRIV": "DIRPRIV,DIRPUB", " DIRPUB,DIRPRIV": "DIRPRIV,DIRPUB", " ": ""}},
		{"public", map[string]string{"true DIRPUB,DIRPRIV": "*,DIRPRIV,DIRPUB", "true DIRPUB": "*,DIRPRIV,DIRPUB", "true ": "*,DIRPRIV,DIRPUB", "false DIRPUB,DIRPRIV": "DIRPRIV,DIRPUB", " ": ""}},
	} {
		changeRow(t, database, `update projects set visibility = $1 where key = 'DIRPRIV'`, state.visibility)
		for viewer, want := range state.want {
			open, sees, _ := strings.Cut(viewer, " ")
			var held string
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_open', $1, true), set_config('dispatch.viewer_sees', $2, true)`, open, sees); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), `select coalesce(string_agg(key, ',' order by key collate "C"), '') from unnest(public.dispatch_viewer_projects()) key`).Scan(&held)
			}); err != nil {
				t.Fatal(err)
			}
			if held != want {
				t.Errorf("with DIRPRIV %s, a viewer that is open %q with the keys %q has the projects %q, want %q", state.visibility, open, sees, held, want)
			}
		}
	}
}

// TestAReadLoginGetsNothingFromTheMark: a login that only reads the database is no request and has no viewer, and its rules
// ask for none. It may not ask for a viewer's projects, and the settings of one, which any login can write into its session,
// neither open nor close a row to it, whether or not a project is private.
func TestAReadLoginGetsNothingFromTheMark(t *testing.T) {
	t.Parallel()
	database, _ := openDirectPostStore(t)
	tables := tablesForEveryProject(t, database)
	for _, name := range tables {
		plantForEveryProject(t, database, name)
	}
	login := "rls_marks_" + randomDatabaseSuffix(t)
	type reader struct{ role, visibility string }
	for _, reader := range []reader{{readRole, "private"}, {LimitedReaderRole, "private"}, {readRole, "public"}, {LimitedReaderRole, "public"}} {
		role, private := reader.role, reader.visibility == "private"
		changeRow(t, database, `update row_security_switch set turned_on_at = null, seen_at = null`)
		changeRow(t, database, `update projects set visibility = $1 where key = 'DIRPRIV'`, reader.visibility)
		as := func(settings bool, read string) (found bool, err error) {
			t.Helper()
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			steps := []string{
				`create role ` + login + ` nologin nosuperuser nobypassrls`,
				`grant ` + role + ` to ` + login,
				`grant usage on schema public to ` + login,
				`grant select on projects, agent_sessions, comments, messages, ` + strings.Join(tables, ", ") + ` to ` + login,
				`grant execute on function public.` + readRulesOn + `(), public.` + readClosedOn + `() to ` + login,
				`grant ` + login + ` to current_user with set true, inherit false`,
			}
			if settings {
				steps = append(steps, `select set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', 'DIRPUB,DIRPRIV', true)`)
			}
			for _, step := range append(steps, `set local role `+login) {
				if _, err := tx.Exec(t.Context(), step); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
			}
			err = tx.QueryRow(t.Context(), read).Scan(&found)
			return found, err
		}
		for _, name := range tables {
			table := RowSecurityClasses[name]
			read := `select exists (select from public.` + name + ` t where ` + table.holdsMarker("t."+table.TargetColumn(), []string{EveryProjectTarget}) + `)`
			own, err := as(false, read)
			if refusedByPolicy(err) != (private && readLoginTables[name] != "") || err != nil && !refusedByPolicy(err) {
				t.Fatalf("with DIRPRIV %s a login of %s reads %s: %v", reader.visibility, role, name, err)
			}
			if name == "messages" && own == private {
				t.Errorf("with DIRPRIV %s a login of %s finds the marked message: %t, want it while nothing is private alone", reader.visibility, role, own)
			}
			if withSettings, refused := as(true, read); refusedByPolicy(refused) != refusedByPolicy(err) || withSettings != own {
				t.Errorf("with DIRPRIV %s a login of %s finds the marked row of %s with a viewer's settings: %t (%v), and without them: %t (%v)", reader.visibility, role, name, withSettings, refused, own, err)
			}
		}
		if _, err := as(true, `select '*' = any(public.dispatch_viewer_projects())`); !refusedByPolicy(err) {
			t.Errorf("a login of %s asks for a viewer's projects: %v, want it refused", role, err)
		}
	}
}
