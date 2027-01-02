package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	mixClosesStream        = 0x636c6f736573
	mixClosesSpare         = 5
	mixCloseWeek           = 7 * mixDay
	mixCloseDryRunEvery    = 50 * time.Millisecond
	mixCloseDryRunsAtOnce  = 8
	mixCloseKeyRedraws     = 64
	mixCloseChecksRefusals = "ISSUE_CHECKS_"
)

type mixCloseShape struct {
	documents    int
	openQuestion bool
}

type mixCloseIssue struct {
	mixCloseShape
	key    string
	caller mixRequest
}

type mixCloseHold struct {
	record mixCloseRecord
	issues []mixCloseIssue
	next   int
	parts  map[string]bool
	after  int64
}

type mixCloseRecord struct {
	Share        float64        `json:"share"`
	Source       string         `json:"source"`
	ClosedFrom   time.Time      `json:"closed_from,omitzero"`
	ClosedTo     time.Time      `json:"closed_to,omitzero"`
	Closed       mixCloseSizes  `json:"closed"`
	Held         mixCloseSizes  `json:"held"`
	DryRuns      int            `json:"dry_runs"`
	LeftOut      map[string]int `json:"left_out,omitempty"`
	Sent         []mixCloseSent `json:"sent"`
	EventsUnread string         `json:"events_unread,omitempty"`
	GitHubUnread string         `json:"github_unread,omitempty"`
}

type mixCloseSizes struct {
	Documents     stat `json:"documents"`
	OpenQuestions int  `json:"open_questions"`
}

type mixCloseSent struct {
	Key          string    `json:"key"`
	Documents    int       `json:"documents"`
	OpenQuestion bool      `json:"open_question"`
	At           time.Time `json:"at"`
	Status       int       `json:"status"`
	Code         string    `json:"code,omitempty"`
	LatencyMs    float64   `json:"latency_ms"`
	Events       int       `json:"events"`
	GitHubCalls  *int      `json:"github_calls,omitempty"`
}

func mixCloseSizesOf(shapes []mixCloseShape) mixCloseSizes {
	var out mixCloseSizes
	documents := make([]float64, len(shapes))
	for i, shape := range shapes {
		documents[i] = float64(shape.documents)
		if shape.openQuestion {
			out.OpenQuestions++
		}
	}
	out.Documents = mkStat(documents)
	return out
}

func (h *mixCloseHold) holds(t mixTarget) bool {
	return h != nil && (h.parts[t.id] || h.parts[t.key])
}

func (h *mixCloseHold) without(keys []string) []string {
	return slices.DeleteFunc(keys, func(key string) bool { return h.holds(mixTarget{key: key}) })
}

func (h *mixCloseHold) ids() []string {
	if h == nil {
		return []string{}
	}
	return sortedKeys(h.parts)
}

func (p *mixPools) heldForClose(t mixTarget) bool { return p.closes.holds(t) }

func (s *mixSetup) writeKey(e *mixEntry, h *mixHoleDraw, key string, r *rand.Rand) (string, bool) {
	key, moved := s.openKey(e, key, r)
	for range mixCloseKeyRedraws {
		if e.Kind != kindWrite || !s.pools.heldForClose(mixTarget{key: key}) {
			break
		}
		src, _ := h.draw(r)
		key, _ = s.replicaKey(src, r)
		moved = true
	}
	return key, moved
}

func (d *mixDrawer) drawClose(r *rand.Rand, e *mixEntry, req *mixRequest) (key string, held bool) {
	s := d.s
	if s.pools.dry {
		return s.issueKey(r), true
	}
	h := s.pools.closes
	if h == nil || h.next == len(h.issues) {
		return "", false
	}
	issue := &h.issues[h.next]
	h.next++
	reader := ""
	if ids := d.senders(e); len(ids) > 0 {
		reader = ids[r.IntN(len(ids))]
	}
	*req = issue.caller
	req.entry, req.method, req.closing = e, e.Method, issue
	if req.credential != "" {
		req.reader = reader
	}
	return issue.key, true
}

func expectedArrivals(plan []rateSegment, end time.Time) float64 {
	var n float64
	for i, seg := range plan {
		to := end
		if i+1 < len(plan) && plan[i+1].from.Before(end) {
			to = plan[i+1].from
		}
		n += seg.rate * max(0, to.Sub(seg.from).Seconds())
	}
	return n
}

func (s *mixSetup) closesToHold(warmup, window time.Duration) int {
	var perSecond float64
	for _, e := range s.closeEntries() {
		perSecond += e.total
	}
	start := time.Unix(0, 0).UTC()
	expected := expectedArrivals(s.mixRatePlan(perSecond, start, start.Add(warmup)), start.Add(warmup+window))
	return int(math.Ceil(expected + mixClosesSpare*math.Sqrt(expected)))
}

func (s *mixSetup) closedWeek() (from, to time.Time) {
	snapshot := s.copy.Clone.RecoveryPoint
	if snapshot.IsZero() {
		snapshot = s.copy.Source.SnapshotTime
	}
	shift := time.Duration(s.copy.TimeShiftSeconds * float64(time.Second))
	_, to = lastFullDay(snapshot)
	return to.Add(-mixCloseWeek).Add(shift), to.Add(shift)
}

const mixIssueDocuments = `(select issue_key, count(*) as n from public.artifacts where issue_key is not null group by issue_key)`

var (
	mixClosedIssues = `select coalesce(d.n, 0), exists (select 1 from public.asks k where k.issue_key = i.key
			and k.state = 'resolved' and k.resolution->>'kind' = '` + model.AskResolutionWithdrawn + `')
		from public.issues i left join ` + mixIssueDocuments + ` d on d.issue_key = i.key
		where i.closed_at is not null and ($1::boolean or i.closed_at >= $2 and i.closed_at < $3)
		order by md5(i.key)`
	mixClosableIssues = `with open_heads as (
			select h.issue_key as key from public.pull_request_heads h where h.state = 'open'
			union select unnest(h.commit_keys) from public.pull_request_heads h where h.state = 'open'
			union select unnest(h.commit_trailer_keys) from public.pull_request_heads h where h.state = 'open'
			union select l.issue_key from public.issue_external_links l join public.pull_request_heads h
				on h.state = 'open' and lower(h.url) = lower(l.url)
		)
		select i.key, coalesce(d.n, 0), exists (select 1 from public.asks k where k.issue_key = i.key and k.state = 'open')
		from public.issues i left join ` + mixIssueDocuments + ` d on d.issue_key = i.key
		where i.closed_at is null and ` + mixSharedTokenIssue + ` and i.key <> $1
			and not exists (select 1 from public.issues c where c.parent_key = i.key and c.closed_at is null)
			and not exists (select 1 from open_heads o where o.key = i.key)
		order by coalesce(d.n, 0), md5(i.key)`
)

const mixClosePartsQuery = `with held as (select unnest($1::text[]) as key),
	documents as (select a.id from public.artifacts a join held on held.key = a.issue_key)
	select key from held
	union select id::text from documents
	union select k.id::text from public.asks k where k.issue_key in (select key from held) or k.artifact_id in (select id from documents)
	union select c.id::text from public.comments c where c.issue_key in (select key from held) or c.artifact_id in (select id from documents)
	union select r.id::text from public.check_results r where r.issue_key in (select key from held) or r.check_issue_key in (select key from held)
	union select n.id::text from public.workflow_nodes n where n.attributes->>'issue' in (select key from held)
	union select t.thread_id::text from public.user_threads t where t.issue_key in (select key from held)`

type mixCloseChoice struct {
	closed []mixCloseShape
	open   map[bool][]mixCloseIssue
}

func (s *mixSetup) readCloseChoice(ctx context.Context, conn *pgx.Conn, credited string) (mixCloseChoice, error) {
	c := mixCloseChoice{open: map[bool][]mixCloseIssue{}}
	from, to := s.closedWeek()
	rows, err := conn.Query(ctx, mixClosedIssues, s.seeded(), from, to)
	if err != nil {
		return c, fmt.Errorf("the issues closed before the snapshot: %w", err)
	}
	var issue mixCloseIssue
	if _, err := pgx.ForEachRow(rows, []any{&issue.documents, &issue.openQuestion}, func() error {
		c.closed = append(c.closed, issue.mixCloseShape)
		return nil
	}); err != nil {
		return c, fmt.Errorf("the issues closed before the snapshot: %w", err)
	}
	if rows, err = conn.Query(ctx, mixClosableIssues, credited); err != nil {
		return c, fmt.Errorf("the open issues to close: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&issue.key, &issue.documents, &issue.openQuestion}, func() error {
		c.open[issue.openQuestion] = append(c.open[issue.openQuestion], issue)
		return nil
	}); err != nil {
		return c, fmt.Errorf("the open issues to close: %w", err)
	}
	return c, nil
}

func (c *mixCloseChoice) nearest(like mixCloseShape) (mixCloseIssue, bool) {
	open := c.open[like.openQuestion]
	if len(open) == 0 {
		return mixCloseIssue{}, false
	}
	i, _ := slices.BinarySearchFunc(open, like.documents, func(issue mixCloseIssue, documents int) int { return cmp.Compare(issue.documents, documents) })
	if i == len(open) || i > 0 && like.documents-open[i-1].documents < open[i].documents-like.documents {
		i--
	}
	issue := open[i]
	c.open[like.openQuestion] = slices.Delete(open, i, i+1)
	return issue, true
}

func (st *step) prepareCloses(ctx context.Context, a *api) error {
	s := st.cfg.mixReplay
	want := s.closesToHold(st.cfg.warmup, st.cfg.duration)
	if want == 0 {
		return nil
	}
	conn, err := pgx.Connect(ctx, st.cfg.ep.pg)
	if err != nil {
		return fmt.Errorf("mix closes: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	credited := ""
	if st.cfg.attributionStage > 0 {
		if err := conn.QueryRow(ctx, attributionStageIssueQuery).Scan(&credited); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("mix closes: the issue that the staged pull requests credit: %w", err)
		}
	}
	choice, err := s.readCloseChoice(ctx, conn, credited)
	if err != nil {
		return fmt.Errorf("mix closes: %w", err)
	}
	people, err := loadMixPeople(ctx, conn, s.opt.rngSeed)
	if err != nil {
		return fmt.Errorf("mix closes: %w", err)
	}
	h, err := s.chooseCloses(ctx, a, &choice, want, people)
	if err != nil {
		return fmt.Errorf("mix closes: %w", err)
	}
	if err := h.readParts(ctx, conn); err != nil {
		return fmt.Errorf("mix closes: %w", err)
	}
	s.pools.closes = h
	left := make([]string, 0, len(h.record.LeftOut))
	for _, code := range sortedKeys(h.record.LeftOut) {
		left = append(left, fmt.Sprintf("%d of %s", h.record.LeftOut[code], code))
	}
	st.lg.Printf("mix: holds %d open issues for the closes, with %g documents and files at the median and %g at p95, like issues that production closed with %g and %g; dry runs of %d closes left out %s",
		want, h.record.Held.Documents.P50, h.record.Held.Documents.P95, h.record.Closed.Documents.P50, h.record.Closed.Documents.P95, h.record.DryRuns, cmp.Or(strings.Join(left, ", "), "none"))
	return nil
}

func (s *mixSetup) chooseCloses(ctx context.Context, a *api, choice *mixCloseChoice, want int, people []string) (*mixCloseHold, error) {
	from, to := s.closedWeek()
	if len(choice.closed) == 0 {
		return nil, fmt.Errorf("the copy holds no issue closed from %s to %s, so no close has an issue to be like", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	h := &mixCloseHold{issues: make([]mixCloseIssue, want),
		record: mixCloseRecord{Share: s.closeShare(), Source: s.doc.Agents.Closes.Source, Closed: mixCloseSizesOf(choice.closed), LeftOut: map[string]int{}}}
	if !s.seeded() {
		h.record.ClosedFrom, h.record.ClosedTo = from, to
	}
	r := rand.New(rand.NewPCG(s.opt.rngSeed, mixClosesStream))
	callers := &mixDrawer{entries: s.closeEntries()}
	for _, e := range callers.entries {
		callers.total += e.total
		callers.cum = append(callers.cum, callers.total)
	}
	like, waiting := make([]mixCloseShape, want), make([]int, want)
	for i := range h.issues {
		like[i], waiting[i] = choice.closed[r.IntN(len(choice.closed))], i
		h.issues[i].caller = callers.pick(r.Float64()).drawCaller(r, []string{sessionID(0)}, people)
	}
	for len(waiting) > 0 {
		for n, i := range waiting {
			issue, found := choice.nearest(like[i])
			if !found {
				with := map[bool]string{true: "with an open question", false: "with no open question"}[like[i].openQuestion]
				return nil, fmt.Errorf("the run needs %d issues to close and found %d: the copy has no more open issue %s that takes a close (of %d dry runs, refused: %v)",
					want, want-len(waiting)+n, with, h.record.DryRuns, h.record.LeftOut)
			}
			issue.caller = h.issues[i].caller
			h.issues[i] = issue
		}
		refusals, err := s.dryRunCloses(ctx, a, h.issues, waiting)
		if err != nil {
			return nil, err
		}
		h.record.DryRuns += len(waiting)
		var again []int
		for n, i := range waiting {
			if refusals[n] != "" {
				h.record.LeftOut[refusals[n]]++
				again = append(again, i)
			}
		}
		waiting = again
	}
	held := make([]mixCloseShape, want)
	for i, issue := range h.issues {
		held[i] = issue.mixCloseShape
	}
	h.record.Held = mixCloseSizesOf(held)
	return h, nil
}

func (s *mixSetup) dryRunCloses(ctx context.Context, a *api, issues []mixCloseIssue, which []int) ([]string, error) {
	refusals := make([]string, len(which))
	g, running := errgroup.WithContext(ctx)
	g.SetLimit(mixCloseDryRunsAtOnce)
	tick := time.NewTicker(mixCloseDryRunEvery)
	defer tick.Stop()
	for n, i := range which {
		select {
		case <-tick.C:
		case <-running.Done():
		}
		if running.Err() != nil {
			break
		}
		g.Go(func() error {
			var err error
			refusals[n], err = s.dryRunClose(running, a, issues[i])
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return refusals, ctx.Err()
}

func (s *mixSetup) dryRunClose(ctx context.Context, a *api, issue mixCloseIssue) (refusal string, err error) {
	req := issue.caller
	session := req.writeAs(nil, mixBoardMoveRoute, issue.key)
	path := "/api/v1/issues/" + url.PathEscape(issue.key) + "/status-change"
	res := s.opt.served.call(ctx, a, "POST /api/v1/issues/{key}/status-change", path, req.who, mixActor(map[string]any{"status": mixDoneStatus, "dry_run": true}, session),
		sendOptions{credential: s.credentials[req.credentialKey()]})
	switch {
	case res.err != nil:
		return "", fmt.Errorf("the dry run of the close of %s: %w", issue.key, res.err)
	case res.status == http.StatusOK:
		return "", nil
	case slices.Contains([]int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity}, res.status),
		res.status == http.StatusServiceUnavailable && strings.HasPrefix(res.code, mixCloseChecksRefusals):
		return fmt.Sprintf("%d %s", res.status, res.code), nil
	}
	return "", fmt.Errorf("the dry run of the close of %s as %s answered %d: %s", issue.key, req.caller, res.status, trunc(res.body))
}

func (h *mixCloseHold) keys() []string {
	keys := make([]string, len(h.issues))
	for i, issue := range h.issues {
		keys[i] = issue.key
	}
	return keys
}

func (h *mixCloseHold) readParts(ctx context.Context, conn *pgx.Conn) error {
	if err := conn.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&h.after); err != nil {
		return fmt.Errorf("the newest event before the closes: %w", err)
	}
	rows, err := conn.Query(ctx, mixClosePartsQuery, h.keys())
	if err != nil {
		return fmt.Errorf("the parts of the issues held for a close: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("the parts of the issues held for a close: %w", err)
	}
	h.parts = make(map[string]bool, len(ids))
	for _, id := range ids {
		h.parts[id] = true
	}
	return nil
}

func (h *mixCloseHold) readEvents(ctx context.Context, pgURL string) (map[string]int, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, `select issue_key, count(*) from public.events where id > $1 and type = $2 and issue_key = any($3) group by issue_key`,
		h.after, evIssueClosed, h.keys())
	if err != nil {
		return nil, err
	}
	events := map[string]int{}
	var key string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&key, &n}, func() error {
		events[key] = n
		return nil
	})
	return events, err
}

func (issue *mixCloseIssue) sent(res callResult) mixCloseSent {
	return mixCloseSent{Key: issue.key, Documents: issue.documents, OpenQuestion: issue.openQuestion, At: time.Unix(0, res.start).UTC(),
		Status: res.status, Code: res.code, LatencyMs: float64(res.end-res.arrival()) / 1e6}
}

func (mr *mixRun) closesRecord(pgURL string) *mixCloseRecord {
	h := mr.setup.pools.closes
	if h == nil {
		return nil
	}
	out := h.record
	out.Sent = mr.closes.snapshot()
	slices.SortFunc(out.Sent, func(a, b mixCloseSent) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Key, b.Key)) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	events, err := h.readEvents(ctx, pgURL)
	if err != nil {
		out.EventsUnread = err.Error()
	}
	for i := range out.Sent {
		out.Sent[i].Events = events[out.Sent[i].Key]
	}
	return &out
}
