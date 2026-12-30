package codegraphsched

import (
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

const retirementMatrixOtherRepo = "github.com/example/renamed"

var (
	retirementMatrixScanError       = errors.New("receipt listing failed")
	retirementMatrixRejectedReceipt = errors.New("receipt does not name the expected attempt and builder identity")
	retirementMatrixIndexError      = errors.New("regional index read failed")
)

type retirementMatrixReceiptAddress struct {
	test                         bool
	chain, repo, engine, release string
	repository                   int64
}

func retirementMatrixStorage(chain string, src Source, eng Engine) retirementMatrixReceiptAddress {
	return retirementMatrixReceiptAddress{src.Test, chain, src.Repo, eng.Hash, eng.Release, src.RepositoryID}
}

type retirementMatrixReceiptKey struct {
	address retirementMatrixReceiptAddress
	name    string
	attempt int
}

func retirementMatrixReceiptLocation(request JobRequest) retirementMatrixReceiptKey {
	return retirementMatrixReceiptKey{retirementMatrixStorage(request.ChainID, request.Source, request.Engine), request.Name, request.Attempt}
}

type retirementMatrixReceiptReply struct {
	result *Result
	err    error
}

type retirementMatrixReceiptAdoption struct {
	request JobRequest
	job     Job
	err     error
}

type retirementMatrixReceiptPorts struct {
	*fakePorts
	replies   map[retirementMatrixReceiptKey]retirementMatrixReceiptReply
	inventory map[retirementMatrixReceiptAddress][2]BucketState
	list      []map[string]struct{}
	adoptions []retirementMatrixReceiptAdoption
	scans     []JobRequest
	reads     []Chain
	deletes   []JobRequest
}

func (p *retirementMatrixReceiptPorts) ListJobs(ctx context.Context) (map[string]struct{}, error) {
	jobs, err := p.fakePorts.ListJobs(ctx)
	p.list = append(p.list, jobs)
	return jobs, err
}

func (p *retirementMatrixReceiptPorts) AdoptJob(ctx context.Context, request JobRequest, ownsLease func() error) (Job, error) {
	job, err := p.fakePorts.AdoptJob(ctx, request, ownsLease)
	if request.Kind == KindInitializeIndex {
		p.adoptions = append(p.adoptions, retirementMatrixReceiptAdoption{request, job, err})
	}
	return job, err
}

func (p *retirementMatrixReceiptPorts) RunResult(ctx context.Context, request JobRequest) (*Result, error) {
	if request.Kind != KindInitializeIndex {
		return p.fakePorts.RunResult(ctx, request)
	}
	p.scans = append(p.scans, request)
	reply := p.replies[retirementMatrixReceiptLocation(request)]
	return emptyInitializerReceipt(reply.result), reply.err
}

func (p *retirementMatrixReceiptPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	p.reads = append(p.reads, chain)
	if state, ok := p.inventory[retirementMatrixStorage(chain.ID, chain.Source, chain.Engine)]; ok {
		if !state[0].Readable || !state[1].Readable {
			return state, retirementMatrixIndexError
		}
		return state, nil
	}
	return p.fakePorts.ReadState(ctx, chain)
}

func (p *retirementMatrixReceiptPorts) DeleteMismatchedJob(ctx context.Context, request JobRequest, ownsLease func() error) (MismatchRecheck, error) {
	p.deletes = append(p.deletes, request)
	return p.fakePorts.DeleteMismatchedJob(ctx, request, ownsLease)
}

func (p *retirementMatrixReceiptPorts) resetObservations() {
	p.list, p.adoptions, p.scans, p.reads, p.deletes = nil, nil, nil, nil, nil
	p.created = nil
}

type retirementMatrixReceiptSeed struct {
	sealed, intent, admitted, mismatch, terminal, pending, closed bool
}

type retirementMatrixReceiptFixture struct {
	*fixture
	ports *retirementMatrixReceiptPorts
	job   JobRequest
	saved *Result
}

func newRetirementMatrixReceiptFixture(t *testing.T, seed retirementMatrixReceiptSeed) *retirementMatrixReceiptFixture {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineA, true))
	chain, err := readChain(f.db.QueryRow(f.ctx, selectChains+` where c.test and c.repository_id = $1 and c.engine_hash = $2`, testRepositoryID, engineA))
	requireOK(t, err)
	ports := &retirementMatrixReceiptPorts{
		fakePorts: f.ports,
		replies:   make(map[retirementMatrixReceiptKey]retirementMatrixReceiptReply),
		inventory: make(map[retirementMatrixReceiptAddress][2]BucketState),
	}
	f.current = NewTestOnly(f.db, ports, f.clock)
	var attempt attemptRow
	requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		run, err := insertRun(f.ctx, tx, chain.request(KindInitializeIndex), "initialize-index:"+chain.ID, f.now)
		if err != nil {
			return err
		}
		attempt, err = insertAttempt(f.ctx, tx, run, 1, "", f.now)
		return err
	}))
	ownsLease := f.ctx.Err
	if seed.admitted {
		requireOK(t, f.current.submit(f.ctx, attempt, f.now, ownsLease))
		attempt.request = f.storedRequest(attempt.request.Name)
		if len(attempt.request.JobManifest) == 0 || attempt.request.JobUID == "" || !reflect.DeepEqual(ports.jobs[attempt.request.Name], Job{UID: attempt.request.JobUID}) {
			t.Fatalf("fixture did not admit a sealed running Job: %+v", attempt.request)
		}
	} else if seed.sealed {
		sealed, err := f.current.sealJobManifest(f.ctx, &attempt, ownsLease)
		requireOK(t, err)
		if !sealed {
			t.Fatal("fixture did not seal the uncreated attempt")
		}
		if seed.intent {
			requireOK(t, f.current.permitWriter(f.ctx, attempt.request, ownsLease, nil)())
		}
	}
	if seed.terminal {
		job := ports.jobs[attempt.request.Name]
		job.Finished = true
		ports.jobs[attempt.request.Name] = job
		marked, err := f.current.recordJobObservation(f.ctx, attempt.request, job, f.now, false, ownsLease)
		requireOK(t, err)
		if !marked {
			t.Fatal("fixture did not record the verified terminal Job")
		}
	}
	if seed.mismatch {
		mismatch := JobSpecMismatch{UID: attempt.request.JobUID, ExpectedHash: engineA, ObservedHash: engineB}
		tag, err := f.db.Exec(f.ctx, `update codegraph_attempts set request = jsonb_set(request, '{JobMismatch}', $2) where job_name = $1`, attempt.request.Name, mismatch)
		requireOK(t, err)
		if tag.RowsAffected() != 1 {
			t.Fatal("fixture did not bind the mismatch audit to the original attempt")
		}
	}
	var saved *Result
	if seed.pending {
		saved = retirementMatrixAuthenticatedResult(attempt.request, "24112232-2bc5-4bb0-9683-9dc2ef8199af")
		central := saved.Buckets["us-central1"]
		central.Result, central.Reason = "unresolved", "saved Central readback obligation"
		saved.Buckets["us-central1"] = central
		tag, err := f.db.Exec(f.ctx, `update codegraph_attempts set outcome = 'initializer-readback', result = $2 where job_name = $1`, attempt.request.Name, saved)
		requireOK(t, err)
		if tag.RowsAffected() != 1 {
			t.Fatal("fixture did not persist the regional evidence")
		}
	}
	if seed.closed {
		_, err := f.db.Exec(f.ctx, `update codegraph_attempts set outcome = 'no result', finished_at = $2 where job_name = $1`, attempt.request.Name, f.now)
		requireOK(t, err)
		_, err = f.db.Exec(f.ctx, `update codegraph_runs set state = 'superseded', outcome = 'source or engine disabled', finished_at = $2 where run_id = $1`, attempt.runID, f.now)
		requireOK(t, err)
	}
	m := &retirementMatrixReceiptFixture{fixture: f, ports: ports, job: f.storedRequest(attempt.request.Name), saved: saved}
	m.setNoBuildDue()
	m.ports.resetObservations()
	return m
}

func (m *retirementMatrixReceiptFixture) setNoBuildDue() {
	m.t.Helper()
	_, err := m.db.Exec(m.ctx, `update codegraph_chains set covered_version = due_version where test and chain_id = $1`, m.job.ChainID)
	requireOK(m.t, err)
}

func (m *retirementMatrixReceiptFixture) rename(repo string) {
	m.t.Helper()
	source := m.job.Source
	source.Repo = repo
	requireOK(m.t, m.admin.AddSource(m.ctx, source))
	m.setNoBuildDue()
}

func (m *retirementMatrixReceiptFixture) step() error {
	m.ports.resetObservations()
	m.current = NewTestOnly(m.db, m.ports, m.clock)
	return m.current.Tick(m.ctx)
}

func (m *retirementMatrixReceiptFixture) setInventory(repo string, west, central BucketState) {
	source := m.job.Source
	source.Repo = repo
	state := [2]BucketState{west, central}
	for i, bucket := range state {
		if bucket.Readable && !bucket.IndexMissing {
			state[i].Index = &IndexObservation{Bucket: "fixture-" + regions[i]}
		}
	}
	m.ports.inventory[retirementMatrixStorage(m.job.ChainID, source, m.job.Engine)] = state
}

func retirementMatrixHealthyIndex() BucketState {
	return BucketState{Readable: true, Empty: true, RunSequences: map[string]int64{}}
}

func retirementMatrixMissingIndex() BucketState {
	return BucketState{Readable: true, IndexMissing: true}
}

func retirementMatrixAuthenticatedResult(request JobRequest, pod string) *Result {
	result := regionalSuccess()
	name := fmt.Sprintf("gs://receipt-fixture/%s/%d/%s/%s/%s.json", request.Source.Repo, request.Source.RepositoryID, request.Engine.Hash, request.Name, pod)
	result.Pods = []string{pod}
	result.Receipts = map[string]int64{name: 23}
	result.Cluster = "builder-cluster"
	result.KubernetesServiceAccount = "builders/codegraph"
	result.GoogleAccount = "builder@example.invalid"
	result.Buckets["us-west1"] = BucketResult{Result: "ok", Receipt: name}
	result.Buckets["us-central1"] = BucketResult{Result: "ok", Receipt: name}
	return result
}

type retirementMatrixReceiptSnapshot struct {
	request                                                JobRequest
	result                                                 *Result
	outcome, runOutcome, runState                          string
	terminal, retired, collectionStopped                   bool
	intent, created, closed, runClosed, retry, initialized int64
	attempts, retirements                                  int
}

func (m *retirementMatrixReceiptFixture) snapshot() retirementMatrixReceiptSnapshot {
	m.t.Helper()
	var s retirementMatrixReceiptSnapshot
	requireOK(m.t, m.db.QueryRow(m.ctx, `
		select a.request, a.result, a.outcome, r.outcome, r.state,
		       coalesce((a.request->>'InitializerTerminalVerified')::boolean, false),
		       c.retired_at is not null or c.retirement_run_id is not null, c.gc_stopped,
		       coalesce(extract(epoch from a.job_create_started_at)::bigint, 0),
		       coalesce(extract(epoch from a.job_created_at)::bigint, 0),
		       coalesce(extract(epoch from a.finished_at)::bigint, 0),
		       coalesce(extract(epoch from r.finished_at)::bigint, 0),
		       extract(epoch from r.next_attempt_at)::bigint,
		       coalesce(extract(epoch from c.indexes_initialized_at)::bigint, 0),
		       (select count(*) from codegraph_attempts where run_id = a.run_id),
		       (select count(*) from codegraph_runs where test = r.test and chain_id = r.chain_id and kind = 'retire')
		from codegraph_attempts a join codegraph_runs r using (run_id) join codegraph_chains c using (test, chain_id)
		where a.job_name = $1 and r.test`, m.job.Name).Scan(
		&s.request, &s.result, &s.outcome, &s.runOutcome, &s.runState, &s.terminal, &s.retired, &s.collectionStopped,
		&s.intent, &s.created, &s.closed, &s.runClosed, &s.retry, &s.initialized, &s.attempts, &s.retirements))
	return s
}

func retirementMatrixStoredResult(t *testing.T, result *Result) *Result {
	t.Helper()
	data, err := json.Marshal(result)
	requireOK(t, err)
	var stored *Result
	requireOK(t, json.Unmarshal(data, &stored))
	return stored
}

func (m *retirementMatrixReceiptFixture) checkSnapshot(got, want retirementMatrixReceiptSnapshot) {
	m.t.Helper()
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got.request)
		wantJSON, _ := json.Marshal(want.request)
		gotResult, _ := json.Marshal(got.result)
		wantResult, _ := json.Marshal(want.result)
		m.t.Fatalf("durable initializer state = %+v\nwant %+v\nrequest = %s\nwant %s\nresult = %s\nwant %s", got, want, gotJSON, wantJSON, gotResult, wantResult)
	}
}

func (m *retirementMatrixReceiptFixture) checkPortReads(listed bool, adoptionCount, scanCount int, readRepos ...string) {
	m.t.Helper()
	if len(m.ports.list) != 1 {
		m.t.Fatalf("want one manager list, got %d", len(m.ports.list))
	}
	if _, got := m.ports.list[0][m.job.Name]; got != listed {
		m.t.Fatalf("manager LIST includes %s = %t, want %t", m.job.Name, got, listed)
	}
	if len(m.ports.adoptions) != adoptionCount || len(m.ports.scans) != scanCount || len(m.ports.reads) != len(readRepos) || len(m.ports.deletes) != 0 {
		m.t.Fatalf("adoptions=%+v scans=%+v index reads=%+v deletes=%+v, want counts %d/%d/%d/0", m.ports.adoptions, m.ports.scans, m.ports.reads, m.ports.deletes, adoptionCount, scanCount, len(readRepos))
	}
	for _, adoption := range m.ports.adoptions {
		m.checkSealedRequest(adoption.request, m.job)
	}
	for _, scan := range m.ports.scans {
		m.checkSealedRequest(scan, m.job)
	}
	for i, repo := range readRepos {
		chain := m.ports.reads[i]
		source := m.job.Source
		source.Repo = repo
		if chain.Source != source || chain.ID != m.job.ChainID || chain.Engine.Hash != m.job.Engine.Hash || chain.Engine.Release != m.job.Engine.Release || !reflect.DeepEqual(chain.Engine.Settings, m.job.Engine.Settings) {
			m.t.Fatalf("strict index read went to %+v, want %s for repository %d and engine %s", chain, repo, source.RepositoryID, m.job.Engine.Hash)
		}
	}
}

func (m *retirementMatrixReceiptFixture) checkSealedRequest(got, want JobRequest) {
	m.t.Helper()
	if !reflect.DeepEqual(got, want) {
		m.t.Fatalf("wanted original attempt %+v, got %+v", want, got)
	}
}

func (m *retirementMatrixReceiptFixture) checkManagerMiss() {
	m.t.Helper()
	if len(m.ports.adoptions) != 1 || !errors.Is(m.ports.adoptions[0].err, ErrJobMissing) || m.ports.adoptions[0].job != (Job{}) {
		m.t.Fatalf("want a manager-confirmed missing original Job, got %+v", m.ports.adoptions)
	}
}

func (m *retirementMatrixReceiptFixture) checkOtherPosts(retireRepo string) {
	m.t.Helper()
	var posted []JobRequest
	for _, job := range m.ports.created {
		if job.Kind != KindList {
			posted = append(posted, job)
		}
	}
	if retireRepo == "" {
		if len(posted) != 0 {
			m.t.Fatalf("unexpected writer POSTs: %+v", posted)
		}
		return
	}
	if len(posted) != 1 {
		m.t.Fatalf("want one retirement POST for %s, got %+v", retireRepo, posted)
	}
	job := posted[0]
	source := m.job.Source
	source.Repo = retireRepo
	if job.Kind != KindRetire || job.Source != source || job.ChainID != m.job.ChainID || job.Test != m.job.Test || job.Engine.Hash != m.job.Engine.Hash || job.Engine.Release != m.job.Engine.Release || !reflect.DeepEqual(job.Engine.Settings, m.job.Engine.Settings) || job.Engine.State != Retired {
		m.t.Fatalf("retirement POST went to the wrong writer address: %+v", job)
	}
}

func retirementMatrixCheckError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		requireOK(t, err)
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("scheduler error = %v, want %q", err, want)
	}
}

type retirementMatrixReceiptTransition string

const (
	retirementReceiptKeep         retirementMatrixReceiptTransition = "keep"
	retirementReceiptRefuse       retirementMatrixReceiptTransition = "refuse"
	retirementReceiptDefer        retirementMatrixReceiptTransition = "defer"
	retirementReceiptPost         retirementMatrixReceiptTransition = "post"
	retirementReceiptDisabled     retirementMatrixReceiptTransition = "disabled"
	retirementReceiptAbsent       retirementMatrixReceiptTransition = "no result"
	retirementReceiptSuccess      retirementMatrixReceiptTransition = "ok"
	retirementReceiptMismatch     retirementMatrixReceiptTransition = "job-spec-mismatch"
	retirementReceiptFailure      retirementMatrixReceiptTransition = "source"
	retirementReceiptSave         retirementMatrixReceiptTransition = "initializer-readback"
	retirementReceiptStalePending retirementMatrixReceiptTransition = "stale-pending"
	retirementReceiptStaleAbsent  retirementMatrixReceiptTransition = "stale-absent"
	retirementReceiptExpiryCheck  retirementMatrixReceiptTransition = "expiry-receipt-check"
)

func retirementMatrixExpectedAfter(t *testing.T, before retirementMatrixReceiptSnapshot, now time.Time, transition retirementMatrixReceiptTransition, result *Result) retirementMatrixReceiptSnapshot {
	t.Helper()
	want := before
	switch transition {
	case retirementReceiptKeep, retirementReceiptRefuse, retirementReceiptDefer:
		return want
	case retirementReceiptSave:
		want.outcome = "initializer-readback"
		want.result = retirementMatrixStoredResult(t, result)
		return want
	case retirementReceiptStalePending, retirementReceiptStaleAbsent:
		want.closed, want.runClosed = now.Unix(), now.Unix()
		want.runState, want.runOutcome = "superseded", "index storage identity changed"
		if transition == retirementReceiptStaleAbsent {
			want.outcome, want.result = "no result", nil
		}
		return want
	case retirementReceiptDisabled, retirementReceiptAbsent, retirementReceiptSuccess, retirementReceiptMismatch, retirementReceiptFailure:
		want.closed = now.Unix()
		want.outcome = string(transition)
		want.result = retirementMatrixStoredResult(t, result)
		want.runOutcome = string(transition)
		if transition == retirementReceiptMismatch && before.result != nil {
			want.outcome, want.result = before.outcome, before.result
		}
		switch transition {
		case retirementReceiptDisabled:
			want.runState, want.runClosed = "failed", now.Unix()
		case retirementReceiptSuccess:
			want.runState, want.runClosed = "done", now.Unix()
			want.terminal, want.initialized = true, now.Unix()
		default:
			want.retry = now.Add(time.Minute).Unix()
		}
		return want
	default:
		t.Fatalf("unhandled durable transition %q", transition)
		return want
	}
}

func TestRetirementLifecycleExpiry(t *testing.T) {
	columns := [...]struct {
		name                     string
		retired, expired, listed bool
	}{
		{name: "active-within-create-window"},
		{name: "active-after-window", expired: true},
		{name: "retired-within-window", retired: true},
		{name: "retired-after-window", retired: true, expired: true},
		{name: "list-present-get-404", listed: true},
	}
	const (
		post          = retirementReceiptPost
		absent        = retirementReceiptAbsent
		disabled      = retirementReceiptDisabled
		keep          = retirementReceiptKeep
		refuse        = retirementReceiptRefuse
		deferMissing  = retirementReceiptDefer
		strict        = retirementReceiptSuccess
		mismatch      = retirementReceiptMismatch
		expiryReceipt = retirementReceiptExpiryCheck
	)
	rows := [...]struct {
		name string
		seed retirementMatrixReceiptSeed
		want [len(columns)]retirementMatrixReceiptTransition
	}{
		{"positive-never-issued-evidence", retirementMatrixReceiptSeed{}, [5]retirementMatrixReceiptTransition{post, absent, disabled, absent, deferMissing}},
		{"sealed-only-no-intent-or-uid", retirementMatrixReceiptSeed{sealed: true}, [5]retirementMatrixReceiptTransition{post, expiryReceipt, refuse, refuse, deferMissing}},
		{"recorded-create-intent-uid-unknown", retirementMatrixReceiptSeed{sealed: true, intent: true}, [5]retirementMatrixReceiptTransition{post, expiryReceipt, keep, refuse, deferMissing}},
		{"bound-uid-no-terminal-proof", retirementMatrixReceiptSeed{admitted: true}, [5]retirementMatrixReceiptTransition{strict, strict, refuse, refuse, deferMissing}},
		{"recorded-mismatch-and-no-saved-result", retirementMatrixReceiptSeed{admitted: true, mismatch: true}, [5]retirementMatrixReceiptTransition{mismatch, mismatch, refuse, refuse, deferMissing}},
		{"recorded-mismatch-with-legacy-pending-result", retirementMatrixReceiptSeed{admitted: true, mismatch: true, pending: true}, [5]retirementMatrixReceiptTransition{mismatch, mismatch, refuse, refuse, deferMissing}},
		{"legacy-pending-without-mismatch", retirementMatrixReceiptSeed{admitted: true, pending: true}, [5]retirementMatrixReceiptTransition{strict, strict, refuse, refuse, deferMissing}},
		{"historical-sealed-closure-without-terminal-proof", retirementMatrixReceiptSeed{admitted: true, closed: true}, [5]retirementMatrixReceiptTransition{keep, keep, refuse, refuse, refuse}},
		{"durable-terminal-with-no-pending-result", retirementMatrixReceiptSeed{admitted: true, terminal: true}, [5]retirementMatrixReceiptTransition{absent, absent, absent, absent, absent}},
		{"durable-terminal-with-pending-result", retirementMatrixReceiptSeed{admitted: true, terminal: true, pending: true}, [5]retirementMatrixReceiptTransition{strict, strict, strict, strict, strict}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for i, column := range columns {
				t.Run(column.name, func(t *testing.T) {
					m := newRetirementMatrixReceiptFixture(t, row.seed)
					if column.expired {
						m.now = m.now.Add(uncreatedLimit + time.Minute)
					} else {
						m.now = m.now.Add(time.Second)
					}
					retired := column.retired || (row.seed.closed && column.listed)
					if retired {
						requireOK(t, m.admin.RetireEngine(m.ctx, engineA, true))
					}
					if column.listed {
						if _, ok := m.ports.jobs[m.job.Name]; !ok {
							m.ports.jobs[m.job.Name] = Job{UID: m.job.Name + "-listed"}
						}
						m.ports.afterList = func() { delete(m.ports.jobs, m.job.Name) }
					} else {
						delete(m.ports.jobs, m.job.Name)
					}
					transition := row.want[i]
					if transition == expiryReceipt {
						m.checkExpiredUnboundReceipts(row.seed)
						return
					}
					fresh := retirementMatrixAuthenticatedResult(m.job, "b8af54dc-d8c6-453f-bc41-54aa473831a2")
					if m.job.JobUID != "" && !row.seed.terminal {
						m.ports.replies[retirementMatrixReceiptLocation(m.job)] = retirementMatrixReceiptReply{result: fresh}
					}
					if row.seed.sealed {
						m.ports.builderImage = "builder:v2"
					}
					if row.seed.terminal && row.seed.pending {
						m.ports.replies[retirementMatrixReceiptLocation(m.job)] = retirementMatrixReceiptReply{err: retirementMatrixScanError}
					}
					before := m.snapshot()
					err := m.step()
					after := m.snapshot()
					var errorText, retireRepo string
					scans, adopts := 0, 1
					var reads []string
					var result *Result
					if row.seed.terminal || (row.seed.closed && !retired) {
						adopts = 0
					}
					switch transition {
					case post:
						m.checkExpiryPost(before, after)
					case refuse:
						errorText = "has no confirmed terminal evidence"
						if row.seed.closed {
							errorText = "recheck closed initialize-index Job " + m.job.Name
						}
					case absent:
						if row.seed.terminal {
							scans = 1
						}
					case disabled:
						retireRepo = testRepo
					case strict:
						reads = []string{testRepo}
						if row.seed.terminal {
							result = retirementMatrixReadbackResult(t, m.saved)
							if retired {
								retireRepo = testRepo
							}
						} else {
							scans, result = 1, fresh
						}
					case mismatch:
						result = &Result{Reason: m.job.JobMismatch.Error()}
					}
					retirementMatrixCheckError(t, err, errorText)
					m.checkPortReads(column.listed, adopts, scans, reads...)
					if adopts != 0 {
						m.checkManagerMiss()
					}
					if transition != post {
						want := retirementMatrixExpectedAfter(t, before, m.now, transition, result)
						if retireRepo != "" {
							want.retirements++
						}
						m.checkSnapshot(after, want)
						m.checkOtherPosts(retireRepo)
					}
				})
			}
		})
	}
}

func (m *retirementMatrixReceiptFixture) checkExpiredUnboundReceipts(seed retirementMatrixReceiptSeed) {
	m.t.Helper()
	before := m.snapshot()
	var queuedAt time.Time
	requireOK(m.t, m.db.QueryRow(m.ctx, `select created_at from codegraph_attempts where job_name = $1`, m.job.Name).Scan(&queuedAt))
	if before.request.JobUID != "" || len(before.request.JobManifest) == 0 || before.created != 0 || before.terminal || before.closed != 0 ||
		(before.intent != 0) != seed.intent || !m.now.After(queuedAt.Add(uncreatedLimit)) ||
		(seed.intent && !m.now.After(time.Unix(before.intent, 0).Add(uncreatedLimit))) {
		m.t.Fatalf("wanted an open, sealed, unbound attempt past both applicable create windows: intent expected=%t row=%+v queued=%v now=%v", seed.intent, before, queuedAt, m.now)
	}
	var matching retirementMatrixReceiptEvent
	for _, event := range retirementMatrixReceiptEvents() {
		if event.name == "both-strict-regional-outcomes-match" {
			matching = event
			continue
		}
		m.t.Logf("expired unbound initializer with %s", event.name)
		m.checkOpenReceipt(event, seed, false, retirementReceiptRefuse)
	}
	if matching.name == "" {
		m.t.Fatal("missing the matching strict receipt comparison")
	}
	m.rename(testRepo)
	m.t.Logf("expired unbound initializer with %s", matching.name)
	m.checkOpenReceipt(matching, seed, false, retirementReceiptSuccess)
}

func (m *retirementMatrixReceiptFixture) checkExpiryPost(before, after retirementMatrixReceiptSnapshot) {
	m.t.Helper()
	initializers := jobsOf(m.ports.fakePorts, KindInitializeIndex, engineA)
	if len(initializers) != 1 {
		m.t.Fatalf("want one initializer POST, got %+v", initializers)
	}
	post := initializers[0]
	wantRequest := before.request
	if len(wantRequest.JobManifest) == 0 {
		var manifest struct{ Name, Image string }
		requireOK(m.t, json.Unmarshal(post.JobManifest, &manifest))
		if manifest.Name != m.job.Name || manifest.Image != "builder:v1" || post.JobNormalizationVersion != JobNormalizationVersion {
			m.t.Fatalf("wrong first seal: %s, normalization version %d", post.JobManifest, post.JobNormalizationVersion)
		}
		wantRequest.JobManifest, wantRequest.JobNormalizationVersion = post.JobManifest, JobNormalizationVersion
	}
	m.checkSealedRequest(post, wantRequest)
	want := before
	want.request = wantRequest
	want.request.JobUID = m.job.Name + "-uid"
	want.created, want.intent = m.now.Unix(), m.now.Unix()
	m.checkSnapshot(after, want)
	for _, job := range m.ports.created {
		if job.Kind != KindInitializeIndex && job.Kind != KindList {
			m.t.Fatalf("an initializer retry also submitted %+v", job)
		}
	}
}

func retirementMatrixReadbackResult(t *testing.T, saved *Result) *Result {
	t.Helper()
	verified := retirementMatrixStoredResult(t, saved)
	verified.Buckets["us-west1"] = BucketResult{Result: "ok", Receipt: saved.Buckets["us-west1"].Receipt}
	verified.Buckets["us-central1"] = BucketResult{Result: "ok", Receipt: saved.Buckets["us-central1"].Receipt}
	return verified
}

type retirementMatrixReceiptEvent struct {
	name, scanError, west, central string
	foreign                        bool
}

func (e retirementMatrixReceiptEvent) stage(m *retirementMatrixReceiptFixture) *Result {
	m.t.Helper()
	request := m.job
	if e.foreign {
		request.Source.Repo = retirementMatrixOtherRepo
	}
	var reply retirementMatrixReceiptReply
	switch e.scanError {
	case "listing":
		reply.err = retirementMatrixScanError
	case "identity":
		reply.err = retirementMatrixRejectedReceipt
	case "source":
		reply.result = retirementMatrixAuthenticatedResult(request, "b8af54dc-d8c6-453f-bc41-54aa473831a2")
		reply.result.Outcome, reply.result.Reason = "source", "the initializer could not read the source"
		for _, region := range []string{"us-west1", "us-central1"} {
			reply.result.Buckets[region] = BucketResult{Result: "unresolved"}
		}
	case "":
		if e.west != "" || e.central != "" {
			reply.result = retirementMatrixAuthenticatedResult(request, "b8af54dc-d8c6-453f-bc41-54aa473831a2")
			for region, disposition := range map[string]string{"us-west1": e.west, "us-central1": e.central} {
				bucket := reply.result.Buckets[region]
				switch disposition {
				case "ok":
				case "unresolved":
					bucket = BucketResult{Result: "unresolved"}
				case "missing":
					bucket.Result, bucket.Reason, bucket.InitializerReportedOK = "unresolved", "strict index read reported missing", true
				default:
					m.t.Fatalf("unrecognized regional disposition %q", disposition)
				}
				reply.result.Buckets[region] = bucket
			}
		}
	default:
		m.t.Fatalf("unrecognized receipt observation %q", e.scanError)
	}
	m.ports.replies[retirementMatrixReceiptLocation(request)] = reply
	return reply.result
}

func (e retirementMatrixReceiptEvent) stageReadback(m *retirementMatrixReceiptFixture, degradeUnknown bool) string {
	m.t.Helper()
	west, central := retirementMatrixHealthyIndex(), retirementMatrixHealthyIndex()
	if e.west == "missing" || e.foreign {
		west = retirementMatrixMissingIndex()
	}
	if e.central == "missing" {
		central = retirementMatrixMissingIndex()
	} else if degradeUnknown {
		central = BucketState{}
	}
	m.setInventory(testRepo, west, central)
	if !central.Readable {
		return "us-central1: index unreadable"
	}
	if west.IndexMissing && central.IndexMissing {
		return "awaiting initializer index readback in [us-west1 us-central1]"
	}
	if west.IndexMissing {
		return "awaiting initializer index readback in [us-west1]"
	}
	if central.IndexMissing {
		return "awaiting initializer index readback in [us-central1]"
	}
	return ""
}

func retirementMatrixReceiptEvents() [10]retirementMatrixReceiptEvent {
	return [10]retirementMatrixReceiptEvent{
		{name: "proven-absence"},
		{name: "scan-error", scanError: "listing"},
		{name: "partial-or-invalid-read", scanError: "identity"},
		{name: "final-failure", scanError: "source"},
		{name: "one-reported-success-other-region-unknown", west: "ok", central: "unresolved"},
		{name: "both-report-success-only-west-strict-read-missing", west: "missing", central: "ok"},
		{name: "both-report-success-only-central-strict-read-missing", west: "ok", central: "missing"},
		{name: "both-report-success-both-strict-reads-missing", west: "missing", central: "missing"},
		{name: "both-strict-regional-outcomes-match", west: "ok", central: "ok"},
		{name: "both-strict-outcomes-for-another-path", west: "ok", central: "ok", foreign: true},
	}
}

func TestRetirementLifecycleReceipt(t *testing.T) {
	columns := retirementMatrixReceiptEvents()
	const (
		keep   = retirementReceiptKeep
		refuse = retirementReceiptRefuse
		strict = retirementReceiptSuccess
		save   = retirementReceiptSave
	)
	rows := [...]struct {
		name             string
		seed             retirementMatrixReceiptSeed
		retired, history bool
		want             [len(columns)]retirementMatrixReceiptTransition
	}{
		{"active-terminal-unproved", retirementMatrixReceiptSeed{admitted: true}, false, false, [10]retirementMatrixReceiptTransition{refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, strict, refuse}},
		{"retired-terminal-unproved", retirementMatrixReceiptSeed{admitted: true}, true, false, [10]retirementMatrixReceiptTransition{refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"terminal-durable-no-saved-result", retirementMatrixReceiptSeed{admitted: true, terminal: true}, false, false, [10]retirementMatrixReceiptTransition{retirementReceiptAbsent, keep, keep, retirementReceiptFailure, keep, save, save, save, strict, retirementReceiptStaleAbsent}},
		{"legacy-pending-and-active-no-mismatch", retirementMatrixReceiptSeed{admitted: true, pending: true}, false, false, [10]retirementMatrixReceiptTransition{refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, strict, refuse}},
		{"legacy-pending-and-retired-or-mismatch", retirementMatrixReceiptSeed{admitted: true, pending: true}, true, false, [10]retirementMatrixReceiptTransition{refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse, refuse}},
		{"terminal-durable-with-saved-pending", retirementMatrixReceiptSeed{admitted: true, terminal: true, pending: true}, false, false, [10]retirementMatrixReceiptTransition{strict, strict, keep, keep, keep, keep, keep, keep, strict, retirementReceiptStalePending}},
		{"historical-pending-after-rename", retirementMatrixReceiptSeed{admitted: true, terminal: true, pending: true}, true, true, [10]retirementMatrixReceiptTransition{keep, keep, keep, keep, keep, keep, keep, keep, strict, keep}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for i, column := range columns {
				t.Run(column.name, func(t *testing.T) {
					m := newRetirementMatrixReceiptFixture(t, row.seed)
					if row.history {
						m.checkHistoricalReceipt(column, row.want[i] == strict)
						return
					}
					m.checkOpenReceipt(column, row.seed, row.retired, row.want[i])
					if row.retired && row.seed.pending {
						seed := retirementMatrixReceiptSeed{admitted: true, mismatch: true, pending: true}
						newRetirementMatrixReceiptFixture(t, seed).checkOpenReceipt(column, seed, false, keep)
					}
				})
			}
		})
	}
}

func (m *retirementMatrixReceiptFixture) checkOpenReceipt(event retirementMatrixReceiptEvent, seed retirementMatrixReceiptSeed, retired bool, transition retirementMatrixReceiptTransition) {
	m.t.Helper()
	if event.foreign {
		m.rename(retirementMatrixOtherRepo)
	}
	if retired {
		requireOK(m.t, m.admin.RetireEngine(m.ctx, engineA, true))
	}
	if !seed.mismatch {
		delete(m.ports.jobs, m.job.Name)
	}
	m.now = m.now.Add(time.Second)
	clear(m.ports.replies)
	fresh := event.stage(m)
	var readbackError string
	if seed.terminal && seed.pending || transition == retirementReceiptSave {
		degradeUnknown := event.scanError == "identity" || event.scanError == "source" || event.central == "unresolved"
		readbackError = event.stageReadback(m, degradeUnknown)
	}
	before := m.snapshot()
	err := m.step()
	var errorText string
	var reads []string
	adopts, scans := 0, 0
	if !seed.terminal {
		adopts = 1
	}
	if seed.terminal && !seed.pending || !seed.terminal && !retired && !seed.mismatch {
		scans = 1
	}
	if scans == 1 {
		switch {
		case event.scanError == "listing":
			errorText = retirementMatrixScanError.Error()
		case event.scanError == "identity":
			errorText = retirementMatrixRejectedReceipt.Error()
		case event.central == "unresolved":
			errorText = "has unresolved us-central1 receipt evidence"
		}
	}
	if transition == retirementReceiptRefuse && errorText == "" {
		errorText = "has no confirmed terminal evidence"
	}
	if seed.terminal && seed.pending || transition == retirementReceiptSave {
		reads = []string{testRepo}
		if transition != retirementReceiptStalePending {
			errorText = readbackError
		}
	} else if transition == retirementReceiptSuccess {
		reads = []string{testRepo}
	}
	retirementMatrixCheckError(m.t, err, errorText)
	m.checkPortReads(seed.mismatch, adopts, scans, reads...)
	if seed.mismatch {
		observation := m.ports.adoptions[0]
		if observation.err != nil || observation.job != (Job{UID: m.job.JobUID}) {
			m.t.Fatalf("wanted exactly the original running Job at the mismatch guard, got %+v", observation)
		}
	} else if adopts == 1 {
		m.checkManagerMiss()
	}
	if transition == retirementReceiptSuccess && seed.terminal && seed.pending {
		fresh = retirementMatrixReadbackResult(m.t, m.saved)
	}
	m.checkSnapshot(m.snapshot(), retirementMatrixExpectedAfter(m.t, before, m.now, transition, fresh))
	m.checkOtherPosts("")
}

func (m *retirementMatrixReceiptFixture) checkHistoricalReceipt(event retirementMatrixReceiptEvent, restore bool) {
	m.t.Helper()
	delete(m.ports.jobs, m.job.Name)
	m.setInventory(testRepo, retirementMatrixHealthyIndex(), retirementMatrixMissingIndex())
	m.rename(retirementMatrixOtherRepo)
	m.now = m.now.Add(time.Second)
	before := m.snapshot()
	requireOK(m.t, m.step())
	m.checkPortReads(false, 0, 0, testRepo)
	want := retirementMatrixExpectedAfter(m.t, before, m.now, retirementReceiptStalePending, nil)
	m.checkSnapshot(m.snapshot(), want)
	m.checkOtherPosts("")

	requireOK(m.t, m.admin.RetireEngine(m.ctx, engineA, true))
	event.stage(m)
	errorText := event.stageReadback(m, !restore && event.west != "missing" && event.central != "missing" && !event.foreign)
	requireOK(m.t, m.step())
	m.checkPortReads(false, 0, 0)
	m.checkOtherPosts(retirementMatrixOtherRepo)
	want.retirements++
	m.checkSnapshot(m.snapshot(), want)

	m.rename(testRepo)
	err := m.step()
	if restore {
		requireOK(m.t, err)
		m.checkPortReads(false, 0, 0, testRepo, testRepo)
		m.checkOtherPosts(testRepo)
		want.retirements++
	} else {
		retirementMatrixCheckError(m.t, err, errorText)
		m.checkPortReads(false, 0, 0, testRepo)
		m.checkOtherPosts("")
	}
	m.checkSnapshot(m.snapshot(), want)
}

func TestRetirementKeepsLegacyPendingEvidenceAfterActiveMismatchRetry(t *testing.T) {
	m := newRetirementMatrixReceiptFixture(t, retirementMatrixReceiptSeed{admitted: true, mismatch: true, pending: true})
	delete(m.ports.jobs, m.job.Name)
	m.now = m.now.Add(time.Second)
	before := m.snapshot()
	requireOK(t, m.step())
	m.checkPortReads(false, 1, 0)
	m.checkManagerMiss()
	m.checkOtherPosts("")
	want := retirementMatrixExpectedAfter(t, before, m.now, retirementReceiptMismatch, nil)
	m.checkSnapshot(m.snapshot(), want)

	requireOK(t, m.admin.RetireEngine(m.ctx, engineA, true))
	retirementMatrixCheckError(t, m.step(), "recheck closed initialize-index Job "+m.job.Name)
	m.checkPortReads(false, 1, 0)
	m.checkManagerMiss()
	m.checkOtherPosts("")
	want.runState, want.runOutcome, want.runClosed = "superseded", "source or engine disabled", m.now.Unix()
	m.checkSnapshot(m.snapshot(), want)

	m.ports.jobs[m.job.Name] = Job{UID: m.job.JobUID, Finished: true}
	m.setInventory(testRepo, retirementMatrixHealthyIndex(), retirementMatrixMissingIndex())
	retirementMatrixCheckError(t, m.step(), "awaiting initializer index readback in [us-central1]")
	m.checkPortReads(true, 1, 0, testRepo)
	if got := m.ports.adoptions[0]; got.err != nil || got.job != (Job{UID: m.job.JobUID, Finished: true}) {
		t.Fatalf("reattachment did not observe the exact terminal Job: %+v", got)
	}
	m.checkOtherPosts("")
	want.terminal = true
	m.checkSnapshot(m.snapshot(), want)

	m.rename(retirementMatrixOtherRepo)
	requireOK(t, m.step())
	m.checkPortReads(true, 0, 0)
	m.checkOtherPosts(retirementMatrixOtherRepo)
	want.retirements++
	m.checkSnapshot(m.snapshot(), want)

	m.rename(testRepo)
	m.setInventory(testRepo, BucketState{}, retirementMatrixHealthyIndex())
	retirementMatrixCheckError(t, m.step(), "us-west1: index unreadable")
	m.checkPortReads(true, 0, 0, testRepo)
	m.checkOtherPosts("")
	m.checkSnapshot(m.snapshot(), want)

	m.setInventory(testRepo, retirementMatrixHealthyIndex(), retirementMatrixHealthyIndex())
	requireOK(t, m.step())
	m.checkPortReads(true, 0, 0, testRepo, testRepo)
	m.checkOtherPosts(testRepo)
	want.retirements++
	m.checkSnapshot(m.snapshot(), want)
}
