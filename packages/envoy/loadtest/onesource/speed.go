package onesource

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	fixedCalculation = `select count(*) from generate_series(1, 3000) a, generate_series(1, 4000) b where (a * b) % 7 = 3`
	turnsCalculation = `select count(*) from generate_series(1, 1000) a, generate_series(1, 4000) b where (a * b) % 7 = 3`
)

func withSpeed(ctx context.Context, log *Log, config *pgx.ConnConfig, run func() (Hour, error)) (Hour, error) {
	var had, has map[string]string
	if err := onDatabase(ctx, config, func(db *pgx.Conn) (err error) { had, err = indexesByTable(ctx, db); return err }); err != nil {
		return Hour{}, err
	}
	before := speed(ctx, log, config, fixedCalculation)
	hour, err := run()
	if err != nil {
		return hour, err
	}
	if err := onDatabase(ctx, config, func(db *pgx.Conn) (err error) { has, err = indexesByTable(ctx, db); return err }); err != nil {
		return hour, err
	}
	if tables := reindexed(had, has); len(tables) > 0 {
		hour.Broken = cmp.Or(hour.Broken, "the indexes of a table changed while it ran: "+strings.Join(tables, ", "))
	}
	hour.Fixed = &[2]float64{before, speed(ctx, log, config, fixedCalculation)}
	log.Say("a fixed calculation before and after this hour", Count("before_ms", hour.Fixed[0]), Count("after_ms", hour.Fixed[1]))
	return hour, nil
}

func speed(ctx context.Context, log *Log, config *pgx.ConnConfig, calculation string) (took float64) {
	if err := onDatabase(ctx, config, func(db *pgx.Conn) error {
		var rows int64
		began := time.Now()
		if err := db.QueryRow(ctx, calculation).Scan(&rows); err != nil {
			return Fail("the fixed calculation", err)
		}
		took = milliseconds(time.Since(began))
		return nil
	}); err != nil {
		log.Say("the fixed calculation has no time", Failure("why", err))
	}
	return took
}
