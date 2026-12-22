package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// standInRig is the stand-in over the run's world behind a githubtest.Counter, with its clock set
// by the test, and the repair's own GitHub client and readers (cievents.Readers) pointed at it, as
// startup_delivery.go builds them.
type standInRig struct {
	world   *World
	standIn *StandIn
	counter *githubtest.Counter
	client  *githubapp.Client
	at      time.Time
}

func newStandInRig(t *testing.T) *standInRig {
	t.Helper()
	key, pemText := githubtest.Key(t)
	rig := &standInRig{world: runWorld(t)}
	rig.standIn = NewStandIn(rig.world, &key.PublicKey, func() time.Time { return rig.at })
	rig.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: rig.standIn.ServeHTTP})
	client, err := githubapp.New(&auth.AppConfig{ID: AppID, ClientID: "Iv1.ci-repair-sim", PEM: pemText}, rig.counter.URL(),
		githubapp.WithHTTPClient(rig.counter.HTTPClient(githubrate.CallerOf)), githubapp.WithUserAgent("envoy-dispatch-ci-repair"))
	if err != nil || client == nil {
		t.Fatalf("build the repair's client: %v, %v", client, err)
	}
	rig.client = client
	return rig
}

// read reads o at the time at with the repair's reader of o's kind, under caller ci_repair.
func (r *standInRig) read(t *testing.T, at time.Time, o lanerepair.Object) []lanerepair.Answer {
	t.Helper()
	r.at = at
	ctx := githubrate.WithCaller(context.Background(), cievents.RepairCaller)
	owner, repo, _ := strings.Cut(o.Repo, "/")
	token, err := r.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		t.Fatalf("mint the token of %s: %v", o.Repo, err)
	}
	answers, err := cievents.Readers()[o.Kind](ctx, r.client, token, o)
	if err != nil {
		t.Fatalf("read %+v at %s: %v", o, at, err)
	}
	return answers
}

// decode decodes answer's body into into, failing the test where it holds none.
func decode(t *testing.T, answer lanerepair.Answer, into any) {
	t.Helper()
	if answer.Status != http.StatusOK || len(answer.Body) == 0 {
		t.Fatalf("answer %+v carries no body", answer)
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		t.Fatalf("decode %s: %v", answer.Body, err)
	}
}

// findReRun is a re-run of the run's world that satisfies keep.
func findReRun(t *testing.T, w *World, keep func(*WorkflowRun) bool) *WorkflowRun {
	t.Helper()
	for _, run := range w.Runs {
		if run.ReRun != nil && keep(run) {
			return run
		}
	}
	t.Fatal("the run's world holds no such re-run")
	return nil
}

// The stand-in answers each read the repair makes from the true state at the moment of the read: a
// check run 404 before GitHub created it, queued, then completed; a suite in progress during its
// second attempt with that attempt's runs counted, completed after; a workflow run at its newest
// attempt and at one attempt; a suite's newest-attempt runs paged by 100 to its count; and a
// status context's GraphQL read, which finds no status, since the run sends none. The Counter counts every read under the repair's
// caller kind and User-Agent.
func TestTheStandInAnswersTheRepairsReadsFromTheTruth(t *testing.T) {
	rig := newStandInRig(t)
	run := findReRun(t, rig.world, func(r *WorkflowRun) bool { return len(r.Attempts[1].Jobs) > 100 })
	repo, first, second := run.Head.Repo, run.Attempts[0], run.Attempts[1]
	job := first.Jobs[len(first.Jobs)-1]
	jobObject := lanerepair.Object{Kind: "check_run", Repo: repo, HeadSHA: run.Head.SHA, ID: job.ID}

	if got := rig.read(t, job.Created.Add(-time.Second), jobObject); len(got) != 1 || got[0].Status != http.StatusNotFound {
		t.Errorf("check run %d read before its creation answered %+v, want one 404", job.ID, got)
	}
	var checkRun struct {
		ID         int64   `json:"id"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
		HeadSHA    string  `json:"head_sha"`
		App        struct {
			ID int64 `json:"id"`
		} `json:"app"`
		CheckSuite struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
	}
	decode(t, rig.read(t, job.Created, jobObject)[0], &checkRun)
	if checkRun.ID != job.ID || checkRun.Status == "completed" && job.Completed.After(job.Created) || checkRun.HeadSHA != run.Head.SHA ||
		checkRun.App.ID != ActionsAppID || checkRun.CheckSuite.ID != run.Suite.ID {
		t.Errorf("check run %d read at its creation answered %+v", job.ID, checkRun)
	}
	decode(t, rig.read(t, job.Completed, jobObject)[0], &checkRun)
	if checkRun.Status != "completed" || checkRun.Conclusion == nil || *checkRun.Conclusion != job.Conclusion {
		t.Errorf("check run %d read at its completion answered status %s conclusion %v, want completed %s", job.ID, checkRun.Status, checkRun.Conclusion, job.Conclusion)
	}

	suiteObject := lanerepair.Object{Kind: "check_suite", Repo: repo, HeadSHA: run.Head.SHA, ID: run.Suite.ID}
	var suite struct {
		Status      string `json:"status"`
		LatestCount int    `json:"latest_check_runs_count"`
		UpdatedAt   string `json:"updated_at"`
	}
	decode(t, rig.read(t, second.End.Add(-time.Second), suiteObject)[0], &suite)
	if suite.Status == "completed" {
		t.Errorf("suite %d read during attempt 2 answered completed", run.Suite.ID)
	}
	decode(t, rig.read(t, second.SuiteDoneAt, suiteObject)[0], &suite)
	if suite.Status != "completed" || suite.LatestCount != len(second.Jobs) || suite.UpdatedAt != second.SuiteDoneAt.Format(time.RFC3339) {
		t.Errorf("suite %d read at attempt 2's completion answered %+v, want completed, %d runs, updated %s", run.Suite.ID, suite, len(second.Jobs), second.SuiteDoneAt.Format(time.RFC3339))
	}

	var workflowRun struct {
		ID           int64  `json:"id"`
		RunAttempt   int    `json:"run_attempt"`
		Status       string `json:"status"`
		CheckSuiteID int64  `json:"check_suite_id"`
		RunStartedAt string `json:"run_started_at"`
	}
	decode(t, rig.read(t, second.Start, lanerepair.Object{Kind: "workflow_run", Repo: repo, ID: run.ID})[0], &workflowRun)
	if workflowRun.RunAttempt != 2 || workflowRun.Status == "completed" || workflowRun.CheckSuiteID != run.Suite.ID || workflowRun.RunStartedAt != second.Start.Format(time.RFC3339) {
		t.Errorf("workflow run %d read at attempt 2's start answered %+v", run.ID, workflowRun)
	}
	decode(t, rig.read(t, second.RunDoneAt, lanerepair.Object{Kind: "workflow_run", Repo: repo, ID: run.ID, Attempt: 1})[0], &workflowRun)
	if workflowRun.RunAttempt != 1 || workflowRun.Status != "completed" {
		t.Errorf("workflow run %d's attempt 1 answered %+v", run.ID, workflowRun)
	}
	if got := rig.read(t, first.Start, lanerepair.Object{Kind: "workflow_run", Repo: repo, ID: run.ID, Attempt: 2}); len(got) != 1 || got[0].Status != http.StatusNotFound {
		t.Errorf("workflow run %d's attempt 2 read before it started answered %+v, want one 404", run.ID, got)
	}

	before := rig.counter.Count(githubtest.CheckRuns)
	listed := rig.read(t, second.SuiteDoneAt, lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: repo, HeadSHA: run.Head.SHA, ID: run.Suite.ID, Attempt: 2})
	if pages, want := rig.counter.Count(githubtest.CheckRuns)-before, (len(second.Jobs)+99)/100; pages != want {
		t.Errorf("the listing of suite %d (%d runs) read %d pages, want %d", run.Suite.ID, len(second.Jobs), pages, want)
	}
	ids := map[int64]bool{}
	for _, answer := range listed {
		ids[answer.ID] = true
	}
	for _, job := range second.Jobs {
		if !ids[job.ID] {
			t.Errorf("the listing of suite %d lacks attempt 2's run %d", run.Suite.ID, job.ID)
		}
	}
	if len(listed) != len(second.Jobs) {
		t.Errorf("the listing of suite %d answered %d runs, want attempt 2's %d alone", run.Suite.ID, len(listed), len(second.Jobs))
	}

	statuses := rig.read(t, second.SuiteDoneAt, lanerepair.Object{Kind: "status", Repo: repo, HeadSHA: run.Head.SHA, Name: "ci/marked"})
	if len(statuses) != 1 || statuses[0].Status != http.StatusOK {
		t.Errorf("the status read of %s answered %+v, want one 200", run.Head.SHA, statuses)
	}

	for _, r := range rig.counter.Requests() {
		if r.UserAgent != "envoy-dispatch-ci-repair" {
			t.Errorf("%s %s carried User-Agent %q", r.Method, r.Path, r.UserAgent)
		}
		if r.Kind != githubtest.Other && r.Caller != cievents.RepairCaller {
			t.Errorf("%s %s was counted under caller %q", r.Method, r.Path, r.Caller)
		}
	}
	if rig.counter.Count(githubtest.CheckSuites) == 0 || rig.counter.Count(githubtest.WorkflowRuns) == 0 || rig.counter.Count(githubtest.Statuses) == 0 {
		t.Errorf("the Counter missed a kind of read: %s", rig.counter.Summary())
	}
	if log := rig.standIn.Requests(); len(log) != len(rig.counter.Requests()) {
		t.Errorf("the stand-in logged %d requests, the Counter took %d", len(log), len(rig.counter.Requests()))
	}
}

// The stand-in answers the App's own endpoints only to a JWT signed with the App's key, and a
// repository's reads only with a token it minted.
func TestTheStandInRefusesAJWTOrATokenItDidNotIssue(t *testing.T) {
	rig := newStandInRig(t)
	strangerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	strangerPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(strangerKey)}))
	stranger, err := githubapp.New(&auth.AppConfig{ID: AppID, ClientID: "Iv1.ci-repair-sim", PEM: strangerPEM}, rig.counter.URL(),
		githubapp.WithHTTPClient(rig.counter.HTTPClient(githubrate.CallerOf)))
	if err != nil || stranger == nil {
		t.Fatalf("build the stranger's client: %v", err)
	}
	owner, repo, _ := strings.Cut(rig.world.Heads[0].Repo, "/")
	if _, err := stranger.RepositoryToken(context.Background(), owner, repo); err == nil {
		t.Error("a JWT signed with another key minted a token")
	}
	request, err := http.NewRequest(http.MethodGet, rig.counter.URL()+"/repos/"+rig.world.Heads[0].Repo+"/check-runs/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_not-minted")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("a read with a token the stand-in never minted answered %d, want 401", response.StatusCode)
	}
}
