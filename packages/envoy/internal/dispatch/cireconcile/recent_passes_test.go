package cireconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	PassWindow = 24 * time.Hour

	PassStateRunning   PassState = "running"
	PassStateAbandoned PassState = "ended_without_completing"
)

type PassRecord struct {
	ID        int64       `json:"id"`
	Instance  string      `json:"instance"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	State     PassState   `json:"state"`
	Counts    *PassCounts `json:"counts"`
}

type PassCounts struct {
	RESTRequests int `json:"rest_requests"`
	Records      int `json:"records"`
	Heads        int `json:"heads"`
	HeadsKnown   int `json:"heads_known"`
}

const recentPasses = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`

func RecentPasses(ctx context.Context, pool *store.Pool, liveWindow time.Duration) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, Lease)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, recentPasses, liveWindow.Seconds(), PassWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	defer rows.Close()
	passes := []PassRecord{}
	for rows.Next() {
		pass, live, err := scanPass(rows)
		if err != nil {
			return nil, err
		}
		newest := len(passes) == 0
		pass.State = passState(pass, live && held && newest)
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	return passes, nil
}

func passState(pass PassRecord, running bool) PassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return PassStateRunning
	default:
		return PassStateAbandoned
	}
}

func scanPass(row pgx.Row) (pass PassRecord, live bool, err error) {
	var outcome *string
	var counts PassCounts
	if err := row.Scan(&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live); err != nil {
		return PassRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = PassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
