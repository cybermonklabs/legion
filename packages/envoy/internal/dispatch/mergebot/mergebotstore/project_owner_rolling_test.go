package mergebotstore

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const groupOwnerPreviousRelease = "5d31354332e46caf706d01c6787d93132781d175"

type groupRollAnswer struct {
	recorded bool
	err      error
}

func holdGroupRollStatement(t *testing.T, gate *storetest.StatementGate, statement string) (<-chan struct{}, func()) {
	t.Helper()
	arrived, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, statement) }, func(ctx context.Context, _ *pgx.Conn) {
		close(arrived)
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	return arrived, release
}

func TestRecordGroupAcrossSupportedBuildsPreservesItsOutcome(t *testing.T) {
	t.Parallel()
	for _, arrival := range []string{"preceding-first", "successor-first"} {
		t.Run(arrival, func(t *testing.T) {
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			const repo = "example/widgets"
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'example/widgets')`,
				`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
				`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
					values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}', 'OTHR-1', 'example/widgets')`,
				`insert into merge_bot_judgements (repo, judgement) values ('example/widgets', 0)`,
			} {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
			makeGroup := func(base string) mergebot.Group {
				t.Helper()
				id, err := uuid.NewV7()
				if err != nil {
					t.Fatal(err)
				}
				return mergebot.Group{Repo: repo, ID: id, PassAt: at, Judgement: storetest.Judgement(t, pool, at), BaseSHA: base,
					Members: []mergebot.Member{{Number: 7, Head: "head-7"}}, Size: 1, Mode: mergebot.ModePrint}
			}
			oldGroup, newGroup := makeGroup("preceding-base"), makeGroup("successor-base")
			oldGate, newGate := storetest.NewStatementGate(), storetest.NewStatementGate()
			oldPool := storetest.Traced(t, storetest.SingleConnection(t, database).Pool, oldGate, nil)
			newPool := storetest.Traced(t, storetest.SingleConnection(t, database).Pool, newGate, nil)
			var oldPID, newPID uint32
			if err := oldPool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&oldPID); err != nil {
				t.Fatal(err)
			}
			if err := newPool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&newPID); err != nil {
				t.Fatal(err)
			}
			oldAtRows, releaseOld := holdGroupRollStatement(t, oldGate, "select key from projects where default_repo")
			var newAtOwner <-chan struct{}
			releaseNew := func() {}
			if arrival == "successor-first" {
				newAtOwner, releaseNew = holdGroupRollStatement(t, newGate, "insert into merge_bot_judgements")
			}
			oldAnswer, newAnswer := make(chan groupRollAnswer, 1), make(chan groupRollAnswer, 1)
			oldBroker, newBroker := events.NewBroker(), events.NewBroker()
			callOld := func() (bool, error) { return recordGroupBeforeOwnerFirst(ctx, oldPool, oldBroker, oldGroup) }
			s := New(newPool).WithEvents(newBroker)
			callNew := func() (bool, error) { return s.RecordGroup(ctx, newGroup) }
			startOld := func() { recorded, err := callOld(); oldAnswer <- groupRollAnswer{recorded, err} }
			startNew := func() { recorded, err := callNew(); newAnswer <- groupRollAnswer{recorded, err} }
			if arrival == "preceding-first" {
				go startOld()
				testwait.Receive(t, "the preceding group to hold its judgement row before its projects", oldAtRows)
				go startNew()
				if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswer); early {
					t.Fatalf("successor did not wait on the preceding judgement: %+v", answer)
				}
				releaseOld()
			} else {
				go startNew()
				testwait.Receive(t, "the successor group to hold its project owners before its judgement", newAtOwner)
				go startOld()
				testwait.Receive(t, "the preceding group to hold its judgement row", oldAtRows)
				releaseOld()
				if answer, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswer); early {
					t.Fatalf("preceding group did not wait on the successor project owners: %+v", answer)
				}
				releaseNew()
			}
			oldResult := testwait.Receive(t, "the preceding group's outcome", oldAnswer)
			newResult := testwait.Receive(t, "the successor group's outcome", newAnswer)
			if !store.ReadSQLState(oldResult.err).Is("40P01") && !store.ReadSQLState(newResult.err).Is("40P01") {
				t.Fatalf("the staged mixed-build row/project cycle returned no observed 40P01: preceding=%+v successor=%+v", oldResult, newResult)
			}
			accepted := map[uuid.UUID]mergebot.Group{}
			check := func(g mergebot.Group, result groupRollAnswer) {
				t.Helper()
				if result.err != nil && (!store.ReadSQLState(result.err).Is("40P01") || result.recorded) {
					t.Fatalf("unsupported group result: recorded=%t error=%v", result.recorded, result.err)
				}
				var rows, eventRows int
				if err := pool.QueryRow(ctx, `select (select count(*) from merge_bot_groups where repo = $1 and id = $2::uuid),
					(select count(*) from events where payload->>'group' = $2::text)`, g.Repo, g.ID.String()).Scan(&rows, &eventRows); err != nil {
					t.Fatal(err)
				}
				if result.recorded {
					accepted[g.ID] = g
				}
				wantRows := 0
				if _, ok := accepted[g.ID]; ok {
					wantRows = 1
				}
				if rows != wantRows || eventRows != wantRows*2 {
					t.Fatalf("group %s result=%+v, principal rows=%d events=%d; want %d and %d", g.ID, result, rows, eventRows, wantRows, wantRows*2)
				}
			}
			check(oldGroup, oldResult)
			check(newGroup, newResult)
			for _, operation := range []struct {
				g    mergebot.Group
				call func() (bool, error)
			}{{oldGroup, callOld}, {newGroup, callNew}} {
				recorded, err := operation.call()
				if err != nil {
					t.Fatalf("the existing next step could not finish group %s: %v", operation.g.ID, err)
				}
				check(operation.g, groupRollAnswer{recorded, err})
			}
			last, found, err := s.LastGroup(ctx, repo)
			if err != nil || !found || last.ID != newGroup.ID {
				t.Fatalf("latest accepted group = %+v, found=%t, %v; want judgement %d", last, found, err, newGroup.Judgement)
			}
			latest, err := s.LatestJudgement(ctx, repo)
			if err != nil || latest != newGroup.Judgement {
				t.Fatalf("latest judgement = %d, %v; want %d", latest, err, newGroup.Judgement)
			}
			for _, g := range accepted {
				raw, err := json.Marshal(groupRecordedPayloadOf(g))
				if err != nil {
					t.Fatal(err)
				}
				for _, project := range []string{"ACME", "OTHR"} {
					var count int
					if err := pool.QueryRow(ctx, `select count(*) from events where type = $1 and project_key = $2
						and issue_key is null and artifact_id is null and not notify and payload = $3::jsonb`, GroupRecordedEventType, project, raw).Scan(&count); err != nil || count != 1 {
						t.Fatalf("group %s event on %s = %d, %v; want exactly one", g.ID, project, count, err)
					}
				}
			}
			var count int
			if err := pool.QueryRow(ctx, `select count(*) from events`).Scan(&count); err != nil || count != 2*len(accepted) {
				t.Fatalf("complete group event count = %d, %v; want %d", count, err, 2*len(accepted))
			}
			t.Logf("preceding release %s; baseline e69a507f7053bbce2291d1360eba99829a97312d; %s; backends %d and %d", groupOwnerPreviousRelease, arrival, oldPID, newPID)
		})
	}
}
