package onesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const noPlan = "none"

type entry struct{ id, of string }

type counter struct {
	Use
	since time.Time
}

func everyCount(ctx context.Context, db *pgx.Conn) (map[entry]counter, error) {
	return countedAt(ctx, db, true)
}

func countedAt(ctx context.Context, db *pgx.Conn, top bool) (map[entry]counter, error) {
	rows, err := db.Query(ctx, `select queryid::text, userid::text, calls::float8, total_exec_time::float8, shared_blk_read_time::float8, (shared_blks_hit + shared_blks_read)::float8, stats_since
		from pg_stat_statements(false) where toplevel = $1 and queryid is not null and dbid = (select oid from pg_database where datname = current_database())`, top)
	if err != nil {
		return nil, Fail("every statement that the database counts", err)
	}
	all := map[entry]counter{}
	var key entry
	var now counter
	if _, err := pgx.ForEachRow(rows, []any{&key.id, &key.of, &now.Calls, &now.ExecMs, &now.ReadMs, &now.Pages, &now.since}, func() error {
		all[key] = now
		return nil
	}); err != nil {
		return nil, Fail("every statement that the database counts", err)
	}
	return all, nil
}

func gained(before, after map[entry]counter) (all map[string]Use, forgot []string) {
	all = map[string]Use{}
	for key, now := range after {
		was, known := before[key]
		switch use := now.Use; {
		case known && !now.since.Equal(was.since):
			forgot = append(forgot, key.id)
		case known:
			use = use.minus(was.Use)
			fallthrough
		default:
			if use.Calls > 0 {
				all[key.id] = all[key.id].plus(use)
			}
		}
	}
	for key := range before {
		if _, still := after[key]; !still {
			forgot = append(forgot, key.id)
		}
	}
	slices.Sort(forgot)
	forgot = slices.Compact(forgot)
	for _, id := range forgot {
		delete(all, id)
	}
	return all, forgot
}

func textsOf(ctx context.Context, db *pgx.Conn) (map[string]string, error) {
	return textsAt(ctx, db, true)
}

func outlinesWithin(ctx context.Context, db *pgx.Conn) (map[string]Word, error) {
	texts, err := textsAt(ctx, db, false)
	if err != nil || len(texts) == 0 {
		return nil, err
	}
	here, err := column(ctx, db, namesHere)
	if err != nil {
		return nil, Fail("the names of the tables and functions", err)
	}
	names := map[string]bool{}
	for _, name := range here {
		names[name] = true
	}
	outlines := map[string]Word{}
	for id, text := range texts {
		outlines[id] = Outlined(text, names)
	}
	return outlines, nil
}

func textsAt(ctx context.Context, db *pgx.Conn, top bool) (map[string]string, error) {
	rows, err := db.Query(ctx, `select queryid::text, min(query) from pg_stat_statements where toplevel = $1 and queryid is not null and dbid = (select oid from pg_database where datname = current_database()) group by 1`, top)
	if err != nil {
		return nil, Fail("the statements that the database counts", err)
	}
	texts := map[string]string{}
	var id, text string
	if _, err := pgx.ForEachRow(rows, []any{&id, &text}, func() error {
		texts[id] = text
		return nil
	}); err != nil {
		return nil, Fail("the statements that the database counts", err)
	}
	return texts, nil
}

// GenericPlans gives the shape of the plan that PostgreSQL makes for each statement without its
// values, as a fingerprint. A statement that has no plan, such as a commit, gets a word that says so.
func GenericPlans(ctx context.Context, db *pgx.Conn, texts map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for id, text := range texts {
		out[id] = noPlan
		results, err := db.PgConn().Exec(ctx, "begin read only; explain (generic_plan, costs off, format json) "+text).ReadAll()
		if err == nil && len(results) == 2 && len(results[1].Rows) == 1 {
			plan, err := ReadPlan(results[1].Rows[0][0])
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256([]byte(plan.Shape()))
			out[id] = hex.EncodeToString(sum[:6])
		}
		if _, err := db.Exec(ctx, `rollback`); err != nil {
			return nil, Fail("the plan of a statement without its values", err)
		}
	}
	return out, nil
}

func (b *Beside) everyStatement(ctx context.Context, db *pgx.Conn, uses map[string]Use) (map[string]Statement, error) {
	all, texts := map[string]Statement{}, map[string]string{}
	for id, use := range uses {
		all[id] = Statement{Use: use.rounded()}
	}
	counted, err := textsOf(ctx, db)
	if err != nil {
		return nil, err
	}
	for id := range all {
		if text, known := counted[id]; known {
			texts[id] = text
		}
	}
	plans, err := GenericPlans(ctx, db, texts)
	if err != nil {
		return nil, err
	}
	without := 0
	for id, shape := range plans {
		all[id] = Statement{Use: all[id].Use, Plans: []string{shape}}
		if shape == noPlan {
			without++
		}
	}
	b.Log.Say("every statement that the database counted in the hour", Count("statements", len(all)), Count("without_a_plan", without))
	return all, nil
}

func (u Use) rounded() Use {
	hundredth := func(value float64) float64 { return math.Round(value*100) / 100 }
	return Use{u.Calls, hundredth(u.ExecMs), hundredth(u.ReadMs), hundredth(u.LockMs), u.Pages}
}
