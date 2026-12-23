package mergewindow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	// labelsAtOnce is the most label writes one repository's pass has open at once.
	labelsAtOnce = 4
	// defaultLabelBudget is a pass's label budget where Evaluator.LabelBudget is zero. The pass
	// holds the merge-window lease while it writes, so a GitHub that does not answer must not hold
	// the pass longer than a small part of PassInterval.
	defaultLabelBudget = 20 * time.Second
	// labelWriteLife is how long a label write that a later write of its pull request followed is
	// kept. The last write of each pull request stays: whether the window's own add stands is read
	// from it when its repository leaves the CI gate.
	labelWriteLife = 30 * 24 * time.Hour
)

// labelBudget is what is left of one pass's label budget. pass makes one and hands it to each of
// its label writes in turn (writeLabels), which spends it by the time its writes take.
type labelBudget struct {
	left time.Duration
}

// newLabelBudget is the label budget of one pass.
func (e *Evaluator) newLabelBudget() labelBudget {
	return labelBudget{left: cmp.Or(e.LabelBudget, defaultLabelBudget)}
}

// The outcomes the label journal keeps of a write (merge_window_label_writes.outcome). A failed
// write certainly changed nothing (ErrHeldLabelNotWritten). One of unknown outcome ended with no
// answer, a server error or no readable answer, so GitHub may have made it.
const (
	labelWritten = "written"
	labelAbsent  = "absent"
	labelFailed  = "failed"
	labelUnknown = "unknown"
)

// countedLabelWrite is the condition, on the journal row alias names, of a write that can be the
// last write of a pull request's label (removeOwnLabels, PruneJournal): one GitHub took, and an add
// of unknown outcome, which may have landed. A failed write changed nothing, and a remove of unknown
// outcome may not have landed, so neither counts, and the window's own add before it stands.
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

// parseCIGate holds each entry to repos only when listed; otherwise it checks that the entry could
// belong to a valid list.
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

// gated is whether repo is a repository of the CI gate the evaluator writes labels of.
func (e *Evaluator) gated(repo string) bool {
	return e.Labels != nil && slices.ContainsFunc(e.CIGate, func(r string) bool { return strings.EqualFold(r, repo) })
}

// labelWrite is one write of HeldLabel: the pull request, the head the window judged, whether it
// adds the label or removes it, the labels the snapshot held of it (nil where it read none), and
// once sent, its outcome ("" while unsent) and the labels it holds after it, nil where that is not
// known.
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

// setLabels sets HeldLabel of each pull request of s, in a repository of the CI gate, to match its
// decision at its head: a held verdict adds it, a free or unread one removes it. It compares each
// decision with the labels s holds, so it also puts back what another writer changed, and a write
// GitHub refused is sent again by the next pass. A pull request whose labels no read has read, one
// with no decision at its current head, and one whose label already matches get no write.
func (e *Evaluator) setLabels(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot, decisions []decision, budget *labelBudget) {
	if !e.gated(repo) {
		return
	}
	pulls := make(map[int]PullRequest, len(s.PullRequests))
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
	}
	var writes []labelWrite
	for _, d := range decisions {
		p, ok := pulls[d.number]
		if !ok || p.Head != d.head || p.Labels == nil {
			continue
		}
		if want := d.verdict == journalHeld; slices.Contains(p.Labels, HeldLabel) != want {
			writes = append(writes, labelWrite{number: d.number, head: d.head, add: want, had: p.Labels})
		}
	}
	e.writeLabels(ctx, lease, repo, writes, budget)
}

// setRecordedLabels is setLabels for a repository the pass does not judge, whose snapshot m.snapshot
// is the input of the decisions the last judging pass recorded (merge_window_decisions): it sets
// the labels to match those. Where the recorded decisions are of another input it writes nothing,
// and the pass that judges this input sets them.
func (e *Evaluator) setRecordedLabels(ctx context.Context, lease *pgxpool.Conn, m *member, budget *labelBudget) {
	if !e.gated(m.repo) || m.fingerprint == "" || m.state.decided != m.fingerprint {
		return
	}
	rows, err := lease.Query(ctx, `select number, head, verdict from merge_window_decisions where repo = $1`, m.repo)
	if err == nil {
		var decisions []decision
		decisions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (decision, error) {
			var d decision
			return d, row.Scan(&d.number, &d.head, &d.verdict)
		})
		if err == nil {
			e.setLabels(ctx, lease, m.repo, m.snapshot, decisions, budget)
			return
		}
	}
	m.log.Error("dispatch: merge window: read the recorded decisions the held label follows", "error", err)
}

// removeOwnLabels removes, in each repository outside the CI gate, the label of each open pull
// request whose last counted write (merge_window_label_writes, countedLabelWrite) was the window's
// own add, and no other label. It reads the journal of the open pull requests alone, so the read
// does not grow with the pull requests that closed; a closed one's label is removed once it opens
// again. With no label writer it writes nothing, and says so once.
func (e *Evaluator) removeOwnLabels(ctx context.Context, lease *pgxpool.Conn, budget *labelBudget) {
	gated := make([]string, len(e.CIGate))
	for i, repo := range e.CIGate {
		gated[i] = strings.ToLower(repo)
	}
	log := e.log()
	// The journal names each repository as DISPATCH_MERGE_WINDOW_REPOS does, lowercased.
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

// writeLabels sends writes of repo, labelsAtOnce at a time, within what is left of the pass's label
// budget, and then journals each it sent with its outcome (merge_window_label_writes) and records
// the labels GitHub answered it with as the pull request's facts, so the next snapshot holds them
// before the reconcile reads them again. A write the budget left unsent is not journalled: the next
// pass compares the labels again and sends it.
func (e *Evaluator) writeLabels(ctx context.Context, lease *pgxpool.Conn, repo string, writes []labelWrite, budget *labelBudget) {
	if len(writes) == 0 {
		return
	}
	log := e.log().With("repository", repo)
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
		if _, err := lease.Exec(ctx, `insert into merge_window_label_writes (repo, number, head, action, outcome) values ($1, $2, $3, $4, $5)`,
			repo, w.number, w.head, w.action(), w.outcome); err != nil {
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
