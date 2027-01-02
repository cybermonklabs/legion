package marks

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

var (
	early = time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	late  = early.AddDate(0, 0, 1)
)

type act func(tx pgx.Tx, login, session string) error

func read(t *testing.T, through time.Time) act {
	return func(tx pgx.Tx, login, session string) error {
		return ReadAgent(t.Context(), tx, login, session, through.Format(time.RFC3339Nano))
	}
}

func clearUpTo(t *testing.T, before time.Time) act {
	return func(tx pgx.Tx, login, session string) error {
		return ClearAgent(t.Context(), tx, login, session, before.Format(time.RFC3339Nano))
	}
}

func TestAgentMarks(t *testing.T) {
	database := storetest.Open(t)
	pin := func(tx pgx.Tx, login, session string) error { return PinAgent(t.Context(), tx, login, session) }
	unpin := func(tx pgx.Tx, login, session string) error { return UnpinAgent(t.Context(), tx, login, session) }
	future := time.Now().AddDate(1, 0, 0)

	for _, marked := range []struct {
		name string
		acts []act
		want []string
	}{
		{"a read time, then an earlier one", []act{read(t, late), read(t, early)}, []string{"read late, cleared never, pinned never"}},
		{"a clear, then an earlier one", []act{clearUpTo(t, late), clearUpTo(t, early)}, []string{"read never, cleared early, pinned never"}},
		{"a read time in the future", []act{read(t, future)}, []string{"read at act 1, cleared never, pinned never"}},
		{"a clear in the future", []act{clearUpTo(t, future)}, []string{"read never, cleared at act 1, pinned never"}},
		{"a clear alone", []act{clearUpTo(t, late)}, []string{"read never, cleared late, pinned never"}},
		{"a pin, then a read time", []act{pin, read(t, late)}, []string{"read late, cleared never, pinned at act 1"}},
		{"a pin, then a pin", []act{pin, pin}, []string{"read never, cleared never, pinned at act 2"}},
		{"a read time and a pin, then an unpin", []act{read(t, late), pin, unpin}, []string{"read late, cleared never, pinned never"}},
		{"a pin, then an unpin", []act{pin, unpin}, nil},
		{"an unpin of an agent without a row", []act{unpin}, nil},
	} {
		t.Run(marked.name, func(t *testing.T) {
			names := map[time.Time]string{early: "early", late: "late"}
			mark := func(name, login string, write act) {
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					var at time.Time
					if err := tx.QueryRow(t.Context(), `select now()`).Scan(&at); err != nil {
						return err
					}
					names[at.UTC()] = name
					return write(tx, login, marked.name)
				}); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			mark("before the acts", "carol", pin)
			for index, write := range marked.acts {
				mark(fmt.Sprintf("at act %d", index+1), "bob", write)
			}

			rows, err := database.Pool.Query(t.Context(), `select login, owner, read_through, cleared_before, pinned_at
				from user_agents where session_id = $1 order by login`, marked.name)
			if err != nil {
				t.Fatal(err)
			}
			held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var login, owner string
				times := make([]*time.Time, 3)
				if err := row.Scan(&login, &owner, &times[0], &times[1], &times[2]); err != nil {
					return "", err
				}
				said := make([]any, 0, len(times)+2)
				said = append(said, login, owner)
				for _, at := range times {
					name := "never"
					if at != nil {
						name = names[at.UTC()]
					}
					said = append(said, name)
				}
				return fmt.Sprintf("%s (%s): read %s, cleared %s, pinned %s", said...), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"carol (person:carol): read never, cleared never, pinned before the acts"}
			for _, row := range marked.want {
				want = slices.Insert(want, 0, "bob (person:bob): "+row)
			}
			if !slices.Equal(held, want) {
				t.Errorf("the table holds %q, want %q", held, want)
			}
			if apart := storetest.AgentMarksApart(t, database); len(apart) != 0 {
				t.Errorf("the older tables differ from user_agents for %q", apart)
			}
		})
	}
}
