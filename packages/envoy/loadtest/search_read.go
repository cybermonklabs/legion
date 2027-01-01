package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchReadFile          = "search-read.json"
	expectSearchReadFlag    = "--expect-search-read"
	campaignSearchReadLimit = 20 * time.Minute
)

type searchRead struct {
	Expected            bool       `json:"expected"`
	Line                string     `json:"line,omitempty"`
	LimitS              float64    `json:"limit_s,omitempty"`
	DatabaseStartedAt   *time.Time `json:"database_started_at,omitempty"`
	ReadAt              *time.Time `json:"read_at,omitempty"`
	Pod                 string     `json:"pod,omitempty"`
	SinceDatabaseStartS *float64   `json:"since_database_start_s,omitempty"`
	WaitedS             *float64   `json:"waited_s,omitempty"`
}

func (r *searchRead) sinceStart() {
	if r.DatabaseStartedAt != nil && r.ReadAt != nil {
		r.SinceDatabaseStartS = new(r.ReadAt.Sub(*r.DatabaseStartedAt).Seconds())
	}
}

func (r *searchRead) text() string {
	const read = "the pages of search_items into the database machine's memory"
	switch {
	case !r.Expected:
		return "no server was expected to read " + read + ", so nothing was waited for"
	case r.DatabaseStartedAt == nil:
		return "the time to read " + read + " is unknown: no reading gives the database's start"
	case r.ReadAt == nil:
		return "no server had read " + read + " when the step's servers stopped, by their logs"
	}
	s := fmt.Sprintf("%s had read %s %.0f s after the database's start", r.Pod, read, r.ReadAt.Sub(*r.DatabaseStartedAt).Seconds())
	if r.WaitedS != nil {
		s += fmt.Sprintf(" (the load waited %.0f s for it)", *r.WaitedS)
	}
	return s
}

func searchReadRestartsText(dir string) []string {
	steps, err := filepath.Glob(filepath.Join(dir, "prewarm-*.json"))
	if err != nil {
		return []string{"the restarts' reads of search_items lost: " + err.Error()}
	}
	var lines []string
	for _, path := range steps {
		if !shapePrewarmStepFile.MatchString(filepath.Base(path)) {
			continue
		}
		step := strings.TrimSuffix(filepath.Base(path), ".json")
		p, _, err := readStepFile[struct {
			SearchRead *searchRead `json:"search_read"`
		}](path, "prewarm step", "a prewarm-report output", false)
		switch {
		case err != nil:
			lines = append(lines, "after the restart of "+step+" the read of search_items is lost: "+err.Error())
		case p.SearchRead != nil:
			lines = append(lines, "after the restart of "+step+" "+p.SearchRead.text()+"; its load went on without a wait")
		}
	}
	return lines
}

func searchReadInStep(step, line string, started *time.Time) (*searchRead, error) {
	r := &searchRead{Expected: true, Line: line}
	if started == nil {
		return r, nil
	}
	r.DatabaseStartedAt = new(started.UTC())
	said := " msg=" + strconv.Quote(line)
	_, err := eachStepLogLine(step, func(path, text string) {
		if !strings.Contains(text, said) {
			return
		}
		at, ok := serverLineTime([]byte(text))
		if !ok || at.Before(*started) || (r.ReadAt != nil && !at.Before(*r.ReadAt)) {
			return
		}
		r.ReadAt, r.Pod = &at, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), finalLogPrefix), finalLogSuffix)
	})
	r.sinceStart()
	return r, err
}

func printDatabaseStart(ctx context.Context, out io.Writer, dsnFile string) error {
	dsn, err := readNeighbourDSN(dsnFile)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the run's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var started time.Time
	if err := conn.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&started); err != nil {
		return fmt.Errorf("read the database's start: %w", err)
	}
	_, err = fmt.Fprintln(out, started.UTC().Format(time.RFC3339Nano))
	return err
}

func (c *campaign) searchReadWait(r campaignPlannedRun) time.Duration {
	if r.Kind == shapeKindControl || argAfterFlag(c.st.Config.ReplayArgs, expectSearchReadFlag) == "" {
		return 0
	}
	return campaignSearchReadLimit
}
