//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEachV2ArtifactRowCarriesTheFactsOfItsNewestVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nThe first draft.\n")
	secondDraft := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nThe second draft, which says a good deal more than the first.\n",
		"precondition": apitest.UploadBase(t, handler, first.Artifact.ID),
	}, "alice")
	if secondDraft.Code != http.StatusCreated {
		t.Fatalf("upload the second draft under /api/v2: %d %s", secondDraft.Code, secondDraft.Body.String())
	}
	uploaded := apitest.DecodeBody[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
		Version  model.Version              `json:"version"`
	}](t, secondDraft)
	var notes string
	if err := json.Unmarshal(uploaded.Artifact["id"], &notes); err != nil {
		t.Fatalf("read the uploaded document's id: %v", err)
	}
	if facts := apitest.NewestVersionFactsOf(t, uploaded.Artifact); uploaded.Version.Number != 2 || facts.Number == nil ||
		*facts.Number != 2 || *facts.Count != 2 || facts.At == nil || !facts.At.Equal(uploaded.Version.CreatedAt) ||
		!reflect.DeepEqual(facts.Size, uploaded.Version.Size) {
		t.Fatalf("the upload of version %d answers the row %v, want it newest and the second", uploaded.Version.Number, uploaded.Artifact)
	}
	content := []byte("A log the issue keeps, its bytes counted.\n")
	logged := apitest.MultipartRequest(t, handler, artifacts, map[string]string{"name": "log.txt"}, "log.txt", "text/plain", content, "alice")
	if logged.Code != http.StatusCreated {
		t.Fatalf("upload the log: %d %s", logged.Code, logged.Body.String())
	}
	file := apitest.DecodeBody[apitest.UploadedArtifact](t, logged).Artifact.ID
	stored := func(slug string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(t.Context(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'CORE', $2, $2, 'file', '{"kind":"human","id":"alice"}') returning id::text`, issue.Key, slug).Scan(&id); err != nil {
			t.Fatalf("store the file %s: %v", slug, err)
		}
		return id
	}
	unsized, none := stored("unsized-bin"), stored("unversioned-bin")
	apitest.SeedExec(t, database, "a version that records no size", `insert into artifact_versions (artifact_id, number) values ($1, 1)`, unsized)

	listed := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts", nil, "alice"))
	rows := map[string]apitest.NewestVersionFacts{}
	for _, row := range listed.Items {
		var id string
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatalf("read a row's id: %v", err)
		}
		rows[id] = apitest.NewestVersionFactsOf(t, row)
	}
	for id, want := range map[string]struct {
		count int
		sized bool
	}{notes: {2, true}, file: {1, true}, unsized: {1, false}, none: {0, false}} {
		facts, held := rows[id]
		switch {
		case !held:
			t.Errorf("the issue's list holds no row of %s", id)
		case *facts.Count != want.count || (facts.Number == nil) != (want.count == 0) || (facts.At == nil) != (want.count == 0) ||
			(facts.Size != nil) != want.sized:
			t.Errorf("the row of %s says %d versions, the newest %v at %v of %v bytes; want %d versions, a size %t",
				id, *facts.Count, facts.Number, facts.At, facts.Size, want.count, want.sized)
		}
	}
	if size := rows[file].Size; size == nil || *size != len(content) {
		t.Errorf("the log's row says latest_version_size %v, want the %d bytes it stores", size, len(content))
	}
	read := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+none, nil, "alice"))
	if facts := apitest.NewestVersionFactsOf(t, read); facts.Number != nil || facts.At != nil || facts.Size != nil || *facts.Count != 0 {
		t.Errorf("GET /api/v2/artifacts/{id} of an artifact with no version answers %v, want null, null, null and 0", read)
	}

	renamedResponse := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+notes, map[string]any{"name": "Renamed notes.md"}, "alice")
	if renamedResponse.Code != http.StatusOK {
		t.Fatalf("rename the notes under /api/v2: %d %s", renamedResponse.Code, renamedResponse.Body.String())
	}
	renamed := apitest.DecodeBody[map[string]json.RawMessage](t, renamedResponse)
	if facts := apitest.NewestVersionFactsOf(t, renamed); !reflect.DeepEqual(facts.Number, rows[notes].Number) ||
		!reflect.DeepEqual(facts.Size, rows[notes].Size) || *facts.Count != *rows[notes].Count || facts.At == nil ||
		!facts.At.Equal(*rows[notes].At) {
		t.Errorf("the rename's answer says %v, and the issue's list %+v", renamed, rows[notes])
	}

	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	citing := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	var slug string
	if err := database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, notes).Scan(&slug); err != nil {
		t.Fatalf("read the document's slug: %v", err)
	}
	apitest.CreateReferenceAPIComment(t, handler, citing.Key, "dispatch://"+issue.Key+"/artifact/"+slug)
	closure := apitest.DecodeBody[core.PageForTest[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+citing.Key+"/references", nil, "alice"))
	if len(closure.Items) != 1 {
		t.Fatalf("the citing issue's closure holds %d members, want the document", len(closure.Items))
	}
	member := closure.Items[0].Artifact
	if facts := apitest.NewestVersionFactsOf(t, member); !reflect.DeepEqual(facts.Number, rows[notes].Number) ||
		!reflect.DeepEqual(facts.Size, rows[notes].Size) || *facts.Count != *rows[notes].Count || facts.At == nil ||
		!facts.At.Equal(*rows[notes].At) {
		t.Errorf("the closure's member says %v, and the issue's list %+v", member, rows[notes])
	}
	if _, still := member["versions"]; still {
		t.Errorf("the closure's member carries versions[], which GET /api/v2/artifacts/{id}/versions lists")
	}

	citation := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "citation.md",
		"# Citation\n\nSee dispatch://"+issue.Key+"/artifact/unversioned-bin for the file.\n").Artifact.ID
	out := apitest.DecodeBody[core.PageForTest[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+citation+"/references?direction=out", nil, "alice"))
	var cited map[string]json.RawMessage
	for _, item := range out.Items {
		var id string
		if json.Unmarshal(item.Artifact["id"], &id) == nil && id == none {
			cited = item.Artifact
		}
	}
	if cited == nil {
		t.Fatalf("the citation's references answer %d items, none the artifact with no version", len(out.Items))
	}
	if facts := apitest.NewestVersionFactsOf(t, cited); facts.Number != nil || facts.At != nil || facts.Size != nil || *facts.Count != 0 {
		t.Errorf("the citation's reference to an artifact with no version answers %v, want null, null, null and 0", cited)
	}
	v1 := apitest.DecodeBody[model.ArtifactReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+citation+"/references", nil, "alice"))
	edges := 0
	for _, edge := range v1.Outgoing {
		if edge.Artifact == nil || edge.Artifact.ID != none {
			continue
		}
		edges++
		if len(edge.Artifact.Versions) != 1 || edge.Artifact.Versions[0].Number != 0 {
			t.Errorf("the /api/v1 references answer the artifact with no version as %+v, want one version numbered 0", edge.Artifact.Versions)
		}
	}
	if edges != 1 {
		t.Errorf("the /api/v1 references of the citation answer %d edges to the artifact with no version, want one", edges)
	}
}

func TestAV2ListsThatRenderEachRowTakeAPageOfTwenty(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const asked = api.IncludedPageMaxForTest + 1
	apitest.CreateListedIssues(t, handler, "CORE", asked-1)
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	for index := range asked {
		for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/asks", "/api/v1/artifacts/" + document.ID + "/asks"} {
			created := apitest.DispatchRequest(t, handler, http.MethodPost, owner, map[string]any{"question": "Which way, " + strconv.Itoa(index) + "?"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("POST %s: %d %s", owner, created.Code, created.Body.String())
			}
		}
	}
	body := `{"plan":"the page"}`
	apitest.RecordedHandoff(t, handler, issue.Key, "plan", body)

	issueArtifacts, missingIssueArtifacts := "/api/v2/issues/"+issue.Key+"/artifacts", "/api/v2/issues/CORE-404/artifacts"
	projectArtifacts, missingProjectArtifacts := "/api/v2/projects/CORE/artifacts", "/api/v2/projects/NOPE/artifacts"
	marked := map[string]int{"limit=200&include=mark": 200}
	for _, row := range []struct {
		list, include string
		missing       string
		reads         map[string]int
		rows          int
		field, holds  string
	}{
		{list: issueArtifacts, include: "text", missing: missingIssueArtifacts},
		{list: issueArtifacts, include: "blocks", missing: missingIssueArtifacts},
		{list: issueArtifacts, include: "text,blocks", missing: missingIssueArtifacts},
		{list: projectArtifacts, include: "text", missing: missingProjectArtifacts},
		{list: projectArtifacts, include: "blocks", missing: missingProjectArtifacts},
		{list: projectArtifacts, include: "text,blocks", missing: missingProjectArtifacts},
		{
			list: "/api/v2/issues/" + issue.Key + "/handoffs", include: "body",
			missing: "/api/v2/issues/CORE-404/handoffs", rows: 1, field: "body", holds: body,
			reads: map[string]int{"phase=plan&sort=-version&limit=1&include=body": 1},
		},
		{list: "/api/v2/asks", include: "thread", reads: marked, rows: 2 * asked, field: "thread"},
		{
			list: "/api/v2/issues/" + issue.Key + "/asks", include: "thread",
			missing: "/api/v2/issues/CORE-404/asks", reads: marked, rows: asked, field: "thread",
		},
		{
			list: "/api/v2/artifacts/" + document.ID + "/asks", include: "thread",
			missing: "/api/v2/artifacts/" + uuid.NewString() + "/asks", reads: marked, rows: asked, field: "thread",
		},
		{list: "/api/v2/issues", include: "steps", rows: asked, field: "steps"},
		{list: "/api/v2/projects/CORE/issues", include: "steps", missing: "/api/v2/projects/NOPE/issues", rows: asked, field: "steps"},
	} {
		refused := []string{row.list + "?limit=21&include=" + row.include, row.list + "?limit=200&include=" + row.include}
		if row.missing != "" {
			refused = append(refused, row.missing+"?limit=21&include="+row.include)
		}
		for _, target := range refused {
			answered := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, _ := testserver.RefusalOf(t, answered); answered.Code != http.StatusBadRequest || code != "INVALID_LIMIT" {
				t.Errorf("GET %s answered %d %s, want 400 INVALID_LIMIT", target, answered.Code, answered.Body.String())
			}
		}
		reads := map[string]int{"limit=20&include=" + row.include: 20, "include=" + row.include: 20, "limit=21": 21, "limit=200": 200, "": 50}
		maps.Copy(reads, row.reads)
		for query, limit := range reads {
			answered := apitest.DispatchRequest(t, handler, http.MethodGet, row.list+"?"+query, nil, "alice")
			if answered.Code != http.StatusOK {
				t.Errorf("GET %s?%s answered %d %s, want 200", row.list, query, answered.Code, answered.Body.String())
				continue
			}
			got := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, answered)
			if got.Limit != limit {
				t.Errorf("GET %s?%s read a page of %d, want %d", row.list, query, got.Limit, limit)
			}
			if row.rows > 0 && (len(got.Items) != min(limit, row.rows) || got.Total != row.rows) {
				t.Errorf("GET %s?%s read %d rows of %d, want %d of %d", row.list, query, len(got.Items), got.Total, min(limit, row.rows), row.rows)
			}
			if row.field == "" {
				continue
			}
			named := strings.Contains(query, "include="+row.include)
			for _, item := range got.Items {
				member, held := item[row.field]
				held = held && string(member) != "null"
				if held != named {
					t.Errorf("GET %s?%s answered a row whose %s is %s, want one only with include=%s", row.list, query, row.field, member, row.include)
					break
				}
				var text string
				if held && row.holds != "" && (json.Unmarshal(member, &text) != nil || text != row.holds) {
					t.Errorf("GET %s?%s answered the %s %s, want %q, the one recorded", row.list, query, row.field, member, row.holds)
				}
			}
		}
	}
}

func TestAV2UploadWhoseAnswerCannotBeReadStoresNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	v1Uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := apitest.MultipartRequest(t, handler, v1Uploads, map[string]string{"name": "log.txt"}, "log.txt", "text/plain", []byte("The log's first day.\n"), "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload the log: %d %s", first.Code, first.Body.String())
	}
	log := apitest.DecodeBody[apitest.UploadedArtifact](t, first).Artifact.ID
	upload := func(t *testing.T, key string) *httptest.ResponseRecorder {
		t.Helper()
		body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "log.txt"}, "log.txt", "text/plain", []byte("The log's second day.\n"))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", body)
		request.Header.Set("Content-Type", bodyType)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	stored := func(t *testing.T) (versions, events int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from artifact_versions where artifact_id = $1),
			       (select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1::text)
		`, log).Scan(&versions, &events); err != nil {
			t.Fatalf("count the log's versions and version events: %v", err)
		}
		return versions, events
	}
	apitest.SeedExec(t, database, "a trigger leaving the artifact's author unreadable once a version is written", `
		create function dispatch_test_unreadable_author() returns trigger language plpgsql as $$
		begin
			update artifacts set created_by = '[]'::jsonb where id = new.artifact_id;
			return null;
		end $$;
		create trigger dispatch_test_unreadable_author after insert on artifact_versions
		for each row execute function dispatch_test_unreadable_author();`)

	key := uuid.NewString()
	if failed := upload(t, key); failed.Code != http.StatusInternalServerError {
		t.Fatalf("the upload whose answer cannot be read: %d %s, want 500", failed.Code, failed.Body.String())
	}
	if versions, events := stored(t); versions != 1 || events != 0 {
		t.Fatalf("the failed upload left the log %d versions and %d version events, want 1 and 0", versions, events)
	}
	if control := apitest.MultipartRequest(t, handler, v1Uploads, map[string]string{"name": "other.txt"}, "other.txt", "text/plain",
		[]byte("Another log.\n"), "alice"); control.Code != http.StatusCreated {
		t.Fatalf("the /api/v1 upload, which reads nothing back, under the same trigger: %d %s, want 201", control.Code, control.Body.String())
	}

	apitest.SeedExec(t, database, "the trigger dropped", `drop trigger dispatch_test_unreadable_author on artifact_versions`)
	retried := upload(t, key)
	if retried.Code != http.StatusCreated || retried.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the retry under the failed upload's key: %d (replayed %q) %s, want the upload run afresh, 201",
			retried.Code, retried.Header().Get(contracts.IdempotencyReplayedHeader), retried.Body.String())
	}
	answered := apitest.DecodeBody[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
		Version  model.Version              `json:"version"`
	}](t, retried)
	if facts := apitest.NewestVersionFactsOf(t, answered.Artifact); answered.Version.Number != 2 || facts.Number == nil || *facts.Number != 2 || *facts.Count != 2 {
		t.Fatalf("the retry answers version %d and the row %v, want the log's second version", answered.Version.Number, answered.Artifact)
	}
	if versions, events := stored(t); versions != 2 || events != 1 {
		t.Fatalf("the retry left the log %d versions and %d version events, want 2 and 1", versions, events)
	}
}
