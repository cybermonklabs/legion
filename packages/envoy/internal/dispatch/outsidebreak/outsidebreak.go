package outsidebreak

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type key struct{}

func With(ctx context.Context, config *pgx.ConnConfig) context.Context {
	return context.WithValue(ctx, key{}, config)
}

func Of(ctx context.Context) *pgx.ConnConfig { return ctx.Value(key{}).(*pgx.ConnConfig) }

func Apart(config *pgx.ConnConfig, sql string, args ...any) {
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config.Copy())
	if err != nil {
		panic(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "set session_replication_role = replica"); err != nil {
		panic(err)
	}
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		panic(err)
	}
}

type Stale struct {
	State  string
	Answer *string
}

var stale sync.Map

func StaleOf(ask string) (Stale, bool) {
	held, ok := stale.LoadAndDelete(ask)
	if !ok {
		return Stale{}, false
	}
	println("OUTSIDE a save uses the ask it read as", held.(Stale).State)
	return held.(Stale), true
}

func ReadStale(config *pgx.ConnConfig, document string) {
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config.Copy())
	if err != nil {
		panic(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, "select id::text, state, answer::text from asks where block_artifact_id = $1", document)
	if err != nil {
		panic(err)
	}
	for rows.Next() {
		var ask string
		var held Stale
		if err := rows.Scan(&ask, &held.State, &held.Answer); err != nil {
			panic(err)
		}
		if _, kept := stale.LoadOrStore(ask, held); !kept {
			println("OUTSIDE a save read an ask as", held.State)
		}
	}
	time.Sleep(200 * time.Millisecond)
}

var seen sync.Map

func First(key string) bool {
	_, before := seen.LoadOrStore(key, true)
	return !before
}

func On(name string) bool { return os.Getenv("OUTSIDE_BREAK") == name }

const Tuple = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('ask', $1::text, 'answer_state', 'value', $2::text, now(), '{}', 0)`
