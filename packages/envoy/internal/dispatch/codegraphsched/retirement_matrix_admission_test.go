package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type retirementAdmissionPermit struct {
	request         JobRequest
	readbacks       int
	err             error
	intent, created *time.Time
}

type retirementAdmissionRead struct {
	chain Chain
	state [2]BucketState
}

type retirementAdmissionPorts struct {
	*fakePorts
	fixture      *fixture
	beforePermit func()
	permits      []retirementAdmissionPermit
	reads        []retirementAdmissionRead
}

func (p *retirementAdmissionPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	state, err := p.fakePorts.ReadState(ctx, chain)
	p.reads = append(p.reads, retirementAdmissionRead{chain: chain, state: state})
	return state, err
}

func (p *retirementAdmissionPorts) CreateJob(ctx context.Context, request JobRequest, permit func() error) (Job, error) {
	return p.fakePorts.CreateJob(ctx, request, func() error {
		observed := retirementAdmissionPermit{request: request, readbacks: len(p.reads)}
		if p.beforePermit != nil {
			p.beforePermit()
		}
		observed.err = permit()
		requireOK(p.fixture.t, p.fixture.db.QueryRow(ctx, `select job_create_started_at, job_created_at
			from codegraph_attempts where job_name = $1`, request.Name).Scan(&observed.intent, &observed.created))
		p.permits = append(p.permits, observed)
		return observed.err
	})
}

func retirementAdmissionChain(t *testing.T, f *fixture, test bool, repoID int64, hash string) chainState {
	t.Helper()
	chain, err := readChain(f.db.QueryRow(f.ctx, selectChains+` where c.test = $1 and c.repository_id = $2 and c.engine_hash = $3`, test, repoID, hash))
	requireOK(t, err)
	return chain
}

func queueRetirementAdmission(t *testing.T, f *fixture, scheduler *Scheduler, chain chainState) attemptRow {
	t.Helper()
	requireOK(t, writeTenant(f.ctx, f.db, chain.Source.Test, func(tx pgx.Tx) error {
		return scheduleRetirement(f.ctx, tx, chain, f.now, nil)
	}))
	attempts, err := scheduler.queuedAttempts(f.ctx, f.now)
	requireOK(t, err)
	var target attemptRow
	for _, attempt := range attempts {
		if attempt.request.Kind != KindRetire {
			continue
		}
		if target.runID != "" || attempt.request.ChainID != chain.ID || attempt.request.Source != chain.Source {
			t.Fatalf("unexpected queued retirement for %s: %+v", chain.ID, attempt.request)
		}
		target = attempt
	}
	if target.runID == "" {
		t.Fatalf("production queue did not prepare a retirement for %s at %s", chain.ID, chain.Source.Repo)
	}
	return target
}

func seedRetirementAdmissionWriter(t *testing.T, f *fixture, chain chainState, kind JobKind, outcome string, at time.Time) string {
	t.Helper()
	var name string
	requireOK(t, writeTenant(f.ctx, f.db, chain.Source.Test, func(tx pgx.Tx) error {
		request := chain.request(kind)
		key := "initialize-index:" + chain.ID
		if kind == KindFull || kind == KindUpdate {
			key = "build:" + chain.ID
			request.Target = commitA
			request.RunSequence = 1
		}
		if kind == KindUpdate {
			request.Predecessor = "ecdf402d-fc84-498b-afc2-9b74c3c4c6fa"
			request.RunSequence = 2
		}
		run, err := insertRun(f.ctx, tx, request, key, at)
		if err != nil {
			return err
		}
		attempt, err := insertAttempt(f.ctx, tx, run, 1, "", at)
		if err != nil {
			return err
		}
		request = attempt.request
		name = request.Name
		request.JobManifest, err = f.ports.RenderJob(request)
		if err != nil {
			return err
		}
		request.JobNormalizationVersion = JobNormalizationVersion
		request.JobUID = name + "-uid"
		var finished *time.Time
		if outcome != "" {
			finishedAt := at.Add(time.Second)
			finished = &finishedAt
			if err := endRun(f.ctx, tx, run.id, "superseded", outcome, finishedAt); err != nil {
				return err
			}
		}
		var result *Result
		pending := outcome == initializerReadbackPending
		if pending {
			result = regionalSuccess()
			result.Buckets["us-central1"] = BucketResult{Result: "unresolved", InitializerReportedOK: true}
		}
		updated, err := tx.Exec(f.ctx, `update codegraph_attempts
			set request = $2::jsonb || case when $7 then '{"InitializerTerminalVerified": true}'::jsonb else '{}'::jsonb end,
			    job_create_started_at = $3, job_created_at = $3, finished_at = $4, outcome = $5, result = $6
			where job_name = $1`, name, request, at, finished, outcome, result, pending)
		if err == nil && updated.RowsAffected() != 1 {
			return fmt.Errorf("expected one seeded writer attempt for %s, updated %d", name, updated.RowsAffected())
		}
		return err
	}))
	return name
}

func retirementAdmissionWriterEvidence(t *testing.T, f *fixture, name string) string {
	t.Helper()
	var evidence string
	requireOK(t, f.db.QueryRow(f.ctx, `select jsonb_build_array(to_jsonb(r), to_jsonb(a))::text
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1`, name).Scan(&evidence))
	return evidence
}

func submitRetirementAdmission(t *testing.T, f *fixture, scheduler *Scheduler, ports *retirementAdmissionPorts, attempt attemptRow) error {
	t.Helper()
	leases, ok := f.db.(duty.Leases)
	if !ok {
		t.Fatal("scheduler fixture does not provide real PostgreSQL sessions")
	}
	ports.permits = nil
	ports.reads = nil
	var submitErr error
	if !duty.ExclusiveWatched(f.ctx, nil, leases, f.db, "retirement-admission-matrix", f.now, 0,
		func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
			submitErr = scheduler.submit(ctx, attempt, f.now, func() error { return checkOwner(ctx) })
			return f.now
		}) {
		t.Fatal("the watched lease did not complete the submission")
	}
	return submitErr
}

func assertRetirementAdmissionRead(t *testing.T, ports *retirementAdmissionPorts, request JobRequest, centralMissing bool) {
	t.Helper()
	if len(ports.reads) != 1 {
		t.Fatalf("readback calls = %d, want one two-region inventory read", len(ports.reads))
	}
	read := ports.reads[0]
	if read.chain.ID != request.ChainID || read.chain.Source != request.Source || read.chain.Engine.Hash != engineA ||
		!read.state[0].Readable || read.state[0].IndexMissing || !read.state[1].Readable || read.state[1].IndexMissing != centralMissing {
		t.Fatalf("readback for %s at %s, West readable/present and Central missing=%t: %+v", request.ChainID, request.Source.Repo, centralMissing, read)
	}
}

func assertRetirementAdmissionAttempt(t *testing.T, f *fixture, want JobRequest, created bool) {
	t.Helper()
	var request JobRequest
	var intent, admitted, closed *time.Time
	var state, key string
	requireOK(t, f.db.QueryRow(f.ctx, `select a.request, a.job_create_started_at, a.job_created_at, a.finished_at, r.state, r.work_key
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and r.run_id = $2 and r.test = $3 and r.chain_id = $4 and r.kind = 'retire'`,
		want.Name, want.RunID, want.Test, want.ChainID).Scan(&request, &intent, &admitted, &closed, &state, &key))
	wantKey := fmt.Sprintf("retire:%s:%d:%s", want.ChainID, want.Source.RepositoryID, want.Source.Repo)
	if request.Source != want.Source || request.Engine.Hash != engineA || request.Test != want.Test || len(request.JobManifest) == 0 ||
		state != "open" || closed != nil || key != wantKey {
		t.Fatalf("attempt %s lost its queued storage or seal: request=%+v state=%q finished=%v key=%q", want.Name, request, state, closed, key)
	}
	if created {
		if intent == nil || !intent.Equal(f.now) || admitted == nil || !admitted.Equal(f.now) || request.JobUID != want.Name+"-uid" {
			t.Fatalf("attempt %s did not record intent and exact Job admission: intent=%v created=%v UID=%q", want.Name, intent, admitted, request.JobUID)
		}
	} else if intent != nil || admitted != nil || request.JobUID != "" {
		t.Fatalf("attempt %s recorded a refused submission: intent=%v created=%v UID=%q", want.Name, intent, admitted, request.JobUID)
	}
}

func assertRetirementAdmissionStorage(t *testing.T, f *fixture, chainID string, want Source) {
	t.Helper()
	var repo, hash string
	var repoID int64
	var state EngineState
	var retiredAt *time.Time
	var retiredRun *string
	requireOK(t, f.db.QueryRow(f.ctx, `select s.repo, c.repository_id, c.engine_hash, e.state, c.retired_at, c.retirement_run_id::text
		from codegraph_chains c join codegraph_sources s using (test, repository_id)
		join codegraph_engines e on (e.test, e.hash) = (c.test, c.engine_hash)
		where c.test = $1 and c.chain_id = $2`, want.Test, chainID).Scan(&repo, &repoID, &hash, &state, &retiredAt, &retiredRun))
	if repo != want.Repo || repoID != want.RepositoryID || hash != engineA || state != Retired || retiredAt != nil || retiredRun != nil {
		t.Fatalf("current storage = %s/%d engine=%s state=%q retiredAt=%v retiredRun=%v, want %s/%d awaiting retirement",
			repo, repoID, hash, state, retiredAt, retiredRun, want.Repo, want.RepositoryID)
	}
}

func assertRetirementAdmissionPermit(t *testing.T, f *fixture, ports *retirementAdmissionPorts, request JobRequest, wantCreates, wantReads int, refusal string, submitErr error) {
	t.Helper()
	if len(ports.permits) != 1 {
		t.Fatalf("writer callback calls = %d, want 1 after successful preflight, submission error = %v", len(ports.permits), submitErr)
	}
	permit := ports.permits[0]
	if permit.request.Name != request.Name || permit.request.RunID != request.RunID || permit.request.ChainID != request.ChainID ||
		permit.request.Kind != KindRetire || permit.request.Test != request.Test || permit.request.Source != request.Source ||
		permit.request.Engine.Hash != engineA || permit.readbacks != wantReads || permit.created != nil {
		t.Fatalf("writer callback had the wrong prepared request or preflight: request=%+v readbacks=%d created=%v", permit.request, permit.readbacks, permit.created)
	}
	switch refusal {
	case "":
		requireOK(t, permit.err)
		requireOK(t, submitErr)
	case "deferred":
		if !errors.Is(permit.err, errWriterDeferred) || submitErr != nil {
			t.Fatalf("want locked deferral, permit error = %v, submission error = %v", permit.err, submitErr)
		}
	default:
		if permit.err == nil || !strings.Contains(permit.err.Error(), refusal) || !errors.Is(submitErr, permit.err) {
			t.Fatalf("want locked refusal containing %q, permit error = %v, submission error = %v", refusal, permit.err, submitErr)
		}
	}
	if (permit.intent != nil) != (wantCreates == 1) || permit.intent != nil && !permit.intent.Equal(f.now) {
		t.Fatalf("before the manager POST, committed intent = %v for %d expected creates", permit.intent, wantCreates)
	}
	jobs := jobsOf(f.ports, KindRetire, "")
	if len(jobs) != wantCreates {
		t.Fatalf("retirement Creates = %d, want %d, permit error = %v", len(jobs), wantCreates, permit.err)
	}
	if wantCreates == 1 {
		job := jobs[0]
		if job.Source != request.Source || job.Test != request.Test || job.Engine.Hash != engineA ||
			job.ChainID != request.ChainID || job.RunID != request.RunID || job.Name != request.Name {
			t.Fatalf("manager got the wrong retirement: %+v", job)
		}
	}
	assertRetirementAdmissionAttempt(t, f, request, wantCreates == 1)
}

func TestRetirementLifecycleAdmission(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" && os.Getenv(os.Getenv(storetest.DatabaseURLFromEnv)) == "" {
		t.Fatal("this admission matrix requires the Dispatch PostgreSQL test database")
	}
	const (
		closedUnknown   = "UNKNOWN: a closed writer lacks terminal evidence"
		missingReadback = "UNKNOWN: retirement requires current initializer index readback"
	)
	cases := []struct {
		name            string
		kind            JobKind
		scope           string
		outcome         string
		earlierReadback bool
		rename          bool
		wantCreates     int
		refusal         string
	}{
		{name: "same-engine-full-build-on-another-chain", kind: KindFull, scope: "other-chain", refusal: "deferred"},
		{name: "same-engine-update-on-another-chain", kind: KindUpdate, scope: "other-chain", refusal: "deferred"},
		{name: "initializer-on-the-target-chain", kind: KindInitializeIndex, refusal: "deferred"},
		{name: "historical-initializer-closure-still-unknown-on-target", kind: KindInitializeIndex, outcome: "no result", refusal: closedUnknown},
		{name: "pending-readback-introduced-for-current-address", kind: KindInitializeIndex, outcome: initializerReadbackPending, refusal: missingReadback},
		{name: "additional-pending-readback-introduced-after-successful-preflight-of-earlier-pending-rows", kind: KindInitializeIndex, outcome: initializerReadbackPending, earlierReadback: true, refusal: missingReadback},
		{name: "initializer-on-a-different-chain", kind: KindInitializeIndex, scope: "other-chain", wantCreates: 1},
		{name: "full-or-update-on-a-different-engine", kind: KindFull, scope: "other-engine", wantCreates: 1},
		{name: "work-belongs-to-the-other-tenant", kind: KindFull, scope: "other-tenant", wantCreates: 1},
		{name: "storage-renamed-after-successful-preflight", rename: true, refusal: "deferred"},
		{name: "no-same-scope-writer-and-readback-verified", earlierReadback: true, wantCreates: 1},
	}
	if len(cases) != 11 {
		t.Fatalf("admission conditions = %d, want 11", len(cases))
	}
	seen := make(map[string]bool, len(cases))
	for _, tc := range cases {
		if tc.name == "" || seen[tc.name] {
			t.Fatalf("blank or duplicate admission condition %q", tc.name)
		}
		seen[tc.name] = true
		for _, tenant := range []struct {
			name string
			test bool
		}{{"test-tenant", true}, {"production-tenant", false}} {
			t.Run(tc.name+"/"+tenant.name, func(t *testing.T) {
				f := setup(t)
				f.add(tenant.test, engineA)
				source := Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Enabled: true, Test: tenant.test}
				target := retirementAdmissionChain(t, f, tenant.test, source.RepositoryID, engineA)
				competitor := target
				switch tc.scope {
				case "other-chain":
					requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "github.com/example/other", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main", Test: tenant.test}))
					competitor = retirementAdmissionChain(t, f, tenant.test, anotherTestRepositoryID, engineA)
				case "other-engine":
					requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, tenant.test)))
					competitor = retirementAdmissionChain(t, f, tenant.test, source.RepositoryID, engineB)
				case "other-tenant":
					f.add(!tenant.test, engineA)
					competitor = retirementAdmissionChain(t, f, !tenant.test, source.RepositoryID, engineA)
				case "":
				default:
					t.Fatalf("unknown admission writer scope %q", tc.scope)
				}
				requireOK(t, f.admin.RetireEngine(f.ctx, engineA, tenant.test))
				target = retirementAdmissionChain(t, f, tenant.test, source.RepositoryID, engineA)
				if target.Source != source {
					t.Fatalf("target source = %+v, want %+v", target.Source, source)
				}
				ports := &retirementAdmissionPorts{fakePorts: f.ports, fixture: f}
				scheduler := New(f.db, ports, f.clock)
				attempt := queueRetirementAdmission(t, f, scheduler, target)
				evidence := map[string]string{}
				wantReads := 0
				if tc.earlierReadback {
					name := seedRetirementAdmissionWriter(t, f, target, KindInitializeIndex, initializerReadbackPending, f.now.Add(-2*time.Minute))
					evidence[name] = retirementAdmissionWriterEvidence(t, f, name)
					wantReads = 1
				}
				current := source
				ports.beforePermit = func() {
					if tc.kind != "" {
						name := seedRetirementAdmissionWriter(t, f, competitor, tc.kind, tc.outcome, f.now.Add(-time.Minute))
						evidence[name] = retirementAdmissionWriterEvidence(t, f, name)
					}
					if tc.rename {
						current.Repo = "github.com/example/renamed"
						requireOK(t, f.admin.AddSource(f.ctx, current))
					}
				}
				err := submitRetirementAdmission(t, f, scheduler, ports, attempt)
				assertRetirementAdmissionPermit(t, f, ports, attempt.request, tc.wantCreates, wantReads, tc.refusal, err)
				if tc.earlierReadback {
					assertRetirementAdmissionRead(t, ports, attempt.request, false)
				}
				assertRetirementAdmissionStorage(t, f, target.ID, current)
				ports.beforePermit = nil

				if tc.outcome == initializerReadbackPending {
					attempt.request = f.storedRequest(attempt.request.Name)
					f.ports.indexMissing[1] = true
					err := submitRetirementAdmission(t, f, scheduler, ports, attempt)
					if err == nil || !strings.Contains(err.Error(), "awaiting initializer index readback") ||
						len(ports.permits) != 0 || len(jobsOf(f.ports, KindRetire, "")) != 0 {
						t.Fatalf("missing Central index allowed submission: callbacks=%d Creates=%d error=%v", len(ports.permits), len(jobsOf(f.ports, KindRetire, "")), err)
					}
					assertRetirementAdmissionRead(t, ports, attempt.request, true)
					assertRetirementAdmissionAttempt(t, f, attempt.request, false)
					f.ports.indexMissing[1] = false
					err = submitRetirementAdmission(t, f, scheduler, ports, attempt)
					assertRetirementAdmissionPermit(t, f, ports, attempt.request, 1, 1, "", err)
					assertRetirementAdmissionRead(t, ports, attempt.request, false)
					assertRetirementAdmissionStorage(t, f, target.ID, source)
				}
				if tc.rename {
					renamed := retirementAdmissionChain(t, f, tenant.test, source.RepositoryID, engineA)
					next := queueRetirementAdmission(t, f, scheduler, renamed)
					if next.runID == attempt.runID || next.request.ChainID != target.ID || next.request.Source != current {
						t.Fatalf("renamed storage did not get its own retirement on the original chain: %+v", next.request)
					}
					err := submitRetirementAdmission(t, f, scheduler, ports, next)
					assertRetirementAdmissionPermit(t, f, ports, next.request, 1, 0, "", err)
					assertRetirementAdmissionAttempt(t, f, attempt.request, false)
					assertRetirementAdmissionStorage(t, f, target.ID, current)
				}
				for name, before := range evidence {
					if after := retirementAdmissionWriterEvidence(t, f, name); after != before {
						t.Fatalf("retirement changed writer evidence for %s: before=%s after=%s", name, before, after)
					}
				}
			})
		}
	}
}
