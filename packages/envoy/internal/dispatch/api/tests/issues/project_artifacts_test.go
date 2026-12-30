//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCreateProjectDocumentJSONAndMultipart(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create JSON project document: status=%d body=%s", created.Code, created.Body.String())
	}
	first := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, created)
	if first.Artifact.IssueKey != nil || first.Artifact.Project != "CORE" || first.Artifact.Primary || first.Artifact.Slug != "design-notes" || first.Artifact.RefKey != "CORE/design-notes" || first.Version.Number != 1 {
		t.Fatalf("project document = %#v version=%#v", first.Artifact, first.Version)
	}

	image := apitest.MultipartRequest(t, handler, "/api/v1/projects/CORE/artifacts", map[string]string{"name": "diagram.png"}, "diagram.png", "image/png", apitest.PngBytes("diagram"), "alice")
	if image.Code != http.StatusCreated {
		t.Fatalf("create project image: status=%d body=%s", image.Code, image.Body.String())
	}
	imageUpload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, image)
	if imageUpload.Artifact.Kind != "image" || imageUpload.Artifact.IssueKey != nil || imageUpload.Artifact.Project != "CORE" {
		t.Fatalf("project image = %#v", imageUpload.Artifact)
	}

	updated := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Revised notes\n",
		"precondition": apitest.UploadBase(t, handler, first.Artifact.ID),
	}, "alice")
	if updated.Code != http.StatusCreated {
		t.Fatalf("update JSON project document: status=%d body=%s", updated.Code, updated.Body.String())
	}
	second := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, updated)
	if second.Artifact.ID != first.Artifact.ID || second.Version.Number != 2 {
		t.Fatalf("project document update = %#v version=%#v, want artifact %q version 2", second.Artifact, second.Version, first.Artifact.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestListProjectArtifactsIncludesIssueArtifactsExceptPrimaries(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice"))
	if uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice"); uploaded.Code != http.StatusCreated {
		t.Fatalf("upload issue artifact: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	projectDocument := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list project artifacts: status=%d body=%s", listed.Code, listed.Body.String())
	}
	artifacts := apitest.DecodeBody[[]model.Artifact](t, listed)
	if len(artifacts) != 2 || artifacts[0].Slug != "notes-md" || artifacts[0].IssueKey == nil || *artifacts[0].IssueKey != issue.Key || artifacts[1].ID != projectDocument.ID || artifacts[1].IssueKey != nil {
		t.Fatalf("project artifacts = %#v", artifacts)
	}

	unlinked := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if values := apitest.DecodeBody[[]model.Artifact](t, unlinked); len(values) != 1 || values[0].ID != projectDocument.ID {
		t.Fatalf("unlinked project artifacts = %#v", values)
	}

	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/artifacts", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("list unknown project artifacts: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectArtifactSlugRoutesMirrorIssueRoutes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	artifact := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	base := "/api/v1/projects/CORE/artifacts/" + artifact.Slug

	details := apitest.DispatchRequest(t, handler, http.MethodGet, base, nil, "alice")
	if details.Code != http.StatusOK || !strings.Contains(details.Body.String(), `"slug":"`+artifact.Slug+`"`) {
		t.Fatalf("read project document: status=%d body=%s", details.Code, details.Body.String())
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Design notes\n"`) {
		t.Fatalf("read project document text: status=%d body=%s", text.Code, text.Body.String())
	}
	version := apitest.DispatchRequest(t, handler, http.MethodGet, base+"/versions/1", nil, "alice")
	if version.Code != http.StatusOK || !strings.Contains(version.Body.String(), `"number":1`) {
		t.Fatalf("read project document version: status=%d body=%s", version.Code, version.Body.String())
	}
	named := apitest.DispatchRequest(t, handler, http.MethodPost, base+"/versions", map[string]string{"summary": "Initial review"}, "alice")
	if named.Code != http.StatusCreated || !strings.Contains(named.Body.String(), `"named":true`) {
		t.Fatalf("name project document version: status=%d body=%s", named.Code, named.Body.String())
	}
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, base+"/edits", map[string]any{
		"ops": []model.EditOp{{Op: "replace", Find: "notes", With: "plan"}},
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("edit project document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text = apitest.DispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "Design plan") {
		t.Fatalf("read edited project document: status=%d body=%s", text.Code, text.Body.String())
	}
	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts/missing", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
		t.Fatalf("read missing project artifact: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectUploadRejectsUnknownProjectAndPrimary(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	unknown := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/NOPE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if unknown.Code != http.StatusNotFound || !strings.Contains(unknown.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("upload to unknown project: status=%d body=%s", unknown.Code, unknown.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	primary := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design notes\n", "primary": true,
	}, "alice")
	if primary.Code != http.StatusBadRequest || !strings.Contains(primary.Body.String(), `"code":"ARTIFACT_INPUT"`) {
		t.Fatalf("upload primary project artifact: status=%d body=%s", primary.Code, primary.Body.String())
	}
}

func TestTheProjectArtifactListKeepsASecondaryDocumentsApproval(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "ACME")
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ACME", "title": "List the secondary approval", "spec": "# Spec\n\nReview both documents.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	first := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Verification\n\nOne.\n")
	second := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	request := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"include_verification": true})).Ask
	if request.Approval == nil || len(request.Approval.Documents) != 2 ||
		request.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
		request.Approval.Documents[1].ArtifactID != second.Artifact.ID {
		t.Fatalf("approval request = %#v, want the spec then its secondary document", request.Approval)
	}
	projectDocument := testserver.CreateProjectDocument(t, world.Handler, "ACME", "Design notes", "# Design notes\n")
	world.Settle(t)
	wantApproval := &model.ArtifactApproval{
		State: "awaiting", LatestVersion: second.Version.Number, AskID: &request.ID,
		RequestedBy: &request.Author, WaitingOn: "human", Documents: request.Approval.Documents,
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + second.Artifact.ID,
		"/api/v1/projects/ACME/artifacts",
		"/api/v1/projects/ACME/artifacts?unlinked=false",
	} {
		response := apitest.DispatchRequest(t, world.Handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var verification model.Artifact
		if target == "/api/v1/artifacts/"+second.Artifact.ID {
			verification = apitest.DecodeBody[model.Artifact](t, response)
		} else {
			artifacts := apitest.DecodeBody[[]model.Artifact](t, response)
			if len(artifacts) != 2 || artifacts[0].ID != second.Artifact.ID || artifacts[1].ID != projectDocument.ID {
				t.Fatalf("GET %s: artifacts = %#v, want the secondary then the unlinked document without the primary", target, artifacts)
			}
			verification = artifacts[0]
		}
		if !reflect.DeepEqual(verification.Approval, wantApproval) {
			t.Errorf("GET %s: approval = %#v, want %#v", target, verification.Approval, wantApproval)
		}
		if len(verification.Versions) != 2 || verification.Versions[0].Number != first.Version.Number ||
			verification.Versions[1].Number != second.Version.Number {
			t.Errorf("GET %s: versions = %#v, want both versions in order", target, verification.Versions)
		}
	}
	unlinked := apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v1/projects/ACME/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if artifacts := apitest.DecodeBody[[]model.Artifact](t, unlinked); len(artifacts) != 1 || artifacts[0].ID != projectDocument.ID ||
		artifacts[0].Approval == nil || artifacts[0].Approval.State != "draft" || len(artifacts[0].Versions) != 1 {
		t.Fatalf("unlinked artifacts = %#v, want only the draft project document with its version", artifacts)
	}
}

func TestAProjectArtifactListKeepsDeepHistoriesAndGzip(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateInteractionIssue(t, handler, "APGE", "Project artifacts", "# Spec\n")
	deep := testserver.CreateProjectDocument(t, handler, "APGE", "Deep history", "# Deep history\n")
	last := testserver.CreateProjectDocument(t, handler, "APGE", "Following document", "# Following document\n")
	if _, err := database.Pool.Exec(t.Context(), `
		with first as (
			update artifacts set created_at = '2000-01-01' where id = $1 returning id, project_key, created_by
		), history as (
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select id, n, '# An earlier edition', jsonb_build_array(created_by), '2000-01-02'::timestamptz
			from first cross join generate_series(2, 2177) n
		)
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		select ('e9100000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			project_key, 'tied-' || n, 'Tied ' || n, 'doc', created_by, '2000-01-03'::timestamptz
		from first cross join generate_series(1, 160) n
	`, deep.ID); err != nil {
		t.Fatal(err)
	}

	const target = "/api/v1/projects/APGE/artifacts"
	plain := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if plain.Code != http.StatusOK {
		t.Fatalf("read project artifacts: status=%d body=%s", plain.Code, plain.Body.String())
	}
	artifacts := apitest.DecodeBody[[]model.Artifact](t, plain)
	if len(artifacts) != 162 || artifacts[0].ID != deep.ID || artifacts[161].ID != last.ID {
		t.Fatalf("the list must contain the deep and following documents around all 160 tied rows, got %d rows", len(artifacts))
	}
	history := artifacts[0]
	if len(history.Versions) != 2177 || history.Approval == nil || history.Approval.State != "draft" || history.Approval.LatestVersion != 2177 {
		t.Fatalf("the deep document must have all 2177 versions and their newest approval state, got %d versions and approval %+v", len(history.Versions), history.Approval)
	}
	for index, version := range history.Versions {
		if version.Number != index+1 {
			t.Fatalf("position %d holds version %d", index, version.Number)
		}
	}
	for index := 1; index <= 160; index++ {
		artifact := artifacts[index]
		wantSlug := "tied-" + strconv.Itoa(index)
		if artifact.Slug != wantSlug || artifact.Versions == nil || len(artifact.Versions) != 0 {
			t.Fatalf("position %d must hold %q with an empty version list, got %q with versions %+v", index, wantSlug, artifact.Slug, artifact.Versions)
		}
	}
	if len(artifacts[161].Versions) != 1 || artifacts[161].Versions[0].Number != 1 {
		t.Errorf("the following document lost its first version")
	}

	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Accept-Encoding", "gzip")
	compressed := httptest.NewRecorder()
	handler.ServeHTTP(compressed, request)
	if compressed.Code != http.StatusOK || compressed.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("read project artifacts with gzip: status=%d encoding=%q", compressed.Code, compressed.Header().Get("Content-Encoding"))
	}
	if decoded := apitest.Gunzip(t, compressed.Body.Bytes()); !bytes.Equal(decoded, plain.Body.Bytes()) {
		t.Fatalf("gzip decoded %d bytes, with a different body than the %d identity bytes", len(decoded), plain.Body.Len())
	}
	t.Logf("project artifacts with 2177 versions: gzip %d bytes, identity %d bytes", compressed.Body.Len(), plain.Body.Len())
}

type pausingProjectArtifactFlush struct {
	http.ResponseWriter
	flushed chan struct{}
	resume  <-chan struct{}
	ctx     context.Context
}

func (w *pausingProjectArtifactFlush) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *pausingProjectArtifactFlush) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return err
	}
	if w.flushed == nil {
		return nil
	}
	close(w.flushed)
	w.flushed = nil
	select {
	case <-w.resume:
		return nil
	case <-w.ctx.Done():
		return w.ctx.Err()
	}
}

func seedProjectArtifactStreamHistory(t *testing.T, handler http.Handler, database *store.Store, project string) {
	t.Helper()
	apitest.CreateInteractionIssue(t, handler, project, "Project artifact stream", "# Spec\n")
	document := testserver.CreateProjectDocument(t, handler, project, "Long history", "# First revision\n")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select a.id, n, repeat('Edition ', 64) || n, jsonb_build_array(a.created_by), a.created_at
		from artifacts a cross join generate_series(2, 160) n where a.id = $1
	`, document.ID); err != nil {
		t.Fatalf("seed the project document history: %v", err)
	}
}

//nolint:paralleltest // it captures the default access logger.
func TestABrokenProjectArtifactStreamCutsItsHTTPBodyAndReleasesItsConnection(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedProjectArtifactStreamHistory(t, handler, database, "ACUT")
	requireStreamPoolClean(t, database, 0)
	logged := apitest.CaptureLog(t)
	flushed, resume := make(chan struct{}), make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(&pausingProjectArtifactFlush{ResponseWriter: w, flushed: flushed, resume: resume, ctx: r.Context()}, r)
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const target = "/api/v1/projects/ACUT/artifacts"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", "alice")
	req.Header.Set("Accept-Encoding", "identity")
	response, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("start the project artifact list over HTTP: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("project artifact stream status = %d, want 200", response.StatusCode)
	}
	var first [1]byte
	if _, err := io.ReadFull(response.Body, first[:]); err != nil || first[0] != '[' {
		t.Fatalf("first HTTP body byte = %q (%v), want '['", first, err)
	}
	select {
	case <-flushed:
	case <-ctx.Done():
		t.Fatalf("the handler did not flush while the snapshot was open: %v", ctx.Err())
	}

	var pids []int32
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(pid), '{}'::integer[])
		from pg_stat_activity
		where datname = current_database() and state = 'idle in transaction'
	`).Scan(&pids); err != nil {
		t.Fatalf("find the fixture's open stream snapshot: %v", err)
	}
	if len(pids) != 1 || database.Pool.Stat().AcquiredConns() == 0 {
		t.Fatalf("paused stream backends = %v, acquired = %d, want one open snapshot and an acquired connection",
			pids, database.Pool.Stat().AcquiredConns())
	}
	var terminated bool
	if err := database.Pool.QueryRow(ctx, "select pg_terminate_backend($1, 5000)", pids[0]).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the fixture's stream backend %d: terminated=%t, err=%v", pids[0], terminated, err)
	}
	close(resume)
	rest, err := io.ReadAll(response.Body)
	body := append(first[:], rest...)
	if !errors.Is(err, io.ErrUnexpectedEOF) || json.Valid(body) {
		t.Errorf("incomplete HTTP body: read %d bytes, json.Valid=%t, err=%v, want invalid JSON and unexpected EOF", len(body), json.Valid(body), err)
	}

	var line string
	testwait.Eventually(t, "the interrupted project artifact request's access log", func() bool {
		for _, candidate := range accesslogtest.Lines(logged.String()) {
			if path, _ := horizontest.Field(candidate, "path"); path == target {
				line = candidate
				return true
			}
		}
		return false
	})
	if aborted, _ := horizontest.Field(line, "aborted"); aborted != "true" {
		t.Errorf("project artifact access log lacks aborted=true: %s", line)
	}
	if end, _ := horizontest.Field(line, "stream_end"); end != "database" {
		t.Errorf("project artifact access log lacks stream_end=database: %s", line)
	}
	requireStreamPoolClean(t, database, 0)
}

//nolint:paralleltest // it installs the process-wide block schema.
func TestAProjectArtifactListingAnInstallOvertakesHoldsOneSchemasTrees(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateInteractionIssue(t, handler, "APIN", "Project artifact stream", "# Spec\n")
	const documents = 51
	if _, err := database.Pool.Exec(t.Context(), `
		with documents as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'APIN', 'document-' || n, 'Document ' || n, 'doc', '{"kind":"user","id":"alice"}' from generate_series(1, $1) n
			returning id
		), versions as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'Text.', '[{"kind":"user","id":"alice"}]' from documents
		)
		insert into artifact_reviews (artifact_id, version, state, actor, reason)
		select id, 1, 'changes_requested', '{"kind":"user","id":"bob"}', $2 from documents`, documents, apitest.SchemaCommentBody); err != nil {
		t.Fatalf("store the reviewed documents: %v", err)
	}
	list := func(writer func(http.ResponseWriter) http.ResponseWriter) []string {
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/projects/APIN/artifacts", nil, "alice")
		request.Header.Set(texttrees.Header, "1")
		response := httptest.NewRecorder()
		func() {
			defer func() { _ = recover() }()
			handler.ServeHTTP(writer(response), request)
		}()
		var listed []struct {
			Approval struct {
				ReasonTree json.RawMessage `json:"reason_tree"`
			} `json:"approval"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil || len(listed) != documents {
			t.Fatalf("the listing answered %d with %d documents (%v), want %d whole", response.Code, len(listed), err, documents)
		}
		trees := make([]string, len(listed))
		for i, document := range listed {
			trees[i] = string(document.Approval.ReasonTree)
		}
		return trees
	}
	requireOneTree := func(what string, trees []string, noted bool) {
		t.Helper()
		if !strings.Contains(trees[0], "Inside the callout.") || strings.Contains(trees[0], `"kind":"note"`) != noted {
			t.Fatalf("%s drew the first reason as %s, want the callout with a kind: %t", what, trees[0], noted)
		}
		for i, tree := range trees {
			if tree != trees[0] {
				t.Fatalf("%s drew reason %d as %s, want the first one's %s", what, i, tree, trees[0])
			}
		}
	}

	flushed := false
	overtaken := list(func(w http.ResponseWriter) http.ResponseWriter {
		return &installingFlush{ResponseWriter: w, install: func() {
			flushed = true
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install between two blocks: %v", err)
			}
		}}
	})
	if !flushed {
		t.Fatal("the listing sent nothing before its last block, so no install came between two blocks")
	}
	requireOneTree("the listing across the install", overtaken, false)
	requireOneTree("the listing after the install", list(func(w http.ResponseWriter) http.ResponseWriter { return w }), true)
}

type installingFlush struct {
	http.ResponseWriter
	install func()
}

func (w *installingFlush) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *installingFlush) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return err
	}
	if w.install != nil {
		w.install()
		w.install = nil
	}
	return nil
}
