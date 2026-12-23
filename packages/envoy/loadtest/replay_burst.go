package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	burstLead    = 30 * time.Second
	burstWorkers = 8
	burstSuffix  = " (window-end burst)"
)

// The shell accepts decimal counts, including leading zeroes. flag.Int would read those as octal.
type replayBurstCount int

func (n replayBurstCount) String() string { return strconv.Itoa(int(n)) }

func (n *replayBurstCount) Set(value string) error {
	count, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("must be a non-negative whole number")
	}
	*n = replayBurstCount(count)
	return nil
}

type windowEndBurstIssue struct {
	key, title string
}

type windowEndBurstRecord struct {
	Issues       int       `json:"issues"`
	Suffix       string    `json:"suffix"`
	StartedAt    time.Time `json:"started_at,omitzero"`
	LastAnswerAt time.Time `json:"last_answer_at,omitzero"`
	OK           int       `json:"ok"`
	Failed       int       `json:"failed"`
	Late         int       `json:"late"`
	FirstError   string    `json:"first_error,omitempty"`
}

func (r *windowEndBurstRecord) failure() error {
	if r == nil || (r.Failed == 0 && r.Late == 0 && r.OK == r.Issues) {
		return nil
	}
	if r.FirstError != "" {
		return fmt.Errorf("replay window-end burst: %d of %d writes answered 2xx, %d failed, %d late: %s", r.OK, r.Issues, r.Failed, r.Late, r.FirstError)
	}
	return fmt.Errorf("replay window-end burst: %d of %d writes answered 2xx, %d failed, %d late", r.OK, r.Issues, r.Failed, r.Late)
}

// Read the seed titles of open issues the replay cannot close or change.
func readWindowEndBurstIssues(ctx context.Context, conn *pgx.Conn, n int, replayKeys []string) ([]windowEndBurstIssue, error) {
	rows, err := conn.Query(ctx, `
		select key, title from public.issues
		where closed_at is null and key <> all(coalesce($2::text[], '{}'))
		order by key
		limit $1`, n, replayKeys)
	if err != nil {
		return nil, fmt.Errorf("replay: read seed issues for window-end burst: %w", err)
	}
	var issues []windowEndBurstIssue
	var issue windowEndBurstIssue
	if _, err := pgx.ForEachRow(rows, []any{&issue.key, &issue.title}, func() error {
		issues = append(issues, issue)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("replay: read seed issues for window-end burst: %w", err)
	}
	if len(issues) < n {
		return nil, fmt.Errorf("-replay-window-end-burst requests %d issues, but the replay copy holds only %d open issues the replay does not write", n, len(issues))
	}
	return issues, nil
}

// These writes use the run's bearer, but none of the replay's action, pacing or end-state records.
func runWindowEndBurst(ctx context.Context, a *api, issues []windowEndBurstIssue, winStart, winEnd time.Time) windowEndBurstRecord {
	record := windowEndBurstRecord{Issues: len(issues), Suffix: burstSuffix}
	if len(issues) == 0 {
		return record
	}
	start := winEnd.Add(-burstLead)
	if start.Before(winStart) {
		start = winStart
	}
	if !sleepUntil(ctx, start) {
		return record
	}
	record.StartedAt = time.Now()
	actor := sessionActor("ses-window-end-burst")
	var next atomic.Int64
	var mu sync.Mutex
	var firstErrorAt int64
	var group sync.WaitGroup
	for range min(burstWorkers, len(issues)) {
		group.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(issues)); i = next.Add(1) - 1 {
				issue := issues[i]
				body := struct {
					Title string         `json:"title"`
					Actor map[string]any `json:"actor"`
				}{Title: issue.title + burstSuffix, Actor: actor}
				res := a.call(ctx, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(issue.key), who{}, body)
				mu.Lock()
				if res.err == nil {
					answered := time.Unix(0, res.end)
					if answered.After(record.LastAnswerAt) {
						record.LastAnswerAt = answered
					}
					if answered.After(winEnd) {
						record.Late++
					}
				}
				if res.ok() {
					record.OK++
				} else {
					record.Failed++
					if record.Failed == 1 || res.end < firstErrorAt {
						firstErrorAt = res.end
						if res.err != nil {
							record.FirstError = fmt.Sprintf("PATCH %s: %v", issue.key, res.err)
						} else {
							record.FirstError = fmt.Sprintf("PATCH %s: HTTP %d %s", issue.key, res.status, trunc(res.body))
						}
					}
				}
				mu.Unlock()
			}
		})
	}
	group.Wait()
	return record
}
