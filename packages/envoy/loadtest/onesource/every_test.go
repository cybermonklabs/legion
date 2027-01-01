package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestAStatementGetsThePlanThatItHasWithoutItsValues(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `create table public.planned (id int primary key, word text); insert into public.planned select n, 'a planted word' from generate_series(1, 5000) n; analyze public.planned`)
	texts := map[string]string{
		"one": `select word from planned where id = $1`, "like it": `select word from planned where id = $1 and word is not null`, "write": `insert into planned (id, word) values ($1, $2)`, "take away": `delete from planned`,
		"end": `commit`, "wrong": `select no_such_column from planned`, "two": `-- a word
			select word from planned`,
	}
	before, err := onesource.GenericPlans(context.Background(), conn, texts)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"one": true, "like it": true, "write": true, "take away": true, "two": true, "end": false, "wrong": false} {
		if got := before[id]; (got != "none") != want || len(got) > 12 {
			t.Errorf("the plan of %q is %q; want one: %v", id, got, want)
		}
	}
	if before["one"] != before["like it"] || before["one"] == before["two"] {
		t.Errorf("the plans by key are %q and %q, the one of the whole table %q; want the same one and another", before["one"], before["like it"], before["two"])
	}
	var rows int
	if err := conn.QueryRow(context.Background(), `select count(*) from planned`).Scan(&rows); err != nil || rows != 5000 {
		t.Errorf("%d rows are left, %v; want that no statement ran", rows, err)
	}
	mustExec(t, conn, `alter table public.planned drop constraint planned_pkey`)
	after, err := onesource.GenericPlans(context.Background(), conn, texts)
	if err != nil {
		t.Fatal(err)
	}
	if after["one"] == before["one"] || after["two"] != before["two"] {
		t.Errorf("without its index the statement has the plan %q, and the other one %q; want another plan and the same one", after["one"], after["two"])
	}
}

func ran(ctx context.Context, db *pgx.Conn, statement string) error {
	_, err := db.Exec(ctx, statement)
	return err
}

func TestAnHourCountsEveryStatementOfItsOwnTimeAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var log bytes.Buffer
	b := beside(t, &log)
	b.Every = true
	db, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if err := onesource.Named(ctx, db); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, db, `create extension if not exists pg_stat_statements`)
	mustExec(t, db, `create table public.counted (id int)`)
	const early, within = `select count(*) from counted where id is null`, `select count(*) from counted where id is not null`
	idOf := func(text string) (id string) {
		var raw []byte
		if err := db.QueryRow(ctx, `explain (verbose, format json) `+text).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		plan, err := onesource.ReadPlan(raw)
		if err != nil {
			t.Fatal(err)
		}
		return onesource.IDOf(plan)
	}
	for range 300 {
		mustExec(t, db, within)
	}
	warmed, first := false, true
	b.Paces = []onesource.Pace{{Name: "the warm-up", Every: time.Hour, Ready: func(ctx context.Context) (onesource.Timed, error) {
		warmed = true
		return nil, errors.Join(onesource.ErrLeftOut, ran(ctx, db, early))
	}}}
	b.Five = time.Second
	b.Mark = func(ctx context.Context) error {
		if !first {
			return nil
		}
		first = false
		return errors.Join(ran(ctx, db, within), ran(ctx, db, within))
	}
	from := time.Now().Add(2 * time.Second)
	hour, err := b.Run(ctx, from, from.Add(2*time.Second))
	if !warmed || first {
		t.Fatalf("the warm-up ran: %v, and the first part of the hour ended: %v", warmed, !first)
	}
	if err != nil || hour.Broken != "" {
		t.Fatalf("the hour ends with %v, broken %q", err, hour.Broken)
	}
	if one, ok := hour.Every[idOf(early)]; ok {
		t.Errorf("a statement of the warm-up counts %+v; want that it does not", one)
	}
	if one := hour.Every[idOf(within)]; one.Use.Calls != 2 || one.Use.ExecMs <= 0 || len(one.Plans) != 1 || len(one.Plans[0]) != 12 {
		t.Errorf("a statement of the hour counts %+v; want two calls with a plan", one)
	}
	if !strings.Contains(log.String(), `"what":"every statement that the database counted in the hour"`) {
		t.Errorf("the log does not say how many statements it counted: %s", log.String())
	}
}
