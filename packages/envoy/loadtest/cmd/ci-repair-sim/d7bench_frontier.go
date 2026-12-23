package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

type d7FrontierChoice struct {
	Object lanerepair.Object `json:"object"`
	Need   int32             `json:"need"`
}

func d7FrontierChoiceOf(r d7DueRow) d7FrontierChoice {
	return d7FrontierChoice{lanerepair.Object{Kind: r.kind, Repo: r.repo, HeadSHA: r.sha, ID: r.id,
		Attempt: int(r.attempt), Name: r.name}, r.need}
}

func d7FrontierKey(r d7DueRow) lanerepair.Object {
	key := d7FrontierChoiceOf(r).Object
	key.Repo = strings.ToLower(key.Repo)
	if key.Kind != contracts.GithubStatusKind {
		key.HeadSHA = ""
	}
	return key
}

// d7OldFrontierChoices is the Route D old-view reference for the LIMIT control only.
// The control first proves there are no receipts on this seeded snapshot.
func d7OldFrontierChoices(rows []d7DueRow) []d7FrontierChoice {
	byObject := make(map[lanerepair.Object]d7DueRow)
	for _, row := range rows {
		key := d7FrontierKey(row)
		if old, ok := byObject[key]; !ok || row.due.Before(old.due) || row.due.Equal(old.due) && row.need < old.need {
			byObject[key] = row
		}
	}
	compare := func(a, b d7DueRow) int {
		if a.neverRead != b.neverRead {
			if a.neverRead {
				return -1
			}
			return 1
		}
		if order := a.due.Compare(b.due); order != 0 {
			return order
		}
		if order := cmp.Compare(a.need, b.need); order != 0 {
			return order
		}
		return strings.Compare(fmt.Sprint(d7FrontierKey(a)), fmt.Sprint(d7FrontierKey(b)))
	}
	var chosen []d7DueRow
	quiet := make(map[[2]string]d7DueRow)
	for key, row := range byObject {
		if row.need != 9 {
			chosen = append(chosen, row)
			continue
		}
		head := [2]string{key.Repo, row.sha}
		if old, ok := quiet[head]; !ok || row.canHold && !old.canHold || row.canHold == old.canHold && compare(row, old) < 0 {
			quiet[head] = row
		}
	}
	for _, row := range quiet {
		chosen = append(chosen, row)
	}
	slices.SortFunc(chosen, compare)
	var plan []d7FrontierChoice
	left := int32(100)
	for _, row := range chosen {
		cost := min(max(row.requests, 1), 30)
		if cost > left {
			break
		}
		left -= cost
		plan = append(plan, d7FrontierChoiceOf(row))
	}
	return plan
}

type d7FrontierControlReport struct {
	At          time.Time          `json:"at"`
	Planted     []d7Plant          `json:"planted"`
	ViewByNeed  [10]int64          `json:"view_by_need_1_to_10"`
	DueByNeed   [10]int64          `json:"due_by_need_1_to_10"`
	GivenUp     int                `json:"seeded_given_up"`
	Full        []d7FrontierChoice `json:"full_selection"`
	Wrong       []d7FrontierChoice `json:"premature_limit_selection"`
	Error       string             `json:"error,omitempty"`
}

func (b *d7Bench) frontierControl(ctx context.Context) error {
	b.plantAll(ctx)
	rep := d7FrontierControlReport{At: time.Now().UTC(), Planted: b.r.Planted}
	if !b.c.fixtureAt.IsZero() {
		rep.At = b.c.fixtureAt
	}
	err := func() error {
		for _, p := range rep.Planted {
			if !p.OK {
				return fmt.Errorf("plant %s: %s", p.Name, p.Error)
			}
		}
		due, err := stepQuery(b.c.RepairSource)
		if err != nil {
			return err
		}
		args := stepArgs(due, rep.At, rep.At)
		if len(args) != 7 {
			return fmt.Errorf("baseline query has %d binds, want Route D's seven", len(args))
		}
		return pgx.BeginTxFunc(ctx, b.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var hasReceipts bool
			if err := tx.QueryRow(ctx, `select exists (select from ci_receipt_debts)`).Scan(&hasReceipts); err != nil {
				return err
			}
			if hasReceipts {
				return errors.New("old-view LIMIT control needs the receipt-free seed")
			}
			rows, err := tx.Query(ctx, `select need, count(*), count(*) filter (where need = 10 and gave_up_at <= $1
				and object_id >= $2 and object_id < $2 + $3) from ci_repair_needs group by need`, rep.At, int64(givenUpBase), int64(givenUp))
			if err != nil {
				return err
			}
			for rows.Next() {
				var need, retained int
				var count int64
				if err := rows.Scan(&need, &count, &retained); err != nil {
					rows.Close()
					return err
				}
				if need >= 1 && need <= 10 {
					rep.ViewByNeed[need-1] = count
				}
				rep.GivenUp += retained
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if slices.Contains(rep.ViewByNeed[:], 0) || rep.GivenUp != givenUp {
				return fmt.Errorf("seed/control incomplete: needs %v, seeded given-up %d, want all ten and %d", rep.ViewByNeed, rep.GivenUp, givenUp)
			}
			for _, wrong := range []bool{true, false} {
				query := due
				if wrong {
					query = `select * from (` + due + `) raw limit 1`
				}
				rows, err := tx.Query(ctx, query, args...)
				if err != nil {
					return err
				}
				var eligible []d7DueRow
				for rows.Next() {
					var row d7DueRow
					if err := row.scan(rows); err != nil {
						rows.Close()
						return err
					}
					eligible = append(eligible, row)
					if !wrong && row.need >= 1 && row.need <= 10 {
						rep.DueByNeed[row.need-1]++
					}
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
				if wrong {
					rep.Wrong = d7OldFrontierChoices(eligible)
				} else {
					rep.Full = d7OldFrontierChoices(eligible)
				}
			}
			if len(rep.Wrong) == 0 || len(rep.Full) == 0 || slices.Equal(rep.Wrong, rep.Full) {
				return fmt.Errorf("wrong-frontier control did not change a nonempty send list (limited %d, full %d)", len(rep.Wrong), len(rep.Full))
			}
			return nil
		})
	}()
	if err != nil {
		rep.Error = err.Error()
	}
	d7log("old control: full %d selected, premature LIMIT %d selected, seeded given-up %d, needs %v, due %v", len(rep.Full), len(rep.Wrong), rep.GivenUp, rep.ViewByNeed, rep.DueByNeed)
	return errors.Join(err, writeJSON(filepath.Join(b.c.Out, "frontier-control.json"), rep))
}

type d7FrontierRequest struct {
	RequestLine
	SHA  string `json:"sha,omitempty"`
	Name string `json:"name,omitempty"`
}

type d7FrontierLog struct {
	Msg              string    `json:"msg"`
	Message          string    `json:"message"`
	PassID           string    `json:"pass_id"`
	Time             time.Time `json:"time"`
	SendAt           time.Time `json:"send_at"`
	Started          time.Time `json:"started_at"`
	RefreshStarted   time.Time `json:"refresh_started_at"`
	Refreshed        time.Time `json:"refreshed_at"`
	SelectionStarted time.Time `json:"selection_started_at"`
	SelectedAt       time.Time `json:"selected_at"`
	Selected         int       `json:"selected"`
	Pages            int       `json:"pages"`
	Marks            int64     `json:"marks"`
	PendingMarks     *bool     `json:"pending_marks_present,omitempty"`
	PreSendAt        time.Time `json:"pre_send_at"`
	FinishedAt       time.Time `json:"finished_at"`
	Complete         *bool     `json:"complete,omitempty"`
	Kind             string    `json:"kind,omitempty"`
	Repo             string    `json:"repo,omitempty"`
	SHA              string    `json:"sha,omitempty"`
	ObjectID         int64     `json:"object_id,omitempty"`
	ObjectName       string    `json:"object_name,omitempty"`
	Attempt          int       `json:"attempt,omitempty"`
	Need             string    `json:"need,omitempty"`
}

type d7FrontierSample struct {
	At      time.Time `json:"at"`
	Label   string    `json:"label"`
	Marks   int64     `json:"dirty_marks"`
	Due     [10]int64 `json:"eligible_due_1_to_10"`
}

type d7FrontierWindow struct {
	d7Window
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type d7FrontierRate struct {
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Statements int64     `json:"committed_statements"`
	PerSecond  float64   `json:"committed_statements_per_s"`
}

type d7FrontierMeasurement struct {
	Phase          string             `json:"phase"`
	Pass           d7FrontierLog      `json:"pass"`
	Intent         *d7FrontierLog     `json:"first_send_intent,omitempty"`
	First          *d7FrontierRequest `json:"first_transport,omitempty"`
	Object         *d7FrontierRequest `json:"matching_object_transport,omitempty"`
	RefreshMs      float64            `json:"refresh_ms"`
	SelectionMs    float64            `json:"selection_ms"`
	PreSendMs      float64            `json:"pass_start_to_pre_send_ms"`
	TotalMs        float64            `json:"total_pass_ms"`
	GiveUpComplete *bool              `json:"give_up_complete,omitempty"`
	FirstMs        float64            `json:"pass_start_to_first_transport_ms"`
	ObjectMs       float64            `json:"pass_start_to_object_transport_ms"`
	Error          string             `json:"error,omitempty"`
}

type d7FrontierReport struct {
	Config      d7Config                `json:"config"`
	ActiveHeads int                     `json:"active_heads"`
	Prefix      int64                   `json:"prefix_marks_inserted"`
	PrefixAt    time.Time               `json:"prefix_inserted_at"`
	Windows     []d7FrontierWindow      `json:"windows"`
	SurgeRates  []d7FrontierRate        `json:"surge_rate_samples"`
	Samples     []d7FrontierSample      `json:"backlog_samples"`
	Plants      []d7Plant               `json:"plants"`
	Passes      []d7FrontierMeasurement `json:"passes"`
	DrainPass   string                  `json:"first_post_surge_zero_mark_pass,omitempty"`
	DrainMs     float64                 `json:"post_surge_to_zero_visible_marks_ms,omitempty"`
	Error       string                  `json:"error,omitempty"`
}

func (b *d7Bench) d7FrontierSample(ctx context.Context, label string) (d7FrontierSample, error) {
	s := d7FrontierSample{At: time.Now().UTC(), Label: label}
	err := pgx.BeginTxFunc(ctx, b.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*) from ci_repair_dirty`).Scan(&s.Marks); err != nil {
			return err
		}
		// No CI webhook is in flight in this phase. The real Dispatch intake is caught up
		// after activation; the paced writers enter at the PostgreSQL projection boundary.
		rows, err := tx.Query(ctx, `select * from ci_repair_frontier_counts($1::timestamptz, $2::timestamptz, $3::timestamptz)`,
			s.At, s.At, s.At.Add(-contracts.GitHubCICopyTTL))
		if err != nil {
			return err
		}
		defer rows.Close()
		var seen [10]bool
		for rows.Next() {
			var need int
			var count int64
			if err := rows.Scan(&need, &count); err != nil {
				return err
			}
			if need < 1 || need > len(seen) || seen[need-1] {
				return fmt.Errorf("invalid/duplicate backlog need %d", need)
			}
			seen[need-1], s.Due[need-1] = true, count
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if slices.Contains(seen[:], false) {
			return fmt.Errorf("incomplete backlog inventory: %v", seen)
		}
		return nil
	})
	return s, err
}

func (b *d7Bench) frontierDispatch(ctx context.Context) (runErr error) {
	rep := d7FrontierReport{Config: b.c}
	defer func() {
		if runErr != nil {
			rep.Error = runErr.Error()
		}
		runErr = errors.Join(runErr, writeJSON(filepath.Join(b.c.Out, "frontier-dispatch.json"), rep))
	}()
	control, err := os.ReadFile(filepath.Join(b.c.Out, "frontier-control.json"))
	if err != nil {
		return err
	}
	var old d7FrontierControlReport
	if err := json.Unmarshal(control, &old); err != nil {
		return err
	}
	if old.Error != "" || len(old.Full) == 0 || len(old.Wrong) == 0 || slices.Equal(old.Full, old.Wrong) {
		return errors.New("old-view control did not establish a nonempty selection mismatch")
	}
	b.r.Planted = old.Planted
	rawPath := filepath.Join(b.c.Out, "frontier-transport.jsonl")
	f, err := os.Create(rawPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gh := &d7GitHub{record: json.NewEncoder(f)}
	ln, err := net.Listen("tcp", b.c.GitHubAddr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: gh, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	readyCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	for {
		if _, err := os.Stat(b.c.ReadyFile); err == nil {
			break
		}
		if err := d7FrontierWait(readyCtx, time.Second); err != nil {
			return fmt.Errorf("waiting for integrated Dispatch: %w", err)
		}
	}
	nSurgePlants := int(b.c.DSurge/b.c.PlantEvery) + 1
	for i := range nSurgePlants {
		b.reserve = append(b.reserve, d7Suite(1, "pr", 40+i))
	}
	if err := b.loadRows(ctx); err != nil {
		return err
	}
	rep.ActiveHeads = len(b.pool2.heads)
	if rep.ActiveHeads != b.c.ActiveHeads {
		return fmt.Errorf("found %d distinct writer heads, want %d", rep.ActiveHeads, b.c.ActiveHeads)
	}
	sample := func(label string) error {
		s, err := b.d7FrontierSample(ctx, label)
		if err == nil {
			rep.Samples = append(rep.Samples, s)
			d7log("%s: %d dirty marks; eligible due by need %v", label, s.Marks, s.Due)
		}
		return err
	}
	for _, phase := range []struct {
		name string
		time time.Duration
		rate float64
	}{{"1x", b.c.DPre, b.c.Rate1x}, {"10x", b.c.DSurge, 10.2 * b.c.Rate1x}, {"1x-after", b.c.Post, b.c.Rate1x}} {
		start := time.Now().UTC()
		load := b.startLoad(ctx, phase.rate)
		phaseErr := func() error {
			if phase.name == "10x" {
				b.queuePrefix(ctx, 3)
				rep.Prefix, rep.PrefixAt = b.injected, time.Now().UTC()
				if rep.Prefix != int64(b.c.Prefix) {
					return errors.New("busy-head prefix did not commit")
				}
			}
			if err := sample(phase.name + "-start"); err != nil {
				return err
			}
			end := start.Add(phase.time)
			if phase.name == "10x" {
				t0, previous := start, int64(0)
				for i, suite := range b.reserve {
					if !time.Now().Before(end) {
						break
					}
					p := b.plant(ctx, d7PlantSpec{fmt.Sprintf("surge-%d", i), []int{4}, fmt.Sprintf(`update ci_check_runs
						set unresolved = true, unresolved_at = now() - interval '1 hour'
						where check_run_id = %s returning lower(repo), head_sha`, d7FirstRun(suite))})
					rep.Plants = append(rep.Plants, p)
					if !p.OK {
						return errors.New(p.Error)
					}
					if err := d7FrontierWait(ctx, time.Until(minTime(end, time.Now().Add(b.c.PlantEvery)))); err != nil {
						return err
					}
					t1, committed := time.Now().UTC(), load.stmts.Load()
					rep.SurgeRates = append(rep.SurgeRates, d7FrontierRate{t0, t1, committed-previous,
						float64(committed-previous) / t1.Sub(t0).Seconds()})
					t0, previous = t1, committed
				}
			}
			return d7FrontierWait(ctx, time.Until(end))
		}()
		w := load.window(phase.name, true, 1)
		end := time.Now().UTC()
		w.Seconds, w.PerSecond = end.Sub(start).Seconds(), float64(w.Statements)/end.Sub(start).Seconds()
		rep.Windows = append(rep.Windows, d7FrontierWindow{d7Window: w, Start: start, End: end})
		d7log("%s: %.1f committed statements/s across %d heads (%d errors)", phase.name, w.PerSecond, w.HeadsWritten, w.Errors)
		if phaseErr != nil {
			return phaseErr
		}
		if err := sample(phase.name + "-end"); err != nil {
			return err
		}
	}
	gh.mu.Lock()
	recordErr := gh.recordErr
	gh.mu.Unlock()
	if recordErr != nil {
		return recordErr
	}
	if err := b.d7FrontierMeasure(&rep, rawPath); err != nil {
		return err
	}
	return nil
}

func d7FrontierWait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func d7FrontierLines(path string, take func([]byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 4<<20)
	for s.Scan() {
		if err := take(s.Bytes()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return s.Err()
}

// Dispatch uses slog's text handler. Also accept the JSON shape used by a structured collector.
func d7FrontierParseLog(line []byte) (x d7FrontierLog, err error) {
	if len(line) > 0 && line[0] == '{' {
		err = json.Unmarshal(line, &x)
		return
	}
	fields := map[string]any{}
	rest := string(line)
	for rest != "" {
		key, value, ok := strings.Cut(rest, "=")
		if !ok {
			return x, fmt.Errorf("malformed Dispatch log attribute %q", rest)
		}
		var field string
		if strings.HasPrefix(value, `"`) {
			quoted, err := strconv.QuotedPrefix(value)
			if err != nil {
				return x, err
			}
			field, err = strconv.Unquote(quoted)
			if err != nil {
				return x, err
			}
			rest = strings.TrimSpace(value[len(quoted):])
		} else {
			field, rest, _ = strings.Cut(value, " ")
		}
		switch key {
		case "selected", "pages", "marks", "object_id", "attempt":
			n, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				return x, fmt.Errorf("Dispatch log %s: %w", key, err)
			}
			fields[key] = n
		case "pending_marks_present", "complete":
			b, err := strconv.ParseBool(field)
			if err != nil {
				return x, fmt.Errorf("Dispatch log %s: %w", key, err)
			}
			fields[key] = b
		default:
			fields[key] = field
		}
	}
	encoded, err := json.Marshal(fields)
	if err == nil {
		err = json.Unmarshal(encoded, &x)
	}
	return x, err
}

func d7FrontierMatches(intent d7FrontierLog, request d7FrontierRequest) bool {
	if !strings.EqualFold(intent.Repo, request.Repo) || intent.ObjectID != request.ID {
		return false
	}
	switch intent.Kind {
	case ReadStatus:
		return request.Kind == ReadStatus && intent.SHA == request.SHA && intent.ObjectName == request.Name
	case ReadRun:
		return intent.Attempt == request.Attempt && (request.Kind == ReadAttempt || request.Kind == ReadRun)
	case ReadSuiteRuns:
		// The wire read uses filter=latest rather than the selected attempt number.
		return request.Kind == ReadSuiteRuns && strings.Contains(request.Query, "filter=latest")
	default:
		return intent.Kind == request.Kind
	}
}

func d7FrontierLoaded(rates []d7FrontierRate, start, end time.Time, minimum float64) bool {
	for _, rate := range rates {
		if start.Before(rate.Start) || !start.Before(rate.End) {
			continue
		}
		if rate.PerSecond < minimum {
			return false
		}
		if !end.After(rate.End) {
			return true
		}
		start = rate.End
	}
	return false
}

func (b *d7Bench) d7FrontierMeasure(rep *d7FrontierReport, rawPath string) error {
	var passes []d7FrontierLog
	intents := map[string][]d7FrontierLog{}
	finished := map[string]time.Time{}
	giveUpComplete := map[string]*bool{}
	if err := d7FrontierLines(b.c.DispatchLog, func(line []byte) error {
		text := string(line)
		if !strings.Contains(text, "dispatch ci repair: frontier selected") && !strings.Contains(text, "dispatch ci repair: sending") &&
			!strings.Contains(text, "dispatch ci repair: frontier finished") && !strings.Contains(text, "dispatch ci repair: give-up snapshot") {
			return nil
		}
		x, err := d7FrontierParseLog(line)
		if err != nil {
			return err
		}
		switch x.Msg + x.Message {
		case "dispatch ci repair: frontier selected":
			passes = append(passes, x)
		case "dispatch ci repair: sending":
			intents[x.PassID] = append(intents[x.PassID], x)
		case "dispatch ci repair: frontier finished":
			if _, seen := finished[x.PassID]; seen {
				return fmt.Errorf("duplicate Dispatch frontier completion for %s", x.PassID)
			}
			finished[x.PassID] = x.FinishedAt
		case "dispatch ci repair: give-up snapshot":
			giveUpComplete[x.PassID] = x.Complete
		}
		return nil
	}); err != nil {
		return err
	}
	var requests []d7FrontierRequest
	if err := d7FrontierLines(rawPath, func(line []byte) error {
		var x d7FrontierRequest
		if err := json.Unmarshal(line, &x); err != nil {
			return err
		}
		if x.UserAgent == d7RepairUserAgent {
			requests = append(requests, x)
		}
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(passes, func(a, b d7FrontierLog) int { return a.Started.Compare(b.Started) })
	slices.SortFunc(requests, func(a, b d7FrontierRequest) int { return a.At.Compare(b.At) })
	var verdict error
	var measured int
	var lastSurgePass time.Time
	var postPasses int
	for i, p := range passes {
		phase := "outside-load"
		var window d7FrontierWindow
		for _, w := range rep.Windows {
			if !p.Started.Before(w.Start) && p.Started.Before(w.End) {
				phase, window = w.Name, w
				break
			}
		}
		p.FinishedAt = finished[p.PassID]
		m := d7FrontierMeasurement{Phase: phase, Pass: p, RefreshMs: ms(p.Refreshed.Sub(p.RefreshStarted)),
			SelectionMs: ms(p.SelectedAt.Sub(p.SelectionStarted)), GiveUpComplete: giveUpComplete[p.PassID]}
		if !p.PreSendAt.IsZero() {
			m.PreSendMs = ms(p.PreSendAt.Sub(p.Started))
		}
		if !p.FinishedAt.IsZero() {
			m.TotalMs = ms(p.FinishedAt.Sub(p.Started))
		}
		// Only assign a wire request when the logs prove a complete, nonoverlapping
		// pass and bound the exact intent.
		disjoint := !p.FinishedAt.IsZero() &&
			(i+1 == len(passes) || !p.FinishedAt.After(passes[i+1].Started))
		if i > 0 {
			prior := finished[passes[i-1].PassID]
			disjoint = disjoint && !prior.IsZero() && !prior.After(p.Started)
		}
		sends := intents[p.PassID]
		if p.PassID != "" && disjoint {
			for j := range sends {
				start, end := sends[j].SendAt, p.FinishedAt
				if j+1 < len(sends) && sends[j+1].SendAt.Before(end) {
					end = sends[j+1].SendAt
				}
				if start.IsZero() || start.Before(p.PreSendAt) || !start.Before(end) {
					break
				}
				var first *d7FrontierRequest
				for _, r := range requests {
					if r.At.Before(start) || !r.At.Before(end) {
						continue
					}
					if first == nil {
						first = &r
					}
					if d7FrontierMatches(sends[j], r) {
						m.Intent = &sends[j]
						m.First, m.FirstMs = first, ms(first.At.Sub(p.Started))
						m.Object, m.ObjectMs = &r, ms(r.At.Sub(p.Started))
						break
					}
					if r.Kind != "token" && r.Kind != "installation" && r.Kind != "app" {
						break
					}
				}
				if m.Object != nil || first != nil {
					break // Do not skip unexplained transport in favor of a later intent.
				}
			}
		}
		if phase == "1x-after" && !p.SelectedAt.After(window.End) {
			postPasses++
			if rep.DrainPass == "" && p.PassID != "" && p.PendingMarks != nil && !*p.PendingMarks {
				rep.DrainPass, rep.DrainMs = p.PassID, ms(p.SelectedAt.Sub(window.Start))
			}
		}
		if phase == "10x" && !p.Started.Before(rep.PrefixAt) && p.SelectedAt.Before(window.End) {
			if !lastSurgePass.IsZero() && p.Started.Sub(lastSurgePass) < b.c.Interval-time.Second {
				verdict = errors.Join(verdict, errors.New("repair passes ran faster than production's cadence"))
			}
			lastSurgePass = p.Started
			if p.Selected > 0 {
				switch {
				case p.PassID == "" || p.RefreshStarted.IsZero() || p.Refreshed.Before(p.RefreshStarted) ||
					p.SelectionStarted.IsZero() || p.SelectedAt.Before(p.SelectionStarted) || p.PreSendAt.Before(p.SelectedAt) ||
					p.FinishedAt.Before(p.PreSendAt) || p.PendingMarks == nil || m.GiveUpComplete == nil:
					m.Error = "missing or invalid pass timing, pending-mark flag or give-up completeness"
				case !disjoint:
					m.Error = "pass overlap prevents exact first-transport attribution"
				case m.SelectionMs >= 100:
					m.Error = fmt.Sprintf("selection %.3f ms is not below 100 ms", m.SelectionMs)
				case m.Object == nil || !m.Object.At.Before(window.End):
					m.Error = "no matching object transport recorded during the 10x phase"
				case !d7FrontierLoaded(rep.SurgeRates, p.Started, m.Object.At, 10*b.c.Rate1x):
					m.Error = "matched transport, but measured rate samples did not establish 10x throughout this pass"
				default:
					measured++
				}
				if m.Error != "" {
					verdict = errors.Join(verdict, fmt.Errorf("10x pass %s: %s", p.PassID, m.Error))
				}
				d7log("10x pass %s: refresh %.3f ms selection %.3f ms pre-send %.3f ms first transport %.3f ms matched object %.3f ms total %.3f ms; marks %d pending %v; %s",
					p.PassID, m.RefreshMs, m.SelectionMs, m.PreSendMs, m.FirstMs, m.ObjectMs, m.TotalMs, p.Marks,
					p.PendingMarks != nil && *p.PendingMarks, m.Error)
			}
		}
		rep.Passes = append(rep.Passes, m)
	}
	if measured == 0 {
		verdict = errors.Join(verdict, errors.New("no timed real Dispatch pass with a matched stand-in transport at 10x"))
	}
	if postPasses == 0 {
		verdict = errors.Join(verdict, errors.New("no full repair pass during 1x-after"))
	}
	if rep.DrainPass == "" {
		d7log("1x-after: no pass reported zero visible pending marks")
		verdict = errors.Join(verdict, errors.New("no pass drained the visible repair marks within the 1x-after window"))
	} else {
		d7log("1x-after: pass %s reported zero visible pending marks %.0f ms after 1x resumed", rep.DrainPass, rep.DrainMs)
	}
	for _, w := range rep.Windows {
		if w.Errors != 0 || w.Statements == 0 || w.Name == "10x" && (w.PerSecond < 10*b.c.Rate1x || w.HeadsWritten != rep.ActiveHeads) {
			verdict = errors.Join(verdict, fmt.Errorf("%s: %.1f successful statements/s across %d heads, %s errors (%s)",
				w.Name, w.PerSecond, w.HeadsWritten, strconv.FormatInt(w.Errors, 10), w.FirstError))
		}
	}
	return verdict
}
