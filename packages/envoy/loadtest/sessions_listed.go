package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

const (
	listedSessionsPath  = "/api/v1/agents"
	listedSessionsEvery = time.Minute
)

type listedSessions struct {
	Path              string `json:"path"`
	Reads             int    `json:"reads"`
	Failed            int    `json:"failed"`
	LongestFailureRun int    `json:"longest_failure_run"`
	failureRun        int
	Lowest            *int64     `json:"lowest"`
	LowestAt          *time.Time `json:"lowest_at,omitempty"`
	Highest           *int64     `json:"highest"`
	LastError         string     `json:"last_error,omitempty"`
}

func (l *listedSessions) read(ctx context.Context, a *api) {
	at := time.Now().UTC()
	n, err := countListedSessions(ctx, a)
	if ctx.Err() != nil {
		return
	}
	l.Reads++
	if err != nil {
		l.Failed++
		l.failureRun++
		l.LongestFailureRun = max(l.LongestFailureRun, l.failureRun)
		l.LastError = err.Error()
		return
	}
	l.failureRun = 0
	if l.Lowest == nil || n < *l.Lowest {
		l.Lowest, l.LowestAt = &n, &at
	}
	if l.Highest == nil || n > *l.Highest {
		l.Highest = &n
	}
}

func countListedSessions(ctx context.Context, a *api) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+listedSessionsPath, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s answered %d", listedSessionsPath, res.StatusCode)
	}
	var sessions []struct{}
	if err := json.NewDecoder(res.Body).Decode(&sessions); err != nil {
		return 0, fmt.Errorf("GET %s: %w", listedSessionsPath, err)
	}
	return int64(len(sessions)), nil
}

func watchListedSessions(ctx context.Context, a *api, every time.Duration) *listedSessions {
	l := &listedSessions{Path: listedSessionsPath}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		l.read(ctx, a)
		select {
		case <-ctx.Done():
			return l
		case <-ticker.C:
		}
	}
}

func (l *listedSessions) span() (lowest, highest *int64, note string) {
	switch {
	case l == nil:
		return nil, nil, "summary.json holds no reading of the sessions that Dispatch lists"
	case l.Lowest == nil:
		return nil, nil, fmt.Sprintf("none of %d reads of Dispatch's GET %s in the window answered: %s", l.Reads, l.Path, l.LastError)
	case l.LongestFailureRun >= 2 || l.Failed*10 > l.Reads:
		return nil, nil, fmt.Sprintf("%d of %d reads of Dispatch's GET %s in the window failed, with %d consecutive failures at most; the last failed with %s", l.Failed, l.Reads, l.Path, l.LongestFailureRun, l.LastError)
	}
	note = fmt.Sprintf("Dispatch's GET %s listed from %d (at %s) to %d sessions in %d reads of the window", l.Path, *l.Lowest, l.LowestAt.Format(time.RFC3339), *l.Highest, l.Reads)
	if l.Failed > 0 {
		note += fmt.Sprintf("; %d reads failed, the last with %s", l.Failed, l.LastError)
	}
	return l.Lowest, l.Highest, note
}
