package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deployIssueWindowEvent(issue string, deploy displaymodel.Deploy) model.Event {
	return model.Event{IssueKey: &issue, Type: "deploy.recorded", Actor: deploy.RecordedBy, Payload: struct {
		Repo       string    `json:"repo"`
		Program    string    `json:"program"`
		Commit     string    `json:"commit"`
		DeployedAt time.Time `json:"deployed_at"`
		Source     string    `json:"source"`
	}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source}}
}

func TestDeployFanOutWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"batch", "all"} {
		for _, held := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/owner=%d", wrapper, held), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issues := []string{seedLiveCheck(t, ctx, pool, 2704, ""), seedLiveCheck(t, ctx, pool, 2705, "renderer")}
				if _, err := pool.Exec(ctx, `update issues set repo = 'acme/widgets' where key = $1`, issues[1]); err != nil {
					t.Fatal(err)
				}
				deploy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
				if err != nil {
					t.Fatal(err)
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, issues[held], func(writer *store.Pool) error {
					if wrapper == "all" {
						_, err := FanOutDeploys(ctx, writer, events.NewBroker())
						return err
					}
					_, _, err := fanOutBatch(ctx, writer, events.NewBroker())
					return err
				})
				requireIssueWindowEvents(t, pool, before, deployIssueWindowEvent(issues[0], deploy), deployIssueWindowEvent(issues[1], deploy))
				var finished bool
				if err := pool.QueryRow(ctx, `select fanned_out_at is not null and fan_out_cursor is null from deploys where id = $1`, deploy.ID).Scan(&finished); err != nil || !finished {
					t.Fatalf("fanout finished = %v, %v", finished, err)
				}
			})
		}
	}
}

type issueCapturePause struct {
	fragment string
	once     sync.Once
	paused   chan struct{}
	release  chan struct{}
}

type issueCapturePauseKey struct{}

func (p *issueCapturePause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, p.fragment) {
		return context.WithValue(ctx, issueCapturePauseKey{}, true)
	}
	return ctx
}

func (p *issueCapturePause) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(issueCapturePauseKey{}) != nil {
		p.once.Do(func() { close(p.paused); <-p.release })
	}
}

func TestConcurrentDeployFanOutRevalidatesItsCursor(t *testing.T) {
	t.Parallel()
	t.Run("the deployment changed", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		settings := seedDeliverySettings(t, ctx, pool)
		issues := []string{seedLiveCheck(t, ctx, pool, 2950, ""), seedLiveCheck(t, ctx, pool, 2951, "")}
		base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
		if n, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || n != 1 {
			t.Fatalf("bootstrap deploys = %d, %v; want one", n, err)
		}
		seedDeployRun(t, ctx, pool, 200, base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
		if n, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || n != 1 {
			t.Fatalf("record deploy to announce = %d, %v; want one", n, err)
		}
		pause := &issueCapturePause{fragment: "where i.key in (select key from subjects)", paused: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(pause.release) })
		t.Cleanup(release)
		writer := storetest.Traced(t, pool, pause, nil)
		done := make(chan error, 1)
		go func() { _, err := FanOutDeploys(ctx, writer, events.NewBroker()); done <- err }()
		defer release()
		testwait.Receive(t, "the fanout's original recipients", pause.paused)
		issues = append(issues, seedLiveCheck(t, ctx, pool, 2952, ""))
		seedDeployRunAttempt(t, ctx, pool, 200, new(2), base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
		if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where repo = $2 and run_id = 200`, fmt.Sprintf("%040d", 300), deliveryRepo); err != nil {
			t.Fatal(err)
		}
		if n, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || n != 1 {
			t.Fatalf("record changed deployment = %d, %v; want one", n, err)
		}
		deploy, err := currentDeploy(ctx, pool, deliveryRepo, "delivery")
		if err != nil || deploy.Commit != fmt.Sprintf("%040d", 300) || !deploy.DeployedAt.Equal(base.Add(3*time.Hour)) {
			t.Fatalf("changed deployment = %+v, %v", deploy, err)
		}
		before := issueWindowEvents(t, pool)
		release()
		if err := testwait.Receive(t, "fanout after the deployment changed", done); err != nil {
			t.Fatal(err)
		}
		var added []model.Event
		for _, issue := range issues {
			added = append(added, deployIssueWindowEvent(issue, deploy))
		}
		requireIssueWindowEvents(t, pool, before, added...)
	})
	for name, count := range map[string]int{"the cursor moved": DeployFanOutBatch + 10, "the deploy was finished": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := make([]string, count)
			first := min(count, DeployFanOutBatch)
			for i := range issues {
				issues[i] = seedLiveCheck(t, ctx, pool, 2900+i, "")
			}
			deploy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
			if err != nil {
				t.Fatal(err)
			}
			before := issueWindowEvents(t, pool)
			pause := &issueCapturePause{fragment: "where i.key in (select key from subjects)", paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(pause.release) })
			t.Cleanup(release)
			writer := storetest.Traced(t, pool, pause, nil)
			done := make(chan error, 1)
			go func() { _, err := FanOutDeploys(ctx, writer, events.NewBroker()); done <- err }()
			defer release()
			testwait.Receive(t, "the first fanout's captured recipients", pause.paused)
			if appended, worked, err := fanOutBatch(ctx, pool, events.NewBroker()); err != nil || !worked || appended != first {
				t.Fatalf("the competing fanout = %d, %v, %v; want a committed batch of %d", appended, worked, err, first)
			}
			var cursor, want *string
			if count > first {
				want = &issues[first-1]
			}
			if err := pool.QueryRow(ctx, `select fan_out_cursor from deploys where id = $1`, deploy.ID).Scan(&cursor); err != nil || !sameText(cursor, want) {
				t.Fatalf("cursor after the competing commit = %v, %v; want %v", cursor, err, want)
			}
			release()
			if err := testwait.Receive(t, "the first fanout after the competing commit", done); err != nil {
				t.Fatal(err)
			}
			var added []model.Event
			for _, issue := range issues {
				added = append(added, deployIssueWindowEvent(issue, deploy))
			}
			requireIssueWindowEvents(t, pool, before, added...)
			if got, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || got != 0 {
				t.Fatalf("the next pass = %d, %v; want no repeated recipient", got, err)
			}
			var finished bool
			if err := pool.QueryRow(ctx, `select fanned_out_at is not null and fan_out_cursor is null from deploys where id = $1`, deploy.ID).Scan(&finished); err != nil || !finished {
				t.Fatalf("final cursor state = %v, %v", finished, err)
			}
		})
	}
}

func TestADeployFanOutRereadsRecipientsWhenOnlyItsRunAttemptChanges(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	broker := events.NewBroker()
	issues := []string{seedLiveCheck(t, ctx, pool, 2960, ""), seedLiveCheck(t, ctx, pool, 2961, "")}
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, number := range []int64{100, 200, 300} {
		seedDeployRunAttempt(t, ctx, pool, number, new(1), base, base.Add(time.Duration(number/100)*time.Hour), DeliveryJobConclusionSuccess)
		if n, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || n != 1 {
			t.Fatalf("record run %d = %d, %v; want one", number, n, err)
		}
	}
	deployOf := func(number int64) displaymodel.Deploy {
		t.Helper()
		deploy, err := scanDeploy(pool.QueryRow(ctx, `select `+deployColumns+` from deploys where run_id = $1`, number))
		if err != nil {
			t.Fatal(err)
		}
		return deploy
	}
	earlier, newer := deployOf(200), deployOf(300)
	holder := holdIssueOwnerLock(t, ctx, pool, issues[0])
	writer, pid := oneConnectionPool(t, pool)
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		_, err := FanOutDeploys(ctx, writer, broker)
		done <- err
	}()
	defer func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the attempt-changed fanout to stop before its pool closes", finished)
	}()
	requireIssueWindowWithoutXID(t, pool, holder, pid, done)
	issues = append(issues, seedLiveCheck(t, ctx, pool, 2962, ""))
	run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = $1 and run_id = 200`, deliveryRepo))
	if err != nil {
		t.Fatal(err)
	}
	run.RunAttempt, run.CompletedAt, run.Conclusion = new(2), nil, nil
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatal(err)
	}
	if n, err := RecordProductionDeploys(ctx, pool, broker, settings); err != nil || n != 1 {
		t.Fatalf("record only the earlier deployment's new attempt = %d, %v; want one", n, err)
	}
	replaced := deployOf(200)
	if replaced.ID != earlier.ID || replaced.Commit != earlier.Commit || !replaced.DeployedAt.Equal(earlier.DeployedAt) ||
		replaced.RunAttempt == nil || *replaced.RunAttempt != 2 {
		t.Fatalf("earlier deployment after its attempt changed = %+v, want the same commit and time with attempt 2: %+v", replaced, earlier)
	}
	var reset bool
	if err := pool.QueryRow(ctx, `select fan_out_cursor is null and fanned_out_at is null from deploys where id = $1`, earlier.ID).Scan(&reset); err != nil || !reset {
		t.Fatalf("the earlier deployment's cursor is reset = %t, %v", reset, err)
	}
	before := issueWindowEvents(t, pool)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "fanout after only the earlier run's attempt changed", done); err != nil {
		t.Fatal(err)
	}
	var added []model.Event
	for _, deploy := range []displaymodel.Deploy{replaced, newer} {
		for _, issue := range issues {
			added = append(added, deployIssueWindowEvent(issue, deploy))
		}
	}
	requireIssueWindowEvents(t, pool, before, added...)
}
