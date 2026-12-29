package mergebotstore_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedGroupProjectOwners(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'cybermonklabs/legion')`,
		`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}', 'OTHR-1', 'cybermonklabs/legion')`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func requireGroupProjectEvents(t *testing.T, pool *store.Pool, groups ...mergebot.Group) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&count); err != nil || count != len(groups)*2 {
		t.Fatalf("group event count = %d, %v; want %d", count, err, len(groups)*2)
	}
	for _, g := range groups {
		members := make([]mergebotstore.GroupRecordedMember, len(g.Members))
		for i, member := range g.Members {
			members[i] = mergebotstore.GroupRecordedMember{Number: member.Number, Lower: member.Lower}
		}
		payload := mergebotstore.GroupRecordedPayload{Repo: g.Repo, Group: g.ID, Judgement: g.Judgement, PassAt: g.PassAt.UTC(), Mode: g.Mode, Members: members, Waits: []mergebotstore.GroupRecordedWait{}}
		for _, left := range g.LeftOut {
			if left.Reason == mergebot.LeftOutWaitsForLayer {
				payload.Waits = append(payload.Waits, mergebotstore.GroupRecordedWait{Number: left.Number, Behind: left.Behind})
			}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, project := range []string{"ACME", "OTHR"} {
			if err := pool.QueryRow(t.Context(), `select count(*) from events where type = $1 and project_key = $2 and issue_key is null and artifact_id is null and not notify and payload = $3::jsonb`, mergebotstore.GroupRecordedEventType, project, raw).Scan(&count); err != nil || count != 1 {
				t.Fatalf("group %s event on %s = %d, %v; want exactly one matching event", g.ID, project, count, err)
			}
		}
	}
}

func TestRecordGroupWaitsForProjectOwnersWithoutXID(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"ACME", "OTHR"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			seedGroupProjectOwners(t, pool)
			g := group(t, pool, "cybermonklabs/legion", day.Add(9*time.Hour))
			caller := storetest.SingleConnection(t, database)
			var pid uint32
			if err := caller.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			broker := events.NewBroker()
			s := mergebotstore.New(caller.Pool).WithEvents(broker)
			published, unsubscribe := broker.Subscribe()
			defer unsubscribe()
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatal(err)
			}
			type answer struct {
				recorded bool
				err      error
			}
			answered := make(chan answer, 1)
			go func() { recorded, err := s.RecordGroup(ctx, g); answered <- answer{recorded, err} }()
			if early, returned := storetest.WaitForQueuedBehind(t, holder, pid, answered); returned {
				t.Fatalf("group returned before waiting for its project owner: %+v", early)
			}
			if held, err := storetest.HoldsTransactionID(ctx, database, pid); err != nil || held {
				t.Fatalf("group backend %d holds a permanent transaction-id lock while waiting: %t, %v", pid, held, err)
			}
			var xid *string
			var sameDatabase bool
			if err := pool.QueryRow(ctx, `select backend_xid::text, datname = current_database() from pg_stat_activity where pid = $1`, pid).Scan(&xid, &sameDatabase); err != nil || xid != nil || !sameDatabase {
				t.Fatalf("group backend %d: backend_xid=%v, current database=%t, error=%v", pid, xid, sameDatabase, err)
			}
			var advisory int
			if err := holder.QueryRow(ctx, `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&advisory); err != nil || advisory != 1 {
				t.Fatalf("project holder has %d advisory locks, %v; want only its project owner", advisory, err)
			}
			select {
			case event := <-published:
				t.Fatalf("group published before commit: %+v", event)
			default:
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "record the group after releasing its project owner", answered); got.err != nil || !got.recorded {
				t.Fatalf("group answer = %+v", got)
			}
			requireGroupProjectEvents(t, pool, g)
			for range 2 {
				event := testwait.Receive(t, "publish the committed group event", published)
				if event.Type != mergebotstore.GroupRecordedEventType || event.Actor != (model.Actor{Kind: "system", ID: "merge-bot"}) {
					t.Fatalf("published group event = %+v", event)
				}
			}
			if got, found, err := s.LastGroup(ctx, g.Repo); err != nil || !found || !sameGroup(got, g) {
				t.Fatalf("stored group = %+v, found=%t, %v; want %+v", got, found, err, g)
			}
			again := g
			again.ID, again.Judgement, again.PassAt = newID(t), storetest.Judgement(t, pool, g.PassAt.Add(time.Minute)), g.PassAt.Add(time.Minute)
			if recorded, err := s.RecordGroup(ctx, again); err != nil || recorded {
				t.Fatalf("same-group answer = %t, %v; want false", recorded, err)
			}
			if recorded, err := s.RecordGroup(ctx, g); err != nil || recorded {
				t.Fatalf("superseded answer = %t, %v; want false", recorded, err)
			}
			requireGroupProjectEvents(t, pool, g)
		})
	}
}
