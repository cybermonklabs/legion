//go:build testhooks

package conversations_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

func startConversationFileKeyFill(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the start of the key fill of the conversations' files", `insert into key_fills (table_name, started_at)
		select name, now() from unnest(array['artifacts', 'artifact_versions', 'artifact_version_counts']) name
		on conflict (table_name) do update set started_at = excluded.started_at`)
}

func uploadConversationFile(t *testing.T, rig *testserver.PrivateProjectRig, login, name, content string) core.ArtifactUploadResponse {
	t.Helper()
	response := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(content), login)
	apitest.RequireTaken(t, "upload "+name+" as "+login, response, http.StatusCreated)
	return apitest.DecodeBody[core.ArtifactUploadResponse](t, response)
}

func requireConversationVersions(t *testing.T, rig *testserver.PrivateProjectRig, artifactID, person string, want []int) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: person})
	var role string
	if err := rig.Served.Deps.Store.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("raw version reader: role=%q error=%v, want %s", role, err, store.RequestRole)
	}
	rows, err := rig.Served.Deps.Store.Pool.Query(ctx, `select number from artifact_versions where artifact_id = $1 order by number`, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%s's raw versions = %v, error=%v, want %v", person, got, err, want)
	}
}

// TestEachVersionOfAConversationFileIsItsWritersOwn: of two limited members who each wrote a version of a file, neither
// is shown the other's. The second writer cannot read the first version, so no read may need it to find the file, and no
// count tells of it.
func TestEachVersionOfAConversationFileIsItsWritersOwn(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	startConversationFileKeyFill(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's original words.")
	second := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's replacement words.")
	for _, row := range []struct {
		statement string
		want      []string
	}{
		{`select parties from artifact_versions where artifact_id = $1 and number = 1`, []string{"person:alice"}},
		{`select parties from artifact_versions where artifact_id = $1 and number = 2`, []string{"person:bob"}},
		{`select parties from artifacts where id = $1`, []string{"person:bob"}},
		{`select parties from artifact_version_counts where artifact_id = $1`, []string{"person:bob"}},
	} {
		var parties []string
		if err := rig.Database.Pool.QueryRow(t.Context(), row.statement, first.Artifact.ID).Scan(&parties); err != nil || !slices.Equal(parties, row.want) {
			t.Fatalf("stored parties = %v, error=%v, want %v for %s", parties, err, row.want, row.statement)
		}
	}
	if second.Artifact.ID != first.Artifact.ID || second.Version.Number != 2 {
		t.Fatalf("replacement = %+v, want version 2 of %s", second, first.Artifact.ID)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "restricted", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	for _, version := range []string{"v1", "v2"} {
		base := "/api/" + version + "/artifacts/" + first.Artifact.ID + "/versions/"
		own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+"2", nil, "bob")
		if own.Code != http.StatusOK || own.Body.String() != "Bob's replacement words." {
			t.Fatalf("bob reads their own version at %s: %d %s", version, own.Code, own.Body)
		}
		for person, number := range map[string]string{"alice": "2", "bob": "1"} {
			if hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+number, nil, person); hidden.Code != http.StatusNotFound {
				t.Errorf("%s reads the other writer's version at %s: %d %s", person, version, hidden.Code, hidden.Body)
			}
		}
	}
	current := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/artifacts/"+first.Artifact.ID, nil, "alice")
	apitest.RequireTaken(t, "Alice reads the current file owned by Bob", current, http.StatusNotFound)
	listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+first.Artifact.ID+"/versions", nil, "bob")
	apitest.RequireTaken(t, "Bob lists their versions", listed, http.StatusOK)
	page := apitest.DecodeBody[struct {
		Items []model.Version `json:"items"`
		Total int             `json:"total"`
	}](t, listed)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Number != 2 {
		t.Errorf("Bob's version page = %+v, want only their version 2 and total 1", page)
	}
	for _, path := range []string{"/api/v2/agents/" + apitest.AgentSession + "/artifacts", "/api/v1/agents/" + apitest.AgentSession + "/artifacts/" + first.Artifact.Slug + "/versions/2"} {
		held := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		if held.Code != http.StatusForbidden || apitest.ResponseCode(t, held) != "RESTRICTED_MEMBER" {
			t.Errorf("a limited member reads the conversation at %s: %d %s, want 403 RESTRICTED_MEMBER", path, held.Code, held.Body)
		}
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "alice", []int{1})
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", []int{2})
	for _, person := range []string{"alice", "bob"} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person})
		var current bool
		if err := rig.Served.Deps.Store.Pool.QueryRow(ctx, `select exists(select 1 from artifact_version_counts where artifact_id = $1)`,
			first.Artifact.ID).Scan(&current); err != nil || current != (person == "bob") {
			t.Fatalf("%s reads the current count projection: visible=%t error=%v", person, current, err)
		}
	}
}

func TestALimitedMemberCannotTakeAColleaguesTextByWritingToTheFile(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	startConversationFileKeyFill(t, rig.Database)
	storetest.CompleteSessionHistory(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's private original.")
	uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's own text.")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	apitest.SeedExec(t, rig.Database, "Bob's own upload session", `insert into agent_sessions (id, person) values ($1, 'bob') on conflict (id) do update set person = excluded.person, project_key = null`, apitest.AgentSession)
	third := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's next text.")
	if third.Artifact.ID != first.Artifact.ID || third.Version.Number != 3 {
		t.Fatalf("limited replacement = %+v, want version 3 of %s", third, first.Artifact.ID)
	}
	for _, version := range []string{"v1", "v2"} {
		base := "/api/" + version + "/artifacts/" + first.Artifact.ID
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+"/versions/1", nil, "bob")
		missing := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+"/versions/99", nil, "bob")
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code ||
			strings.ReplaceAll(hidden.Body.String(), "version 1", "version 99") != missing.Body.String() {
			t.Errorf("%s hidden version: %d %s; missing: %d %s", version, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+"/versions/3", nil, "bob")
		if own.Code != http.StatusOK || own.Body.String() != "Bob's next text." {
			t.Errorf("%s replacement reads %d %s", version, own.Code, own.Body.String())
		}
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", []int{2, 3})
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "restricted", "")
	requireConversationVersions(t, rig, first.Artifact.ID, "alice", []int{1})
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{`{"summary":"Take the file."}`, `{"summary":""}`, `{`} {
			answer := func(id, key string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/artifacts/"+id+"/versions", strings.NewReader(body))
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Idempotency-Key", key)
				return rig.Serve(request)
			}
			key := "hidden-" + version + strconv.Itoa(len(body))
			hidden := answer(first.Artifact.ID, key)
			replayed := answer(first.Artifact.ID, key)
			missing := answer(apitest.MissingDocument, "missing-"+version+strconv.Itoa(len(body)))
			if hidden.Code != missing.Code || !bytes.Equal(hidden.Body.Bytes(), missing.Body.Bytes()) ||
				replayed.Code != hidden.Code || !bytes.Equal(replayed.Body.Bytes(), hidden.Body.Bytes()) ||
				(strings.Contains(body, "Take") && hidden.Code != http.StatusNotFound) {
				t.Errorf("%s body %q: hidden %d %s; replay %d %s; missing %d %s", version, body,
					hidden.Code, hidden.Body.String(), replayed.Code, replayed.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
}

func TestAnUploadUnderAHiddenFilesNameMakesTheCallersOwnFile(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	startConversationFileKeyFill(t, rig.Database)
	storetest.CompleteSessionHistory(t, rig.Database)
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's hidden file.")
	firstV2 := uploadConversationFile(t, rig, "alice", "report.txt", "Alice's hidden v2-name file.")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	apitest.SeedExec(t, rig.Database, "Bob's own upload session", `insert into agent_sessions (id, person) values ($1, 'bob') on conflict (id) do update set person = excluded.person, project_key = null`, apitest.AgentSession)
	second := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's independent file.")
	if second.Artifact.ID == first.Artifact.ID || second.Artifact.Slug != "notes-txt-2" || second.Version.Number != 1 || len(second.Artifact.Versions) != 1 {
		t.Fatalf("same-name upload = %+v, want a new file notes-txt-2 with its own first version", second)
	}
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("Bob's v2 independent file."))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/agents/"+apitest.AgentSession+"/artifacts", body)
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-Dispatch-User", "bob")
	request.Header.Set("Idempotency-Key", "hidden-name-v2")
	v2Upload := rig.Serve(request)
	apitest.RequireTaken(t, "v2 upload under a hidden file's name", v2Upload, http.StatusCreated)
	v2File := apitest.DecodeBody[core.ArtifactUploadV2](t, v2Upload)
	if v2File.Artifact.ID == firstV2.Artifact.ID || v2File.Artifact.Slug != "report-txt-2" || v2File.Version.Number != 1 ||
		v2File.Artifact.VersionCount != 1 {
		t.Fatalf("v2 hidden-name upload = %+v, want report-txt-2 with only its own first version", v2File)
	}
	readV2 := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+v2File.Artifact.ID+"/versions/1", nil, "bob")
	if readV2.Code != http.StatusOK || readV2.Body.String() != "Bob's v2 independent file." {
		t.Fatalf("read v2-uploaded file: %d %s", readV2.Code, readV2.Body.String())
	}
	hiddenV2 := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+firstV2.Artifact.ID+"/versions/1", nil, "bob")
	apitest.RequireTaken(t, "v2 upload discloses none of the earlier file", hiddenV2, http.StatusNotFound)
	for _, version := range []string{"v1", "v2"} {
		base := "/api/" + version + "/artifacts/"
		for _, suffix := range []string{"", "/versions/1"} {
			hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+first.Artifact.ID+suffix, nil, "bob")
			apitest.RequireTaken(t, "Bob reads Alice's hidden file", hidden, http.StatusNotFound)
		}
		own := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+second.Artifact.ID+"/versions/1", nil, "bob")
		if own.Code != http.StatusOK || own.Body.String() != "Bob's independent file." {
			t.Errorf("%s own file reads %d %s", version, own.Code, own.Body.String())
		}
		original := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+first.Artifact.ID+"/versions/1", nil, "alice")
		if original.Code != http.StatusOK || original.Body.String() != "Alice's hidden file." {
			t.Errorf("%s original file reads %d %s", version, original.Code, original.Body.String())
		}
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", nil)
	requireConversationVersions(t, rig, second.Artifact.ID, "bob", []int{1})
}

func TestConversationUploadRejectsUnseenSessionsBeforeReadingBody(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: memory})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	const otherPerson, privateSession, missing = "hidden-conversation-upload", "private-conversation-upload", "missing-conversation-upload"
	const unproven = "own-conversation-upload-of-an-incomplete-history"
	apitest.SeedExec(t, rig.Database, "another person's upload session", `insert into agent_sessions (id, person) values ($1, 'alice')`, otherPerson)
	apitest.SeedExec(t, rig.Database, "the limited member's session, whose history is incomplete", `insert into agent_sessions (id, person) values ($1, 'bob')`, unproven)
	apitest.PlaceSession(t, rig.Database, privateSession, apitest.PrivateTestProject, "alice")
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, keyed := range []bool{false, true} {
			for _, malformed := range []bool{false, true} {
				send := func(session string) *httptest.ResponseRecorder {
					t.Helper()
					body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "refused.txt"},
						"refused.txt", "text/plain", []byte("A refused conversation upload."))
					if err != nil {
						t.Fatal(err)
					}
					if malformed {
						body = bytes.NewBufferString("{")
						contentType = "application/json"
					}
					counted := &apitest.CountingBody{Reader: body}
					request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/"+session+"/artifacts", counted)
					request.Header.Set("Content-Type", contentType)
					request.Header.Set("X-Dispatch-User", "bob")
					request.Header.Set("Expect", "100-continue")
					if keyed {
						request.Header.Set("Idempotency-Key", "unseen-upload-"+version+"-"+session+"-"+strconv.FormatBool(malformed))
					}
					response := rig.Serve(request)
					if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "NOT_FOUND" {
						t.Errorf("%s keyed=%t malformed=%t to %s: %d %s, want 404 NOT_FOUND",
							version, keyed, malformed, session, response.Code, response.Body)
					}
					if read := counted.ReadField.Load(); read != 0 {
						t.Errorf("%s keyed=%t malformed=%t to %s read %d body bytes before refusal",
							version, keyed, malformed, session, read)
					}
					return response
				}
				absent := send(missing)
				for _, hidden := range []string{otherPerson, privateSession, unproven} {
					refused := send(hidden)
					if refused.Code != absent.Code ||
						strings.ReplaceAll(refused.Body.String(), hidden, missing) != absent.Body.String() {
						t.Errorf("%s hidden %s = %d %s; missing = %d %s",
							version, hidden, refused.Code, refused.Body, absent.Code, absent.Body)
					}
				}
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = any($1)`, []string{otherPerson, privateSession, unproven, missing}); rows != 0 {
					t.Errorf("refused uploads left %d artifact rows", rows)
				}
				if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); keys != 0 {
					t.Errorf("refused uploads claimed %d request keys", keys)
				}
				if objects := memory.Len(); objects != 0 {
					t.Errorf("refused uploads stored %d file objects", objects)
				}
			}
		}
	}
}

func TestConversationUploadKeepsOwnLimitedAndFullMemberAdmission(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: memory})
	storetest.CompleteSessionHistory(t, rig.Database)
	startConversationFileKeyFill(t, rig.Database)
	const own, open = "own-conversation-upload", "open-conversation-upload"
	const hidden, missing = "hidden-conversation-upload", "missing-conversation-upload"
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", "")
	apitest.SeedExec(t, rig.Database, "the limited member's own session", `insert into agent_sessions (id, person) values ($1, 'bob')`, own)
	apitest.SeedExec(t, rig.Database, "a session of no project", `insert into agent_sessions (id, person) values ($1, 'alice')`, open)
	apitest.PlaceSession(t, rig.Database, hidden, apitest.PrivateTestProject, "alice")
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, writer := range []struct{ person, session string }{{"bob", own}, {"carol", open}} {
			name := version + "-" + writer.session + ".txt"
			words := writer.person + "'s own " + name
			body, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/plain", []byte(words))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/"+writer.session+"/artifacts", body)
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("X-Dispatch-User", writer.person)
			request.Header.Set("Idempotency-Key", "admitted-upload-"+name)
			uploaded := rig.Serve(request)
			apitest.RequireTaken(t, writer.person+" uploads to "+writer.session+" at "+version, uploaded, http.StatusCreated)
			file := apitest.DecodeBody[struct {
				Artifact struct {
					ID     string `json:"id"`
					RefKey string `json:"ref_key"`
				} `json:"artifact"`
				Version struct {
					Number int `json:"number"`
				} `json:"version"`
			}](t, uploaded)
			if file.Version.Number != 1 || !strings.HasPrefix(file.Artifact.RefKey, "agent/"+writer.session+"/") {
				t.Errorf("%s uploaded artifact = %+v, want version 1 under agent/%s/", name, file, writer.session)
			}
			var session, actorKind, actorID, subjectProject, versionProject string
			var parties, versionParties []string
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select a.session_id, a.created_by->>'kind', a.created_by->>'id',
					a.parties, v.parties, coalesce(a.subject_project, ''), coalesce(v.project_key, '')
				from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1
				where a.id = $1
			`, file.Artifact.ID).Scan(&session, &actorKind, &actorID, &parties, &versionParties, &subjectProject, &versionProject); err != nil {
				t.Fatal(err)
			}
			want := []string{"person:" + writer.person}
			if session != writer.session || actorKind != "user" || actorID != writer.person ||
				!slices.Equal(parties, want) || !slices.Equal(versionParties, want) || subjectProject != "" || versionProject != "" {
				t.Errorf("%s stored session=%s writer=%s:%s parties=%v version parties=%v subject_project=%q version_project=%q",
					name, session, actorKind, actorID, parties, versionParties, subjectProject, versionProject)
			}
			read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/artifacts/"+file.Artifact.ID+"/versions/1", nil, writer.person)
			if read.Code != http.StatusOK || read.Body.String() != words {
				t.Errorf("%s reads its writer's bytes: %d %s, want %q", name, read.Code, read.Body, words)
			}
		}
	}
	if objects := memory.Len(); objects != 4 {
		t.Errorf("accepted uploads stored %d file objects, want 4", objects)
	}
	for _, version := range []string{"v1", "v2"} {
		send := func(session string) *httptest.ResponseRecorder {
			t.Helper()
			body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "refused.txt"}, "refused.txt", "text/plain", []byte("A refused upload."))
			if err != nil {
				t.Fatal(err)
			}
			counted := &apitest.CountingBody{Reader: body}
			request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/"+session+"/artifacts", counted)
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("X-Dispatch-User", "carol")
			request.Header.Set("Expect", "100-continue")
			request.Header.Set("Idempotency-Key", "refused-upload-"+version+"-"+session)
			refused := rig.Serve(request)
			if read := counted.ReadField.Load(); refused.Code != http.StatusNotFound || read != 0 {
				t.Errorf("a full member uploads to %s at %s: %d %s after %d body bytes, want 404 before reading", session, version, refused.Code, refused.Body, read)
			}
			return refused
		}
		if refused, absent := send(hidden), send(missing); refused.Body.String() != absent.Body.String() {
			t.Errorf("%s answers a full member %s for a hidden session and %s for a missing one", version, refused.Body, absent.Body)
		}
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = any($1)`, []string{hidden, missing}); rows != 0 {
		t.Errorf("refused uploads left %d artifact rows", rows)
	}
	if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key like 'refused-upload-%'`); keys != 0 {
		t.Errorf("refused uploads claimed %d request keys", keys)
	}
	if objects := memory.Len(); objects != 4 {
		t.Errorf("refused uploads left %d file objects, want the 4 of the accepted ones", objects)
	}
}

func TestConversationUploadPreservesSessionScopeAndIDValidation(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: memory})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "restricted", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", "")
	const hidden, missing, token = "hidden-scoped-upload", "missing-scoped-upload", "conversation-upload-session-scope"
	apitest.SeedExec(t, rig.Database, "another person's scoped upload session", `insert into agent_sessions (id, person) values ($1, 'bob')`, hidden)
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	for _, version := range []string{"v1", "v2"} {
		for index, session := range []string{hidden, missing, "invalid%20session"} {
			path := "/api/" + version + "/agents/" + session + "/artifacts"
			request := rig.Caller.PresentingUpload(t, path, token, "scope.txt", "text/plain", []byte("No scoped upload."))
			counted := &apitest.CountingBody{Reader: request.Body}
			request.Body = io.NopCloser(counted)
			request.Header.Set("Expect", "100-continue")
			request.Header.Set("Idempotency-Key", "scoped-upload-"+version+"-"+strconv.Itoa(index))
			refused := rig.Serve(request)
			if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "SESSION_SCOPE" || counted.ReadField.Load() != 0 {
				t.Errorf("%s session scope: %d %s, read %d bytes; want 403 SESSION_SCOPE before reading",
					path, refused.Code, refused.Body, counted.ReadField.Load())
			}
		}
		counted := &apitest.CountingBody{Reader: strings.NewReader("{")}
		request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/invalid%20session/artifacts", counted)
		request.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Expect", "100-continue")
		request.Header.Set("Idempotency-Key", "invalid-upload-"+version+"-limited")
		refused := rig.Serve(request)
		if refused.Code != http.StatusNotFound || apitest.ResponseCode(t, refused) != "NOT_FOUND" || counted.ReadField.Load() != 0 {
			t.Errorf("%s invalid session as limited member: %d %s, read %d bytes; want the 404 of a session that they may not read, before reading",
				version, refused.Code, refused.Body, counted.ReadField.Load())
		}
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "invalid.txt"}, "invalid.txt", "text/plain", []byte("No invalid session upload."))
		if err != nil {
			t.Fatal(err)
		}
		fullRequest := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/invalid%20session/artifacts", body)
		fullRequest.Header.Set("X-Dispatch-User", "carol")
		fullRequest.Header.Set("Content-Type", contentType)
		fullRequest.Header.Set("Idempotency-Key", "invalid-upload-"+version+"-full")
		fullRefused := rig.Serve(fullRequest)
		if fullRefused.Code != http.StatusBadRequest || apitest.ResponseCode(t, fullRefused) != "INVALID_SESSION_ID" ||
			fullRefused.Header().Get("Idempotency-Key") == "" {
			t.Errorf("%s invalid session as full member: %d %v %s; want 400 INVALID_SESSION_ID that names its key",
				version, fullRefused.Code, fullRefused.Header(), fullRefused.Body)
		}
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id is not null`); rows != 0 {
		t.Errorf("refused scope and ID inputs left %d artifact rows", rows)
	}
	if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login <> 'carol'`); keys != 0 {
		t.Errorf("refused scope and ID inputs of limited callers claimed %d request keys", keys)
	}
	if objects := memory.Len(); objects != 0 {
		t.Errorf("refused scope and ID inputs stored %d file objects", objects)
	}
}
