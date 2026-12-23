package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	attributionPassFloor  = 110
	attributionLaneFloor  = 100
	attributionStageTitle = "loadgen run -attribution-stage"
	attributionPassesFile = "attribution-passes.json"
)

const (
	measureAttributionPass        = "delivery.attribution_pass"
	measureAttributionLane        = "delivery.attribution_pass.largest_lane"
	measureAttributionSendP50     = "delivery.attribution_pass.send_p50"
	measureAttributionCommitToAck = "delivery.attribution_pass.commit_to_last_ack"
)

const attributionNoSignal = "no server signal gives a send's round trip yet"

const outboxSendMetric = "envoy_dispatch_outbox_send_seconds"

const outboxSentBatchMessage = "dispatch outbox: sent batch"

type attributionPassesRecord struct {
	Window   reportWindow        `json:"window"`
	Staging  *attributionStaging `json:"staging"`
	Passes   []attributionPass   `json:"passes"`
	AckLines int                 `json:"ack_lines,omitempty"`
}

type attributionStaging struct {
	At        time.Time   `json:"at"`
	Rows      int         `json:"rows"`
	Issue     string      `json:"issue"`
	Unchecked int         `json:"unchecked"`
	CheckedAt []time.Time `json:"checked_at"`
}

type attributionPass struct {
	CreatedAt         time.Time       `json:"created_at"`
	Minute            time.Time       `json:"minute"`
	Events            int             `json:"events"`
	Staged            int             `json:"staged"`
	LargestLane       attributionLane `json:"largest_lane"`
	EventIDs          []int64         `json:"event_ids"`
	AckBatches        int             `json:"ack_batches,omitempty"`
	AckUnstamped      int             `json:"ack_unstamped,omitempty"`
	CommitToLastAckMS *float64        `json:"commit_to_last_ack_ms,omitempty"`
}

type attributionLane struct {
	Owner  string `json:"owner"`
	Events int    `json:"events"`
}

type outboxSentBatch struct {
	FirstID, LastID  int64
	Stamped          bool
	MaxCommitToAckMS float64
	Unstamped        int
}

func checkAttributionStage(rows int) error {
	switch {
	case rows < attributionPassFloor:
		return fmt.Errorf("-attribution-stage %d is below %d, the fewest events of one attribution pass the run must hold", rows, attributionPassFloor)
	case rows > delivery.AttributionResolveBatch:
		return fmt.Errorf("-attribution-stage %d is above the %d stored pull requests one attribution pass reads (delivery.AttributionResolveBatch)", rows, delivery.AttributionResolveBatch)
	}
	return nil
}

func parseAttributionRepos(text string) ([]string, error) {
	var repos []string
	for r := range strings.SplitSeq(text, ",") {
		if r == "" {
			continue
		}
		owner, name, ok := strings.Cut(r, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("-attribution-repos: %q is not owner/name", r)
		}
		repos = append(repos, r)
	}
	if len(repos) == 0 {
		return nil, errors.New("-attribution-stage needs -attribution-repos: the repositories its stored pull requests are in")
	}
	return repos, nil
}

var attributionStageIssueQuery = `
	with recursive subjects as (select key from issues), ` + refs.IssueRepoTerms + `
	select i.key from issues i ` + refs.IssueRepoJoin + `
	where not ` + refs.IssueRepoTooDeep + ` and ` + refs.IssueRepoResolved + ` is null
	order by i.project_key, i.number
	limit 1`

const attributionStageLastNumber = `
	select coalesce(max(number), 0) from (
		select number from pull_request_heads where lower(repo) = lower($1)
		union all
		select number from delivery_pull_requests where lower(repo) = lower($1)
	) taken`

const attributionStageInsert = `
	insert into delivery_pull_requests (repo, number, title, url, author, created_at, issue_key,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
		attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo)
	select $1::text, n, $3::text, 'https://github.com/' || $1::text || '/pull/' || n, 'loadgen', now(), $2::text,
		'{}', '{}', '{}', '{}', array[$2::text], '{}', $1::text
	from generate_series($4::int, $5::int) n`

func stageAttributionRows(ctx context.Context, tx pgx.Tx, repos []string, rows int) (string, error) {
	if err := checkAttributionStage(rows); err != nil {
		return "", err
	}
	if len(repos) == 0 {
		return "", errors.New("no repository to stage the stored pull requests in")
	}
	var issue string
	if err := tx.QueryRow(ctx, attributionStageIssueQuery).Scan(&issue); errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("the copy holds no issue of no repository, which a staged pull request would credit")
	} else if err != nil {
		return "", fmt.Errorf("choose the issue the staged pull requests credit: %w", err)
	}
	for i, repo := range repos {
		n := rows / len(repos)
		if i < rows%len(repos) {
			n++
		}
		if n == 0 {
			continue
		}
		var last int
		if err := tx.QueryRow(ctx, attributionStageLastNumber, repo).Scan(&last); err != nil {
			return "", fmt.Errorf("read the last pull request number of %s: %w", repo, err)
		}
		if _, err := tx.Exec(ctx, attributionStageInsert, repo, issue, attributionStageTitle, last+1, last+n); err != nil {
			return "", fmt.Errorf("stage %d stored pull requests of %s: %w", n, repo, err)
		}
	}
	return issue, nil
}

const attributionPassesQuery = `
	with moved as (
		select e.id, e.created_at, coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, s.repo is not null as staged
		from events e
			left join delivery_pull_requests s on s.repo = e.payload->>'repo' and s.number = (e.payload->>'number')::int and s.title = $3
		where e.type = $4 and e.created_at >= $1 and e.created_at < $2
	), lanes as (
		select created_at, owner, count(*) as events from moved group by created_at, owner
	)
	select m.created_at, count(*)::int, (count(*) filter (where m.staged))::int, array_agg(m.id order by m.id),
		(select l.owner from lanes l where l.created_at = m.created_at order by l.events desc, l.owner limit 1),
		(select max(l.events) from lanes l where l.created_at = m.created_at)::int
	from moved m
	group by m.created_at
	order by m.created_at`

const attributionStagingQuery = `
	select created_at, count(*)::int, (count(*) filter (where attribution_checked_at is null))::int,
		coalesce(array_agg(distinct attribution_checked_at order by attribution_checked_at) filter (where attribution_checked_at is not null), '{}'),
		min(attribution_body_trailer_keys[1])
	from delivery_pull_requests
	where title = $1 and created_at = (select max(created_at) from delivery_pull_requests where title = $1)
	group by created_at`

func readAttributionPasses(ctx context.Context, q store.Queryer, ws, we time.Time) (attributionPassesRecord, error) {
	rec := attributionPassesRecord{Window: reportWindow{From: ws, To: we}, Passes: []attributionPass{}}
	rows, err := q.Query(ctx, attributionPassesQuery, ws, we, attributionStageTitle, delivery.AttributionEventType)
	if err != nil {
		return rec, fmt.Errorf("read the attribution passes: %w", err)
	}
	rec.Passes, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (attributionPass, error) {
		var p attributionPass
		if err := r.Scan(&p.CreatedAt, &p.Events, &p.Staged, &p.EventIDs, &p.LargestLane.Owner, &p.LargestLane.Events); err != nil {
			return p, err
		}
		p.Minute = ws.Add(p.CreatedAt.Sub(ws).Truncate(time.Minute))
		return p, nil
	})
	if err != nil {
		return rec, fmt.Errorf("read the attribution passes: %w", err)
	}
	var s attributionStaging
	switch err := q.QueryRow(ctx, attributionStagingQuery, attributionStageTitle).Scan(&s.At, &s.Rows, &s.Unchecked, &s.CheckedAt, &s.Issue); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return rec, fmt.Errorf("read the staged pull requests: %w", err)
	default:
		rec.Staging = &s
	}
	return rec, nil
}

func (r *attributionPassesRecord) withSentBatches(batches []outboxSentBatch) {
	r.AckLines = len(batches)
	for i := range r.Passes {
		p := &r.Passes[i]
		for _, b := range batches {
			at, _ := slices.BinarySearch(p.EventIDs, b.FirstID)
			if at == len(p.EventIDs) || p.EventIDs[at] > b.LastID {
				continue
			}
			p.AckBatches++
			p.AckUnstamped += b.Unstamped
			if b.Stamped && (p.CommitToLastAckMS == nil || b.MaxCommitToAckMS > *p.CommitToLastAckMS) {
				p.CommitToLastAckMS = new(b.MaxCommitToAckMS)
			}
		}
	}
}

func outboxSentBatchOf(fields []lineField) (outboxSentBatch, bool) {
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	if values["msg"] != outboxSentBatchMessage {
		return outboxSentBatch{}, false
	}
	var b outboxSentBatch
	var err error
	if b.FirstID, err = strconv.ParseInt(values["first_id"], 10, 64); err != nil {
		return outboxSentBatch{}, false
	}
	if b.LastID, err = strconv.ParseInt(values["last_id"], 10, 64); err != nil {
		return outboxSentBatch{}, false
	}
	if text, ok := values["max_commit_to_ack_ms"]; ok {
		if b.MaxCommitToAckMS, err = strconv.ParseFloat(text, 64); err != nil {
			return outboxSentBatch{}, false
		}
		b.Stamped = true
	}
	if text, ok := values["commit_to_ack_unstamped"]; ok {
		if b.Unstamped, err = strconv.Atoi(text); err != nil {
			return outboxSentBatch{}, false
		}
	}
	return b, b.Stamped || b.Unstamped > 0
}

func (r *attributionPassesRecord) largest() *attributionPass {
	var out *attributionPass
	for i := range r.Passes {
		if out == nil || r.Passes[i].Events > out.Events {
			out = &r.Passes[i]
		}
	}
	return out
}

func attributionMinute(p attributionPass) string { return p.Minute.UTC().Format("15:04Z") }

func attributionMeasures(in judgeInput) []measure {
	r := in.AttributionPasses
	if r == nil {
		return nil
	}
	largest := r.largest()
	return []measure{attributionPassLine(*r, largest, in.Copy), attributionLaneLine(largest), attributionSendLine(in.Window), attributionAckLine(*r, largest)}
}

func attributionPassLine(r attributionPassesRecord, largest *attributionPass, c *copyFacts) measure {
	var parts []string
	switch {
	case largest != nil && largest.Events >= attributionPassFloor:
		parts = append(parts, fmt.Sprintf("the pass at %s holds at least %d events", attributionMinute(*largest), attributionPassFloor))
	case c != nil && c.SourceKind == copySourceSeed:
		parts = append(parts, fmt.Sprintf("this run on a seed holds no attribution pass of at least %d events in its window", attributionPassFloor))
	default:
		parts = append(parts, fmt.Sprintf("no attribution pass of the window holds at least %d events", attributionPassFloor))
	}
	if len(r.Passes) == 0 {
		parts = append(parts, "no attribution pass in the window")
	} else {
		named := make([]string, 0, len(r.Passes))
		for _, p := range r.Passes {
			words := fmt.Sprintf("%s: %d events", attributionMinute(p), p.Events)
			if p.Events == 1 {
				words = fmt.Sprintf("%s: 1 event", attributionMinute(p))
			}
			if p.Staged > 0 {
				words += fmt.Sprintf(", %d of them staged rows'", p.Staged)
			}
			named = append(named, words)
		}
		parts = append(parts, "the attribution passes of the window, each one transaction of issue.pull_request_attribution_changed events, by the minute it started in: "+strings.Join(named, "; "))
	}
	if s := r.Staging; s != nil {
		words := fmt.Sprintf("the load test staged %d stored pull requests crediting %s at %s (loadgen run -attribution-stage), so a pass that moves them is staged by the load test, not production's backlog",
			s.Rows, s.Issue, s.At.UTC().Format("15:04:05Z"))
		if s.Unchecked > 0 {
			words += fmt.Sprintf("; %d of the %d staged rows no pass has checked", s.Unchecked, s.Rows)
		}
		for _, at := range s.CheckedAt {
			if at.Before(r.Window.From) || !at.Before(r.Window.To) {
				words += fmt.Sprintf("; a pass checked them at %s, outside the window", at.UTC().Format("15:04:05Z"))
			}
		}
		parts = append(parts, words)
	} else {
		parts = append(parts, "the database holds no stored pull request the load test staged")
	}
	value := 0.0
	if largest != nil {
		value = float64(largest.Events)
	}
	m := prewindowMeasure(measureAttributionPass, value, attributionPassFloor, compareAtLeast, unitCount, "", strings.Join(parts, "; "))
	m.Gated = false
	return m
}

func attributionLaneLine(largest *attributionPass) measure {
	unmeasured, value, reason := "", 0.0, ""
	if largest == nil {
		unmeasured = "no attribution pass in the window"
	} else {
		value = float64(largest.LargestLane.Events)
		reason = fmt.Sprintf("the pass at %s: %d of its %d events are %s's, one outbox lane (an event's owner: its issue, else its artifact, else its project); the outbox reads at most %d events of one owner in a batch",
			attributionMinute(*largest), largest.LargestLane.Events, largest.Events, largest.LargestLane.Owner, attributionLaneFloor)
	}
	m := prewindowMeasure(measureAttributionLane, value, attributionLaneFloor, compareAtLeast, unitCount, unmeasured, reason)
	m.Gated = false
	return m
}

func attributionSendLine(w windowSeries) measure {
	unmeasured := func(reason string) measure {
		return measure{ID: measureAttributionSendP50, Unit: unitSeconds, State: measureUnmeasured, Reason: reason}
	}
	if w.Unmeasured {
		return unmeasured(w.Reason)
	}
	served := false
	for key := range w.Delta {
		if name, _ := splitMetricKey(key); name == outboxSendMetric+"_count" {
			served = true
			break
		}
	}
	if !served {
		return unmeasured(attributionNoSignal)
	}
	h := aggregateHistogram(w.Delta, outboxSendMetric, func(map[string]string) bool { return true })
	p50, ok := h.interpolatedPercentile(0.5)
	if !ok {
		return unmeasured(fmt.Sprintf("%s holds no send in the window", outboxSendMetric))
	}
	m := diagnostic(measureAttributionSendP50, p50, unitSeconds)
	m.ValueKind = valueInterpolated
	m.Reason = fmt.Sprintf("the median of the window's %.0f sends of %s, each from its hand-off to the bus until the stream acknowledged it", h.Count, outboxSendMetric)
	return m
}

func attributionAckLine(r attributionPassesRecord, largest *attributionPass) measure {
	unmeasured := func(reason string) measure {
		return measure{ID: measureAttributionCommitToAck, Unit: unitSeconds, State: measureUnmeasured, Reason: reason}
	}
	switch {
	case r.AckLines == 0:
		return unmeasured(attributionNoSignal)
	case largest == nil:
		return unmeasured("no attribution pass in the window")
	case largest.AckBatches == 0:
		return unmeasured(fmt.Sprintf("no sent batch line of the Dispatch pods' logs holds an event of the pass at %s", attributionMinute(*largest)))
	case largest.CommitToLastAckMS == nil:
		return unmeasured(fmt.Sprintf("the %d sent batches that hold the pass at %s's events sent %d events, none with its commit stamp when acknowledged",
			largest.AckBatches, attributionMinute(*largest), largest.AckUnstamped))
	}
	m := diagnostic(measureAttributionCommitToAck, *largest.CommitToLastAckMS/1000, unitSeconds)
	m.Reason = fmt.Sprintf("%d sent batches hold the pass at %s's events; the slowest of their deliveries from an event's commit to the bus's acknowledgement (max_commit_to_ack_ms)",
		largest.AckBatches, attributionMinute(*largest))
	if largest.AckUnstamped > 0 {
		m.Reason += fmt.Sprintf("; %d events they sent had no commit stamp when acknowledged, which the slowest leaves out", largest.AckUnstamped)
	}
	return m
}

func (st *step) stageAttributionAtWindow(ctx context.Context) {
	if !sleepUntil(ctx, st.winStart) {
		return
	}
	rows, repos := st.cfg.attributionStage, st.cfg.attributionRepos
	issue, err := stageAttribution(ctx, st.cfg.ep.pg, repos, rows)
	if err != nil {
		st.lg.Printf("attribution: staging %d stored pull requests at the window's start failed: %v", rows, err)
		return
	}
	st.lg.Printf("attribution: staged %d stored pull requests crediting %s in %s at the window's start, for delivery reconcile's next attribution pass",
		rows, issue, strings.Join(repos, ", "))
}

func stageAttribution(ctx context.Context, pg string, repos []string, rows int) (string, error) {
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return "", fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	issue, err := stageAttributionRows(ctx, tx, repos, rows)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit the staged pull requests: %w", err)
	}
	return issue, nil
}

func runAttributionPasses(args []string) error {
	fs := newCommandFlagSet("attribution-passes", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	step := fs.String("step", "", "the step directory, whose meta.json names the window and into which "+attributionPassesFile+" is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen attribution-passes (-pg <postgres url> | -pg-file <path>) -step <step dir>")
		_, _ = fmt.Fprintln(fs.Output(), "Writes "+attributionPassesFile+" into the step: every transaction of issue.pull_request_attribution_changed")
		_, _ = fmt.Fprintln(fs.Output(), "events whose start, the events' created_at, is in the step's window, each with its start, its minute")
		_, _ = fmt.Fprintln(fs.Output(), "of the window, its events, those that move a row loadgen run -attribution-stage wrote, its largest")
		_, _ = fmt.Fprintln(fs.Output(), "lane (the most events of one owner) and its event ids; and the latest staging's rows, how many no pass")
		_, _ = fmt.Fprintln(fs.Output(), "has checked and when passes checked the others.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *step == "":
		return errors.New("-step is required: the step directory")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	meta, err := readStepMeta(*step)
	if err != nil {
		return err
	}
	ws, we, err := stepWindow(meta)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rec, err := readAttributionPasses(ctx, conn, ws, we)
	if err != nil {
		return err
	}
	out := filepath.Join(*step, attributionPassesFile)
	if err := writeIndentedJSON(out, rec); err != nil {
		return err
	}
	largest := 0
	if p := rec.largest(); p != nil {
		largest = p.Events
	}
	newLogger("attribution-passes").Printf("wrote %s: %d attribution passes in the window, the largest of %d events", out, len(rec.Passes), largest)
	return nil
}
