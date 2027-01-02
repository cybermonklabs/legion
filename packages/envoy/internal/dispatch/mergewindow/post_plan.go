package mergewindow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type verdictRow struct {
	id                         int64
	conclusion, title, summary string
	confirmed                  bool
	revision, appID            int64
	postedAt                   time.Time
}

const legacyGiveWayPrefix = "Could not judge, holds nothing: "

func (r verdictRow) legacyGiveWay() bool {
	return r.conclusion == "success" && strings.HasPrefix(r.title, legacyGiveWayPrefix)
}

func (r verdictRow) gaveWay() bool {
	return r.confirmed && r.conclusion == unreadConclusion && strings.HasPrefix(r.title, gaveWayPrefix)
}

type change struct {
	verdict  HeadVerdict
	summary  string
	create   bool
	reason   string
	capWait  bool
	row      verdictRow
	update   bool
	group    bool
	stay     bool
	revision int64
	current  func(context.Context, store.Queryer) (bool, error)

	revokes bool

	queuePosition int
}

func (c change) unreadRelabel() bool {
	return c.create && !c.revokes && c.row.confirmed && c.row.conclusion == "failure" &&
		c.verdict.Conclusion == unreadConclusion &&
		!strings.HasPrefix(c.row.title, queueCapPrefix) && !strings.HasPrefix(c.row.title, layerWaitPrefix)
}

func (c change) halfBound(named bool) bool {
	if c.grouped() {
		return false
	}
	return c.unreadRelabel() || (!c.create && !c.update && !c.stay) || (named && c.create)
}

// grouped is whether the change writes the run of a merge group's commit.
func (c change) grouped() bool {
	return c.group || c.verdict.mergeGroup()
}

// firstRun is whether the change creates the first run at its head: the journal records no run
// there.
func (c change) firstRun() bool {
	return c.create && c.row.id == 0
}

func writeOrder(a, b change, named bool) int {
	aHalf, bHalf := a.halfBound(named), b.halfBound(named)
	if order := falseFirst(aHalf, bHalf); order != 0 || !aHalf {
		return order
	}
	return a.row.postedAt.Compare(b.row.postedAt)
}

func (v HeadVerdict) mergeGroup() bool {
	return len(v.PullRequests) == 1 && v.PullRequests[0].Kind == MergeGroup
}

func (p *publication) groupPosition(head string) int {
	if p.groupPositions == nil {
		p.groupPositions = make(map[string]int, len(p.snapshot.Queue))
		for _, entry := range p.snapshot.Queue {
			if entry.Group == "" || entry.Position <= 0 {
				continue
			}
			if position := p.groupPositions[entry.Group]; position == 0 || entry.Position < position {
				p.groupPositions[entry.Group] = entry.Position
			}
		}
	}
	return p.groupPositions[head]
}

func createReason(row verdictRow, posted bool, conclusion string) string {
	switch {
	case !posted:
		return "no posted run"
	case row.conclusion != conclusion:
		return "conclusion changed"
	case !row.confirmed:
		return "posted run not confirmed"
	}
	return ""
}

func failureFirst(a, b change) int {
	return falseFirst(!a.holds(), !b.holds())
}

func (c change) holds() bool {
	return c.verdict.Conclusion != "success"
}

func (c change) clears() bool {
	return c.verdict.Conclusion == "success" && (c.row.conclusion == "failure" || c.row.conclusion == unreadConclusion)
}

func (v HeadVerdict) givesWay() bool {
	return len(v.PullRequests) > 0 && !slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind != GivesWay })
}

func summaryChanged(row verdictRow, summary, sum string) bool {
	if row.summary == sum {
		return false
	}
	previousFormat, hasNotice := strings.CutPrefix(summary, settlementNotice)
	return !hasNotice || row.summary != summarySHA(previousFormat)
}

func patchDue(row verdictRow, v HeadVerdict, sum string) bool {
	switch {
	case row.title != v.Title:
		return true
	case !summaryChanged(row, v.Summary, sum):
		return false
	}
	return row.summary == "" || !v.givesWay()
}

func falseFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func planPosts(verdicts []HeadVerdict, posted map[string]verdictRow, unread map[string]bool, stays map[string][]int) (creates, patches []change, kept, withheld, waiting int) {
	for _, v := range verdicts {
		row, ok := posted[v.Head]
		numbers := stays[v.Head]
		retain := v.Kept || len(numbers) > 0
		legacy := row.legacyGiveWay()
		stale := legacy || row.gaveWay()
		bounded := len(numbers) > 0 && !ok && !unread[v.Head] && v.waitedBound
		if retain && !stale && !bounded {
			if !ok {
				withheld++
				continue
			}
			kept++
			if v.Kept {
				continue
			}
			stay := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers)}
			if sum := summarySHA(stay.Summary); summaryChanged(row, stay.Summary, sum) {
				patches = append(patches, change{verdict: stay, summary: sum, row: row, stay: true})
			}
			continue
		}
		replaced := retain && stale && v.Conclusion == "success" || bounded && v.Conclusion != unreadConclusion
		if replaced && !slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool {
			return r.Kind == Queued || r.Kind == MergeGroup
		}) {
			v.Conclusion = unreadConclusion
			n := 0
			if len(numbers) > 0 {
				n = numbers[0]
			} else if len(v.PullRequests) > 0 {
				n = v.PullRequests[0].Number
			}
			v.Title = fmt.Sprintf("%s#%d waits for its place in the merge queue", notJudgedPrefix, n)
			switch {
			case bounded:
				v.Summary = settlementNotice + "No check was posted at this commit while its place in the merge queue was not read, and the window waited 15 minutes for that read. The current queue place has not been confirmed."
			case legacy:
				v.Summary = settlementNotice + "The previous check passed while the window could not judge this commit. The current queue place has not been confirmed."
			default:
				v.Summary = settlementNotice + "The previous check could not judge this commit while GitHub was not read. The current queue place has not been confirmed."
			}
		}
		if len(v.waitsFor) > 0 {
			if !stale && (ok || unread[v.Head] || !v.waitedBound) {
				waiting++
				continue
			}
			v.Conclusion = unreadConclusion
		}
		if unread[v.Head] && v.Conclusion == "success" {
			continue
		}
		sum := summarySHA(v.Summary)
		switch reason := createReason(row, ok, v.Conclusion); {
		case reason != "":
			c := change{verdict: v, summary: sum, create: true, reason: reason, row: row}
			c.revokes = (row.conclusion == "success" || ok && !row.confirmed || unread[v.Head]) && c.holds()
			creates = append(creates, c)
		case patchDue(row, v, sum):
			capWait := slices.ContainsFunc(v.PullRequests, func(r PullRequestVerdict) bool { return r.Kind == WaitsForCap })
			patches = append(patches, change{verdict: v, summary: sum, capWait: capWait, row: row})
		}
	}
	return creates, patches, kept, withheld, waiting
}

func (p *publication) logPlan(verdicts []HeadVerdict, rows map[string]verdictRow) {
	if !p.log.Enabled(p.ctx, slog.LevelInfo) {
		return
	}
	creates, patches := p.creates, p.patches
	for _, v := range verdicts {
		row, recorded := rows[v.Head]
		plan := "defer"
		var planned HeadVerdict
		if recorded {
			plan = "keep"
		}
		switch {
		case len(creates) > 0 && creates[0].verdict.Head == v.Head:
			plan, planned, creates = "planned_create", creates[0].verdict, creates[1:]
		case len(patches) > 0 && patches[0].verdict.Head == v.Head:
			plan, planned, patches = "planned_patch", patches[0].verdict, patches[1:]
		}
		group := v.mergeGroup()
		log := p.log
		if group {
			log = log.With("queue_position", p.groupPosition(v.Head))
		}
		log.Info("dispatch: merge window: computed the check-run plan", "head", v.Head,
			"conclusion", v.Conclusion, "title", v.Title, "group", group, "plan", plan, "kept", v.Kept, "waits_for", v.waitsFor,
			"planned_conclusion", planned.Conclusion, "planned_title", planned.Title,
			"posted_verdicts_read", rows != nil, "recorded_check_run_id", row.id,
			"recorded_conclusion", row.conclusion, "recorded_title", row.title, "recorded_confirmed", row.confirmed)
	}
}

func (e *Evaluator) plan(p *publication, verdicts []HeadVerdict, stays map[string][]int, reads *publicationReadBudget) bool {
	rows, err := p.journal.readVerdicts(p.ctx, p.lease, p.repo, 0, nil)
	if err != nil {
		p.log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		p.logPlan(verdicts, nil)
		return false
	}
	p.heads = make([]string, len(verdicts))
	for k, v := range verdicts {
		p.heads[k] = v.Head
	}
	held := func() string {
		if e.renew(p); p.stopped {
			return ""
		}
		return p.token
	}
	unread, observed := p.journal.observePublications(e, p.ctx, p.lease, p.repo, p.owner, p.name, held, p.heads, rows, p.now, reads)
	p.all = p.all && observed
	p.creates, p.patches, p.cost.kept, p.cost.withheld, p.cost.waiting = planPosts(verdicts, rows, unread, stays)
	p.left = len(p.creates) + len(p.patches)
	p.logPlan(verdicts, rows)
	return true
}

func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

func (j publicationJournal) readVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string, appID int64, heads []string) (map[string]verdictRow, error) {
	if j.named() {
		return j.readNamedVerdicts(ctx, lease, repo, appID, heads)
	}
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from merge_window_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id), v.posted_at
		from merge_window_verdicts v where v.repo=$1`, repo)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed, &row.postedAt}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}
