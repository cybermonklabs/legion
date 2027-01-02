package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

//go:embed testdata/roster/presence.json
var rosterFixture []byte

const (
	rosterCycle        = 90 * time.Second
	rosterTick         = 100 * time.Millisecond
	rosterWritesAtOnce = 32
	rosterWriteTimeout = 10 * time.Second
)

func rosterRecords(n int) ([]native.Presence, error) {
	var shapes []json.RawMessage
	if err := json.Unmarshal(rosterFixture, &shapes); err != nil {
		return nil, fmt.Errorf("the embedded fixture testdata/roster/presence.json: %w", err)
	}
	records := make([]native.Presence, n)
	for k := range records {
		shape := shapes[k%len(shapes)]
		captured, err := native.DecodePresence(shape)
		if err != nil {
			return nil, fmt.Errorf("the embedded fixture testdata/roster/presence.json: %w", err)
		}
		own := bytes.ReplaceAll(shape, []byte(captured.SessionID), []byte(listseed.SessionID(k)))
		if records[k], err = native.DecodePresence(own); err != nil {
			return nil, err
		}
	}
	return records, nil
}

type roster struct {
	records []native.Presence
	clock   clock.Clock
	write   func(context.Context, native.Presence) error
	lg      *log.Logger
}

func (r *roster) writesBy(elapsed time.Duration) int {
	n := len(r.records)
	return n + int(int64(n)*elapsed.Milliseconds()/rosterCycle.Milliseconds())
}

func (r *roster) writeRange(ctx context.Context, from, to int) error {
	writes, writing := errgroup.WithContext(ctx)
	writes.SetLimit(rosterWritesAtOnce)
	for i := max(from, to-len(r.records)); i < to && writing.Err() == nil; i++ {
		record := r.records[i%len(r.records)]
		writes.Go(func() error {
			bounded, cancel := r.clock.WithTimeout(writing, rosterWriteTimeout)
			defer cancel()
			return r.write(bounded, record)
		})
	}
	return writes.Wait()
}

func (r *roster) keep(ctx context.Context) error {
	start, written := r.clock.Now(), len(r.records)
	if err := r.writeRange(ctx, 0, written); err != nil {
		return err
	}
	r.lg.Printf("the presence bucket holds %d sessions, each written again every %s", written, rosterCycle)
	failing := false
	for r.clock.Sleep(ctx, rosterTick) == nil {
		owed := r.writesBy(r.clock.Now().Sub(start))
		err := r.writeRange(ctx, written, owed)
		written = owed
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && !failing:
			r.lg.Printf("a write failed, and each later cycle writes its session again: %v", err)
		case err == nil && failing:
			r.lg.Printf("the writes succeed again")
		}
		failing = err != nil
	}
	return nil
}

func runRoster(args []string) error {
	fs := newCommandFlagSet("roster", flag.ExitOnError)
	stack := fs.String("stack", "", "the stack.json of the stack whose presence bucket is written (default $LOADTEST_ROOT/stack.json)")
	sessions := fs.Int("sessions", listSeedSizes().Sessions, "the sessions to keep in the bucket: ses-list-00000 onward, as loadgen seed-lists names them")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *sessions < 1 {
		return errors.New("-sessions must be 1 or more")
	}
	url, _, _, err := backlogTarget(*stack, "")
	if err != nil {
		return err
	}
	records, err := rosterRecords(*sessions)
	if err != nil {
		return err
	}
	nc, err := connectNATS(url, nats.Name("loadgen-roster"), nats.MaxReconnects(-1))
	if err != nil {
		return err
	}
	defer nc.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	r := &roster{records: records, clock: clock.Real(), lg: log.New(os.Stderr, "roster: ", log.LstdFlags|log.LUTC),
		write: func(ctx context.Context, record native.Presence) error {
			_, err := presence.Write(ctx, nc, record.SessionID, record)
			return err
		}}
	return r.keep(ctx)
}
