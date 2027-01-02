//go:build testhooks

package store

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
)

var unmetBlockersReaders = map[string]Viewer{
	"a limited member":                       {Person: "limited@example.com", Sees: []string{"PUB"}},
	"a full member who isn't on the list":    {Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true},
	"a member of the private project's list": {Person: "member@example.com", Sees: []string{"PRIV", "PUB"}, Open: true},
}

func seedUnmetBlockers(t *testing.T) (system *Store, request *Pool) {
	t.Helper()
	ctx := t.Context()
	system = openTestStore(t)
	seedIssuePolicy(t, system)
	execFixture(t, ctx, system, "seed the blockers and the issues that wait", `
		insert into issues (key, project_key, number, title, status, closed_at, created_by, rank)
		select project || '-' || number, project, number, 'Held or holding', status, case when status = 'done' then now() end, '{"kind":"user","id":"alice"}', lpad(number::text, 8, '0')
		from (values ('PUB', 2, 'todo'), ('PUB', 3, 'done'), ('PRIV', 2, 'done'), ('PRIV', 3, 'in_progress'),
			('PUB', 11, 'todo'), ('PUB', 12, 'todo'), ('PUB', 13, 'todo'), ('PUB', 14, 'todo'), ('PUB', 15, 'todo'), ('PUB', 16, 'todo'), ('PUB', 17, 'todo'),
			('PRIV', 11, 'todo')) seeded(project, number, status)`)
	execFixture(t, ctx, system, "block the issues that wait", `
		insert into issue_links (issue_key, kind, target_key)
		select split_part(pair, '<', 1), 'blocked_by', split_part(pair, '<', 2)
		from unnest(array['PUB-11<PRIV-1', 'PUB-12<PRIV-2', 'PUB-13<PUB-2', 'PUB-13<PRIV-1', 'PUB-14<PUB-2', 'PUB-14<PRIV-2', 'PUB-15<PUB-3',
			'PUB-16<PRIV-1', 'PUB-16<PRIV-3', 'PRIV-11<PUB-2']) pair`)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 2)
	if err != nil {
		t.Fatal(err)
	}
	return system, request
}

func unmetBlockersWays(t *testing.T, request *Pool) map[string]func(ctx context.Context, key string) (UnmetBlockers, error) {
	queued := func(read func(take func(UnmetBlockers) error) error) (UnmetBlockers, error) {
		var unmet UnmetBlockers
		taken := false
		err := read(func(read UnmetBlockers) error {
			unmet, taken = read, true
			return nil
		})
		if err == nil && !taken {
			err = pgx.ErrNoRows
		}
		return unmet, err
	}
	inTransaction := func(ctx context.Context, read func(pgx.Tx) (UnmetBlockers, error)) (UnmetBlockers, error) {
		tx, err := request.Begin(ctx)
		if err != nil {
			return UnmetBlockers{}, err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		unmet, err := read(tx)
		if err != nil {
			return unmet, err
		}
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != RequestRole {
			t.Errorf("after the read the transaction runs as %q (%v), want %q", role, err, RequestRole)
		}
		return unmet, nil
	}
	return map[string]func(context.Context, string) (UnmetBlockers, error){
		"on the pool": func(ctx context.Context, key string) (UnmetBlockers, error) {
			return ReadUnmetBlockers(ctx, request, key)
		},
		"in a transaction": func(ctx context.Context, key string) (UnmetBlockers, error) {
			return inTransaction(ctx, func(tx pgx.Tx) (UnmetBlockers, error) { return ReadUnmetBlockers(ctx, tx, key) })
		},
		"in a batch of the pool": func(ctx context.Context, key string) (UnmetBlockers, error) {
			return queued(func(take func(UnmetBlockers) error) error {
				batch := &pgx.Batch{}
				if err := QueueUnmetBlockers(ctx, request, batch, key, take); err != nil {
					return err
				}
				var role string
				batch.Queue(`select current_user::text`).QueryRow(func(row pgx.Row) error { return row.Scan(&role) })
				err := request.SendBatch(ctx, batch).Close()
				if err == nil && role != RequestRole {
					t.Errorf("after the read the batch runs as %q, want %q", role, RequestRole)
				}
				return err
			})
		},
		"in a batch of a transaction": func(ctx context.Context, key string) (UnmetBlockers, error) {
			return inTransaction(ctx, func(tx pgx.Tx) (UnmetBlockers, error) {
				return queued(func(take func(UnmetBlockers) error) error {
					batch := &pgx.Batch{}
					if err := QueueUnmetBlockers(ctx, tx, batch, key, take); err != nil {
						return err
					}
					return tx.SendBatch(ctx, batch).Close()
				})
			})
		},
		"after the writes of a transaction": func(ctx context.Context, key string) (UnmetBlockers, error) {
			return inTransaction(ctx, func(tx pgx.Tx) (UnmetBlockers, error) {
				return queued(func(take func(UnmetBlockers) error) error {
					return RunWrite(ctx, tx, func(b *WriteBatch) error {
						QueueUnmetBlockersAfterWrites(b, key, take)
						return nil
					})
				})
			})
		},
	}
}

func TestARequestReadsWhatHoldsAnIssueOnAllOfItsBlockers(t *testing.T) {
	t.Parallel()
	system, request := seedUnmetBlockers(t)
	ways := unmetBlockersWays(t, request)
	for _, held := range []struct {
		by, key     string
		every, seen []string
		unseen      bool
	}{
		{by: "an open blocker that is hidden", key: "PUB-11", every: []string{"PRIV-1"}, unseen: true},
		{by: "a done blocker that is hidden", key: "PUB-12"},
		{by: "an open blocker and a hidden one", key: "PUB-13", every: []string{"PRIV-1", "PUB-2"}, seen: []string{"PUB-2"}, unseen: true},
		{by: "an open blocker and a hidden done one", key: "PUB-14", every: []string{"PUB-2"}, seen: []string{"PUB-2"}},
		{by: "a done blocker", key: "PUB-15"},
		{by: "two hidden blockers", key: "PUB-16", every: []string{"PRIV-1", "PRIV-3"}, unseen: true},
		{by: "no blocker", key: "PUB-17"},
	} {
		every := UnmetBlockers{Seen: append([]string{}, held.every...)}
		if got, err := ReadUnmetBlockers(t.Context(), system.Pool, held.key); err != nil || !reflect.DeepEqual(got, every) || got.Hold() != (len(held.every) > 0) {
			t.Errorf("the owner reads %+v of an issue with %s (%v), want %+v", got, held.by, err, every)
		}
		for reader, viewer := range unmetBlockersReaders {
			want := every
			if !slices.Contains(viewer.Sees, "PRIV") {
				want = UnmetBlockers{Seen: append([]string{}, held.seen...), Unseen: held.unseen}
			}
			ctx := WithViewer(t.Context(), viewer)
			for way, read := range ways {
				if got, err := read(ctx, held.key); err != nil || !reflect.DeepEqual(got, want) || got.Hold() != every.Hold() {
					t.Errorf("%s reads %+v of an issue with %s, %s (%v), want %+v", reader, got, held.by, way, err, want)
				}
			}
			var own []string
			if err := request.QueryRow(ctx, `select `+IssueUnmetBlockersOf("$1"), held.key).Scan(&own); err != nil || !slices.Equal(own, want.Seen) {
				t.Errorf("with their own rights %s reads %v of an issue with %s (%v), want %v: no blocker that they don't see", reader, own, held.by, err, want.Seen)
			}
		}
	}
	for reader, viewer := range unmetBlockersReaders {
		for way, read := range ways {
			for key, sees := range map[string]bool{"PRIV-11": slices.Contains(viewer.Sees, "PRIV"), "NONE-1": false} {
				got, err := read(WithViewer(t.Context(), viewer), key)
				if sees && (err != nil || !slices.Equal(got.Seen, []string{"PUB-2"}) || got.Unseen) {
					t.Errorf("%s reads %+v of %s, %s (%v), want PUB-2 alone", reader, got, key, way, err)
				}
				if !sees && (!errors.Is(err, pgx.ErrNoRows) || !reflect.DeepEqual(got, UnmetBlockers{})) {
					t.Errorf("%s reads %+v of %s, %s (%v), want no row", reader, got, key, way, err)
				}
			}
		}
	}
}

func TestABlockerIsJudgedByAMergeThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	system, request := seedUnmetBlockers(t)
	execScript(t, t.Context(), system, "deliver PUB-2 by a merge that lands through a pull request of PRIV-1", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean language sql immutable parallel safe as $$ select true $$;
		insert into workflow_task_slots (issue_key, task_key, task_id, merges, attempt) values ('PUB-2', 'spec#build@1', 'build', true, '11111111-1111-4111-8111-111111111111');
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('PUB-2', '11111111-1111-4111-8111-111111111111', 1, 'build', 'task', 0, 1, 'worker', gen_random_uuid());
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, pull_repository_id, pull_request_id)
			values ('PUB-2', '11111111-1111-4111-8111-111111111111', 1, 'The work.', 'pass', 'commit-0', '{}', 7, 701);
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha, pull_repository_id, pull_request_id) values
			('acme/work', 1, 'commit-0', 'main', 'merged', 'PUB-2', 'commit-1', 7, 701), ('acme/work', 2, 'commit-1', 'main', 'merged', 'PRIV-1', 'commit-2', 7, 702);
		insert into events (issue_key, seq, type, actor, payload, notify) values ('PRIV-1', 1, 'pull_request.finalized', '{"kind":"user","id":"alice"}',
			'{"repository":"acme/work","number":2,"state":"merged","head":"commit-1","merge":"commit-2","base":"main","protected":true}', false);
	`)
	ways := unmetBlockersWays(t, request)
	delivered := func(rights string) {
		t.Helper()
		for reader, viewer := range unmetBlockersReaders {
			for way, read := range ways {
				if got, err := read(WithViewer(t.Context(), viewer), "PUB-14"); err != nil || got.Hold() {
					t.Errorf("%s reads %+v, %s, %s (%v), want that nothing holds the issue: its blocker is delivered", reader, got, way, rights, err)
				}
			}
		}
	}
	withOwnRights := func(viewer Viewer) (own []string, err error) {
		err = request.QueryRow(WithViewer(t.Context(), viewer), `select `+IssueUnmetBlockersOf("$1"), "PUB-14").Scan(&own)
		return own, err
	}
	delivered("with every right of a request")
	for reader, viewer := range unmetBlockersReaders {
		if own, err := withOwnRights(viewer); err != nil || (len(own) == 0) != slices.Contains(viewer.Sees, "PRIV") {
			t.Errorf("with their own rights %s reads %v (%v), want PUB-2 unless they see the issue of the merge", reader, own, err)
		}
	}
	execScript(t, t.Context(), system, "take a request's rights on what the delivery of a blocker is read from", `
		revoke all on workflow_nodes, workflow_run_launches, workflow_run_reports, workflow_task_attempt_inputs, workflow_task_attempts,
			workflow_task_failure_rounds, workflow_task_pull_requests, workflow_task_slots, workflow_tuples from dispatch_app;
	`)
	for reader, viewer := range unmetBlockersReaders {
		if own, err := withOwnRights(viewer); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("with their own rights %s reads %v (%v), want it refused: they may not read the workflow tables", reader, own, err)
		}
	}
	delivered("without a right on the workflow tables")
}

func TestWhatHoldsAnIssueIsReadOnlyUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	_, request := seedUnmetBlockers(t)
	ways := unmetBlockersWays(t, request)
	viewer := WithViewer(t.Context(), unmetBlockersReaders["a limited member"])
	for _, way := range slices.Sorted(maps.Keys(ways)) {
		for _, declared := range []struct {
			rules []ownerrule.Rule
			want  error
		}{{nil, ErrOwnerRuleNotDeclared}, {[]ownerrule.Rule{OwnerReadsIssueInheritance}, ErrOwnerRuleNotDeclared}, {[]ownerrule.Rule{OwnerReadsIssueEligibility}, nil}} {
			got, err := ways[way](WithOwnerRules(viewer, "GET /probe", declared.rules), "PUB-11")
			if !errors.Is(err, declared.want) || got.Unseen != (declared.want == nil) {
				t.Errorf("a route that declares %q reads %+v, %s: %v, want %v", declared.rules, got, way, err, declared.want)
			}
		}
	}
}

func TestAQueryerOfAnUnknownKindMayRunAsARequest(t *testing.T) {
	t.Parallel()
	system, request := seedUnmetBlockers(t)
	ctx := WithViewer(t.Context(), unmetBlockersReaders["a limited member"])
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	server := WithSystemWork(ctx)
	for _, asked := range []struct {
		name string
		ctx  context.Context
		q    Queryer
		want bool
	}{
		{"nothing", ctx, nil, false},
		{"the owner's pool", ctx, system.Pool, false},
		{"the request pool", ctx, request, true},
		{"the server's own work on the request pool", server, request, false},
		{"a transaction of a request", ctx, tx, true},
		{"the server's own work in a transaction of a request", server, tx, true},
		{"a queryer that this package does not know", ctx, struct{ Queryer }{system.Pool}, true},
	} {
		if got := MayRunAsRequest(asked.ctx, asked.q); got != asked.want {
			t.Errorf("%s may run as a request: %t, want %t", asked.name, got, asked.want)
		}
	}
	if err := AsOwnerIn(ctx, tx, OwnerReadsIssueEligibility, func(owner Queryer) error {
		if MayRunAsRequest(ctx, owner) {
			t.Error("a read as the owner may run as a request, want not")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheServersOwnWorkOnTheRequestPoolReadsEveryUnmetBlocker(t *testing.T) {
	t.Parallel()
	_, request := seedUnmetBlockers(t)
	got, err := ReadUnmetBlockers(WithSystemWork(t.Context()), request, "PUB-13")
	if want := (UnmetBlockers{Seen: []string{"PRIV-1", "PUB-2"}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the server reads %+v (%v), want %+v", got, err, want)
	}
}
