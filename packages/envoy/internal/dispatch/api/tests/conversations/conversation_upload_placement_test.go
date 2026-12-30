//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const placedSession, absentSession = "session-of-a-private-project", "session-that-nobody-has"

const conversationOutsider = "carol@example.com"

type placingFiles struct {
	*filestest.Memory
	arrived func(context.Context) error
}

func (f *placingFiles) Put(ctx context.Context, sha, mime string, body []byte) error {
	if arrived := f.arrived; arrived != nil {
		f.arrived = nil
		if err := arrived(ctx); err != nil {
			return err
		}
	}
	return f.Memory.Put(ctx, sha, mime, body)
}

type conversationPlacementRig struct {
	*testserver.PrivateProjectRig
	files *placingFiles
}

func newConversationPlacementRig(t *testing.T) *conversationPlacementRig {
	t.Helper()
	files := &placingFiles{Memory: filestest.NewMemory()}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: files})
	startConversationFileKeyFill(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, conversationOutsider, "full", "")
	return &conversationPlacementRig{PrivateProjectRig: rig, files: files}
}

func newHiddenConversationRig(t *testing.T) *conversationPlacementRig {
	t.Helper()
	rig := newConversationPlacementRig(t)
	apitest.PlaceSession(t, rig.Database, placedSession, apitest.PrivateTestProject, "alice")
	rig.MakePrivate(t)
	return rig
}

func (rig *conversationPlacementRig) useWithoutProject(t *testing.T, session string) {
	t.Helper()
	if _, err := store.RecordSessionUse(t.Context(), rig.Database.Pool, store.SessionUse{Session: session, Person: "alice"}); err != nil {
		t.Fatal(err)
	}
}

func (rig *conversationPlacementRig) uploadAsTheSessionIsHidden(t *testing.T, version, session, name string, broker bool) string {
	t.Helper()
	rig.files.arrived = func(ctx context.Context) error {
		_, err := store.RecordSessionUse(ctx, rig.Database.Pool, store.SessionUse{
			Session: session, Person: "alice", Project: apitest.PrivateTestProject, Projects: []string{apitest.PrivateTestProject}, Broker: broker,
		})
		return err
	}
	file := uploadToConversation(t, rig, version, session, conversationOutsider, name, "Words of an outsider.")
	requirePlacement(t, rig, file, "", []string{"person:" + conversationOutsider}, store.UnseenSessionOrigin)
	return file
}

func requireUploadRefusedAsMissing(t *testing.T, rig *conversationPlacementRig, version, session, name string) {
	t.Helper()
	send := func(to string) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, rig.Handler, "/api/"+version+"/agents/"+to+"/artifacts",
			map[string]string{"name": name}, name, "text/plain", []byte("The outsider's next words."), conversationOutsider)
	}
	hidden, missing := send(session), send(absentSession)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("carol's upload to the hidden session at %s: %d %s, and to one that nobody has %d %s; want one 404",
			version, hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

func uploadToConversation(t *testing.T, rig *conversationPlacementRig, version, session, person, name, words string) string {
	t.Helper()
	response := apitest.MultipartRequest(t, rig.Handler, "/api/"+version+"/agents/"+session+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(words), person)
	apitest.RequireTaken(t, person+" uploads "+name+" to "+session+" at "+version, response, http.StatusCreated)
	file := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, response)
	return file.Artifact.ID
}

type storedPlacement struct {
	File, Version *string
	Parties       []string
	Origin        string
}

func requirePlacement(t *testing.T, rig *conversationPlacementRig, file, project string, parties []string, origin string) {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select a.subject_project as file, v.project_key as version, coalesce(v.parties, '{}') as parties, v.writer_origin as origin
		from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1 where a.id = $1`, file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[storedPlacement])
	if err != nil {
		t.Fatal(err)
	}
	if core.Deref(got.File) != project || core.Deref(got.Version) != project || !slices.Equal(got.Parties, parties) || got.Origin != origin {
		t.Errorf("the file is stored under project %q, its version under %q for %v by %q; want %q for %v by %q",
			core.Deref(got.File), core.Deref(got.Version), got.Parties, got.Origin, project, parties, origin)
	}
}

func requireFileReads(t *testing.T, rig *conversationPlacementRig, viewer store.Viewer, file string, want bool) {
	t.Helper()
	for table, column := range map[string]string{"artifacts": "id", "artifact_versions": "artifact_id"} {
		var role string
		var reads bool
		if err := rig.Served.Deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), viewer),
			`select current_user::text, exists (select from public.`+table+` where `+column+` = $1)`, file).Scan(&role, &reads); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || reads != want {
			t.Errorf("%s as %s reads %s of the file: %t, want %t", viewer.Person, role, table, reads, want)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/artifacts/"+file+"/versions/1", nil, viewer.Person)
		if status := map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[want]; read.Code != status {
			t.Errorf("%s reads the file at %s: %d %s, want %d", viewer.Person, version, read.Code, read.Body, status)
		}
	}
}

func conversationFiles(t *testing.T, rig *conversationPlacementRig, session, person string) (int, []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+session+"/artifacts", nil, person)
	if response.Code != http.StatusOK {
		return response.Code, nil
	}
	var ids []string
	for _, file := range apitest.DecodeBody[[]model.Artifact](t, response) {
		ids = append(ids, file.ID)
	}
	return response.Code, ids
}

func TestAFileOfAMemberToAHiddenConversationKeepsItsProject(t *testing.T) {
	t.Parallel()
	rig := newHiddenConversationRig(t)
	member := store.Viewer{Person: "alice", Open: true, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}}
	outsider := store.Viewer{Person: conversationOutsider, Open: true, Sees: []string{apitest.BrokerTestProject}}
	for _, version := range []string{"v1", "v2"} {
		file := uploadToConversation(t, rig, version, placedSession, "alice", version+"-plan.txt", "Words of the private project.")
		requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
		requireFileReads(t, rig, member, file, true)
		requireFileReads(t, rig, outsider, file, false)

		apitest.SeedExec(t, rig.Database, "a later write of the same version by the server", `update artifact_versions set summary = 'read again' where artifact_id = $1`, file)
		requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
	}
}

// TestAFileToAHiddenConversationStaysItsWritersOwn: a session can take a private project between the check of an
// upload's path and the write of its file. The writer may not see the session any more, so the file stays theirs and
// outside the conversation of the session's readers, also after the writer joins the project.
func TestAFileToAHiddenConversationStaysItsWritersOwn(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		session, name := "session-hidden-during-an-upload-at-"+version, version+"-notes.txt"
		rig.useWithoutProject(t, session)
		file := rig.uploadAsTheSessionIsHidden(t, version, session, name, true)
		if status, listed := conversationFiles(t, rig, session, conversationOutsider); status != http.StatusOK || !slices.Equal(listed, []string{file}) {
			t.Errorf("the writer lists %d %v, want their file %s alone", status, listed, file)
		}
		if status, listed := conversationFiles(t, rig, session, "alice"); status != http.StatusOK || len(listed) != 0 {
			t.Errorf("the session's reader lists %d %v, which must leave out the outsider's file %s", status, listed, file)
		}
		requireUploadRefusedAsMissing(t, rig, version, session, name)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, conversationOutsider, "full", apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "a later write of the outsider's versions", `update artifact_versions set summary = 'read again' where writer_origin = $1`, store.UnseenSessionOrigin)
	var kept, placed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*), count(project_key) from artifact_versions where writer_origin = $1`, store.UnseenSessionOrigin).Scan(&kept, &placed); err != nil {
		t.Fatal(err)
	}
	if kept != 2 || placed != 0 {
		t.Errorf("once their writer could see the session, %d of the outsider's versions kept their origin and %d moved into its project; want 2 and 0", kept, placed)
	}
}

func TestASessionsReaderDoesNotWriteAVersionOfAnOutsidersFile(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const limited = "dave@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.PrivateTestProject)
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		session, name := "session-with-an-outsiders-file-at-"+version, version+"-same.txt"
		rig.useWithoutProject(t, session)
		outsiders := rig.uploadAsTheSessionIsHidden(t, version, session, name, true)
		readers := uploadToConversation(t, rig, version, session, "alice", name, "Words of the private project.")
		if readers == outsiders {
			t.Fatalf("the session's reader wrote a version of the outsider's file %s", outsiders)
		}
		requirePlacement(t, rig, readers, apitest.PrivateTestProject, []string{}, "conversation")
		if status, listed := conversationFiles(t, rig, session, "alice"); status != http.StatusOK || !slices.Equal(listed, []string{readers}) {
			t.Errorf("the session's reader lists %d %v, want %s without %s", status, listed, readers, outsiders)
		}

		apitest.SeedExec(t, rig.Database, "a version of the outsider's file by a build without a viewer", `insert into artifact_versions
				(artifact_id, number, content, mime, size, sha256, authors)
			values ($1, 2, '\x61', 'text/plain', 1, repeat('a', 64), '[{"kind":"user","id":"alice"}]')`, outsiders)
		var hidden bool
		if err := rig.Served.Deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: limited, Sees: []string{apitest.PrivateTestProject}}),
			`select not exists (select from artifact_versions where artifact_id = $1 and number = 1) from artifacts where id = $1`, outsiders).Scan(&hidden); err != nil || !hidden {
			t.Fatalf("the limited member sees the outsider's file without its first version: %t, %v, so this row proves nothing", hidden, err)
		}
		if written := uploadToConversation(t, rig, version, session, limited, name, "A limited member's words."); written != readers {
			t.Errorf("the limited member's upload went to the file %s, want a version of the project's %s", written, readers)
		}
	}
}

var conversationFileReads = []string{"v1 list", "v1 slug", "v1 version by slug", "v2 list", "v2 slug"}

func readsThatShow(t *testing.T, rig *conversationPlacementRig, get func(path string) *httptest.ResponseRecorder, session, file string) []string {
	t.Helper()
	type listed struct {
		ID string `json:"id"`
	}
	var slug string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, file).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	base := "/agents/" + session + "/artifacts"
	paths := map[string]string{
		"v1 list": "/api/v1" + base, "v1 slug": "/api/v1" + base + "/" + slug, "v1 version by slug": "/api/v1" + base + "/" + slug + "/versions/1",
		"v2 list": "/api/v2" + base, "v2 slug": "/api/v2" + base + "?slug=" + slug,
	}
	var shown []string
	for _, read := range conversationFileReads {
		response := get(paths[read])
		var ids []listed
		switch read {
		case "v1 list":
			apitest.RequireTaken(t, read, response, http.StatusOK)
			ids = apitest.DecodeBody[[]listed](t, response)
		case "v2 list", "v2 slug":
			apitest.RequireTaken(t, read, response, http.StatusOK)
			answer := apitest.DecodeBody[core.Page[listed]](t, response)
			if ids = answer.Items; answer.Total != len(ids) {
				t.Errorf("the %s of %s counts %d files and lists %d", read, session, answer.Total, len(ids))
			}
		default:
			if response.Code != http.StatusOK && response.Code != http.StatusNotFound {
				t.Errorf("the %s of %s answers %d %s", read, session, response.Code, response.Body)
			}
			if response.Code == http.StatusOK {
				ids = []listed{{ID: file}}
			}
		}
		if slices.Contains(ids, listed{ID: file}) {
			shown = append(shown, read)
		}
	}
	return shown
}

// TestAHiddenConversationsFilesStandOnTheirWritersSide: what a writer who may not see the session sends it is found by
// them and not by the session's readers, and the other way round. A credential of another project proves a session of
// its own, so the route refuses it.
func TestAHiddenConversationsFilesStandOnTheirWritersSide(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	storetest.CompleteSessionHistory(t, rig.Database)
	rig.MakePrivate(t)
	for session, broker := range map[string]bool{"session-that-the-broker-placed": true, "session-that-its-person-placed": false} {
		t.Run(session, func(t *testing.T) {
			rig.useWithoutProject(t, session)
			outsiders := rig.uploadAsTheSessionIsHidden(t, "v1", session, "outsider.txt", broker)
			members := uploadToConversation(t, rig, "v1", session, "alice", "member.txt", "Words of a member.")
			refused := rig.Serve(rig.Caller.PresentingUpload(t, "/api/v1/agents/"+session+"/artifacts", apitest.ScopedToken, "held.txt", "text/plain", []byte("Words of another project.")))
			if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "SESSION_SCOPE" {
				t.Errorf("an upload by a credential of another project: %d %s, want 403 SESSION_SCOPE", refused.Code, refused.Body)
			}

			inside, outside := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt), apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
			inside.Session, inside.Projects, outside.Session = session, []string{apitest.PrivateTestProject}, session
			rig.Broker.Says("a-token-of-"+session, inside)
			rig.Broker.Says("a-token-without-the-project-of-"+session, outside)
			person := func(login string) func(string) *httptest.ResponseRecorder {
				return func(path string) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
				}
			}
			under := func(token string) func(string) *httptest.ResponseRecorder {
				return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
			}
			for _, reader := range []struct {
				name     string
				outsider bool
				get      func(string) *httptest.ResponseRecorder
			}{
				{"the outsider", true, person(conversationOutsider)},
				{"a member of the session's project", false, person("alice")},
				{"the session", false, under("a-token-of-" + session)},
			} {
				ofOutsider, ofMember := []string(nil), conversationFileReads
				if reader.outsider {
					ofOutsider, ofMember = conversationFileReads, nil
				}
				if shown := readsThatShow(t, rig, reader.get, session, outsiders); !slices.Equal(shown, ofOutsider) {
					t.Errorf("%s finds the outsider's file by %v, want %v", reader.name, shown, ofOutsider)
				}
				if shown := readsThatShow(t, rig, reader.get, session, members); !slices.Equal(shown, ofMember) {
					t.Errorf("%s finds the member's file by %v, want %v", reader.name, shown, ofMember)
				}
				apitest.RequireTaken(t, reader.name+" reads the outsider's file by its id", reader.get("/api/v1/artifacts/"+outsiders+"/versions/1"), http.StatusOK)
			}
			if shown := readsThatShow(t, rig, under("a-token-without-the-project-of-"+session), session, outsiders); len(shown) != 0 {
				t.Errorf("the session finds the outsider's file by %v on a credential that does not see its project, want none", shown)
			}
		})
	}
}

// TestAnOutsiderWritesNoVersionOfAMembersFile: the outsider's file takes an address with a drawn suffix, since the next
// free one would tell them that the hidden conversation holds a file of that name.
func TestAnOutsiderWritesNoVersionOfAMembersFile(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	rig.MakePrivate(t)
	drawn := regexp.MustCompile(`^v[12]-shared-txt-[0-9a-f]{8}$`)
	for _, version := range []string{"v1", "v2"} {
		session, name := "session-with-a-members-file-at-"+version, version+"-shared.txt"
		rig.useWithoutProject(t, session)
		members := uploadToConversation(t, rig, version, session, "alice", name, "Words of a member.")
		outsiders := rig.uploadAsTheSessionIsHidden(t, version, session, name, true)
		if outsiders == members {
			t.Errorf("at %s the outsider wrote a version of the member's file %s, which stands in the session's list", version, members)
		}
		var address string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, outsiders).Scan(&address); err != nil || !drawn.MatchString(address) {
			t.Errorf("the outsider's file has the address %q (%v), want one with a drawn suffix", address, err)
		}
		if status, listed := conversationFiles(t, rig, session, "alice"); status != http.StatusOK || !slices.Equal(listed, []string{members}) {
			t.Errorf("the session's reader lists %d %v, want %s without %s", status, listed, members, outsiders)
		}
		if status, listed := conversationFiles(t, rig, session, conversationOutsider); status != http.StatusOK || !slices.Equal(listed, []string{outsiders}) {
			t.Errorf("the outsider lists %d %v, want %s without %s", status, listed, outsiders, members)
		}
	}
}

// TestWhatWasSentToAnUnusedIDStaysListedWhenAHiddenSessionTakesIt holds it for the sender, for a member of the
// session's project and for the session itself, each of whom may read it. A member's next version hides the file's row
// from the sender, who still reads their own version at its address in the conversation.
func TestWhatWasSentToAnUnusedIDStaysListedWhenAHiddenSessionTakesIt(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const words, token = "Words before the session's first use.", "a-token-of-the-session-that-takes-the-id"
	file := uploadToConversation(t, rig, "v1", absentSession, conversationOutsider, "early.txt", words)
	message := testserver.CreatedID(t, apitest.PostAgentMessage(t, rig.Handler, absentSession, map[string]any{"body": words, "delivery": "btw"}, conversationOutsider))
	requirePlacement(t, rig, file, "", []string{"person:" + conversationOutsider}, store.AbsentSessionOrigin)
	apitest.PlaceSession(t, rig.Database, absentSession, apitest.PrivateTestProject, "alice")
	rig.MakePrivate(t)
	itself := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	itself.Session = absentSession
	rig.Broker.Says(token, itself)
	person := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	for reader, get := range map[string]func(string) *httptest.ResponseRecorder{
		"the sender": person(conversationOutsider), "a member of the session's project": person("alice"),
		"the session": func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) },
	} {
		if shown := readsThatShow(t, rig, get, absentSession, file); !slices.Equal(shown, conversationFileReads) {
			t.Errorf("%s finds the file by %v, want %v", reader, shown, conversationFileReads)
		}
		for _, version := range []string{"v1", "v2"} {
			listed := get("/api/" + version + "/agents/" + absentSession + "/messages")
			apitest.RequireTaken(t, reader+" lists the messages on "+version, listed, http.StatusOK)
			if !strings.Contains(listed.Body.String(), `"id":"`+message+`"`) {
				t.Errorf("%s does not find the message %s on %s: %s", reader, message, version, listed.Body)
			}
		}
	}
	if later := uploadToConversation(t, rig, "v1", absentSession, "alice", "early.txt", "A member's next words."); later != file {
		t.Fatalf("the member's upload went to the file %s, want version 2 of %s", later, file)
	}
	for number, want := range map[string]int{"1": http.StatusOK, "2": http.StatusNotFound} {
		read := person(conversationOutsider)("/api/v1/agents/" + absentSession + "/artifacts/early-txt/versions/" + number)
		if read.Code != want || want == http.StatusOK && read.Body.String() != words {
			t.Errorf("the sender reads version %s after the member's: %d %s, want %d", number, read.Code, read.Body, want)
		}
	}
}

func TestAnEarlierBuildsFileToAConversationTakesItsProject(t *testing.T) {
	t.Parallel()
	rig := newHiddenConversationRig(t)
	const file = "6f000000-0000-4000-8000-000000000001"
	apitest.SeedExec(t, rig.Database, "a file that a build without a viewer stores", `with stored as (
			insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1, $2, 'old-txt', 'old.txt', 'file', '{"kind":"user","id":"carol"}') returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, '\x61', 'text/plain', 1, repeat('a', 64), '[{"kind":"user","id":"carol"}]' from stored`, file, placedSession)
	requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
}
