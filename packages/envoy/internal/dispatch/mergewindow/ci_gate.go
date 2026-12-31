package mergewindow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// HeldLabel is the label the window keeps on a pull request of a repository of the CI gate while
// its verdict is held: ci.yaml's gate job tests nothing while it stands (spec R13).
const HeldLabel = "merge-window:held"

// LabelWrites writes HeldLabel of a pull request through Dispatch's grant of
// GITHUB_MERGE_WINDOW_LABEL. Each write answers the labels GitHub says the pull request holds
// after it. RemoveHeld answers ErrHeldLabelAbsent where the pull request held no such label. An
// error that wraps ErrHeldLabelNotWritten is a write that certainly changed nothing; any other
// error leaves open whether GitHub made the write.
type LabelWrites interface {
	AddHeld(ctx context.Context, repo string, number int) ([]string, error)
	RemoveHeld(ctx context.Context, repo string, number int) ([]string, error)
}

// ErrHeldLabelAbsent is RemoveHeld's answer where the pull request held no HeldLabel.
var ErrHeldLabelAbsent = errors.New("the pull request holds no " + HeldLabel + " label")

// ErrHeldLabelNotWritten is wrapped by a write's error where the write certainly changed nothing:
// GitHub refused it, or it was never sent.
var ErrHeldLabelNotWritten = errors.New("the write of the " + HeldLabel + " label was not made")

const (
	labelsAtOnce       = 4
	defaultLabelBudget = 20 * time.Second
	labelWriteLife     = 30 * 24 * time.Hour
	labelRefusedWait   = time.Minute
	labelRefusedCap    = 30 * time.Minute
)

type labelBudget struct {
	left time.Duration
}

func (e *Evaluator) newLabelBudget() labelBudget {
	return labelBudget{left: cmp.Or(e.LabelBudget, defaultLabelBudget)}
}

const (
	labelWritten = "written"
	labelAbsent  = "absent"
	labelFailed  = "failed"
	labelUnknown = "unknown"
)

func countedLabelWrite(alias string) string {
	return fmt.Sprintf("(%[1]s.outcome in ('%[2]s', '%[3]s') or %[1]s.outcome = '%[4]s' and %[1]s.action = 'add')",
		alias, labelWritten, labelAbsent, labelUnknown)
}

// ParseCIGate reads the CI gate's setting, raw: comma-separated repositories, each trimmed and
// lowercased as repos, the window's repository list, names it, one of repos and named once. A
// blank raw gates no repository. Any other entry is refused, naming it.
func ParseCIGate(raw string, repos []string) ([]string, error) {
	return parseCIGate(raw, repos, true)
}

// CheckCIGate checks the CI gate's setting, raw, while the window's repository list is refused:
// each entry, trimmed and lowercased, a GitHub owner/name named once, and a blank raw taken. It
// holds no entry to a list.
func CheckCIGate(raw string) error {
	_, err := parseCIGate(raw, nil, false)
	return err
}

func parseCIGate(raw string, repos []string, listed bool) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var gated []string
	for _, entry := range strings.Split(raw, ",") {
		repo := strings.ToLower(strings.TrimSpace(entry))
		switch {
		case repo == "":
			return nil, fmt.Errorf("entry %q: it names no repository", entry)
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		case slices.Contains(gated, repo):
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		gated = append(gated, repo)
	}
	return gated, nil
}

func (e *Evaluator) gated(repo string) bool {
	return e.Labels != nil && slices.ContainsFunc(e.CIGate, func(r string) bool { return strings.EqualFold(r, repo) })
}

type labelWrite struct {
	number  int
	head    string
	add     bool
	had     []string
	outcome string
	labels  []string
}

func (w labelWrite) action() string {
	if w.add {
		return "add"
	}
	return "remove"
}

func (e *Evaluator) setLabels(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot, decisions []decision, budget *labelBudget) {
	if !e.gated(repo) {
		return
	}
	pulls := make(map[int]PullRequest, len(s.PullRequests))
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
	}
	var writes []labelWrite
	now := e.clock().Now()
	for _, d := range decisions {
		p, ok := pulls[d.number]
		if !ok || p.Head != d.head || p.Labels == nil || now.Before(d.peerReadUntil) {
			continue
		}
		if want := d.verdict == journalHeld; slices.Contains(p.Labels, HeldLabel) != want {
			writes = append(writes, labelWrite{number: d.number, head: d.head, add: want, had: p.Labels})
		}
	}
	e.writeLabels(ctx, lease, repo, writes, budget)
}

func (e *Evaluator) setRecordedLabels(ctx context.Context, lease *pgxpool.Conn, m *member, budget *labelBudget) {
	if !e.gated(m.repo) || m.fingerprint == "" || m.state.decided != m.fingerprint {
		return
	}
	rows, err := lease.Query(ctx, `select number, head, verdict, peer_read_until from merge_window_decisions where repo = $1`, m.repo)
	if err == nil {
		var decisions []decision
		decisions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (decision, error) {
			var d decision
			var until *time.Time
			err := row.Scan(&d.number, &d.head, &d.verdict, &until)
			if until != nil {
				d.peerReadUntil = *until
			}
			return d, err
		})
		if err == nil {
			e.setLabels(ctx, lease, m.repo, m.snapshot, decisions, budget)
			return
		}
	}
	m.log.Error("dispatch: merge window: read the recorded decisions the held label follows", "error", err)
}

func (e *Evaluator) removeOwnLabels(ctx context.Context, lease *pgxpool.Conn, budget *labelBudget) {
	gated := make([]string, len(e.CIGate))
	for i, repo := range e.CIGate {
		gated[i] = strings.ToLower(repo)
	}
	log := e.log()
	rows, err := lease.Query(ctx, `select w.repo, w.number, w.head from pull_request_heads h
		cross join lateral (select repo, number, head, action from merge_window_label_writes w
			where w.repo = lower(h.repo) and w.number = h.number and `+countedLabelWrite("w")+` order by w.id desc limit 1) w
		where h.state = 'open' and w.action = 'add' and not (w.repo = any($1::text[])) order by w.repo, w.number`, gated)
	if err != nil {
		log.Error("dispatch: merge window: read the window's own labels outside the CI gate", "error", err)
		return
	}
	type own struct {
		repo   string
		number int
		head   string
	}
	owned, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (own, error) {
		var o own
		return o, row.Scan(&o.repo, &o.number, &o.head)
	})
	if err != nil {
		log.Error("dispatch: merge window: read the window's own labels outside the CI gate", "error", err)
		return
	}
	if len(owned) == 0 {
		return
	}
	if e.Labels == nil {
		e.noLabelWriter.Do(func() {
			log.Error("dispatch: merge window: labels the window added stand outside the CI gate, and no label writer is set to remove them (DISPATCH_BROKER_URL)",
				"labels", len(owned))
		})
		return
	}
	byRepo := map[string][]labelWrite{}
	var repos []string
	for _, o := range owned {
		if _, seen := byRepo[o.repo]; !seen {
			repos = append(repos, o.repo)
		}
		byRepo[o.repo] = append(byRepo[o.repo], labelWrite{number: o.number, head: o.head})
	}
	for _, repo := range repos {
		e.writeLabels(ctx, lease, repo, byRepo[repo], budget)
	}
}

func (e *Evaluator) writeLabels(ctx context.Context, lease *pgxpool.Conn, repo string, writes []labelWrite, budget *labelBudget) {
	if len(writes) == 0 {
		return
	}
	log := e.log().With("repository", repo)
	if writes = e.pastRefusals(ctx, lease, repo, writes, log); len(writes) == 0 {
		return
	}
	if budget.left <= 0 {
		log.Warn("dispatch: merge window: the pass's label budget is spent; the writes wait for the next pass", "writes", len(writes))
		return
	}
	started := time.Now()
	sendCtx, cancel := context.WithTimeout(ctx, budget.left)
	defer cancel()
	slots := make(chan struct{}, labelsAtOnce)
	var wg sync.WaitGroup
	for i := range writes {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			w := &writes[i]
			if sendCtx.Err() != nil {
				return
			}
			var err error
			if w.add {
				w.labels, err = e.Labels.AddHeld(sendCtx, repo, w.number)
			} else {
				w.labels, err = e.Labels.RemoveHeld(sendCtx, repo, w.number)
			}
			switch {
			case err == nil:
				w.outcome = labelWritten
			case !w.add && errors.Is(err, ErrHeldLabelAbsent):
				w.outcome = labelAbsent
				if w.had != nil {
					w.labels = slices.DeleteFunc(slices.Clone(w.had), func(label string) bool { return label == HeldLabel })
				}
			case errors.Is(err, ErrHeldLabelNotWritten):
				w.outcome, w.labels = labelFailed, nil
				log.Warn("dispatch: merge window: a write of the held label was not made", "number", w.number, "action", w.action(), "error", err)
			default:
				w.outcome, w.labels = labelUnknown, nil
				log.Warn("dispatch: merge window: a write of the held label ended with no answer that tells whether GitHub made it", "number", w.number, "action", w.action(), "error", err)
			}
		})
	}
	wg.Wait()
	budget.left -= time.Since(started)
	sent := 0
	for _, w := range writes {
		if w.outcome == "" {
			continue
		}
		sent++
		if _, err := lease.Exec(ctx, `insert into merge_window_label_writes (repo, number, head, action, outcome, written_at) values ($1, $2, $3, $4, $5, $6)`,
			repo, w.number, w.head, w.action(), w.outcome, e.clock().Now()); err != nil {
			log.Error("dispatch: merge window: journal a write of the held label", "number", w.number, "action", w.action(), "error", err)
		}
		if w.labels == nil {
			continue
		}
		slices.Sort(w.labels)
		if _, err := lease.Exec(ctx, `update pull_request_window_facts set labels = $3 where repo = $1 and number = $2`,
			repo, w.number, w.labels); err != nil {
			log.Error("dispatch: merge window: record the labels GitHub answered", "number", w.number, "error", err)
		}
	}
	if sent < len(writes) {
		log.Warn("dispatch: merge window: the pass's label budget is spent; the writes left wait for the next pass", "unsent", len(writes)-sent)
	}
	log.Info("dispatch: merge window: wrote the held label", "writes", sent)
}

func refusedLabelWait(refusals int) time.Duration {
	wait := labelRefusedWait
	for range refusals - 1 {
		if wait >= labelRefusedCap {
			break
		}
		wait *= 2
	}
	return min(wait, labelRefusedCap)
}

type labelRefusals struct {
	number int
	count  int
	last   time.Time
}

func (e *Evaluator) pastRefusals(ctx context.Context, lease *pgxpool.Conn, repo string, writes []labelWrite, log *slog.Logger) []labelWrite {
	numbers, heads, actions := make([]int, len(writes)), make([]string, len(writes)), make([]string, len(writes))
	for i, w := range writes {
		numbers[i], heads[i], actions[i] = w.number, w.head, w.action()
	}
	rows, err := lease.Query(ctx, `select t.number, count(*)::int, max(w.written_at)
		from unnest($2::integer[], $3::text[], $4::text[]) as t(number, head, action)
		join merge_window_label_writes w on w.repo = $1 and w.number = t.number and w.head = t.head and w.action = t.action and w.outcome = $5
			and w.id > coalesce((select max(o.id) from merge_window_label_writes o where o.repo = $1 and o.number = t.number
				and (o.head <> t.head or o.action <> t.action or o.outcome <> $5)), 0)
		group by t.number`, repo, numbers, heads, actions, labelFailed)
	var refusals []labelRefusals
	if err == nil {
		refusals, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (labelRefusals, error) {
			var r labelRefusals
			return r, row.Scan(&r.number, &r.count, &r.last)
		})
	}
	if err != nil {
		log.Error("dispatch: merge window: read the refused writes of the held label", "error", err)
		return writes
	}
	now := e.clock().Now()
	kept := writes[:0]
	for _, w := range writes {
		if i := slices.IndexFunc(refusals, func(r labelRefusals) bool { return r.number == w.number }); i >= 0 &&
			now.Before(refusals[i].last.Add(refusedLabelWait(refusals[i].count))) {
			continue
		}
		kept = append(kept, w)
	}
	if waiting := len(writes) - len(kept); waiting > 0 {
		log.Info("dispatch: merge window: writes of the held label GitHub refused wait before they are sent again", "waiting", waiting)
	}
	return kept
}
