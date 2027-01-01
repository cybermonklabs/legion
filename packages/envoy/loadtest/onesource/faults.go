package onesource

import (
	"context"
	_ "embed"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed faults.sql
var faultsSQL string

const (
	allComments  = 100
	ofAClone     = 10
	percentIn    = ":percent"
	laterClosing = "closed: a later time of the state"
)

// Faults counts the rows that no longer equal their facts in the graph, and says for each column how
// many. percent is the part of the comments that it reads. A question that was closed again later
// keeps the time of its first answer in the row, which stops no migration, so it does not count.
func Faults(ctx context.Context, log *Log, config *pgx.ConnConfig, percent int) (int64, error) {
	db, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return 0, Fail("connecting for the comparison", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, Fail("the comparison", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		return 0, Fail("the comparison", err)
	}
	var faults int64
	lines := 0
	for statement := range strings.SplitSeq(strings.ReplaceAll(faultsSQL, percentIn, strconv.Itoa(percent)), ";\n") {
		rows, err := tx.Query(ctx, statement, pgx.QueryExecModeExec)
		if err != nil {
			return 0, Fail("the comparison", err)
		}
		var item, what string
		var of, differ int64
		if len(rows.FieldDescriptions()) == 0 {
			rows.Close()
		} else if _, err := pgx.ForEachRow(rows, []any{&item, &what, &of, &differ}, func() error {
			if lines++; what != laterClosing {
				faults += differ
			}
			log.Say("compared with the graph", Name("item", Word(item)), Name("check", Word(what)), Count("of", of), Count("differ", differ))
			return nil
		}); err != nil {
			return 0, Fail("the comparison", err)
		}
		if err := rows.Err(); err != nil {
			return 0, Fail("the comparison", err)
		}
	}
	if lines == 0 {
		return 0, Refuse("the comparison compared nothing")
	}
	return faults, nil
}

// StillGoing counts the short answers that the copy itself holds. The scrub and the shift of the
// times change such a row and not its node, so a migration would stop on it.
func StillGoing(ctx context.Context, db *pgx.Conn) (rows int64, err error) {
	if err := db.QueryRow(ctx, `select count(*) from `+runsTable).Scan(&rows); err != nil {
		return 0, Fail("the short answers of the copy", err)
	}
	return rows, nil
}

const anyRows = -1

var firstLine = regexp.MustCompile(`\A-- rows((?: [a-z_]+\.[a-z0-9_]+=(?:[1-9][0-9]{0,8}|any))+)\r?\n`)

func rowsSaid(file string) (map[string]int64, error) {
	said := firstLine.FindStringSubmatch(file)
	if said == nil {
		return nil, Refuse("the first line of a file that repairs rows is not -- rows <schema>.<table>=<number> and so on")
	}
	named, exact := map[string]int64{}, false
	for _, one := range strings.Fields(said[1]) {
		table, number, _ := strings.Cut(one, "=")
		many, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			many = anyRows
		}
		named[table], exact = many, exact || many != anyRows
	}
	if !exact {
		return nil, Refuse("the first line of a file that repairs rows names no number")
	}
	return named, nil
}

func repair(ctx context.Context, log *Log, db *pgx.Conn, file string) (map[string]int64, error) {
	const step = "the file that repairs rows"
	stopped := func(err error) error {
		if server := new(pgconn.PgError); errors.As(err, &server) {
			return unanswered{Fail(step, err)}
		}
		return Fail(step, err)
	}
	named, err := rowsSaid(file)
	if err != nil {
		return nil, unanswered{err}
	}
	if _, err := db.Exec(ctx, `begin`); err != nil {
		return nil, Fail(step, err)
	}
	defer func() { _, _ = db.Exec(context.WithoutCancel(ctx), `rollback`) }()
	if _, err := db.PgConn().Exec(ctx, file).ReadAll(); err != nil {
		return nil, stopped(err)
	}
	if db.PgConn().TxStatus() != 'T' {
		return nil, unanswered{Refuse("the file that repairs rows ended its transaction itself")}
	}
	rows, err := db.Query(ctx, `select schemaname || '.' || relname, n_tup_ins + n_tup_upd + n_tup_del from pg_stat_xact_all_tables where n_tup_ins + n_tup_upd + n_tup_del > 0 and schemaname not in ('pg_catalog', 'pg_toast')`)
	if err != nil {
		return nil, Fail(step, err)
	}
	changed, repairs := map[string]int64{}, false
	for table := range named {
		changed[table] = 0
	}
	var table string
	var many int64
	if _, err := pgx.ForEachRow(rows, []any{&table, &many}, func() error {
		changed[table], repairs = many, repairs || named[table] != anyRows
		return nil
	}); err != nil {
		return nil, Fail(step, err)
	}
	right := true
	for _, table := range slices.Sorted(maps.Keys(changed)) {
		many, known := named[table]
		as := known && (many == anyRows || changed[table] == many || !repairs)
		right = right && as
		log.Say("the rows that a file changes in a table", Name("table", Word(table)), Count("rows", changed[table]), Yes("as_its_first_line_says", as))
	}
	if !right {
		return nil, unanswered{Refuse("the file that repairs rows would change other rows than its first line says")}
	}
	if _, err := db.Exec(ctx, `commit`); err != nil {
		return nil, stopped(err)
	}
	return changed, nil
}
