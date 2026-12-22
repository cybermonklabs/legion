package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The live API's run and attempt answers name the source's branch and title, and its artifact
// listing's workflow_run names the branch; the retained invocation.json keeps every identity the
// source binds and neither.
func TestTheRetainedSourceObservationNamesNoBranchOrTitleOfItsRun(t *testing.T) {
	const (
		branch = "legion/ACME-1.secret-branch"
		title  = "ACME-2 secret title"
		head   = "1111111111111111111111111111111111111111"
	)
	bep := []byte("{}\n")
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	member, err := w.Create("ordinary/bep.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(bep); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zipped, zipSum, bepSum := archive.Bytes(), sha256.Sum256(archive.Bytes()), sha256.Sum256(bep)
	run := fmt.Sprintf(`{"id":77,"run_attempt":1,"path":".github/workflows/ci.yaml","display_title":%q,"created_at":"2026-12-01T10:00:00Z",
		"event":"pull_request","head_branch":%q,"head_sha":%q,"status":"completed","conclusion":"success",
		"repository":{"id":7,"full_name":"cybermonklabs/legion"},"head_repository":{"id":7,"full_name":"cybermonklabs/legion"}}`, title, branch, head)
	jobs := fmt.Sprintf(`{"total_count":1,"jobs":[{"id":9001,"run_id":77,"run_attempt":1,"head_sha":%q,"name":"test-arm64 (1)","status":"completed",
		"conclusion":"success","started_at":"2026-12-01T10:01:00Z","completed_at":"2026-12-01T10:20:00Z","runner_name":"GitHub Actions 1","labels":["ubuntu-24.04-arm"]}]}`, head)
	artifacts := fmt.Sprintf(`{"total_count":1,"artifacts":[{"id":501,"name":"bazel-bep-test-arm64-1","size_in_bytes":%d,"expired":false,
		"created_at":"2026-12-01T10:19:00Z","expires_at":"2027-03-01T10:19:00Z","digest":"sha256:%x",
		"workflow_run":{"id":77,"repository_id":7,"head_repository_id":7,"head_branch":%q,"head_sha":%q}}]}`, len(zipped), zipSum, branch, head)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/cybermonklabs/legion/actions/runs/77", "/repos/cybermonklabs/legion/actions/runs/77/attempts/1":
			w.Write([]byte(run))
		case "/repos/cybermonklabs/legion/actions/runs/77/attempts/1/jobs":
			w.Write([]byte(jobs))
		case "/repos/cybermonklabs/legion/actions/runs/77/artifacts":
			w.Write([]byte(artifacts))
		case "/repos/cybermonklabs/legion/actions/artifacts/501/zip":
			w.Write(zipped)
		default:
			t.Errorf("an unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("GITHUB_API_URL", server.URL)
	t.Setenv("GITHUB_TOKEN", "")
	m := &proofManifest{Repository: proofRepository, Sources: []sourceInput{{Key: "head-bep", RunID: 77, Attempt: 1, HeadSHA: head, JobID: 9001, JobName: "test-arm64 (1)",
		Artifact: &artifactInput{ID: 501, Name: "bazel-bep-test-arm64-1", SHA256: hex.EncodeToString(zipSum[:]), Bytes: int64(len(zipped)),
			Members: []memberInput{{Path: "ordinary/bep.json", SHA256: hex.EncodeToString(bepSum[:]), Bytes: int64(len(bep))}}}}}}
	output := t.TempDir()
	if _, err := acquireSources(context.Background(), m, t.TempDir(), nil, &invocation{output: output}); err != nil {
		t.Fatal(err)
	}
	retained, err := os.ReadFile(filepath.Join(output, "invocation.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"ACME-1", "ACME-2"} {
		if bytes.Contains(retained, []byte(private)) {
			t.Errorf("invocation.json holds %q:\n%s", private, retained)
		}
	}
	var record struct {
		Sources []struct {
			Status   string         `json:"status"`
			Artifact map[string]any `json:"artifact"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(retained, &record); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": 501.0, "name": "bazel-bep-test-arm64-1", "size_in_bytes": float64(len(zipped)), "expired": false,
		"created_at": "2026-12-01T10:19:00Z", "expires_at": "2027-03-01T10:19:00Z", "digest": fmt.Sprintf("sha256:%x", zipSum),
		"workflow_run": map[string]any{"id": 77.0, "head_sha": head, "repository_id": 7.0, "head_repository_id": 7.0}}
	if len(record.Sources) != 1 || record.Sources[0].Status != "verified" || !reflect.DeepEqual(record.Sources[0].Artifact, want) {
		t.Errorf("the retained sources %+v, want one verified source whose artifact is %v", record.Sources, want)
	}
}
