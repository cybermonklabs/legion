package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func originPost[T any](ctx context.Context, handler http.Handler, target string, status int, requestBody any) (T, error) {
	var value T
	request, err := measurementRequest(ctx, http.MethodPost, target, "alice", requestBody)
	if err != nil {
		return value, err
	}
	response := measureRoute(handler, request)
	if (status == 0 && response.Code/100 != 2) || (status != 0 && response.Code != status) {
		return value, fmt.Errorf("POST %s as alice: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		return value, fmt.Errorf("decode POST %s response: %w", target, err)
	}
	return value, nil
}

// The owner is created immediately before the first upload, so it must not need a precondition.
func requireFreshOriginArtifact(ctx context.Context, handler http.Handler, owner, name string) error {
	request, err := measurementRequest(ctx, http.MethodGet, owner, "alice", nil)
	if err != nil {
		return err
	}
	response := measureRoute(handler, request)
	if response.Code != http.StatusOK {
		return fmt.Errorf("list %s: status=%d body=%s", owner, response.Code, response.Body.String())
	}
	var artifacts []model.Artifact
	if err := json.Unmarshal(response.Body.Bytes(), &artifacts); err != nil {
		return fmt.Errorf("decode artifact listing: %w", err)
	}
	for _, item := range artifacts {
		if item.IssueKey != nil && (item.Name == name || item.Slug == name) {
			return fmt.Errorf("fresh fixture %s already holds an artifact named %q", owner, name)
		}
	}
	return nil
}

func readOriginHit(ctx context.Context, handler http.Handler, target, kind, id string, trees bool) (map[string]json.RawMessage, http.Header, error) {
	request, err := measurementRequest(ctx, http.MethodGet, target, "alice", nil)
	if err != nil {
		return nil, nil, err
	}
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := measureRoute(handler, request)
	if response.Code != http.StatusOK {
		return nil, nil, fmt.Errorf("search: status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		Results []map[string]json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		return nil, nil, fmt.Errorf("decode search response: %w; body=%s", err, response.Body.String())
	}
	for _, result := range body.Results {
		var resultKind, resultID string
		if err := json.Unmarshal(result["kind"], &resultKind); err != nil {
			return nil, nil, fmt.Errorf("decode result kind: %w", err)
		}
		if err := json.Unmarshal(result["id"], &resultID); err != nil {
			return nil, nil, fmt.Errorf("decode result id: %w", err)
		}
		if resultKind == kind && resultID == id {
			return result, response.Header(), nil
		}
	}
	return nil, nil, fmt.Errorf("search returned %d results but no %s hit %q", len(body.Results), kind, id)
}

// originCut waits for earlier detached writes and takes a cut at the database's clock. It
// advances the text-version fill until the cut can be answered from the stored reach.
func originCut(ctx context.Context, srv *server, database *store.Store) (asof.Cut, error) {
	rows, err := database.Pool.Query(ctx, `select key from projects`)
	if err != nil {
		return asof.Cut{}, fmt.Errorf("list projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return asof.Cut{}, fmt.Errorf("read project keys: %w", err)
	}
	for _, project := range projects {
		select {
		case <-srv.termStats.DoChan(project, func() (any, error) { return nil, nil }):
		case <-ctx.Done():
			return asof.Cut{}, ctx.Err()
		}
	}
	idle := make(chan struct{})
	go func() {
		srv.detached.Wait()
		close(idle)
	}()
	select {
	case <-idle:
	case <-ctx.Done():
		return asof.Cut{}, ctx.Err()
	}
	if _, err := srv.horizon().Await(ctx); err != nil {
		return asof.Cut{}, fmt.Errorf("wait for the event horizon: %w", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return asof.Cut{}, fmt.Errorf("read the database's clock: %w", err)
	}
	return asof.CutAt(now), nil
}

func fillOriginCut(ctx context.Context, database *store.Store, cut asof.Cut) error {
	margin := database.TextVersionsReachMargin
	if margin == 0 {
		margin = time.Second
	}
	passed := cut.Time().Add(margin)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		var now time.Time
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			return fmt.Errorf("read the database's clock: %w", err)
		}
		if now.After(passed) {
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	horizon := events.NewHorizon(database.Pool)
	for {
		if err := textversions.FillToHorizon(ctx, database, horizon, versions.HeadForm); err != nil {
			return fmt.Errorf("fill the keyword table: %w", err)
		}
		var stored *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			return fmt.Errorf("read the keyword table's stored reach: %w", err)
		}
		if stored != nil && !stored.Before(cut.Time()) {
			return nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return fmt.Errorf("wait for keyword fill to reach the cut %s: %w", cut.String(), ctx.Err())
		}
	}
}

func recordEarlierAskEvent(ctx context.Context, database *store.Store, issueKey, kind string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode the %s payload: %w", kind, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq from issues where key = $1) + 1, $2,
				'{"kind":"session","id":"session-0123456789abcdef"}', $3::jsonb, false)
			returning seq, created_at
		)
		update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
		from appended where issues.key = $1
	`, issueKey, kind, encoded); err != nil {
		return fmt.Errorf("append the %s: %w", kind, err)
	}
	return nil
}

func originAbsentPointers(header string) []string {
	var pointers []string
	for _, pointer := range strings.Split(header, ",") {
		if pointer = strings.TrimSpace(pointer); pointer != "" {
			pointers = append(pointers, pointer)
		}
	}
	return pointers
}
