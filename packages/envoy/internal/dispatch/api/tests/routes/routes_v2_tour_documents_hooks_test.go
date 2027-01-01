//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestEachV2ArtifactListAnswersTheDocumentItsV1SlugReadAnswers(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	get := func(t *testing.T, target string) []byte {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	object := func(t *testing.T, body []byte) map[string]json.RawMessage {
		t.Helper()
		var members map[string]json.RawMessage
		if err := json.Unmarshal(body, &members); err != nil {
			t.Fatalf("read %s: %v", body, err)
		}
		return members
	}
	only := func(t *testing.T, target string) map[string]json.RawMessage {
		t.Helper()
		listed := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, target, nil, "alice"))
		if listed.Total != 1 || len(listed.Items) != 1 {
			t.Fatalf("GET %s answered %d of %d rows, want the one document", target, len(listed.Items), listed.Total)
		}
		return object(t, listed.Items[0])
	}

	issue := tour.Issue(t)
	notes := tour.IssueDocument(t, issue.Key, "Tour Notes.md", "# Notes\n\n- one\n- two\n")
	testserver.AwaitSettled(t, tour.Database, issue.Document, notes.ID)
	v1Issue, v2Issue := "/api/v1/issues/"+issue.Key+"/artifacts/", "/api/v2/issues/"+issue.Key+"/artifacts?"

	t.Run("an issue's document by its slug and by its file name", func(t *testing.T) {
		for _, reference := range []string{notes.Slug, notes.Name} {
			v1 := object(t, get(t, v1Issue+url.PathEscape(reference)))
			sameDocumentRow(t, v1, only(t, v2Issue+url.Values{"slug": {reference}}.Encode()), nil)
		}
	})

	t.Run("its text and its blocks from one tree", func(t *testing.T) {
		text := object(t, get(t, v1Issue+notes.Slug+"/text?blocks=true"))
		row := only(t, v2Issue+url.Values{"slug": {notes.Slug}, "include": {"text,blocks"}}.Encode())
		sameDocumentRow(t, text, row, []string{"markdown", "token", "version", "blocks"})
		blocks := map[string]json.RawMessage{"blocks": get(t, v1Issue+notes.Slug+"/blocks")}
		sameDocumentRow(t, blocks, only(t, v2Issue+url.Values{"slug": {notes.Slug}, "include": {"blocks"}}.Encode()), []string{"blocks"})
		if _, carried := row["approval"]; !carried {
			t.Errorf("the /api/v2 row of a document carries no approval: %v", row)
		}
	})

	t.Run("its version", func(t *testing.T) {
		v1 := get(t, v1Issue+notes.Slug+"/versions/1")
		if v2 := get(t, "/api/v2/artifacts/"+notes.ID+"/versions/1"); string(v1) != string(v2) {
			t.Fatalf("version 1 by slug answered %s, and by id under /api/v2 %s", v1, v2)
		}
	})

	project := tour.Project(t)
	design := testserver.CreateProjectDocument(t, tour.Handler, project, "Tour design.md", "# Design\n\nA passage.\n")
	testserver.AwaitSettled(t, tour.Database, design.ID)
	v1Project, v2Project := "/api/v1/projects/"+project+"/artifacts/", "/api/v2/projects/"+project+"/artifacts?issue=none&"

	t.Run("a project's own document, its summary, its text, its blocks and its version", func(t *testing.T) {
		for _, reference := range []string{design.Slug, design.Name} {
			v1 := object(t, get(t, v1Project+url.PathEscape(reference)))
			sameDocumentRow(t, v1, only(t, v2Project+url.Values{"slug": {reference}}.Encode()), nil)
		}
		summary := object(t, get(t, v1Project+design.Slug+"/summary"))
		sameDocumentRow(t, summary, only(t, v2Project+url.Values{"slug": {design.Slug}}.Encode()), nil)
		text := object(t, get(t, v1Project+design.Slug+"/text"))
		sameDocumentRow(t, text, only(t, v2Project+url.Values{"slug": {design.Slug}, "include": {"text"}}.Encode()),
			[]string{"markdown", "token", "version"})
		blocks := map[string]json.RawMessage{"blocks": get(t, v1Project+design.Slug+"/blocks")}
		sameDocumentRow(t, blocks, only(t, v2Project+url.Values{"slug": {design.Slug}, "include": {"blocks"}}.Encode()), []string{"blocks"})
		if v1, v2 := get(t, v1Project+design.Slug+"/versions/1"), get(t, "/api/v2/artifacts/"+design.ID+"/versions/1"); string(v1) != string(v2) {
			t.Fatalf("version 1 by slug answered %s, and by id under /api/v2 %s", v1, v2)
		}
	})

	t.Run("a project's slug reaches none of its issues' documents", func(t *testing.T) {
		inProject := tour.Issue(t)
		key := inProject.Key
		var owner string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, key).Scan(&owner); err != nil {
			t.Fatalf("read the issue's project: %v", err)
		}
		spec := tour.SlugOf(t, inProject.Document)
		plan := tour.IssueDocument(t, key, "plan.md", "# Plan\n")
		refused := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/projects/"+owner+"/artifacts/"+plan.Slug, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
			t.Fatalf("the /api/v1 project read of an issue's document: %d %s, want 404 ARTIFACT_NOT_FOUND", refused.Code, refused.Body.String())
		}
		none := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
			"/api/v2/projects/"+owner+"/artifacts?"+url.Values{"issue": {"none"}, "slug": {plan.Slug}}.Encode(), nil, "alice"))
		if none.Total != 0 || len(none.Items) != 0 {
			t.Fatalf("issue=none&slug=%s answered %d rows, want none: the document is an issue's", plan.Slug, none.Total)
		}
		ofIssue := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
			"/api/v2/projects/"+owner+"/artifacts?"+url.Values{"issue": {key}, "slug": {plan.Slug}}.Encode(), nil, "alice"))
		if ofIssue.Total != 1 {
			t.Fatalf("issue=%s&slug=%s answered %d rows, want the issue's plan", key, plan.Slug, ofIssue.Total)
		}
		specs := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
			"/api/v2/projects/"+owner+"/artifacts?"+url.Values{"slug": {spec}}.Encode(), nil, "alice"))
		if specs.Total != 0 {
			t.Fatalf("slug=%s answered %d rows of the project's list, which leaves out every issue's spec", spec, specs.Total)
		}
	})

	t.Run("a conversation's file and its version", func(t *testing.T) {
		session := "session-tour-files-" + uuid.NewString()[:8]
		file := tour.AgentFile(t, session)
		v1 := object(t, get(t, "/api/v1/agents/"+session+"/artifacts/"+file.Slug))
		sameDocumentRow(t, v1, only(t, "/api/v2/agents/"+session+"/artifacts?"+url.Values{"slug": {file.Slug}}.Encode()), nil)
		if v1, v2 := get(t, "/api/v1/agents/"+session+"/artifacts/"+file.Slug+"/versions/1"), get(t, "/api/v2/artifacts/"+file.ID+"/versions/1"); string(v1) != string(v2) {
			t.Fatalf("the file's version 1 by slug answered %q, and by id under /api/v2 %q", v1, v2)
		}
	})
}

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
		facts := apitest.NewestVersionFactsOf(t, v2)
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
