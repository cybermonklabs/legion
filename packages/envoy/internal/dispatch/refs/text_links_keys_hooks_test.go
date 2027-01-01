//go:build testhooks

package refs

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The key fill gives each text its keys and leaves the links without any (RowSecurityClasses), so the keys of the links
// are written here by hand.
//
// PostgreSQL ends a write beside a move of its text with 40P01 now and then, about one in 7,000 in a longer race. So the
// race goes on after one, and fails where they are common.
func TestKeysChangeBesideSavesOfTheLinks(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	random := rand.New(rand.NewPCG(10504, 5))
	for range 100 {
		if err := w.writeRandomly(t.Context(), random); err != nil {
			t.Fatalf("write a link: %v", err)
		}
	}

	moved := w.texts[1].ID
	move := func(number int) error {
		tx, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		if err := store.LockOwners(t.Context(), tx, store.IssueOwner("LNK-1"), store.ArtifactOwner(moved)); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `update artifacts set issue_key = case when $2 then 'LNK-1' end where id = $1`, moved, number%2 == 0); err != nil {
			return err
		}
		return tx.Commit(t.Context())
	}
	if err := move(0); err != nil {
		t.Fatal(err)
	}
	keyed := []string{"asks", "comments", "messages"}
	keys := func() []string {
		t.Helper()
		var held []string
		for _, table := range keyed {
			held = append(held, w.lines(t, `select '`+table+` ' || id || ' ' || coalesce(project_key, 'none') from `+table+` order by id`)...)
		}
		return held
	}
	want := keys()
	strip := w.begin(t)
	w.exec(t, strip, `set local session_replication_role = replica`)
	for _, table := range keyed {
		w.exec(t, strip, `update `+table+` set project_key = null`)
	}
	w.exec(t, strip, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0 where table_name = any($1)`, keyed)
	w.commit(t, strip)

	save := func(int) error {
		if err := w.writeRandomly(t.Context(), random); !errors.Is(err, errOwnerChanged) {
			return err
		}
		return nil
	}
	linkTables := append([]string{TextLinksCopy}, oldLinkTables...)
	writeKeys := func(number int) error {
		table := linkTables[number%len(linkTables)]
		_, err := w.database.Pool.Exec(t.Context(), `update `+table+` set project_key = 'LNK', target_project_keys = array[$1::text]
			where ctid = (select ctid from `+table+` order by random() limit 1)`, []string{"LNK", "OTHER"}[number/len(linkTables)%2])
		return err
	}
	stop, beside, races := make(chan struct{}), map[string]chan error{}, map[string]*raceOfWrites{}
	for what, step := range map[string]func(int) error{"the saves": save, "the moves": move, "the keys of the links": writeKeys} {
		ended, race := make(chan error, 1), new(raceOfWrites)
		beside[what], races[what] = ended, race
		go func() {
			for number := 1; ; number++ {
				select {
				case <-stop:
					ended <- nil
					return
				default:
				}
				if err := race.goesOn(step(number)); err != nil {
					ended <- err
					return
				}
			}
		}()
	}
	if err := againAfterDeadlocks(func() error { return w.database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)) }); err != nil {
		t.Errorf("fill the keys beside saves: %v", err)
	}
	close(stop)
	for what, ended := range beside {
		if err := testwait.Receive(t, what, ended); err != nil {
			t.Errorf("%s beside the key fill: %v", what, err)
		}
		races[what].requireFewDeadlocks(t, what)
	}
	if err := move(0); err != nil {
		t.Fatal(err)
	}
	if got := keys(); !slices.Equal(got, want) {
		t.Errorf("after the key fill the texts hold the keys %q, want %q", got, want)
	}
	if counts := w.requireEqual(t, "after the keys changed beside saves"); counts["links"] == 0 {
		t.Errorf("no link stood at the end")
	}
}
