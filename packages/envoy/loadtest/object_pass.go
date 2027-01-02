package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	objectPassColumn   = "block_index_event_cursors.object_nodes_finished_at"
	objectPassInterval = 10 * time.Minute

	objectPassSinceStart = "after the worker's start"
	objectPassNotDue     = "before the worker's start"
)

var errObjectPass = errors.New("the servers' first object pass has not ended")

type objectPass struct {
	Build           string           `json:"build"`
	WorkerStartedAt time.Time        `json:"worker_started_at"`
	LimitS          float64          `json:"limit_s"`
	Column          bool             `json:"column"`
	FinishedAt      *time.Time       `json:"finished_at"`
	AgeS            *float64         `json:"age_s"`
	Ended           string           `json:"ended,omitempty"`
	WaitedS         float64          `json:"waited_s"`
	Lines           *objectPassLines `json:"lines"`
}

type objectPassLines struct {
	Lines           int64 `json:"lines"`
	ObjectNodes     int64 `json:"object_nodes"`
	OrphansGone     int64 `json:"orphans_gone"`
	StaleLensesGone int64 `json:"stale_lenses_gone"`
}

func (p *objectPass) wait(ctx context.Context, clk clock.Clock, conn *pgx.Conn, limit time.Duration) error {
	p.LimitS = limit.Seconds()
	if err := conn.QueryRow(ctx, `select exists (select from pg_attribute where attrelid = to_regclass('public.block_index_event_cursors') and attname = 'object_nodes_finished_at' and not attisdropped)`).Scan(&p.Column); err != nil {
		return fmt.Errorf("read whether the database has %s: %w", objectPassColumn, err)
	}
	if !p.Column {
		return nil
	}
	for began := clk.Now(); ; {
		p.FinishedAt, p.AgeS = nil, nil
		err := conn.QueryRow(ctx, `select object_nodes_finished_at, extract(epoch from now() - object_nodes_finished_at)::float8 from public.block_index_event_cursors where build_commit = $1`, p.Build).Scan(&p.FinishedAt, &p.AgeS)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read %s of build %s: %w", objectPassColumn, p.Build, err)
		}
		waited := clk.Now().Sub(began)
		p.WaitedS = waited.Seconds()
		switch {
		case p.FinishedAt != nil && p.FinishedAt.After(p.WorkerStartedAt):
			p.Ended = objectPassSinceStart
			return nil
		case p.AgeS != nil && *p.AgeS < objectPassInterval.Seconds():
			p.Ended = objectPassNotDue
			return nil
		case waited >= limit:
			return fmt.Errorf("%w: after %.0f s of waiting, %s of build %s holds no time after the worker's start at %s and none of the last ten minutes",
				errObjectPass, p.WaitedS, objectPassColumn, p.Build, stampUTC(p.WorkerStartedAt))
		}
		if err := clk.Sleep(ctx, min(startTablesPoll, limit-waited)); err != nil {
			return err
		}
	}
}

func objectPassCommand(ctx context.Context, clk clock.Clock, dsnFile, since, build string, limit time.Duration, out string) error {
	at, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return fmt.Errorf("-object-pass-since: %w", err)
	}
	conn, err := searchReadConn(ctx, dsnFile)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	p := objectPass{Build: build, WorkerStartedAt: at}
	return errors.Join(p.wait(ctx, clk, conn, limit), writeIndentedJSON(out, &p))
}

func readObjectPass(path, lines string) (*objectPass, error) {
	p, _, err := readStepFile[objectPass](path, "servers' object pass", "what start-tables -object-pass-since wrote", false)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(lines), &p.Lines); err != nil {
		return nil, fmt.Errorf("-object-pass-lines: %w", err)
	}
	return &p, nil
}

func (p *objectPass) text() string {
	if !p.Column {
		return "the database has no " + objectPassColumn + ", so no object pass was waited for"
	}
	if p.FinishedAt == nil || p.AgeS == nil {
		return "no object pass of build " + p.Build + " has a recorded end"
	}
	s := fmt.Sprintf("the last object pass of build %s ended at %s, %s and %.0f s before the check (waited %.0f s)", p.Build, stampUTC(*p.FinishedAt), p.Ended, *p.AgeS, p.WaitedS)
	switch l := p.Lines; {
	case l == nil:
		return s + "; what the passes wrote was not read from the workers' logs"
	case l.Lines == 0:
		return s + "; no pass has written anything since the worker's start"
	default:
		return s + fmt.Sprintf("; since the worker's start the passes WROTE %d object nodes, %d orphans gone and %d stale lenses gone (%d lines), so before the run's first load a fill of the copy is missing", l.ObjectNodes, l.OrphansGone, l.StaleLensesGone, l.Lines)
	}
}
