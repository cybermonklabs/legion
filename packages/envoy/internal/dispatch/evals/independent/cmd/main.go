package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/evals/independent"
)

func main() {
	project := flag.String("project", "", "the project to read")
	database := flag.String("database", "", "the Postgres URL to read")
	from := flag.String("from", "", "the start of the window, RFC 3339")
	to := flag.String("to", "", "the end of the window, RFC 3339, not included")
	flag.Parse()
	if err := run(*project, *database, *from, *to); err != nil {
		fmt.Fprintf(os.Stderr, "independent: %v\n", err)
		os.Exit(1)
	}
}

func run(project, database, from, to string) error {
	if project == "" {
		return errors.New("name the project to read with -project")
	}
	if database == "" {
		return errors.New("name the database to read with -database <url>")
	}
	var window independent.Window
	for _, one := range []struct {
		name, value string
		into        *time.Time
	}{{"-from", from, &window.From}, {"-to", to, &window.To}} {
		if one.value == "" {
			return fmt.Errorf("name the window with -from and -to")
		}
		at, err := time.Parse(time.RFC3339, one.value)
		if err != nil {
			return fmt.Errorf("read %s %q as a moment: %w", one.name, one.value, err)
		}
		*one.into = at.UTC()
	}
	if !window.From.Before(window.To) {
		return fmt.Errorf("-from %s must be before -to %s", from, to)
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		return fmt.Errorf("read -database: %w", err)
	}
	config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pool.Close()
	reading, err := independent.Read(ctx, pool, project, window)
	if err != nil {
		return err
	}
	report, err := json.MarshalIndent(reading, "", "  ")
	if err != nil {
		return fmt.Errorf("write the reading: %w", err)
	}
	fmt.Printf("%s\n", report)
	return nil
}
