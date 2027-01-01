package onesource

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The fixed calculation reads no table, so its time tells whether the machine is the same one before
// and after an hour. It is the one of loadgen server-speed.
const fixedCalculation = `select count(*) from generate_series(1, 3000) a, generate_series(1, 4000) b where (a * b) % 7 = 3`

func withSpeed(ctx context.Context, log *Log, config *pgx.ConnConfig, run func() (Hour, error)) (Hour, error) {
	before := speed(ctx, log, config)
	hour, err := run()
	if err != nil {
		return hour, err
	}
	hour.Fixed = &[2]float64{before, speed(ctx, log, config)}
	log.Say("a fixed calculation before and after this hour", Count("before_ms", hour.Fixed[0]), Count("after_ms", hour.Fixed[1]))
	return hour, nil
}

func speed(ctx context.Context, log *Log, config *pgx.ConnConfig) (took float64) {
	if err := onDatabase(ctx, config, func(db *pgx.Conn) error {
		var rows int64
		began := time.Now()
		if err := db.QueryRow(ctx, fixedCalculation).Scan(&rows); err != nil {
			return Fail("the fixed calculation", err)
		}
		took = milliseconds(time.Since(began))
		return nil
	}); err != nil {
		log.Say("the fixed calculation has no time", Failure("why", err))
	}
	return took
}
