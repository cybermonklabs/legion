package onesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"

	"github.com/jackc/pgx/v5"
)

const noPlan = "none"

func everyCount(ctx context.Context, db *pgx.Conn) (map[string]Use, error) {
	rows, err := db.Query(ctx, `select queryid::text, sum(calls)::float8, sum(total_exec_time)::float8, sum(shared_blk_read_time)::float8, sum(shared_blks_hit + shared_blks_read)::float8
		from pg_stat_statements(false) where toplevel and queryid is not null and dbid = (select oid from pg_database where datname = current_database()) group by 1`)
	if err != nil {
		return nil, Fail("every statement that the database counts", err)
	}
	all := map[string]Use{}
	var id string
	var use Use
	if _, err := pgx.ForEachRow(rows, []any{&id, &use.Calls, &use.ExecMs, &use.ReadMs, &use.Pages}, func() error {
		all[id] = use
		return nil
	}); err != nil {
		return nil, Fail("every statement that the database counts", err)
	}
	return all, nil
}

func textsOf(ctx context.Context, db *pgx.Conn) (map[string]string, error) {
	rows, err := db.Query(ctx, `select queryid::text, min(query) from pg_stat_statements where toplevel and queryid is not null and dbid = (select oid from pg_database where datname = current_database()) group by 1`)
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

func (b *Beside) everyStatement(ctx context.Context, db *pgx.Conn, before, after map[string]Use) (map[string]Statement, error) {
	all, texts := map[string]Statement{}, map[string]string{}
	for id, use := range gained(before, after) {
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
