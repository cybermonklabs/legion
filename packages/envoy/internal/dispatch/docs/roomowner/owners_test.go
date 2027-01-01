package roomowner_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

const (
	self  = "aaaaaaaa-0000-4000-8000-000000000001"
	other = "bbbbbbbb-0000-4000-8000-000000000002"
	third = "cccccccc-0000-4000-8000-000000000003"
)

var errGone = fmt.Errorf("probe: %w", roombus.ErrOwnerGone)

type row struct {
	Owner      string
	Fence      int64
	Generation int64
	Head       int64
}

func createDocuments(t *testing.T, database *store.Store, count int) []string {
	t.Helper()
	ctx := testwait.Context(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("create the documents' issue: %v", err)
		}
	}
	rows, err := database.Pool.Query(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select 'DOC-1', 'DOC', 'document-' || number, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'
		from generate_series(1, $1) as number
		returning id::text
	`, count)
	if err != nil {
		t.Fatalf("create the documents: %v", err)
	}
	rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("create the documents: %v", err)
	}
	return rooms
}

func putRow(t *testing.T, database *store.Store, room string, stands row) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `
		insert into doc_room_state (artifact_id, owner, owner_fence, generation, head)
		values ($1::uuid, nullif($2::text, '')::uuid, $3, $4, $5)
	`, room, stands.Owner, stands.Fence, stands.Generation, stands.Head); err != nil {
		t.Fatalf("write the room state row of %s: %v", room, err)
	}
}

func readRow(t *testing.T, database *store.Store, room string) (row, bool) {
	t.Helper()
	var stands row
	err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(owner::text, ''), owner_fence, generation, head
		from doc_room_state where artifact_id = $1::uuid
	`, room).Scan(&stands.Owner, &stands.Fence, &stands.Generation, &stands.Head)
	if errors.Is(err, pgx.ErrNoRows) {
		return row{}, false
	}
	if err != nil {
		t.Fatalf("read the room state row of %s: %v", room, err)
	}
	return stands, true
}

func requireRow(t *testing.T, database *store.Store, room string, want row, after string) {
	t.Helper()
	got, stands := readRow(t, database, room)
	if !stands {
		t.Fatalf("after %s: document %s has no room state row, want %+v", after, room, want)
	}
	if got != want {
		t.Fatalf("after %s: the room state row of %s is %+v, want %+v", after, room, got, want)
	}
}

func standingOf(t *testing.T, database *store.Store, room string) roomowner.Standing {
	t.Helper()
	stands, _ := readRow(t, database, room)
	return roomowner.Standing{Room: room, Owner: stands.Owner, Fence: stands.Fence}
}

func answering(answer error) func(context.Context, string) error {
	return func(context.Context, string) error { return answer }
}

func judge(t *testing.T, owners *roomowner.Owners, database *store.Store, room string) roomowner.Claim {
	t.Helper()
	claim, err := owners.Judge(testwait.Context(t), database.Pool, room)
	if err != nil {
		t.Fatalf("judge document %s: %v", room, err)
	}
	return claim
}

func take(t *testing.T, owners *roomowner.Owners, database *store.Store, room string) roomowner.Held {
	t.Helper()
	held, err := owners.Take(testwait.Context(t), database.Pool, judge(t, owners, database, room))
	if err != nil {
		t.Fatalf("take document %s: %v", room, err)
	}
	return held
}

func begin(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func rollback(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("roll back: %v", err)
	}
}

func check(t *testing.T, owners *roomowner.Owners, database *store.Store, held roomowner.Held) error {
	t.Helper()
	tx := begin(t, database)
	defer rollback(t, tx)
	return owners.Check(testwait.Context(t), tx, held)
}

func appendTo(t *testing.T, tx pgx.Tx, room string) {
	t.Helper()
	if _, err := tx.Exec(testwait.Context(t), `update doc_room_state set head = head + 1 where artifact_id = $1::uuid`, room); err != nil {
		t.Fatalf("move the head of %s: %v", room, err)
	}
}

func TestOnlyAGoneOwnerIsReplaced(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const takenByAThird = `update doc_room_state set owner = '` + third + `', owner_fence = owner_fence + 1 where artifact_id = $1::uuid`
	cases := []struct {
		name   string
		stands *row
		answer error
		during string
		asked  int
		judged error
		taken  error
		want   row
	}{
		{name: "no row", want: row{self, 1, 0, 0}},
		{name: "no owner", stands: &row{"", 4, 3, 7}, want: row{self, 5, 3, 7}},
		{name: "self", stands: &row{self, 4, 3, 7}, want: row{self, 4, 3, 7}},
		{name: "live", stands: &row{other, 4, 3, 7}, asked: 1, judged: roomowner.ErrOwnedElsewhere, want: row{other, 4, 3, 7}},
		{name: "gone", stands: &row{other, 4, 3, 7}, answer: errGone, asked: 1, want: row{self, 5, 3, 7}},
		{name: "silent", stands: &row{other, 4, 3, 7}, answer: context.DeadlineExceeded, asked: 1, judged: roomowner.ErrOwnedElsewhere, want: row{other, 4, 3, 7}},
		{name: "refusing", stands: &row{other, 4, 3, 7}, answer: roombus.ErrRefused, asked: 1, judged: roomowner.ErrOwnedElsewhere, want: row{other, 4, 3, 7}},
		{
			name: "taken since the read", stands: &row{other, 4, 3, 7}, answer: errGone, during: takenByAThird,
			asked: 1, taken: roomowner.ErrFenced, want: row{third, 5, 3, 7},
		},
		{
			name: "given up since the read", stands: &row{other, 4, 3, 7}, answer: errGone,
			during: `update doc_room_state set owner = null where artifact_id = $1::uuid`,
			asked:  1, taken: roomowner.ErrFenced, want: row{"", 4, 3, 7},
		},
		{
			name: "appended to since the read", stands: &row{other, 4, 3, 7}, answer: errGone,
			during: `update doc_room_state set head = 8 where artifact_id = $1::uuid`,
			asked:  1, want: row{self, 5, 3, 8},
		},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			if c.stands != nil {
				putRow(t, database, room, *c.stands)
			}
			var asked []string
			owners := roomowner.New(self, func(ctx context.Context, process string) error {
				asked = append(asked, process)
				if c.during != "" {
					if _, err := database.Pool.Exec(ctx, c.during, room); err != nil {
						t.Errorf("change the row during the probe: %v", err)
					}
				}
				return c.answer
			})
			claim, err := owners.Judge(ctx, database.Pool, room)
			if !errors.Is(err, c.judged) {
				t.Fatalf("Judge answered %v, want %v", err, c.judged)
			}
			if c.judged != nil && c.answer != nil && !errors.Is(err, c.answer) {
				t.Errorf("Judge answered %v, which hides the probe's %v", err, c.answer)
			}
			if want := slices.Repeat([]string{other}, c.asked); !slices.Equal(asked, want) {
				t.Fatalf("Judge probed %v, want %v", asked, want)
			}
			if c.judged == nil {
				if _, err := owners.Take(ctx, database.Pool, claim); !errors.Is(err, c.taken) {
					t.Fatalf("Take answered %v, want %v", err, c.taken)
				}
			}
			requireRow(t, database, room, c.want, "the take")

			if err := owners.ReleaseAll(ctx, database.Pool); err != nil {
				t.Fatalf("give up every document: %v", err)
			}
			given := c.want
			if c.judged == nil && c.taken == nil {
				given.Owner = ""
			}
			requireRow(t, database, room, given, "the give-up")
		})
	}
}

func TestATakeOpensNoRowForADocumentThatIsGone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	owners := roomowner.New(self, answering(errGone))
	room := uuid.NewString()
	if _, err := owners.Take(testwait.Context(t), database.Pool, judge(t, owners, database, room)); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Take of a document with no artifact answered %v, want %v", err, roomowner.ErrFenced)
	}
	if stands, found := readRow(t, database, room); found {
		t.Fatalf("Take opened the row %+v for a document with no artifact", stands)
	}
}

func TestATakePassesOverALockedRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	putRow(t, database, room, row{"", 2, 1, 5})
	owners := roomowner.New(self, answering(errGone))
	claim := judge(t, owners, database, room)
	appending := begin(t, database)
	appendTo(t, appending, room)
	if _, err := owners.Take(ctx, database.Pool, claim); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Take of a locked row answered %v, want %v", err, roomowner.ErrFenced)
	}
	commit(t, appending)
	if _, err := owners.Take(ctx, database.Pool, claim); err != nil {
		t.Fatalf("Take once the append had committed: %v", err)
	}
	requireRow(t, database, room, row{self, 3, 1, 6}, "the append and the take")
}

func TestAFormerOwnerIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	answers := map[string]error{self: errGone}
	probe := func(_ context.Context, process string) error { return answers[process] }
	former, next := roomowner.New(self, probe), roomowner.New(other, probe)

	first := take(t, former, database, room)
	if err := check(t, former, database, first); err != nil {
		t.Fatalf("Check of the current owner: %v", err)
	}
	second := take(t, next, database, room)
	if err := check(t, former, database, first); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Check of the former owner answered %v, want %v", err, roomowner.ErrFenced)
	}
	if err := check(t, next, database, second); err != nil {
		t.Fatalf("Check of the next owner: %v", err)
	}
	if _, err := former.Judge(ctx, database.Pool, room); !errors.Is(err, roomowner.ErrOwnedElsewhere) {
		t.Fatalf("the former owner's Judge answered %v while the next one answers, want %v", err, roomowner.ErrOwnedElsewhere)
	}
	if err := former.ReleaseAll(ctx, database.Pool); err != nil {
		t.Fatalf("the former owner gives up every document: %v", err)
	}
	requireRow(t, database, room, row{other, 2, 0, 0}, "the former owner's give-up")

	answers[other] = errGone
	returned := roomowner.New(self, probe)
	third := take(t, returned, database, room)
	if err := check(t, returned, database, first); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Check of the same process's earlier ownership answered %v, want %v", err, roomowner.ErrFenced)
	}
	if err := check(t, returned, database, third); err != nil {
		t.Fatalf("Check of the retaken document: %v", err)
	}
}

func TestAnOwnershipStandsUntilItsTransactionEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name   string
		stands row
		hold   func(ctx context.Context, tx pgx.Tx, owners *roomowner.Owners, claim roomowner.Claim, held roomowner.Held) error
		end    func(t *testing.T, tx pgx.Tx)
		after  error
		want   row
	}{
		{
			name: "a check", stands: row{self, 4, 3, 7},
			hold: func(ctx context.Context, tx pgx.Tx, owners *roomowner.Owners, _ roomowner.Claim, held roomowner.Held) error {
				return owners.Check(ctx, tx, held)
			},
			end: commit, want: row{other, 5, 3, 7},
		},
		{
			name: "a take of its own document", stands: row{self, 4, 3, 7},
			hold: takeIn, end: commit, want: row{other, 5, 3, 7},
		},
		{
			name: "a take that commits", stands: row{"", 4, 3, 7},
			hold: takeIn, end: commit, after: roomowner.ErrFenced, want: row{self, 5, 3, 7},
		},
		{
			name: "a take that rolls back", stands: row{"", 4, 3, 7},
			hold: takeIn, end: rollback, want: row{other, 5, 3, 7},
		},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			putRow(t, database, room, c.stands)
			owners, next := roomowner.New(self, answering(errGone)), roomowner.New(other, answering(errGone))
			claim := judge(t, owners, database, room)
			var held roomowner.Held
			if c.stands.Owner == self {
				held = take(t, owners, database, room)
			}
			rival := judge(t, next, database, room)

			tx := begin(t, database)
			if err := c.hold(ctx, tx, owners, claim, held); err != nil {
				t.Fatalf("hold the document in a transaction: %v", err)
			}
			if _, err := next.Take(ctx, database.Pool, rival); !errors.Is(err, roomowner.ErrFenced) {
				t.Fatalf("a rival's Take answered %v while the transaction was open, want %v", err, roomowner.ErrFenced)
			}
			c.end(t, tx)
			if _, err := next.Take(ctx, database.Pool, rival); !errors.Is(err, c.after) {
				t.Fatalf("a rival's Take answered %v once the transaction had ended, want %v", err, c.after)
			}
			requireRow(t, database, room, c.want, "both takes")
		})
	}
}

func takeIn(ctx context.Context, tx pgx.Tx, owners *roomowner.Owners, claim roomowner.Claim, _ roomowner.Held) error {
	_, err := owners.Take(ctx, tx, claim)
	return err
}

func TestOneOfSeveralTakersWins(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name   string
		stands *row
		fence  int64
	}{
		{name: "no row", fence: 1},
		{name: "no owner", stands: &row{"", 4, 3, 7}, fence: 5},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			if c.stands != nil {
				putRow(t, database, room, *c.stands)
			}
			type taker struct {
				process string
				err     error
			}
			const takers = 8
			start, ended := make(chan struct{}), make(chan taker, takers)
			for range takers {
				process := uuid.NewString()
				owners := roomowner.New(process, answering(nil))
				claim := judge(t, owners, database, room)
				go func() {
					<-start
					_, err := owners.Take(ctx, database.Pool, claim)
					ended <- taker{process, err}
				}()
			}
			close(start)
			var winners []string
			for range takers {
				got := testwait.Receive(t, "a taker's answer", ended)
				if got.err == nil {
					winners = append(winners, got.process)
				} else if !errors.Is(got.err, roomowner.ErrFenced) {
					t.Errorf("a losing Take answered %v, want %v", got.err, roomowner.ErrFenced)
				}
			}
			stands, _ := readRow(t, database, room)
			if len(winners) != 1 || stands.Owner != winners[0] || stands.Fence != c.fence {
				t.Fatalf("%d takers won (%v) and the row is %+v, want one winner, named by the row at fence %d", len(winners), winners, stands, c.fence)
			}
		})
	}
}

func TestKeepTakesTheFreeAndGivesUpTheUnused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, rooms := testwait.Context(t), createDocuments(t, database, 8)
	noRow, noOwner, gone, alsoGone, live, adopted, left, compacting := rooms[0], rooms[1], rooms[2], rooms[3], rooms[4], rooms[5], rooms[6], rooms[7]
	putRow(t, database, noOwner, row{"", 4, 3, 7})
	putRow(t, database, gone, row{other, 4, 3, 7})
	putRow(t, database, alsoGone, row{other, 6, 3, 7})
	putRow(t, database, live, row{third, 4, 3, 7})
	putRow(t, database, adopted, row{self, 4, 3, 7})
	asked := make(map[string]int)
	owners := roomowner.New(self, func(_ context.Context, process string) error {
		asked[process]++
		if process == other {
			return errGone
		}
		return nil
	})
	take(t, owners, database, left)
	take(t, owners, database, compacting)

	var resident []roomowner.Standing
	for _, room := range []string{noRow, noOwner, gone, alsoGone, live, adopted} {
		resident = append(resident, standingOf(t, database, room))
	}
	taken, err := owners.Keep(ctx, database.Pool, resident, func(room string) bool { return room == compacting })
	if err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if want := []string{noRow, noOwner, gone, alsoGone}; !slices.Equal(taken, want) {
		t.Fatalf("Keep took %v, want %v", taken, want)
	}
	if asked[other] != 1 || asked[third] != 1 || len(asked) != 2 {
		t.Fatalf("Keep probed %v, want one probe for each of the two other owners", asked)
	}
	for _, kept := range []struct {
		room string
		want row
	}{
		{noRow, row{self, 1, 0, 0}},
		{noOwner, row{self, 5, 3, 7}},
		{gone, row{self, 5, 3, 7}},
		{alsoGone, row{self, 7, 3, 7}},
		{live, row{third, 4, 3, 7}},
		{adopted, row{self, 4, 3, 7}},
		{left, row{"", 1, 0, 0}},
		{compacting, row{self, 1, 0, 0}},
	} {
		requireRow(t, database, kept.room, kept.want, "the first pass")
	}

	if taken, err = owners.Keep(ctx, database.Pool, nil, func(string) bool { return false }); err != nil || len(taken) != 0 {
		t.Fatalf("Keep of no resident document took %v and answered %v", taken, err)
	}
	for _, room := range rooms {
		want := ""
		if room == live {
			want = third
		}
		if stands, _ := readRow(t, database, room); stands.Owner != want {
			t.Errorf("after the last pass document %s names owner %q, want %q", room, stands.Owner, want)
		}
	}
}

func TestKeepGivesUpAnOpenDocumentLater(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	idle := func(string) bool { return false }
	cases := []struct {
		name  string
		open  func(t *testing.T, tx pgx.Tx, owners *roomowner.Owners, room string)
		fence int64
		head  int64
	}{
		{
			name: "an append holds the row",
			open: func(t *testing.T, tx pgx.Tx, owners *roomowner.Owners, room string) {
				take(t, owners, database, room)
				appendTo(t, tx, room)
			},
			fence: 5, head: 8,
		},
		{
			name: "the take has not committed",
			open: func(t *testing.T, tx pgx.Tx, owners *roomowner.Owners, room string) {
				if _, err := owners.Take(testwait.Context(t), tx, judge(t, owners, database, room)); err != nil {
					t.Fatalf("take the document in a transaction: %v", err)
				}
			},
			fence: 5, head: 7,
		},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			putRow(t, database, room, row{"", 4, 3, 7})
			owners := roomowner.New(self, answering(errGone))
			tx := begin(t, database)
			c.open(t, tx, owners, room)
			if _, err := owners.Keep(ctx, database.Pool, nil, idle); err != nil {
				t.Fatalf("Keep while the row was locked: %v", err)
			}
			commit(t, tx)
			requireRow(t, database, room, row{self, c.fence, 3, c.head}, "the pass that met the lock")
			if _, err := owners.Keep(ctx, database.Pool, nil, idle); err != nil {
				t.Fatalf("Keep once the row was free: %v", err)
			}
			requireRow(t, database, room, row{"", c.fence, 3, c.head}, "the next pass")
		})
	}
}

func TestKeepGoesOnPastAFailedDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocuments(t, database, 1)[0]
	owners := roomowner.New(self, answering(errGone))
	taken, err := owners.Keep(testwait.Context(t), database.Pool,
		[]roomowner.Standing{{Room: "not a document"}, standingOf(t, database, room)}, func(string) bool { return false })
	if err == nil {
		t.Error("Keep hid a statement that the database refused")
	}
	if !slices.Equal(taken, []string{room}) {
		t.Fatalf("Keep took %v, want %v", taken, []string{room})
	}
}

func TestAReadAsksNoProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rooms := createDocuments(t, database, 3)
	putRow(t, database, rooms[1], row{"", 4, 3, 7})
	putRow(t, database, rooms[2], row{other, 5, 3, 7})
	for i, want := range []roomowner.Standing{
		{Room: rooms[0]},
		{Room: rooms[1], Fence: 4},
		{Room: rooms[2], Owner: other, Fence: 5},
	} {
		got, err := roomowner.Read(testwait.Context(t), database.Pool, rooms[i])
		if err != nil || got != want {
			t.Errorf("Read answered (%+v, %v), want %+v", got, err, want)
		}
	}
}

func TestAProcessKnowsWhatItOwns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	answer := errGone
	owners := roomowner.New(self, func(context.Context, string) error { return answer })
	next := roomowner.New(other, answering(errGone))
	requireOwns := func(want bool, when string) {
		t.Helper()
		if got := owners.Owns(room); got != want {
			t.Fatalf("%s: Owns answered %t, want %t", when, got, want)
		}
	}
	requireOwns(false, "before the take")
	held := take(t, owners, database, room)
	requireOwns(true, "after the take")
	take(t, next, database, room)
	if err := check(t, owners, database, held); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Check of the former owner answered %v, want %v", err, roomowner.ErrFenced)
	}
	requireOwns(false, "after a refused check")
	take(t, owners, database, room)
	requireOwns(true, "after the document was taken back")
	if err := owners.Release(ctx, database.Pool, room); err != nil {
		t.Fatalf("give up the document: %v", err)
	}
	requireOwns(false, "after the give-up")

	take(t, owners, database, room)
	take(t, next, database, room)
	answer = nil
	if _, err := owners.Keep(ctx, database.Pool, []roomowner.Standing{standingOf(t, database, room)}, func(string) bool { return true }); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	requireOwns(false, "after a pass that read a live owner")
}

type interrupted struct {
	store.Queryer
	before func()
}

func (q interrupted) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.before()
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func TestAReleaseSparesALaterTake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []string{"new fence", "own fence", "kept own fence"}
	rooms := createDocuments(t, database, len(cases))
	for i, name := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			owners := roomowner.New(self, answering(nil))
			later := take(t, owners, database, room)
			taken := false
			_, err := owners.Keep(ctx, database.Pool, nil, func(string) bool {
				taken = true
				switch name {
				case "new fence":
					if err := owners.Release(ctx, database.Pool, room); err != nil {
						t.Fatalf("give up the document first: %v", err)
					}
					later = take(t, owners, database, room)
				case "own fence":
					later = take(t, owners, database, room)
				case "kept own fence":
					if _, err := owners.Keep(ctx, database.Pool, []roomowner.Standing{standingOf(t, database, room)}, func(string) bool { return true }); err != nil {
						t.Fatalf("keep the document before its give-up: %v", err)
					}
				}
				return false
			})
			if err != nil || !taken {
				t.Fatalf("give up the document after checking whether it is busy: took=%t, error=%v", taken, err)
			}
			fence := int64(1)
			if name == "new fence" {
				fence = 2
			}
			requireRow(t, database, room, row{self, fence, 0, 0}, "the late give-up")
			if !owners.Owns(room) {
				t.Error("the process no longer knows that it owns the document it took back")
			}
			if err := check(t, owners, database, later); err != nil {
				t.Fatalf("Check of the later take: %v", err)
			}
		})
	}
}

func TestAProcessTakesAgainOnlyADocumentThatNobodyTookSince(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, rooms := testwait.Context(t), createDocuments(t, database, 2)
	free, passedOn := rooms[0], rooms[1]
	owners, next := roomowner.New(self, answering(nil)), roomowner.New(other, answering(nil))
	claims := make(map[string]roomowner.Claim, len(rooms))
	for _, room := range rooms {
		take(t, owners, database, room)
		claims[room] = judge(t, owners, database, room)
		if err := owners.Release(ctx, database.Pool, room); err != nil {
			t.Fatalf("give up document %s: %v", room, err)
		}
		if _, err := owners.Take(ctx, database.Pool, claims[room]); !errors.Is(err, roomowner.ErrFenced) {
			t.Fatalf("Take of a document given up since answered %v, want %v", err, roomowner.ErrFenced)
		}
	}
	take(t, next, database, passedOn)
	if err := next.Release(ctx, database.Pool, passedOn); err != nil {
		t.Fatalf("the next owner gives the document up: %v", err)
	}

	held, err := owners.TakeAgain(ctx, database.Pool, claims[free])
	if err != nil {
		t.Fatalf("take again a document that nobody took since: %v", err)
	}
	requireRow(t, database, free, row{self, 2, 0, 0}, "the process took its document again")
	if err := check(t, owners, database, held); err != nil {
		t.Fatalf("Check of the document taken again: %v", err)
	}
	if _, err := owners.TakeAgain(ctx, database.Pool, claims[passedOn]); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("TakeAgain of a document that another process owned since answered %v, want %v", err, roomowner.ErrFenced)
	}
	requireRow(t, database, passedOn, row{"", 2, 0, 0}, "the refused take")
	if !owners.Owns(free) || owners.Owns(passedOn) {
		t.Fatalf("Owns answered %t for the document taken again and %t for the refused one, want true and false", owners.Owns(free), owners.Owns(passedOn))
	}
}

type doneAsked struct {
	context.Context
	asked func()
}

func (c doneAsked) Done() <-chan struct{} {
	c.asked()
	return c.Context.Done()
}

func TestAProcessTakesAgainOnceItsGiveUpHasEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name      string
		cancelled bool
		released  error
		want      row
	}{
		{"the give-up lands", false, nil, row{self, 2, 0, 0}},
		{"the give-up fails before it reaches the row", true, context.Canceled, row{self, 1, 0, 0}},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			owners := roomowner.New(self, answering(nil))
			take(t, owners, database, room)
			claim := judge(t, owners, database, room)
			waits, reads, again := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			waiting, reading := sync.OnceFunc(func() { close(waits) }), sync.OnceFunc(func() { close(reads) })
			releaseCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if c.cancelled {
				cancel()
			}
			releasing := interrupted{database.Pool, func() {
				go func() {
					_, err := owners.TakeAgain(doneAsked{ctx, waiting}, interrupted{database.Pool, reading}, claim)
					again <- err
				}()
				select {
				case <-waits:
				case <-reads:
				case err := <-again:
					t.Errorf("TakeAgain answered %v while its process gave the document up", err)
					again <- err
				case <-ctx.Done():
					t.Error("TakeAgain neither waited for the give-up nor read the row")
				}
				select {
				case <-reads:
					t.Error("TakeAgain read the row while its process gave the document up")
				default:
				}
			}}
			if err := owners.Release(releaseCtx, releasing, room); !errors.Is(err, c.released) {
				t.Fatalf("Release answered %v, want %v", err, c.released)
			}
			if err := testwait.Receive(t, "TakeAgain to answer once the give-up ended", again); err != nil {
				t.Fatalf("TakeAgain after the give-up answered %v, want the document", err)
			}
			requireRow(t, database, room, c.want, "the process took its document again")
			if !owners.Owns(room) {
				t.Fatal("the process does not know that it owns the document it took again")
			}
		})
	}
}

func TestAProcessTakesNoDocumentAgainWhoseGiveUpHangs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	owners := roomowner.New(self, answering(nil))
	take(t, owners, database, room)
	claim := judge(t, owners, database, room)
	hangs := interrupted{database.Pool, func() {
		waiting, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if _, err := owners.TakeAgain(waiting, database.Pool, claim); !errors.Is(err, roomowner.ErrFenced) {
			t.Errorf("TakeAgain during a give-up that hangs answered %v, want %v", err, roomowner.ErrFenced)
		}
		cancel()
		if _, err := owners.TakeAgain(waiting, database.Pool, claim); !errors.Is(err, context.Canceled) {
			t.Errorf("TakeAgain of an ended request during that give-up answered %v, want %v", err, context.Canceled)
		}
	}}
	if err := owners.Release(ctx, hangs, room); err != nil {
		t.Fatalf("the give-up, once its statement returned: %v", err)
	}
	requireRow(t, database, room, row{"", 1, 0, 0}, "the give-up")
}

func TestReleaseGivesUpOneDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, rooms := testwait.Context(t), createDocuments(t, database, 3)
	released, kept, foreign := rooms[0], rooms[1], rooms[2]
	owners := roomowner.New(self, answering(nil))
	held := take(t, owners, database, released)
	take(t, owners, database, kept)
	putRow(t, database, foreign, row{other, 4, 3, 7})
	for _, room := range []string{released, foreign} {
		if err := owners.Release(ctx, database.Pool, room); err != nil {
			t.Fatalf("give up document %s: %v", room, err)
		}
	}
	requireRow(t, database, released, row{"", 1, 0, 0}, "its give-up")
	requireRow(t, database, kept, row{self, 1, 0, 0}, "another document's give-up")
	requireRow(t, database, foreign, row{other, 4, 3, 7}, "a give-up by a process that does not own it")
	if err := check(t, owners, database, held); !errors.Is(err, roomowner.ErrFenced) {
		t.Fatalf("Check of a document given up answered %v, want %v", err, roomowner.ErrFenced)
	}
}

func TestATakeThatNeverRanIsForgottenAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name   string
		giveUp func(ctx context.Context, owners *roomowner.Owners, q store.Queryer, room string) error
	}{
		{name: "Keep", giveUp: func(ctx context.Context, owners *roomowner.Owners, q store.Queryer, _ string) error {
			_, err := owners.Keep(ctx, q, nil, func(string) bool { return false })
			return err
		}},
		{name: "Release", giveUp: func(ctx context.Context, owners *roomowner.Owners, q store.Queryer, room string) error {
			return owners.Release(ctx, q, room)
		}},
		{name: "ReleaseAll", giveUp: func(ctx context.Context, owners *roomowner.Owners, q store.Queryer, _ string) error {
			return owners.ReleaseAll(ctx, q)
		}},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			room := rooms[i]
			owners := roomowner.New(self, answering(nil))
			claim := judge(t, owners, database, room)
			ended, end := context.WithCancel(testwait.Context(t))
			end()
			if _, err := owners.Take(ended, database.Pool, claim); !errors.Is(err, context.Canceled) {
				t.Fatalf("a take whose context had ended answered %v, want %v", err, context.Canceled)
			}
			if stands, found := readRow(t, database, room); found || !owners.Owns(room) {
				t.Fatalf("the take left the row %+v (found: %t) and Owns %t, want no row for a document that counts as held", stands, found, owners.Owns(room))
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			sent := 0
			if err := c.giveUp(ctx, owners, interrupted{database.Pool, func() {
				if sent++; sent > 1 {
					cancel()
				}
			}}, room); err != nil {
				t.Fatalf("give up the document without a row: %v after %d statements", err, sent)
			}
			if owners.Owns(room) {
				t.Fatal("the process still counts a document without a row as its own")
			}
		})
	}
}

func TestAConditionalReleaseSparesALaterTake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	owners := roomowner.New(self, answering(nil))
	take(t, owners, database, room)
	if err := owners.ReleaseIf(ctx, database.Pool, room, 1); err != nil {
		t.Fatalf("give up the first fence: %v", err)
	}
	requireRow(t, database, room, row{"", 1, 0, 0}, "the conditional give-up")
	take(t, owners, database, room)
	for _, fence := range []int64{0, 1, 3} {
		if err := owners.ReleaseIf(ctx, database.Pool, room, fence); err != nil {
			t.Fatalf("give up fence %d: %v", fence, err)
		}
		requireRow(t, database, room, row{self, 2, 0, 0}, "a give-up of a different fence")
		if !owners.Owns(room) {
			t.Fatal("the conditional give-up forgot the later ownership")
		}
	}
	if err := owners.ReleaseIf(ctx, database.Pool, room, 2); err != nil {
		t.Fatalf("give up the current fence: %v", err)
	}
	requireRow(t, database, room, row{"", 2, 0, 0}, "the current fence's give-up")
	if owners.Owns(room) {
		t.Fatal("the conditional give-up kept the released ownership")
	}
}

func TestAReleaseSparesALaterTakeAtTheSameFence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name       string
		rolledBack int
		answers    store.Queryer
		want       error
	}{
		{name: "the later take is answered", rolledBack: 1, answers: database.Pool},
		{name: "the later take's answer is lost", rolledBack: 1, answers: lostAnswers{database.Pool}, want: errLostAnswer},
		{name: "the later take's answer is lost after two takes rolled back", rolledBack: 2, answers: lostAnswers{database.Pool}, want: errLostAnswer},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			putRow(t, database, room, row{"", 4, 3, 7})
			owners := roomowner.New(self, answering(nil))
			for range c.rolledBack {
				tx := begin(t, database)
				takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				rollback(t, tx)
			}

			var later roomowner.Held
			taken := false
			if _, err := owners.Keep(ctx, database.Pool, nil, func(string) bool {
				taken = true
				later = takeOn(t, owners, c.answers, judge(t, owners, database, room), c.want)
				return false
			}); err != nil || !taken {
				t.Fatalf("give up the take that rolled back: took=%t, error=%v", taken, err)
			}
			requireRow(t, database, room, row{self, 5, 3, 7}, "the take that preceded the give-up's SQL")
			if !owners.Owns(room) {
				t.Fatal("the give-up forgot the later take that reused its fence")
			}
			if err := check(t, owners, database, later); err != nil {
				t.Fatalf("Check of the later take: %v", err)
			}
			if err := owners.ReleaseAll(ctx, database.Pool); err != nil {
				t.Fatalf("give up every document: %v", err)
			}
			requireRow(t, database, room, row{"", 5, 3, 7}, "the give-up of the later take")
		})
	}
}

func TestReleaseAllRetriesALockedDocument(t *testing.T) {
	t.Parallel()
	for _, uncommitted := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncommitted_take=%t", uncommitted), func(t *testing.T) {
			database := storetest.Open(t)
			ctx, rooms := testwait.Context(t), createDocuments(t, database, 2)
			owners := roomowner.New(self, answering(nil))
			locked, free := rooms[0], rooms[1]
			putRow(t, database, locked, row{"", 4, 3, 7})
			take(t, owners, database, free)
			tx := begin(t, database)
			if uncommitted {
				if _, err := owners.Take(ctx, tx, judge(t, owners, database, locked)); err != nil {
					t.Fatalf("take the document in a transaction: %v", err)
				}
			} else {
				take(t, owners, database, locked)
				appendTo(t, tx, locked)
			}
			attempts := 0
			releasing := interrupted{database.Pool, func() {
				if attempts++; attempts == 3 {
					commit(t, tx)
				}
			}}
			if err := owners.ReleaseAll(ctx, releasing); err != nil {
				t.Fatalf("give up every document: %v", err)
			}
			if attempts < 3 {
				t.Fatalf("ReleaseAll returned after %d statements while the document was still locked", attempts)
			}
			head := int64(8)
			if uncommitted {
				head = 7
			}
			requireRow(t, database, locked, row{"", 5, 3, head}, "the retry after the lock ended")
			requireRow(t, database, free, row{"", 1, 0, 0}, "the give-up beside a locked document")
			if owners.Owns(locked) || owners.Owns(free) {
				t.Fatal("ReleaseAll kept a released ownership")
			}
		})
	}
}

type finishedStatements struct{ store.Queryer }

func (q finishedStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Queryer.QueryRow(context.WithoutCancel(ctx), sql, args...)
}

func TestReleaseAllReportsTheDocumentStillLockedAtItsDeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocuments(t, database, 1)[0]
	owners := roomowner.New(self, answering(nil))
	take(t, owners, database, room)
	tx := begin(t, database)
	appendTo(t, tx, room)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer cancel()
	err := owners.ReleaseAll(ctx, finishedStatements{database.Pool})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), room) {
		t.Fatalf("ReleaseAll answered %v, want its deadline and the still-owned document %s", err, room)
	}
	if !owners.Owns(room) {
		t.Fatal("ReleaseAll forgot the document whose row was still locked")
	}
	commit(t, tx)
	requireRow(t, database, room, row{self, 1, 0, 1}, "the give-up's deadline")
	if err := owners.ReleaseAll(testwait.Context(t), database.Pool); err != nil {
		t.Fatalf("give up the document after its lock ended: %v", err)
	}
	requireRow(t, database, room, row{"", 1, 0, 1}, "the later give-up")
}

var errLostAnswer = errors.New("the connection closed before the answer came")

type lostAnswers struct{ store.Queryer }

func (q lostAnswers) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return lostRow{q.Queryer.QueryRow(ctx, sql, args...)}
}

type lostRow struct{ pgx.Row }

func (r lostRow) Scan(into ...any) error {
	if err := r.Row.Scan(into...); err != nil {
		return err
	}
	return errLostAnswer
}

func TestATakeWhoseAnswerWasLostIsGivenUp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, room := testwait.Context(t), createDocuments(t, database, 1)[0]
	owners := roomowner.New(self, answering(errGone))
	claim := judge(t, owners, database, room)
	if _, err := owners.Take(ctx, lostAnswers{database.Pool}, claim); !errors.Is(err, errLostAnswer) {
		t.Fatalf("Take answered %v, want %v", err, errLostAnswer)
	}
	requireRow(t, database, room, row{self, 1, 0, 0}, "the take whose answer was lost")
	if err := owners.ReleaseAll(ctx, database.Pool); err != nil {
		t.Fatalf("give up every document: %v", err)
	}
	requireRow(t, database, room, row{"", 1, 0, 0}, "the give-up")
}

func TestReleaseAllRefusesALaterTake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, rooms := testwait.Context(t), createDocuments(t, database, 3)
	noRow, noOwner, owned := rooms[0], rooms[1], rooms[2]
	putRow(t, database, noOwner, row{"", 4, 3, 7})
	owners := roomowner.New(self, answering(nil))
	take(t, owners, database, owned)
	var claims []roomowner.Claim
	for _, room := range rooms {
		claims = append(claims, judge(t, owners, database, room))
	}
	if err := owners.ReleaseAll(ctx, database.Pool); err != nil {
		t.Fatalf("give up every document: %v", err)
	}
	for i, claim := range claims {
		if _, err := owners.Take(ctx, database.Pool, claim); !errors.Is(err, roomowner.ErrFenced) {
			t.Errorf("Take of document %s after ReleaseAll answered %v, want %v", rooms[i], err, roomowner.ErrFenced)
		}
		if owners.Owns(rooms[i]) {
			t.Errorf("the process still counts document %s as its own after ReleaseAll", rooms[i])
		}
	}
	if stands, found := readRow(t, database, noRow); found {
		t.Errorf("a take after ReleaseAll opened the row %+v", stands)
	}
	requireRow(t, database, noOwner, row{"", 4, 3, 7}, "a take after ReleaseAll")
	requireRow(t, database, owned, row{"", 1, 0, 0}, "the give-up and a take after it")
}

type followed struct {
	store.Queryer
	after func()
}

func (q followed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return followedRow{q.Queryer.QueryRow(ctx, sql, args...), q.after}
}

type followedRow struct {
	pgx.Row
	after func()
}

func (r followedRow) Scan(into ...any) error {
	defer r.after()
	return r.Row.Scan(into...)
}

func TestATakeOvertakenByReleaseAllIsGivenUp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name string
		lost bool
		want error
	}{
		{name: "the take is answered", want: roomowner.ErrFenced},
		{name: "the take's context ends with its answer lost", lost: true, want: errLostAnswer},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			room := rooms[i]
			owners := roomowner.New(self, answering(nil))
			claim := judge(t, owners, database, room)
			var answers store.Queryer = database.Pool
			if c.lost {
				answers = followed{lostAnswers{database.Pool}, cancel}
			}
			overtaken := interrupted{answers, func() {
				if err := owners.ReleaseAll(testwait.Context(t), database.Pool); err != nil {
					t.Errorf("give up every document while the take is on its way: %v", err)
				}
			}}
			if _, err := owners.Take(ctx, overtaken, claim); !errors.Is(err, c.want) {
				t.Fatalf("the overtaken Take answered %v, want %v", err, c.want)
			}
			requireRow(t, database, room, row{"", 1, 0, 0}, "the overtaken take")
			if owners.Owns(room) {
				t.Error("the process still counts the overtaken document as its own")
			}
		})
	}
}

func takeOn(t *testing.T, owners *roomowner.Owners, q store.Queryer, claim roomowner.Claim, want error) roomowner.Held {
	t.Helper()
	held, err := owners.Take(testwait.Context(t), q, claim)
	if !errors.Is(err, want) {
		t.Fatalf("Take answered %v, want %v", err, want)
	}
	return held
}

func TestForgettingARolledBackTakeSparesEveryOtherOwnership(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name string
		take func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held
		owns bool
	}{
		{
			name: "the take opened the row",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				held := takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				rollback(t, tx)
				return held
			},
		},
		{
			name: "the take's answer was lost",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				held := takeOn(t, owners, lostAnswers{tx}, judge(t, owners, database, room), errLostAnswer)
				rollback(t, tx)
				return held
			},
		},
		{
			name: "the transaction took its own document again",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				held := takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				again, err := owners.Judge(testwait.Context(t), tx, room)
				if err != nil {
					t.Fatalf("judge the document that the transaction took: %v", err)
				}
				takeOn(t, owners, tx, again, nil)
				rollback(t, tx)
				return held
			},
		},
		{
			name: "a later take reused the fence",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				held := takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				rollback(t, tx)
				take(t, owners, database, room)
				return held
			},
			owns: true,
		},
		{
			name: "a later take reused the fence and its answer was lost",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				held := takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				rollback(t, tx)
				takeOn(t, owners, lostAnswers{database.Pool}, judge(t, owners, database, room), errLostAnswer)
				return held
			},
			owns: true,
		},
		{
			name: "a later take reused the fence and rolled back too",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				first := begin(t, database)
				held := takeOn(t, owners, first, judge(t, owners, database, room), nil)
				rollback(t, first)
				later := begin(t, database)
				again := takeOn(t, owners, later, judge(t, owners, database, room), nil)
				owners.ForgetTake(held)
				if !owners.Owns(room) {
					t.Fatal("forgetting the rolled-back take forgot the later one too")
				}
				rollback(t, later)
				return again
			},
		},
		{
			name: "a later take reused the fence before the lost answer was recorded",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				claim := judge(t, owners, database, room)
				return takeOn(t, owners, followed{lostAnswers{tx}, func() {
					rollback(t, tx)
					take(t, owners, database, room)
				}}, claim, errLostAnswer)
			},
			owns: true,
		},
		{
			name: "a later take reused the fence before the answer was recorded",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				tx := begin(t, database)
				claim := judge(t, owners, database, room)
				return takeOn(t, owners, followed{tx, func() {
					rollback(t, tx)
					take(t, owners, database, room)
				}}, claim, nil)
			},
			owns: true,
		},
		{
			name: "the row named this process before the take",
			take: func(t *testing.T, owners *roomowner.Owners, room string) roomowner.Held {
				putRow(t, database, room, row{self, 1, 0, 0})
				tx := begin(t, database)
				held := takeOn(t, owners, tx, judge(t, owners, database, room), nil)
				rollback(t, tx)
				return held
			},
			owns: true,
		},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			room := rooms[i]
			owners := roomowner.New(self, answering(nil))
			owners.ForgetTake(c.take(t, owners, room))
			if got := owners.Owns(room); got != c.owns {
				t.Fatalf("Owns answered %t once the rolled-back take was forgotten, want %t", got, c.owns)
			}
			if err := owners.ReleaseAll(testwait.Context(t), database.Pool); err != nil {
				t.Fatalf("give up every document: %v", err)
			}
			if c.owns {
				requireRow(t, database, room, row{"", 1, 0, 0}, "the give-up of the ownership that was spared")
			} else if stands, found := readRow(t, database, room); found {
				t.Fatalf("the rolled-back take left the row %+v", stands)
			}
		})
	}
}

type lateCommit struct {
	store.Queryer
	take   store.Queryer
	commit func()
	sent   int
}

func (q *lateCommit) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.sent++
	switch q.sent {
	case 1:
		return lostRow{q.take.QueryRow(ctx, sql, args...)}
	case 2:
		return followedRow{q.Queryer.QueryRow(ctx, sql, args...), q.commit}
	default:
		return q.Queryer.QueryRow(ctx, sql, args...)
	}
}

func TestATakeThatCommitsDuringItsGiveUpKeepsNoOtherProcessOut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name   string
		stands *row
		want   row
	}{
		{name: "the take opens the row", want: row{self, 1, 0, 0}},
		{name: "the take changes the row", stands: &row{"", 4, 3, 7}, want: row{"", 5, 3, 7}},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			room := rooms[i]
			if c.stands != nil {
				putRow(t, database, room, *c.stands)
			}
			owners := roomowner.New(self, answering(nil))
			claim := judge(t, owners, database, room)
			tx := begin(t, database)
			late := &lateCommit{Queryer: database.Pool, take: tx, commit: func() { commit(t, tx) }}
			overtaken := interrupted{late, func() {
				if err := owners.ReleaseAll(testwait.Context(t), database.Pool); err != nil {
					t.Errorf("give up every document while the take is on its way: %v", err)
				}
			}}
			if _, err := owners.Take(testwait.Context(t), overtaken, claim); !errors.Is(err, errLostAnswer) {
				t.Fatalf("the overtaken Take answered %v, want %v", err, errLostAnswer)
			}
			requireRow(t, database, room, c.want, "the take that committed during its give-up")
			if owners.Owns(room) {
				t.Error("the process still counts the document as its own")
			}
			take(t, roomowner.New(other, answering(errGone)), database, room)
			requireRow(t, database, room, row{other, c.want.Fence + 1, c.want.Generation, c.want.Head}, "the next process's take")
		})
	}
}

type lateServerTake struct {
	store.Queryer
	run func() error
}

func (q *lateServerTake) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.run = func() error {
		var fence int64
		return q.Queryer.QueryRow(ctx, sql, args...).Scan(&fence)
	}
	return q
}

func (q *lateServerTake) Scan(...any) error {
	return errLostAnswer
}

func TestAQuestionGivesUpATakeThatRanAfterItsGiveUp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name   string
		stands *row
		want   row
	}{
		{name: "the take opens the row", want: row{"", 1, 0, 0}},
		{name: "the take changes the row", stands: &row{"", 4, 3, 7}, want: row{"", 5, 3, 7}},
	}
	rooms := createDocuments(t, database, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room := testwait.Context(t), rooms[i]
			if c.stands != nil {
				putRow(t, database, room, *c.stands)
			}
			owners := roomowner.New(self, answering(nil))
			claim := judge(t, owners, database, room)
			late := &lateServerTake{Queryer: database.Pool}
			if _, err := owners.Take(ctx, late, claim); !errors.Is(err, errLostAnswer) {
				t.Fatalf("the take answered %v, want %v", err, errLostAnswer)
			}
			if !owners.Owns(room) {
				t.Fatal("the process forgot the take whose outcome is still unknown")
			}
			releasing := followed{database.Pool, func() {
				if late.run == nil {
					return
				}
				run := late.run
				late.run = nil
				if err := run(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("run the take after its give-up read the preceding fence: %v", err)
				}
			}}
			if err := owners.ReleaseAll(ctx, releasing); err != nil {
				t.Fatalf("give up every document: %v", err)
			}
			if owners.Owns(room) {
				t.Fatal("the process still counts the released document as its own")
			}
			if err := owners.ReleaseIf(ctx, database.Pool, room, c.want.Fence); err != nil {
				t.Fatalf("give up the fence named by the next question: %v", err)
			}
			requireRow(t, database, room, c.want, "the question after the take ran beyond its first give-up")
		})
	}
}

func TestATakePassesOverAReleasingRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name    string
		answers store.Queryer
		want    error
	}{
		{name: "answered", answers: database.Pool},
		{name: "answer lost", answers: lostAnswers{database.Pool}, want: errLostAnswer},
	}
	rooms := createDocuments(t, database, 2*len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, room, unrelated := testwait.Context(t), rooms[2*i], rooms[2*i+1]
			owners := roomowner.New(self, answering(nil))
			take(t, owners, database, room)
			claim := judge(t, owners, database, room)
			refused := func() {
				tx := begin(t, database)
				defer rollback(t, tx)
				if _, err := owners.Take(ctx, tx, claim); !errors.Is(err, roomowner.ErrFenced) {
					t.Fatalf("Take during the release answered %v, want %v without waiting or sending SQL", err, roomowner.ErrFenced)
				}
			}
			releasing := interrupted{followed{c.answers, refused}, func() {
				refused()
				take(t, owners, database, unrelated)
			}}
			if err := owners.Release(ctx, releasing, room); !errors.Is(err, c.want) {
				t.Fatalf("Release answered %v, want %v", err, c.want)
			}
			requireRow(t, database, room, row{"", 1, 0, 0}, "the release's answer")
			requireRow(t, database, unrelated, row{self, 1, 0, 0}, "another room's release")
			if got := owners.Owns(room); got != (c.want != nil) {
				t.Fatalf("Owns after the release answered %t, want the uncertain ownership kept: %t", got, c.want != nil)
			}
			later := take(t, owners, database, room)
			requireRow(t, database, room, row{self, 2, 0, 0}, "the take after the release answered")
			if err := check(t, owners, database, later); err != nil {
				t.Fatalf("Check after the release answered: %v", err)
			}
		})
	}
}

func TestAReleaseSparesATakeWhoseAnswerIsPending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := []struct {
		name       string
		rolledBack bool
		lost       bool
	}{
		{name: "own fence"},
		{name: "own fence with a lost answer", lost: true},
		{name: "reused fence", rolledBack: true},
		{name: "reused fence with a lost answer", rolledBack: true, lost: true},
	}
	rooms := createDocuments(t, database, 2*len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for j, conditional := range []bool{false, true} {
				t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
					ctx, room := testwait.Context(t), rooms[2*i+j]
					putRow(t, database, room, row{"", 4, 3, 7})
					owners := roomowner.New(self, answering(nil))
					if c.rolledBack {
						tx := begin(t, database)
						takeOn(t, owners, tx, judge(t, owners, database, room), nil)
						rollback(t, tx)
					} else {
						take(t, owners, database, room)
					}
					claim := judge(t, owners, database, room)
					var answers store.Queryer = database.Pool
					var want error
					if c.lost {
						answers, want = lostAnswers{answers}, errLostAnswer
					}
					pending := followed{answers, func() {
						var err error
						if conditional {
							err = owners.ReleaseIf(ctx, database.Pool, room, 5)
						} else {
							err = owners.Release(ctx, database.Pool, room)
						}
						if err != nil {
							t.Fatalf("give up while the take's answer is pending: %v", err)
						}
						requireRow(t, database, room, row{self, 5, 3, 7}, "the give-up during the take's answer")
					}}
					if _, err := owners.Take(ctx, pending, claim); !errors.Is(err, want) {
						t.Fatalf("Take answered %v, want %v", err, want)
					}
					if !owners.Owns(room) {
						t.Fatal("the process forgot the take whose answer just arrived")
					}
				})
			}
		})
	}
}
