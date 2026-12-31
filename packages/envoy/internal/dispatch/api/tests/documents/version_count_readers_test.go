//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// If this test fails because it is brittle, delete it.
func TestEveryVersionCountReaderAnswersTheLiveCount(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()

	apitest.CreateReferenceAPIProject(t, handler, "VCRD")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "VCRD")
	apitest.CreateReferenceAPIProject(t, handler, "VCRC")
	citingIssue := apitest.CreateReferenceAPIIssue(t, handler, "VCRC")
	const sessionID = "ses_vcrd_version_counts"

	insertArtifact := func(issueKey *string, projectKey, session, slug, kind string) string {
		t.Helper()
		var id string
		var proj any = projectKey
		var sess any
		if session != "" {
			proj = nil
			sess = session
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, session_id, slug, name, kind, created_by)
			values ($1, $2, $3, $4, $4, $5, '{"kind":"user","id":"alice"}'::jsonb)
			returning id::text
		`, issueKey, proj, sess, slug, kind).Scan(&id); err != nil {
			t.Fatalf("seed artifact %s: %v", slug, err)
		}
		return id
	}

	seedDenseVersions := func(artifactID, kind string, n int) {
		t.Helper()
		if kind == "doc" {
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, mime, authors, named)
				select $1::uuid, v, '# Version ' || v, 'text/markdown', '[{"kind":"user","id":"alice"}]'::jsonb, v = 1
				from generate_series(1, $2) v
			`, artifactID, n); err != nil {
				t.Fatalf("seed %d doc versions on %s: %v", n, artifactID, err)
			}
			return
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named)
			select $1::uuid, v, '\x00'::bytea, 'application/octet-stream', 1, $3, '[{"kind":"user","id":"alice"}]'::jsonb, v = 1
			from generate_series(1, $2) v
		`, artifactID, n, strings.Repeat("c", 64)); err != nil {
			t.Fatalf("seed %d file versions on %s: %v", n, artifactID, err)
		}
	}

	seedSparseVersions := func(artifactID, kind string) {
		t.Helper()
		if kind == "doc" {
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, mime, authors, named)
				values ($1::uuid, 1, '# v1', 'text/markdown', '[]'::jsonb, true),
				       ($1::uuid, 3, '# v3', 'text/markdown', '[]'::jsonb, false)
			`, artifactID); err != nil {
				t.Fatalf("seed sparse doc versions on %s: %v", artifactID, err)
			}
			return
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named)
			values ($1::uuid, 1, '\x00'::bytea, 'application/octet-stream', 1, $2, '[]'::jsonb, true),
			       ($1::uuid, 3, '\x01'::bytea, 'application/octet-stream', 1, $2, '[]'::jsonb, false)
		`, artifactID, strings.Repeat("d", 64)); err != nil {
			t.Fatalf("seed sparse file versions on %s: %v", artifactID, err)
		}
	}

	type caseDocs struct {
		name      string
		issueDoc  string
		projDoc   string
		agentFile string
		wantCount int
		wantMax   int
	}

	cases := []caseDocs{
		{
			name:      "filled 1000-version document",
			issueDoc:  insertArtifact(&issue.Key, "VCRD", "", "deep-doc", "doc"),
			projDoc:   insertArtifact(nil, "VCRD", "", "proj-deep", "doc"),
			agentFile: insertArtifact(nil, "", sessionID, "agent-deep", "file"),
			wantCount: 1000,
			wantMax:   1000,
		},
		{
			name:      "sparse import document (versions 1 and 3)",
			issueDoc:  insertArtifact(&issue.Key, "VCRD", "", "sparse-doc", "doc"),
			projDoc:   insertArtifact(nil, "VCRD", "", "proj-sparse", "doc"),
			agentFile: insertArtifact(nil, "", sessionID, "agent-sparse", "file"),
			wantCount: 2,
			wantMax:   3,
		},
		{
			name:      "artifact with no row of artifact_version_counts (sparse versions 1 and 3)",
			issueDoc:  insertArtifact(&issue.Key, "VCRD", "", "no-row-doc", "doc"),
			projDoc:   insertArtifact(nil, "VCRD", "", "proj-no-row", "doc"),
			agentFile: insertArtifact(nil, "", sessionID, "agent-no-row", "file"),
			wantCount: 2,
			wantMax:   3,
		},
	}

	seedDenseVersions(cases[0].issueDoc, "doc", 1000)
	seedDenseVersions(cases[0].projDoc, "doc", 1000)
	seedDenseVersions(cases[0].agentFile, "file", 1000)

	seedSparseVersions(cases[1].issueDoc, "doc")
	seedSparseVersions(cases[1].projDoc, "doc")
	seedSparseVersions(cases[1].agentFile, "file")

	seedSparseVersions(cases[2].issueDoc, "doc")
	seedSparseVersions(cases[2].projDoc, "doc")
	seedSparseVersions(cases[2].agentFile, "file")

	citationBody := fmt.Sprintf("# Citing\n\nSee dispatch://%s/artifact/deep-doc, dispatch://%s/artifact/sparse-doc, and dispatch://%s/artifact/no-row-doc.\n",
		issue.Key, issue.Key, issue.Key)
	citingDoc := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "citing.md", citationBody).Artifact.ID
	apitest.CreateReferenceAPIComment(t, handler, citingIssue.Key, citationBody)

	if _, err := database.Pool.Exec(ctx, `
		delete from artifact_version_counts where artifact_id = any($1::uuid[])
	`, []string{cases[2].issueDoc, cases[2].projDoc, cases[2].agentFile}); err != nil {
		t.Fatalf("delete the rows of artifact_version_counts for the no-row case: %v", err)
	}

	checkArtifactRow := func(t *testing.T, reader string, row map[string]json.RawMessage, wantCount, wantMax int) {
		t.Helper()
		facts := apitest.NewestVersionFactsOf(t, row)
		if facts.Count == nil || *facts.Count != wantCount {
			t.Errorf("%s: version_count = %v, want %d", reader, facts.Count, wantCount)
		}
		if facts.Number == nil || *facts.Number != wantMax {
			t.Errorf("%s: latest_version = %v, want %d", reader, facts.Number, wantMax)
		}
	}

	findByID := func(t *testing.T, reader string, items []map[string]json.RawMessage, targetID string) map[string]json.RawMessage {
		t.Helper()
		for _, item := range items {
			var id string
			if json.Unmarshal(item["id"], &id) == nil && id == targetID {
				return item
			}
		}
		t.Fatalf("%s: response did not contain artifact %s (got %d items)", reader, targetID, len(items))
		return nil
	}

	issueReadResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key, nil, "alice")
	if issueReadResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s: %d %s", issue.Key, issueReadResp.Code, issueReadResp.Body.String())
	}
	issueRead := apitest.DecodeBody[struct {
		Artifacts []map[string]json.RawMessage `json:"artifacts"`
	}](t, issueReadResp)

	issueListResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts?limit=200", nil, "alice")
	if issueListResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/artifacts: %d %s", issue.Key, issueListResp.Code, issueListResp.Body.String())
	}
	issueList := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, issueListResp)

	projListResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/VCRD/artifacts?limit=200", nil, "alice")
	if projListResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/projects/VCRD/artifacts: %d %s", projListResp.Code, projListResp.Body.String())
	}
	projList := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, projListResp)

	agentListResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/"+sessionID+"/artifacts?limit=200", nil, "alice")
	if agentListResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents/%s/artifacts: %d %s", sessionID, agentListResp.Code, agentListResp.Body.String())
	}
	agentList := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, agentListResp)

	outRefsResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+citingDoc+"/references?direction=out&limit=200", nil, "alice")
	if outRefsResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/artifacts/%s/references?direction=out: %d %s", citingDoc, outRefsResp.Code, outRefsResp.Body.String())
	}
	outRefs := apitest.DecodeBody[core.PageForTest[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, outRefsResp)
	outRefRows := make([]map[string]json.RawMessage, 0, len(outRefs.Items))
	for _, item := range outRefs.Items {
		if item.Artifact != nil {
			outRefRows = append(outRefRows, item.Artifact)
		}
	}

	issueRefsResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+citingIssue.Key+"/references?limit=200", nil, "alice")
	if issueRefsResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/references: %d %s", citingIssue.Key, issueRefsResp.Code, issueRefsResp.Body.String())
	}
	issueRefs := apitest.DecodeBody[core.PageForTest[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, issueRefsResp)
	issueRefRows := make([]map[string]json.RawMessage, 0, len(issueRefs.Items))
	for _, item := range issueRefs.Items {
		if item.Artifact != nil {
			issueRefRows = append(issueRefRows, item.Artifact)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkArtifactRow(t, "v2 issue read", findByID(t, "v2 issue read", issueRead.Artifacts, tc.issueDoc), tc.wantCount, tc.wantMax)

			for label, id := range map[string]string{
				"v2 artifact row (issue)":   tc.issueDoc,
				"v2 artifact row (project)": tc.projDoc,
				"v2 artifact row (agent)":   tc.agentFile,
			} {
				resp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id, nil, "alice")
				if resp.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/artifacts/%s: %d %s", id, resp.Code, resp.Body.String())
				}
				checkArtifactRow(t, label, apitest.DecodeBody[map[string]json.RawMessage](t, resp), tc.wantCount, tc.wantMax)
			}

			checkArtifactRow(t, "v2 issue list", findByID(t, "v2 issue list", issueList.Items, tc.issueDoc), tc.wantCount, tc.wantMax)

			checkArtifactRow(t, "v2 project list", findByID(t, "v2 project list", projList.Items, tc.projDoc), tc.wantCount, tc.wantMax)

			checkArtifactRow(t, "v2 agent list", findByID(t, "v2 agent list", agentList.Items, tc.agentFile), tc.wantCount, tc.wantMax)

			for label, id := range map[string]string{
				"v2 versions list (issue)":   tc.issueDoc,
				"v2 versions list (project)": tc.projDoc,
				"v2 versions list (agent)":   tc.agentFile,
			} {
				resp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id+"/versions?limit=1", nil, "alice")
				if resp.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/artifacts/%s/versions: %d %s", id, resp.Code, resp.Body.String())
				}
				got := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, resp)
				if got.Total != tc.wantCount {
					t.Errorf("%s: total = %d, want %d", label, got.Total, tc.wantCount)
				}
			}

			checkArtifactRow(t, "v2 outgoing reference", findByID(t, "v2 outgoing reference", outRefRows, tc.issueDoc), tc.wantCount, tc.wantMax)
			checkArtifactRow(t, "v2 issue reference rows", findByID(t, "v2 issue reference rows", issueRefRows, tc.issueDoc), tc.wantCount, tc.wantMax)

			renamedResp := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+tc.issueDoc,
				map[string]any{"name": "Renamed " + tc.name + ".md"}, "alice")
			if renamedResp.Code != http.StatusOK {
				t.Fatalf("PATCH /api/v2/artifacts/%s: %d %s", tc.issueDoc, renamedResp.Code, renamedResp.Body.String())
			}
			checkArtifactRow(t, "v2 rename answer", apitest.DecodeBody[map[string]json.RawMessage](t, renamedResp), tc.wantCount, tc.wantMax)
		})
	}

	t.Run("v2 upload answer", func(t *testing.T) {
		resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
			"name":    "sparse-doc",
			"content": "# Replaced sparse doc\n\nAdds one more version.\n",
		}, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("POST /api/v2/issues/%s/artifacts: %d %s", issue.Key, resp.Code, resp.Body.String())
		}
		uploaded := apitest.DecodeBody[struct {
			Artifact map[string]json.RawMessage `json:"artifact"`
		}](t, resp)
		checkArtifactRow(t, "v2 upload answer", uploaded.Artifact, 3, 4)
	})
}
