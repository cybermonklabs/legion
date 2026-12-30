//go:build testhooks

package conversations_test

import (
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
)

var (
	readerUUIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	readerTimePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
)

const placedSession, absentSession = "session-of-a-private-project", "session-that-nobody-has"

func newConversationPlacementRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", "")
	apitest.SeedExec(t, rig.Database, "a private project's session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, placedSession, apitest.PrivateTestProject)
	rig.MakePrivate(t)
	return rig
}

func uploadToConversation(t *testing.T, rig *testserver.PrivateProjectRig, version, session, person, name, words string) (string, string) {
	t.Helper()
	response := apitest.MultipartRequest(t, rig.Handler, "/api/"+version+"/agents/"+session+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(words), person)
	apitest.RequireTaken(t, person+" uploads "+name+" to "+session+" at "+version, response, http.StatusCreated)
	file := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, response)
	return file.Artifact.ID, response.Body.String()
}

type storedPlacement struct {
	File, Version *string
	Parties       []string
	Origin        string
}

func requirePlacement(t *testing.T, rig *testserver.PrivateProjectRig, file, project string, parties []string, origin string) {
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

func requireFileReads(t *testing.T, rig *testserver.PrivateProjectRig, viewer store.Viewer, file string, want bool) {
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

func conversationFiles(t *testing.T, rig *testserver.PrivateProjectRig, session, person string) (int, []string) {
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
	rig := newConversationPlacementRig(t)
	member := store.Viewer{Person: "alice", Open: true, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}}
	outsider := store.Viewer{Person: "carol", Open: true, Sees: []string{apitest.BrokerTestProject}}
	for _, version := range []string{"v1", "v2"} {
		file, _ := uploadToConversation(t, rig, version, placedSession, "alice", version+"-plan.txt", "Words of the private project.")
		requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
		requireFileReads(t, rig, member, file, true)
		requireFileReads(t, rig, outsider, file, false)

		apitest.SeedExec(t, rig.Database, "a later write of the same version by the server", `update artifact_versions set summary = 'read again' where artifact_id = $1`, file)
		requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
	}
}

func TestAFileToAHiddenConversationStaysItsWritersOwn(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	for _, version := range []string{"v1", "v2"} {
		name, words := version+"-notes.txt", "Words of an outsider."
		if version == "v1" {
			uploadToConversation(t, rig, version, placedSession, "alice", name, "A file that takes the plain address.")
		}
		hidden, hiddenAnswer := uploadToConversation(t, rig, version, placedSession, "carol", name, words)
		missing, missingAnswer := uploadToConversation(t, rig, version, absentSession, "carol", name, words)
		requirePlacement(t, rig, hidden, "", []string{"person:carol"}, store.UnseenSessionOrigin)
		requirePlacement(t, rig, missing, "", []string{"person:carol"}, store.AbsentSessionOrigin)
		if got, want := conversationAnswer(t, hiddenAnswer, hidden, placedSession), conversationAnswer(t, missingAnswer, missing, absentSession); got != want {
			t.Errorf("the hidden conversation answers %s\nand the missing one %s", got, want)
		}
		hiddenStatus, hiddenList := conversationFiles(t, rig, placedSession, "carol")
		missingStatus, missingList := conversationFiles(t, rig, absentSession, "carol")
		if hiddenStatus != missingStatus || slices.Contains(hiddenList, hidden) != slices.Contains(missingList, missing) || len(hiddenList) != len(missingList) {
			t.Errorf("carol lists the hidden conversation as %d %v and the missing one as %d %v", hiddenStatus, hiddenList, missingStatus, missingList)
		}
		if status, listed := conversationFiles(t, rig, placedSession, "alice"); status != http.StatusOK || slices.Contains(listed, hidden) {
			t.Errorf("the session's reader lists %d %v, which must leave out the outsider's file %s", status, listed, hidden)
		}
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "a later write of the outsider's versions", `update artifact_versions set summary = 'read again' where writer_origin = $1`, store.UnseenSessionOrigin)
	if placed := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where writer_origin = $1 and project_key is not null`, store.UnseenSessionOrigin); placed != 0 {
		t.Errorf("%d versions moved into the session's project once their writer could see it", placed)
	}
}

func TestASessionsReaderDoesNotWriteAVersionOfAnOutsidersFile(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const limited = "dave"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.PrivateTestProject)
	for _, version := range []string{"v1", "v2"} {
		name := version + "-same.txt"
		outsiders, _ := uploadToConversation(t, rig, version, placedSession, "carol", name, "Words of an outsider.")
		readers, _ := uploadToConversation(t, rig, version, placedSession, "alice", name, "Words of the private project.")
		if readers == outsiders {
			t.Fatalf("the session's reader wrote a version of the outsider's file %s", outsiders)
		}
		requirePlacement(t, rig, readers, apitest.PrivateTestProject, []string{}, "conversation")
		requirePlacement(t, rig, outsiders, "", []string{"person:carol"}, store.UnseenSessionOrigin)
		if status, listed := conversationFiles(t, rig, placedSession, "alice"); status != http.StatusOK || !slices.Contains(listed, readers) || slices.Contains(listed, outsiders) {
			t.Errorf("the session's reader lists %d %v, want %s without %s", status, listed, readers, outsiders)
		}
		again, _ := uploadToConversation(t, rig, version, placedSession, "carol", name, "The outsider's next words.")
		if again != outsiders {
			t.Errorf("the outsider's second upload went to the file %s, want a version of their own %s", again, outsiders)
		}

		apitest.SeedExec(t, rig.Database, "a version of the outsider's file by a build without a viewer", `insert into artifact_versions
				(artifact_id, number, content, mime, size, sha256, authors)
			values ($1, 3, '\x61', 'text/plain', 1, repeat('a', 64), '[{"kind":"user","id":"alice"}]')`, outsiders)
		var hidden bool
		if err := rig.Served.Deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: limited, Sees: []string{apitest.PrivateTestProject}}),
			`select not exists (select from artifact_versions where artifact_id = $1 and number = 1) from artifacts where id = $1`, outsiders).Scan(&hidden); err != nil || !hidden {
			t.Fatalf("the limited member sees the outsider's file without its first version: %t, %v, so this row proves nothing", hidden, err)
		}
		if shown := readsThatShow(t, rig, func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, limited)
		}, placedSession, outsiders); len(shown) != 0 {
			t.Errorf("a member who may not read the outsider's first version finds the file by %v, want none", shown)
		}
		if written, _ := uploadToConversation(t, rig, version, placedSession, limited, name, "A limited member's words."); written != readers {
			t.Errorf("the limited member's upload went to the file %s, want a version of the project's %s", written, readers)
		}
	}
}

var conversationFileReads = []string{"v1 list", "v1 slug", "v1 version by slug", "v2 list", "v2 slug"}

func readsThatShow(t *testing.T, rig *testserver.PrivateProjectRig, get func(path string) *httptest.ResponseRecorder, session, file string) []string {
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
	const personalSession = "session-that-its-person-placed"
	apitest.SeedExec(t, rig.Database, "a session that no broker placed", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, false, 'alice')`, personalSession, apitest.PrivateTestProject)
	for _, session := range []string{placedSession, personalSession} {
		t.Run(session, func(t *testing.T) {
			outsiders, _ := uploadToConversation(t, rig, "v1", session, "carol", "outsider.txt", "Words of an outsider.")
			requirePlacement(t, rig, outsiders, "", []string{"person:carol"}, store.UnseenSessionOrigin)
			members, _ := uploadToConversation(t, rig, "v1", session, "alice", "member.txt", "Words of a member.")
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
				{"the outsider", true, person("carol")},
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

func TestAnOutsiderWritesNoVersionOfAMembersFile(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	for _, version := range []string{"v1", "v2"} {
		name := version + "-shared.txt"
		members, _ := uploadToConversation(t, rig, version, placedSession, "alice", name, "Words of a member.")
		outsiders, _ := uploadToConversation(t, rig, version, placedSession, "carol", name, "Words of an outsider.")
		if outsiders == members {
			t.Errorf("at %s the outsider wrote a version of the member's file %s, which stands in the session's list", version, members)
		}
		if status, listed := conversationFiles(t, rig, placedSession, "alice"); status != http.StatusOK || !slices.Contains(listed, members) || slices.Contains(listed, outsiders) {
			t.Errorf("the session's reader lists %d %v, want %s without %s", status, listed, members, outsiders)
		}
	}
}

// TestWhatWasSentToAnUnusedIDStaysListedWhenAHiddenSessionTakesIt holds it for the sender, for a member of the
// session's project and for the session itself, each of whom may read it.
func TestWhatWasSentToAnUnusedIDStaysListedWhenAHiddenSessionTakesIt(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const words, token = "Words before the session's first use.", "a-token-of-the-session-that-takes-the-id"
	file, _ := uploadToConversation(t, rig, "v1", absentSession, "carol", "early.txt", words)
	message := testserver.CreatedID(t, apitest.PostAgentMessage(t, rig.Handler, absentSession, map[string]any{"body": words, "delivery": "btw"}, "carol"))
	apitest.SeedExec(t, rig.Database, "a hidden session takes the id", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, absentSession, apitest.PrivateTestProject)
	itself := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	itself.Session = absentSession
	rig.Broker.Says(token, itself)
	person := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	for reader, get := range map[string]func(string) *httptest.ResponseRecorder{
		"the sender": person("carol"), "a member of the session's project": person("alice"),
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
}

func TestAnEarlierBuildsFileToAConversationTakesItsProject(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const file = "6f000000-0000-4000-8000-000000000001"
	apitest.SeedExec(t, rig.Database, "a file that a build without a viewer stores", `with stored as (
			insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1, $2, 'old-txt', 'old.txt', 'file', '{"kind":"user","id":"carol"}') returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, '\x61', 'text/plain', 1, repeat('a', 64), '[{"kind":"user","id":"carol"}]' from stored`, file, placedSession)
	requirePlacement(t, rig, file, apitest.PrivateTestProject, []string{}, "conversation")
}

func conversationAnswer(t *testing.T, answer, file, session string) string {
	t.Helper()
	answer = strings.ReplaceAll(strings.ReplaceAll(answer, file, "FILE"), session, "SESSION")
	answer = strings.ReplaceAll(answer, "-"+file[:8], "-ID")
	return readerUUIDPattern.ReplaceAllString(readerTimePattern.ReplaceAllString(answer, "TIME"), "ID")
}
