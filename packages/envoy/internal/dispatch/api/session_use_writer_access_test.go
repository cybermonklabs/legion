package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestPersonalNamedSessionCannotReadAnUnsealedAgentsOwnRows(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	rig.makePrivate(t)
	personal := mintPersonalToken(t, rig.handler, "bob", "names another agent", nil).Token
	const session = "0f000000-0000-4000-8000-000000000099"
	const token = "the-unsealed-agents-real-credential"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session = session
	rig.broker.Says(token, answer)
	requireTaken(t, "record the agent's proven use", rig.send(t, token, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	var sealed bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(broker_sealed,false) from agent_sessions where id=$1`, session).Scan(&sealed); err != nil || sealed {
		t.Fatalf("the control session must remain unsealed: %t, %v", sealed, err)
	}
	const messageWords = "The unsealed writer alone reads these message words."
	const fileWords = "The unsealed writer alone reads these file bytes."
	author := mustSessionUseJSON(t, model.Actor{Kind: "session", ID: session, Owner: new("alice"), Proven: true})
	var message, file string
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into messages(author,body,target) values($1,$2,'session:unsealed-message-receiver') returning id::text`, author, messageWords).Scan(&message); err != nil {
		t.Fatal(err)
	}
	seedExec(t, rig.database, "an answer of the writer, which puts it into the conversation", `insert into messages(author,body,target,in_reply_to) values($1,'An answer.','session:unsealed-message-receiver',$2::uuid)`, author, message)
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into artifacts(session_id,slug,name,kind,created_by) values($1,'unsealed-proof','unsealed.txt','file',$2) returning id::text`, session, author).Scan(&file); err != nil {
		t.Fatal(err)
	}
	seedExec(t, rig.database, "store the unsealed writer's file bytes", `insert into artifact_versions(artifact_id,number,content,mime,size,authors) values($1,1,$2,'text/plain',$3,$4)`, file, []byte(fileWords), len(fileWords), "["+string(author)+"]")
	for _, row := range []struct{ table, where string }{
		{"messages", "t.id::text=$1"},
		{"artifacts", "t.id::text=$1"},
		{"artifact_versions", "t.artifact_id::text=$1 and t.number=1"},
	} {
		waiting, err := store.SessionUseWaitSQL(row.table, "t")
		if err != nil {
			t.Fatal(err)
		}
		id := file
		if row.table == "messages" {
			id = message
		}
		var why *string
		if err := rig.database.Pool.QueryRow(t.Context(), "select "+waiting+" from public."+row.table+" t where "+row.where, id).Scan(&why); err != nil || why == nil || *why != "uses" {
			t.Fatalf("%s must wait for the unsealed session's uses before either read: %v, %v", row.table, why, err)
		}
	}
	for _, row := range []struct{ name, path, words string }{
		{"message", "/api/v1/messages/" + message + "?session=" + session, messageWords},
		{"file", "/api/v1/artifacts/" + file + "/versions/1?session=" + session, fileWords},
	} {
		t.Run(row.name, func(t *testing.T) {
			outside := agentRequest(t, rig.handler, http.MethodGet, row.path, nil, personal)
			if outside.Code != http.StatusNotFound || strings.Contains(outside.Body.String(), row.words) {
				t.Fatalf("a full outsider's arbitrary session name read %s: %d %s", row.name, outside.Code, outside.Body.String())
			}
			inside := rig.send(t, token, http.MethodGet, row.path, nil)
			if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), row.words) {
				t.Fatalf("the proven writer lost %s: %d %s", row.name, inside.Code, inside.Body.String())
			}
		})
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "bob", Session: session, Sees: []string{brokerTestProject}})
	var role string
	if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the test did not use request-role RLS: %s, %v", role, err)
	}
}
