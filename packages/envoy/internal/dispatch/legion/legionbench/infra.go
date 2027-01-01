package legionbench

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legionseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

var roles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}

const roleCount = 6

var (
	rolePhases    = []string{legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting, legion.PhaseReviewing, legion.PhaseMerging}
	handoffPhases = []string{"", "plan", "implement", "test", "review", ""}
)

var openStatuses = []struct {
	status  string
	reached int
	weight  float64
}{
	{"backlog", 1, 0.30}, {"triage", 1, 0.10}, {"todo", 2, 0.20},
	{"in_progress", 3, 0.25}, {"testing", 4, 0.05}, {"needs_review", 5, 0.10},
}

const helperSessions = 50

const helperShare = 0.15

type plannedIssue struct {
	number   int
	key      string
	parent   int
	repo     string
	opened   time.Time
	closed   *time.Time
	status   string
	priority *int16
	reached  int
	stretch  [roleCount + 1]time.Time
	claimed  bool
	routed   bool
	events   int
	observed bool
}

func (p plannedIssue) end() time.Time { return p.stretch[p.reached] }

func (p plannedIssue) title() string {
	return fmt.Sprintf("Infrastructure work item %d: %s", p.number, text(p.key, 40))
}

type infraHistory struct {
	issues []plannedIssue
}

func newRand(seed uint64, part string) *rand.Rand {
	hash := fnv.New64a()
	hash.Write([]byte(part))
	return rand.New(rand.NewPCG(seed, hash.Sum64()))
}

func lasting(rng *rand.Rand, median time.Duration, sigma float64) time.Duration {
	return time.Duration(float64(median) * math.Exp(sigma*rng.NormFloat64()))
}

func helperActor(n int) string {
	return fmt.Sprintf(`{"kind":"session","id":"s-helper-%02d","origin":{"session_title":"Dispatch helper %02d"}}`, n, n)
}

func sessionActor(role, issue string) string {
	return fmt.Sprintf(`{"kind":"session","id":"s-%s-%s","origin":{"session_title":%q}}`,
		role, issue, "Legion "+role+" · "+issue)
}

var commentNamespace = uuid.MustParse("cd835789-4cf8-41e1-9b33-90c563970371")

func commentID(issue string, seq int32) string {
	return uuid.NewSHA1(commentNamespace, fmt.Appendf(nil, "%s/%d", issue, seq)).String()
}

var words = strings.Fields(`the change keeps the reader's page within its budget while the day rows
	fold every series of the window and the compare range from stored parts so no read of the page
	reads the population again and each section of the method names the rule the code computes`)

func text(key string, length int) string {
	hash := fnv.New64a()
	hash.Write([]byte(key))
	at := int(hash.Sum64() % uint64(len(words)))
	var body strings.Builder
	for body.Len() < length {
		if body.Len() > 0 {
			body.WriteByte(' ')
		}
		body.WriteString(words[at%len(words)])
		at += 7
	}
	return body.String()
}

func planInfra(spec Spec) infraHistory {
	rng := newRand(spec.Seed, "infra issues")
	count := spec.scaled(issues, 12)
	start := spec.Now.Add(-issueDays * 24 * time.Hour)
	span := spec.Now.Sub(start)
	planned := make([]plannedIssue, count)
	opened := make([]time.Time, count)
	for i := range opened {
		opened[i] = start.Add(within(rng, span))
	}
	slices.SortFunc(opened, func(a, b time.Time) int { return a.Compare(b) })
	life := make([]time.Duration, count)
	for i := range planned {
		planned[i] = plannedIssue{number: i + 1, key: fmt.Sprintf("%s-%d", Project, i+1), parent: -1, opened: opened[i]}
		life[i] = min(max(lasting(rng, 40*time.Hour, 1.0), time.Hour), 60*24*time.Hour)
	}

	open := count - int(math.Round(float64(count)*closedShare))
	score := make([]float64, count)
	for i, issue := range planned {
		recency := float64(issue.opened.Sub(start)) / float64(span)
		score[i] = rng.Float64() * (1 + 4*recency)
		if !issue.opened.Add(life[i]).Before(spec.Now) {
			score[i] = math.Inf(1)
		}
	}
	order := make([]int, count)
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(score[b], score[a]) })
	isOpen := make([]bool, count)
	for _, i := range order[:open] {
		isOpen[i] = true
	}

	p0 := map[int]bool{}
	for _, i := range rng.Perm(count)[:int(math.Round(float64(count)*p0Share))] {
		p0[i] = true
	}
	var roots []int
	for i := range planned {
		issue := &planned[i]
		switch u := rng.Float64(); {
		case p0[i]:
			issue.priority = new(int16(0))
		case u < 0.2:
			issue.priority = new(int16(1))
		case u < 0.6:
			issue.priority = new(int16(2))
		case u < 0.85:
			issue.priority = new(int16(3))
		}
		switch u := rng.Float64(); {
		case u < 0.35:
			issue.repo = repos[0]
		case u < 0.55:
			issue.repo = repos[1]
		case u < 0.70:
			issue.repo = repos[2]
		}
		if len(roots) > 0 && rng.Float64() < 0.35 {
			recent := roots[max(0, len(roots)-30):]
			issue.parent = recent[rng.IntN(len(recent))]
		} else {
			roots = append(roots, i)
		}
		issue.status, issue.reached = "done", len(roles)
		if isOpen[i] {
			pick, total := rng.Float64(), 0.0
			for _, choice := range openStatuses {
				total += choice.weight
				issue.status, issue.reached = choice.status, choice.reached
				if pick < total {
					break
				}
			}
			if p0[i] && rng.Float64() < 0.9 {
				issue.status, issue.reached = "in_progress", 3
			}
			issue.claimed = issue.reached >= 3 && (!p0[i] || issue.status == "in_progress")
			issue.routed = issue.status == "todo" && rng.Float64() < 0.4
		} else {
			issue.closed = new(issue.opened.Add(life[i]))
		}
		end := spec.Now
		if issue.closed != nil {
			end = *issue.closed
		}
		weights := make([]float64, issue.reached)
		total := 0.0
		for r := range weights {
			weights[r] = (0.5 + rng.Float64()) * []float64{1, 0.6, 2.5, 1, 1, 0.5}[r]
			total += weights[r]
		}
		issue.stretch[0] = issue.opened
		at := 0.0
		for r := range weights {
			at += weights[r]
			issue.stretch[r+1] = issue.opened.Add(time.Duration(float64(end.Sub(issue.opened)) * at / total))
		}
		issue.stretch[issue.reached] = end
		issue.observed = !issue.opened.Before(spec.Now.Add(-observedDays * 24 * time.Hour))
	}

	totalEvents := count * eventsPerIssue
	weights := make([]float64, count)
	weightSum := 0.0
	for i := range weights {
		weights[i] = math.Exp(0.7 * rng.NormFloat64())
		weightSum += weights[i]
	}
	assigned := 0
	floors := make([]int, count)
	for i := range planned {
		floors[i] = planned[i].reached + 2
		planned[i].events = max(floors[i], int(float64(totalEvents)*weights[i]/weightSum))
		assigned += planned[i].events
	}
	for assigned != totalEvents {
		i := rng.IntN(count)
		switch {
		case assigned < totalEvents:
			planned[i].events++
			assigned++
		case planned[i].events > floors[i]:
			planned[i].events--
			assigned--
		}
	}
	return infraHistory{issues: planned}
}

type plannedEvent struct {
	at     int64
	issue  int32
	seq    int32
	kind   uint8
	role   int8
	helper int8
	filing bool
}

const (
	kindCreated uint8 = iota
	kindComment
	kindUpdated
	kindClosed
)

var kindNames = []string{"issue.created", "comment.created", "issue.updated", "issue.closed"}

func planEvents(spec Spec, history infraHistory) []plannedEvent {
	rng := newRand(spec.Seed, "infra events")
	total := 0
	for _, issue := range history.issues {
		total += issue.events
	}
	planned := make([]plannedEvent, 0, total)
	for index, issue := range history.issues {
		seq := int32(0)
		add := func(at time.Time, kind uint8, role int8, filing bool) {
			seq++
			planned = append(planned, plannedEvent{at: at.UnixNano(), issue: int32(index), seq: seq, kind: kind,
				role: role, helper: int8(rng.IntN(helperSessions)), filing: filing})
		}
		if issue.parent >= 0 {
			add(issue.opened, kindCreated, 0, true)
		} else {
			add(issue.opened, kindCreated, -1, false)
		}
		middle := issue.events - 1
		if issue.closed != nil {
			middle--
		}
		life := issue.end().Sub(issue.opened)
		role, marked := 0, -1
		for j := range middle {
			at := issue.opened.Add(time.Duration(float64(life) * (float64(j) + 0.5 + 0.4*(rng.Float64()-0.5)) / float64(middle)))
			for role+1 < issue.reached && !at.Before(issue.stretch[role+1]) {
				role++
			}
			switch {
			case role != marked && (role == 2 || role == 4):
				add(at, kindUpdated, int8(role), false)
				marked = role
			case rng.Float64() < helperShare:
				add(at, kindComment, -1, false)
			default:
				add(at, kindComment, int8(role), false)
			}
		}
		if issue.closed != nil {
			add(*issue.closed, kindClosed, int8(len(roles)-1), false)
		}
	}
	slices.SortStableFunc(planned, func(a, b plannedEvent) int { return cmp.Compare(a.at, b.at) })
	return planned
}

func writeInfra(ctx context.Context, pool *store.Pool, spec Spec) (infraHistory, error) {
	history := planInfra(spec)
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, next_number, default_repo) values ($1, 'Infrastructure', 'alice', 1, $2)
	`, Project, repos[0]); err != nil {
		return infraHistory{}, fmt.Errorf("write the project %s: %w", Project, err)
	}
	if err := copyIssues(ctx, pool, history); err != nil {
		return infraHistory{}, err
	}
	if err := copyEvents(ctx, pool, spec, history); err != nil {
		return infraHistory{}, err
	}
	if err := copyHandoffs(ctx, pool, history); err != nil {
		return infraHistory{}, err
	}
	if err := copyObservations(ctx, pool, history); err != nil {
		return infraHistory{}, err
	}
	if _, err := legion.PutSettings(ctx, pool, Project, spec.StateURL, actor); err != nil {
		return infraHistory{}, fmt.Errorf("write INFRA's legion_settings: %w", err)
	}
	return history, nil
}

func copyRows(ctx context.Context, pool *store.Pool, table string, columns []string, rows pgx.CopyFromSource) error {
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{table}, columns, rows); err != nil {
		return fmt.Errorf("copy the rows of %s: %w", table, err)
	}
	return nil
}

func copyIssues(ctx context.Context, pool *store.Pool, history infraHistory) error {
	rows := make([][]any, len(history.issues))
	creator := helperActor(0)
	for i, issue := range history.issues {
		var parent, repo, route, claimedBy *string
		var claimedAt *time.Time
		if issue.parent >= 0 {
			parent = &history.issues[issue.parent].key
		}
		if issue.repo != "" {
			repo = &issue.repo
		}
		current := roles[issue.reached-1]
		if issue.routed {
			route = new("session:s-" + current + "-" + issue.key)
		}
		if issue.claimed {
			claimedBy = new(sessionActor(current, issue.key))
			claimedAt = &issue.stretch[issue.reached-1]
		}
		updated := issue.end()
		if issue.closed == nil {
			updated = issue.stretch[issue.reached-1]
		}
		rows[i] = []any{issue.key, Project, int32(issue.number), issue.title(), issue.status, parent, repo, route, creator,
			issue.opened, updated, issue.closed, int32(issue.events), fmt.Sprintf("%08d", issue.number), issue.priority,
			claimedBy, claimedAt}
	}
	return copyRows(ctx, pool, "issues", []string{"key", "project_key", "number", "title", "status", "parent_key", "repo",
		"route", "created_by", "created_at", "updated_at", "closed_at", "last_seq", "rank", "priority", "claimed_by",
		"claimed_at"}, pgx.CopyFromRows(rows))
}

type eventSource struct {
	history infraHistory
	events  []plannedEvent
	at      int
	values  []any
}

func (s *eventSource) Next() bool {
	s.at++
	return s.at <= len(s.events)
}

func (s *eventSource) Values() ([]any, error) {
	event := s.events[s.at-1]
	issue := s.history.issues[event.issue]
	var actorJSON string
	if event.role >= 0 {
		owner := issue.key
		if event.filing {
			owner = s.history.issues[issue.parent].key
		}
		actorJSON = sessionActor(roles[event.role], owner)
	} else {
		actorJSON = helperActor(int(event.helper))
	}
	at := time.Unix(0, event.at).UTC()
	s.values = append(s.values[:0], issue.key, event.seq, kindNames[event.kind], actorJSON, s.payload(event, issue), false, at)
	return s.values, nil
}

func (s *eventSource) payload(event plannedEvent, issue plannedIssue) string {
	var fields string
	switch event.kind {
	case kindCreated:
		fields = `"status":"triage"`
		if event.filing {
			root := s.history.issues[issue.parent].key
			fields = fmt.Sprintf(`"status":"triage","parent":%q,"ancestors":[%q]`, root, root)
		}
	case kindUpdated:
		fields = `"status":"in_progress"`
		if event.role == 4 {
			fields = `"status":"needs_review"`
		}
	case kindClosed:
		fields = `"status":"done"`
	default:
		key := fmt.Sprintf("%s/%d", issue.key, event.seq)
		return fmt.Sprintf(`{"id":%q,"issue_key":%q,"body":%q}`, commentID(issue.key, event.seq), issue.key,
			text(key, 120+int(event.seq*37%360)))
	}
	return fmt.Sprintf(`{"key":%q,"title":%q,%s}`, issue.key, issue.title(), fields)
}

func (s *eventSource) Err() error { return nil }

func copyEvents(ctx context.Context, pool *store.Pool, spec Spec, history infraHistory) error {
	if err := copyRows(ctx, pool, "events", []string{"issue_key", "seq", "type", "actor", "payload", "notify", "created_at"},
		&eventSource{history: history, events: planEvents(spec, history)}); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `
		insert into event_delivery_state (id, published_at) select id, created_at from events
		on conflict (id) do update set published_at = excluded.published_at
	`); err != nil {
		return fmt.Errorf("write the events' delivery state: %w", err)
	}
	return nil
}

func copyHandoffs(ctx context.Context, pool *store.Pool, history infraHistory) error {
	var rows [][]any
	for _, issue := range history.issues {
		for r, phase := range handoffPhases {
			finished := r+1 < issue.reached || (r < issue.reached && issue.closed != nil)
			if phase == "" || !finished {
				continue
			}
			at := issue.stretch[r+1].Add(-time.Minute)
			rows = append(rows, []any{issue.key, phase, int32(1), text(issue.key+"/"+phase, 400), sessionActor(roles[r], issue.key), at})
		}
	}
	slices.SortStableFunc(rows, func(a, b []any) int { return a[5].(time.Time).Compare(b[5].(time.Time)) })
	return copyRows(ctx, pool, "handoffs", []string{"issue_key", "phase", "version", "body", "author", "created_at"}, pgx.CopyFromRows(rows))
}

func copyObservations(ctx context.Context, pool *store.Pool, history infraHistory) error {
	var rows []legionseed.Observation
	observe := func(issue, field, value string, at time.Time) {
		rows = append(rows, legionseed.Observation{Issue: issue, Field: field, Value: value, At: at})
	}
	for _, issue := range history.issues {
		if !issue.observed {
			continue
		}
		for r := range issue.reached {
			observe(issue.key, legion.FieldPhase, fmt.Sprintf("%q", rolePhases[r]), issue.stretch[r])
			observe(issue.key, legion.ClaimFieldPrefix+roles[r], `"running"`, issue.stretch[r].Add(time.Minute))
			observe(issue.key, legion.InTurnFieldPrefix+roles[r], `true`, issue.stretch[r].Add(time.Minute))
			if r+1 < issue.reached || issue.closed != nil {
				observe(issue.key, legion.InTurnFieldPrefix+roles[r], `false`, issue.stretch[r+1].Add(-time.Minute))
			}
		}
		if issue.reached > 2 {
			observe(issue.key, legion.FieldSlot, fmt.Sprintf("%d", issue.number%standInSlots), issue.stretch[2])
		}
		if issue.closed != nil {
			observe(issue.key, legion.FieldPhase, fmt.Sprintf("%q", legion.PhaseDone), *issue.closed)
			observe(issue.key, legion.FieldSlot, "null", *issue.closed)
		}
	}
	slices.SortStableFunc(rows, func(a, b legionseed.Observation) int { return a.At.Compare(b.At) })
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		var locks advisorystore.Batch
		legion.QueueLockObservations(batch, &locks)
		if err := locks.Send(ctx, tx, batch).Close(); err != nil {
			return err
		}
		var legacy bool
		if err := tx.QueryRow(ctx, `
			select not exists (select from pg_attribute
				where attrelid = 'legion_current'::regclass and attname = 'changed_at' and not attisdropped)
		`).Scan(&legacy); err != nil {
			return err
		}
		if legacy {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"legion_observations"},
				[]string{"project", "issue_key", "field", "value", "observed_at"},
				pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
					row := rows[i]
					return []any{Project, row.Issue, row.Field, row.Value, row.At}, nil
				}))
			return err
		}
		return legionseed.Write(ctx, tx, Project, rows)
	})
}
