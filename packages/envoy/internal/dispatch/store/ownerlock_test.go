package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testwait"
)

type testOwners struct {
	project, issueA, issueB, document Owner
}

func (o testOwners) all() []Owner { return []Owner{o.project, o.issueA, o.issueB, o.document} }

func openOwnerLockStore(t *testing.T) (*Store, testOwners) {
	t.Helper()
	s := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FLT', 'Fleet', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values
			('FLT-1', 1, 'FLT', 'a', 'One', '{}'), ('FLT-2', 2, 'FLT', 'b', 'Two', '{}')`); err != nil {
		t.Fatalf("seed the owners: %v", err)
	}
	var document string
	if err := s.Pool.QueryRow(ctx, `
		insert into artifacts (created_by, kind, name, slug, project_key)
		values ('{}', 'doc', 'Notes', 'notes', 'FLT') returning id::text`).Scan(&document); err != nil {
		t.Fatalf("seed the project document: %v", err)
	}
	return s, testOwners{
		project:  ProjectOwner("FLT"),
		issueA:   IssueOwner("FLT-1"),
		issueB:   IssueOwner("FLT-2"),
		document: ArtifactOwner(document),
	}
}

func ownerRowTable(owner Owner) (table, column string) {
	switch owner.Kind {
	case OwnerArtifact:
		return "artifacts", "id"
	case OwnerIssue:
		return "issues", "key"
	}
	return "projects", "key"
}

func ownerRowHeld(t *testing.T, s *Store, owner Owner) bool {
	t.Helper()
	table, column := ownerRowTable(owner)
	_, err := s.Pool.Exec(t.Context(),
		`select 1 from `+table+` where `+column+`::text = $1 for no key update nowait`, owner.Key)
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return false
	case errors.As(err, &pgErr) && pgErr.Code == "55P03":
		return true
	}
	t.Fatalf("probe the row of %s: %v", owner.LockKey(), err)
	return false
}

func holdOwnerRow(t *testing.T, s *Store, owner Owner) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	table, column := ownerRowTable(owner)
	if _, err := holder.Exec(ctx, `select 1 from `+table+` where `+column+`::text = $1 for no key update`, owner.Key); err != nil {
		t.Fatalf("hold the row of %s: %v", owner.LockKey(), err)
	}
	return holder
}

func TestTheOwnerLockDoesNotTakeTheOwnerRow(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	for _, lock := range []struct {
		name   string
		owners []Owner
		lock   func(tx pgx.Tx) error
	}{
		{"LockOwner", []Owner{owners.issueA}, func(tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", owners.all(), func(tx pgx.Tx) error { return LockOwners(ctx, tx, owners.all()...) }},
		{"LockOwnerAndRead", []Owner{owners.issueA}, func(tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", []Owner{owners.issueB, owners.project}, func(tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.project}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", []Owner{owners.document, owners.issueA}, func(tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.document, owners.issueA)
		}},
		{"TryLockOwners", []Owner{owners.issueB, owners.document}, func(tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.issueB, owners.document)
			if err == nil && len(taken) != 2 {
				err = fmt.Errorf("took %v, want both owners", lockKeys(taken))
			}
			return err
		}},
	} {
		t.Run(lock.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := lock.lock(tx); err != nil {
				t.Fatal(err)
			}
			for _, owner := range owners.all() {
				if ownerRowHeld(t, s, owner) {
					t.Errorf("%s of %v holds the row of %s, want no row lock", lock.name, lockKeys(lock.owners), owner.LockKey())
				}
			}
		})
	}
}

func TestTheReadTheOwnerLockGuardsDoesNotWaitOnTheOwnerRow(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	holder := holdOwnerRow(t, s, owners.issueA)
	if _, err := holder.Exec(ctx, `update issues set title = 'Uncommitted title' where key = $1`, owners.issueA.Key); err != nil {
		t.Fatal(err)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '1ms'`); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if title != "One" {
		t.Errorf("the guarded read answered %q, want One", title)
	}
}

func TestTryLockOwnersDoesNotSkipAnOwnerWhoseRowIsHeld(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := t.Context()
	holdOwnerRow(t, s, owners.issueA)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	taken, err := TryLockOwners(ctx, tx, owners.issueA, owners.issueB, owners.document)
	if err != nil {
		t.Fatal(err)
	}
	want := []Owner{owners.issueA, owners.issueB, owners.document}
	if !slices.Equal(taken, want) {
		t.Errorf("TryLockOwners took %v, want %v", lockKeys(taken), lockKeys(want))
	}
	for _, owner := range []Owner{owners.issueB, owners.document} {
		if ownerRowHeld(t, s, owner) {
			t.Errorf("the row of %s is held, want it unlocked", owner.LockKey())
		}
	}
}

func ownerLockHeldElsewhere(t *testing.T, s *Store, owner Owner) bool {
	t.Helper()
	taken, err := TryLockOwners(t.Context(), s.Pool, owner)
	if err != nil {
		t.Fatalf("try the lock of %s: %v", owner.LockKey(), err)
	}
	return len(taken) == 0
}

type takeLog struct {
	t      *testing.T
	s      *Store
	probed Owner
	lines  []string
}

const (
	loggedTake = 41
	loggedMark = 3
)

func (l *takeLog) log(line string) {
	state := "free"
	if ownerLockHeldElsewhere(l.t, l.s, l.probed) {
		state = "held"
	}
	l.lines = append(l.lines, line+" "+state)
}

func (l *takeLog) OwnerLockTaking() int {
	l.log("taking")
	return loggedTake
}

func (l *takeLog) OwnerLockTaken(take int, held bool) {
	l.log(fmt.Sprintf("taken %d held=%t", take, held))
}

func (l *takeLog) OwnerLockSavepoint() int {
	l.log("savepoint")
	return loggedMark
}

func (l *takeLog) OwnerLocksRolledBack(mark int) {
	l.log(fmt.Sprintf("rolled back %d", mark))
}

// Each take of an owner lock tells the observer its context carries before its statement runs,
// while the lock is still free, and once the statement has returned holding it.
func TestAnOwnerLockTakeReportsToItsContextsObserverBeforeAndAfterItsStatement(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	for _, take := range []struct {
		name   string
		probed Owner
		lock   func(ctx context.Context, tx pgx.Tx) error
	}{
		{"LockOwner", owners.issueA, func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners.issueA) }},
		{"LockOwners", owners.issueB, func(ctx context.Context, tx pgx.Tx) error {
			return LockOwners(ctx, tx, owners.issueB, owners.project)
		}},
		{"LockOwnerAndRead", owners.issueA, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select title from issues where key = $1`, []any{owners.issueA.Key}, &title)
		}},
		{"LockOwnersAndRead", owners.document, func(ctx context.Context, tx pgx.Tx) error {
			var title string
			return LockOwnersAndRead(ctx, tx, []Owner{owners.issueB, owners.document}, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		}},
		{"LockOwnersShared", owners.project, func(ctx context.Context, tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.project, owners.issueA)
		}},
		{"TryLockOwners", owners.document, func(ctx context.Context, tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.document)
			if err == nil && len(taken) != 1 {
				err = fmt.Errorf("took %v, want %s", lockKeys(taken), owners.document.LockKey())
			}
			return err
		}},
	} {
		t.Run(take.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			log := &takeLog{t: t, s: s, probed: take.probed}
			if err := take.lock(WithOwnerLockObserver(t.Context(), log), tx); err != nil {
				t.Fatal(err)
			}
			want := []string{"taking free", fmt.Sprintf("taken %d held=true held", loggedTake)}
			if !slices.Equal(log.lines, want) {
				t.Errorf("%s told its observer %q, want %q", take.name, log.lines, want)
			}
		})
	}
}

// A take whose statement returns holding no lock, a try of a lock another transaction holds or a
// take that fails waiting for one, tells its observer that it holds none.
func TestAnOwnerLockTakeHoldingNoneTellsItsObserver(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	holder, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := LockOwner(t.Context(), holder, owners.issueB); err != nil {
		t.Fatal(err)
	}
	for _, take := range []struct {
		name string
		lock func(ctx context.Context, tx pgx.Tx) error
	}{
		{"a try taking none", func(ctx context.Context, tx pgx.Tx) error {
			taken, err := TryLockOwners(ctx, tx, owners.issueB)
			if err == nil && len(taken) != 0 {
				err = fmt.Errorf("took %v, want none", lockKeys(taken))
			}
			return err
		}},
		{"a take that fails waiting", func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local lock_timeout = '20ms'`); err != nil {
				return err
			}
			if err := LockOwner(ctx, tx, owners.issueB); err == nil {
				return errors.New("took the lock another transaction holds")
			}
			return nil
		}},
	} {
		t.Run(take.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			log := &takeLog{t: t, s: s, probed: owners.issueB}
			if err := take.lock(WithOwnerLockObserver(t.Context(), log), tx); err != nil {
				t.Fatal(err)
			}
			want := []string{"taking held", fmt.Sprintf("taken %d held=false held", loggedTake)}
			if !slices.Equal(log.lines, want) {
				t.Errorf("%s told its observer %q, want %q", take.name, log.lines, want)
			}
		})
	}
}

// A rollback to a savepoint begun through BeginSavepoint tells the observer, with the savepoint's
// mark, once the locks taken under it are free; a savepoint released hands its locks to the
// transaction and tells nothing, nor does a rollback after that release.
func TestARollbackToASavepointTellsTheObserverItsLocksAreFree(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	tx, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	takeUnder := func(owner Owner, end func(ctx context.Context, savepoint pgx.Tx) error) []string {
		t.Helper()
		log := &takeLog{t: t, s: s, probed: owner}
		ctx := WithOwnerLockObserver(t.Context(), log)
		savepoint, err := BeginSavepoint(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if err := LockOwner(ctx, savepoint, owner); err != nil {
			t.Fatal(err)
		}
		if err := end(ctx, savepoint); err != nil {
			t.Fatal(err)
		}
		return log.lines
	}
	rolledBack := takeUnder(owners.issueA, func(ctx context.Context, savepoint pgx.Tx) error { return savepoint.Rollback(ctx) })
	taken := fmt.Sprintf("taken %d held=true held", loggedTake)
	if want := []string{"savepoint free", "taking free", taken, fmt.Sprintf("rolled back %d free", loggedMark)}; !slices.Equal(rolledBack, want) {
		t.Errorf("a take under a savepoint rolled back told its observer %q, want %q", rolledBack, want)
	}
	released := takeUnder(owners.issueB, func(ctx context.Context, savepoint pgx.Tx) error {
		if err := savepoint.Commit(ctx); err != nil {
			return err
		}
		if err := savepoint.Rollback(ctx); !errors.Is(err, pgx.ErrTxClosed) {
			return fmt.Errorf("a rollback after the release answered %v, want %v", err, pgx.ErrTxClosed)
		}
		return nil
	})
	if want := []string{"savepoint free", "taking free", taken}; !slices.Equal(released, want) {
		t.Errorf("a take under a savepoint released told its observer %q, want %q", released, want)
	}
	if !ownerLockHeldElsewhere(t, s, owners.issueB) {
		t.Errorf("the transaction let go of %s once the savepoint it was taken under was released", owners.issueB.LockKey())
	}
}

func TestConcurrentMultiOwnerWritersLoseNoUpdatesAndNeverDeadlock(t *testing.T) {
	t.Parallel()
	database, owners := openOwnerLockStore(t)
	ctx := testwait.Context(t)
	all := owners.all()
	const (
		rounds  = 300
		workers = 4
	)
	random := rand.New(rand.NewPCG(1, 7))
	before := make(map[Owner]int, len(all))
	read := func(owner Owner) int {
		table, column := ownerRowTable(owner)
		var sequence int
		if err := database.Pool.QueryRow(ctx, `select last_seq from `+table+` where `+column+`::text = $1`, owner.Key).Scan(&sequence); err != nil {
			t.Fatalf("read sequence of %s: %v", owner.LockKey(), err)
		}
		return sequence
	}
	for _, owner := range all {
		before[owner] = read(owner)
	}
	expected := make(map[Owner]int, len(all))
	commits := [workers]int{}
	participated := [workers]map[Owner]int{}
	sizes := [workers][3]int{}
	type writerResult struct {
		worker int
		err    error
	}
	for worker := range workers {
		participated[worker] = map[Owner]int{}
	}
	var active pgx.Tx
	defer func() {
		if active != nil {
			_ = active.Rollback(context.Background())
		}
	}()
	for round := range rounds {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		active = holder
		if err := LockOwners(ctx, holder, all...); err != nil {
			_ = holder.Rollback(ctx)
			t.Fatal(err)
		}
		entered := make(chan int32, workers)
		answers := make(chan writerResult, workers)
		sets := [workers][]Owner{}
		for worker := range workers {
			common := all[round%len(all)]
			others := slices.DeleteFunc(slices.Clone(all), func(owner Owner) bool { return owner == common })
			random.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
			size := 2 + (round+worker)%3
			set := append([]Owner{common}, others[:size-1]...)
			sets[worker] = set
			sizes[worker][size-2]++
			lockOrder := slices.Clone(set)
			writeOrder := slices.Clone(set)
			random.Shuffle(len(lockOrder), func(i, j int) { lockOrder[i], lockOrder[j] = lockOrder[j], lockOrder[i] })
			random.Shuffle(len(writeOrder), func(i, j int) { writeOrder[i], writeOrder[j] = writeOrder[j], writeOrder[i] })
			go func() {
				err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					entered <- int32(tx.Conn().PgConn().PID())
					seen := make([]int, len(writeOrder))
					readFrom := 0
					if worker < 2 {
						if err := LockOwners(ctx, tx, lockOrder...); err != nil {
							return err
						}
					} else {
						table, column := ownerRowTable(writeOrder[0])
						if err := LockOwnersAndRead(ctx, tx, lockOrder,
							`select last_seq from `+table+` where `+column+`::text = $1`,
							[]any{writeOrder[0].Key}, &seen[0]); err != nil {
							return err
						}
						readFrom = 1
					}
					for index := readFrom; index < len(writeOrder); index++ {
						owner := writeOrder[index]
						table, column := ownerRowTable(owner)
						if err := tx.QueryRow(ctx, `select last_seq from `+table+` where `+column+`::text = $1`, owner.Key).Scan(&seen[index]); err != nil {
							return err
						}
					}
					for index, owner := range writeOrder {
						table, column := ownerRowTable(owner)
						if _, err := tx.Exec(ctx, `update `+table+` set last_seq = $2 where `+column+`::text = $1`, owner.Key, seen[index]+1); err != nil {
							return err
						}
					}
					return nil
				})
				answers <- writerResult{worker, err}
			}()
		}
		pids := make([]int32, workers)
		for index := range pids {
			pids[index] = testwait.Receive(t, "each multi-owner writer to begin", entered)
		}
		var early []writerResult
		queued := testwait.Until(t, fmt.Sprintf("round %d: all four writers to queue behind the owner locks, or finish", round), func() (int, bool) {
			for {
				select {
				case result := <-answers:
					early = append(early, result)
				default:
					var count int
					if err := holder.QueryRow(ctx, waitingBehind("pg_backend_pid()")+`
						select count(distinct pid) from waiting where pid = any($1::integer[])
					`, pids).Scan(&count); err != nil {
						t.Fatal(err)
					}
					return count, count == workers || len(early) != 0
				}
			}
		})
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		active = nil
		results := early
		for len(results) < workers {
			results = append(results, testwait.Receive(t, "each overlapping writer to finish its round", answers))
		}
		for _, result := range results {
			if result.err != nil {
				t.Errorf("worker %d round %d: %v", result.worker, round, result.err)
				continue
			}
			commits[result.worker]++
			for _, owner := range sets[result.worker] {
				expected[owner]++
				participated[result.worker][owner]++
			}
		}
		if queued != workers || t.Failed() {
			for _, owner := range all {
				if after := read(owner); after != before[owner]+expected[owner] {
					t.Errorf("%s lost updates: got %d, want %d", owner.LockKey(), after, before[owner]+expected[owner])
				}
			}
			t.Fatalf("round %d: %d of four writers queued behind the owner locks", round, queued)
		}
	}
	for worker := range workers {
		if commits[worker] != rounds || sizes[worker] != [3]int{100, 100, 100} {
			t.Errorf("worker %d: %d commits, subset sizes %v; want 300 commits and 100 of each size", worker, commits[worker], sizes[worker])
		}
		for _, owner := range all {
			if participated[worker][owner] == 0 {
				t.Errorf("worker %d never updated %s", worker, owner.LockKey())
			}
		}
	}
	t.Logf("%d rounds of four writers, with direct/direct, direct/guarded and guarded/guarded pairings; commits %v; subset sizes %v", rounds, commits, sizes)
	for _, owner := range all {
		if after := read(owner); after != before[owner]+expected[owner] || expected[owner] == 0 {
			t.Errorf("%s sequence = %d after %d committed increments from %d",
				owner.LockKey(), after, expected[owner], before[owner])
		}
	}
}
