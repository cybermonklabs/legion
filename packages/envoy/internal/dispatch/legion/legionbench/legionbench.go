package legionbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

const Project = "INFRA"

const (
	issues         = 13103
	issueDays      = 365
	closedShare    = 0.674
	p0Share        = 0.05
	eventsPerIssue = 62
	pullRequests   = 5402
	reworkShare    = 0.2
	runDays        = 200
	deployRuns     = 20
	checkRuns      = 60
	checkJobs      = 40
	observedDays   = 120
)

var repos = []string{"acme/infra-platform", "acme/infra-api", "acme/infra-web"}

var actor = model.Actor{Kind: "system", ID: "legionbench"}

type Spec struct {
	Now       time.Time
	Seed      uint64
	Scale     float64
	TenTimes  bool
	StateURL  string
	FirstRead bool
}

func (s Spec) scaled(count float64, floor int) int {
	return max(floor, int(math.Round(count*s.Scale)))
}

type Counts map[string]int64

var countedTables = []string{
	"projects", "issues", "events", "handoffs", "legion_observations", "legion_settings",
	"delivery_pull_requests", "delivery_runs", "delivery_run_jobs", "session_titles", "issue_sessions",
	"issue_facts", "issue_facts_computed", "delivery_changes_pending",
}

var consumerTables = []string{"issue_facts", "issue_filings", "issue_facts_cursor", "issue_facts_computed", "delivery_changes_pending"}

func Load(ctx context.Context, database *store.Store, spec Spec, logf func(format string, args ...any)) (Counts, error) {
	switch {
	case spec.Scale <= 0 || spec.Scale > 1:
		return nil, fmt.Errorf("the scale is above 0 and at most 1, not %g", spec.Scale)
	case spec.Now.IsZero():
		return nil, errors.New("name the moment the history ends")
	case strings.TrimSpace(spec.StateURL) == "":
		return nil, errors.New("name the daemon INFRA's legion_settings row reads (the stand-in's URL)")
	}
	spec.Now = spec.Now.UTC()
	pool := database.Pool
	if spec.FirstRead {
		held, err := existingTables(ctx, pool, []string{"issue_facts", "issue_facts_computed"})
		if err != nil {
			return nil, err
		}
		if len(held) != 2 {
			return nil, fmt.Errorf("a FirstRead load is for the server's first whole read of the Legion facts, and this database holds only %v of issue_facts and issue_facts_computed", held)
		}
	}
	if err := checkEmpty(ctx, pool); err != nil {
		return nil, err
	}
	started := time.Now()
	step := func(what string) {
		logf("%s done after %s", what, time.Since(started).Round(time.Second))
	}
	history, err := writeInfra(ctx, pool, spec)
	if err != nil {
		return nil, err
	}
	step("INFRA's issues, events, handoffs and observations")
	if err := writeDelivery(ctx, pool, spec, history); err != nil {
		return nil, err
	}
	step("INFRA's delivery history")
	if err := settleNumbers(ctx, pool, []string{Project}); err != nil {
		return nil, err
	}
	if err := resetConsumers(ctx, pool); err != nil {
		return nil, err
	}
	if err := analyzeLoaded(ctx, pool); err != nil {
		return nil, fmt.Errorf("analyze the loaded tables: %w", err)
	}
	step("analyze")
	counts, err := count(ctx, pool)
	if err != nil {
		return nil, err
	}
	if spec.FirstRead && (counts["issue_facts"] != 0 || counts["issue_facts_computed"] != 0) {
		return nil, fmt.Errorf("a FirstRead load leaves issue_facts empty and no build in issue_facts_computed, and the load ends with %d and %d rows",
			counts["issue_facts"], counts["issue_facts_computed"])
	}
	return counts, nil
}

func analyzeLoaded(ctx context.Context, pool *store.Pool) error {
	dial := store.NewPurposePool(pool, store.Purpose{Name: "legionbench analyze", Size: 1})
	defer dial.Close()
	connection, err := store.Dedicated(ctx, pool, dial, "legionbench-analyze")
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = connection.Close(closeCtx)
	}()
	if _, err := connection.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return err
	}
	_, err = connection.Exec(ctx, `analyze`)
	return err
}

func checkEmpty(ctx context.Context, pool *store.Pool) error {
	var projects, issues, pullRequests, runs int64
	if err := pool.QueryRow(ctx, `
		select (select count(*) from projects), (select count(*) from issues),
		       (select count(*) from delivery_pull_requests), (select count(*) from delivery_runs)
	`).Scan(&projects, &issues, &pullRequests, &runs); err != nil {
		return fmt.Errorf("read whether the database is empty: %w", err)
	}
	if projects+issues+pullRequests+runs > 0 {
		return fmt.Errorf("the database holds %d projects, %d issues, %d pull requests and %d runs: load into a database the server migrated and nothing wrote", projects, issues, pullRequests, runs)
	}
	return nil
}

func resetConsumers(ctx context.Context, pool *store.Pool) error {
	held, err := existingTables(ctx, pool, consumerTables)
	if err != nil {
		return err
	}
	if len(held) > 0 {
		if _, err := pool.Exec(ctx, `truncate `+strings.Join(held, ", ")); err != nil {
			return fmt.Errorf("reset the Legion facts consumer (%s): %w", strings.Join(held, ", "), err)
		}
	}
	return keywordFillCaughtUp(ctx, pool)
}

func keywordFillCaughtUp(ctx context.Context, pool *store.Pool) error {
	held, err := existingTables(ctx, pool, []string{"search_text_versions_fill"})
	if err != nil || len(held) == 0 {
		return err
	}
	if _, err := pool.Exec(ctx, `
		with newest as (select id, created_at from events order by id desc limit 1)
		insert into search_text_versions_fill (id, event_id, event_at, reach, holder, rules)
		select 1, coalesce((select id from newest), 0), (select created_at from newest), null, null, $1::smallint
		on conflict (id) do update
		   set event_id = excluded.event_id, event_at = excluded.event_at, reach = null,
		       holder = null, updated_at = now()`, textversions.RulesVersion); err != nil {
		return fmt.Errorf("write the keyword fill's cursor as caught up: %w", err)
	}
	return nil
}

func settleNumbers(ctx context.Context, pool *store.Pool, projects []string) error {
	if _, err := pool.Exec(ctx, `
		update projects p
		set next_number = greatest(p.next_number, (select coalesce(max(i.number), 0) + 1 from issues i where i.project_key = p.key))
		where p.key = any($1)
	`, projects); err != nil {
		return fmt.Errorf("settle the next issue numbers of %s: %w", strings.Join(projects, ", "), err)
	}
	return nil
}

func existingTables(ctx context.Context, pool *store.Pool, tables []string) ([]string, error) {
	rows, err := pool.Query(ctx, `
		select position from unnest($1::text[]) with ordinality as given(name, position)
		where to_regclass(name) is not null order by position`, tables)
	if err != nil {
		return nil, fmt.Errorf("read which tables the database holds: %w", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var position int
		if err := rows.Scan(&position); err != nil {
			return nil, fmt.Errorf("read which tables the database holds: %w", err)
		}
		held = append(held, tables[position-1])
	}
	return held, rows.Err()
}

func count(ctx context.Context, pool *store.Pool) (Counts, error) {
	held, err := existingTables(ctx, pool, countedTables)
	if err != nil {
		return nil, err
	}
	counts := Counts{}
	for _, table := range held {
		var rows int64
		if err := pool.QueryRow(ctx, `select count(*) from `+table).Scan(&rows); err != nil {
			return nil, fmt.Errorf("count %s: %w", table, err)
		}
		counts[table] = rows
	}
	return counts, nil
}

func (c Counts) Lines() []string {
	var lines []string
	for _, table := range countedTables {
		if rows, held := c[table]; held {
			lines = append(lines, fmt.Sprintf("%s=%d", table, rows))
		}
	}
	return lines
}

func ServerBuild(ctx context.Context, url string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/healthz", nil)
	if err != nil {
		return "", err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("read the server's health: %w", err)
	}
	defer response.Body.Close()
	var health struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		return "", fmt.Errorf("read the server's health: %w", err)
	}
	if health.Commit == "" {
		return "", errors.New("the server answers no commit: build it with -ldflags \"-X main.buildCommit=<commit>\", since an unstamped binary is a build of its own process and its record of the whole read names no commit")
	}
	return health.Commit, nil
}
