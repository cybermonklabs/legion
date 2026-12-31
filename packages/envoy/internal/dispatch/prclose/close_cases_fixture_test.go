package prclose

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var (
	doneClose      = prepareDoneCloses("one recorded done entry", 1, 0)
	doneReadWindow = prepareDoneCloses("done entries beyond the fresh read limit", freshReadsPerPass+1, time.Minute)
)

const testRepoID = 37

type doneCloseFixture struct {
	template storetest.Filled
	pulls    []rulesPull
	seededAt time.Time
}

func prepareDoneCloses(name string, count int, firstAge time.Duration) doneCloseFixture {
	now := time.Now().UTC().Truncate(time.Second)
	pulls := make([]rulesPull, count)
	for i := range pulls {
		pulls[i] = rulesPull{
			number: i + 1, key: fmt.Sprintf("ACME-%d", i+1), repo: testRepo, headRepo: testRepo,
			updated: now.Add(-firstAge - time.Duration(i)*time.Minute), state: "open",
		}
	}
	return doneCloseFixture{
		pulls:    pulls,
		seededAt: now,
		template: storetest.Filled{
			Key: name,
			Fill: func(ctx context.Context, database *store.Store) error {
				seed := &rulesRig{ctx: ctx, pool: database.Pool, broker: events.NewBroker()}
				if _, err := seed.pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'ACME', 'alex', $1)`, testRepo); err != nil {
					return err
				}
				if _, err := seed.pool.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id) values ('ACME', $1, $2)`, testRepo, testRepoID); err != nil {
					return err
				}
				for _, pull := range pulls {
					if err := seedDoneClose(seed, pull); err != nil {
						return fmt.Errorf("prepare %s: %w", pull.key, err)
					}
				}
				return nil
			},
		},
	}
}

func seedDoneClose(seed *rulesRig, pull rulesPull) error {
	if _, err := seed.pool.Exec(seed.ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'ACME', $2, $1, 'todo', $3, $1)`, pull.key, pull.number, fixtureActor); err != nil {
		return err
	}
	if err := seed.moveIssue(pull.key, "done", pull.updated, true); err != nil {
		return err
	}
	return delivery.UpsertPullRequestHead(seed.ctx, seed.pool, seed.broker, delivery.PullRequestHead{
		Repo: pull.repo, Number: pull.number, HeadSHA: pull.sha(), HeadRef: "work", BaseRef: "main", State: pull.state,
		PullRepositoryID: testRepoID, PullRequestID: int64(pull.number),
		IssueKey: &pull.key, AttributionSource: "title", AttributionReason: pull.key + " mentioned in the title",
		AttributionComplete: true, Title: pull.title(), URL: pull.url(), EventAt: &pull.updated,
	})
}

func (fixture doneCloseFixture) open(t *testing.T) *rulesRig {
	t.Helper()
	pool := storetest.OpenFilled(t, fixture.template).Pool
	r := newCloseRigOn(t, pool)
	for _, pull := range fixture.pulls {
		r.github.pulls[pull.number] = pull
	}
	return r
}

func newCloseRigOn(t *testing.T, pool *store.Pool) *rulesRig {
	t.Helper()
	fake := &rulesGitHub{t: t, pulls: make(map[int]rulesPull), comments: make(map[int][]rulesComment),
		events: make(map[int][]rulesEvent), repos: map[string]rulesRepo{testRepo: {testRepoID, 7}}}
	return &rulesRig{t: t, ctx: t.Context(), pool: pool, broker: events.NewBroker(),
		github: fake, client: newRulesClient(t, fake), envoy: registry(t, ""), now: time.Now().UTC().Truncate(time.Second)}
}

func openDoneClose(t *testing.T) (*rulesRig, string) {
	t.Helper()
	return doneClose.open(t), doneClose.pulls[0].key
}

// The cases run serially on this pool and use distinct row keys. Removing each
// case's heads keeps its retained rows out of both candidate queries.
func serialCloseRigs(parent *testing.T) func(*testing.T) *rulesRig {
	parent.Helper()
	pool := storetest.Open(parent).Pool
	ctx := parent.Context()
	return func(t *testing.T) *rulesRig {
		t.Helper()
		r := newCloseRigOn(t, pool)
		t.Cleanup(func() {
			r.github.mu.Lock()
			want := len(r.github.pulls)
			r.github.mu.Unlock()
			tag, err := pool.Exec(ctx, `delete from pull_request_heads`)
			must(t, err)
			if tag.RowsAffected() != int64(want) {
				t.Fatalf("withdrew %d pull request heads before the next case, want %d", tag.RowsAffected(), want)
			}
		})
		return r
	}
}

func serialDoneCases(parent *testing.T) func(*testing.T) (*rulesRig, int, string) {
	parent.Helper()
	open := serialCloseRigs(parent)
	number := 0
	return func(t *testing.T) (*rulesRig, int, string) {
		t.Helper()
		number++
		r := open(t)
		return r, number, r.seedClose(number, "done", r.now)
	}
}

func (r *rulesRig) seedCasePriority(id string, gone bool, keys ...string) {
	r.t.Helper()
	tx, err := r.pool.Begin(r.ctx)
	must(r.t, err)
	defer tx.Rollback(r.ctx)
	must(r.t, prioritystore.Create(r.ctx, tx, id, prioritystore.Attributes{Title: "Ship widgets"}, fixtureActor, r.now))
	for _, key := range keys {
		if key != "" {
			must(r.t, prioritystore.Advance(r.ctx, tx, key, id, fixtureActor, r.now))
		}
	}
	if gone {
		must(r.t, prioritystore.SetState(r.ctx, tx, id, prioritystore.StateGone, fixtureActor, r.now))
	}
	must(r.t, tx.Commit(r.ctx))
}
