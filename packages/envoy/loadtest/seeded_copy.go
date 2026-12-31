package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sameMachineCopyTarget struct{ DSN string }

func (sameMachineCopyTarget) targetKind() string { return "same-machine" }

func (t sameMachineCopyTarget) targetDSN() string { return t.DSN }

func (sameMachineCopyTarget) existingStore() *store.Store { return nil }

var errNotSameMachine = errors.New("the database has to be on this machine: a loopback address or a socket")

func (t sameMachineCopyTarget) guard(context.Context, copyTargetProbe) (copyTargetInfo, error) {
	config, err := pgx.ParseConfig(t.DSN)
	if err != nil {
		return copyTargetInfo{}, errors.New("the address of the database cannot be read")
	}
	if address := net.ParseIP(config.Host); !strings.HasPrefix(config.Host, "/") && (address == nil || !address.IsLoopback()) {
		return copyTargetInfo{}, errNotSameMachine
	}
	return copyTargetInfo{Tier: t.targetKind(), DatabaseName: config.Database}, nil
}

func runSeededCopy(args []string) error {
	fs := newCommandFlagSet("seeded-copy", "-pg-file <file> -out <directory> -credentials <directory>",
		`Writes the record (copy.json) that a load needs, for a database of made-up rows on this machine
that no loadgen copy has multiplied, and makes the credentials of the load's callers in it. The record
has multiple 1, and its writes go to the projects of every event of the rows. It refuses a database
elsewhere and one that was restored from a dump of production.`)
	pgFile := fs.String("pg-file", "", "a file with the address of the database, as postgres://...")
	out := fs.String("out", "", "the directory for copy.json")
	credentials := fs.String("credentials", "", "the directory for the credentials, of mode 700")
	lifetime := fs.Duration("lifetime", 48*time.Hour, "how long the credentials are good for")
	if err := parseCommandFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *pgFile == "" || *out == "" || *credentials == "" || *lifetime <= 0 || fs.NArg() > 0 {
		return errors.New("-pg-file, -out and -credentials are required, and -lifetime must be positive")
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	target := sameMachineCopyTarget{DSN: pg}
	rec, err := seededCopy(ctx, target, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := saveCopyRecord(*out, rec, log.New(os.Stderr, "", 0)); err != nil {
		return err
	}
	return mintMixCredentials(ctx, target, *rec, *credentials, *lifetime)
}

func seededCopy(ctx context.Context, target copyTarget, now time.Time) (*copyRecord, error) {
	info, err := target.guard(ctx, nil)
	if err != nil {
		return nil, err
	}
	database, err := store.Open(ctx, target.targetDSN())
	if err != nil {
		return nil, fmt.Errorf("open the database of made-up rows: %w", err)
	}
	defer database.Pool.Close()
	source, restored, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	if restored && source.Kind != copySourceSeed {
		return nil, errors.New("the database was restored from no seed: loadgen copy makes its record")
	}
	var first, last *time.Time
	if err := database.Pool.QueryRow(ctx, `select min(created_at), max(created_at) from events`).Scan(&first, &last); err != nil {
		return nil, fmt.Errorf("read the first and the last event: %w", err)
	}
	if first == nil {
		return nil, errors.New("the database holds no event")
	}
	end := last.UTC().Add(time.Microsecond)
	rec, err := runCopyCensus(ctx, database.Pool, end, first.UTC(), end, info)
	if err != nil {
		return nil, fmt.Errorf("census: %w", err)
	}
	if rec.ProjectSpans, err = readProjectSpans(ctx, database.Pool); err != nil {
		return nil, err
	}
	openChecks, err := countOpenChecks(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	rec.Multiple = 1
	rec.MultipleRule = copyMultipleRule{Rule: copyRuleGivenMultiple, SourceCounts: copySourceCounts(rec, func(k copyKindCount) int64 { return k.Clone }, openChecks)}
	rec.MultipleRule.CopyCounts = rec.MultipleRule.SourceCounts
	rec.CopyID = "made-up-rows"
	rec.StartedAt, rec.FinishedAt = now, now
	rec.Source = copySource{Kind: copySourceSeed, SnapshotTime: end, BuildStartedAt: end}
	rec.markReady(now)
	return rec, nil
}
