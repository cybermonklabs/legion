package codegraphsched

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	retirementQueueRepoB = "github.com/example/retirement-renamed"
	retirementQueueRepoC = "github.com/example/retirement-renamed-again"
)

var retirementQueueLostReply = errors.New("retirement POST response lost")
var retirementQueueRenderError = errors.New("retirement manifest rendering failed")

type retirementQueueManifest struct {
	Name         string `json:"name"`
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repositoryId"`
	Engine       string `json:"engine"`
}

type retirementQueuePorts struct {
	*fakePorts
	h            *retirementQueueFixture
	beforeSeal   func(JobRequest)
	renderError  error
	beforePermit func(JobRequest)
	afterPermit  func(JobRequest, func() error) error
	afterPost    func(JobRequest) error
	requests     []JobRequest
	permitErrors []error
	adoptions    []JobRequest
	receipts     []JobRequest
}

func (p *retirementQueuePorts) RenderJob(request JobRequest) (json.RawMessage, error) {
	if request.Kind != KindRetire {
		return p.fakePorts.RenderJob(request)
	}
	if p.renderError != nil {
		err := p.renderError
		p.renderError = nil
		return nil, err
	}
	if p.beforeSeal != nil {
		hook := p.beforeSeal
		p.beforeSeal = nil
		hook(request)
	}
	return json.Marshal(retirementQueueManifest{request.Name, request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash})
}

func (p *retirementQueuePorts) CreateJob(ctx context.Context, request JobRequest, permit func() error) (Job, error) {
	if request.Kind != KindRetire {
		return p.fakePorts.CreateJob(ctx, request, permit)
	}
	p.requests = append(p.requests, request)
	job, err := p.fakePorts.CreateJob(ctx, request, func() error {
		if p.beforePermit != nil {
			hook := p.beforePermit
			p.beforePermit = nil
			hook(request)
		}
		err := permit()
		p.permitErrors = append(p.permitErrors, err)
		if err != nil {
			return err
		}
		stored := p.h.attempt(request.Name)
		if stored.intent == nil || stored.created != nil || stored.request.JobUID != "" ||
			!bytes.Equal(stored.request.JobManifest, request.JobManifest) {
			p.h.t.Fatalf("permitted %s without committing its sealed create intent: %+v", request.Name, stored)
		}
		if p.afterPermit != nil {
			hook := p.afterPermit
			p.afterPermit = nil
			return hook(request, permit)
		}
		return nil
	})
	if err == nil && p.afterPost != nil {
		hook := p.afterPost
		p.afterPost = nil
		if err := hook(request); err != nil {
			return Job{}, err
		}
		job = p.jobs[request.Name]
	}
	return job, err
}

func (p *retirementQueuePorts) AdoptJob(ctx context.Context, request JobRequest, ownsLease func() error) (Job, error) {
	if request.Kind == KindRetire {
		p.adoptions = append(p.adoptions, request)
	}
	return p.fakePorts.AdoptJob(ctx, request, ownsLease)
}

func (p *retirementQueuePorts) RunResult(ctx context.Context, request JobRequest) (*Result, error) {
	if request.Kind == KindRetire || request.Kind == KindBucketGC {
		p.receipts = append(p.receipts, request)
		stored := p.h.attempt(request.Name)
		if stored.request.Source != request.Source || stored.request.JobUID != request.JobUID ||
			stored.request.RunID != request.RunID || stored.request.Engine.Hash != request.Engine.Hash ||
			(request.Kind == KindRetire && (!stored.terminal || request.JobUID == "")) {
			p.h.t.Fatalf("receipt read lacked exact durable evidence: request=%+v attempt=%+v", request, stored)
		}
	}
	return p.fakePorts.RunResult(ctx, request)
}

type retirementQueueFixture struct {
	*fixture
	manager *retirementQueuePorts
	chainID string
}

func newRetirementQueueFixture(t *testing.T) *retirementQueueFixture {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
	h := &retirementQueueFixture{fixture: f}
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test and repository_id = $1 and engine_hash = $2`, testRepositoryID, engineA).Scan(&h.chainID))
	h.manager = &retirementQueuePorts{fakePorts: f.ports, h: h}
	h.restartScheduler()
	return h
}

func (h *retirementQueueFixture) restartScheduler() {
	h.current = New(h.db, h.manager, h.clock)
}

func (h *retirementQueueFixture) rename(repo string) {
	h.t.Helper()
	requireOK(h.t, h.admin.AddSource(h.ctx, Source{Repo: repo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
	var current string
	requireOK(h.t, h.db.QueryRow(h.ctx, `select s.repo from codegraph_chains c join codegraph_sources s using (test, repository_id)
		where c.test and c.chain_id = $1 and c.repository_id = $2`, h.chainID, testRepositoryID).Scan(&current))
	if current != repo {
		h.t.Fatalf("rename committed %q, want %q", current, repo)
	}
}

func (h *retirementQueueFixture) enqueue() error {
	return h.current.scheduleMaintenance(h.ctx, h.now, func() error { return nil })
}

func (h *retirementQueueFixture) key(repo string) string {
	return fmt.Sprintf("retire:%s:%d:%s", h.chainID, testRepositoryID, repo)
}

func (h *retirementQueueFixture) legacyRun() string {
	h.t.Helper()
	var run runRow
	requireOK(h.t, writeTenant(h.ctx, h.db, true, func(tx pgx.Tx) error {
		chain, err := readChain(tx.QueryRow(h.ctx, selectChains+` where c.test and c.chain_id = $1`, h.chainID))
		if err != nil {
			return err
		}
		run, err = insertRun(h.ctx, tx, chain.request(KindRetire), "retire:"+h.chainID, h.now)
		return err
	}))
	return run.id
}

type retirementQueueRun struct {
	request             JobRequest
	key, state, outcome string
	finished            *time.Time
	next                time.Time
	attempts            int
}

func (h *retirementQueueFixture) run(id string) retirementQueueRun {
	h.t.Helper()
	var r retirementQueueRun
	requireOK(h.t, h.db.QueryRow(h.ctx, `select request, work_key, state, outcome, finished_at, next_attempt_at,
		(select count(*) from codegraph_attempts a where a.run_id = r.run_id)
		from codegraph_runs r where test and chain_id = $1 and run_id = $2 and kind = 'retire'`, h.chainID, id).
		Scan(&r.request, &r.key, &r.state, &r.outcome, &r.finished, &r.next, &r.attempts))
	return r
}

func (h *retirementQueueFixture) openRun(repo string) string {
	h.t.Helper()
	var ids []string
	rows, err := h.db.Query(h.ctx, `select run_id::text from codegraph_runs where test and chain_id = $1 and kind = 'retire'
		and state = 'open' and request->'Source'->>'repo' = $2 and (request->'Source'->>'repositoryId')::bigint = $3`, h.chainID, repo, testRepositoryID)
	requireOK(h.t, err)
	ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	requireOK(h.t, err)
	if len(ids) > 1 {
		h.t.Fatalf("storage %s has duplicate open retirement runs %v", repo, ids)
	}
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func (h *retirementQueueFixture) queued(repo string, wantID string, wantKey string) string {
	h.t.Helper()
	id := h.openRun(repo)
	if id == "" || wantID != "" && id != wantID {
		h.t.Fatalf("storage %s has open run %q, want %q (or one new run)", repo, id, wantID)
	}
	run := h.run(id)
	if run.key != wantKey || run.request.Source.Repo != repo || run.request.Source.RepositoryID != testRepositoryID ||
		run.request.ChainID != h.chainID || run.request.Engine.Hash != engineA || !run.request.Test {
		h.t.Fatalf("open retirement identity differs for %s: %+v", repo, run)
	}
	return id
}

func (h *retirementQueueFixture) prepare(runID string) attemptRow {
	h.t.Helper()
	prepared, err := h.current.queuedAttempts(h.ctx, h.now)
	requireOK(h.t, err)
	for _, a := range prepared {
		if a.runID == runID {
			if len(a.request.JobManifest) != 0 || a.request.JobUID != "" || a.createStarted != nil || a.jobCreated != nil {
				h.t.Fatalf("prepared attempt should have positive never-issued evidence: %+v", a)
			}
			return a
		}
	}
	h.t.Fatalf("scheduler did not allocate an attempt for open run %s", runID)
	return attemptRow{}
}

func (h *retirementQueueFixture) seal(a *attemptRow) {
	h.t.Helper()
	sealed, err := h.current.sealJobManifest(h.ctx, a, func() error { return nil })
	requireOK(h.t, err)
	if !sealed || len(a.request.JobManifest) == 0 {
		h.t.Fatalf("scheduler refused to seal current retirement %s", a.request.Name)
	}
}

type retirementQueueAttempt struct {
	request                   JobRequest
	intent, created, finished *time.Time
	terminal                  bool
	outcome                   string
	result                    *Result
}

func (h *retirementQueueFixture) attempt(name string) retirementQueueAttempt {
	h.t.Helper()
	var a retirementQueueAttempt
	requireOK(h.t, h.db.QueryRow(h.ctx, `select request, job_create_started_at, job_created_at, finished_at,
		coalesce(request->>'RetirementTerminalVerified' = 'true', false), outcome, result
		from codegraph_attempts where job_name = $1`, name).
		Scan(&a.request, &a.intent, &a.created, &a.finished, &a.terminal, &a.outcome, &a.result))
	return a
}

type retirementQueueMarker struct {
	id, repo, engine string
	repositoryID     int64
	at               *time.Time
	stopped          bool
}

func (h *retirementQueueFixture) marker() retirementQueueMarker {
	h.t.Helper()
	var m retirementQueueMarker
	requireOK(h.t, h.db.QueryRow(h.ctx, `select coalesce(c.retirement_run_id::text, ''), c.retired_at, c.gc_stopped,
		coalesce(r.request->'Source'->>'repo', ''), coalesce((r.request->'Source'->>'repositoryId')::bigint, 0),
		coalesce(r.request->'Engine'->>'hash', '') from codegraph_chains c
		left join codegraph_runs r on r.run_id = c.retirement_run_id and r.chain_id = c.chain_id and r.test = c.test
		where c.test and c.chain_id = $1`, h.chainID).
		Scan(&m.id, &m.at, &m.stopped, &m.repo, &m.repositoryID, &m.engine))
	return m
}

func (h *retirementQueueFixture) marked(job JobRequest, stopped bool) {
	h.t.Helper()
	m := h.marker()
	r := h.run(job.RunID)
	if m.id != job.RunID || m.repo != job.Source.Repo || m.repositoryID != testRepositoryID || m.engine != engineA ||
		m.at == nil || r.finished == nil || !m.at.Equal(*r.finished) || m.stopped != stopped {
		h.t.Fatalf("retirement marker %+v, want exact completed run %s of %s and gc_stopped=%t", m, job.RunID, job.Source.Repo, stopped)
	}
}

func (h *retirementQueueFixture) sameMarker(want retirementQueueMarker) {
	h.t.Helper()
	if got := h.marker(); !reflect.DeepEqual(got, want) {
		h.t.Fatalf("retirement marker changed: got %+v, want %+v", got, want)
	}
}

func (h *retirementQueueFixture) jobs() []JobRequest {
	return jobsOf(h.ports, KindRetire, engineA)
}

func (h *retirementQueueFixture) posts(want int) {
	h.t.Helper()
	if jobs := h.jobs(); len(jobs) != want {
		var addresses []string
		for _, job := range jobs {
			addresses = append(addresses, fmt.Sprintf("%s/%d run=%s attempt=%d", job.Source.Repo, job.Source.RepositoryID, job.RunID, job.Attempt))
		}
		h.t.Fatalf("retirement POST count = %d, want %d. Submitted addresses: %v", len(jobs), want, addresses)
	}
}

func (h *retirementQueueFixture) posted(index int, repo, runID string) JobRequest {
	h.t.Helper()
	h.posts(index + 1)
	return h.postAt(index, repo, runID)
}

func (h *retirementQueueFixture) postAt(index int, repo, runID string) JobRequest {
	h.t.Helper()
	job := h.jobs()[index]
	var manifest retirementQueueManifest
	requireOK(h.t, json.Unmarshal(job.JobManifest, &manifest))
	if job.Name == "" || job.RunID == "" || runID != "" && job.RunID != runID || job.ChainID != h.chainID ||
		!job.Test || job.Source.Repo != repo || job.Source.RepositoryID != testRepositoryID || job.Engine.Hash != engineA ||
		manifest != (retirementQueueManifest{job.Name, repo, testRepositoryID, engineA}) {
		h.t.Fatalf("unexpected sealed retirement request for %s (run %s): %+v manifest=%+v", repo, runID, job, manifest)
	}
	return job
}

func (h *retirementQueueFixture) sameAttempt(name string, want retirementQueueAttempt) {
	h.t.Helper()
	if got := h.attempt(name); !reflect.DeepEqual(got, want) {
		h.t.Fatalf("attempt %s changed: got %+v, want %+v", name, got, want)
	}
}

func (h *retirementQueueFixture) sameRun(id string, want retirementQueueRun) {
	h.t.Helper()
	if got := h.run(id); !reflect.DeepEqual(got, want) {
		h.t.Fatalf("run %s changed: got %+v, want %+v", id, got, want)
	}
}

func (h *retirementQueueFixture) exactRead(reads []JobRequest, name, repo string) {
	h.t.Helper()
	for _, read := range reads {
		if read.Name == name && read.Source.Repo == repo && read.Source.RepositoryID == testRepositoryID &&
			read.ChainID == h.chainID && read.Engine.Hash == engineA {
			return
		}
	}
	h.t.Fatalf("no operation for exact Job %s at %s/%d: %+v", name, repo, testRepositoryID, reads)
}

func (h *retirementQueueFixture) done(job JobRequest, outcome string) {
	h.t.Helper()
	a := h.attempt(job.Name)
	r := h.run(job.RunID)
	if a.finished == nil || !a.terminal || a.outcome != outcome || a.request.JobUID != h.ports.jobs[job.Name].UID ||
		r.state != "done" || r.outcome != outcome || r.finished == nil || r.request.Source != job.Source ||
		outcome == "ok" && (a.result == nil || a.result.Buckets["us-west1"].Result != "ok" || a.result.Buckets["us-central1"].Result != "ok") {
		h.t.Fatalf("settlement lost exact terminal history for %s: attempt=%+v run=%+v", job.Name, a, r)
	}
}

func (h *retirementQueueFixture) running(job JobRequest) {
	h.t.Helper()
	attempt := h.attempt(job.Name)
	manager, exists := h.ports.jobs[job.Name]
	if !exists || manager.Finished || manager.UID == "" || attempt.request.JobUID != manager.UID || attempt.finished != nil ||
		attempt.created == nil || attempt.intent == nil || attempt.terminal || h.run(job.RunID).state != "open" {
		h.t.Fatalf("expected Job %s to remain open and running: manager=%+v attempt=%+v", job.Name, manager, attempt)
	}
}

func (h *retirementQueueFixture) superseded(runID string, a attemptRow) {
	h.t.Helper()
	r := h.run(runID)
	if r.state != "superseded" || r.finished == nil || r.outcome != "index storage identity changed" {
		h.t.Fatalf("old run %s kept the queue open: %+v", runID, r)
	}
	if a.request.Name != "" {
		old := h.attempt(a.request.Name)
		if old.finished == nil || old.outcome != "index storage identity changed" || old.request.JobUID != "" ||
			len(old.request.JobManifest) != 0 || old.intent != nil || old.terminal || old.result != nil {
			h.t.Fatalf("superseded unissued attempt has incorrect evidence: %+v", old)
		}
	}
}

func (h *retirementQueueFixture) finish(job JobRequest, result *Result) {
	h.t.Helper()
	h.ports.finish(h.t, job, result)
	h.tick()
}

func (h *retirementQueueFixture) absentAttempt() attemptRow {
	return attemptRow{request: JobRequest{Kind: KindRetire, Name: "retirement-job-with-no-attempt", ChainID: h.chainID,
		Test: true, Source: Source{Repo: testRepo, RepositoryID: testRepositoryID, Test: true}, Engine: Engine{Hash: engineA}}}
}

func (h *retirementQueueFixture) submissionGuard(a attemptRow) {
	h.t.Helper()
	before := len(h.manager.requests)
	requireOK(h.t, h.current.submit(h.ctx, a, h.now, func() error { return nil }))
	if len(h.manager.requests) != before {
		h.t.Fatalf("submissionPending or sealJobManifest allowed ineligible attempt %s to reach the manager", a.request.Name)
	}
}

func (h *retirementQueueFixture) blockEnqueue() string {
	h.t.Helper()
	var name string
	requireOK(h.t, writeTenant(h.ctx, h.db, true, func(tx pgx.Tx) error {
		chain, err := readChain(tx.QueryRow(h.ctx, selectChains+` where c.test and c.chain_id = $1`, h.chainID))
		if err != nil {
			return err
		}
		run, err := insertRun(h.ctx, tx, chain.request(KindInitializeIndex), "inherited-initializer:"+h.chainID, h.now)
		if err != nil {
			return err
		}
		a, err := insertAttempt(h.ctx, tx, run, 1, "", h.now)
		if err != nil {
			return err
		}
		name = a.request.Name
		_, err = tx.Exec(h.ctx, `update codegraph_attempts set finished_at = $2, outcome = 'no result',
			request = jsonb_set(request, '{JobManifest}', '{"legacy":true}') where job_name = $1`, name, h.now)
		if err != nil {
			return err
		}
		return endRun(h.ctx, tx, run.id, "failed", "no result", h.now)
	}))
	return name
}

func (h *retirementQueueFixture) unknown(err error, detail string) {
	h.t.Helper()
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), detail) {
		h.t.Fatalf("retirement error = %v, want UNKNOWN for %s", err, detail)
	}
}

func (h *retirementQueueFixture) startCollection(repo string) JobRequest {
	h.t.Helper()
	count := len(jobsOf(h.ports, KindBucketGC, engineA))
	h.now = h.now.Add(gcInterval)
	h.tick()
	jobs := jobsOf(h.ports, KindBucketGC, engineA)
	if len(jobs) != count+1 || jobs[count].Source.Repo != repo || jobs[count].Source.RepositoryID != testRepositoryID ||
		jobs[count].ChainID != h.chainID || !jobs[count].Test {
		h.t.Fatalf("want one new collection of %s/%d: %+v", repo, testRepositoryID, jobs)
	}
	return jobs[count]
}

func retirementQueueDegradedReceipt() *Result {
	return &Result{Buckets: map[string]BucketResult{"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved"}}}
}

type retirementQueueStage int

const (
	retirementQueueEmpty retirementQueueStage = iota
	retirementQueueUnissued
	retirementQueueIssued
	retirementQueueDone
	retirementQueueLegacyStamp
)

type retirementQueueRow struct {
	slug  string
	stage retirementQueueStage
	stale bool
}

type retirementQueueEvent string

const (
	retirementQueueEnqueue  retirementQueueEvent = "enqueue-with-verified-current-evidence"
	retirementQueueUnknown  retirementQueueEvent = "enqueue-or-permit-with-unknown-evidence"
	retirementQueueCreate   retirementQueueEvent = "create"
	retirementQueueRetry    retirementQueueEvent = "create-retry"
	retirementQueueLost     retirementQueueEvent = "create-return-lost"
	retirementQueueReceipt  retirementQueueEvent = "manager-terminal-receipt"
	retirementQueueDegraded retirementQueueEvent = "missing-or-degraded-receipt"
	retirementQueueStop     retirementQueueEvent = "stop"
	retirementQueueRestart  retirementQueueEvent = "restart"
	retirementQueueRename   retirementQueueEvent = "source-path-change"
)

func TestRetirementLifecycleQueue(t *testing.T) {
	rows := []retirementQueueRow{
		{"vacant-for-current-address", retirementQueueEmpty, false},
		{"queued-current-positively-unissued", retirementQueueUnissued, false},
		{"current-attempt-possibly-issued", retirementQueueIssued, false},
		{"queued-stale-positively-unissued", retirementQueueUnissued, true},
		{"stale-attempt-possibly-issued", retirementQueueIssued, true},
		{"retirement-complete-for-current-address", retirementQueueDone, false},
		{"retirement-complete-for-old-address", retirementQueueDone, true},
		{"legacy-completion-without-exact-run-identity", retirementQueueLegacyStamp, false},
	}
	events := []retirementQueueEvent{retirementQueueEnqueue, retirementQueueUnknown, retirementQueueCreate, retirementQueueRetry,
		retirementQueueLost, retirementQueueReceipt, retirementQueueDegraded, retirementQueueStop, retirementQueueRestart, retirementQueueRename}
	for _, row := range rows {
		for _, event := range events {
			t.Run(row.slug+"/"+string(event), func(t *testing.T) {
				runRetirementQueueCell(newRetirementQueueFixture(t), row, event)
			})
		}
	}
}

func (h *retirementQueueFixture) receiptGuard(job JobRequest, result *Result) {
	h.t.Helper()
	if job.Name == "" {
		job = h.absentAttempt().request
		h.ports.jobs[job.Name] = Job{UID: "orphan-job-uid"}
	}
	h.ports.finish(h.t, job, result)
	adoptions, receipts := len(h.manager.adoptions), len(h.manager.receipts)
	h.tick()
	for _, read := range h.manager.adoptions[adoptions:] {
		if read.Name == job.Name {
			h.t.Fatalf("openAttempts dispatched Job %s without an eligible attempt", job.Name)
		}
	}
	for _, read := range h.manager.receipts[receipts:] {
		if read.Name == job.Name {
			h.t.Fatalf("openAttempts allowed receipt I/O for ineligible Job %s", job.Name)
		}
	}
}

func (h *retirementQueueFixture) lostCreate(a attemptRow, rename string) {
	h.t.Helper()
	before := len(h.jobs())
	h.manager.afterPost = func(request JobRequest) error {
		if request.Name != a.request.Name {
			h.t.Fatalf("lost response injected at %s, want %s", request.Name, a.request.Name)
		}
		if rename != "" {
			h.rename(rename)
		}
		return retirementQueueLostReply
	}
	if err := h.current.Tick(h.ctx); !errors.Is(err, retirementQueueLostReply) {
		h.t.Fatalf("lost create response did not reach scheduler: %v", err)
	}
	wantPosts := before + 1
	if rename != "" {
		wantPosts++
	}
	h.posts(wantPosts)
	job := h.postAt(before, testRepo, a.runID)
	got := h.attempt(job.Name)
	if got.intent == nil || got.created != nil || got.finished != nil || got.terminal || got.request.JobUID != "" ||
		h.run(job.RunID).attempts != 1 {
		h.t.Fatalf("lost create response changed attempt identity or invented observation: %+v", got)
	}
	if rename != "" {
		h.queued(testRepo, job.RunID, h.key(testRepo))
		replacement := h.postAt(before+1, rename, "")
		h.queued(rename, replacement.RunID, h.key(rename))
		h.running(replacement)
		if replacement.RunID == job.RunID {
			h.t.Fatal("renamed storage reused old run after a lost create response")
		}
	}
	h.tick()
	h.running(job)
	h.posts(wantPosts)
}

func runRetirementQueueCell(h *retirementQueueFixture, row retirementQueueRow, event retirementQueueEvent) {
	h.t.Helper()
	var runID string
	var a attemptRow
	var job, collection JobRequest
	if row.stage == retirementQueueLegacyStamp {
		_, err := h.db.Exec(h.ctx, `update codegraph_chains set retired_at = $2 where test and chain_id = $1`, h.chainID, h.now)
		requireOK(h.t, err)
	}
	if row.stage == retirementQueueUnissued || row.stage == retirementQueueIssued {
		requireOK(h.t, h.enqueue())
		runID = h.queued(testRepo, "", h.key(testRepo))
		a = h.prepare(runID)
		if row.stage == retirementQueueUnissued && event == retirementQueueRetry {
			before := h.attempt(a.request.Name)
			h.manager.renderError = retirementQueueRenderError
			if err := h.current.Tick(h.ctx); !errors.Is(err, retirementQueueRenderError) {
				h.t.Fatalf("first submission did not fail before the seal: %v", err)
			}
			h.posts(0)
			h.sameAttempt(a.request.Name, before)
		}
		if row.stage == retirementQueueIssued {
			if event == retirementQueueRetry || event == retirementQueueLost {
				h.manager.afterPermit = func(JobRequest, func() error) error { return retirementQueueLostReply }
				if err := h.current.Tick(h.ctx); !errors.Is(err, retirementQueueLostReply) {
					h.t.Fatalf("fixture did not stop between permit and POST: %v", err)
				}
				issued := h.attempt(a.request.Name)
				if issued.intent == nil || len(issued.request.JobManifest) == 0 || issued.created != nil || issued.request.JobUID != "" {
					h.t.Fatalf("fixture lacks a sealed attempt with possible issue: %+v", issued)
				}
			} else {
				h.tick()
				job = h.posted(0, testRepo, runID)
				h.running(job)
			}
		}
	}
	if row.stage == retirementQueueDone {
		h.tick()
		job = h.posted(0, testRepo, "")
		runID = job.RunID
		a = attemptRow{runID: runID, request: h.attempt(job.Name).request}
		h.finish(job, regionalSuccess())
		h.done(job, "ok")
		h.marked(job, false)
		if event == retirementQueueReceipt || event == retirementQueueDegraded {
			collection = h.startCollection(testRepo)
		}
	}
	currentRepo := testRepo
	if row.stale && event != retirementQueueLost {
		h.rename(retirementQueueRepoB)
		currentRepo = retirementQueueRepoB
	}
	marker := h.marker()
	beforePosts := len(h.jobs())
	var beforeRun retirementQueueRun
	var beforeAttempt retirementQueueAttempt
	if runID != "" {
		beforeRun = h.run(runID)
		beforeAttempt = h.attempt(a.request.Name)
	}
	switch event {
	case retirementQueueEnqueue, retirementQueueUnknown:
		var blocker string
		var savedBlocker retirementQueueAttempt
		if event == retirementQueueUnknown {
			blocker = h.blockEnqueue()
			savedBlocker = h.attempt(blocker)
		}
		requireOK(h.t, h.current.advanceRetirements(h.ctx, h.now))
		err := h.enqueue()
		if blocker != "" {
			h.sameAttempt(blocker, savedBlocker)
		}
		if blocker != "" && (row.stage != retirementQueueDone || row.stale) {
			h.unknown(err, blocker)
			want := ""
			if !row.stale {
				want = runID
			}
			if got := h.openRun(currentRepo); got != want {
				h.t.Fatalf("unknown enqueue changed open identity at %s: got %q, want %q", currentRepo, got, want)
			}
		} else {
			requireOK(h.t, err)
			switch {
			case row.stage == retirementQueueDone && !row.stale:
				if h.openRun(currentRepo) != "" {
					h.t.Fatal("already retired current storage was enqueued again")
				}
			case !row.stale && runID != "":
				h.queued(currentRepo, runID, h.key(currentRepo))
			default:
				newID := h.queued(currentRepo, "", h.key(currentRepo))
				if newID == runID || h.run(newID).attempts != 0 {
					h.t.Fatalf("enqueue at %s did not create a fresh queue entry: %s", currentRepo, newID)
				}
			}
		}
		if row.stale && row.stage == retirementQueueUnissued {
			h.superseded(runID, a)
		} else if runID != "" {
			h.sameRun(runID, beforeRun)
			h.sameAttempt(a.request.Name, beforeAttempt)
		}
		h.posts(beforePosts)
		h.sameMarker(marker)

	case retirementQueueCreate, retirementQueueRetry:
		switch row.stage {
		case retirementQueueEmpty, retirementQueueLegacyStamp, retirementQueueDone:
			if a.request.Name == "" {
				a = h.absentAttempt()
			}
			h.submissionGuard(a)
			h.posts(beforePosts)
			h.assertNoPhantomAttempt(a.request.Name, runID == "")
			if runID != "" {
				h.sameRun(runID, beforeRun)
				h.sameAttempt(a.request.Name, beforeAttempt)
			}
		case retirementQueueUnissued:
			h.tick()
			want := runID
			if row.stale {
				want = ""
				h.superseded(runID, a)
			}
			created := h.posted(beforePosts, currentRepo, want)
			if !row.stale && created.Name != a.request.Name {
				h.t.Fatalf("submitted %s instead of queued attempt %s", created.Name, a.request.Name)
			}
		case retirementQueueIssued:
			beforeReads := len(h.manager.adoptions)
			h.tick()
			h.exactRead(h.manager.adoptions[beforeReads:], a.request.Name, testRepo)
			switch {
			case row.stale:
				replacement := h.posted(beforePosts, currentRepo, "")
				h.queued(currentRepo, replacement.RunID, h.key(currentRepo))
				h.sameAttempt(a.request.Name, beforeAttempt)
				h.sameRun(runID, beforeRun)
			case event == retirementQueueRetry:
				retry := h.posted(beforePosts, currentRepo, runID)
				if retry.Name != a.request.Name || !bytes.Equal(retry.JobManifest, beforeAttempt.request.JobManifest) {
					h.t.Fatalf("retry did not use the original sealed attempt: %+v", retry)
				}
				h.running(retry)
			default:
				h.posts(beforePosts)
				h.running(job)
				h.sameAttempt(a.request.Name, beforeAttempt)
			}
		}
		h.sameMarker(marker)

	case retirementQueueLost:
		switch {
		case row.stage == retirementQueueIssued && row.stale:
			h.lostCreate(a, retirementQueueRepoB)
		case row.stage == retirementQueueIssued || row.stage == retirementQueueUnissued && !row.stale:
			h.lostCreate(a, "")
		default:
			if a.request.Name == "" {
				a = h.absentAttempt()
			}
			if row.stale && row.stage == retirementQueueUnissued {
				h.rename(retirementQueueRepoB)
			}
			h.submissionGuard(a)
			h.posts(beforePosts)
			h.assertNoPhantomAttempt(a.request.Name, runID == "")
			if runID != "" {
				h.sameRun(runID, beforeRun)
				h.sameAttempt(a.request.Name, beforeAttempt)
			}
		}
		h.sameMarker(marker)

	case retirementQueueReceipt, retirementQueueDegraded:
		runRetirementQueueReceiptCell(h, row, event, a, runID, job, collection, currentRepo, marker, beforeAttempt)

	case retirementQueueStop:
		ctx, cancel := context.WithCancel(h.ctx)
		cancel()
		if err := h.current.Tick(ctx); !errors.Is(err, context.Canceled) {
			h.t.Fatalf("stopped scheduler returned %v, want cancellation", err)
		}
		h.posts(beforePosts)
		h.sameMarker(marker)
		if runID != "" {
			h.sameRun(runID, beforeRun)
			h.sameAttempt(a.request.Name, beforeAttempt)
		} else if h.openRun(currentRepo) != "" {
			h.t.Fatal("stopped scheduler wrote a new queue entry")
		}

	case retirementQueueRestart, retirementQueueRename:
		if event == retirementQueueRestart {
			h.restartScheduler()
		} else {
			switch {
			case row.stale && row.stage == retirementQueueDone:
				currentRepo = retirementQueueRepoC
			case row.stale:
				currentRepo = testRepo
			default:
				currentRepo = retirementQueueRepoB
			}
			h.rename(currentRepo)
		}
		adoptions := len(h.manager.adoptions)
		h.tick()
		switch {
		case row.stage == retirementQueueDone && currentRepo == testRepo:
			h.posts(beforePosts)
			h.marked(job, false)
		case row.stage == retirementQueueIssued && currentRepo == testRepo:
			h.posts(beforePosts)
			h.exactRead(h.manager.adoptions[adoptions:], job.Name, testRepo)
			h.running(job)
			h.sameAttempt(a.request.Name, beforeAttempt)
		case row.stage == retirementQueueUnissued && currentRepo == testRepo:
			created := h.posted(beforePosts, currentRepo, runID)
			if created.Name != a.request.Name {
				h.t.Fatalf("original queued attempt %s was replaced by %s", a.request.Name, created.Name)
			}
			h.running(created)
		default:
			created := h.posted(beforePosts, currentRepo, "")
			h.queued(currentRepo, created.RunID, h.key(currentRepo))
			h.running(created)
			if row.stage == retirementQueueUnissued {
				h.superseded(runID, a)
			} else if runID != "" {
				h.sameRun(runID, beforeRun)
				h.sameAttempt(a.request.Name, beforeAttempt)
			}
			if row.stage == retirementQueueIssued {
				h.exactRead(h.manager.adoptions[adoptions:], job.Name, testRepo)
				h.running(job)
			}
		}
		h.sameMarker(marker)
	default:
		h.t.Fatalf("unknown retirement queue event %q", event)
	}
}

func (h *retirementQueueFixture) assertNoPhantomAttempt(name string, absent bool) {
	h.t.Helper()
	if absent {
		var count int
		requireOK(h.t, h.db.QueryRow(h.ctx, `select count(*) from codegraph_attempts where job_name = $1`, name).Scan(&count))
		if count != 0 {
			h.t.Fatalf("unmatched manager observation created %d attempts for %s", count, name)
		}
	}
}

func runRetirementQueueReceiptCell(h *retirementQueueFixture, row retirementQueueRow, event retirementQueueEvent,
	a attemptRow, runID string, job, collection JobRequest, currentRepo string, marker retirementQueueMarker, before retirementQueueAttempt,
) {
	h.t.Helper()
	posts, reads := len(h.jobs()), len(h.manager.receipts)
	result := regionalSuccess()
	if event == retirementQueueDegraded {
		result = retirementQueueDegradedReceipt()
	}
	switch {
	case row.stage == retirementQueueUnissued && row.stale:
		h.ports.jobs[a.request.Name] = Job{UID: "unsealed-job-uid"}
		h.receiptGuard(a.request, result)
		h.superseded(runID, a)
		h.posted(posts, currentRepo, "")
		h.sameMarker(marker)

	case row.stage == retirementQueueUnissued && event == retirementQueueDegraded:
		h.ports.jobs[a.request.Name] = Job{UID: "unsealed-job-uid"}
		h.ports.finish(h.t, a.request, result)
		h.unknown(h.current.Tick(h.ctx), a.request.Name)
		h.posts(posts)
		h.sameAttempt(a.request.Name, before)
		h.sameMarker(marker)
		if len(h.manager.receipts) != reads {
			h.t.Fatal("observeJob read receipt for an attempt without a seal")
		}

	case row.stage == retirementQueueUnissued:
		h.manager.afterPost = func(request JobRequest) error {
			h.ports.finish(h.t, request, result)
			return nil
		}
		h.tick()
		job = h.posted(posts, currentRepo, runID)
		h.exactRead(h.manager.receipts[reads:], job.Name, currentRepo)
		h.done(job, "ok")
		h.marked(job, false)

	case row.stage == retirementQueueIssued:
		h.ports.finish(h.t, job, result)
		err := h.current.Tick(h.ctx)
		h.exactRead(h.manager.receipts[reads:], job.Name, testRepo)
		if row.stale {
			replacement := h.posted(posts, currentRepo, "")
			h.running(replacement)
			h.sameMarker(marker)
		} else {
			h.posts(posts)
		}
		if event == retirementQueueReceipt {
			requireOK(h.t, err)
			h.done(job, "ok")
			if !row.stale {
				h.marked(job, false)
			}
		} else {
			h.unknown(err, "us-central1")
			got := h.attempt(job.Name)
			if !got.terminal || got.finished != nil || got.result != nil || got.request.JobUID != before.request.JobUID ||
				got.request.Source != before.request.Source || !bytes.Equal(got.request.JobManifest, before.request.JobManifest) {
				h.t.Fatalf("degraded observation lost the original attempt or key: %+v", got)
			}
			h.queued(testRepo, runID, h.key(testRepo))
			h.sameMarker(marker)
		}

	case row.stage == retirementQueueDone:
		h.finish(collection, result)
		h.exactRead(h.manager.receipts[reads:], collection.Name, testRepo)
		h.done(job, "ok")
		if row.stale {
			if got := h.runState(collection.Name); got != "superseded" {
				h.t.Fatalf("old collection run state = %q, want superseded", got)
			}
			h.posted(posts, currentRepo, "")
			h.sameMarker(marker)
		} else {
			if event == retirementQueueReceipt {
				if got := h.runState(collection.Name); got != "done" {
					h.t.Fatalf("matching collection run state = %q, want done", got)
				}
				h.marked(job, true)
			} else {
				attempt := h.attempt(collection.Name)
				if h.runState(collection.Name) != "open" || attempt.finished == nil || attempt.outcome != "upload" {
					h.t.Fatalf("degraded collection failed to retain its retry: %+v", attempt)
				}
				h.sameMarker(marker)
			}
			h.posts(posts)
		}

	default:
		h.receiptGuard(job, result)
		h.sameMarker(marker)
		h.assertNoPhantomAttempt(h.absentAttempt().request.Name, true)
		h.posted(posts, currentRepo, "")
	}
}

type retirementPermitRow int

const (
	retirementPermitLegacyEmpty retirementPermitRow = iota
	retirementPermitLegacySealed
	retirementPermitLegacyAdmitted
	retirementPermitCurrent
	retirementPermitStale
	retirementPermitReturn
)

type retirementPermitEvent string

const (
	retirementPermitReady          retirementPermitEvent = "no-rename-and-ready"
	retirementPermitBefore         retirementPermitEvent = "rename-before-permit-commit"
	retirementPermitAfter          retirementPermitEvent = "rename-after-permit-before-post-or-transport-retry"
	retirementPermitPosted         retirementPermitEvent = "rename-after-post-before-settlement"
	retirementPermitSuccess        retirementPermitEvent = "matching-term-with-successful-receipt"
	retirementPermitFailed         retirementPermitEvent = "matching-term-with-absent-or-failed-receipt"
	retirementPermitManagerUnknown retirementPermitEvent = "manager-missing-or-refused"
	retirementPermitCollection     retirementPermitEvent = "late-collection-receipt"
)

func TestRetirementLifecyclePermit(t *testing.T) {
	rows := []struct {
		slug string
		row  retirementPermitRow
	}{
		{"legacy-chain-key-no-attempt", retirementPermitLegacyEmpty},
		{"legacy-chain-key-sealed-no-intent-or-uid", retirementPermitLegacySealed},
		{"legacy-chain-key-with-admitted-job", retirementPermitLegacyAdmitted},
		{"new-key-current-address", retirementPermitCurrent},
		{"known-stale-queued-or-issued-address", retirementPermitStale},
		{"a-returns-after-a-then-b-completed", retirementPermitReturn},
	}
	events := []retirementPermitEvent{retirementPermitReady, retirementPermitBefore, retirementPermitAfter, retirementPermitPosted,
		retirementPermitSuccess, retirementPermitFailed, retirementPermitManagerUnknown, retirementPermitCollection}
	for _, row := range rows {
		for _, event := range events {
			t.Run(row.slug+"/"+string(event), func(t *testing.T) {
				runRetirementPermitCell(newRetirementQueueFixture(t), row.row, event)
			})
		}
	}
}

func (h *retirementQueueFixture) equalCompletionHistory() (JobRequest, JobRequest) {
	h.t.Helper()
	h.tick()
	first := h.posted(0, testRepo, "")
	h.finish(first, regionalSuccess())
	h.done(first, "ok")
	h.marked(first, false)
	h.tick()
	h.posts(1)
	h.rename(retirementQueueRepoB)
	h.tick()
	second := h.posted(1, retirementQueueRepoB, "")
	h.finish(second, regionalSuccess())
	h.done(second, "ok")
	h.marked(second, false)
	firstRun, secondRun := h.run(first.RunID), h.run(second.RunID)
	if first.RunID == second.RunID || !firstRun.finished.Equal(*secondRun.finished) {
		h.t.Fatalf("A and B must have different run IDs and equal completion times: A=%+v B=%+v", firstRun, secondRun)
	}
	return first, second
}

func (h *retirementQueueFixture) overlappingRetirements(old JobRequest, repo string, nextPost int) {
	h.t.Helper()
	collections := len(jobsOf(h.ports, KindBucketGC, engineA))
	marker := h.marker()
	oldAttempt, oldRun := h.attempt(old.Name), h.run(old.RunID)
	h.running(old)
	h.tick()
	newJob := h.posted(nextPost, repo, "")
	h.queued(repo, newJob.RunID, h.key(repo))
	h.running(newJob)
	h.running(old)
	h.sameRun(old.RunID, oldRun)
	h.sameAttempt(old.Name, oldAttempt)
	if newJob.Name == old.Name || newJob.RunID == old.RunID || h.run(newJob.RunID).key == oldRun.key {
		h.t.Fatalf("new storage %s reused the running old retirement %+v", repo, old)
	}
	read := len(h.manager.receipts)
	h.finish(old, regionalSuccess())
	h.exactRead(h.manager.receipts[read:], old.Name, old.Source.Repo)
	h.done(old, "ok")
	h.running(newJob)
	h.sameMarker(marker)
	h.posts(nextPost + 1)
	if len(jobsOf(h.ports, KindBucketGC, engineA)) != collections {
		h.t.Fatal("old-path settlement scheduled collection while the new-address retirement was still running")
	}
	h.finish(newJob, regionalSuccess())
	h.done(newJob, "ok")
	h.marked(newJob, false)
	h.tick()
	h.posts(nextPost + 1)
}

func (h *retirementQueueFixture) renameInCommittedPermit(runID, oldRepo, nextRepo string) {
	h.t.Helper()
	h.manager.afterPermit = func(request JobRequest, permit func() error) error {
		if request.RunID != runID || request.Source.Repo != oldRepo || request.Source.RepositoryID != testRepositoryID {
			h.t.Fatalf("rename in wrong permit: %+v", request)
		}
		committed := h.attempt(request.Name)
		h.rename(nextRepo)
		requireOK(h.t, permit())
		h.sameAttempt(request.Name, committed)
		return nil
	}
}

func runRetirementPermitCell(h *retirementQueueFixture, row retirementPermitRow, event retirementPermitEvent) {
	h.t.Helper()
	var priorA, priorB, oldCollection JobRequest
	if row == retirementPermitReturn {
		priorA, priorB = h.equalCompletionHistory()
		if event == retirementPermitCollection {
			oldCollection = h.startCollection(retirementQueueRepoB)
		}
		h.rename(testRepo)
	}
	marker := h.marker()
	basePosts := len(h.jobs())
	nextRepo := retirementQueueRepoB
	if row == retirementPermitReturn {
		nextRepo = retirementQueueRepoC
	}
	key := h.key(testRepo)
	var runID string
	if row <= retirementPermitLegacyAdmitted {
		key = "retire:" + h.chainID
		runID = h.legacyRun()
		h.queued(testRepo, runID, key)
	} else {
		requireOK(h.t, h.enqueue())
		runID = h.queued(testRepo, "", key)
	}
	var a attemptRow
	if row == retirementPermitLegacySealed || row == retirementPermitStale && event == retirementPermitBefore {
		a = h.prepare(runID)
		h.seal(&a)
		saved := h.attempt(a.request.Name)
		if saved.intent != nil || saved.created != nil || saved.request.JobUID != "" {
			h.t.Fatalf("inherited seal should have neither create intent nor UID: %+v", saved)
		}
	}
	if event == retirementPermitBefore {
		runRetirementBeforePermit(h, row, runID, a, nextRepo, basePosts, marker)
		return
	}
	if event == retirementPermitAfter {
		h.renameInCommittedPermit(runID, testRepo, nextRepo)
		h.tick()
		alreadyPosted := row == retirementPermitLegacySealed
		if alreadyPosted {
			h.posts(basePosts + 2)
		} else {
			h.posts(basePosts + 1)
		}
		old := h.postAt(basePosts, testRepo, runID)
		if alreadyPosted && (old.Name != a.request.Name || !bytes.Equal(old.JobManifest, a.request.JobManifest)) {
			h.t.Fatalf("permitted retry replaced the inherited seal: stored=%+v posted=%+v", a.request, old)
		}
		h.queued(testRepo, runID, key)
		if h.manager.afterPermit != nil {
			h.t.Fatal("scheduler never reached the committed permit")
		}
		h.overlappingRetirements(old, nextRepo, basePosts+1)
		return
	}
	if row == retirementPermitLegacySealed && event == retirementPermitManagerUnknown {
		before := h.attempt(a.request.Name)
		h.now = h.now.Add(2*uncreatedLimit + time.Second)
		h.unknown(h.current.Tick(h.ctx), a.request.Name)
		h.exactRead(h.manager.adoptions, a.request.Name, testRepo)
		h.posts(basePosts)
		h.sameAttempt(a.request.Name, before)
		h.queued(testRepo, runID, key)
		h.sameMarker(marker)
		return
	}
	h.tick()
	job := h.posted(basePosts, testRepo, runID)
	h.queued(testRepo, runID, key)
	h.running(job)
	if a.request.Name != "" && (!bytes.Equal(a.request.JobManifest, job.JobManifest) || a.request.Name != job.Name) {
		h.t.Fatalf("inherited seal was replaced before POST: before=%+v submitted=%+v", a.request, job)
	}
	if row == retirementPermitReturn {
		if job.RunID == priorA.RunID || job.RunID == priorB.RunID {
			h.t.Fatalf("A's return reused historical retirement %s", job.RunID)
		}
		h.done(priorA, "ok")
		h.done(priorB, "ok")
		h.sameMarker(marker)
	}
	stale := row == retirementPermitStale && event != retirementPermitCollection
	if stale || event == retirementPermitPosted {
		h.rename(nextRepo)
	}
	switch event {
	case retirementPermitReady:
		before := len(h.manager.adoptions)
		saved := h.attempt(job.Name)
		h.tick()
		h.exactRead(h.manager.adoptions[before:], job.Name, testRepo)
		h.sameAttempt(job.Name, saved)
		h.sameMarker(marker)
		if stale {
			current := h.posted(basePosts+1, nextRepo, "")
			h.running(current)
		} else {
			h.posts(basePosts + 1)
		}
		h.running(job)
		if row == retirementPermitReturn {
			h.finish(job, regionalSuccess())
			h.marked(job, false)
			h.tick()
			h.posts(basePosts + 1)
		}

	case retirementPermitPosted:
		h.overlappingRetirements(job, nextRepo, basePosts+1)

	case retirementPermitSuccess:
		h.refuseReplacementUID(job)
		reads := len(h.manager.receipts)
		h.finish(job, regionalSuccess())
		h.done(job, "ok")
		h.exactRead(h.manager.receipts[reads:], job.Name, testRepo)
		if stale {
			current := h.posted(basePosts+1, nextRepo, "")
			h.running(current)
			h.sameMarker(marker)
		} else {
			h.posts(basePosts + 1)
			h.marked(job, false)
		}

	case retirementPermitFailed:
		result, outcome := (*Result)(nil), "no result"
		if row == retirementPermitLegacySealed || stale {
			result, outcome = &Result{Outcome: "source"}, "source"
		}
		h.finish(job, result)
		failed := h.attempt(job.Name)
		if !failed.terminal || failed.finished == nil || failed.outcome != outcome ||
			failed.request.JobUID != h.ports.jobs[job.Name].UID || failed.request.Source != job.Source {
			h.t.Fatalf("failure did not settle exact attempt with %q: %+v", outcome, failed)
		}
		h.sameMarker(marker)
		if stale {
			if run := h.run(job.RunID); run.state != "superseded" || run.finished == nil {
				h.t.Fatalf("stale failed attempt was not recorded as closed history: %+v", run)
			}
			current := h.posted(basePosts+1, nextRepo, "")
			h.running(current)
		} else {
			h.posts(basePosts + 1)
			h.queued(testRepo, runID, key)
			due := h.now.Add(time.Minute)
			if run := h.run(runID); !run.next.Equal(due) || run.outcome != outcome || run.attempts != 1 {
				h.t.Fatalf("failure did not schedule the original run's retry for %s: %+v", due, run)
			}
			h.now = due
			h.tick()
			retry := h.posted(basePosts+1, testRepo, runID)
			if retry.Name == job.Name || retry.Attempt != job.Attempt+1 {
				h.t.Fatalf("retry did not create the next attempt of %s: %+v", job.Name, retry)
			}
			h.running(retry)
			h.sameAttempt(job.Name, failed)
		}

	case retirementPermitManagerUnknown:
		saved, savedRun := h.attempt(job.Name), h.run(job.RunID)
		reads := len(h.manager.receipts)
		h.manager.adoptHook = func(request JobRequest) error {
			if request.Name == job.Name {
				return ErrJobRefused
			}
			return nil
		}
		if err := h.current.Tick(h.ctx); !errors.Is(err, ErrJobRefused) {
			h.t.Fatalf("scheduler did not return refused manager observation for %s: %v", job.Name, err)
		}
		h.exactRead(h.manager.adoptions, job.Name, testRepo)
		h.sameAttempt(job.Name, saved)
		h.sameRun(job.RunID, savedRun)
		h.sameMarker(marker)
		if len(h.manager.receipts) != reads {
			h.t.Fatalf("refused manager read allowed receipt I/O for %s", job.Name)
		}
		if stale {
			current := h.posted(basePosts+1, nextRepo, "")
			h.running(current)
		} else {
			h.posts(basePosts + 1)
		}
		h.manager.adoptHook = nil
		h.tick()
		h.running(job)

	case retirementPermitCollection:
		h.finish(job, regionalSuccess())
		h.done(job, "ok")
		h.marked(job, false)
		switch row {
		case retirementPermitStale:
			oldCollection = h.startCollection(testRepo)
			h.rename(nextRepo)
			h.tick()
			current := h.posted(basePosts+1, nextRepo, "")
			h.finish(current, regionalSuccess())
			h.checkLateCollection(oldCollection, testRepo, current, false)
		case retirementPermitReturn:
			h.checkLateCollection(oldCollection, retirementQueueRepoB, job, false)
			h.done(priorA, "ok")
			h.done(priorB, "ok")
		default:
			currentCollection := h.startCollection(testRepo)
			h.marked(job, false)
			h.checkLateCollection(currentCollection, testRepo, job, true)
		}
	default:
		h.t.Fatalf("unknown retirement permit event %q", event)
	}
}

func (h *retirementQueueFixture) refuseReplacementUID(job JobRequest) {
	h.t.Helper()
	original := h.ports.jobs[job.Name]
	attempt := h.attempt(job.Name)
	marker := h.marker()
	reads := len(h.manager.receipts)
	h.ports.jobs[job.Name] = Job{UID: original.UID + "-replacement", Finished: true}
	h.ports.results[job.Name] = regionalSuccess()
	if err := h.current.Tick(h.ctx); !errors.Is(err, ErrJobRefused) {
		h.t.Fatalf("terminal result for a replacement UID reached settlement: %v", err)
	}
	if len(h.manager.receipts) != reads {
		h.t.Fatal("replacement UID authorized receipt I/O")
	}
	h.sameAttempt(job.Name, attempt)
	h.sameMarker(marker)
	h.ports.jobs[job.Name] = original
}

func (h *retirementQueueFixture) checkLateCollection(collection JobRequest, repo string, current JobRequest, matching bool) {
	h.t.Helper()
	reads, posts := len(h.manager.receipts), len(h.jobs())
	marker := h.marker()
	h.finish(collection, regionalSuccess())
	h.exactRead(h.manager.receipts[reads:], collection.Name, repo)
	h.posts(posts)
	state := "superseded"
	if matching {
		state = "done"
	} else {
		h.sameMarker(marker)
	}
	if got := h.runState(collection.Name); got != state {
		h.t.Fatalf("collection settled at %s as %s, want %s", repo, got, state)
	}
	h.marked(current, matching)
}

func runRetirementBeforePermit(h *retirementQueueFixture, row retirementPermitRow, runID string, a attemptRow,
	nextRepo string, basePosts int, marker retirementQueueMarker,
) {
	h.t.Helper()
	calls := len(h.manager.requests)
	switch row {
	case retirementPermitLegacyEmpty:
		h.manager.beforeSeal = func(request JobRequest) {
			if request.RunID != runID || request.Source.Repo != testRepo || request.Source.RepositoryID != testRepositoryID {
				h.t.Fatalf("rename before sealing wrong request: %+v", request)
			}
			a = attemptRow{runID: runID, request: request}
			h.rename(nextRepo)
		}
		h.tick()
		h.posts(basePosts)
		if len(h.manager.requests) != calls || a.request.Name == "" {
			h.t.Fatal("sealJobManifest did not reject the stale positively unissued legacy row")
		}
		saved := h.attempt(a.request.Name)
		if len(saved.request.JobManifest) != 0 || saved.intent != nil || saved.created != nil || saved.terminal {
			h.t.Fatalf("rename before seal manufactured possible issuance: %+v", saved)
		}
		h.tick()
		h.superseded(runID, a)

	case retirementPermitLegacyAdmitted:
		h.tick()
		job := h.posted(basePosts, testRepo, runID)
		basePosts++
		before := h.attempt(job.Name)
		a = attemptRow{runID: runID, request: before.request}
		h.submissionGuard(a)
		if err := h.current.permitWriter(h.ctx, a.request, func() error { return nil }, nil)(); !errors.Is(err, errWriterDeferred) {
			h.t.Fatalf("locked permit would resubmit the admitted attempt: %v", err)
		}
		h.rename(nextRepo)
		h.tick()
		h.running(job)
		h.sameAttempt(job.Name, before)

	default:
		var before *retirementQueueAttempt
		if a.request.Name != "" {
			saved := h.attempt(a.request.Name)
			before = &saved
		}
		if row == retirementPermitStale {
			h.rename(nextRepo)
		} else {
			h.manager.beforePermit = func(request JobRequest) {
				if request.RunID != runID || request.Source.Repo != testRepo || request.Source.RepositoryID != testRepositoryID {
					h.t.Fatalf("rename before locked recheck for wrong request: %+v", request)
				}
				h.rename(nextRepo)
			}
		}
		h.tick()
		if len(h.manager.requests) <= calls || len(h.manager.permitErrors) <= calls ||
			!errors.Is(h.manager.permitErrors[calls], errWriterDeferred) {
			h.t.Fatalf("stale request did not reach the rejecting writer permit: requests=%+v errors=%v", h.manager.requests, h.manager.permitErrors)
		}
		oldRequest := h.manager.requests[calls]
		if oldRequest.RunID != runID || oldRequest.Source.Repo != testRepo || oldRequest.Source.RepositoryID != testRepositoryID {
			h.t.Fatalf("writer refused a different request: %+v", oldRequest)
		}
		old := h.attempt(oldRequest.Name)
		if old.intent != nil || old.created != nil || old.finished != nil || old.terminal || old.request.JobUID != "" ||
			!bytes.Equal(old.request.JobManifest, oldRequest.JobManifest) {
			h.t.Fatalf("refused permit discarded the old seal or authorized a POST: %+v", old)
		}
		if row != retirementPermitStale && row != retirementPermitLegacySealed {
			h.posts(basePosts)
			h.tick()
			h.sameAttempt(oldRequest.Name, old)
		}
		if before != nil {
			h.sameAttempt(a.request.Name, *before)
		}
		if row == retirementPermitLegacySealed {
			h.queued(testRepo, runID, "retire:"+h.chainID)
		}
	}
	replacement := h.posted(basePosts, nextRepo, "")
	h.queued(nextRepo, replacement.RunID, h.key(nextRepo))
	if replacement.RunID == runID {
		h.t.Fatalf("new storage %s reused old run %s", nextRepo, runID)
	}
	h.running(replacement)
	h.sameMarker(marker)
}

func TestRetirementLifecycleQueueComposition(t *testing.T) {
	t.Run("b-permit-then-a-starts-while-b-is-running", func(t *testing.T) {
		h := newRetirementQueueFixture(t)
		h.rename(retirementQueueRepoB)
		requireOK(t, h.enqueue())
		runID := h.queued(retirementQueueRepoB, "", h.key(retirementQueueRepoB))
		h.renameInCommittedPermit(runID, retirementQueueRepoB, testRepo)
		h.tick()
		old := h.posted(0, retirementQueueRepoB, runID)
		h.overlappingRetirements(old, testRepo, 1)
	})
	t.Run("legacy-address-with-same-path-and-foreign-id", func(t *testing.T) {
		h := newRetirementQueueFixture(t)
		runID := h.legacyRun()
		a := h.prepare(runID)
		h.seal(&a)
		foreign := a.request
		foreign.Source.RepositoryID = anotherTestRepositoryID
		var err error
		foreign.JobManifest, err = h.manager.RenderJob(foreign)
		requireOK(t, err)
		requireOK(t, writeTenant(h.ctx, h.db, true, func(tx pgx.Tx) error {
			if _, err := tx.Exec(h.ctx, `update codegraph_runs set request = jsonb_set(request, '{Source,repositoryId}', to_jsonb($2::bigint))
				where run_id = $1`, runID, anotherTestRepositoryID); err != nil {
				return err
			}
			_, err := tx.Exec(h.ctx, `update codegraph_attempts set request = $2 where job_name = $1`, foreign.Name, foreign)
			return err
		}))
		saved := h.attempt(foreign.Name)
		h.tick()
		if len(h.manager.requests) != 2 || len(h.manager.permitErrors) != 2 || h.manager.requests[0].Name != foreign.Name ||
			h.manager.requests[0].Source.RepositoryID != anotherTestRepositoryID || h.manager.requests[0].Source.Repo != testRepo ||
			!errors.Is(h.manager.permitErrors[0], errWriterDeferred) {
			t.Fatalf("writer did not refuse the legacy row with a foreign repository ID: requests=%+v errors=%v",
				h.manager.requests, h.manager.permitErrors)
		}
		current := h.posted(0, testRepo, "")
		h.queued(testRepo, current.RunID, h.key(testRepo))
		h.sameAttempt(foreign.Name, saved)
		h.finish(current, regionalSuccess())
		h.marked(current, false)
		h.ports.jobs[foreign.Name] = Job{UID: "foreign-address-job-uid"}
		h.finish(foreign, regionalSuccess())
		h.done(foreign, "ok")
		h.marked(current, false)
		h.posts(1)
	})
}
