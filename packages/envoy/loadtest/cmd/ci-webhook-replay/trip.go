package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	tripReads = 300
	tripUnder = 100 * time.Microsecond
	tripOver  = 200 * time.Microsecond
)

type roundTrip struct {
	When      string  `json:"when"`
	DirectMS  float64 `json:"direct_ms"`
	ThroughMS float64 `json:"through_ms"`
	AddedMS   float64 `json:"added_ms"`
}

func trip(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("trip", flag.ContinueOnError)
	direct := flags.String("database", "", "the database's own URL")
	through := flags.String("through", "", "its URL through the relay")
	asked := flags.Duration("trip", 0, "the time that the relay was asked to add to a round trip")
	when := flags.String("when", "", "the name of this measurement")
	out := flags.String("out", "", "the file that gets the measured round trips as one more line of JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *direct == "" || *through == "" || *asked <= 0 || *when == "" || *out == "" {
		return errors.New("trip needs -database, -through, -when, -out and a -trip above 0")
	}
	own, err := medianTrip(ctx, *direct)
	if err != nil {
		return fmt.Errorf("measure a round trip to the database: %w", err)
	}
	relayed, err := medianTrip(ctx, *through)
	if err != nil {
		return fmt.Errorf("measure a round trip through the relay: %w", err)
	}
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	body, err := json.Marshal(roundTrip{When: *when, DirectMS: ms(own), ThroughMS: ms(relayed), AddedMS: ms(relayed - own)})
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(append(body, '\n'))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return tripHolds(relayed-own, *asked)
}

func tripHolds(added, asked time.Duration) error {
	if least, most := asked-tripUnder, asked+tripOver; added < least || added > most {
		return fmt.Errorf("the relay adds %v to a round trip, want %v to %v", added, least, most)
	}
	return nil
}

func medianTrip(ctx context.Context, url string) (time.Duration, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)
	took := make([]time.Duration, tripReads)
	for i := range took {
		began := time.Now()
		if _, err := conn.Exec(ctx, `select 1`); err != nil {
			return 0, err
		}
		took[i] = time.Since(began)
	}
	slices.Sort(took)
	return took[len(took)/2], nil
}
