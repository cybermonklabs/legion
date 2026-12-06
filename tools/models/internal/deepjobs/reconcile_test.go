package deepjobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var testCommit = strings.Repeat("a", 40)
var testWritten = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

func fixtureModel() manifest.Model {
	return manifest.Model{ID: "fixture", Kind: "quint", Depths: map[string]manifest.Depth{"deep": {Exhaustive: &manifest.Search{Workers: "2", Heap: "1G"}}}}
}

func fixtureRow(name string) manifest.Row {
	return manifest.Row{Name: name, Heap: "1G", Bound: big.NewInt(int64(time.Hour)), Continues: true}
}

func fixtureJob(commit, row, condition string, created time.Time) Job {
	var job Job
	job.Metadata.Name = "example-job"
	job.Metadata.Labels = map[string]string{appLabel: "formal-model", modelLabel: "fixture", commitLabel: commit[:min(len(commit), 40)], rowLabel: buildjob.Slug(row)}
	job.Metadata.Annotations = map[string]string{commitLabel: commit, rowLabel: row}
	job.Metadata.CreationTimestamp = created
	if condition != "" {
		job.Status.Conditions = append(job.Status.Conditions, struct{ Type, Status string }{condition, "True"})
	}
	return job
}

type reconcileRig struct {
	jobs         []Job
	records      []Record
	outcomes     map[string]*Outcome
	readStatus   int
	postStatus   int
	deleteStatus int
	posts        []map[string]any
	deletes      []string
	mutations    []string
	load         LoadRows
	reconciler   *Reconciler
}

func newReconcileRig(t *testing.T) *reconcileRig {
	t.Helper()
	rig := &reconcileRig{outcomes: map[string]*Outcome{}, postStatus: http.StatusCreated, deleteStatus: http.StatusOK}
	rig.load = func(_ context.Context, commit, id string) (manifest.Model, []manifest.Row, error) {
		return fixtureModel(), []manifest.Row{fixtureRow("row")}, nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer impersonated-token" {
			t.Error("API authorization missing")
		}
		switch {
		case req.URL.Path == "/apis/batch/v1/namespaces/example/jobs":
			if req.Method == http.MethodGet {
				if req.URL.Query().Get("labelSelector") != "app.kubernetes.io/name=formal-model,formal-model/model=fixture" {
					t.Error("Job selector differs")
				}
				serveJSON(w, map[string]any{"items": rig.jobs})
			} else if req.Method == http.MethodPost {
				var document map[string]any
				if req.Header.Get("Content-Type") != "application/json" || json.NewDecoder(req.Body).Decode(&document) != nil {
					t.Error("invalid Job POST")
				}
				rig.posts = append(rig.posts, document)
				rig.mutations = append(rig.mutations, "create")
				if _, ok := document["spec"].(map[string]any)["ttlSecondsAfterFinished"]; ok {
					t.Error("scheduled Job can lose failure evidence to TTL cleanup")
				}
				for key, value := range document["metadata"].(map[string]any)["labels"].(map[string]any) {
					if len(value.(string)) > 63 {
						t.Errorf("Kubernetes label %s exceeds 63 characters", key)
					}
				}
				w.WriteHeader(rig.postStatus)
				fmt.Fprint(w, `{}`)
			} else {
				t.Error("unexpected Job method")
			}
		case strings.HasPrefix(req.URL.Path, "/apis/batch/v1/namespaces/example/jobs/"):
			if req.Method != http.MethodDelete {
				t.Errorf("unexpected named Job method: %s", req.Method)
				http.NotFound(w, req)
				return
			}
			name := strings.TrimPrefix(req.URL.Path, "/apis/batch/v1/namespaces/example/jobs/")
			rig.deletes = append(rig.deletes, name)
			rig.mutations = append(rig.mutations, "delete")
			if rig.deleteStatus == http.StatusOK || rig.deleteStatus == http.StatusAccepted || rig.deleteStatus == http.StatusNoContent || rig.deleteStatus == http.StatusNotFound {
				rig.jobs = slices.DeleteFunc(rig.jobs, func(job Job) bool { return job.Metadata.Name == name })
			}
			w.WriteHeader(rig.deleteStatus)
		case req.URL.Path == "/storage/v1/b/example-bucket/o":
			var items []map[string]any
			for _, record := range rig.records {
				items = append(items, map[string]any{"name": "proofs/fixture/" + record.Commit + "/" + record.Slug + "/row.json", "updated": record.Updated})
			}
			serveJSON(w, map[string]any{"items": items})
		case strings.HasPrefix(req.URL.Path, "/storage/v1/b/example-bucket/o/proofs/fixture/"):
			if rig.readStatus != 0 {
				w.WriteHeader(rig.readStatus)
				return
			}
			parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/storage/v1/b/example-bucket/o/proofs/fixture/"), "/")
			if len(parts) != 3 || parts[2] != "outcome.json" {
				t.Error("unexpected object path")
				http.NotFound(w, req)
				return
			}
			outcome := rig.outcomes[parts[0]+"/"+parts[1]]
			if outcome == nil {
				http.NotFound(w, req)
			} else {
				serveJSON(w, outcome)
			}
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	g := testGoogle(server)
	rig.reconciler = &Reconciler{
		Kubernetes: &Kubernetes{HTTP: server.Client(), Base: server.URL, Namespace: "example", Token: "impersonated-token"},
		Store:      &Store{Google: g, Bucket: "example-bucket", Prefix: "proofs", Token: "impersonated-token"},
		Load: func(ctx context.Context, commit, id string) (manifest.Model, []manifest.Row, error) {
			return rig.load(ctx, commit, id)
		},
	}
	return rig
}

func fixtureOptions() Options {
	return Options{Mode: "enroll", Commit: testCommit, Models: []string{"fixture"}, Job: buildjob.Options{
		Image: buildjob.Image, ServiceAccount: "example-job", EphemeralStorage: "100Gi",
		NodeSelector:     map[string]string{"cloud.google.com/compute-class": "example-class"},
		CheckpointBucket: "example-bucket", CheckpointPrefix: "proofs", CheckpointMountOptions: []string{"implicit-dirs"},
	}}
}

func (r *reconcileRig) outcome(commit, row, status string) {
	r.outcomes[commit+"/"+buildjob.Slug(row)] = &Outcome{Model: "fixture", Depth: "deep", Row: row, Commit: commit, Status: status, Written: testWritten}
}

func TestRowStateMachine(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, condition, state, detail string
		started, newer, dry, repeat             bool
		readStatus, postStatus, deleteStatus    int
		posts, deletes                          int
	}{
		{name: "initial enrollment", state: "submitted", posts: 1},
		{name: "dry enrollment", state: "would-submit", dry: true, detail: "would submit initial Job"},
		{name: "running", condition: "", started: true, state: "active"},
		{name: "queued suspended", condition: "Suspended", state: "active"},
		{name: "active ignores earlier failure", condition: "Suspended", outcome: "fail", state: "active"},
		{name: "complete without record", condition: "Complete", state: "error", repeat: true},
		{name: "failed without record", condition: "Failed", state: "error", repeat: true},
		{name: "expired Job missing outcome", started: true, state: "error"},
		{name: "pass", outcome: "pass", condition: "Complete", state: "pass", deletes: 1},
		{name: "pass survives Job TTL", outcome: "pass", started: true, state: "pass"},
		{name: "failure", outcome: "fail", condition: "Failed", state: "fail", deletes: 1},
		{name: "notrun", outcome: "notrun", condition: "Failed", state: "notrun", deletes: 1},
		{name: "noresult is terminal", outcome: "noresult", condition: "Failed", state: "noresult", deletes: 1},
		{name: "continue", outcome: "continues", condition: "Complete", state: "submitted", posts: 1, deletes: 1},
		{name: "continue after TTL", outcome: "continues", started: true, state: "submitted", posts: 1},
		{name: "dry continuation", outcome: "continues", condition: "Complete", dry: true, state: "would-submit", detail: "would delete 1 ended Jobs; would submit continuation Job"},
		{name: "dry retirement", outcome: "pass", condition: "Complete", dry: true, state: "pass", detail: "would delete 1 ended Jobs"},
		{name: "newer Job cannot inherit pass", outcome: "pass", condition: "Failed", newer: true, state: "error", repeat: true},
		{name: "crash after continuation", outcome: "continues", condition: "Failed", newer: true, state: "error", repeat: true},
		{name: "unknown outcome", outcome: "unknown", condition: "Failed", state: "error", repeat: true},
		{name: "outcome API fails", condition: "Failed", readStatus: 403, state: "error", repeat: true},
		{name: "submission fails", postStatus: 422, state: "error", posts: 1},
		{name: "retirement already done", outcome: "continues", condition: "Complete", state: "submitted", posts: 1, deletes: 1, deleteStatus: 404},
		{name: "retirement accepted", outcome: "continues", condition: "Complete", state: "submitted", posts: 1, deletes: 1, deleteStatus: 202},
		{name: "retirement without content", outcome: "pass", condition: "Complete", state: "pass", deletes: 1, deleteStatus: 204},
		{name: "retirement refused", outcome: "continues", condition: "Complete", state: "error", deletes: 1, deleteStatus: 403, detail: "delete Job example-job: HTTP 403"},
		{name: "retirement unavailable", outcome: "continues", condition: "Complete", state: "error", deletes: 1, deleteStatus: 503},
		{name: "terminal retirement refused", outcome: "pass", condition: "Complete", state: "error", deletes: 1, deleteStatus: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newReconcileRig(t)
			if tc.outcome != "" {
				rig.outcome(testCommit, "row", tc.outcome)
			}
			if tc.condition != "" || tc.name == "running" {
				created := testWritten
				if tc.newer {
					created = testWritten.Add(time.Second)
				}
				rig.jobs = []Job{fixtureJob(testCommit, "row", tc.condition, created)}
				if tc.newer {
					old := fixtureJob(testCommit, "row", "Complete", testWritten.Add(-time.Hour))
					old.Metadata.Name = "old-job"
					// The API need not return Jobs in creation order.
					rig.jobs = append(rig.jobs, old)
				}
			}
			if tc.name == "continue" {
				otherCommit := fixtureJob(strings.Repeat("f", 40), "row", "Failed", testWritten)
				otherCommit.Metadata.Name = "different-commit"
				otherRow := fixtureJob(testCommit, "other-row", "Complete", testWritten)
				otherRow.Metadata.Name = "different-row"
				rig.jobs = append(rig.jobs, otherCommit, otherRow)
			}
			if tc.started {
				rig.records = []Record{{testCommit, buildjob.Slug("row"), testWritten}}
			}
			rig.readStatus = tc.readStatus
			if tc.postStatus != 0 {
				rig.postStatus = tc.postStatus
			}
			if tc.deleteStatus != 0 {
				rig.deleteStatus = tc.deleteStatus
			}
			options := fixtureOptions()
			options.DryRun = tc.dry
			remaining := len(rig.jobs)
			if tc.deletes != 0 && (tc.deleteStatus == 0 || tc.deleteStatus == 202 || tc.deleteStatus == 204 || tc.deleteStatus == 404) {
				remaining -= tc.deletes
			}
			ticks := 1
			if tc.repeat {
				ticks = 2
			}
			for range ticks {
				results := rig.reconciler.Run(context.Background(), options)
				if len(results) != 1 || results[0].State != tc.state || len(rig.posts) != tc.posts || len(rig.deletes) != tc.deletes || len(rig.jobs) != remaining {
					t.Fatalf("results=%+v posts=%d deletes=%v remaining=%d; want %s, %d posts, %d deletes, %d remaining", results, len(rig.posts), rig.deletes, len(rig.jobs), tc.state, tc.posts, tc.deletes, remaining)
				}
				if tc.deletes != 0 && rig.deletes[0] != "example-job" {
					t.Fatalf("deleted a different Job: %v", rig.deletes)
				}
				if tc.posts != 0 && tc.deletes != 0 && !slices.Equal(rig.mutations, []string{"delete", "create"}) {
					t.Fatalf("continued before retiring Job evidence: %v", rig.mutations)
				}
				if tc.detail != "" && !strings.Contains(results[0].Detail, tc.detail) {
					t.Fatalf("detail = %q; want %q", results[0].Detail, tc.detail)
				}
				if tc.dry {
					var stdout, summary bytes.Buffer
					failed, err := WriteResults(&stdout, &summary, results)
					if failed || err != nil || !strings.Contains(summary.String(), tc.detail) || len(rig.mutations) != 0 {
						t.Fatalf("dry run mutated Jobs or lost its proposal: %v, %v, %q, %v", failed, err, &summary, rig.mutations)
					}
				}
			}
			if !tc.dry && tc.deletes != 0 && tc.state == tc.outcome {
				// Once retired, terminal outcomes remain discoverable without any Job.
				rig.records = []Record{{testCommit, buildjob.Slug("row"), testWritten}}
				options.Mode, options.Commit = "reconcile", ""
				results := rig.reconciler.Run(context.Background(), options)
				if len(results) != 1 || results[0].State != tc.state || len(rig.deletes) != tc.deletes || len(rig.posts) != 0 {
					t.Fatalf("durable terminal result changed after Job retirement: %+v, deletes=%v posts=%d", results, rig.deletes, len(rig.posts))
				}
			}
		})
	}
}

func TestReconciliationIsIdempotentAndHasNoContinuationCountCap(t *testing.T) {
	rig := newReconcileRig(t)
	options := fixtureOptions()
	if results := rig.reconciler.Run(context.Background(), options); len(results) != 1 || results[0].State != "submitted" {
		t.Fatal(results)
	}
	// The API's next snapshot contains the newly queued Job. Another tick must not duplicate it.
	rig.jobs = []Job{fixtureJob(testCommit, "row", "Suspended", testWritten)}
	if results := rig.reconciler.Run(context.Background(), options); results[0].State != "active" || len(rig.posts) != 1 {
		t.Fatalf("duplicate enrollment: %+v, posts=%d", results, len(rig.posts))
	}
	rig.jobs = nil
	for i := range 12 {
		job := fixtureJob(testCommit, "row", "Complete", testWritten.Add(-time.Hour))
		job.Metadata.Name = fmt.Sprintf("ended-%d", i)
		rig.jobs = append(rig.jobs, job)
	}
	rig.outcome(testCommit, "row", "continues")
	if results := rig.reconciler.Run(context.Background(), options); results[0].State != "submitted" || len(rig.posts) != 2 || len(rig.deletes) != 12 || len(rig.jobs) != 0 {
		t.Fatalf("valid continuation truncated or evidence retained: %+v, deletes=%v", results, rig.deletes)
	}
}

func TestDiscoveryUsesDurableRecordsAndHistoricalRows(t *testing.T) {
	rig := newReconcileRig(t)
	// These SHA-256 commits share all 63 characters that fit in a Kubernetes label.
	// Only the full annotation distinguishes them.
	older, newer := strings.Repeat("b", 64), strings.Repeat("b", 63)+"c"
	rig.jobs = []Job{
		fixtureJob(newer, "new-row", "Suspended", testWritten),
		fixtureJob(newer, "old-row", "Suspended", testWritten),
	}
	rig.records = []Record{{older, buildjob.Slug("old-row"), testWritten.Add(-time.Hour)}}
	rig.outcome(older, "old-row", "continues")
	var loaded []string
	rig.load = func(_ context.Context, commit, id string) (manifest.Model, []manifest.Row, error) {
		loaded = append(loaded, commit)
		name := "old-row"
		if commit == newer {
			name = "new-row"
		}
		return fixtureModel(), []manifest.Row{fixtureRow(name)}, nil
	}
	options := fixtureOptions()
	options.Mode, options.Commit = "reconcile", ""
	results := rig.reconciler.Run(context.Background(), options)
	if !slices.Equal(loaded, []string{newer, older}) || len(results) != 2 || results[0].State != "active" || results[1].Row != "old-row" || results[1].State != "submitted" || len(rig.posts) != 1 {
		t.Fatalf("loaded=%v results=%+v", loaded, results)
	}
	annotations := rig.posts[0]["metadata"].(map[string]any)["annotations"].(map[string]any)
	if annotations[commitLabel] != older {
		t.Fatalf("submitted a continuation for the wrong full commit: %v", annotations)
	}
	rig.jobs = append(rig.jobs, fixtureJob(older, "old-row", "Suspended", testWritten))
	results = rig.reconciler.Run(context.Background(), options)
	if len(results) != 2 || results[0].State != "active" || results[1].State != "active" || len(rig.posts) != 1 {
		t.Fatalf("full-SHA Jobs were duplicated or mismatched: %+v, posts=%d", results, len(rig.posts))
	}
}

func TestPartialEnrollmentAndIndependentFailuresSurviveTTL(t *testing.T) {
	rig := newReconcileRig(t)
	rig.records = []Record{{testCommit, buildjob.Slug("failed"), testWritten}, {testCommit, buildjob.Slug("crashed"), testWritten}}
	rig.outcome(testCommit, "failed", "fail")
	rig.load = func(context.Context, string, string) (manifest.Model, []manifest.Row, error) {
		return fixtureModel(), []manifest.Row{fixtureRow("failed"), fixtureRow("crashed"), fixtureRow("not-started")}, nil
	}
	options := fixtureOptions()
	options.Mode, options.Commit = "reconcile", ""
	results := rig.reconciler.Run(context.Background(), options)
	if len(results) != 3 || results[0].State != "fail" || results[1].State != "error" || results[2].State != "submitted" || len(rig.posts) != 1 {
		t.Fatalf("partial enrollment = %+v", results)
	}
	var stdout, summary bytes.Buffer
	failed, err := WriteResults(&stdout, &summary, results)
	if !failed || err != nil || !strings.Contains(stdout.String(), "\tfail\t") || !strings.Contains(summary.String(), "| error |") || !strings.Contains(summary.String(), "not-started") {
		t.Fatalf("failure summary = %v, %v, %q, %q", failed, err, &stdout, &summary)
	}
}

func TestNoDiscoveryDoesNotEnrollHEAD(t *testing.T) {
	rig := newReconcileRig(t)
	rig.load = func(context.Context, string, string) (manifest.Model, []manifest.Row, error) {
		t.Error("empty discovery must not load or enroll a commit")
		return manifest.Model{}, nil, nil
	}
	options := fixtureOptions()
	options.Mode, options.Commit = "reconcile", ""
	results := rig.reconciler.Run(context.Background(), options)
	var stdout bytes.Buffer
	failed, err := WriteResults(&stdout, nil, results)
	if len(results) != 0 || len(rig.posts) != 0 || failed || err != nil || !strings.Contains(stdout.String(), "nothing to reconcile") {
		t.Fatalf("empty discovery = %+v, %q, %v", results, &stdout, err)
	}
}

func TestLoadErrorsAndRowSelection(t *testing.T) {
	rig := newReconcileRig(t)
	rig.load = func(context.Context, string, string) (manifest.Model, []manifest.Row, error) {
		return manifest.Model{}, nil, errors.New("historical manifest unavailable")
	}
	options := fixtureOptions()
	if got := rig.reconciler.Run(context.Background(), options); len(got) != 1 || got[0].State != "error" {
		t.Fatal(got)
	}
	rig.load = func(context.Context, string, string) (manifest.Model, []manifest.Row, error) {
		return fixtureModel(), []manifest.Row{fixtureRow("one"), fixtureRow("two")}, nil
	}
	options.Row = "two"
	if got := rig.reconciler.Run(context.Background(), options); len(got) != 1 || got[0].Row != "two" || got[0].State != "submitted" {
		t.Fatal(got)
	}
	options.Row = "absent"
	if got := rig.reconciler.Run(context.Background(), options); len(got) != 1 || got[0].State != "error" || len(rig.posts) != 1 {
		t.Fatal(got)
	}
}

func TestPaginationForJobsAndDurableRecords(t *testing.T) {
	var jobPages, objectPages int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		switch req.URL.Path {
		case "/apis/batch/v1/namespaces/example/jobs":
			jobPages++
			if q.Get("labelSelector") != "app.kubernetes.io/name=formal-model,formal-model/model=fixture" {
				t.Error("selector changed while paging")
			}
			if q.Get("continue") == "" {
				serveJSON(w, map[string]any{"metadata": map[string]string{"continue": "next+page/="}, "items": []Job{fixtureJob(testCommit, "one", "Complete", testWritten)}})
			} else {
				if q.Get("continue") != "next+page/=" {
					t.Error("Job continuation token was not preserved")
				}
				serveJSON(w, map[string]any{"items": []Job{fixtureJob(testCommit, "two", "Suspended", testWritten)}})
			}
		case "/storage/v1/b/example-bucket/o":
			objectPages++
			if q.Get("prefix") != "proofs/fixture/" {
				t.Error("object prefix changed while paging")
			}
			if q.Get("pageToken") == "" {
				serveJSON(w, map[string]any{"nextPageToken": "objects+next/=", "items": []map[string]string{{"name": "proofs/fixture/" + testCommit + "/one/row.json"}, {"name": "proofs/fixture/" + testCommit + "/one/checkpoint.json"}, {"name": "proofs/other/" + testCommit + "/one/row.json"}}})
			} else {
				if q.Get("pageToken") != "objects+next/=" {
					t.Error("object page token was not preserved")
				}
				serveJSON(w, map[string]any{"items": []map[string]string{{"name": "proofs/fixture/" + testCommit + "/two/outcome.json"}}})
			}
		default:
			t.Error("unexpected API")
		}
	}))
	defer server.Close()
	kube := Kubernetes{HTTP: server.Client(), Base: server.URL, Namespace: "example"}
	jobs, err := kube.ListJobs(context.Background(), "fixture")
	if err != nil || len(jobs) != 2 || jobPages != 2 {
		t.Fatalf("jobs=%v pages=%d err=%v", jobs, jobPages, err)
	}
	store := Store{Google: testGoogle(server), Bucket: "example-bucket", Prefix: "proofs"}
	records, err := store.ListRecords(context.Background(), "fixture")
	if err != nil || len(records) != 2 || objectPages != 2 {
		t.Fatalf("records=%v pages=%d err=%v", records, objectPages, err)
	}
}

func TestDiscoveryCommitFallbackAndStableOrdering(t *testing.T) {
	older, newest := strings.Repeat("b", 40), strings.Repeat("c", 64)
	oldJob := fixtureJob(older, "row", "Complete", testWritten.Add(-time.Hour))
	delete(oldJob.Metadata.Annotations, commitLabel)
	newJob := fixtureJob(newest, "row", "Complete", testWritten)
	commits, err := discoveredCommits([]Job{oldJob, newJob, newJob}, nil)
	if err != nil || !slices.Equal(commits, []string{newest, older}) {
		t.Fatalf("commits=%v, %v", commits, err)
	}
	oldJob.Metadata.Labels[commitLabel] = "short"
	commits, err = discoveredCommits([]Job{oldJob, newJob}, nil)
	if err == nil || !slices.Equal(commits, []string{newest}) {
		t.Fatalf("invalid commit was silently accepted: %v, %v", commits, err)
	}
}

func TestJobTerminalConditionsRequireTrue(t *testing.T) {
	job := fixtureJob(testCommit, "row", "Complete", testWritten)
	job.Status.Conditions[0].Status = "False"
	if !job.Active() {
		t.Fatal("Complete=False is not terminal")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestSummaryEscapesCellsAndReportsWriteFailures(t *testing.T) {
	var stdout, summary bytes.Buffer
	results := []Result{{"fixture", testCommit, "row|name", "noresult", "needs\nattention"}}
	failed, err := WriteResults(&stdout, &summary, results)
	if !failed || err != nil || !strings.Contains(summary.String(), "row\\|name") || !strings.Contains(summary.String(), "needs attention") {
		t.Fatalf("summary=%q failed=%v err=%v", &summary, failed, err)
	}
	if _, err := WriteResults(failingWriter{}, nil, results); err == nil {
		t.Fatal("stdout error was lost")
	}
	if _, err := WriteResults(&stdout, failingWriter{}, results); err == nil {
		t.Fatal("summary error was lost")
	}
}

func TestAnOlderActiveJobPreventsDuplicateSubmission(t *testing.T) {
	rig := newReconcileRig(t)
	rig.jobs = []Job{
		fixtureJob(testCommit, "row", "Complete", testWritten),
		fixtureJob(testCommit, "row", "Suspended", testWritten.Add(-time.Hour)),
	}
	rig.outcome(testCommit, "row", "continues")
	results := rig.reconciler.Run(context.Background(), fixtureOptions())
	if len(results) != 1 || results[0].State != "active" || len(rig.posts) != 0 || len(rig.deletes) != 0 || len(rig.jobs) != 2 {
		t.Fatalf("older queued Job duplicated or terminal evidence deleted: %+v, deletes=%v", results, rig.deletes)
	}
}

func TestListFailuresAndRepeatedPageTokensAreErrors(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusServiceUnavailable, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.WriteHeader(status)
				if status == http.StatusOK {
					serveJSON(w, map[string]any{"metadata": map[string]string{"continue": "same"}, "nextPageToken": "same"})
				}
			}))
			defer server.Close()
			kube := Kubernetes{HTTP: server.Client(), Base: server.URL, Namespace: "example"}
			if _, err := kube.ListJobs(context.Background(), "fixture"); err == nil {
				t.Fatal("Job list failure or cycle was accepted")
			}
			store := Store{Google: testGoogle(server), Bucket: "example-bucket"}
			if _, err := store.ListRecords(context.Background(), "fixture"); err == nil {
				t.Fatal("object list failure or cycle was accepted")
			}
		})
	}
}
