//go:build testhooks

package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestMigratedContentStampsOldWritersAndRefusesMissingParents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('ALPHA-1', '{"kind":"user","id":"carol"}', 'old writer')`)
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from messages where body = 'old writer'`).Scan(&project); err != nil || project != "ALPHA" {
		t.Fatalf("old writer project = %q (%v), want ALPHA", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into messages (issue_key, author, body) values ('MISSING-1', '{"kind":"user","id":"carol"}', 'missing parent')`); err == nil {
		t.Fatal("a writer naming a missing issue was accepted")
	}
}

func TestGoingStoredContentRefusesMissingRequestsAndPlanRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, statement := range []string{
		`insert into going_request_sources (request_id, kind, item_id)
			values ('99000000-0000-4000-8000-000000000001', 'issue', 'MISSING-1')`,
		`insert into going_plan_landings (run_id, plan, row, step, call, answer)
			values ('99000000-0000-4000-8000-000000000001', 1, 0, 1, 1, '{"ok":true}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
			t.Errorf("missing Going parent returned %v, want foreign_key_violation", err)
		}
	}
}

func TestMigratedQuotesKeepSourceProtectionInEventsAndDeliveries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	const source = "11111111-1111-4111-8111-111111111111"
	const reply = "22222222-2222-4222-8222-222222222222"
	changeRow(t, database, `insert into messages (id, author, target, body) values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'source')`, source)
	changeRow(t, database, `insert into messages (id, author, target, body, in_reply_to, replies_to_quote) values ($1, '{"kind":"session","id":"writer","project":"BETA"}', 'session:recipient', 'reply', $2, 'source')`, reply, source)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, reply)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.created', '{"kind":"session","id":"writer","project":"BETA"}', jsonb_build_object('id', $1::text), false, 1)`, reply)
	for _, statement := range []string{
		`select target_project_keys from messages where id = '` + reply + `'`,
		`select target_project_keys from message_deliveries where message_id = '` + reply + `'`,
		`select target_project_keys from events where type = 'message.created'`,
	} {
		var targets []string
		if err := database.Pool.QueryRow(ctx, statement).Scan(&targets); err != nil || !slices.Equal(targets, []string{"ALPHA"}) {
			t.Fatalf("%s: targets = %v (%v), want [ALPHA]", statement, targets, err)
		}
	}
}

func TestLiveTargetReplacementDropsOldProjectAndKeepsCopiedSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, key := range []string{"HOME", "ALPHA", "BETA", "COPY"} {
		plant(t, database, "projects", map[string]any{"key": key})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	changeRow(t, database, `insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_project_key, copied_project_keys)
		values ('issue', 'HOME-1', 'user', 'carol', 'related', 1, 'project', 'ALPHA', 'ALPHA', '{COPY}')`)
	changeRow(t, database, `update write_suggestions set suggested_id = 'BETA', suggested_project_key = 'BETA'`)
	var targets []string
	if err := database.Pool.QueryRow(context.Background(), `select target_project_keys from write_suggestions`).Scan(&targets); err != nil || !slices.Equal(targets, []string{"BETA", "COPY"}) {
		t.Fatalf("live target replacement retained %v (%v), want [BETA COPY]", targets, err)
	}
}

// A person asks from a page, and names an issue. The request takes both as they come, so the run can stand on a page of one
// project and name an issue of another.
func TestARunBelongsToItsPageAndToTheIssueThatItNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	for _, run := range []struct{ context, keys string }{
		{`{"project":"SHUT","issue":"SEEN-1"}`, `{"project_key":"SEEN","target_project_keys":["SHUT"]}`},
		{`{"project":"SEEN","issue":"SHUT-1"}`, `{"project_key":"SHUT","target_project_keys":["SEEN"]}`},
		{`{"project":"SHUT"}`, `{"project_key":"SHUT","target_project_keys":["SHUT"]}`},
	} {
		var asked string
		facts.Row(t, database.Pool, &asked, `insert into going_runs (id, author_login, words, context)
			values (gen_random_uuid(), 'carol', 'what is late?', $1) returning id::text`, run.context)
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(r) from going_runs r where r.id = $1::uuid`, asked), run.keys)
	}
}

// The event of a child stands on the parent and names the child, so it shows something of both. A writer who may not see the
// parent stores it with the same keys.
func TestTheEventOfAChildBelongsToTheParentToo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
		for number, issue := range []string{"-1", "-2"} {
			plant(t, database, "issues", map[string]any{"key": project + issue, "project_key": project, "number": number + 1})
		}
	}
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	event := classes["events"]
	event.EveryProjectReader = false
	classes["events"] = event
	readers := []struct {
		name, projects string
		open, both     bool
	}{
		{name: "a full member outside SHUT", projects: "{SEEN}", open: true},
		{name: "a limited member of SEEN", projects: "{SEEN}"},
		{name: "a full member of both", projects: "{SEEN,SHUT}", open: true, both: true},
		{name: "a limited member of both", projects: "{SEEN,SHUT}", both: true},
	}
	reads := func(t *testing.T, id int64, projects string, open bool) bool {
		t.Helper()
		predicate, err := RowSecurityPredicate(classes, "events", "t", RowSecurityViewer{
			Projects: quoteLiteral(projects) + "::text[]", Open: strconv.FormatBool(open), Parties: "'{}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var admitted bool
		if err := database.Pool.QueryRow(t.Context(), `select (`+predicate+`) is true from events t where t.id = $1`, id).Scan(&admitted); err != nil {
			t.Fatal(err)
		}
		return admitted
	}
	seq := 0
	write := func(t *testing.T, kind, parent, child string) (id int64) {
		t.Helper()
		seq++
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_open', 'false', true), set_config('dispatch.viewer_project', '', true),
				set_config('dispatch.viewer_person', 'carol', true), set_config('dispatch.viewer_sees', $1, true)`, strings.TrimRight(child, "-12")); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, $3, '{"kind":"user","id":"carol"}', jsonb_build_object('child_key', $4::text), false) returning id`,
				parent, seq, kind, child).Scan(&id)
		}); err != nil {
			t.Fatalf("store %s of %s on %s: %v", kind, child, parent, err)
		}
		return id
	}
	keys := `select to_jsonb(t) from events t where t.id = $1`
	for _, kind := range []string{"child.added", "child.status", "child.removed"} {
		for _, place := range []struct {
			name, parent, child, keys string
			hidden                    bool
		}{
			{"the parent is hidden", "SHUT-1", "SEEN-1", `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, true},
			{"the child is hidden", "SEEN-1", "SHUT-1", `{"subject_project":"SHUT","target_project_keys":["SEEN"]}`, true},
			{"both are visible", "SEEN-1", "SEEN-2", `{"subject_project":"SEEN","target_project_keys":["SEEN"]}`, false},
		} {
			t.Run(kind+"/"+place.name, func(t *testing.T) {
				id := write(t, kind, place.parent, place.child)
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), keys, id), place.keys)
				for _, reader := range readers {
					if got, want := reads(t, id, reader.projects, reader.open), reader.both || !place.hidden; got != want {
						t.Errorf("%s reads the event: %t, want %t", reader.name, got, want)
					}
				}
			})
		}
	}

	event = classes["events"]
	event.Targets = slices.DeleteFunc(event.Targets, func(edge RowSecurityParent) bool { return strings.HasSuffix(edge.On, "p.key = t.issue_key") })
	classes["events"] = event
	stamp, err := classes.stampSQL("events")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	if !reads(t, write(t, "child.status", "SHUT-1", "SEEN-1"), "{SEEN}", true) {
		t.Error("without the parent among its targets the event is still hidden, so the rows above prove nothing")
	}
}

// The person asks about a word of a public question, and Dispatch asks the agent that wrote it. The agent works in another
// project by the time it answers, and its answer can say what stands there.
func TestAnAgentsAnswerInADefinitionIsOfTheAgentsProjectToo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	for _, project := range []string{"SEEN", "SHUT"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "SEEN-1", "project_key": "SEEN"})
	const ask = "7a000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into asks (id, issue_key, author, question) values ($1, 'SEEN-1', '{"kind":"session","id":"agent"}', 'Which lane?')`, ask)
	reads := func(table, row string) bool {
		t.Helper()
		predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", RowSecurityViewer{
			Projects: "'{SEEN}'::text[]", Open: "true", Parties: "'{person:carol}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var admitted bool
		if err := database.Pool.QueryRow(t.Context(), `select (`+predicate+`) is true from `+table+` t where `+row).Scan(&admitted); err != nil {
			t.Fatal(err)
		}
		return admitted
	}
	define := func(id string) {
		t.Helper()
		changeRow(t, database, `insert into definitions (id, person, ask_id, words, writer, agent_question) values ($1, 'carol', $2, '{lane}', 'agent', 'What is a lane?')`, id, ask)
		changeRow(t, database, `insert into word_questions (source, text_key, person, project, written_at, day) values ('define', 'define:' || $1, 'carol', 'SEEN', now(), current_date)`, id)
	}
	answer := func(id string) {
		t.Helper()
		changeRow(t, database, `update definitions set agent_answer = 'The lane of the hidden launch.', agent_answered_at = now() where id = $1`, id)
	}
	require := func(id, keys string, read bool) {
		t.Helper()
		for table, row := range map[string]string{"definitions": `t.id = '` + id + `'`, "word_questions": `t.text_key = 'define:` + id + `'`} {
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t where `+row), keys)
			if got := reads(table, row); got != read {
				t.Errorf("a full member outside SHUT reads the row of %s: %t, want %t", table, got, read)
			}
		}
	}

	const answered, unruled = "7d000000-0000-4000-8000-000000000001", "7d000000-0000-4000-8000-000000000002"
	define(answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":[]}`, true)
	changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker) values ('agent', 'dave', 'SHUT', true)`)
	require(answered, `{"subject_project":"SEEN","target_project_keys":[]}`, true)
	answer(answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, false)
	changeRow(t, database, `update definitions set definitions = '[{"word":"lane"}]' where id = $1`, answered)
	require(answered, `{"subject_project":"SEEN","target_project_keys":["SHUT"]}`, false)

	stamp, err := RowSecurityClasses.stampSQL("definitions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stamp, answerAuthorStep) {
		t.Fatal("the stamp of definitions holds no step for the agent's answer")
	}
	changeRow(t, database, strings.Replace(stamp, answerAuthorStep, "", 1))
	define(unruled)
	answer(unruled)
	if !reads("definitions", `t.id = '`+unruled+`'`) {
		t.Error("without the step for the agent's answer the definition is hidden all the same, so the rows above prove nothing")
	}
}
