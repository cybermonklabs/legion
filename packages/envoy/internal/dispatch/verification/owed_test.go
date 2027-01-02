package verification

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The owed-mark tests write the inputs of a decision by hand, as their writers do, and read which
// issues the write marks owed. Each case names its own repository, so the pull requests of another
// case mark nothing in it.
const (
	owedHeadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	owedHeadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	owedHeadC = "cccccccccccccccccccccccccccccccccccccccc"
	owedAt    = "2027-01-02 06:00:00+00"
)

type owedRig struct {
	db *store.Store
}

// newOwedRig opens a database with the issues OWE-1 to OWE-4 of the project OWE.
func newOwedRig(t *testing.T) *owedRig {
	t.Helper()
	r := &owedRig{db: storetest.Open(t)}
	r.exec(t, `insert into projects (key, name, default_assignee) values ('OWE', 'Owe', 'alice')`)
	r.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
		select key, 'OWE', number, key, 'todo', '{"kind":"system","id":"test"}', key
		from (values ('OWE-1', 1), ('OWE-2', 2), ('OWE-3', 3), ('OWE-4', 4)) given(key, number)`)
	return r
}

var owedCaseName = regexp.MustCompile(`[^a-z0-9]+`)

// forCase gives the words of sql with {repo} the case's own repository, {branch} a name of the
// case's own, and {a}, {b}, {c} and {at} two heads, a third and an event time.
func forCase(t *testing.T, sql string) string {
	slug := strings.Trim(owedCaseName.ReplaceAllString(strings.ToLower(t.Name()), "-"), "-")
	slug = slug[max(0, len(slug)-60):]
	return strings.NewReplacer("{repo}", "acme/"+slug, "{branch}", slug, "{a}", owedHeadA, "{b}", owedHeadB,
		"{c}", owedHeadC, "{at}", owedAt).Replace(sql)
}

func (r *owedRig) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := r.db.Pool.Exec(t.Context(), forCase(t, sql)); err != nil {
		t.Fatalf("%s: %v", strings.Join(strings.Fields(forCase(t, sql)), " "), err)
	}
}

// owedBy clears every mark, runs write and answers the issues that it marked, each once, in order.
func (r *owedRig) owedBy(t *testing.T, write string) []string {
	t.Helper()
	r.exec(t, `delete from verification_owed`)
	r.exec(t, write)
	rows, err := r.db.Pool.Query(t.Context(), `select distinct issue_key from verification_owed order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func TestOverlappingInputTransactionsBothMarkTheIssue(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	ctx := t.Context()
	r.exec(t, `select verification_owe('OWE-1')`)
	before := markOn(t, r.db.Pool, "OWE-1")
	first, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	second, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(ctx)
	if _, err := second.Exec(ctx, `set local lock_timeout = '500ms'`); err != nil {
		t.Fatal(err)
	}
	inputWrite(t, first, "OWE-1", "first")
	inputWrite(t, second, "OWE-1", "second")
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("commit the second input while the first remains open: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := markOn(t, r.db.Pool, "OWE-1"); got.rows != 1 || got.gen != before.gen+2 {
		t.Fatalf("both input commits left %+v, want one mark at generation %d", got, before.gen+2)
	}
}

func TestSharedHeadInputsCommitWithoutDeadlock(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r.exec(t, owedOpenPull)
	r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ('{repo}', 11, '{a}', 'feature/eleven', 'main', 'open', 'OWE-2')`)
	r.exec(t, `create function test_gate_owed() returns trigger language plpgsql as $$
		begin
			if current_setting('verification_test.gate_issue', true) = new.issue_key then
				perform pg_advisory_xact_lock_shared(1801, 1802);
			end if;
			return new;
		end $$`)
	r.exec(t, `create trigger test_gate_owed before insert on verification_owed
		for each row execute function test_gate_owed()`)
	gate, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(1801, 1802)`); err != nil {
		t.Fatal(err)
	}
	type gatedWrite struct {
		number int
		waitOn string
	}
	results := make(chan error, 2)
	for _, write := range []gatedWrite{{10, "OWE-2"}, {11, "OWE-1"}} {
		go func() {
			err := pgx.BeginFunc(ctx, r.db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select set_config('verification_test.gate_issue', $1, true)`, write.waitOn); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, forCase(t, `update pull_request_heads set base_ref = 'release'
					where repo = '{repo}' and number = $1`), write.number)
				return err
			})
			results <- err
		}()
	}
	for {
		var waiting int
		if err := gate.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and classid = 1801 and objid = 1802 and not granted`).Scan(&waiting); err != nil {
			t.Fatalf("wait for both issue writes at the advisory lock: %v", err)
		}
		if waiting == 2 {
			break
		}
		select {
		case err := <-results:
			t.Fatalf("a write ended before both reached the advisory lock: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Errorf("commit an input at the shared head: %v", err)
		}
	}
}

func TestDeferredMarkFlushMovesEachIssueOncePerTransaction(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.exec(t, `select verification_owe('OWE-1')`)
	before := markOn(t, r.db.Pool, "OWE-1")
	r.exec(t, `create function test_mark_another_issue() returns trigger language plpgsql as $$
		begin
			perform verification_owe(case new.issue_key when 'OWE-1' then 'OWE-2' else 'OWE-1' end);
			return null;
		end $$`)
	r.exec(t, `create trigger test_mark_another_issue after insert or update on verification_owed
		for each row execute function test_mark_another_issue()`)
	r.exec(t, `begin;
		select verification_owe('OWE-1'), verification_owe('OWE-1');
		commit`)
	if got := markOn(t, r.db.Pool, "OWE-1"); got.gen != before.gen+1 {
		t.Fatalf("duplicate and deferred marks moved OWE-1 from generation %d to %d, want one advance", before.gen, got.gen)
	}
	if got := markOn(t, r.db.Pool, "OWE-2"); got.rows != 1 {
		t.Fatalf("the deferred mark of OWE-2 was lost: %+v", got)
	}
}

func TestUnchangedSHAHeadChangesMarkTheAffectedIssues(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	linked := []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			values ('{repo}', 11, '{a}', 'feature/eleven', 'main', 'open')`,
		`insert into issue_external_links (issue_key, url, kind)
			values ('OWE-3', 'https://github.com/{repo}/pull/11', 'pull_request')`,
	}
	r.run(t, []owedCase{
		{name: "head branch", given: []string{owedOpenPull},
			write: `update pull_request_heads set head_ref = 'legion/OWE-1' where repo = '{repo}' and number = 10`,
			want:  []string{"OWE-1"}},
		{name: "link ownership removed", given: linked,
			write: `update pull_request_heads set read_via = 'example/other' where repo = '{repo}' and number = 11`,
			want:  []string{"OWE-3"}},
		{name: "link ownership restored", given: append(slices.Clone(linked),
			`update pull_request_heads set read_via = 'example/other' where repo = '{repo}' and number = 11`),
			write: `update pull_request_heads set read_via = null where repo = '{repo}' and number = 11`,
			want:  []string{"OWE-3"}},
		{name: "stacked base closes", given: []string{owedOpenPull, owedStackedPull},
			write: `update pull_request_heads set state = 'closed' where repo = '{repo}' and number = 10`,
			want:  []string{"OWE-1", "OWE-2"}},
	})
}

func (r *owedRig) inRepo(t *testing.T, number int) bool {
	t.Helper()
	var in bool
	if err := r.db.Pool.QueryRow(t.Context(), forCase(t, `select pull_request_head_in_repo('{repo}', $1)`), number).Scan(&in); err != nil {
		t.Fatal(err)
	}
	return in
}

// An owedCase is one input write: the rows that stand before it, a check of them, the write, and
// the issues it marks.
type owedCase struct {
	name   string
	given  []string
	before func(t *testing.T, r *owedRig)
	write  string
	want   []string
}

func (r *owedRig) run(t *testing.T, cases []owedCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, given := range c.given {
				r.exec(t, given)
			}
			if c.before != nil {
				c.before(t, r)
			}
			if got := r.owedBy(t, c.write); !slices.Equal(got, c.want) {
				t.Fatalf("the write marks %q owed, want %q", got, c.want)
			}
		})
	}
}

// owedProofStands fails the case unless the stored repository proof of pull request 10's head
// (workflowstore's task-pull rule, as the trigger functions read it) is positive.
func owedProofStands(t *testing.T, r *owedRig) {
	t.Helper()
	var proof *bool
	if err := r.db.Pool.QueryRow(t.Context(), forCase(t, `select verification_repository_proof(h.repo, h.head_sha, h.event_at,
			h.checked_at, h.verified_head_repository, h.verified_repository_head_sha, h.verified_repository_event_at,
			verification_proof_claim(h.repo, h.number, h.head_sha, h.event_at),
			verification_proof_cross(h.repo, h.number, h.head_sha, h.event_at, null, null, null, null, null))
		from pull_request_heads h where h.repo = '{repo}' and h.number = 10`)).Scan(&proof); err != nil {
		t.Fatal(err)
	}
	if proof == nil || !*proof {
		t.Fatalf("before the push the base head's stored proof reads %v, want true", proof)
	}
}

const (
	owedOpenPull = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ('{repo}', 10, '{a}', 'feature/ten', 'main', 'open', 'OWE-1')`
	owedStackedPull = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ('{repo}', 12, '{c}', 'feature/twelve', 'feature/ten', 'open', 'OWE-2')`
	owedWindowRepository = `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('{repo}', 'main', '{c}', '{}', now())`
	owedLaunch = `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ('OWE-1', md5('{repo}')::uuid, 1, '{branch}', 'implementer', 0, 1, 'session-1', gen_random_uuid())`
)

func owedNode(kind string) string {
	return `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('` + kind + `', '{repo}/` + kind + `', '` + kind + `', 'public', 'active',
			'{"issue": "OWE-1", "verdict": "fail"}', now(), '{"kind":"system","id":"test"}', 0)`
}

// TestAnInputWriteMarksTheIssueOwed writes each input that a decision reads, and reads the issue
// marked owed in the write's transaction. A title-only update of a head row marks nothing.
func TestAnInputWriteMarksTheIssueOwed(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "a check state is inserted",
			write: `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
				values ('OWE-1', '{repo}', '{a}', 'k1', gen_random_uuid(), 1, 'yes', 1)`,
			want: []string{"OWE-1"}},
		{name: "a set of check states is updated",
			given: []string{`insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('OWE-1', '{repo}', '{a}', 1)`},
			write: `update check_state_sets set checks = array['k1'], event_seq = 2 where repo = '{repo}'`,
			want:  []string{"OWE-1"}},
		{name: "a step node", write: owedNode("step"), want: []string{"OWE-1"}},
		{name: "an attestation node", write: owedNode("attestation"), want: []string{"OWE-1"}},
		{name: "a pull request attestation node", write: owedNode("pull_request_attestation"), want: []string{"OWE-1"}},
		{name: "an attestation run node written alone",
			given: []string{owedNode("attestation"), owedNode("attestation_run")},
			write: `update workflow_nodes set attributes = attributes || '{"verdict": "pass"}'
				where kind = 'attestation_run' and id = '{repo}/attestation_run'`,
			want: []string{"OWE-1"}},
		{name: "a plan node", write: owedNode("plan"), want: []string{"OWE-1"}},
		{name: "a design-gate publication",
			given: []string{`delete from design_gate_publications where issue = 'OWE-1'`},
			write: `insert into design_gate_publications (issue, published_at) values ('OWE-1', now())`,
			want:  []string{"OWE-1"}},
		{name: "a head change", given: []string{owedOpenPull},
			write: `update pull_request_heads set head_sha = '{b}' where repo = '{repo}' and number = 10`,
			want:  []string{"OWE-1"}},
		{name: "a base_ref change", given: []string{owedOpenPull},
			write: `update pull_request_heads set base_ref = 'release' where repo = '{repo}' and number = 10`,
			want:  []string{"OWE-1"}},
		{name: "a base_sha change of the repository", given: []string{owedOpenPull, owedWindowRepository},
			write: `update merge_window_repositories set base_sha = '{b}' where repo = '{repo}'`,
			want:  []string{"OWE-1"}},
		{name: "a default_branch change of the repository", given: []string{owedOpenPull, owedWindowRepository},
			write: `update merge_window_repositories set default_branch = 'trunk' where repo = '{repo}'`,
			want:  []string{"OWE-1"}},
		{name: "an issue link to a pull request's own URL",
			given: []string{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
				values ('{repo}', 11, '{a}', 'feature/eleven', 'main', 'open')`},
			write: `insert into issue_external_links (issue_key, url, kind) values ('OWE-2', 'https://github.com/{repo}/pull/11', 'pull_request')`,
			want:  []string{"OWE-2"}},
		{name: "an import link from another repository's issue",
			write: `insert into issue_external_links (issue_key, url, kind) values ('OWE-3', 'https://github.com/{repo}-elsewhere/issues/7', 'import')`,
			want:  []string{"OWE-3"}},
		{name: "a new head of a base branch that a stacked open pull request names", given: []string{owedOpenPull, owedStackedPull},
			write: `update pull_request_heads set head_sha = '{b}' where repo = '{repo}' and number = 10`,
			want:  []string{"OWE-1", "OWE-2"}},
		{name: "a test report's event",
			write: `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('OWE-4', 1, 'test_report.recorded', '{"kind":"system","id":"test"}', '{}', false)`,
			want: []string{"OWE-4"}},
		{name: "a task run's launch", write: owedLaunch, want: []string{"OWE-1"}},
		{name: "a task run's report", given: []string{owedLaunch},
			write: `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
				values ('OWE-1', md5('{repo}')::uuid, 1, 'done', 'pass', '{a}', '{}')`,
			want: []string{"OWE-1"}},
		{name: "a task slot", write: `insert into workflow_task_slots (issue_key, task_key, task_id) values ('OWE-1', '{branch}', 't-{branch}')`,
			want: []string{"OWE-1"}},
		{name: "a task's pull request binding",
			write: `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('{repo}', 10, 'OWE-1', '{branch}')`,
			want:  []string{"OWE-1"}},
		{name: "a title-only update of a head row", given: []string{owedOpenPull},
			write: `update pull_request_heads set title = 'A new title' where repo = '{repo}' and number = 10`},
	})
}

const (
	owedPullAtEvent = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at)
		values ('{repo}', 10, '{a}', 'feature/x', 'main', 'open', 'OWE-1', '{at}')`
	owedForkFacts = `insert into pull_request_window_facts (repo, number, head_sha, cross_repository, event_at)
		values ('{repo}', 10, '{a}', true, '{at}')`
	owedClaimInRepo = `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		values ('{repo}', 10, '{a}', '{at}', 'OWE-1', true)`
)

// TestASameHeadChangeOfTheForkFactMarksTheIssue: a claim's head_in_repo set, changed or removed, or
// the window's cross_repository changed, each at an unchanged head, marks the pull request's issue
// where pull_request_head_in_repo answers otherwise; a write that leaves the answer marks nothing.
func TestASameHeadChangeOfTheForkFactMarksTheIssue(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	t.Run("claim", func(t *testing.T) {
		r.run(t, []owedCase{
			{name: "set", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts},
				write: owedClaimInRepo, want: []string{"OWE-1"}},
			{name: "changed", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts, owedClaimInRepo},
				write: `update merge_bot_pull_request_claims set head_in_repo = false where repo = '{repo}'`, want: []string{"OWE-1"}},
			{name: "removed", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts, owedClaimInRepo},
				write: `delete from merge_bot_pull_request_claims where repo = '{repo}'`, want: []string{"OWE-1"}},
		})
	})
	t.Run("window", func(t *testing.T) {
		r.run(t, []owedCase{
			{name: "changed", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts},
				write: `update pull_request_window_facts set cross_repository = false where repo = '{repo}'`, want: []string{"OWE-1"}},
			{name: "read first", given: []string{owedPullAtEvent, owedWindowRepository},
				write: owedForkFacts, want: []string{"OWE-1"}},
		})
	})
	t.Run("no change", func(t *testing.T) {
		r.run(t, []owedCase{
			{name: "a claim write that keeps head_in_repo", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts, owedClaimInRepo},
				write: `update merge_bot_pull_request_claims set updated_at = updated_at + interval '1 minute', body_issue_key = 'OWE-2' where repo = '{repo}'`},
			{name: "a claim that agrees with the window",
				given: []string{owedPullAtEvent, owedWindowRepository, `insert into pull_request_window_facts (repo, number, head_sha, cross_repository, event_at)
					values ('{repo}', 10, '{a}', false, '{at}')`},
				write: owedClaimInRepo},
			{name: "a window change under a claim", given: []string{owedPullAtEvent, owedWindowRepository, owedForkFacts, owedClaimInRepo},
				write: `update pull_request_window_facts set cross_repository = false where repo = '{repo}'`},
			{name: "a window change without the window's repository row", given: []string{owedPullAtEvent, owedForkFacts},
				write: `update pull_request_window_facts set cross_repository = false where repo = '{repo}'`},
		})
	})
}

const (
	owedBasePull = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('{repo}', 10, '{a}', 'feature/base', 'main', 'open', 'OWE-1', '{at}', '{at}')`
	owedTopPull = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('{repo}', 12, '{c}', 'feature/top', 'feature/base', 'open', 'OWE-2', '{at}', '{at}')`
	owedBaseTip = `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
		values ('{repo}', 'feature/base', '{a}', now())`
)

// TestAStackedBaseProofMarksTheStackedPullRequest: the repository proof of a stacked base's head
// (workflowstore's task-pull rule) arriving marks the stacked pull request's issue where
// pull_request_head_in_repo stays true, and a push that moves or deletes the base branch's tip marks
// it while the stored proof stays positive.
func TestAStackedBaseProofMarksTheStackedPullRequest(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	t.Run("a claim's head_in_repo for the base's head", func(t *testing.T) {
		r.exec(t, owedBasePull)
		r.exec(t, owedTopPull)
		if !r.inRepo(t, 10) {
			t.Fatal("before the claim pull_request_head_in_repo answers false for the base, want true")
		}
		if got, want := r.owedBy(t, owedClaimInRepo), []string{"OWE-1", "OWE-2"}; !slices.Equal(got, want) {
			t.Fatalf("the claim marks %q owed, want %q", got, want)
		}
		if !r.inRepo(t, 10) {
			t.Fatal("after the claim pull_request_head_in_repo answers false for the base, want true")
		}
	})
	r.run(t, []owedCase{
		{name: "the window's facts at the base's head", given: []string{owedBasePull, owedTopPull, owedWindowRepository},
			write: `insert into pull_request_window_facts (repo, number, head_sha, cross_repository, event_at) values ('{repo}', 10, '{a}', false, '{at}')`,
			want:  []string{"OWE-1", "OWE-2"}},
		{name: "the base head's verified repository", given: []string{owedBasePull, owedTopPull},
			write: `update pull_request_heads set verified_head_repository = repo, verified_repository_head_sha = head_sha,
				verified_repository_event_at = event_at where repo = '{repo}' and number = 10`,
			want: []string{"OWE-1", "OWE-2"}},
		{name: "a push that moves the base branch's tip", given: []string{owedBasePull, owedTopPull, owedClaimInRepo, owedBaseTip},
			before: owedProofStands,
			write:  `update workflow_task_readiness_base_tips set sha = '{b}', observed_at = now() where repo = '{repo}'`,
			want:   []string{"OWE-2"}},
		{name: "a push that deletes the base branch", given: []string{owedBasePull, owedTopPull, owedClaimInRepo, owedBaseTip},
			before: owedProofStands,
			write:  `update workflow_task_readiness_base_tips set sha = null, observed_at = now() where repo = '{repo}'`,
			want:   []string{"OWE-2"}},
		{name: "the base branch's tip row deleted", given: []string{owedBasePull, owedTopPull, owedClaimInRepo, owedBaseTip},
			before: owedProofStands,
			write:  `delete from workflow_task_readiness_base_tips where repo = '{repo}'`,
			want:   []string{"OWE-2"}},
		{name: "a claim at another event time proves nothing", given: []string{owedBasePull, owedTopPull},
			write: `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
				values ('{repo}', 10, '{a}', timestamptz '{at}' - interval '1 hour', 'OWE-1', true)`},
		{name: "a push to a branch that no open pull request names", given: []string{owedBasePull, owedTopPull,
			`insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ('{repo}', 'other', '{a}', now())`},
			write: `update workflow_task_readiness_base_tips set sha = '{b}' where repo = '{repo}'`},
	})
}

// TestTheStoredDecisionsAreAppendOnly: an update or a delete of a stored decision is refused and
// leaves it as it was; a changed decision is a new row with a higher revision.
func TestTheStoredDecisionsAreAppendOnly(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	storeDecision := func(pass bool) int64 {
		t.Helper()
		var revision int64
		if err := r.db.Pool.QueryRow(t.Context(), `insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			values ('acme/widgets', 10, $1, 'OWE-1', $2, false, '[]',
				case when $2 then '[]' else '[{"kind":"check","detail":"k1 reads no"}]' end::jsonb) returning revision`, owedHeadA, pass).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	first := storeDecision(false)
	for _, write := range []string{
		`update verification_decisions set pass = true where revision = $1`,
		`update verification_decisions set decided_at = now() - interval '1 day' where revision = $1`,
		`delete from verification_decisions where revision = $1`,
	} {
		_, err := r.db.Pool.Exec(t.Context(), write, first)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.ObjectNotInPrerequisiteState {
			t.Fatalf("%s: %v, want a refusal (%s)", write, err, pgerrcode.ObjectNotInPrerequisiteState)
		}
	}
	var rows int
	var pass bool
	if err := r.db.Pool.QueryRow(t.Context(), `select count(*), bool_or(pass) from verification_decisions`).Scan(&rows, &pass); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || pass {
		t.Fatalf("after the refused writes the table holds %d decisions, passing %t, want the one failing decision", rows, pass)
	}
	if second := storeDecision(true); second <= first {
		t.Fatalf("the changed decision has revision %d, want one above %d", second, first)
	}
}

// TestAStoredDecisionHoldsArraysAndPassesWhenNothingIsMissing: counted and missing of a stored
// decision are JSON arrays, as the route reads them, and it passes exactly where missing is empty.
// Each refused row breaks one rule alone, and the refusal names that rule's constraint.
func TestAStoredDecisionHoldsArraysAndPassesWhenNothingIsMissing(t *testing.T) {
	t.Parallel()
	r := newOwedRig(t)
	const insert = `insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ('acme/widgets', 10, $1, 'OWE-1', $2, false, $3::text::jsonb, $4::text::jsonb)`
	const item = `[{"kind":"check","detail":"k1 reads no"}]`
	for _, c := range []struct {
		pass             bool
		counted, missing string
		constraint       string
	}{
		{false, `null`, item, "verification_decisions_counted_array"},
		{false, `{}`, item, "verification_decisions_counted_array"},
		{false, `[]`, `null`, "verification_decisions_missing_array"},
		{false, `[]`, `"none"`, "verification_decisions_missing_array"},
		{true, `[]`, item, "verification_decisions_pass_when_nothing_missing"},
		{false, `[]`, `[]`, "verification_decisions_pass_when_nothing_missing"},
	} {
		_, err := r.db.Pool.Exec(t.Context(), insert, owedHeadA, c.pass, c.counted, c.missing)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.CheckViolation || pgErr.ConstraintName != c.constraint {
			t.Errorf("pass %t, counted %s, missing %s: %v, want a refusal by %s (%s)", c.pass, c.counted, c.missing, err, c.constraint, pgerrcode.CheckViolation)
		}
	}
	for _, c := range []struct {
		pass    bool
		missing string
	}{{false, item}, {true, `[]`}} {
		if _, err := r.db.Pool.Exec(t.Context(), insert, owedHeadA, c.pass, `[]`, c.missing); err != nil {
			t.Errorf("pass %t, missing %s: %v, want the decision stored", c.pass, c.missing, err)
		}
	}
}
