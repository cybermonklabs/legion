package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deliveryBindingCategory uint8

const (
	deliveryBindingHashtext deliveryBindingCategory = 1 << iota
	deliveryBindingExtended
	deliveryBindingLower
	deliveryBindingConcat
	deliveryBindingAdvisory
	deliveryBindingOverload
)

type deliveryBindingMode struct {
	name     string
	category deliveryBindingCategory
	setup    string
	contrast string
}

var deliveryBindingModes = []deliveryBindingMode{
	{name: "catalog"},
	{
		name: "hashtext", category: deliveryBindingHashtext,
		setup: `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4
			language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`,
		contrast: `select hashtext('lock-key') <> pg_catalog.hashtext('lock-key')`,
	},
	{
		name: "hashtextextended", category: deliveryBindingExtended,
		setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int8) returns pg_catalog.int8
			language sql immutable as $$ select pg_catalog.hashtextextended($1, $2) # (-1)::pg_catalog.int8 $$`,
		contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
	},
	{
		name: "lower", category: deliveryBindingLower,
		setup: `create function public.lower(pg_catalog.text) returns pg_catalog.text
			language sql immutable as $$ select pg_catalog.textcat(pg_catalog.lower($1), ':public-lower') $$`,
		contrast: `select lower('Example/Repo') <> pg_catalog.lower('Example/Repo')`,
	},
	{
		name: "concatenation", category: deliveryBindingConcat,
		setup: `create function public.lock_binding_textcat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text
			language sql immutable as $$ select pg_catalog.textcat(pg_catalog.textcat($1, '~'), $2) $$;
			create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text,
				function = public.lock_binding_textcat)`,
		contrast: `select ('left'::pg_catalog.text || 'right'::pg_catalog.text) <> pg_catalog.textcat('left', 'right')`,
	},
	{
		name: "advisory", category: deliveryBindingAdvisory,
		setup: `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
			language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
			create function public.pg_advisory_xact_lock_shared(pg_catalog.int8) returns void
			language sql as $$ select pg_catalog.pg_advisory_xact_lock_shared($1 + 1) $$`,
	},
	{
		name: "seed-overload", category: deliveryBindingOverload,
		setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int4) returns pg_catalog.int8
			language sql immutable as $$ select pg_catalog.hashtextextended($1, $2::pg_catalog.int8) # (-1)::pg_catalog.int8 $$`,
		contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
	},
}

func deliveryBindingPool(t *testing.T, mode deliveryBindingMode) *store.Pool {
	t.Helper()
	database := storetest.Open(t)
	if mode.setup == "" {
		return wideTestPool(t, database.Pool)
	}
	if _, err := database.Pool.Exec(t.Context(), mode.setup); err != nil {
		t.Fatalf("create the %s binding: %v", mode.name, err)
	}
	pool := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 16
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
	}).Pool
	if mode.contrast != "" {
		var contrasts bool
		if err := pool.QueryRow(t.Context(), mode.contrast).Scan(&contrasts); err != nil || !contrasts {
			t.Fatalf("the %s binding contrasts with the catalog binding: %t, %v", mode.name, contrasts, err)
		}
	}
	if mode.category == deliveryBindingAdvisory {
		for _, statement := range []string{
			`select pg_advisory_xact_lock(700001::pg_catalog.int8)`,
			`select pg_advisory_xact_lock_shared(700001::pg_catalog.int8)`,
		} {
			tx := beginDeliveryBinding(t, pool)
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
			if got := deliveryBindingKeys(t, tx); !slices.Equal(got, []int64{700002}) {
				t.Fatalf("the public advisory function holds %v, want [700002]", got)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	return pool
}

func beginDeliveryBinding(t *testing.T, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func deliveryBindingKeys(t *testing.T, tx pgx.Tx) []int64 {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select (classid::pg_catalog.int8 << 32) | objid::pg_catalog.int8 as key
		from pg_catalog.pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted and objsubid = 1
		order by key`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

type deliveryBindingOperation func(context.Context, pgx.Tx) error

type deliveryBindingParticipant struct {
	name     string
	category deliveryBindingCategory
	prior    deliveryBindingOperation
	current  deliveryBindingOperation
}

func deliveryBindingSQL(statement string, args ...any) deliveryBindingOperation {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

func priorDeliveryBindingKeys(t *testing.T, pool *store.Pool, operation deliveryBindingOperation) []int64 {
	t.Helper()
	tx := beginDeliveryBinding(t, pool)
	if err := operation(t.Context(), tx); err != nil {
		t.Fatalf("take the earlier lock: %v", err)
	}
	keys := deliveryBindingKeys(t, tx)
	if len(keys) == 0 {
		t.Fatal("the earlier operation took no advisory lock")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return keys
}

func requireDeliveryBindingPair(t *testing.T, pool *store.Pool, hold, wait deliveryBindingParticipant, currentFirst bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wantHeld := priorDeliveryBindingKeys(t, pool, hold.prior)
	wantWait := priorDeliveryBindingKeys(t, pool, wait.prior)
	holdOperation, waitOperation := hold.prior, wait.current
	if currentFirst {
		holdOperation, waitOperation = hold.current, wait.prior
	}
	holder := beginDeliveryBinding(t, pool)
	if err := holdOperation(ctx, holder); err != nil {
		t.Fatalf("hold %s: %v", hold.name, err)
	}
	if got := deliveryBindingKeys(t, holder); !slices.Equal(got, wantHeld) {
		t.Fatalf("%s holds %v, want the earlier keys %v", hold.name, got, wantHeld)
	}
	waitPool, pid := oneConnectionPool(t, pool)
	waiter := beginDeliveryBinding(t, waitPool)
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- waitOperation(ctx, waiter)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		<-exited
		_ = waiter.Rollback(context.Background())
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("%s answered %v while %s still holds the earlier key", wait.name, err, hold.name)
	}
	var matching int
	if err := holder.QueryRow(ctx, `select count(*) from pg_catalog.pg_locks held
		join pg_catalog.pg_locks waiting
		  on (waiting.database, waiting.classid, waiting.objid, waiting.objsubid) =
		     (held.database, held.classid, held.objid, held.objsubid)
		where held.pid = pg_backend_pid() and held.locktype = 'advisory' and held.granted
		  and waiting.pid = $1 and waiting.locktype = 'advisory' and not waiting.granted`, pid).Scan(&matching); err != nil || matching != 1 {
		t.Fatalf("%s waits on %d of %s's advisory identities, %v; want one", wait.name, matching, hold.name, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, wait.name+" after the earlier holder releases", done); err != nil {
		t.Fatal(err)
	}
	if got := deliveryBindingKeys(t, waiter); !slices.Equal(got, wantWait) {
		t.Fatalf("%s acquired %v, want the earlier keys %v", wait.name, got, wantWait)
	}
	if err := waiter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryLockBindingsKeepEarlierParticipantsExcluded(t *testing.T) {
	t.Parallel()
	participants := []deliveryBindingParticipant{
		{
			name: "merged-head CI", category: deliveryBindingHashtext | deliveryBindingLower | deliveryBindingConcat | deliveryBindingAdvisory,
			prior:   deliveryBindingSQL(`select pg_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`, "Example/Repo", "head-7"),
			current: func(ctx context.Context, tx pgx.Tx) error { return lockMergedHeadCI(ctx, tx, "Example/Repo", "head-7") },
		},
		{
			name: "deploy program", category: deliveryBindingExtended | deliveryBindingConcat | deliveryBindingAdvisory | deliveryBindingOverload,
			prior: deliveryBindingSQL(`select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, "Example/Repo", "renderer"),
			current: func(ctx context.Context, tx pgx.Tx) error {
				return lockDeployProgram(ctx, tx, "Example/Repo", "renderer")
			},
		},
		{
			name: "session groups", category: deliveryBindingHashtext | deliveryBindingAdvisory,
			prior: deliveryBindingSQL(`select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`), current: lockSessionGroups,
		},
		{
			name: "window base", category: deliveryBindingExtended | deliveryBindingAdvisory | deliveryBindingOverload,
			prior:   deliveryBindingSQL(`select pg_advisory_xact_lock(hashtextextended($1, 0))`, "merge_window_base:Example/Repo"),
			current: func(ctx context.Context, tx pgx.Tx) error { return lockWindowBase(ctx, tx, "Example/Repo") },
		},
		{
			name: "readiness checks", category: deliveryBindingExtended | deliveryBindingConcat | deliveryBindingAdvisory | deliveryBindingOverload,
			prior: deliveryBindingSQL(`select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-check:' || $1 || ':' || $2, 0))`, "Example/Repo", "head-7"),
			current: func(ctx context.Context, tx pgx.Tx) error {
				return lockReadinessChecks(ctx, tx, "Example/Repo", "head-7")
			},
		},
		{
			name: "readiness policy", category: deliveryBindingExtended | deliveryBindingConcat | deliveryBindingAdvisory | deliveryBindingOverload,
			prior:   deliveryBindingSQL(`select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-policy:' || $1, 0))`, "Example/Repo"),
			current: func(ctx context.Context, tx pgx.Tx) error { return lockReadinessPolicy(ctx, tx, "Example/Repo") },
		},
	}
	for _, mode := range deliveryBindingModes {
		t.Run(mode.name, func(t *testing.T) {
			pool := deliveryBindingPool(t, mode)
			for _, participant := range participants {
				if mode.category != 0 && participant.category&mode.category == 0 {
					continue
				}
				t.Run(participant.name, func(t *testing.T) {
					for _, currentFirst := range []bool{false, true} {
						t.Run(fmt.Sprintf("current-first=%t", currentFirst), func(t *testing.T) {
							requireDeliveryBindingPair(t, pool, participant, participant, currentFirst)
						})
					}
					if participant.name == "readiness policy" {
						reader := deliveryBindingParticipant{
							name: "shared readiness policy", prior: deliveryBindingSQL(`select pg_advisory_xact_lock_shared(hashtextextended('merge-window-readiness-policy:' || $1, 0))`, "Example/Repo"),
							current: func(ctx context.Context, tx pgx.Tx) error { return lockReadinessPolicyShared(ctx, tx, "Example/Repo") },
						}
						for _, currentFirst := range []bool{false, true} {
							t.Run(fmt.Sprintf("writer-before-reader/current-first=%t", currentFirst), func(t *testing.T) {
								requireDeliveryBindingPair(t, pool, participant, reader, currentFirst)
							})
							t.Run(fmt.Sprintf("reader-before-writer/current-first=%t", currentFirst), func(t *testing.T) {
								requireDeliveryBindingPair(t, pool, reader, participant, currentFirst)
							})
						}
					}
				})
			}
		})
	}
}

const priorPullRequestHeadLock = `select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)) from (values ($2::bigint)) pr(number)`

const priorPullRequestHeadsLock = `select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0) as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

const priorPullRequestHeadRowsLock = `select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('pull-request-link-read:' || lower(pr.repo) || '#' || number::text, 0) as key
		from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`

func pullRequestBindingParticipants() []deliveryBindingParticipant {
	return []deliveryBindingParticipant{
		{
			name: "head publication", prior: deliveryBindingSQL(priorPullRequestHeadLock, "Example/Repo", 7),
			current: func(ctx context.Context, tx pgx.Tx) error { return lockHeadLinkReadOf(ctx, tx, "Example/Repo", 7) },
		},
		{
			name: "parking", prior: deliveryBindingSQL(priorPullRequestHeadsLock, "Example/Repo", []int64{19, 7, 11, 7}),
			current: func(ctx context.Context, tx pgx.Tx) error {
				return lockParkableLinkReadsOf(ctx, tx, "Example/Repo", []int64{19, 7, 11, 7})
			},
		},
		{
			name: "stored attribution", prior: deliveryBindingSQL(priorPullRequestHeadRowsLock, []string{"Example/Repo", "Example/Repo", "Example/Repo", "Example/Repo"}, []int{19, 7, 11, 7}),
			current: func(ctx context.Context, tx pgx.Tx) error {
				return lockStoredPullRequestHeads(ctx, tx, []string{"Example/Repo", "Example/Repo", "Example/Repo", "Example/Repo"}, []int{19, 7, 11, 7})
			},
		},
	}
}

func TestPullRequestHeadLockBindingsKeepEarlierWritersExcluded(t *testing.T) {
	t.Parallel()
	participants := pullRequestBindingParticipants()
	for _, mode := range deliveryBindingModes {
		if mode.category == deliveryBindingHashtext {
			continue
		}
		t.Run(mode.name, func(t *testing.T) {
			pool := deliveryBindingPool(t, mode)
			for _, holder := range participants {
				for _, waiter := range participants {
					for _, currentFirst := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s/%s/current-first=%t", holder.name, waiter.name, currentFirst), func(t *testing.T) {
							requireDeliveryBindingPair(t, pool, holder, waiter, currentFirst)
						})
					}
				}
			}
		})
	}
}

func TestPullRequestHeadWritersTakeDistinctKeysInEarlierOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryBindingModes {
		if mode.category == deliveryBindingHashtext {
			continue
		}
		t.Run(mode.name, func(t *testing.T) {
			pool := deliveryBindingPool(t, mode)
			for _, participant := range pullRequestBindingParticipants()[1:] {
				for _, currentFirst := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/current-first=%t", participant.name, currentFirst), func(t *testing.T) {
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						type gate struct {
							key int64
							tx  pgx.Tx
						}
						var gates []gate
						for _, number := range []int64{19, 7, 11} {
							tx := beginDeliveryBinding(t, pool)
							var err error
							if currentFirst {
								err = lockHeadLinkReadOf(ctx, tx, "Example/Repo", int(number))
							} else {
								_, err = tx.Exec(ctx, priorPullRequestHeadLock, "Example/Repo", number)
							}
							if err != nil {
								t.Fatal(err)
							}
							keys := deliveryBindingKeys(t, tx)
							if len(keys) != 1 {
								t.Fatalf("head #%d holds %v, want one key", number, keys)
							}
							gates = append(gates, gate{key: keys[0], tx: tx})
						}
						slices.SortFunc(gates, func(a, b gate) int {
							if a.key < b.key {
								return -1
							}
							if a.key > b.key {
								return 1
							}
							return 0
						})
						waitPool, pid := oneConnectionPool(t, pool)
						waiter := beginDeliveryBinding(t, waitPool)
						op := participant.current
						if currentFirst {
							op = participant.prior
						}
						done := make(chan error, 1)
						exited := make(chan struct{})
						go func() {
							defer close(exited)
							done <- op(ctx, waiter)
						}()
						defer func() {
							cancel()
							for _, gate := range gates {
								_ = gate.tx.Rollback(context.Background())
							}
							<-exited
							_ = waiter.Rollback(context.Background())
						}()
						var want []int64
						for _, gate := range gates {
							if err, early := storetest.WaitForQueuedBehind(t, gate.tx, pid, done); early {
								t.Fatalf("%s answered %v before taking key %d", participant.name, err, gate.key)
							}
							rows, err := gate.tx.Query(ctx, `select (classid::pg_catalog.int8 << 32) | objid::pg_catalog.int8 as key
								from pg_catalog.pg_locks where pid = $1 and locktype = 'advisory' and granted and objsubid = 1 order by key`, pid)
							if err != nil {
								t.Fatal(err)
							}
							got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
							if err != nil || !slices.Equal(got, want) {
								t.Fatalf("%s holds %v before key %d, %v; want only earlier keys %v", participant.name, got, gate.key, err, want)
							}
							if err := gate.tx.Commit(ctx); err != nil {
								t.Fatal(err)
							}
							want = append(want, gate.key)
						}
						if err := testwait.Receive(t, participant.name+" after every earlier key releases", done); err != nil {
							t.Fatal(err)
						}
						if got := deliveryBindingKeys(t, waiter); !slices.Equal(got, want) {
							t.Fatalf("%s holds %v after release, want distinct keys %v", participant.name, got, want)
						}
						if err := waiter.Commit(ctx); err != nil {
							t.Fatal(err)
						}
					})
				}
			}
		})
	}
}
