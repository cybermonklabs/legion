package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Each owner operation checks its rule against the owner rules its context carries
// (WithOwnerRules) before it sends anything: AsOwner, each arm of AsOwnerIn and a write phase's
// owner sections (QueueAsOwner, checked by Send) answer ErrOwnerRuleNotNamed, naming the route and
// the rule, where the rules do not name theirs, and send no statement, the pools traced to show
// it; they run where the rules name it, as the owner under a viewer whose transaction switches; and
// a context that carries no rules checks nothing.
func TestAnOwnerOperationRunsOnlyWhereItsRouteNamesItsRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	var login string
	if err := database.Pool.QueryRow(ctx, `select session_user::text`).Scan(&login); err != nil {
		t.Fatalf("read the test's login: %v", err)
	}
	trips, system, request := tracedPools(t, ctx, database)
	const (
		route              = "GET /api/v2/owner-rule-row"
		rule     OwnerRule = "owner-rule-row"
		outer    OwnerRule = "owner-rule-row-outer"
		probeSQL           = `select current_user::text`
	)
	// seesPublic's transaction switches to the owner for a rule, so a rule that runs reads the
	// login, and one that is refused reads nothing.
	viewed := WithViewer(ctx, seesPublic)
	contexts := map[string]context.Context{
		"rules that name the rule":   WithOwnerRules(viewed, route, []OwnerRule{"another-rule", rule}),
		"rules that name none":       WithOwnerRules(viewed, route, nil),
		"rules that name another":    WithOwnerRules(viewed, route, []OwnerRule{"another-rule"}),
		"no rules, the server's own": viewed,
	}
	refuses := map[string]bool{"rules that name none": true, "rules that name another": true}
	// withOuter is under with outer named beside its rules, where it carries rules, so the section
	// of outer passes and only rule's can be refused.
	withOuter := func(under context.Context) context.Context {
		if rules, ok := under.Value(ownerRulesKey{}).(*ownerRules); ok {
			return WithOwnerRules(under, route, append([]OwnerRule{outer}, rules.rules...))
		}
		return under
	}

	// Each operation runs probeSQL as its rule under under, and answers the role the probe ran as,
	// empty where nothing ran, and the operation's error; runsAs is the role the probe runs as
	// where the operation runs.
	operations := map[string]struct {
		run    func(t *testing.T, under context.Context) (string, error)
		runsAs string
	}{
		"AsOwner": {func(t *testing.T, under context.Context) (string, error) {
			tx := beginOn(t, request, viewed)
			trips.take()
			var user string
			err := AsOwner(under, tx, rule, func(tx pgx.Tx) error { return tx.QueryRow(under, probeSQL).Scan(&user) })
			return user, err
		}, login},
		"AsOwnerIn on a transaction": {func(t *testing.T, under context.Context) (string, error) {
			tx := beginOn(t, request, viewed)
			trips.take()
			var user string
			err := AsOwnerIn(under, tx, rule, func(q Queryer) error { return q.QueryRow(under, probeSQL).Scan(&user) })
			return user, err
		}, login},
		"AsOwnerIn on the request pool": {func(t *testing.T, under context.Context) (string, error) {
			trips.take()
			var user string
			err := AsOwnerIn(under, request, rule, func(q Queryer) error { return q.QueryRow(under, probeSQL).Scan(&user) })
			return user, err
		}, login},
		"AsOwnerIn on a pool that begins a transaction of its own": {func(t *testing.T, under context.Context) (string, error) {
			trips.take()
			var user string
			err := AsOwnerIn(under, system.pool, rule, func(q Queryer) error { return q.QueryRow(under, probeSQL).Scan(&user) })
			return user, err
		}, login},
		"QueueAsOwner": {func(t *testing.T, under context.Context) (string, error) {
			tx := beginOn(t, request, viewed)
			trips.take()
			var user string
			batch := NewWriteBatch(under)
			QueueAsOwner(&batch, rule, func(b *WriteBatch) {
				b.Queue("", probeSQL).QueryRow(func(row pgx.Row) error { return row.Scan(&user) })
			})
			return user, batch.Send(under, tx)
		}, login},
		"QueueAsOwner with the rule's section inside another's": {func(t *testing.T, under context.Context) (string, error) {
			under = withOuter(under)
			tx := beginOn(t, request, viewed)
			trips.take()
			var user string
			batch := NewWriteBatch(under)
			QueueAsOwner(&batch, outer, func(b *WriteBatch) {
				QueueAsOwner(b, rule, func(b *WriteBatch) {
					b.Queue("", probeSQL).QueryRow(func(row pgx.Row) error { return row.Scan(&user) })
				})
			})
			return user, batch.Send(under, tx)
		}, login},
		// A section that queues no statement switches nothing, so the probe queued after it runs as
		// the request role, and runs at all only where the section's rule is named.
		"QueueAsOwner with a section that queues nothing": {func(t *testing.T, under context.Context) (string, error) {
			tx := beginOn(t, request, viewed)
			trips.take()
			var user string
			batch := NewWriteBatch(under)
			QueueAsOwner(&batch, rule, func(*WriteBatch) {})
			batch.Queue("", probeSQL).QueryRow(func(row pgx.Row) error { return row.Scan(&user) })
			return user, batch.Send(under, tx)
		}, requestRole},
	}

	for name, operation := range operations {
		for under, carried := range contexts {
			t.Run(strings.ReplaceAll(name+" under "+under, " ", "_"), func(t *testing.T) {
				user, err := operation.run(t, carried)
				sent := trips.take()
				if refuses[under] {
					var named *ownerRuleNotNamed
					if !errors.Is(err, ErrOwnerRuleNotNamed) || !errors.As(err, &named) {
						t.Fatalf("%s under %s answered %v, want ErrOwnerRuleNotNamed", name, under, err)
					}
					if message := err.Error(); !strings.Contains(message, route) || !strings.Contains(message, string(rule)) {
						t.Errorf("%s's refusal %q names neither its route %q nor its rule %q", name, message, route, rule)
					}
					if user != "" || len(sent) != 0 {
						t.Errorf("%s under %s ran its rule as %q and sent %q, want nothing run and no statement sent", name, under, user, sent)
					}
					return
				}
				if err != nil {
					t.Fatalf("%s under %s: %v", name, under, err)
				}
				if user != operation.runsAs {
					t.Errorf("%s under %s ran its probe as %q, want %s", name, under, user, operation.runsAs)
				}
			})
		}
	}
}

// beginOn opens a transaction on pool under ctx, which the end of t rolls back.
func beginOn(t *testing.T, pool *Pool, ctx context.Context) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}
