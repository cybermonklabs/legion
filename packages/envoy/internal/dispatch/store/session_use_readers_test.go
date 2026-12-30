package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func openWaitingRequests(t *testing.T, database *Store) func(viewer Viewer, query string, args ...any) string {
	t.Helper()
	request, err := openRequestPool(context.Background(), database.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(request.Close)
	return func(viewer Viewer, query string, args ...any) string {
		t.Helper()
		var role, answer string
		if err := request.QueryRow(WithViewer(t.Context(), viewer), `select current_user::text, (`+query+`)::text`, args...).Scan(&role, &answer); err != nil || role != RequestRole {
			t.Fatalf("%s as %q: %v, want an answer as %s", query, role, err, RequestRole)
		}
		return answer
	}
}

func TestAPersonalTokenThatNamesAnUnsealedSessionFindsNothingOfIt(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("unsealed"))
	waitingMessage(t, database, 1, "unsealed")
	changeRow(t, database, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ('unsealed', 'capture', 'capture', 'file', '{"kind":"session","id":"unsealed","proven":true}')`)
	read := openWaitingRequests(t, database)
	requireFound := func(what string, viewer Viewer, want string) {
		t.Helper()
		for _, table := range []string{"messages", "artifacts"} {
			if found := read(viewer, `select count(*) from `+table); found != want {
				t.Errorf("%s finds %s rows of %s, want %s", what, found, table, want)
			}
		}
	}
	named := Viewer{Open: true, Person: "carol", Session: "unsealed"}
	requireFound("a personal token that names the session", named, "0")
	requireFound("the session's own credential", provenSession("unsealed"), "1")

	editStoredFunction(t, database, "marks that follow the name", functionEdit{`public.dispatch_viewer_marks()`,
		`case when current_setting('dispatch.viewer_session_proven', true) = 'true' then public.dispatch_viewer_session() end`, `public.dispatch_viewer_session()`})
	requireFound("a personal token, with marks that follow the name", named, "1")
}

func TestASessionWithACommaInItsNameReadsNoOtherProject(t *testing.T) {
	t.Parallel()
	const session = "x,OPS"
	database := waitingWorkStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('OPS', 'operations', 'alice', 'private', 'alice')`)
	plant(t, database, "issues", map[string]any{"key": "OPS-1", "project_key": "OPS"})
	recordEvidenceOwn(t, database, personalEvidence(session))
	waitingMessage(t, database, 1, session)
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'OPS-1', '{"kind":"user","id":"alice"}', 'words of OPS')`, workMessage(2))
	read := openWaitingRequests(t, database)
	const ownMessage, otherMessage = `select count(*) from messages where id = $1::uuid`, `select count(*) from messages where issue_key = 'OPS-1'`
	if found := read(provenSession(session), ownMessage, workMessage(1)); found != "1" {
		t.Errorf("the session finds its own message %s times, want 1", found)
	}
	if found := read(provenSession(session), otherMessage); found != "0" {
		t.Errorf("the session finds the message of OPS %s times, want 0", found)
	}

	if _, err := Prepare(Viewer{Open: true, Sees: []string{"*session:" + session}}); err == nil {
		t.Error("a viewer took a mark with a comma into its list of projects")
	}
	readAsTextSearcher(t, database, Viewer{Open: true, Session: session}, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', '*session:x,OPS', true)`); err != nil {
			t.Fatal(err)
		}
		var found int
		if err := tx.QueryRow(t.Context(), otherMessage).Scan(&found); err != nil || found != 1 {
			t.Errorf("with the mark in the joined list the session finds the message of OPS %d times (%v), want 1", found, err)
		}
	})
}

func TestTheViewersMarksComeFromItsPersonAndItsProof(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	read := openWaitingRequests(t, database)
	for _, row := range []struct {
		name   string
		viewer Viewer
		want   string
	}{
		{"nobody", Viewer{}, `[]`},
		{"a person who names a session", Viewer{Person: "alice", Session: "x,OPS"}, `["*writer:person:alice"]`},
		{"a session that its credential proves", Viewer{Session: "x,OPS", SessionProven: true}, `["*session:x,OPS","*writer:session:x,OPS"]`},
		{"a person's session that its credential proves", Viewer{Person: "alice", Session: "x,OPS", SessionProven: true},
			`["*writer:person:alice","*session:x,OPS","*writer:session:x,OPS"]`},
		{"a proof of no session", Viewer{Person: "alice", SessionProven: true}, `["*writer:person:alice"]`},
	} {
		if marks := read(row.viewer, `select array_to_json(public.dispatch_viewer_marks())`); marks != row.want {
			t.Errorf("%s has the marks %s, want %s", row.name, marks, row.want)
		}
	}
	if marks := evidenceSQL(t, database, `select array_to_json(public.dispatch_viewer_marks())::text`); marks != `[]` {
		t.Errorf("a statement without a viewer has the marks %s, want none", marks)
	}
}

func TestEachUndecidedEntryIsReadByItsWriterAloneUntilItIsDecided(t *testing.T) {
	t.Parallel()
	const (
		unsealed = "unsealed-writer"
		unknown  = "73000000-0000-4000-8000-000000000002"
		sealed   = "sealed-writer"
		receiver = "unsealed-receiver"
		named    = "named-by-a-token"
	)
	database := waitingWorkStore(t)
	for _, session := range []string{unsealed, sealed, receiver, named} {
		recordEvidenceOwn(t, database, personalEvidence(session))
	}
	waitingSeal(t, database, unknown, sealed)
	proven := func(session string) string { return `{"kind":"session","id":"` + session + `","proven":true}` }
	through := func(session, proof string) string {
		return `{"kind":"user","id":"alice","proven":true,"act":{"session":"` + session + `","scopes":["person"]` + proof + `}}`
	}
	const provesIt = `,"session_proven":true`
	alice := Viewer{Open: true, Person: "alice"}
	unproven := func(session string) Viewer { return Viewer{Open: true, Person: "carol", Session: session} }
	entries := []struct {
		name, author, target, mark, cause string
		writer, posing                    Viewer
	}{
		{"an unsealed session", proven(unsealed), "person:dave", "*session:" + unsealed, "uses", provenSession(unsealed), unproven(unsealed)},
		{"a sealed session of unknown origin", proven(unknown), "person:dave", "*writer:session:" + unknown, "origin", provenSession(unknown), unproven(unknown)},
		{"a sealed session to an unsealed one", proven(sealed), "session:" + receiver, "*writer:session:" + sealed, "origin", provenSession(sealed), unproven(sealed)},
		{"a person to an unsealed session", `{"kind":"user","id":"alice"}`, "session:" + receiver, "*writer:person:alice", "origin", alice, unproven(receiver)},
		{"a personal token that names an unsealed session", `{"kind":"session","id":"` + named + `","owner":"alice"}`, "person:dave",
			"*writer:person:alice", "uses", alice, provenSession(named)},
		{"a person through an unsealed session", through(unsealed, provesIt), "person:dave", "*session:" + unsealed, "uses", provenSession(unsealed), alice},
		{"a person through a sealed session of unknown origin", through(unknown, provesIt), "person:dave", "*writer:session:" + unknown, "origin", provenSession(unknown), alice},
		{"a person whose personal token names an unsealed session", through(named, ``), "person:dave", "*writer:person:alice", "uses", alice, provenSession(named)},
	}
	for index, entry := range entries {
		number := index + 1
		changeRow(t, database, `insert into messages (id, target, author, body) values ($1, $2, $3, 'words')`, workMessage(number), entry.target, entry.author)
		t.Logf("message %d is by %s", number, entry.name)
		if marks := evidenceSQL(t, database, `select array_to_string(target_project_keys, ' ', 'null') from messages where id = $1`, workMessage(number)); marks != entry.mark {
			t.Errorf("message %d has the marks %q, want %q", number, marks, entry.mark)
		}
		requireWaitingCause(t, database, number, entry.cause)
		requireWaitingRead(t, database, number, entry.writer, 1)
		requireWaitingRead(t, database, number, entry.posing, 0)
		requireWaitingRead(t, database, number, waitingOutsider, 0)
		requireWaitingRead(t, database, number, waitingEvery, 1)
	}

	waitingSeal(t, database, unsealed, receiver, named)
	waitingOrigin(t, database, unknown)
	waitingStep(t, database)
	for index, entry := range entries {
		for _, viewer := range []Viewer{entry.writer, entry.posing, waitingOutsider, waitingEvery} {
			requireWaitingRead(t, database, index+1, viewer, 1)
		}
		requireWaitingCause(t, database, index+1, "")
	}
}

// TestAPersonIsNotShownWhatASharedSessionPostedInTheirName posts as carol through a session that somebody else used in
// the private project QA: the words can come from what that person let the session read.
func TestAPersonIsNotShownWhatASharedSessionPostedInTheirName(t *testing.T) {
	t.Parallel()
	const session = "used-by-two-people"
	database := waitingWorkStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('QA', 'QA', 'erin', 'private', 'erin')`)
	recordEvidenceOwn(t, database, personalEvidence(session))
	recordEvidenceOwn(t, database, personalEvidence(session, "QA"))
	post := func(number int) {
		t.Helper()
		changeRow(t, database, `insert into messages (id, target, author, body) values ($1, 'person:dave', $2, 'words that the session wrote')`, workMessage(number),
			`{"kind":"user","id":"carol","proven":true,"act":{"session":"`+session+`","session_proven":true,"scopes":["person"]}}`)
	}
	author, authorInQA := waitingOutsider, Viewer{Open: true, Person: "carol", Sees: []string{"QA"}}
	itself := Viewer{Open: true, Person: "erin", Session: session, SessionProven: true, Sees: []string{"QA"}}
	requireReaders := func(when string, number, byAuthor, byAuthorInQ int) {
		t.Helper()
		t.Logf("message %d, %s", number, when)
		requireWaitingRead(t, database, number, author, byAuthor)
		requireWaitingRead(t, database, number, authorInQA, byAuthorInQ)
		requireWaitingRead(t, database, number, itself, 1)
		requireWaitingRead(t, database, number, Viewer{Open: true, Person: "carol", EveryProject: true, Sees: []string{"PA", "QA"}}, 1)
	}
	post(1)
	requireReaders("before the seal", 1, 0, 0)

	editStoredFunction(t, database, "a mark that follows the author's name", functionEdit{`public.session_use_writer(jsonb)`,
		`actor #>> '{act,session_proven}' = 'true'`, `false`})
	post(2)
	requireWaitingRead(t, database, 2, author, 1)

	waitingSeal(t, database, session)
	waitingStep(t, database)
	requireReaders("after the seal", 1, 0, 1)
	requireReaders("after the seal, once shown", 2, 0, 1)
}

func TestAConfirmationAnswersLaterEvidenceAndStoresNoUse(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "confirmed", "")}, BrokerNewest: 10}
	committed := evidenceBatch(t, database, first)
	own := recordEvidenceOwn(t, database, personalEvidence("later"))
	again := first
	again.Uses, again.BrokerNewest = append(again.Uses, evidenceUse(20, "never-ingested", "")), 20
	var answer oauthwire.UseConfirmation
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
		answer, err = ReadSessionUseConfirmation(t.Context(), tx, again, committed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if committed.OwnNewest >= own {
		t.Fatalf("the first answer already names the own use %d: %+v", own, committed)
	}
	if answer.Confirmed != 10 || answer.OwnNewest != own || len(answer.OwnUses) != 1 || answer.OwnUses[0].Number != own {
		t.Errorf("the later answer is %+v, want 10 confirmed and the own use %d", answer, own)
	}
	if stored := evidenceSQL(t, database, `select string_agg(number::text, ',' order by number) from session_use_broker_records`); stored != "10" {
		t.Errorf("the database holds the broker's uses %s, want 10 alone", stored)
	}
	if broker := evidenceState(t, database).Broker; broker != 10 {
		t.Errorf("the received prefix is %d, want 10", broker)
	}
}

func TestEvidenceIsReadyWithoutABrokerUnlessTheDatabaseLostSome(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	requireReady := func(when string, brokerConfigured, want bool) {
		t.Helper()
		if ready, err := SessionUseEvidenceReady(t.Context(), database.Pool, 0, nil, brokerConfigured); err != nil || ready != want {
			t.Errorf("%s, with a broker=%t, the evidence is ready=%t (%v), want %t", when, brokerConfigured, ready, err, want)
		}
	}
	requireReady("in a new database", false, true)
	requireReady("in a new database", true, false)
	changeRow(t, database, `insert into session_use_floor_losses (number, session_sha256, project_keys, restore_revision, observed_at) values (7, $1, '{}', 0, now())`,
		evidenceSessionSHA256("lost"))
	requireReady("after a loss", false, false)
	changeRow(t, database, `update session_use_floor_losses set resolution = 'closed'`)
	requireReady("once the loss is closed", false, true)

	activateWorkRules(t, database)
	endWorkTakeover(t, database, "20 minutes")
	requireReady("after the broker's takeover", true, true)
}

// TestEachCopyOfTheRowRuleAsksForTheViewersMarks holds each policy, function and view that compares the second projects
// of a stored row with those of a request to the marks of a waiting row. One that leaves them out hides a session's
// waiting rows from the session itself.
func TestEachCopyOfTheRowRuleAsksForTheViewersMarks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	withoutMarks := map[string]string{
		"function session_content_visible":      "judges a row of agent_sessions, which holds no mark",
		"function pull_request_items_admission": "takes the projects from the issues of a pull request, not from a stored row",
	}
	for name, table := range RowSecurityClasses {
		if table.Undecided {
			withoutMarks["policy dispatch_shared_catalogue_target on "+name] = "admits a row only where the viewer sees every project of it, which no mark is"
		}
	}
	rows, err := database.Pool.Query(t.Context(), `
		select 'policy ' || policyname || ' on ' || tablename as copy, tablename as source, concat_ws(' ', qual, with_check) as rule, false as invoker
		from pg_policies where schemaname = 'public' and permissive = 'PERMISSIVE' and $1::name = any(roles)
			and concat_ws(' ', qual, with_check) like '%target_project_keys%'
		union all
		select 'function ' || proname, '', prosrc, false from pg_proc
		where pronamespace = 'public'::regnamespace and prokind = 'f' and prorettype <> 'trigger'::regtype and prosrc like '%target_project_keys%'
			and (prosrc like '%dispatch_viewer_projects%' or prosrc like '%''sees''%')
		union all
		select 'view ' || view.relname || ' over ' || source.relname, source.relname, '', coalesce('security_invoker=true' = any(view.reloptions), false)
		from pg_class view join pg_rewrite rule on rule.ev_class = view.oid
		join pg_depend uses on uses.classid = 'pg_rewrite'::regclass and uses.objid = rule.oid and uses.refclassid = 'pg_class'::regclass
		join pg_class source on source.oid = uses.refobjid and source.relkind in ('r', 'p')
		where view.relkind = 'v' and view.relnamespace = 'public'::regnamespace
		group by view.relname, view.reloptions, source.relname order by 1`, RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Name, Source, Rule string
		Invoker            bool
	}])
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, held := range copies {
		if held.Source != "" && !RowSecurityClasses[held.Source].Undecided {
			continue
		}
		kind, _, _ := strings.Cut(held.Name, " ")
		kinds[kind]++
		if _, excused := withoutMarks[held.Name]; !excused && !held.Invoker && !strings.Contains(held.Rule, "dispatch_viewer_marks") {
			t.Errorf("the %s decides what a request sees without the viewer's marks: %s", held.Name, held.Rule)
		}
	}
	for _, kind := range []string{"policy", "function", "view"} {
		if kinds[kind] == 0 {
			t.Errorf("no %s over a table with marks was read", kind)
		}
	}
}
