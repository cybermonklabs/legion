package prioritystore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// The two writers of these tests: a person and a session, the two shapes an actor is recorded in.
var (
	alice = model.Actor{Kind: "user", ID: "alice@example.com"}
	bob   = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
)

// A tuple as the log holds it, read straight from the store's table rather than through this
// package, for the check that no write ever rewrote or removed one.
type loggedTuple struct {
	seq                                  int64
	fromKind, fromID, kind, toKind, toID string
	at                                   time.Time
	who                                  string
	sourceEvent                          int64
	asserted                             bool
}

// A priority is written with its four attributes and read back from the node row; a rename moves
// that row and appends one tuple; a retraction appends one more; and through all of it the log
// only grows — every row written earlier is still there, with every column as it was. The
// attribute's history is the two values under one name, each with its own writer and moment.
func TestAPriorityIsWrittenRenamedAndRetractedWithNoRowEverRewritten(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool

	const id = "a-priority"
	// Postgres keeps a timestamptz to the microsecond, so the times written are the times read
	// back and an equality is an equality.
	start := time.Now().UTC().Truncate(time.Microsecond)
	written := Attributes{
		Title:       "Agents stop losing work",
		Description: "Every project's work, read in one place.",
		Owner:       "owner@example.com",
		Rank:        "U",
	}
	writeOnce(t, pool, func(tx pgx.Tx) error { return Create(ctx, tx, id, written, alice, start) })

	node, held, err := Read(ctx, pool, id)
	if err != nil {
		t.Fatalf("read the priority: %v", err)
	}
	if !held {
		t.Fatal("the store holds no priority of that id after writing one")
	}
	if node.Kind != KindPriority || node.Supertag != KindPriority {
		t.Errorf("the node is kind %q supertag %q, want %q for both", node.Kind, node.Supertag, KindPriority)
	}
	if node.Visibility != VisibilityProject || node.State != StateLive {
		t.Errorf("the node is %q/%q, want %q/%q", node.Visibility, node.State, VisibilityProject, StateLive)
	}
	if !node.MadeAt.Equal(start) || node.MadeBy != alice || node.SourceEvent != NoEvent {
		t.Errorf("the node was made at %s by %+v for event %d, want %s by %+v for %d",
			node.MadeAt, node.MadeBy, node.SourceEvent, start, alice, NoEvent)
	}
	if node.Attributes != written {
		t.Errorf("the node attributes are %+v, want %+v", node.Attributes, written)
	}
	if stated, err := History(ctx, pool, KindPriority, id, AttributeTitle); err != nil {
		t.Fatalf("read the title off the log: %v", err)
	} else if len(stated) != 1 || stated[0].ToKind != KindValue || stated[0].ToID != written.Title {
		t.Errorf("the log holds %+v under the title, want the one value %q it was created with",
			stated, written.Title)
	}

	// A second create of one id is refused, and writes neither a row nor a tuple.
	beforeRefusal := wholeLog(t, pool)
	if err := tryWrite(pool, func(tx pgx.Tx) error {
		return Create(ctx, tx, id, Attributes{Title: "a second one"}, bob, start)
	}); !errors.Is(err, ErrPriorityExists) {
		t.Errorf("a second create of one id answered %v, want %v", err, ErrPriorityExists)
	}
	if again := wholeLog(t, pool); !reflect.DeepEqual(again, beforeRefusal) {
		t.Errorf("the refused create moved the log: %d rows, want the %d it found", len(again), len(beforeRefusal))
	}

	// The rename: one attribute, written by somebody else a minute later.
	renamed := "Agents never lose work"
	renamedAt := start.Add(time.Minute)
	beforeRename := wholeLog(t, pool)
	writeOnce(t, pool, func(tx pgx.Tx) error {
		return SetAttributes(ctx, tx, id, AttributesPatch{Title: &renamed}, bob, renamedAt)
	})
	afterRename := wholeLog(t, pool)
	assertOnlyAppended(t, beforeRename, afterRename, 1)

	node, _, err = Read(ctx, pool, id)
	if err != nil {
		t.Fatalf("read the renamed priority: %v", err)
	}
	if title := node.Attributes.Title; title != renamed {
		t.Errorf("the node row's title is %q, want the renamed %q", title, renamed)
	}
	if description := node.Attributes.Description; description != written.Description {
		t.Errorf("the rename moved the description to %q, want the %q it was written with",
			description, written.Description)
	}
	if !node.MadeAt.Equal(start) || node.MadeBy != alice {
		t.Errorf("the rename moved who made the node to %+v at %s, want %+v at %s",
			node.MadeBy, node.MadeAt, alice, start)
	}

	// The attribute's history: the two values under one name, oldest first, each with the writer
	// and the moment that stated it.
	history, err := History(ctx, pool, KindPriority, id, AttributeTitle)
	if err != nil {
		t.Fatalf("read the title's history: %v", err)
	}
	wantHistory := []struct {
		value string
		who   model.Actor
		at    time.Time
	}{
		{written.Title, alice, start},
		{renamed, bob, renamedAt},
	}
	if len(history) != len(wantHistory) {
		t.Fatalf("the title's history holds %d tuples, want %d: %+v", len(history), len(wantHistory), history)
	}
	for index, want := range wantHistory {
		stated := history[index]
		if stated.ToKind != KindValue || stated.ToID != want.value {
			t.Errorf("tuple %d states %s/%q, want %s/%q", index, stated.ToKind, stated.ToID, KindValue, want.value)
		}
		if stated.Who != want.who || !stated.At.Equal(want.at) || !stated.Asserted {
			t.Errorf("tuple %d was stated by %+v at %s (asserted %t), want %+v at %s asserted",
				index, stated.Who, stated.At, stated.Asserted, want.who, want.at)
		}
	}

	// The relation, and the retraction that ends it.
	const issueKey = "ACME-7"
	advancedAt := start.Add(2 * time.Minute)
	writeOnce(t, pool, func(tx pgx.Tx) error { return Advance(ctx, tx, issueKey, id, alice, advancedAt) })
	if stated, err := History(ctx, pool, KindIssue, issueKey, RelationAdvances); err != nil {
		t.Fatalf("read the issue's advances log: %v", err)
	} else if len(stated) != 1 || stated[0].ToKind != KindPriority || stated[0].ToID != id ||
		!stated[0].Asserted || !stated[0].At.Equal(advancedAt) || stated[0].Who != alice {
		t.Errorf("the issue's advances log is %+v, want the one tuple asserting %s", stated, id)
	}

	retractedAt := start.Add(3 * time.Minute)
	beforeRetraction := wholeLog(t, pool)
	writeOnce(t, pool, func(tx pgx.Tx) error { return Retract(ctx, tx, issueKey, id, bob, retractedAt) })
	afterRetraction := wholeLog(t, pool)
	assertOnlyAppended(t, beforeRetraction, afterRetraction, 1)

	if stated, err := History(ctx, pool, KindIssue, issueKey, RelationAdvances); err != nil {
		t.Fatalf("read the issue's advances log after the retraction: %v", err)
	} else if len(stated) != 2 || stated[1].ToID != id || stated[1].Asserted ||
		!stated[1].At.Equal(retractedAt) || stated[1].Who != bob {
		t.Errorf("the issue's advances log is %+v, want the retraction appended beside the statement", stated)
	}

	// The whole history of the priority, newest first: the retraction, then the assertion, then
	// the rename, and every attribute it was created with below them.
	timeline, err := Timeline(ctx, pool, id)
	if err != nil {
		t.Fatalf("read the priority's history: %v", err)
	}
	if len(timeline) != len(afterRetraction) {
		t.Errorf("the priority's history holds %d tuples and the log holds %d", len(timeline), len(afterRetraction))
	}
	if len(timeline) < 3 {
		t.Fatalf("the priority's history holds %d tuples, want every write of this test", len(timeline))
	}
	if newest := timeline[0]; newest.Kind != RelationAdvances || newest.Asserted || newest.FromID != issueKey {
		t.Errorf("the newest entry is %+v, want %s's retraction of its relation", newest, issueKey)
	}
	if second := timeline[1]; second.Kind != RelationAdvances || !second.Asserted {
		t.Errorf("the second entry is %+v, want the assertion of the relation", second)
	}
	if third := timeline[2]; third.Kind != AttributeTitle || third.ToID != renamed {
		t.Errorf("the third entry is %+v, want the rename to %q", third, renamed)
	}

	// Deleting a priority is a state and not a removal: the row is still there, and the listing
	// leaves it out.
	goneAt := start.Add(4 * time.Minute)
	beforeDelete := wholeLog(t, pool)
	writeOnce(t, pool, func(tx pgx.Tx) error { return SetState(ctx, tx, id, StateGone, bob, goneAt) })
	assertOnlyAppended(t, beforeDelete, wholeLog(t, pool), 1)
	if node, held, err = Read(ctx, pool, id); err != nil || !held {
		t.Fatalf("read the deleted priority: held %t, %v", held, err)
	} else if node.State != StateGone {
		t.Errorf("the deleted priority's state is %q, want %q", node.State, StateGone)
	}
	if live, err := List(ctx, pool); err != nil {
		t.Fatalf("list the live priorities: %v", err)
	} else if len(live) != 0 {
		t.Errorf("the listing still holds the deleted priority: %+v", live)
	}
}

// The listing is in rank order, and a move writes the key between two neighbours, onto the node
// row and into the log. A neighbour the store does not hold, and one that is the priority itself,
// are refusals rather than a key.
func TestThePrioritiesListInRankOrderAndAMoveWritesTheKeyBetweenTwoOfThem(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	at := time.Now().UTC().Truncate(time.Microsecond)

	ids := []string{"first", "second", "third"}
	for _, id := range ids {
		writeOnce(t, pool, func(tx pgx.Tx) error {
			key, err := RankAt(ctx, tx, id, "", "")
			if err != nil {
				return err
			}
			return Create(ctx, tx, id, Attributes{Title: id, Rank: key}, alice, at)
		})
	}
	assertListed(t, pool, ids)

	// The third priority moves between the first two: after the first, before the second.
	beforeMove := wholeLog(t, pool)
	var moved string
	writeOnce(t, pool, func(tx pgx.Tx) error {
		var err error
		moved, err = Move(ctx, tx, "third", "second", "first", bob, at.Add(time.Minute))
		return err
	})
	assertOnlyAppended(t, beforeMove, wholeLog(t, pool), 1)
	assertListed(t, pool, []string{"first", "third", "second"})

	node, _, err := Read(ctx, pool, "third")
	if err != nil {
		t.Fatalf("read the moved priority: %v", err)
	}
	if key := node.Attributes.Rank; key != moved {
		t.Errorf("the moved priority's node row holds the order %q, want the %q the move answered", key, moved)
	}
	if stated, err := History(ctx, pool, KindPriority, "third", AttributeRank); err != nil {
		t.Fatalf("read the moved priority's order off the log: %v", err)
	} else if len(stated) == 0 || stated[len(stated)-1].ToID != moved {
		t.Errorf("the log holds %+v under the order, want %q as its newest", stated, moved)
	}

	// A deleted priority is in no order a reader sees, so it is no neighbour either: List
	// answers the live priorities alone, and a move against a gone one would place this
	// priority against a key nobody reads.
	writeOnce(t, pool, func(tx pgx.Tx) error {
		key, err := RankAt(ctx, tx, "retired", "", "")
		if err != nil {
			return err
		}
		if err := Create(ctx, tx, "retired", Attributes{Title: "retired", Rank: key}, alice, at); err != nil {
			return err
		}
		return SetState(ctx, tx, "retired", StateGone, bob, at.Add(2*time.Minute))
	})
	assertListed(t, pool, []string{"first", "third", "second"})

	for name, move := range map[string]func(pgx.Tx) error{
		"a neighbour that is the priority itself": func(tx pgx.Tx) error {
			_, err := Move(ctx, tx, "third", "third", "", bob, at)
			return err
		},
		"a neighbour no row names": func(tx pgx.Tx) error {
			_, err := Move(ctx, tx, "third", "", "fourth", bob, at)
			return err
		},
		"a neighbour whose state is gone": func(tx pgx.Tx) error {
			_, err := Move(ctx, tx, "third", "", "retired", bob, at)
			return err
		},
		"neighbours in the wrong order": func(tx pgx.Tx) error {
			_, err := Move(ctx, tx, "third", "first", "second", bob, at)
			return err
		},
	} {
		if err := tryWrite(pool, move); !errors.Is(err, ErrRankNeighbor) {
			t.Errorf("%s answered %v, want %v", name, err, ErrRankNeighbor)
		}
	}
	if err := tryWrite(pool, func(tx pgx.Tx) error {
		_, err := Move(ctx, tx, "fourth", "", "", bob, at)
		return err
	}); !errors.Is(err, ErrNoPriority) {
		t.Errorf("moving a priority no row names answered %v, want %v", err, ErrNoPriority)
	}
}

// Twenty priorities written one after another, each taking the last place of the one order as
// POST /api/v1/priorities does: every key is distinct and follows the one before it in byte
// order, and the listing answers the priorities in the order they were written. The seventh key
// is `a`, the one rank.Between writes after `Z`, and from there on a read that orders
// `attributes->>'rank'` in the database's default collation answers `Z` as the last key and
// hands every create after it `a` again (rankKey, rank.go).
func TestEveryPriorityAppendedTakesADistinctKeyAndTheListingFollowsIt(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	at := time.Now().UTC().Truncate(time.Microsecond)

	// What this reads for is a disagreement between byte order and the database's default
	// collation, so on a database whose default already is byte order it would pass with the
	// collation taken out and prove nothing (api/rank_test.go says the same of the board's).
	var defaultIsNotByteOrder bool
	if err := pool.QueryRow(ctx, `select 'a' < 'Z'`).Scan(&defaultIsNotByteOrder); err != nil {
		t.Fatalf("read the test database's default collation: %v", err)
	}
	if !defaultIsNotByteOrder {
		t.Fatal(`this test's database already orders 'a' after 'Z' (select 'a' < 'Z' is false), so it cannot tell the rank reads' collate "C" apart from no collation at all; run it against a database whose default collation is not byte order, which is what this deployment's databases are (ICU en-US)`)
	}

	const count = 20
	ids := make([]string, count)
	keys := make([]string, count)
	for index := range ids {
		id := fmt.Sprintf("priority-%03d", index+1)
		ids[index] = id
		writeOnce(t, pool, func(tx pgx.Tx) error {
			key, err := RankAt(ctx, tx, id, "", "")
			if err != nil {
				return err
			}
			keys[index] = key
			return Create(ctx, tx, id, Attributes{Title: id, Rank: key}, alice, at)
		})
	}

	// Each key is the one after the last, so no two are equal and each follows the one before it.
	taken := make(map[string]string, count)
	for index, key := range keys {
		if first, held := taken[key]; held {
			t.Fatalf("%s took the order key %q, which %s holds already (the keys written: %v)",
				ids[index], key, first, keys)
		}
		taken[key] = ids[index]
		if index > 0 && keys[index-1] >= key {
			t.Fatalf("%s took the key %q, which does not follow %s's %q in byte order (the keys written: %v)",
				ids[index], key, ids[index-1], keys[index-1], keys)
		}
	}
	// A key carrying a lowercase digit is what the two orders disagree on, so a run whose keys
	// never reach one has read nothing: twenty appends must pass `Z`.
	if !strings.ContainsAny(strings.Join(keys, ""), "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("no key of %v carries a lowercase digit, so this run never reached the keys the two orders disagree on", keys)
	}
	assertListed(t, pool, ids)
}

// A priority's node row in the store keeps the shape the release before this one reads off its
// own table, through every write: an object of the four attributes a person writes, title,
// description, owner and rank, each one a JSON string, and no other key, in no project. The
// store's node write replaces a row's attributes whole, so a rename that handed it the one
// attribute it moves would leave the row holding the title alone; each write here moves one or
// two attributes, or the state alone, and the row read straight from the table holds all four
// after each of them.
func TestAPriorityRowKeepsItsFourAttributesAsTextThroughEveryWrite(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "kept-whole"
	want := map[string]string{
		AttributeTitle:       "Keep the row whole",
		AttributeDescription: "Every attribute, every write.",
		AttributeOwner:       "alice@example.com",
	}
	writeOnce(t, pool, func(tx pgx.Tx) error {
		key, err := RankAt(ctx, tx, id, "", "")
		if err != nil {
			return err
		}
		want[AttributeRank] = key
		return Create(ctx, tx, id, Attributes{
			Title: want[AttributeTitle], Description: want[AttributeDescription],
			Owner: want[AttributeOwner], Rank: key,
		}, alice, at)
	})
	writeOnce(t, pool, func(tx pgx.Tx) error {
		key, err := RankAt(ctx, tx, "below-it", "", "")
		if err != nil {
			return err
		}
		return Create(ctx, tx, "below-it", Attributes{Title: "Below it", Rank: key}, alice, at)
	})
	// requireWhole holds the row as the table stores it to want, key for key, each value a JSON
	// string, to the state the writes left it in, and to no project.
	requireWhole := func(after, state string) {
		t.Helper()
		var types map[string]string
		var stored map[string]any
		var held string
		var project *string
		if err := pool.QueryRow(ctx, `
			select (select jsonb_object_agg(key, jsonb_typeof(value)) from jsonb_each(attributes)), attributes, state, project_key
			from graph_nodes where kind = $1 and id = $2
		`, KindPriority, id).Scan(&types, &stored, &held, &project); err != nil {
			t.Fatalf("read the row after %s: %v", after, err)
		}
		if held != state {
			t.Errorf("after %s the row's state is %q, want %q", after, held, state)
		}
		if project != nil {
			t.Errorf("after %s the row names the project %q, want none: a priority belongs to no project", after, *project)
		}
		if len(types) != len(want) {
			t.Errorf("after %s the row holds the attributes %v, want exactly %v", after, stored, want)
		}
		for name, value := range want {
			if types[name] != "string" || stored[name] != value {
				t.Errorf("after %s the row holds %s as %s %v, want the string %q", after, name, types[name], stored[name], value)
			}
		}
	}
	requireWhole("the create", StateLive)

	writeOnce(t, pool, func(tx pgx.Tx) error {
		return SetAttributes(ctx, tx, id, AttributesPatch{Title: new("Keep every attribute")}, bob, at.Add(time.Minute))
	})
	want[AttributeTitle] = "Keep every attribute"
	requireWhole("a rename", StateLive)

	writeOnce(t, pool, func(tx pgx.Tx) error {
		key, err := Move(ctx, tx, id, "", "below-it", bob, at.Add(2*time.Minute))
		want[AttributeRank] = key
		return err
	})
	requireWhole("a rank move", StateLive)

	writeOnce(t, pool, func(tx pgx.Tx) error {
		return SetAttributes(ctx, tx, id, AttributesPatch{
			Description: new(""), Owner: new("bob@example.com"),
		}, alice, at.Add(3*time.Minute))
	})
	want[AttributeDescription], want[AttributeOwner] = "", "bob@example.com"
	requireWhole("a write of the description and the owner", StateLive)

	writeOnce(t, pool, func(tx pgx.Tx) error { return SetState(ctx, tx, id, StateGone, bob, at.Add(4*time.Minute)) })
	requireWhole("a delete", StateGone)
	writeOnce(t, pool, func(tx pgx.Tx) error { return SetState(ctx, tx, id, StateLive, alice, at.Add(5*time.Minute)) })
	requireWhole("a restore", StateLive)
}

// assertListed holds the live listing to one order of ids.
func assertListed(t *testing.T, pool *store.Pool, want []string) {
	t.Helper()
	listed, err := List(context.Background(), pool)
	if err != nil {
		t.Fatalf("list the live priorities: %v", err)
	}
	held := make([]string, len(listed))
	for index, node := range listed {
		held[index] = node.ID
	}
	if !reflect.DeepEqual(held, want) {
		t.Errorf("the listing is %v, want %v", held, want)
	}
}

// assertOnlyAppended holds a write to appending: every row the log held before it is still there
// with every column as it was, and the log grew by exactly appended rows.
func assertOnlyAppended(t *testing.T, before, after []loggedTuple, appended int) {
	t.Helper()
	if len(after) != len(before)+appended {
		t.Errorf("the log holds %d rows, want the %d it held plus %d", len(after), len(before), appended)
	}
	for index, was := range before {
		if index >= len(after) {
			t.Fatalf("the log lost the row at %d: %+v", index, was)
		}
		if is := after[index]; is != was {
			t.Errorf("the row at %d was rewritten: %+v, was %+v", index, is, was)
		}
	}
}

// wholeLog is every tuple of the priority store, read out of the store's table without this
// package's own statements: each tuple out of a priority and each `advances` tuple into one. The
// store holds other nodes' tuples beside them (the block schema's, which a migration writes), and
// those are no write of this package.
func wholeLog(t *testing.T, pool *store.Pool) []loggedTuple {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, asserted
		from graph_tuples
		where from_kind = $1 or (from_kind = $2 and kind = $3 and to_kind = $1)
		order by seq
	`, KindPriority, KindIssue, RelationAdvances)
	if err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	defer rows.Close()
	var logged []loggedTuple
	for rows.Next() {
		var row loggedTuple
		if err := rows.Scan(&row.seq, &row.fromKind, &row.fromID, &row.kind, &row.toKind, &row.toID,
			&row.at, &row.who, &row.sourceEvent, &row.asserted); err != nil {
			t.Fatalf("read a tuple row: %v", err)
		}
		logged = append(logged, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tuple log: %v", err)
	}
	return logged
}

// writeOnce runs one write in a transaction of its own and commits it, as a route's handler does.
func writeOnce(t *testing.T, pool *store.Pool, write func(pgx.Tx) error) {
	t.Helper()
	if err := tryWrite(pool, write); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// tryWrite is writeOnce for a write the caller expects to be refused: the transaction rolls back
// and the refusal is answered.
func tryWrite(pool *store.Pool, write func(pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
