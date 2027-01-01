package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts/independent"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func main() {
	project := flag.String("project", "", "the project to read, which is the scope of the answer")
	database := flag.String("database", "", "the Postgres URL to read")
	to := flag.String("to", "", "the moment of the reading, RFC 3339; this moment by default")
	flag.Parse()
	if err := run(context.Background(), os.Stdout, *project, *database, *to); err != nil {
		fmt.Fprintf(os.Stderr, "independent: %v\n", err)
		os.Exit(1)
	}
}

type report struct {
	Project          string    `json:"project"`
	Moment           time.Time `json:"moment"`
	Issues           int       `json:"issues"`
	ReadByOtherSteps int       `json:"read_by_other_steps"`
	Facts            []entry   `json:"facts"`
}

type entry struct {
	IssueKey     string             `json:"issue_key"`
	HoursByPhase map[string]float64 `json:"hours_by_phase"`
	WorkHours    float64            `json:"work_hours"`
	ReviewRounds int                `json:"review_rounds"`
	Root         bool               `json:"root"`
	RootKey      string             `json:"root_key"`
}

func run(ctx context.Context, out io.Writer, project, database, to string) error {
	if project == "" {
		return fmt.Errorf("name the project to read with -project")
	}
	if database == "" {
		return fmt.Errorf("name the database to read with -database <url>")
	}
	window := independent.Window{To: time.Now().UTC()}
	if to != "" {
		at, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return fmt.Errorf("read -to %q as a moment: %w", to, err)
		}
		window.To = at.UTC()
	}
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pool.Close()
	reading, err := independent.Read(ctx, store.NewPool(pool), independent.Scope{Project: project}, window)
	if err != nil {
		return err
	}
	printed := report{
		Project:          reading.Scope.Project,
		Moment:           reading.Window.To,
		Issues:           len(reading.Issues),
		ReadByOtherSteps: len(reading.OtherSteps),
		Facts:            make([]entry, 0, len(reading.Issues)),
	}
	for _, key := range slices.Sorted(maps.Keys(reading.Issues)) {
		facts := reading.Issues[key]
		printed.Facts = append(printed.Facts, entry{
			IssueKey: key, HoursByPhase: facts.PhaseHours, WorkHours: facts.WorkHours,
			ReviewRounds: facts.ReviewRounds, Root: facts.Root, RootKey: facts.Tree,
		})
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(printed); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}
	return nil
}
