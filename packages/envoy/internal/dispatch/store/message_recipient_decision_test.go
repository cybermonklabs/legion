package store

import (
	"flag"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var postRecipientControls = map[string]functionEdit{
	"visibility":  {recipientKeys, `not seen_by_viewer or`, `true or`},
	"persistence": {"public.comments_direct_row_security_stamp()", `elsif old.recipient_decided is not null then`, `elsif false then`},
}

var postRecipientControl = flag.String("post-recipient-control", "",
	"take one mechanism out of what a post's recipient gives it, so that the tests that need it fail")

func openPostRecipientStore(t *testing.T) (*Store, *Pool) {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
		('RECPUB', 'recipient public', 'alice', 'public', null),
		('RECPRIV', 'recipient private', 'alice', 'private', 'alice')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values
		('recipient-hidden', 'RECPRIV', true, 'bob'),
		('recipient-visible', 'RECPUB', true, 'bob'),
		('recipient-unplaced', null, null, 'bob'),
		('recipient-writer', 'RECPUB', true, null),
		('recipient-free-writer', null, null, null)`)
	if *postRecipientControl != "" {
		edit, known := postRecipientControls[*postRecipientControl]
		if !known {
			t.Fatalf("-post-recipient-control=%s names no mechanism", *postRecipientControl)
		}
		editStoredFunction(t, database, "-post-recipient-control="+*postRecipientControl, edit)
	}
	turnRowSecurityOnForTest(t, database)
	beginKeyFills(t, database)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return database, request
}

const hiddenReaders = `"conversation:project:RECPRIV","conversation:session:recipient-hidden",`

func requireRecipientPost(t *testing.T, database *Store, id, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, id), want)
}

func requireRecipientReads(t *testing.T, request *Pool, viewer Viewer, table, id string, want bool) {
	t.Helper()
	var role string
	var reads bool
	err := request.QueryRow(WithViewer(t.Context(), viewer), `select current_user::text,
		exists (select from public.`+table+` where id::text = $1)`, id).Scan(&role, &reads)
	if err != nil || role != RequestRole || reads != want {
		t.Errorf("viewer %+v reads %s/%s: role=%q reads=%t (%v), want %s/%t", viewer, table, id, role, reads, err, RequestRole, want)
	}
}

func TestPostRecipientAdmissionUsesSessionPolicy(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	for _, writer := range []struct {
		name, actor, protection string
		viewer                  Viewer
	}{
		{"full-person", `{"kind":"user","id":"carol"}`, `{"project_key":null,"owner":"person:carol","parties":["person:carol"]}`, Viewer{Person: "carol", Open: true, Sees: []string{"RECPUB"}}},
		{"limited-person", `{"kind":"user","id":"carol"}`, `{"project_key":null,"owner":"person:carol","parties":["person:carol"]}`, Viewer{Person: "carol", Sees: []string{"RECPUB"}}},
		{"personless-agent", `{"kind":"session","id":"recipient-free-writer"}`, `{"project_key":null,"owner":"session:recipient-free-writer","parties":[]}`, Viewer{Session: "recipient-free-writer", Open: true, Sees: []string{"RECPUB"}}},
		{"held-credential", `{"kind":"session","id":"recipient-free-writer"}`, `{"project_key":"RECPUB","owner":null,"parties":null}`, Viewer{Session: "recipient-free-writer", HeldTo: "RECPUB", Sees: []string{"RECPUB"}}},
		{"broker-session-fallback", `{"kind":"session","id":"recipient-writer"}`, `{"project_key":"RECPUB","owner":null,"parties":null}`, Viewer{Session: "recipient-writer", Sees: []string{"RECPUB"}}},
		{"limited-person-as-a-hidden-session", `{"kind":"session","id":"recipient-hidden"}`, `{"project_key":"RECPUB","owner":null,"parties":null}`, Viewer{Person: "carol", HeldTo: "RECPUB", Sees: []string{"RECPUB"}}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			for _, session := range []string{"recipient-hidden", "recipient-missing"} {
				t.Run(session, func(t *testing.T) {
					id := sendPost(t, request, writer.viewer, writer.actor, session, nil)
					protection, decision := writer.protection, `{"recipient_project":null,"recipient_person":null,"recipient_decided":"`+RecipientAbsent+`"}`
					if session == "recipient-hidden" {
						protection = strings.Replace(protection, `"parties":[`, `"parties":[`+hiddenReaders, 1)
						protection = strings.Replace(protection, `,]`, `]`, 1)
						decision = `{"recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"` + RecipientUnseen + `"}`
					}
					requireRecipientPost(t, database, id, protection)
					requireRecipientPost(t, database, id, decision)
					var event string
					if err := request.QueryRow(WithViewer(t.Context(), writer.viewer), `insert into events (type, actor, payload, notify, seq)
						values ('comment.created', $1::jsonb, jsonb_build_object('id', $2::text), false, 1) returning id::text`, writer.actor, id).Scan(&event); err != nil {
						t.Fatalf("append the admitted post's event: %v", err)
					}
					var same bool
					if err := database.Pool.QueryRow(t.Context(), `select row(e.subject_project, e.owner, e.parties, e.target_project_keys, e.target_owner_required, e.target_parties)
						is not distinct from row(m.project_key, m.owner, m.parties, m.target_project_keys, m.target_owner_required, m.target_parties)
						from events e join comments m on m.id::text = e.payload->>'id' where e.id::text = $1`, event).Scan(&same); err != nil || !same {
						t.Errorf("event %s keeps post %s's actual protection=%t (%v), want true", event, id, same, err)
					}
				})
			}
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "events"})
}

func TestPostRecipientVisibleAndLegacyContributions(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	for _, row := range []struct {
		name, session, want string
		viewer              Viewer
	}{
		{"limited-other-person-unplaced", "recipient-unplaced", `{"project_key":null,"parties":["conversation:session:recipient-unplaced","person:bob","person:carol"],"recipient_project":null,"recipient_person":"bob","recipient_decided":"unseen"}`, Viewer{Person: "carol"}},
		{"full-unplaced", "recipient-unplaced", `{"project_key":null,"parties":["person:bob","person:carol"],"recipient_project":null,"recipient_person":"bob","recipient_decided":"seen"}`, Viewer{Person: "carol", Open: true}},
		{"own-unplaced", "recipient-unplaced", `{"project_key":null,"parties":["person:bob","person:carol"],"recipient_project":null,"recipient_person":"bob","recipient_decided":"seen"}`, Viewer{Person: "bob"}},
		{"visible-project", "recipient-visible", `{"project_key":"RECPUB","owner":null,"parties":null,"recipient_project":"RECPUB","recipient_person":"bob","recipient_decided":"seen"}`, Viewer{Person: "carol", Sees: []string{"RECPUB"}}},
		{"visible-private-project", "recipient-hidden", `{"project_key":"RECPRIV","owner":null,"parties":null,"recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"seen"}`, Viewer{Person: "carol", Sees: []string{"RECPRIV"}}},
		{"proven-session-unseen-project", "recipient-hidden", `{"project_key":null,"parties":["person:carol"],"recipient_project":null,"recipient_person":null,"recipient_decided":"seen"}`, Viewer{Person: "carol", Session: "recipient-hidden", Open: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := sendPost(t, request, row.viewer, `{"kind":"user","id":"carol"}`, row.session, nil)
			requireRecipientPost(t, database, id, row.want)
		})
	}
	for _, row := range []struct{ name, session, want string }{
		{"server-private", "recipient-hidden", `{"project_key":"RECPRIV","recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"seen","writer_recorded":false}`},
		{"server-unplaced", "recipient-unplaced", `{"project_key":null,"parties":["person:bob","person:carol"],"recipient_person":"bob","recipient_decided":"seen","writer_recorded":false}`},
		{"server-missing", "recipient-missing", `{"project_key":null,"recipient_project":null,"recipient_decided":"seen","writer_recorded":false}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var id string
			if err := database.Pool.QueryRow(t.Context(), `insert into comments (author, direct_session_id, body)
				values ('{"kind":"user","id":"carol"}', $1, 'server write') returning id::text`, row.session).Scan(&id); err != nil {
				t.Fatal(err)
			}
			requireRecipientPost(t, database, id, row.want)
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestAPostToAnAgentThatItsWriterMayNotSeeReachesTheReadersOfTheAgent(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	writer := Viewer{Person: "carol", Sees: []string{"RECPUB"}}
	send := func(session string, answers any) string {
		t.Helper()
		return sendPost(t, request, writer, `{"kind":"user","id":"carol"}`, session, answers)
	}
	hidden, unplaced, missing := send("recipient-hidden", nil), send("recipient-unplaced", nil), send("recipient-missing", nil)
	reply := send("recipient-hidden", hidden)
	for _, reader := range []struct {
		name                              string
		viewer                            Viewer
		readsHidden, readsFree, readsLost bool
	}{
		{"the writer", writer, true, true, true},
		{"the agent of the private project", Viewer{Session: "recipient-hidden", HeldTo: "RECPRIV", Sees: []string{"RECPRIV"}}, true, false, false},
		{"the agent of the private project on a token of a public one", Viewer{Session: "recipient-hidden", HeldTo: "RECPUB", Sees: []string{"RECPUB"}}, true, false, false},
		{"a reader of the private project", Viewer{Person: "dave", Sees: []string{"RECPUB", "RECPRIV"}}, true, false, false},
		{"another reader", Viewer{Person: "dave", Sees: []string{"RECPUB"}}, false, false, false},
		{"another agent", Viewer{Session: "recipient-visible", HeldTo: "RECPUB", Sees: []string{"RECPUB"}}, false, false, false},
		{"the agent without a project", Viewer{Session: "recipient-unplaced", Sees: []string{"RECPUB"}}, false, true, false},
		{"the one user of the agents", Viewer{Person: "bob", Sees: []string{"RECPUB"}}, false, true, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			requireRecipientReads(t, request, reader.viewer, "comments", hidden, reader.readsHidden)
			requireRecipientReads(t, request, reader.viewer, "comments", reply, reader.readsHidden)
			requireRecipientReads(t, request, reader.viewer, "comments", unplaced, reader.readsFree)
			requireRecipientReads(t, request, reader.viewer, "comments", missing, reader.readsLost)
		})
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestPostRecipientDecisionSurvivesReplacementAndGrant(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	viewer := Viewer{Person: "carol", Sees: []string{"RECPUB"}}
	id := sendPost(t, request, viewer, `{"kind":"user","id":"carol"}`, "recipient-hidden", nil)
	const retained = `{"project_key":null,"owner":"person:carol","parties":[` + hiddenReaders + `"person:carol"],"recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"unseen"}`
	requireRecipientPost(t, database, id, retained)
	changeRow(t, database, `update comments set body = 'replacement by an earlier build', edited_at = now() where id = $1::uuid`, id)
	requireRecipientPost(t, database, id, retained)
	granted := Viewer{Person: "carol", Sees: []string{"RECPUB", "RECPRIV"}}
	changed, err := request.Exec(WithViewer(t.Context(), granted), `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"carol"}' where id = $1::uuid`, id)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("delete after gaining the recipient's project: %d rows (%v), want 1", changed.RowsAffected(), err)
	}
	requireRecipientPost(t, database, id, retained)
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestPostRecipientPersonSurvivesWriterAndSessionChanges(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	id := sendPost(t, request, Viewer{Person: "carol", Open: true}, `{"kind":"user","id":"carol"}`, "recipient-unplaced", nil)
	changeRow(t, database, `update agent_sessions set person = 'erin' where id = 'recipient-unplaced'`)
	changed, err := request.Exec(WithViewer(t.Context(), Viewer{Person: "dave", Open: true}), `update comments set body = 'words replaced by dave' where id = $1::uuid`, id)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("replace the body under another writer: %d rows (%v), want 1", changed.RowsAffected(), err)
	}
	requireRecipientPost(t, database, id, `{"project_key":null,"parties":["person:bob","person:carol","person:dave"],"writer_person":"dave","writer_recorded":true,"recipient_person":"bob","recipient_decided":"seen"}`)
	changeRow(t, database, `update comments set body = 'replacement without a viewer' where id = $1::uuid`, id)
	requireRecipientPost(t, database, id, `{"parties":["person:bob","person:carol"],"writer_person":"carol","writer_recorded":false,"recipient_person":"bob","recipient_decided":"seen"}`)
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestAnotherAgentForAPostMakesANewRecipientDecision(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	viewer := Viewer{Person: "carol", Sees: []string{"RECPUB"}}
	id := sendPost(t, request, viewer, `{"kind":"user","id":"carol"}`, "recipient-hidden", nil)
	for _, row := range []struct{ session, want string }{
		{"recipient-visible", `{"project_key":"RECPUB","owner":null,"parties":null,"recipient_project":"RECPUB","recipient_person":"bob"}`},
		{"recipient-hidden", `{"project_key":null,"owner":"person:carol","parties":[` + hiddenReaders + `"person:carol"],"recipient_project":"RECPRIV","recipient_person":"bob"}`},
	} {
		changed, err := request.Exec(WithViewer(t.Context(), viewer), `update comments set direct_session_id = $2 where id = $1::uuid`, id, row.session)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("change the agent to %s: %d rows (%v), want 1", row.session, changed.RowsAffected(), err)
		}
		requireRecipientPost(t, database, id, row.want)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestBroadcastRecipientDecisionKeepsItsWriterRead(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	viewer := Viewer{Person: "carol"}
	for session, readers := range map[string]string{"recipient-hidden": hiddenReaders, "recipient-missing": ""} {
		var id string
		ctx := WithViewer(t.Context(), viewer)
		err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `insert into broadcasts (author, body, delivery)
				values ('{"kind":"user","id":"carol"}', 'broadcast to a hidden or missing session', 'btw') returning id::text`).Scan(&id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into comments (author, direct_session_id, body, broadcast_id, broadcast_position)
				values ('{"kind":"user","id":"carol"}', $1, 'broadcast to a hidden or missing session', $2::uuid, 0)`, session, id)
			return err
		})
		if err != nil {
			t.Fatalf("write the broadcast to %s: %v", session, err)
		}
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from broadcasts t where id = $1::uuid`, id),
			`{"project_key":null,"owner":"person:carol","parties":["person:carol"],"target_project_keys":[],"target_owner_required":true,"target_parties":[`+readers+`"person:carol"]}`)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments", "broadcasts"})
}

func TestPostRecipientDecisionSurvivesKeyFillAndDetectsWrongKeys(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	id := sendPost(t, request, Viewer{Person: "carol"}, `{"kind":"user","id":"carol"}`, "recipient-hidden", nil)
	metadata := rowSecurityMetadataOf(t, "comments")
	wantWrong := func(after string, want int) {
		t.Helper()
		if got := countRowSecurityRows(t, database, "comments", rowSecurityExpectedKeyDifferenceSQL(metadata)); got != want {
			t.Errorf("after %s, %d posts hold other keys than the expected ones, want %d", after, got, want)
		}
	}
	wantWrong("the send", 0)
	replica := func(assignment string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update comments set `+assignment+` where id = $1::uuid`, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, assignment := range []string{
		`project_key = 'RECPRIV', owner = null, parties = null`,
		`parties = '{person:bob,person:carol}'`,
		`target_project_keys = '{RECPRIV}'`,
	} {
		replica(assignment)
		wantWrong(assignment, 1)
		replica(`project_key = null, owner = 'person:carol', parties = '{conversation:project:RECPRIV,conversation:session:recipient-hidden,person:carol}', target_project_keys = '{}'`)
		wantWrong("the repair of "+assignment, 0)
	}
	replica(`project_key = null, owner = null, parties = null, target_project_keys = null`)
	fillKeys := func() {
		t.Helper()
		changeRow(t, database, `delete from public.key_fills`)
		keyRows(t, database, RowSecurityClasses, "comments")
	}
	fillKeys()
	requireRecipientPost(t, database, id, `{"project_key":null,"owner":"person:carol","parties":[`+hiddenReaders+`"person:carol"],"recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"unseen"}`)
	wantWrong("the fill", 0)

	const filled, restamped = "a1000000-0000-4000-8000-000000000001", "a1000000-0000-4000-8000-000000000002"
	const legacy = `{"project_key":"RECPRIV","owner":null,"parties":null,"recipient_project":"RECPRIV","recipient_person":"bob","recipient_decided":"seen"}`
	for _, row := range []string{filled, restamped} {
		plant(t, database, "comments", map[string]any{"id": row, "direct_session_id": "recipient-hidden", "body": "written before decisions were stored",
			"author": map[string]any{"kind": "user", "id": "carol"}})
		requireRecipientPost(t, database, row, `{"project_key":null,"owner":null,"recipient_decided":null}`)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := SetViewer(t.Context(), tx, Viewer{Person: "dave", Sees: []string{"RECPUB"}}); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update comments set edited_at = now() where id = $1::uuid`, restamped)
		return err
	}); err != nil {
		t.Fatalf("restamp a row that holds no decision during another person's request: %v", err)
	}
	requireRecipientPost(t, database, restamped, legacy)
	fillKeys()
	requireRecipientPost(t, database, filled, legacy)
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func TestPostRecipientHelpersRetainTheirPrivilegeBoundary(t *testing.T) {
	t.Parallel()
	database, request := openPostRecipientStore(t)
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	for _, statement := range []string{
		`select * from public.dispatch_recipient_keys('session:recipient-hidden', false)`,
		`select * from public.dispatch_writer_keys('{}'::jsonb, null, null, false, 'deployment', 'session:recipient-hidden', false, null, null)`,
		`select * from public.dispatch_writer_keys('{}'::jsonb, null, null, false, 'deployment', 'session:recipient-hidden', false, null, null, null)`,
	} {
		_, err := request.Exec(ctx, statement)
		wantInsufficientPrivilege(t, statement, err)
	}
	for _, session := range []string{"recipient-hidden", "recipient-missing"} {
		var project *string
		if err := request.QueryRow(ctx, `select project_key from public.dispatch_writer_keys(
			'{"kind":"user","id":"carol"}'::jsonb, null, 'carol', true, 'person:carol', $1)`, session).Scan(&project); err != nil || project != nil {
			t.Errorf("the six-input helper gives %s project %v (%v), want none", session, project, err)
		}
	}
	var legacyProject string
	if err := database.Pool.QueryRow(t.Context(), `select project_key from public.dispatch_writer_keys(
		'{"kind":"user","id":"carol"}'::jsonb, null, 'carol', true, 'person:carol', 'session:recipient-hidden')`).Scan(&legacyProject); err != nil || legacyProject != "RECPRIV" {
		t.Fatalf("six-input helper without viewer gives %q (%v), want RECPRIV", legacyProject, err)
	}
}
