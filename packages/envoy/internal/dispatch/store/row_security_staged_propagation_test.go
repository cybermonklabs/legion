package store

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestNewestSchemaPropagationFunctionsMatchFinalStageByteForByte(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)

	readDefinitions := func(t *testing.T, query func(sql string) (pgx.Rows, error)) map[string]string {
		t.Helper()
		rows, err := query(`select replace(p.proname::text, '_row_security_propagate', ''), pg_get_functiondef(p.oid)
			from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'
			order by p.proname`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		defs := map[string]string{}
		for rows.Next() {
			var name, def string
			if err := rows.Scan(&name, &def); err != nil {
				t.Fatal(err)
			}
			defs[name] = def
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return defs
	}

	installed := readDefinitions(t, func(sql string) (pgx.Rows, error) {
		return database.Pool.Query(ctx, sql)
	})
	if len(installed) == 0 {
		t.Fatal("newest schema holds no propagation functions")
	}

	renderInRolledBackTx := func(t *testing.T, classes RowSecurityList) map[string]string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		active := activePropagationTables(classes)
		rendered := map[string]bool{}
		for _, parent := range slices.Sorted(maps.Keys(classes)) {
			sql, err := classes.propagateSQL(parent, active)
			if err != nil {
				t.Fatalf("render %s propagation: %v", parent, err)
			}
			if sql == "" {
				continue
			}
			rendered[parent] = true
			if _, err := tx.Exec(ctx, propagationFunctionOnly(sql)); err != nil {
				t.Fatalf("install rendered %s propagation: %v", parent, err)
			}
		}
		defs := readDefinitions(t, func(sql string) (pgx.Rows, error) {
			return tx.Query(ctx, sql)
		})
		for name := range defs {
			if !rendered[name] {
				delete(defs, name)
			}
		}
		return defs
	}

	for _, stage := range []struct {
		name    string
		classes RowSecurityList
	}{
		{"final_composed", RowSecurityClasses},
	} {
		t.Run(stage.name, func(t *testing.T) {
			want := renderInRolledBackTx(t, stage.classes)
			if !maps.Equal(installed, want) {
				all := slices.Sorted(maps.Keys(installed))
				for name := range want {
					if !slices.Contains(all, name) {
						all = append(all, name)
					}
				}
				slices.Sort(all)
				for _, name := range all {
					if installed[name] != want[name] {
						t.Errorf("%s_row_security_propagate differs from newest schema\ninstalled:\n%s\nrendered:\n%s", name, installed[name], want[name])
					}
				}
			}
		})
	}

	t.Run("control_earlier_stages_differ_on_expected_parents", func(t *testing.T) {
		stage0 := renderInRolledBackTx(t, beforeRetainedRegistry())
		stage1 := renderInRolledBackTx(t, contentRetainedCommentMarksRegistry())
		diffNames := func(left, right map[string]string) []string {
			var names []string
			for name := range left {
				if left[name] != right[name] {
					names = append(names, name)
				}
			}
			for name := range right {
				if _, ok := left[name]; !ok {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			return names
		}
		if got, want := diffNames(stage0, stage1), []string{"comments"}; !slices.Equal(got, want) {
			t.Errorf("Stage 0 vs Stage 1 propagation diff = %v, want %v", got, want)
		}
		if got, want := diffNames(stage1, installed), []string{"agent_sessions", "artifacts", "asks", "comments", "delivery_pull_requests", "graph_nodes", "messages", "pull_request_heads", "pull_request_item_heads", "pull_request_items"}; !slices.Equal(got, want) {
			t.Errorf("Stage 1 vs newest propagation diff = %v, want %v", got, want)
		}
		if got, want := diffNames(stage0, installed), []string{"agent_sessions", "artifacts", "asks", "comments", "delivery_pull_requests", "graph_nodes", "messages", "pull_request_heads", "pull_request_item_heads", "pull_request_items"}; !slices.Equal(got, want) {
			t.Errorf("Stage 0 vs newest propagation diff = %v, want %v", got, want)
		}
	})
}

func TestContentMigrationPrefixesPreserveQueuedProtectionAndMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	const (
		document = "93000000-0000-4000-8000-000000000001"
		ask      = "93000000-0000-4000-8000-000000000002"
		comment  = "93000000-0000-4000-8000-000000000003"
		message  = "93000000-0000-4000-8000-000000000004"
	)

	seedFixture := func(t *testing.T, database *Store) ([]int64, string) {
		t.Helper()
		for _, project := range []string{"PREFIXA", "PREFIXB", "PREFIXC", "COPY"} {
			changeRow(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'carol')`, project)
		}
		changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
			values ('PREFIXA-1', 'PREFIXA', 1, 'Prefix queue A', 'U', '{"kind":"user","id":"carol"}'),
			       ('PREFIXB-1', 'PREFIXB', 1, 'Prefix queue B', 'V', '{"kind":"user","id":"carol"}'),
			       ('PREFIXC-1', 'PREFIXC', 1, 'Prefix queue C', 'W', '{"kind":"user","id":"carol"}')`)
		changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1, 'PREFIXA', 'prefix.md', 'Prefix', 'doc', '{"kind":"user","id":"carol"}')`, document)
		changeRow(t, database, `insert into document_search (artifact_id, number, created_at, search)
			values ($1, 1, now(), to_tsvector('simple', 'prefix document'))`, document)
		changeRow(t, database, `insert into asks (id, issue_key, author, question)
			values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix question?')`, ask)
		changeRow(t, database, `insert into comments (id, issue_key, author, body, copied_project_keys)
			values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix comment', '{COPY}')`, comment)
		changeRow(t, database, `insert into messages (id, issue_key, author, body)
			values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix message')`, message)
		var ids []int64
		var kinds string
		if err := database.Pool.QueryRow(ctx, `select array_agg(id order by id), string_agg(kind, ',' order by kind)
			from search_term_queue where kind <> 'issue' or issue_key = 'PREFIXA-1'`).Scan(&ids, &kinds); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 5 || kinds != "ask,comment,document,issue,message" {
			t.Fatalf("writer triggers queued ids=%v kinds=%q, want one row of each searchable kind", ids, kinds)
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(jsonb_build_array(id, xid::text, kind, issue_key, artifact_id, item_id, old_search::text) order by id)::text
			from search_term_queue where id = any($1::bigint[])`, ids).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return ids, held
	}

	queueIdentity := func(t *testing.T, database *Store, ids []int64, protection bool) string {
		t.Helper()
		expression := `jsonb_build_array(id, xid::text, kind, issue_key, artifact_id, item_id, old_search::text)`
		if protection {
			expression = "to_jsonb(q)"
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(`+expression+` order by id)::text
			from search_term_queue q where id = any($1::bigint[])`, ids).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}

	markSequence := func(t *testing.T, database *Store, issueKey string) int64 {
		t.Helper()
		var sequence int64
		if err := database.Pool.QueryRow(ctx, `select seq from comment_list_marks where comment_id = $1 and issue_key = $2`, comment, issueKey).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}

	markReadForIssue := func(t *testing.T, database *Store, issueKey, projects, person string, full bool, want int) {
		t.Helper()
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true),
				set_config('dispatch.viewer_person', $2, true), set_config('dispatch.viewer_open', $3, true)`,
				projects, person, fmt.Sprint(full)); err != nil {
				return err
			}
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from comment_list_marks where comment_id = $1 and issue_key = $2`, comment, issueKey).Scan(&count); err != nil {
				return err
			}
			if count != want {
				t.Errorf("mark %s reader projects=%s person=%s full=%t sees %d, want %d", issueKey, projects, person, full, count, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	checkCommentQueue := func(t *testing.T, database *Store, ids []int64, wantProject, wantReader string, policiesEnabled, retained bool) {
		t.Helper()
		var gotProject string
		var gotReader *string
		if err := database.Pool.QueryRow(ctx, `select project_key, reader_person from search_term_queue
			where id = any($1::bigint[]) and kind = 'comment'`, ids).Scan(&gotProject, &gotReader); err != nil {
			t.Fatal(err)
		}
		actualReader := ""
		if gotReader != nil {
			actualReader = *gotReader
		}
		if gotProject != wantProject || actualReader != wantReader {
			t.Errorf("queued comment protection=(%q, %q), want (%q, %q)", gotProject, actualReader, wantProject, wantReader)
		}
		if retained {
			var targets []string
			if err := database.Pool.QueryRow(ctx, `select target_project_keys from search_term_queue
				where id = any($1::bigint[]) and kind = 'comment'`, ids).Scan(&targets); err != nil || !slices.Equal(targets, []string{"COPY"}) {
				t.Errorf("retained queued targets=%v (%v), want [COPY]", targets, err)
			}
		}
		if !policiesEnabled {
			return
		}
		for _, viewer := range []struct {
			person, projects string
			open             bool
			want             int
		}{
			{wantReader, wantProject + ",COPY", false, 1},
			{wantReader, "COPY", false, 0},
			{"nobody", wantProject + ",COPY", true, 0},
			{"", "", false, 0},
			{wantReader, "PREFIXA,PREFIXB,PREFIXC,COPY", true, 1},
		} {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true),
					set_config('dispatch.viewer_sees', $2, true), set_config('dispatch.viewer_open', $3, true),
					set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_session', '', true)`,
					viewer.person, viewer.projects, fmt.Sprint(viewer.open)); err != nil {
					return err
				}
				var count int
				if err := tx.QueryRow(ctx, `select count(*) from search_term_queue where id = any($1::bigint[]) and kind = 'comment'`, ids).Scan(&count); err != nil {
					return err
				}
				if count != viewer.want {
					t.Errorf("queue viewer=%q projects=%q open=%t read %d, want %d", viewer.person, viewer.projects, viewer.open, count, viewer.want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("staged_propagation_prefixes", func(t *testing.T) {
		t.Parallel()
		database := openMigratedTestStore(t, 20261225193612)
		legacy, legacyIdentity := seedFixture(t, database)

		stages := []struct {
			version         int
			issueKey        string
			project         string
			reader          string
			policiesEnabled bool
		}{
			{20261225193612, "PREFIXB-1", "PREFIXB", "dave", false},
			{20261225193641, "PREFIXA-1", "PREFIXA", "carol", true},
			{20261225231127, "PREFIXB-1", "PREFIXB", "dave", true},
			{20261226000501, "PREFIXA-1", "PREFIXA", "carol", true},
			{20261226000502, "PREFIXB-1", "PREFIXB", "dave", true},
		}

		previous := 20261225193612
		for _, stage := range stages {
			if !t.Run(fmt.Sprint(stage.version), func(t *testing.T) {
				files, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", stage.version))
				if err != nil || len(files) != 1 {
					t.Fatalf("required committed stage %d has files=%v (%v)", stage.version, files, err)
				}
				if stage.version > previous {
					migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
						return candidate > previous && candidate <= stage.version
					})
				}
				// Move project via issue_key, then update reader_person on its own to prove protection-only propagation preserves seq.
				changeRow(t, database, `update comments set issue_key = $1 where id = $2`, stage.issueKey, comment)
				seqBeforeReader := markSequence(t, database, stage.issueKey)
				changeRow(t, database, `update comments set reader_person = $1 where id = $2`, stage.reader, comment)

				retainedMarkWant(t, database, comment, stage.issueKey, stage.project, []string{"COPY"}, stage.reader)
				if got := markSequence(t, database, stage.issueKey); got != seqBeforeReader {
					t.Errorf("reader-only propagation changed mark sequence %d -> %d", seqBeforeReader, got)
				}
				if stage.policiesEnabled {
					markReadForIssue(t, database, stage.issueKey, stage.project+",COPY", stage.reader, false, 1)
					markReadForIssue(t, database, stage.issueKey, stage.project, stage.reader, false, 0)
					markReadForIssue(t, database, stage.issueKey, "COPY", stage.reader, false, 0)
					markReadForIssue(t, database, stage.issueKey, stage.project+",COPY", "nobody", true, 0)
				}
				checkCommentQueue(t, database, legacy, stage.project, stage.reader, stage.policiesEnabled, false)
				if got := queueIdentity(t, database, legacy, false); got != legacyIdentity {
					t.Errorf("protection-only maintenance changed queued identities or vectors\nbefore: %s\nafter: %s", legacyIdentity, got)
				}
			}) {
				return
			}
			previous = stage.version
		}

		// Advance to 20261226000503: retained search maintenance swaps propagation off search_term_queue.
		migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
			return candidate > previous && candidate <= 20261226000503
		})

		// Move comment to PREFIXA-1 with reader carol and queue a fresh retained row.
		changeRow(t, database, `update comments set issue_key = 'PREFIXA-1', reader_person = 'carol' where id = $1`, comment)
		changeRow(t, database, `update comments set body = body || ' retained' where id = $1`, comment)
		var retainedID int64
		if err := database.Pool.QueryRow(ctx, `select max(id) from search_term_queue where kind = 'comment' and item_id = $1`, comment).Scan(&retainedID); err != nil {
			t.Fatal(err)
		}
		retained := []int64{retainedID}
		captured := queueIdentity(t, database, retained, true)

		// Change both project (via issue_key) and reader_person: mark carries the change, queued row keeps what was true when queued.
		changeRow(t, database, `update comments set issue_key = 'PREFIXC-1' where id = $1`, comment)
		seqBeforeReader := markSequence(t, database, "PREFIXC-1")
		changeRow(t, database, `update comments set reader_person = 'dave' where id = $1`, comment)

		retainedMarkWant(t, database, comment, "PREFIXC-1", "PREFIXC", []string{"COPY"}, "dave")
		if got := markSequence(t, database, "PREFIXC-1"); got != seqBeforeReader {
			t.Errorf("reader-only propagation at 000503 changed mark sequence %d -> %d", seqBeforeReader, got)
		}
		markReadForIssue(t, database, "PREFIXC-1", "PREFIXC,COPY", "dave", false, 1)
		markReadForIssue(t, database, "PREFIXC-1", "PREFIXC,COPY", "carol", true, 0)

		checkCommentQueue(t, database, retained, "PREFIXA", "carol", true, true)
		if got := queueIdentity(t, database, retained, true); got != captured {
			t.Errorf("later protection changes altered a retained queue capture\nbefore: %s\nafter: %s", captured, got)
		}
		// Legacy row also stays frozen at what it held before 000503 (PREFIXB, dave).
		checkCommentQueue(t, database, legacy, "PREFIXB", "dave", false, false)
	})

	t.Run("control_old_passesTo_reading_final_registry_fails_earlier_stages", func(t *testing.T) {
		t.Parallel()
		database := openMigratedTestStore(t, 20261225193641)
		legacy, _ := seedFixture(t, database)

		// Simulate the buggy passesTo (reading final RowSecurityClasses instead of Stage 0):
		// install final-stage comments_row_security_propagate (omitting both comment_list_marks and search_term_queue).
		finalClasses := beforeSessionTuples(contentFinalRegistry())
		buggyProp, err := finalClasses.propagateSQL("comments", activePropagationTables(finalClasses))
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, propagationFunctionOnly(buggyProp))

		changeRow(t, database, `update comments set reader_person = 'carol' where id = $1`, comment)
		var markReader *string
		if err := database.Pool.QueryRow(ctx, `select reader_person from comment_list_marks where comment_id = $1 and issue_key = 'PREFIXA-1'`, comment).Scan(&markReader); err != nil {
			t.Fatal(err)
		}
		if markReader != nil && *markReader == "carol" {
			t.Fatal("control expected buggy final-stage propagation to leave comment_list_marks reader_person stale")
		}

		changeRow(t, database, `update comments set issue_key = 'PREFIXB-1' where id = $1`, comment)
		var queuedProject string
		var queuedReader *string
		if err := database.Pool.QueryRow(ctx, `select project_key, reader_person from search_term_queue where id = any($1::bigint[]) and kind = 'comment'`, legacy).Scan(&queuedProject, &queuedReader); err != nil {
			t.Fatal(err)
		}
		if queuedProject == "PREFIXB" || (queuedReader != nil && *queuedReader == "carol") {
			t.Fatalf("control expected buggy final-stage propagation to leave search_term_queue stale, got (%q, %v)", queuedProject, queuedReader)
		}
	})
}
