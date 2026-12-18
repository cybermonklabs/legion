package mergewindow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// HeldLabel is the label the window keeps on a pull request of a repository of the CI gate while
// its verdict is held: ci.yaml's gate job tests nothing while it stands (spec R13).
const HeldLabel = "merge-window:held"

// LabelWrites writes HeldLabel of a pull request of a gated repository through Dispatch's grant of
// GITHUB_MERGE_WINDOW_LABEL. Each write answers the labels GitHub says the pull request holds
// after it. RemoveHeld answers ErrHeldLabelAbsent where the pull request held no such label.
type LabelWrites interface {
	AddHeld(ctx context.Context, repo string, number int) ([]string, error)
	RemoveHeld(ctx context.Context, repo string, number int) ([]string, error)
}

// ErrHeldLabelAbsent is RemoveHeld's answer where the pull request held no HeldLabel.
var ErrHeldLabelAbsent = errors.New("the pull request holds no " + HeldLabel + " label")

const (
	// labelsAtOnce is the most label writes one pass has open at once.
	labelsAtOnce = 4
	// labelWriteLife is how long a label write that a later one of its pull request followed is
	// kept: the last write of each pull request stays, since whether the window's own add stands
	// is read from it when its repository leaves the CI gate.
	labelWriteLife = 30 * 24 * time.Hour
)

// The outcomes the label journal keeps of a write (merge_window_label_writes.outcome).
const (
	labelWritten = "written"
	labelAbsent  = "absent"
	labelFailed  = "failed"
)

// ParseCIGate reads the CI gate's setting, raw: comma-separated repositories, each trimmed and
// lowercased as repos, the window's repository list, names it, one of repos and named once. A
// blank raw gates no repository. Any other entry is refused, naming it.
func ParseCIGate(raw string, repos []string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var gated []string
	for _, entry := range strings.Split(raw, ",") {
		repo := strings.ToLower(strings.TrimSpace(entry))
		switch {
		case repo == "":
			return nil, fmt.Errorf("entry %q: it names no repository", entry)
		case !slices.Contains(repos, repo):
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
// adds the label or removes it, the labels the window's facts held of it (nil where it read none),
// and once sent, its outcome and the labels it holds after it, nil where that is not known.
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

// setLabels sets HeldLabel of each pull request of s that decisions judged, in a repository of the
// CI gate, to match its decision, also where another writer changed the label: a held verdict
// adds it, a free or unread one removes it. A pull request whose labels no read has read gets no
// write, and neither does one whose label already matches its decision.
func (e *Evaluator) setLabels(ctx context.Context, lease *pgxpool.Conn, repo string, s Snapshot, decisions []decision) {
	if !e.gated(repo) {
		return
	}
	labels := make(map[int][]string, len(s.PullRequests))
	for _, p := range s.PullRequests {
		labels[p.Number] = p.Labels
	}
	var writes []labelWrite
	for _, d := range decisions {
		held := labels[d.number]
		if held == nil {
			continue
		}
		if want := d.verdict == journalHeld; slices.Contains(held, HeldLabel) != want {
			writes = append(writes, labelWrite{number: d.number, head: d.head, add: want, had: held})
		}
	}
	e.writeLabels(ctx, lease, repo, writes)
}

// removeOwnLabels removes, in each repository outside the CI gate, the label of each pull request
// whose last journalled write was the window's own add that GitHub took, and no other label, and
// prunes the writes past labelWriteLife that a later write of their pull request followed.
func (e *Evaluator) removeOwnLabels(ctx context.Context, lease *pgxpool.Conn, now time.Time) {
	if e.Labels == nil {
		return
	}
	log := e.log()
	if _, err := lease.Exec(ctx, `delete from merge_window_label_writes w where w.written_at < $1
		and exists (select from merge_window_label_writes l where l.repo = w.repo and l.number = w.number and l.id > w.id)`,
		now.Add(-labelWriteLife)); err != nil {
		log.Error("dispatch: merge window: prune the label journal", "error", err)
	}
	gated := make([]string, len(e.CIGate))
	for i, repo := range e.CIGate {
		gated[i] = strings.ToLower(repo)
	}
	rows, err := lease.Query(ctx, `select repo, number, head from (
			select distinct on (repo, number) repo, number, head, action, outcome
			from merge_window_label_writes where not (lower(repo) = any($1::text[])) order by repo, number, id desc) last
		where action = 'add' and outcome = $2 order by repo, number`, gated, labelWritten)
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
	byRepo := map[string][]labelWrite{}
	var repos []string
	for _, o := range owned {
		if _, seen := byRepo[o.repo]; !seen {
			repos = append(repos, o.repo)
		}
		byRepo[o.repo] = append(byRepo[o.repo], labelWrite{number: o.number, head: o.head})
	}
	for _, repo := range repos {
		e.writeLabels(ctx, lease, repo, byRepo[repo])
	}
}

// writeLabels sends writes of repo, labelsAtOnce at a time, and then journals each with its
// outcome (merge_window_label_writes) and makes the labels GitHub answered it with the pull
// request's facts, so the next snapshot holds them. A write GitHub refused is journalled failed,
// and the next judging pass of the repository tries it again.
func (e *Evaluator) writeLabels(ctx context.Context, lease *pgxpool.Conn, repo string, writes []labelWrite) {
	if len(writes) == 0 {
		return
	}
	log := e.log().With("repository", repo)
	slots := make(chan struct{}, labelsAtOnce)
	var wg sync.WaitGroup
	for i := range writes {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			w := &writes[i]
			var err error
			if w.add {
				w.labels, err = e.Labels.AddHeld(ctx, repo, w.number)
			} else {
				w.labels, err = e.Labels.RemoveHeld(ctx, repo, w.number)
			}
			switch {
			case err == nil:
				w.outcome = labelWritten
			case !w.add && errors.Is(err, ErrHeldLabelAbsent):
				w.outcome = labelAbsent
				if w.had != nil {
					w.labels = slices.DeleteFunc(slices.Clone(w.had), func(label string) bool { return label == HeldLabel })
				}
			default:
				w.outcome, w.labels = labelFailed, nil
				log.Warn("dispatch: merge window: write the held label", "number", w.number, "action", w.action(), "error", err)
			}
		})
	}
	wg.Wait()
	for _, w := range writes {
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
	log.Info("dispatch: merge window: wrote the held label", "writes", len(writes))
}
