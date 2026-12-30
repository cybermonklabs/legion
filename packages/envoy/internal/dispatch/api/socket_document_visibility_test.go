package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADocumentUpdateWaitsForItsReceivingCredentialsAccessCheck(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	gate := storetest.NewStatementGate()
	notices := newNoticeHub(database)
	fake := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), notices: notices.hub,
		documentSocket: true, clock: fake, credentialCheck: time.Second,
	}, nil)
	rig.served.socketCheckBound = time.Minute
	issue := createPlainIssue(t, rig.handler, "VAULT")
	document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	owner := openRigRoom(t, server, document.ID, asUser("alice"), "the room's owner")
	reader := openRigRoom(t, server, document.ID, asUser("bob"), "the room's recipient")
	testwait.Receive(t, "the owner's initial room state", owner.Answers)
	testwait.Receive(t, "the recipient's initial room state", reader.Answers)
	notices.run(t)
	blocked, release := make(chan struct{}, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if query.SQL != socketProjectAccessSQL || len(query.Args) != 2 {
			return false
		}
		credential, ok := query.Args[1].([]byte)
		return ok && strings.Contains(string(credential), `"bob"`)
	}, func(ctx context.Context, _ *pgx.Conn) {
		signalOnce(blocked)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the revoke notice", epoch)
	testwait.Receive(t, "the recipient's independent notice check held before its database statement", blocked)
	const marker = "A new private paragraph after the access notice."
	(&syncedPeer{conn: owner, doc: owner.Doc}).appendParagraph(t, marker)
	if err := owner.AskForDocument(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the permitted writer's state after its update", owner.Answers)
	awaitRoomDropped(t, "the hidden recipient before its periodic check is released", reader)
	if text := renderDocument(t, reader.Doc); strings.Contains(text, marker) {
		t.Fatalf("hidden recipient received the new private paragraph: %s", text)
	}
	resume()
}

func TestADocumentsNewWriterStopsTheNextOutboundFrameWithoutAnAccessNotice(t *testing.T) {
	t.Parallel()
	const unforkedSession = "session-with-one-conversation"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	fake := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, documentSocket: true, clock: fake, credentialCheck: time.Second,
	}, nil)
	createPlainIssue(t, rig.handler, "VAULT")
	hideSocketProject(t, rig)
	useSession(t, database, unforkedSession, "alice")
	var room string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, unforkedSession).Scan(&room); err != nil {
		t.Fatal(err)
	}
	service := routedDocuments(t, rig.served)
	commitVersion := func(markdown string, actor model.Actor, created bool, base *model.EditPrecondition) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		joined, ledger := service.Join(t.Context(), tx)
		defer ledger.Discard()
		if _, err := docs.WriteDocumentText(joined, service, room, markdown, actor, nil, created, base); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	commitVersion("# Initially readable\n", model.BrowserActor("alice"), true, nil)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	recipient := openRigRoom(t, server, room, asUser("bob"), "the conversation document's recipient")
	owner := openRigRoom(t, server, room, asUser("alice"), "the conversation document's writer")
	testwait.Receive(t, "the recipient's initial conversation document", recipient.Answers)
	testwait.Receive(t, "the writer's initial conversation document", owner.Answers)
	if text := renderDocument(t, recipient.Doc); !strings.Contains(text, "Initially readable") {
		t.Fatalf("the permitted initial document was not delivered: %s", text)
	}
	epoch := rig.served.socketAccess.Epoch()
	writer := model.Actor{Kind: "session", ID: unforkedSession, Project: new("VAULT"), Owner: new("alice")}
	const private = "# Newly private latest-version text\n"
	base, err := replacementPrecondition(t.Context(), service, room)
	if err != nil {
		t.Fatal(err)
	}
	commitVersion(private, writer, false, base)
	var legacyProject, protectedProject, latestProject *string
	if err := database.Pool.QueryRow(t.Context(), `
		select a.project_key, a.subject_project,
			(select v.project_key from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1)
		from artifacts a where a.id = $1
	`, room).Scan(&legacyProject, &protectedProject, &latestProject); err != nil {
		t.Fatal(err)
	}
	if legacyProject != nil || protectedProject == nil || *protectedProject != "VAULT" ||
		latestProject == nil || *latestProject != "VAULT" {
		t.Fatalf("latest-writer protection: artifact project=%v protected=%v latest version=%v; want no legacy project and VAULT on current protection and version",
			legacyProject, protectedProject, latestProject)
	}
	select {
	case <-epoch:
		t.Fatal("the latest-writer fixture delivered an access notice; this witness must use the protected row itself")
	default:
	}
	awaitRoomDropped(t, "the recipient of the newly private latest version without a notice or clock tick", recipient)
	if text := renderDocument(t, recipient.Doc); strings.Contains(text, "Newly private") {
		t.Fatalf("the recipient received the private writer's text: %s", text)
	}
	if err := owner.AskForDocument(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the permitted owner's state after the private replacement", owner.Answers)
	if text := renderDocument(t, owner.Doc); !strings.Contains(text, "Newly private") {
		t.Fatalf("the permitted owner did not receive the private replacement: %s", text)
	}
	answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+room+"/text", nil, "alice")
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "Newly private") {
		t.Fatalf("the permitted owner's stored text = %d %s", answer.Code, answer.Body.String())
	}
}
