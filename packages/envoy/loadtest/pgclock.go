package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

const pgClockReads = 10

type pgClocks struct {
	Start *pgClockReading `json:"start,omitempty"`
	End   *pgClockReading `json:"end,omitempty"`
}

type pgClockReading struct {
	Reads    int      `json:"reads,omitempty"`
	RTTMsMin *float64 `json:"rtt_ms_min,omitempty"`
	RTTMsP50 *float64 `json:"rtt_ms_p50,omitempty"`
	OffsetMs *float64 `json:"offset_ms,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func readPGClock(ctx context.Context, url string) pgClockReading {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return pgClockReading{Error: fmt.Sprintf("connect: %v", err)}
	}
	defer conn.Close(context.Background())
	return measurePGClock(ctx, time.Now, func(ctx context.Context) (time.Time, error) {
		return readPGClockTime(ctx, conn)
	})
}

func readPGClockTime(ctx context.Context, conn *pgx.Conn) (time.Time, error) {
	var at time.Time
	err := conn.QueryRow(ctx, "select clock_timestamp()", pgx.QueryExecModeSimpleProtocol).Scan(&at)
	return at, err
}

func measurePGClock(ctx context.Context, now func() time.Time, read func(context.Context) (time.Time, error)) pgClockReading {
	const n = pgClockReads
	rtts := make([]float64, 0, n)
	var best, bestOffset time.Duration
	for i := range n {
		sent := now()
		pg, err := read(ctx)
		got := now()
		if err != nil {
			return pgClockReading{Error: fmt.Sprintf("read %d of %d of select clock_timestamp(): %v", i+1, n, err)}
		}
		rtt := got.Sub(sent)
		if i == 0 || rtt < best {
			best, bestOffset = rtt, pg.Sub(sent.Add(rtt/2))
		}
		rtts = append(rtts, durationMs(rtt))
	}
	minMs, p50Ms, offsetMs := durationMs(best), mkStat(rtts).P50, durationMs(bestOffset)
	return pgClockReading{Reads: n, RTTMsMin: &minMs, RTTMsP50: &p50Ms, OffsetMs: &offsetMs}
}

func durationMs(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func logPGClock(lg *log.Logger, when string, r pgClockReading) {
	if r.Error != "" {
		lg.Printf("meta: pg clock at the %s: %s", when, r.Error)
		return
	}
	lg.Printf("meta: pg clock at the %s: Postgres is %+.2f ms from loadgen, round trip %.2f ms min, %.2f ms p50 over %d reads",
		when, *r.OffsetMs, *r.RTTMsMin, *r.RTTMsP50, r.Reads)
}
