package mergebotstore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type resultAnswer struct {
	result   string
	recorded bool
	err      error
}

func buildResult(g mergebot.Staging, result string) mergebot.BuildEvent {
	return mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: result, Bound: true}
}

func recordResultAsync(ctx context.Context, s *mergebotstore.Store, g mergebot.Staging, result string, answers chan<- resultAnswer) {
	go func() {
		recorded, err := s.RecordBuildResult(ctx, buildResult(g, result))
		answers <- resultAnswer{result: result, recorded: recorded, err: err}
	}()
}

func journalWaits(t *testing.T, p *store.Pool) (atInsert, atLock int) {
	t.Helper()
	if err := p.QueryRow(t.Context(), `select
			count(*) filter (where l.locktype='relation' and c.relname='merge_bot_build_journal'),
			count(*) filter (where l.locktype='advisory')
		from pg_locks l left join pg_class c on c.oid=l.relation
		where not l.granted and l.database=(select oid from pg_database where datname=current_database())`).Scan(&atInsert, &atLock); err != nil {
		t.Fatal(err)
	}
	return atInsert, atLock
}

func journaledResults(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) []string {
	t.Helper()
	events, err := s.BuildEvents(t.Context(), g.Repo, g.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, e := range events {
		if e.Kind == mergebot.BuildResult {
			results = append(results, e.Result)
		}
	}
	return results
}

// TestTwoSessionsRecordingAResultOfOneRunRecordOne: two sessions record a result of one run at
// once. A session that holds the journal in share mode stops each insert, so both reach the point
// where they would insert before either commits. Under RecordBuildResult's lock only one of them
// waits there, and the other waits for the lock; once the journal is free, one result is recorded
// and the other session answers false.
func TestTwoSessionsRecordingAResultOfOneRunRecordOne(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	ctx := t.Context()
	hold, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `lock table merge_bot_build_journal in share mode`); err != nil {
		t.Fatal(err)
	}
	answers := make(chan resultAnswer, 2)
	recordResultAsync(ctx, s, g, "failed", answers)
	recordResultAsync(ctx, s, g, "passed", answers)
	var atInsert, atLock int
	testwait.Eventually(t, "both sessions to wait", func() bool {
		atInsert, atLock = journalWaits(t, p)
		return atInsert+atLock >= 2
	})
	if atInsert > 1 {
		t.Errorf("%d sessions waited to insert a result of one run at once, and %d for the lock; want one at the insert and one at the lock", atInsert, atLock)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var recorded []string
	for range 2 {
		a := testwait.Receive(t, "a session's answer", answers)
		if a.err != nil {
			t.Fatalf("recording %s: %v", a.result, a.err)
		}
		if a.recorded {
			recorded = append(recorded, a.result)
		}
	}
	results := journaledResults(t, s, g)
	if len(recorded) != 1 || len(results) != 1 || results[0] != recorded[0] {
		t.Errorf("the sessions answered that they recorded %v, and the journal holds results %v; want one, the same", recorded, results)
	}
}

// TestAResultThatAProcessWithoutTheLockRecordedAfterTheCheckStands: a process from before
// RecordBuildResult's lock appends a result of the run after a step found the run without one, and
// before the step inserts its own. The step reads the first result again after its insert, finds
// the other process's, records nothing and answers false, so it acts on the accepted result.
func TestAResultThatAProcessWithoutTheLockRecordedAfterTheCheckStands(t *testing.T) {
	t.Parallel()
	s, p, g := pushStaging(t)
	ctx := t.Context()
	hold, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `lock table merge_bot_build_journal in share mode`); err != nil {
		t.Fatal(err)
	}
	answers := make(chan resultAnswer, 1)
	recordResultAsync(ctx, s, g, "passed", answers)
	testwait.Eventually(t, "the step to wait at its insert", func() bool {
		atInsert, _ := journalWaits(t, p)
		return atInsert == 1
	})
	earlier, err := json.Marshal(buildResult(g, "failed"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, `insert into merge_bot_build_journal(repo,staging,push,kind,job,payload) values($1,$2,1,'result','',$3)`, g.Repo, g.ID, earlier); err != nil {
		t.Fatal(err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	a := testwait.Receive(t, "the step's answer", answers)
	if a.err != nil || a.recorded {
		t.Errorf("the step answered %t, %v after another process recorded the run's result; want false, nil", a.recorded, a.err)
	}
	if results := journaledResults(t, s, g); fmt.Sprint(results) != "[failed]" {
		t.Errorf("the journal holds results %v, want only the other process's [failed]", results)
	}
}
