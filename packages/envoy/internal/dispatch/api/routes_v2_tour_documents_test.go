package api

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// sameDocumentRow reports what differs between a /api/v1 read of an artifact, v1 as that read
// answers it, and the /api/v2 row of the same artifact: every member of v1 but versions, which the
// /api/v2 row answers as latest_version, latest_version_at and latest_version_size, the number,
// the time and the size of the newest of them, and version_count, how many they are. members are
// the members of v1 to compare, every one where nil.
func sameDocumentRow(t *testing.T, v1, v2 map[string]json.RawMessage, members []string) {
	t.Helper()
	var versions []model.Version
	if raw, held := v1["versions"]; held {
		if err := json.Unmarshal(raw, &versions); err != nil {
			t.Fatalf("read the /api/v1 versions: %v", err)
		}
		var newest *model.Version
		for index := range versions {
			if newest == nil || versions[index].Number > newest.Number {
				newest = &versions[index]
			}
		}
		if newest == nil {
			t.Fatalf("the /api/v1 read answers no version: %s", v1["versions"])
		}
		if got := string(v2["latest_version"]); got != strconv.Itoa(newest.Number) {
			t.Errorf("the /api/v2 row's latest_version is %s, want %d, the newest of the /api/v1 read's versions", got, newest.Number)
		}
		facts := newestVersionFactsOf(t, v2)
		if facts.At == nil || !facts.At.Equal(newest.CreatedAt) || !reflect.DeepEqual(facts.Size, newest.Size) || *facts.Count != len(versions) {
			t.Errorf("the /api/v2 row says latest_version_at %s, latest_version_size %s and version_count %s; the /api/v1 read "+
				"answers %d versions, the newest written at %s storing %v bytes", v2["latest_version_at"], v2["latest_version_size"],
				v2["version_count"], len(versions), newest.CreatedAt, newest.Size)
		}
		if _, still := v2["versions"]; still {
			t.Errorf("the /api/v2 row carries versions[], which GET /api/v2/artifacts/{id}/versions lists")
		}
	}
	if members == nil {
		members = make([]string, 0, len(v1))
		for member := range maps.Keys(v1) {
			if member != "versions" {
				members = append(members, member)
			}
		}
	}
	for _, member := range members {
		var want, got any
		_ = json.Unmarshal(v1[member], &want)
		_ = json.Unmarshal(v2[member], &got)
		if !reflect.DeepEqual(want, got) {
			t.Errorf("member %s: the /api/v2 row answers %s, the /api/v1 read %s", member, v2[member], v1[member])
		}
	}
}

// newestVersionFacts are what a /api/v2 artifact row says of the artifact's versions: the number,
// the time and the size of the newest, and how many there are.
type newestVersionFacts struct {
	Number *int
	At     *time.Time
	Size   *int
	Count  *int
}

// newestVersionFactsOf reads newestVersionFacts from row, failing where one of its members is
// absent, since each is on every row (R6), or where version_count is null.
func newestVersionFactsOf(t *testing.T, row map[string]json.RawMessage) newestVersionFacts {
	t.Helper()
	var facts newestVersionFacts
	for member, into := range map[string]any{
		"latest_version": &facts.Number, "latest_version_at": &facts.At, "latest_version_size": &facts.Size, "version_count": &facts.Count,
	} {
		raw, held := row[member]
		if !held {
			t.Fatalf("the row %s carries no %s", row["id"], member)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("read %s of the row %s: %v", member, row["id"], err)
		}
	}
	if facts.Count == nil {
		t.Fatalf("the row %s answers version_count null", row["id"])
	}
	return facts
}

// TestEachV2ArtifactRowCarriesTheFactsOfItsNewestVersion: a reader shows an artifact's newest
// version - its number, when it was written, its size - and how many versions it has from the row
// alone, reading none of the versions. Each row of an issue's /api/v2 list carries them as
// artifact_versions holds them: a document's second version, a file's bytes, a version that
// records no size (its size null), and an artifact with no version at all (null, null, null and
// 0), which the read by id and a document citing it (GET /api/v2/artifacts/{id}/references,
// direction=out) answer alike. The upload of a version answers the row counting the version it
// wrote, the rename of a document the facts the list answers of it, and a reference closure's
// member the facts the list answers of it.
func TestEachV2ArtifactRowCarriesTheFactsOfItsNewestVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nThe first draft.\n")
	// The second draft replaces the first, so it names the token of the version it replaces (#3000).
	secondDraft := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nThe second draft, which says a good deal more than the first.\n",
		"precondition": uploadBase(t, handler, first.Artifact.ID),
	}, "alice")
	if secondDraft.Code != http.StatusCreated {
		t.Fatalf("upload the second draft under /api/v2: %d %s", secondDraft.Code, secondDraft.Body.String())
	}
	uploaded := decodeBody[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
		Version  model.Version              `json:"version"`
	}](t, secondDraft)
	var notes string
	if err := json.Unmarshal(uploaded.Artifact["id"], &notes); err != nil {
		t.Fatalf("read the uploaded document's id: %v", err)
	}
	if facts := newestVersionFactsOf(t, uploaded.Artifact); uploaded.Version.Number != 2 || facts.Number == nil ||
		*facts.Number != 2 || *facts.Count != 2 || facts.At == nil || !facts.At.Equal(uploaded.Version.CreatedAt) ||
		!reflect.DeepEqual(facts.Size, uploaded.Version.Size) {
		t.Fatalf("the upload of version %d answers the row %v, want it newest and the second", uploaded.Version.Number, uploaded.Artifact)
	}
	content := []byte("A log the issue keeps, its bytes counted.\n")
	logged := multipartRequest(t, handler, artifacts, map[string]string{"name": "log.txt"}, "log.txt", "text/plain", content, "alice")
	if logged.Code != http.StatusCreated {
		t.Fatalf("upload the log: %d %s", logged.Code, logged.Body.String())
	}
	file := decodeBody[uploadedArtifact](t, logged).Artifact.ID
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
	seedExec(t, database, "a version that records no size", `insert into artifact_versions (artifact_id, number) values ($1, 1)`, unsized)

	listed := decodeBody[page[map[string]json.RawMessage]](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts", nil, "alice"))
	rows := map[string]newestVersionFacts{}
	for _, row := range listed.Items {
		var id string
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatalf("read a row's id: %v", err)
		}
		rows[id] = newestVersionFactsOf(t, row)
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, id).Scan(&count); err != nil {
			t.Fatalf("count the versions of %s: %v", id, err)
		}
		var number *int
		var at *time.Time
		var size *int
		err := database.Pool.QueryRow(t.Context(), `
			select v.number, v.created_at, `+versions.SizeOf("v")+` from artifact_versions v
			where v.artifact_id = $1 order by v.number desc limit 1`, id).Scan(&number, &at, &size)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the newest version of %s: %v", id, err)
		}
		facts := rows[id]
		if !reflect.DeepEqual(facts.Number, number) || !reflect.DeepEqual(facts.Size, size) || *facts.Count != count ||
			(facts.At == nil) != (at == nil) || (at != nil && !facts.At.Equal(*at)) {
			t.Errorf("the row of %s says latest_version %s, latest_version_at %s, latest_version_size %s and version_count %s; "+
				"artifact_versions holds %d, the newest %v written at %v storing %v bytes", id, row["latest_version"],
				row["latest_version_at"], row["latest_version_size"], row["version_count"], count, number, at, size)
		}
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
	read := decodeBody[map[string]json.RawMessage](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+none, nil, "alice"))
	if facts := newestVersionFactsOf(t, read); facts.Number != nil || facts.At != nil || facts.Size != nil || *facts.Count != 0 {
		t.Errorf("GET /api/v2/artifacts/{id} of an artifact with no version answers %v, want null, null, null and 0", read)
	}

	// The rename's answer is the document's row as it now stands: the facts of its newest version
	// and its count, as the issue's list answers them.
	renamedResponse := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+notes, map[string]any{"name": "Renamed notes.md"}, "alice")
	if renamedResponse.Code != http.StatusOK {
		t.Fatalf("rename the notes under /api/v2: %d %s", renamedResponse.Code, renamedResponse.Body.String())
	}
	renamed := decodeBody[map[string]json.RawMessage](t, renamedResponse)
	if facts := newestVersionFactsOf(t, renamed); !reflect.DeepEqual(facts.Number, rows[notes].Number) ||
		!reflect.DeepEqual(facts.Size, rows[notes].Size) || *facts.Count != *rows[notes].Count || facts.At == nil ||
		!facts.At.Equal(*rows[notes].At) {
		t.Errorf("the rename's answer says %v, and the issue's list %+v", renamed, rows[notes])
	}

	// The citing issue is another project's, where no issue of the same title asks to be read first.
	createReferenceAPIProject(t, handler, "OPS")
	citing := createReferenceAPIIssue(t, handler, "OPS")
	var slug string
	if err := database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, notes).Scan(&slug); err != nil {
		t.Fatalf("read the document's slug: %v", err)
	}
	createReferenceAPIComment(t, handler, citing.Key, "dispatch://"+issue.Key+"/artifact/"+slug)
	closure := decodeBody[page[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+citing.Key+"/references", nil, "alice"))
	if len(closure.Items) != 1 {
		t.Fatalf("the citing issue's closure holds %d members, want the document", len(closure.Items))
	}
	member := closure.Items[0].Artifact
	if facts := newestVersionFactsOf(t, member); !reflect.DeepEqual(facts.Number, rows[notes].Number) ||
		!reflect.DeepEqual(facts.Size, rows[notes].Size) || *facts.Count != *rows[notes].Count || facts.At == nil ||
		!facts.At.Equal(*rows[notes].At) {
		t.Errorf("the closure's member says %v, and the issue's list %+v", member, rows[notes])
	}
	if _, still := member["versions"]; still {
		t.Errorf("the closure's member carries versions[], which GET /api/v2/artifacts/{id}/versions lists")
	}

	// refs.Outgoing answers a cited artifact with no version as holding one numbered 0, which GET
	// /api/v1/artifacts/{id}/references keeps answering; the /api/v2 row counts no version.
	citation := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "citation.md",
		"# Citation\n\nSee dispatch://"+issue.Key+"/artifact/unversioned-bin for the file.\n").Artifact.ID
	out := decodeBody[page[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+citation+"/references?direction=out", nil, "alice"))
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
	if facts := newestVersionFactsOf(t, cited); facts.Number != nil || facts.At != nil || facts.Size != nil || *facts.Count != 0 {
		t.Errorf("the citation's reference to an artifact with no version answers %v, want null, null, null and 0", cited)
	}
	v1 := decodeBody[model.ArtifactReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+citation+"/references", nil, "alice"))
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

// TestAV2ListsThatRenderEachRowTakeAPageOfTwenty: an include member that renders each listed row
// whole holds a page of its list to 20 (includedPageMax): include=text and include=blocks on an
// issue's or a project's artifacts, each document's text up to a MiB and its tree of blocks
// (documentBlocks); include=body on an issue's handoffs, each body up to
// contracts.DispatchHandoffBodyMax; and include=thread on each of the lists of asks, each
// ask's replies, rewordings, answers and followers (include=blocks and include=thread by the
// architect's rulings of 2026-11-21 on dispatch://INFRA-4071, include=blocks on test round 3). On
// each (list, include) row, all on one store: limit=21 or limit=200 with the include is 400
// INVALID_LIMIT naming 1 to 20 and the members it names, before anything is read, so a missing
// owner's list too; limit=20 with it reads a page of 20, and so does the include naming no limit;
// and with no member that renders, limit=21, limit=200 and no limit read 21, 200 and 50, as the
// row's own reads read theirs: include=mark, which renders nothing, on a list of asks, and the
// handoff description's phase=<phase>&sort=-version&limit=1&include=body. Where a row counts its
// list - 21 asks on an issue and 21 on a project document, one handoff - each page holds as many
// rows as its limit takes, total the whole count, and each row carries the member only where the
// query names it, a handoff's body the one recorded.
func TestAV2ListsThatRenderEachRowTakeAPageOfTwenty(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	document := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	const asked = includedPageMax + 1
	for index := range asked {
		for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/asks", "/api/v1/artifacts/" + document.ID + "/asks"} {
			created := dispatchRequest(t, handler, http.MethodPost, owner, map[string]any{"question": "Which way, " + strconv.Itoa(index) + "?"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("POST %s: %d %s", owner, created.Code, created.Body.String())
			}
		}
	}
	body := `{"plan":"the page"}`
	recordedHandoff(t, handler, issue.Key, "plan", body)

	issueArtifacts, missingIssueArtifacts := "/api/v2/issues/"+issue.Key+"/artifacts", "/api/v2/issues/CORE-404/artifacts"
	projectArtifacts, missingProjectArtifacts := "/api/v2/projects/CORE/artifacts", "/api/v2/projects/NOPE/artifacts"
	marked := map[string]int{"limit=200&include=mark": 200}
	for _, row := range []struct {
		// list is the list's path, include the include value naming members that render each
		// listed row, and names how a refusal names those members.
		list, include, names string
		// missing is the list of an owner that does not exist, "" for a list no owner holds.
		missing string
		// reads are the row's own reads beside those every row makes, each query's limit.
		reads map[string]int
		// rows counts the list, 0 for a list not counted; field is the member each listed row
		// carries only where the query names include, and holds what it holds, "" for anything.
		rows         int
		field, holds string
	}{
		{list: issueArtifacts, include: "text", names: "include=text", missing: missingIssueArtifacts},
		{list: issueArtifacts, include: "blocks", names: "include=blocks", missing: missingIssueArtifacts},
		{list: issueArtifacts, include: "text,blocks", names: "include=text and include=blocks", missing: missingIssueArtifacts},
		{list: projectArtifacts, include: "text", names: "include=text", missing: missingProjectArtifacts},
		{list: projectArtifacts, include: "blocks", names: "include=blocks", missing: missingProjectArtifacts},
		{list: projectArtifacts, include: "text,blocks", names: "include=text and include=blocks", missing: missingProjectArtifacts},
		{
			list: "/api/v2/issues/" + issue.Key + "/handoffs", include: "body", names: "include=body",
			missing: "/api/v2/issues/CORE-404/handoffs", rows: 1, field: "body", holds: body,
			reads: map[string]int{"phase=plan&sort=-version&limit=1&include=body": 1},
		},
		{list: "/api/v2/asks", include: "thread", names: "include=thread", reads: marked, rows: 2 * asked, field: "thread"},
		{
			list: "/api/v2/issues/" + issue.Key + "/asks", include: "thread", names: "include=thread",
			missing: "/api/v2/issues/CORE-404/asks", reads: marked, rows: asked, field: "thread",
		},
		{
			list: "/api/v2/artifacts/" + document.ID + "/asks", include: "thread", names: "include=thread",
			missing: "/api/v2/artifacts/" + uuid.NewString() + "/asks", reads: marked, rows: asked, field: "thread",
		},
	} {
		refused := []string{row.list + "?limit=21&include=" + row.include, row.list + "?limit=200&include=" + row.include}
		if row.missing != "" {
			refused = append(refused, row.missing+"?limit=21&include="+row.include)
		}
		for _, target := range refused {
			answered := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, text := refusalOf(t, answered); answered.Code != http.StatusBadRequest || code != "INVALID_LIMIT" || !strings.Contains(text, "1 to 20 with "+row.names) {
				t.Errorf("GET %s answered %d %s, want 400 INVALID_LIMIT naming 1 to 20 with %s", target, answered.Code, answered.Body.String(), row.names)
			}
		}
		reads := map[string]int{"limit=20&include=" + row.include: 20, "include=" + row.include: 20, "limit=21": 21, "limit=200": 200, "": 50}
		maps.Copy(reads, row.reads)
		for query, limit := range reads {
			answered := dispatchRequest(t, handler, http.MethodGet, row.list+"?"+query, nil, "alice")
			if answered.Code != http.StatusOK {
				t.Errorf("GET %s?%s answered %d %s, want 200", row.list, query, answered.Code, answered.Body.String())
				continue
			}
			got := decodeBody[page[map[string]json.RawMessage]](t, answered)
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

// TestAV2UploadWhoseAnswerCannotBeReadStoresNothing: a /api/v2 upload reads the row it answers on
// its own transaction before it commits, so a read that fails rolls the upload back - answered
// 500, with no version stored and no event appended - and a retry under the same Idempotency-Key
// runs the upload afresh and stores the version once. A trigger makes the read fail: once a
// version is written it leaves the artifact's row with no actor for its author, which no read the
// upload makes before its answer decodes, as the /api/v1 upload, which reads nothing back, shows.
func TestAV2UploadWhoseAnswerCannotBeReadStoresNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	v1Uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := multipartRequest(t, handler, v1Uploads, map[string]string{"name": "log.txt"}, "log.txt", "text/plain", []byte("The log's first day.\n"), "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload the log: %d %s", first.Code, first.Body.String())
	}
	log := decodeBody[uploadedArtifact](t, first).Artifact.ID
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
	seedExec(t, database, "a trigger leaving the artifact's author unreadable once a version is written", `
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
	if control := multipartRequest(t, handler, v1Uploads, map[string]string{"name": "other.txt"}, "other.txt", "text/plain",
		[]byte("Another log.\n"), "alice"); control.Code != http.StatusCreated {
		t.Fatalf("the /api/v1 upload, which reads nothing back, under the same trigger: %d %s, want 201", control.Code, control.Body.String())
	}

	seedExec(t, database, "the trigger dropped", `drop trigger dispatch_test_unreadable_author on artifact_versions`)
	retried := upload(t, key)
	if retried.Code != http.StatusCreated || retried.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the retry under the failed upload's key: %d (replayed %q) %s, want the upload run afresh, 201",
			retried.Code, retried.Header().Get(contracts.IdempotencyReplayedHeader), retried.Body.String())
	}
	answered := decodeBody[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
		Version  model.Version              `json:"version"`
	}](t, retried)
	if facts := newestVersionFactsOf(t, answered.Artifact); answered.Version.Number != 2 || facts.Number == nil || *facts.Number != 2 || *facts.Count != 2 {
		t.Fatalf("the retry answers version %d and the row %v, want the log's second version", answered.Version.Number, answered.Artifact)
	}
	if versions, events := stored(t); versions != 2 || events != 1 {
		t.Fatalf("the retry left the log %d versions and %d version events, want 2 and 1", versions, events)
	}
}
