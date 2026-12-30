package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const sessionFileOwner = "conversation"

var (
	sessionFileOutsider = Viewer{Open: true, Person: "erin", Sees: []string{"SEEDA", "SEEDB"}}
	sessionFileMember   = Viewer{Open: true, Person: "erin", Sees: []string{"SEEDA", "SEEDB", "PA"}}
	sessionFileEvery    = Viewer{Open: true, Person: "erin", EveryProject: true, Sees: []string{"SEEDA", "SEEDB", "PA"}}
	sessionFileSession  = Viewer{Open: true, Session: sessionFileOwner, SessionProven: true, Sees: []string{"SEEDA", "SEEDB"}}
)

// The seed makes no message about an undelivered notice, so the way back from a notice to a message is left out.
func sessionFileDependants() []string {
	reached := map[string]bool{"artifacts": true}
	for changed := true; changed; {
		changed = false
		for name, class := range RowSecurityClasses {
			if reached[name] || !class.Undecided {
				continue
			}
			if slices.ContainsFunc(RowSecurityClasses.undecidedSources(name), func(source RowSecurityParent) bool {
				return reached[source.Table] && (name != "messages" || source.Table != "outbox_role_undelivered_notes")
			}) {
				reached[name], changed = true, true
			}
		}
	}
	return slices.Sorted(maps.Keys(reached))
}

func sessionFileSeedOverrides(table string) map[string]string {
	const (
		issue   = `'KEYCASE-1'`
		file    = `(select id from artifacts order by id limit 1)`
		fileKey = `(select ref_key from artifacts order by id limit 1)`
		comment = `(select id from comments order by id limit 1)`
		ask     = `(select id from asks order by id limit 1)`
	)
	row := conversationSeedOverrides(table)
	maps.Copy(row, map[string]map[string]string{
		"asks":                     {"issue_key": "null", "artifact_id": file},
		"comments":                 {"issue_key": "null", "artifact_id": file},
		"comment_list_marks":       {"issue_key": "null", "artifact_id": file},
		"comment_watermarks":       {"issue_key": "null", "artifact_id": file},
		"question_owner_revisions": {"issue_key": "null", "artifact_id": file},
		"definitions":              {"writer": "null", "agent_question": "null", "agent_answer": "null", "agent_answered_at": "null"},
		"events":                   {"issue_key": "null", "artifact_id": file},
		"messages": {"issue_key": "null", "target": "'person:dave'", "author": `'{"kind":"system","id":"dispatch-reviewer"}'`,
			"body": "'Write ' || " + ask + "::text || ' again, so that it is clear'"},
		"comment_deliveries":     {"comment_id": comment, "target": "'person:dave'", "delivery": "'btw'", "state": "'sent'", "error": "null", "error_author": "null"},
		"delivery_intents":       {"post_kind": "'comment'", "post_id": comment},
		"kept_delivery_expiries": {"post_kind": "'comment'", "post_id": comment},
		"going_request_posts":    {"comment_id": comment, "message_id": "null"},
		"request_keys":           {"source_relation": "'artifacts'", "source_id": file + "::text"},
		"write_suggestions":      {"source_kind": "'ask'", "source_issue_key": "null", "source_artifact_id": file, "source_ask_id": ask},
		"search_items":           {"kind": "'document'", "id": file + "::text"},
		"search_text_versions":   {"kind": "'comment'", "id": comment + "::text", "event_seq": "1", "project_key": "''"},
		"refs":                   {"from_kind": "'artifact'", "from_id": file + "::text", "to_kind": "'issue'", "to_id": issue},
		"message_block_refs":     {"to_kind": "'artifact'", "to_id": fileKey},
		"workflow_tuples":        {"to_kind": "'artifact'", "to_id": fileKey, "kind": "'mentions'"},
		"outbox_role_undelivered_notes": {"event_id": "(select id from events order by id limit 1)", "issue_key": issue, "artifact_id": file,
			"message_id": "null", "posted_at": "null"},
	}[table])
	return row
}

func projectFileSeedOverrides(table string) map[string]string {
	const session = `{"kind":"session","id":"` + sessionFileOwner + `","proven":true}`
	row := sessionFileSeedOverrides(table)
	maps.Copy(row, map[string]map[string]string{
		"artifacts":         {"project_key": "'SEEDA'", "session_id": "null", "issue_key": "'KEYCASE-1'", "role": "'plan'", "created_by": "'" + session + "'"},
		"artifact_versions": {"authors": "'[" + session + "]'"},
		"artifact_reviews":  {"actor": "'" + session + "'"},
		"asks":              {"author": "'" + session + "'"},
		"comments":          {"author": "'" + session + "'"},
		"events":            {"actor": "'" + session + "'"},
		"messages":          {"issue_key": "'KEYCASE-1'", "target": "null", "author": "'" + session + "'", "body": "'words'"},
		"definitions": {"writer": "'" + sessionFileOwner + "'", "agent_question": "'a question'", "agent_answer": "'an answer'",
			"agent_answered_at": "'2026-01-02'"},
	}[table])
	return row
}

func seedFileAndDependants(t *testing.T, database *Store, overrides func(string) map[string]string) {
	t.Helper()
	seedContentProjects(t, database)
	seedContentRows(t, database, sessionFileDependants(), overrides)
	changeRow(t, database, `update messages set broadcast_id = (select id from broadcasts order by id limit 1), broadcast_position = 1`)
	for _, statement := range []string{
		`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'artifact', ref_key, 'artifact', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0 from artifacts on conflict (kind, id) do nothing`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'artifact', ref_key, 'mentions', 'issue', 'KEYCASE-1', now(), '{"kind":"user","id":"carol"}', 0 from artifacts`,
		`insert into embeddings (kind, id, text_snapshot, content_hash)
			select 'document_block', id::text || '#seed-1', 'words', 'digest' from artifacts on conflict (kind, id) do nothing`,
	} {
		changeRow(t, database, statement)
	}
}

func sessionFileRowSQL(t *testing.T, database *Store, name string) string {
	t.Helper()
	keys, err := sessionUsePrimaryKey(t.Context(), database.Pool, name)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		return "'the only row'::text"
	}
	return sessionUseKeySQL(keys, "t") + "::text"
}

func sessionFileRows(t *testing.T, database *Store, condition string) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	for _, name := range sessionFileDependants() {
		rows, err := database.Pool.Query(t.Context(), `select `+sessionFileRowSQL(t, database, name)+` from public.`+name+` t where `+condition)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(found) != 0 {
			held[name] = found
		}
	}
	return held
}

func withoutSessionFileRows(held map[string][]string) []string {
	return slices.DeleteFunc(sessionFileDependants(), func(name string) bool { return len(held[name]) != 0 })
}

func requireSessionFileRead(t *testing.T, database *Store, when string, viewer Viewer, held map[string][]string, readable bool) {
	t.Helper()
	named := map[string]string{}
	for name := range held {
		named[name] = sessionFileRowSQL(t, database, name)
	}
	readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
		for _, name := range slices.Sorted(maps.Keys(held)) {
			var granted bool
			if err := tx.QueryRow(t.Context(), `select has_table_privilege('public.' || $1::text, 'select')`, name).Scan(&granted); err != nil {
				t.Fatal(err)
			}
			if !granted || RowSecurityClasses[name].Class == RowSecurityServer {
				t.Logf("no request reads %s by a policy of its own", name)
				continue
			}
			want := 0
			if readable {
				want = len(held[name])
			}
			var read int
			if err := tx.QueryRow(t.Context(), `select count(*) from public.`+name+` t where `+named[name]+` = any($1::text[])`, held[name]).Scan(&read); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if read != want {
				t.Errorf("%s, reader %+v reads %d rows of %s, want %d", when, viewer, read, name, want)
			}
		}
	})
}

func TestEveryRowThatComesFromASessionsFileWaitsForTheSession(t *testing.T) {
	t.Parallel()
	for _, session := range []struct {
		name     string
		projects []string
		sealed   bool
	}{
		{name: "a session that uses no private project"},
		{name: "a session that uses a private project", projects: []string{"PA"}},
		{name: "a sealed session that used a private project", projects: []string{"PA"}, sealed: true},
	} {
		t.Run(session.name, func(t *testing.T) {
			t.Parallel()
			database := waitingWorkStore(t)
			recordEvidenceOwn(t, database, personalEvidence(sessionFileOwner, session.projects...))
			condition := SessionUseUndecidedSQL("t")
			if session.sealed {
				waitingSeal(t, database, sessionFileOwner)
				condition = "'PA' = any(t.target_project_keys)"
			}
			seedFileAndDependants(t, database, sessionFileSeedOverrides)
			held := sessionFileRows(t, database, condition)
			if missed := withoutSessionFileRows(held); len(missed) != 0 {
				t.Errorf("no row of %q takes anything from the session of its file", missed)
			}
			requireSessionFileRead(t, database, "once stored", sessionFileOutsider, held, false)
			requireSessionFileRead(t, database, "once stored", sessionFileMember, held, session.sealed)
			requireSessionFileRead(t, database, "once stored", sessionFileEvery, held, true)
			if session.sealed {
				return
			}
			requireSessionFileRead(t, database, "once stored", sessionFileSession, held, true)

			waitingSeal(t, database, sessionFileOwner)
			for range workStepsAtMost {
				if waitingStep(t, database) == 0 {
					break
				}
			}
			if left := sessionFileRows(t, database, condition); len(left) != 0 {
				t.Errorf("rows of %q still wait after the seal", slices.Sorted(maps.Keys(left)))
			}
			requireSessionFileRead(t, database, "after the seal", sessionFileOutsider, held, len(session.projects) == 0)
			requireSessionFileRead(t, database, "after the seal", sessionFileMember, held, true)
		})
	}
}

func TestTheFileCheckFindsADependantWithoutItsEdge(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	blocks := classes["document_blocks"]
	blocks.Targets = slices.DeleteFunc(blocks.Targets, func(edge RowSecurityParent) bool { return edge.Table == "artifacts" })
	classes["document_blocks"] = blocks
	stamp, err := classes.stampSQL("document_blocks")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	recordEvidenceOwn(t, database, personalEvidence(sessionFileOwner))
	seedFileAndDependants(t, database, sessionFileSeedOverrides)
	if missed := withoutSessionFileRows(sessionFileRows(t, database, SessionUseUndecidedSQL("t"))); !slices.Equal(missed, []string{"document_blocks"}) {
		t.Errorf("the check finds %q without anything from the session of its file, want document_blocks alone", missed)
	}
}

func TestAProjectsFileTakesNothingFromTheSessionsThatWroteOnIt(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence(sessionFileOwner))
	seedFileAndDependants(t, database, projectFileSeedOverrides)
	if held := sessionFileRows(t, database, SessionUseUndecidedSQL("t")); len(held) != 0 {
		t.Errorf("rows of %q wait for a session that wrote on a project's file", slices.Sorted(maps.Keys(held)))
	}
	if lines := evidenceSQL(t, database, `select count(*)::text from session_use_waiting`); lines != "0" {
		t.Errorf("%s rows have a waiting line, want 0", lines)
	}
	for _, table := range []string{"artifacts", "artifact_versions", "comments", "asks"} {
		if read := eventSessionRequestCount(t, database, sessionFileOutsider, `select count(*) from public.`+table); read != 1 {
			t.Errorf("a full member reads %d rows of %s, want 1", read, table)
		}
	}

	editStoredFunction(t, database, "a file whose session is not asked for", functionEdit{`public.artifacts_session_origins(jsonb, text[])`,
		`(t.session_id is not null) and (`, `(true) and (`})
	changeRow(t, database, `insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
		values ('SEEDA', 'KEYCASE-1', 'second', 'second', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text, 'proven', true))`, sessionFileOwner)
	if held := sessionFileRows(t, database, SessionUseUndecidedSQL("t")); len(held["artifacts"]) != 1 {
		t.Errorf("without the question for the file's session, %d project files wait, want 1", len(held["artifacts"]))
	}
}

func storeLongFile(t *testing.T, database *Store, file, slug, session string, blocks int) {
	t.Helper()
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, $3, $3, 'doc', jsonb_build_object('kind', 'session', 'id', $2::text, 'proven', true))`, file, session, slug)
	storeOwnedFileVersion(t, database, file, session, 1)
	changeRow(t, database, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
		select file.id, 'b' || n, file.ref_key || '#b' || n, 'paragraph', 'digest', 'old words', 1, now(), n
		from artifacts file cross join generate_series(1, $2::int) n where file.id = $1`, file, blocks)
}

func storeOwnedFileVersion(t *testing.T, database *Store, file, session string, number int, settings ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, setting := range settings {
			if _, err := tx.Exec(t.Context(), setting); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, 'words', jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $3::text, 'proven', true)))`, file, number, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func readLongFile(t *testing.T, database *Store, viewer Viewer, file string) (files, blocks int) {
	t.Helper()
	return eventSessionRequestCount(t, database, viewer, `select count(*) from artifacts where id = $1::uuid`, file),
		eventSessionRequestCount(t, database, viewer, `select count(*) from document_blocks where artifact_id = $1::uuid`, file)
}

func requireLongFile(t *testing.T, database *Store, viewer Viewer, file string, wantFiles, wantBlocks int) {
	t.Helper()
	if files, blocks := readLongFile(t, database, viewer, file); files != wantFiles || blocks != wantBlocks {
		t.Errorf("reader %+v reads the file %s %d times with %d blocks, want %d with %d", viewer, file, files, blocks, wantFiles, wantBlocks)
	}
}

func TestALongOldFileIsMissedUntilItsLastBlockWaits(t *testing.T) {
	t.Parallel()
	const file, blocks = "77000000-0000-4000-8000-000000000001", 2*sessionUsePropagationRows + 50
	database := openWorkStore(t, "PA")
	recordEvidenceOwn(t, database, personalEvidence("file-owner"))
	storeLongFile(t, database, file, "long", "file-owner", blocks)
	activateWaitingRules(t, database)
	requireLongFile(t, database, waitingOutsider, file, 1, blocks)

	work := openedWork("PA")
	work.brokerConfigured = true
	if step := finishWork(t, database, work); step.Missing != SessionUseMissingDeciding {
		t.Errorf("beside blocks without a mark the finished walk misses %q, want %q", step.Missing, SessionUseMissingDeciding)
	}
	requireEveryTableMarkedDone(t, database)
	requireLongFile(t, database, waitingOutsider, file, 0, blocks)

	partly := false
	for range workStepsAtMost {
		moved, err := database.stepSessionUse(WithSystemWork(t.Context()), func(tx pgx.Tx) (int, error) { return stepSessionUsePropagation(t.Context(), tx) })
		if err != nil {
			t.Fatal(err)
		}
		if moved == 0 {
			break
		}
		if _, left := readLongFile(t, database, waitingOutsider, file); left != 0 && left != blocks {
			partly = true
			requireWorkMissing(t, database, work, SessionUseMissingDeciding)
		}
	}
	if !partly {
		t.Error("no step left the blocks partly marked, so nothing was asked between two batches")
	}
	requireWorkMissing(t, database, work, SessionUseNothingMissing)
	requireLongFile(t, database, waitingOutsider, file, 0, 0)
	requireLongFile(t, database, provenSession("file-owner"), file, 1, blocks)
}

func TestANewVersionAfterAPrivateUseHidesTheWholeFileAtOnce(t *testing.T) {
	t.Parallel()
	const (
		whole, left = "77000000-0000-4000-8000-000000000002", "77000000-0000-4000-8000-000000000003"
		blocks      = sessionUsePropagationRows + 50
	)
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("file-owner"))
	waitingSeal(t, database, "file-owner")
	storeLongFile(t, database, whole, "whole", "file-owner", blocks)
	storeLongFile(t, database, left, "left", "file-owner", blocks)
	recordEvidenceOwn(t, database, personalEvidence("file-owner", "PA"))
	requireLongFile(t, database, waitingOutsider, whole, 1, blocks)
	requireLongFile(t, database, waitingOutsider, left, 1, blocks)
	queued := func() string {
		t.Helper()
		return evidenceSQL(t, database, `select count(*)::text from session_use_propagation`)
	}

	storeOwnedFileVersion(t, database, whole, "file-owner", 2)
	requireLongFile(t, database, waitingOutsider, whole, 0, 0)
	requireLongFile(t, database, waitingMember, whole, 1, blocks)
	if read := eventSessionRequestCount(t, database, waitingOutsider, `select count(*) from artifact_versions where artifact_id = $1::uuid and number = 2`, whole); read != 0 {
		t.Errorf("a full member outside reads the new version %d times, want 0", read)
	}
	if rows := queued(); rows != "0" {
		t.Errorf("the request left %s rows in the queue, want 0", rows)
	}

	storeOwnedFileVersion(t, database, left, "file-owner", 2, boundSessionUse)
	requireLongFile(t, database, waitingOutsider, left, 0, blocks)
	if rows := queued(); rows == "0" {
		t.Error("a write that may leave rows to the queue left none, so the request's empty queue proves nothing")
	}
}
