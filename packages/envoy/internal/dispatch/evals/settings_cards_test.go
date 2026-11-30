package evals

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// pullRequestReads counts the statements sent on the pool it traces that read
// delivery_pull_requests: the history's pull requests (delivery.ReadPullRequestsMergedBefore) and
// their attribution (readAttribution, the candidates walk among them).
type pullRequestReads struct{ reads atomic.Int64 }

func (c *pullRequestReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "delivery_pull_requests") {
		c.reads.Add(1)
	}
	return ctx
}

func (c *pullRequestReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestACardRenameReadsNoPullRequestAndWritesWhatAWholeWalkWrites (dispatch://INFRA-2918, phase D
// at ten times the rate, rewriteCards): a rename of the staging gate moves the values of the
// cards' rows alone (settingsMoves), and no pull request decides any of them, since each push run
// counts for the projects its stored CI members name. Two databases load one history and walk it
// whole. In the first, the staging gate is renamed to a job no run holds, then back, then to the
// staging deploy's job, which the gate, the card before it, then takes from the staging deploy's
// card; each pass sends no statement that reads delivery_pull_requests (where the rewrite of the
// whole history read every pull request and its attribution: the bound is none, as no card's row
// reads a pull request), and writes rows of the evals the rename moves alone, some of the gate's
// among them; after each, the first holds what the second's whole walk under the same settings
// holds.
func TestACardRenameReadsNoPullRequestAndWritesWhatAWholeWalkWrites(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newSettingsRig(t, walkBatch)
	walking, _ := newSettingsRig(t, walkBatch)
	reads := &pullRequestReads{}
	rewriting.registry = rewriting.tracedStore(t, reads)
	rewriting.expectSameAsWalk(t, "the first whole walk", walking)
	settings := deliveries.Settings
	for _, rename := range []struct {
		what string
		name *string
	}{
		{"the staging gate renamed to a job no run holds", new("staging-e2e / run-v2")},
		{"the staging gate renamed back", deliveries.Settings.StagingE2EJobName},
		{"the staging gate renamed to the staging deploy's job", deliveries.Settings.StagingApplyJobName},
	} {
		prev := settings
		settings.StagingE2EJobName = rename.name
		slugs, families := settingsMoves(prev, settings)
		if len(families) != 0 || !slices.Contains(slugs, SlugStagingE2E) {
			t.Fatalf("%s moves the families %v and the evals %v, and the check needs the gate's and no family", rename.what, families, slugs)
		}
		rewriting.putSettings(t, settings, alice)
		walking.putSettings(t, settings, alice)
		before := rewriting.dayRows(t)
		reads.reads.Store(0)
		rewriting.pass(t)
		if sent := reads.reads.Load(); sent != 0 {
			t.Errorf("%s: the pass sent %d statements that read delivery_pull_requests, want none", rename.what, sent)
		}
		moved := movedRows(before, rewriting.dayRows(t))
		gate := 0
		for _, row := range moved {
			switch slug := slugOf(row.ProjectKey, row.EvalID); {
			case slug == SlugStagingE2E:
				gate++
			case !slices.Contains(slugs, slug):
				t.Errorf("%s: the pass wrote %s's row of %s, which the rename does not move (it moves %v)", rename.what, row.EvalID, row.Day.Format("2006-01-02"), slugs)
			}
		}
		if gate == 0 {
			t.Errorf("%s: the pass wrote no row of the staging gate, and the check would show nothing", rename.what)
		}
		walking.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
		walking.settle(t)
		rewriting.expectSameAsWalk(t, rename.what, walking)
		t.Logf("%s: the pass wrote %d rows of %v, %d of them the gate's", rename.what, len(moved), slugs, gate)
	}
}

// sentReads records the statements sent on the pool it traces that read delivery_runs or
// eval_day_members, each with its arguments, for a test to send again.
type sentReads struct {
	mu    sync.Mutex
	reads []sentRead
}

type sentRead struct {
	sql  string
	args []any
}

func (s *sentReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from delivery_runs") || strings.Contains(data.SQL, "from eval_day_members") {
		s.mu.Lock()
		s.reads = append(s.reads, sentRead{sql: data.SQL, args: slices.Clone(data.Args)})
		s.mu.Unlock()
	}
	return ctx
}

func (s *sentReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the reads recorded since the last take, and forgets them.
func (s *sentReads) take() []sentRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.reads
	s.reads = nil
	return taken
}

// column is every value of statement's one column, sent with args on r's pool.
func column[T any](t *testing.T, r *refresherRig, statement string, args ...any) []T {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[T])
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return values
}

// TestACardRenameReadsThePushRunsAndTheirMembersAlone (dispatch://INFRA-2918, phase D at ten times
// the rate; rewriteCards, delivery.ReadPushHistory, readRunProjects): over a settled history whose
// deploy repository holds PR-checks runs beside its deploy runs, the pass of a staging gate's
// rename lists the deploy repository's runs once, and that list answers the push runs on main and,
// of each, its repository, id, start and event alone, the columns a card's day reads; and its reads
// of the CI members answer the push runs' members alone, none of a PR-checks run's. Each recorded
// read is sent again after the pass, which writes no run and no member, so the test reads what it
// answered. The control: the CI members of the deploy repository hold more than the push runs'.
func TestACardRenameReadsThePushRunsAndTheirMembersAlone(t *testing.T) {
	t.Parallel()
	r, deliveries := newSettingsRig(t, walkBatch)
	reads := &sentReads{}
	r.registry = r.tracedStore(t, reads)
	repo := deliveries.DeployRepo
	pushMembers := map[string]bool{}
	for _, id := range column[int64](t, r, `select run_id from delivery_runs run where `+delivery.PushRunsOnMainSQL("run", "$1"), repo) {
		pushMembers[RunMember(repo, id)] = true
	}
	members := column[string](t, r, `select row_key from eval_day_members where family = $1 and deploy_repo = $2`, KindCI, repo)
	ofPushes := 0
	for _, member := range members {
		if pushMembers[member] {
			ofPushes++
		}
	}
	if len(pushMembers) == 0 || ofPushes == 0 || ofPushes == len(members) {
		t.Fatalf("%s holds %d push runs, and %d CI members of which %d are a push run's: the check needs some of each", repo, len(pushMembers), len(members), ofPushes)
	}
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	r.putSettings(t, settings, alice)
	reads.take()
	r.pass(t)
	lists, memberRows := 0, 0
	for _, read := range reads.take() {
		rows, err := r.database.Pool.Query(t.Context(), read.sql, read.args...)
		if err != nil {
			t.Fatalf("send the read again: %v", err)
		}
		var columns []string
		for _, field := range rows.FieldDescriptions() {
			columns = append(columns, field.Name)
		}
		answered := 0
		for rows.Next() {
			answered++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.Contains(read.sql, "from delivery_runs") && slices.Contains(columns, "run_id"):
			lists++
			if want := []string{"repo", "run_id", "started_at", "event"}; !slices.Equal(columns, want) || answered != len(pushMembers) {
				t.Errorf("the pass's list of %s's runs answered %d rows of %v, want the %d push runs on main, of %v", repo, answered, columns, len(pushMembers), want)
			}
		case strings.Contains(read.sql, "from eval_day_members") && slices.Contains(read.args, any(KindCI)) && slices.Contains(read.args, any(repo)):
			memberRows += answered
		}
	}
	if lists != 1 {
		t.Errorf("the pass listed %s's runs %d times, want once", repo, lists)
	}
	if memberRows != ofPushes {
		t.Errorf("the pass's reads of %s's CI members answered %d rows, want the %d of its push runs (of %d CI members)", repo, memberRows, ofPushes, len(members))
	}
	t.Logf("%s: %d push runs listed; %d of %d CI members read", repo, len(pushMembers), memberRows, len(members))
}
