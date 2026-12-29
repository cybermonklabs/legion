package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	measureAchievedSpike       = "delivery.attribution_pass.achieved_spike"
	measureAchievedOwner       = "delivery.attribution_pass.achieved_owner"
	measureAchievedTransaction = "delivery.attribution_pass.achieved_lane_transaction"
)

type attributionCommit struct {
	EventID     int64     `json:"event_id"`
	At          time.Time `json:"committed_at"`
	Transaction string    `json:"transaction"`
	Owner       string    `json:"owner"`
}

func readAttributionCommits(ctx context.Context, q store.Queryer, passes []attributionPass) ([]attributionCommit, string) {
	var enabled bool
	var capture *string
	if err := q.QueryRow(ctx, `select current_setting('track_commit_timestamp') = 'on', to_regclass('public.loadtest_event_commits')::text`).Scan(&enabled, &capture); err != nil {
		return nil, "read commit timestamp support: " + err.Error()
	}
	if !enabled {
		return nil, "track_commit_timestamp is off; transaction start and generator arrivals do not establish achieved commits"
	}
	if capture == nil {
		return nil, "loadtest_event_commits is unavailable; no immutable insert transaction capture"
	}
	var ids []int64
	for _, p := range passes {
		ids = append(ids, p.EventIDs...)
	}
	rows, err := q.Query(ctx, `select e.id, pg_xact_commit_timestamp(c.xmin), c.xmin::text,
		coalesce(e.issue_key, e.artifact_id::text, e.project_key)
		from public.events e join public.loadtest_event_commits c on c.event_id = e.id
		where e.id = any($1::bigint[]) and c.type = 'issue.pull_request_attribution_changed'
		order by e.id`, ids)
	if err != nil {
		return nil, "read immutable event commit stamps: " + err.Error()
	}
	commits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (attributionCommit, error) {
		var c attributionCommit
		var at *time.Time
		err := r.Scan(&c.EventID, &at, &c.Transaction, &c.Owner)
		if at != nil {
			c.At = *at
		}
		return c, err
	})
	if err != nil {
		return nil, "read immutable event commit stamps: " + err.Error()
	}
	return commits, ""
}

func attributionBurstMeasures(r *attributionPassesRecord) []measure {
	ids := []string{measureAchievedSpike, measureAchievedOwner, measureAchievedTransaction}
	limits := []float64{230, 100, 200}
	unmeasured := func(why string) []measure {
		out := make([]measure, 0, len(ids))
		for i, id := range ids {
			out = append(out, measure{ID: id, Unit: unitCount, Limit: new(limits[i]), Comparison: compareAtLeast, State: measureUnmeasured, Reason: why})
		}
		return out
	}
	if r == nil {
		return unmeasured("no " + attributionPassesFile + " committed-event evidence")
	}
	if r.CommitUnmeasured != "" {
		return unmeasured(r.CommitUnmeasured)
	}
	if !r.Window.To.After(r.Window.From) || len(r.Passes) == 0 || len(r.Commits) == 0 {
		return unmeasured("no complete attribution commit capture in the measured window")
	}
	wanted := map[int64]bool{}
	for _, p := range r.Passes {
		if p.Events <= 0 || p.Events != len(p.EventIDs) {
			return unmeasured("an attribution pass has no complete event-id population")
		}
		for _, id := range p.EventIDs {
			if id <= 0 || wanted[id] {
				return unmeasured("attribution passes contain an invalid or repeated event id")
			}
			wanted[id] = true
		}
	}
	seen := map[int64]bool{}
	var commits []attributionCommit
	for _, c := range r.Commits {
		if !wanted[c.EventID] || seen[c.EventID] || c.At.IsZero() || c.Transaction == "" || c.Owner == "" {
			return unmeasured("commit capture has a missing stamp, transaction or owner, or an unexpected or repeated event id")
		}
		seen[c.EventID] = true
		if !c.At.Before(r.Window.From) && c.At.Before(r.Window.To) {
			commits = append(commits, c)
		}
	}
	if len(seen) != len(wanted) {
		return unmeasured(fmt.Sprintf("immutable capture covers %d of %d attribution events", len(seen), len(wanted)))
	}
	slices.SortFunc(commits, func(a, b attributionCommit) int { return a.At.Compare(b.At) })
	spike, owner, lane := 0, 0, 0
	var spikeAt, ownerAt, laneAt time.Time
	var spikeTx, ownerTx, laneTx, ownerName, laneName string
	laneCounts := map[string]int{}
	for i, c := range commits {
		start := i
		for start > 0 && c.At.Sub(commits[start-1].At) < time.Second {
			start--
		}
		if n := i - start + 1; n > spike {
			spike, spikeAt = n, commits[start].At
			var txs []string
			for _, e := range commits[start : i+1] {
				if !slices.Contains(txs, e.Transaction) {
					txs = append(txs, e.Transaction)
				}
			}
			spikeTx = strings.Join(txs, ",")
		}
		n := 0
		var ownerTransactions []string
		for j := start; j <= i; j++ {
			if commits[j].Owner == c.Owner {
				n++
				if !slices.Contains(ownerTransactions, commits[j].Transaction) {
					ownerTransactions = append(ownerTransactions, commits[j].Transaction)
				}
			}
		}
		if n > owner {
			owner, ownerAt, ownerName, ownerTx = n, commits[start].At, c.Owner, strings.Join(ownerTransactions, ",")
		}
		key := c.Transaction + "\x00" + c.Owner
		laneCounts[key]++
		if laneCounts[key] > lane {
			lane, laneAt, laneName, laneTx = laneCounts[key], c.At, c.Owner, c.Transaction
		}
	}
	values := []int{spike, owner, lane}
	reasons := []string{
		fmt.Sprintf("%d committed events in [%s, %s); transactions %s", spike, spikeAt.UTC().Format(time.RFC3339Nano), spikeAt.Add(time.Second).UTC().Format(time.RFC3339Nano), spikeTx),
		fmt.Sprintf("%d committed events of owner %s within one second from %s; transaction %s", owner, ownerName, ownerAt.UTC().Format(time.RFC3339Nano), ownerTx),
		fmt.Sprintf("%d committed events in owner %s's single transaction %s at %s", lane, laneName, laneTx, laneAt.UTC().Format(time.RFC3339Nano)),
	}
	var out []measure
	for i, id := range ids {
		m := prewindowMeasure(id, float64(values[i]), limits[i], compareAtLeast, unitCount, "", reasons[i]+"; immutable capture xmin identifies the insert transaction; pg_xact_commit_timestamp gives its commit")
		m.Gated = false
		out = append(out, m)
	}
	return out
}

const outboxPopulationFile = "outbox-population.json"

type outboxPopulationRead struct {
	Window             reportWindow `json:"window"`
	At                 time.Time    `json:"at"`
	Unsent             int64        `json:"unsent"`
	OpenTransactions   int64        `json:"open_transactions"`
	HiddenTransactions int64        `json:"hidden_transactions"`
	Prepared           int64        `json:"prepared"`
}

func readOutboxPopulation(ctx context.Context, q store.Queryer, window reportWindow) (outboxPopulationRead, error) {
	r := outboxPopulationRead{Window: window}
	err := q.QueryRow(ctx, `select
		(select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
		 and backend_type = 'client backend' and xact_start < $1),
		(select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
		 and (backend_type is null or (backend_type = 'client backend' and state is null))),
		(select count(*) from pg_prepared_xacts where database = current_database())`,
		window.To).Scan(&r.OpenTransactions, &r.HiddenTransactions, &r.Prepared)
	if err != nil {
		return r, err
	}
	err = q.QueryRow(ctx, `select clock_timestamp(), count(*) from public.event_delivery
		where created_at < $1 and published_at is null
		and (payload ->> 'pending') is distinct from 'true'`, window.To).Scan(&r.At, &r.Unsent)
	return r, err
}

func runOutboxPopulation(args []string) error {
	fs := newCommandFlagSet("outbox-population", "-pg-file FILE -step DIR", "Read eligible unsent events after the drain, including transactions that started before the window.")
	pgFile := fs.String("pg-file", "", "file holding the existing run database URL")
	step := fs.String("step", "", "step directory containing meta.json")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *pgFile == "" || *step == "" {
		return fmt.Errorf("outbox-population requires -pg-file and -step")
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return fmt.Errorf("read run database credential file")
	}
	meta, err := readStepMeta(*step)
	if err != nil {
		return err
	}
	from, to, err := stepWindow(meta)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect for bounded outbox population read")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin read-only outbox population snapshot")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = '2s'`); err != nil {
		return fmt.Errorf("bound outbox population statement")
	}
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	r, err := readOutboxPopulation(readCtx, tx, reportWindow{From: from, To: to})
	if err != nil {
		return fmt.Errorf("bounded outbox population snapshot unavailable")
	}
	return writeIndentedJSON(filepath.Join(*step, outboxPopulationFile), r)
}
