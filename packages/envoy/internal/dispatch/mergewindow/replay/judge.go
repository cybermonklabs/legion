package replay

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Rule is one of the rules R3 of dispatch://INFRA-7584/spec checks each posted verdict against,
// by its letter there. R3 follows R25 of dispatch://INFRA-6534/spec (b-r-queue-ahead): an entry
// already in the merge queue holds a pull request whose head adds a conflict to its head, at any
// rank.
type Rule string

// The rules the judge checks.
const (
	// RuleHeld (a): each holder of a held pull request is either a ready pull request that ranks
	// above it and would receive a conflict from it, or an entry already in the merge queue, of
	// any rank, whose head would receive a conflict from it.
	RuleHeld Rule = "a"
	// RuleFree (b): a free pull request adds no conflict to ready work of higher rank, nor to an
	// entry already in the queue.
	RuleFree Rule = "b"
	// RuleTop (c): the top ready pull request is held only by an entry already in the queue.
	RuleTop Rule = "c"
	// RuleQueued (d): a queued pull request keeps its success.
	RuleQueued Rule = "d"
	// RuleUnread (e): a pull request with an unread fact gets no new success.
	RuleUnread Rule = "e"
)

var ruleTexts = map[Rule]string{
	RuleHeld:   "each holder of a held pull request is either a ready pull request that ranks above it and would receive a conflict from it, or an entry already in the merge queue, of any rank, whose head would receive a conflict from it",
	RuleFree:   "a free pull request adds no conflict to ready work of higher rank, nor to an entry already in the queue",
	RuleTop:    "the top ready pull request is held only by an entry already in the queue",
	RuleQueued: "a queued pull request keeps its success",
	RuleUnread: "a pull request with an unread fact gets no new success",
}

// Text is the rule in words.
func (r Rule) Text() string { return ruleTexts[r] }

// Judgement is what Judge found: how many checks of a rule the record decided, each verdict that
// breaks a rule, and each check the record could not decide, with the unread fact of the record it
// names where one explains it.
type Judgement struct {
	Checked   int
	Breaks    []Break
	Unchecked []Unchecked
}

// Break is one post that breaks a rule: the rule, the post (its place in Result.Posts, its time,
// head, conclusion and title), the pull request whose line or head breaks it, and the facts of the
// record that break it, then the facts it was judged on.
type Break struct {
	Rule              Rule
	Post              int
	At                time.Time
	Head              string
	Pull              int
	Conclusion, Title string
	Facts             []string
}

// Unchecked is one check the record could not decide, which counts as no pass: the rule (""
// for every rule of a post's line, or of a post); the post (its place in Result.Posts, its time,
// head and conclusion, and whether it is a new success: a success where its head's previous post
// was none or no success); the pull request it is of; why; and the Unread of the record that
// holds unread a fact of the rule's facts at the post's moment (Record.Unread's own entry). Where
// a rule's facts hold such a fact, R3 does not check that rule for that verdict, and counts it as
// unchecked, not as a break. Unread is nil where no Unread of the record explains the open check:
// the judge follows no stack, a line of a pull request based on another branch, or one the record
// holds not open or at another head than the post's, a post that matched no structured verdict,
// an answer the record lacks, a rank not read because Dispatch had attributed the pull request to
// nothing yet or its issue did not exist yet, and the like. Such an item, and one whose post is a
// new success whatever it names, fails the replay (Report.Reasons).
type Unchecked struct {
	Rule       Rule
	Post       int
	At         time.Time
	Head       string
	Conclusion string
	NewSuccess bool
	Pull       int
	Reason     string
	Unread     *Unread
}

// Judge checks each post of res against R3's rules with the facts of the post's moment, rebuilt
// from rec alone: never from the replay's store, and never from the snapshot the evaluator
// judged, which a planted fault may have changed (Options.Plant). At each post's time it reads:
//
//   - each pull request's state, head, base, draft flag and queue place (Record.PullAt);
//   - its standing approvals: each writer's latest APPROVED or CHANGES_REQUESTED review by then,
//     not dismissed by then, an APPROVED one an approval at its commit; and an approval carried to
//     the head by the record's forward-merge answer at the default branch's head then;
//   - the required checks failed at its head: of each name the run of the highest id started by
//     then, failed where it completed by then with a conclusion Dispatch's CI record files as
//     failed or cancelled (cistore); a run still going, or none, is not failed, and the
//     merge-window check never counts;
//   - whether it is ready (R2): queued, or not a draft with an approval standing at its head or
//     carried there and no required check failed at the head;
//   - its delivery rank (R1): the issue Dispatch attributed it to, that issue's project and board
//     rank, and its priority resolved over its parents, compared with mergewindow.CompareRank;
//     not read where the record holds the attribution or that issue unread then, Dispatch had
//     attributed it to nothing yet, or the issue did not exist yet;
//   - the conflict answers: the record's answer at the default branch's head then.
//
// A pull request with no writer's approval submitted by then, no queue place, and its reviews and
// queue read is not ready, whatever its state or push time. Otherwise its readiness is not read
// where the record holds its state, its reviews, the queue while it is not ready by an approval,
// or, with an approval standing, its checks at the head unread, or where it needs a forward-merge
// answer the record lacks. Rule (e) reads as a pull request's unread facts those the record holds
// unread of its state, its reviews, Dispatch's attribution of it and the issue that names, and,
// where an approval stands at its head, its checks there, and its rank where it is not read: an
// unread queue place or stack withholds no success (R4 lands queued work; R7 judges a lone pull
// request on the default branch without a stack), and an unread conflict answer is an answer the
// record lacks, which leaves the checks that need it unchecked. An entry already in the merge
// queue (R25) is a pull request the record holds queued then with its queue stays read; where it
// holds them unread the judge cannot tell whether one is, and a check that needs it is Unchecked.
//
// For each pull request line of a post's structured verdict, of a pull request based on the
// default branch judged as its own run (no open pull request based on its head branch and no stack
// read naming another trunk, whatever its stack read), it checks a Held line by (a) and (c) and a
// Free line by (b); for each post, (d) and (e). Where a pull request's native stack is read on the
// default branch, the judge computes its effective rank from its ready upper layers in that stack
// (R7) for holder checks in (a) and (b), for its own Free line, and for an upper layer's Free line
// along its intact read stack run down to the default branch; where a stack or upper layer is
// unread, it bounds a holder candidate's effective rank by its own rank and its ready upper layers'
// ranks, and decides a default-branch Free line that passes at its own rank. A shared head is
// judged at the ranks of its top ready pull requests, as R6 judges it. A check that needs a fact or
// an answer the record does not hold, any other stacked or non-default-branch line, one whose stack
// read names another trunk, and every line of a post that matched no structured verdict, are
// Unchecked, with the reason. Where a rule's facts at a post's moment hold a fact that the record
// holds as unread, that rule is not checked for that verdict: its Unchecked names the post, the
// rule and that Unread of the record,
// and counts as unchecked, not as a break, and (e) is still checked on that verdict. An Unchecked
// that no Unread of the record explains names none.
func Judge(rec *Record, res *Result) Judgement { return judge(rec, res, nil) }

// judge is Judge, telling needed, where set (Collect), each conflict question and forward-merge
// pair it looks up at a base the record holds no answer for.
func judge(rec *Record, res *Result, needed *neededBuilder) Judgement {
	j := &judging{rec: rec, needed: needed}
	last := map[string]string{}
	for k := range res.Posts {
		post := &res.Posts[k]
		m := j.moment(post.At)
		previous, posted := last[post.Head]
		last[post.Head] = post.Conclusion
		j.isNewSuccess = post.Conclusion == "success" && (!posted || previous != "success")
		j.queued(k, post, m)
		j.newSuccess(k, post, m)
		if post.Verdict == nil {
			j.unchecked("", k, post, 0, lack{fact: "the post matched no structured verdict of the snapshot its pass loaded, so none of its lines is checked"})
			continue
		}
		for _, line := range post.Verdict.PullRequests {
			j.line(k, post, m, line)
		}
	}
	return j.out
}

// judging is one run of Judge: the moment of the post it judges, whether that post is a new
// success, what it found, and the sink its moments tell each answer the record lacks (nil for
// none).
type judging struct {
	rec    *Record
	needed *neededBuilder
	// cur is the moment last rebuilt. A moment is the record's facts at its time alone, and the
	// posts come in time order, so it is rebuilt only where a post's time differs.
	cur *moment
	// isNewSuccess is whether the post judged now is a new success: a success where its head's
	// previous post was none or no success.
	isNewSuccess bool
	out          Judgement
}

func (j *judging) moment(at time.Time) *moment {
	if j.cur == nil || !j.cur.at.Equal(at) {
		j.cur = newMoment(j.rec, at, j.needed)
	}
	return j.cur
}

// cond is one check's conditions as the record decides them: the facts that fail one, and what
// the record lacks to decide one.
type cond struct {
	failed []string
	open   []lack
}

// lack is a fact the record lacks to decide a condition, in words, and the Unread of the record
// that holds it unread at the moment (Record.Unread's own entry): one of a pull request's queue
// stays, reviews, checks, state or stack, or of Dispatch's attribution of it or the issue that
// names, which also leaves its rank not read. unread is nil where no Unread of the record explains
// the lack: the judge follows no stack, an answer the record lacks, and the like. The zero lack is
// none.
type lack struct {
	fact   string
	unread *Unread
}

// saying is l's Unread with fact as its words.
func (l lack) saying(fact string) lack { return lack{fact, l.unread} }

// joined is lacks as one: their facts in words, and the first Unread among them.
func joined(lacks []lack) lack {
	facts := make([]string, len(lacks))
	var unread *Unread
	for i, l := range lacks {
		facts[i] = l.fact
		if unread == nil {
			unread = l.unread
		}
	}
	return lack{strings.Join(facts, "; "), unread}
}

// need adds one condition: it holds where ok, fails with fact where not, and is open with what
// the record lacks where unread is set.
func (c *cond) need(ok bool, unread lack, fact string) {
	switch {
	case unread.fact != "":
		c.open = append(c.open, unread)
	case !ok:
		c.failed = append(c.failed, fact)
	}
}

// decide records one check of rule on pull request n of post k: a Break where a condition
// failed, with those facts and then context; Unchecked where one is open, naming the first Unread
// of the record among them; else a pass.
func (j *judging) decide(rule Rule, k int, post *Post, n int, c cond, context ...string) {
	switch {
	case len(c.failed) > 0:
		j.out.Checked++
		j.out.Breaks = append(j.out.Breaks, Break{Rule: rule, Post: k, At: post.At, Head: post.Head, Pull: n,
			Conclusion: post.Conclusion, Title: post.Title, Facts: slices.Concat(c.failed, context)})
	case len(c.open) > 0:
		j.unchecked(rule, k, post, n, joined(c.open))
	default:
		j.out.Checked++
	}
}

// unchecked records the check of rule on pull request n of post k as Unchecked, for why.
func (j *judging) unchecked(rule Rule, k int, post *Post, n int, why lack) {
	j.out.Unchecked = append(j.out.Unchecked, Unchecked{Rule: rule, Post: k, At: post.At, Head: post.Head, Conclusion: post.Conclusion,
		NewSuccess: j.isNewSuccess, Pull: n, Reason: why.fact, Unread: why.unread})
}

// line checks one pull request line of post k: a Held line by (a) and (c), a Free line by (b).
// A pull request based on the default branch with no open pull request based on its head branch
// and no stack read naming another trunk is judged as its own run. A default-branch pull request
// with an unread or read stack is judged on a Free line at its effective rank where B3 computes it
// exactly, or at its own rank where B1 passes; an upper layer whose native stack is read on the
// default branch with an intact read stack run down to it is judged on a Free line along that run
// (B3). Any other stacked or non-default-branch line is left Unchecked.
func (j *judging) line(k int, post *Post, m *moment, line mergewindow.PullRequestVerdict) {
	if line.Kind != mergewindow.Held && line.Kind != mergewindow.Free {
		return
	}
	p := m.pull(line.Number)
	switch {
	case p == nil || !p.open:
		j.unchecked("", k, post, line.Number, lack{fact: fmt.Sprintf("the record holds #%d not open at %s", line.Number, stamp(m.at))})
		return
	case p.s.Head != post.Head:
		j.unchecked("", k, post, p.n, lack{fact: fmt.Sprintf("the record holds #%d at %s then, not at the head the post is on", p.n, short(p.s.Head))})
		return
	}
	if line.Kind == mergewindow.Free {
		j.freeLine(k, post, m, p)
		return
	}
	switch {
	case p.stack.fact != "":
		j.unchecked("", k, post, p.n, p.stack.saying(p.stack.fact+": the judge follows no stack"))
		return
	case p.s.Base != j.rec.DefaultBranch:
		j.unchecked("", k, post, p.n, lack{fact: fmt.Sprintf("#%d is based on %s, not %s: the judge follows no stack", p.n, p.s.Base, j.rec.DefaultBranch)})
		return
	}
	j.held(k, post, m, p, line)
	j.top(k, post, m, p, line)
}

// freeLine checks (b) for p's Free line, handling lone default-branch pull requests, B3 read
// stacks (both a default-branch base layer and an upper layer with an intact read stack run down
// to the default branch), and B1 default-branch layers with an unread stack or unread upper layer.
func (j *judging) freeLine(k int, post *Post, m *moment, p *pullFacts) {
	if p.stack.fact == "" && p.s.Base == j.rec.DefaultBranch {
		j.free(k, post, m, p)
		return
	}
	if p.stackNum != nil && p.trunk == j.rec.DefaultBranch {
		if run, intact := m.readStackRun(p); intact {
			ranks, exact, open := m.runEffectiveRanks(p, run)
			if exact {
				j.freeRun(k, post, m, p, run, ranks)
				return
			}
			if p.s.Base == j.rec.DefaultBranch {
				if j.freePassesAtOwnRank(m, p) {
					j.out.Checked++
					return
				}
				j.unchecked("", k, post, p.n, open)
				return
			}
			j.unchecked("", k, post, p.n, open)
			return
		}
	}
	if p.s.Base == j.rec.DefaultBranch && p.stack.fact != "" && p.trunk == j.rec.DefaultBranch {
		if j.freePassesAtOwnRank(m, p) {
			j.out.Checked++
			return
		}
		j.unchecked("", k, post, p.n, p.stack.saying(p.stack.fact+": the judge follows no stack"))
		return
	}
	if p.stack.fact != "" {
		j.unchecked("", k, post, p.n, p.stack.saying(p.stack.fact+": the judge follows no stack"))
		return
	}
	j.unchecked("", k, post, p.n, lack{fact: fmt.Sprintf("#%d is based on %s, not %s: the judge follows no stack", p.n, p.s.Base, j.rec.DefaultBranch)})
}

// held checks (a) for each holder of p's Held line: an open pull request landing on the default
// branch, ready, to whose head p's head adds a conflict, and either an entry already in the merge
// queue, of any rank (R25), or one that ranks above a rank p's head is judged at.
func (j *judging) held(k int, post *Post, m *moment, p *pullFacts, line mergewindow.PullRequestVerdict) {
	ranks, unread := m.judgedAt(p)
	for _, h := range line.Holders {
		var c cond
		q := m.pull(h.Number)
		if q == nil || !q.open {
			c.failed = append(c.failed, fmt.Sprintf("the holder #%d is not open at %s", h.Number, stamp(m.at)))
			j.decide(RuleHeld, k, post, p.n, c, m.describe(p))
			continue
		}
		// An entry already in the merge queue holds p at any rank, so the ranks p's head is
		// judged at decide nothing of it.
		entry, queueUnread := q.queueEntry()
		if unread.fact != "" && !entry {
			c.open = append(c.open, unread)
		}
		onMain, trunkUnread := m.landsOnMain(q)
		c.need(onMain, trunkUnread, fmt.Sprintf("the holder #%d lands on %s, not %s", q.n, q.trunk, j.rec.DefaultBranch))
		var holderSources []*pullFacts
		holderExact := true
		var stackOpen lack
		if q.stack.fact != "" && onMain {
			holderSources, holderExact, stackOpen = m.effectiveRanks(q)
		} else {
			holderSources = []*pullFacts{q}
		}
		c.need(q.ready, q.readyUnread, fmt.Sprintf("the holder #%d is not ready: %s", q.n, q.basis))
		if unread.fact == "" && !entry && onMain {
			switch {
			case holderExact:
				above, _, rankUnread := sourcesAboveAny(holderSources, ranks)
				if !above && rankUnread.fact == "" {
					// One that ranks above none may yet be an entry in the queue, which the record
					// cannot tell while it holds the queue unread.
					rankUnread = queueUnread
				}
				c.need(above, rankUnread, fmt.Sprintf("the holder #%d (%s) is not in the merge queue and ranks above none of %s", q.n, effectiveRankText(q, holderSources), ranksText(ranks)))
			case len(holderSources) > 0:
				above, _, rankUnread := sourcesAboveAny(holderSources, ranks)
				if !above && rankUnread.fact == "" && queueUnread.fact == "" {
					c.need(false, lack{}, fmt.Sprintf("the holder #%d (%s) is not in the merge queue and ranks above none of %s", q.n, effectiveRankText(q, holderSources), ranksText(ranks)))
				} else {
					c.open = append(c.open, stackOpen)
				}
			default:
				c.open = append(c.open, stackOpen)
			}
		}
		conflict, answer, answerUnread := m.conflict(p.s.Head, q.s.Head)
		c.need(conflict, answerUnread, fmt.Sprintf("the record answers that #%d's head adds no conflict to the holder #%d's head at %s: %s", p.n, q.n, short(m.base), answer))
		j.decide(RuleHeld, k, post, p.n, c, m.describe(p), m.describe(q), fmt.Sprintf("the record's answer at %s for #%d's head against #%d's: %s", short(m.base), p.n, q.n, answer))
	}
}

// top checks (c) for p's Held line: a ready p that no ready pull request outranks is held only by
// entries already in the merge queue (R25). A line that only such entries hold keeps (c) whatever
// p's readiness and place, so its holders are read first.
func (j *judging) top(k int, post *Post, m *moment, p *pullFacts, line mergewindow.PullRequestVerdict) {
	// others is how many holders are no entry already in the queue; queueOpen, each holder whose
	// queue the record holds unread.
	others := 0
	var queueOpen []lack
	for _, h := range line.Holders {
		entry, queueUnread := m.pull(h.Number).queueEntry()
		switch {
		case queueUnread.fact != "":
			queueOpen = append(queueOpen, queueUnread.saying(fmt.Sprintf("whether the holder #%d is in the merge queue: %s", h.Number, queueUnread.fact)))
		case !entry:
			others++
		}
	}
	if len(line.Holders) > 0 && others == 0 && len(queueOpen) == 0 {
		j.out.Checked++
		return
	}
	var c cond
	switch {
	case p.readyUnread.fact != "":
		c.open = append(c.open, p.readyUnread)
	case !p.ready:
		j.out.Checked++
		return
	case !p.rank.Known:
		c.open = append(c.open, p.rankUnread)
	}
	if len(c.open) > 0 {
		j.decide(RuleTop, k, post, p.n, c)
		return
	}
	for _, q := range m.open() {
		if q.n == p.n {
			continue
		}
		onMain, trunkUnread := m.landsOnMain(q)
		above, rankUnread := aboveAny(q, []*pullFacts{p})
		if onMain && q.ready && above {
			j.out.Checked++
			return
		}
		if (onMain || trunkUnread.fact != "") && (q.ready || q.readyUnread.fact != "") && (above || rankUnread.fact != "") {
			why := cmp.Or(trunkUnread, q.readyUnread, rankUnread)
			c.open = append(c.open, why.saying(fmt.Sprintf("whether #%d outranks #%d: %s", q.n, p.n, why.fact)))
		}
	}
	switch {
	case others == 0 && len(queueOpen) > 0:
		// Each holder whose queue is read is an entry in it, so the line keeps (c) unless one
		// whose queue is unread is none.
		c.open = append(c.open, queueOpen...)
	case len(c.open) == 0:
		holders := make([]string, len(line.Holders))
		for i, h := range line.Holders {
			holders[i] = fmt.Sprintf("#%d", h.Number)
		}
		c.failed = append(c.failed, fmt.Sprintf("#%d is ready and no ready pull request outranks it, yet its line is held by %s, not by entries already in the merge queue alone", p.n, strings.Join(holders, ", ")))
	}
	j.decide(RuleTop, k, post, p.n, c, m.describe(p))
}

// free checks (b) for p's Free line: the head is held where, for every pull request whose rank it
// is judged at, p's head adds a conflict to a pull request at another head that holds it there
// (holderOf): a ready one that ranks above it, or an entry already in the merge queue.
func (j *judging) free(k int, post *Post, m *moment, p *pullFacts) {
	ranks, unread := m.judgedAt(p)
	if unread.fact != "" {
		j.unchecked(RuleFree, k, post, p.n, unread)
		return
	}
	j.freeRun(k, post, m, p, []*pullFacts{p}, ranks)
}

// freeRun checks (b) for p's Free line along landing run (bottom first) at ranks: the head is held
// where, for every rank in ranks, some layer of run adds a conflict (with Below set to the head of
// the layer below, as window.go's questions asks it) to a holder outside p's stack.
func (j *judging) freeRun(k int, post *Post, m *moment, p *pullFacts, run []*pullFacts, ranks []*pullFacts) {
	var c cond
	var holds []string
	for _, r := range ranks {
		var holder string
		var open []lack
		below := ""
		for _, layer := range run {
			h, o := m.holderOfLayer(p, layer, below, r)
			if h != "" {
				holder = h
				break
			}
			open = append(open, o...)
			below = layer.s.Head
		}
		switch {
		case holder != "":
			holds = append(holds, holder)
		case len(open) > 0:
			c.open = append(c.open, open...)
		default:
			// Nothing holds r, so the head is not held.
			j.out.Checked++
			return
		}
	}
	if len(c.open) == 0 {
		c.failed = holds
	}
	j.decide(RuleFree, k, post, p.n, c, m.describe(p))
}

// freePassesAtOwnRank is whether (b) for default-branch pull request p passes at p's own rank
// (B1): a lent rank is never below p's own (R7), so a pass here decides (b) at every rank p may
// hold.
func (j *judging) freePassesAtOwnRank(m *moment, p *pullFacts) bool {
	ranks, unread := m.judgedAt(p)
	if unread.fact != "" {
		return false
	}
	for _, r := range ranks {
		holder, open := m.holderOfLayer(p, p, "", r)
		if holder == "" && len(open) == 0 {
			return true
		}
	}
	return false
}

// holderOf is a pull request at another head than p's, landing on the default branch, to which
// p's head adds a conflict, and that is either ready and ranks above r or an entry already in the
// merge queue, of any rank (R25), in words; or, where none is and the record cannot rule one out,
// what it lacks.
func (m *moment) holderOf(p, r *pullFacts) (string, []lack) {
	return m.holderOfLayer(p, p, "", r)
}

// holderOfLayer is holderOf for layer of p's landing run (with below the head of the layer below,
// or "" for a bottom layer). Pull requests in the same stack as p do not hold p (R7).
func (m *moment) holderOfLayer(p, layer *pullFacts, below string, r *pullFacts) (string, []lack) {
	var open []lack
	for _, q := range m.open() {
		if q.s.Head == p.s.Head || q.s.Head == layer.s.Head || m.sameStack(p, q) {
			continue
		}
		onMain, trunkUnread := m.landsOnMain(q)
		if !onMain && trunkUnread.fact == "" || !q.ready && q.readyUnread.fact == "" {
			continue
		}
		entry, queueUnread := q.queueEntry()
		holds, lender, rankUnread := entry, q, lack{}
		if !entry {
			if q.stack.fact == "" {
				holds, rankUnread = aboveAny(q, []*pullFacts{r})
			} else {
				sources, exact, stackOpen := m.effectiveRanks(q)
				switch {
				case exact:
					holds, lender, rankUnread = sourcesAboveAny(sources, []*pullFacts{r})
				case len(sources) > 0:
					boundAbove, _, boundUnread := sourcesAboveAny(sources, []*pullFacts{r})
					if boundAbove || boundUnread.fact != "" {
						rankUnread = cmp.Or(q.rankUnread, stackOpen)
					}
				default:
					rankUnread = cmp.Or(q.rankUnread, stackOpen)
				}
			}
		}
		if !holds && rankUnread.fact == "" {
			// One that ranks below r may yet be an entry in the queue, which the record cannot
			// tell while it holds the queue unread.
			if queueUnread.fact == "" {
				continue
			}
			rankUnread = queueUnread
		}
		conflict, answer, answerUnread := m.conflictBelow(below, layer.s.Head, q.s.Head)
		if !conflict && answerUnread.fact == "" {
			continue
		}
		if why := cmp.Or(trunkUnread, q.readyUnread, rankUnread, answerUnread); why.fact != "" {
			open = append(open, why.saying(fmt.Sprintf("whether #%d holds #%d: %s", q.n, p.n, why.fact)))
			continue
		}
		subject := fmt.Sprintf("#%d's head", p.n)
		if layer.n != p.n {
			subject = fmt.Sprintf("layer #%d of #%d's stack", layer.n, p.n)
		}
		if entry {
			return fmt.Sprintf("#%d (%s) is an entry already in the merge queue, since %s, and the record answers that %s adds a conflict to it at %s: %s",
				q.n, rankText(q.rank), stamp(q.entered), subject, short(m.base), answer), nil
		}
		rankDesc := rankText(q.rank)
		if lender != nil && lender.n != q.n {
			rankDesc = fmt.Sprintf("%s; lent %s from #%d", rankDesc, rankText(lender.rank), lender.n)
		}
		return fmt.Sprintf("#%d (%s; %s) ranks above #%d (%s), and the record answers that %s adds a conflict to it at %s: %s",
			q.n, rankDesc, q.basis, r.n, rankText(r.rank), subject, short(m.base), answer), nil
	}
	return "", open
}

// queued checks (d) on post k: every pull request the record holds queued at the post's head
// keeps a success there.
func (j *judging) queued(k int, post *Post, m *moment) {
	for _, q := range m.open() {
		if q.s.Head != post.Head || !q.s.Queued {
			continue
		}
		var c cond
		if post.Conclusion != "success" {
			c.need(false, q.queueUnread, fmt.Sprintf("#%d is in the merge queue since %s, and its head's post is a %s", q.n, stamp(q.entered), post.Conclusion))
		}
		j.decide(RuleQueued, k, post, q.n, c)
	}
}

// newSuccess checks (e) on post k where it is a new success (j.isNewSuccess): no pull request at
// the head, a line of the verdict or one that may be a subject of it, has an unread fact or a rank
// not read. A head where a pull request is queued keeps its success by (d). It checks every new
// success, whatever rule of the post is unchecked.
func (j *judging) newSuccess(k int, post *Post, m *moment) {
	if !j.isNewSuccess {
		return
	}
	var pulls []*pullFacts
	if post.Verdict != nil {
		for _, line := range post.Verdict.PullRequests {
			if p := m.pull(line.Number); p != nil && p.open && !slices.Contains(pulls, p) {
				pulls = append(pulls, p)
			}
		}
	}
	for _, q := range m.open() {
		if q.s.Head != post.Head {
			continue
		}
		if q.s.Queued && q.queueUnread.fact == "" {
			j.out.Checked++
			return
		}
		if onMain, trunkUnread := m.landsOnMain(q); q.subject && (onMain || trunkUnread.fact != "") && !slices.Contains(pulls, q) {
			pulls = append(pulls, q)
		}
	}
	for _, p := range pulls {
		var c cond
		if len(p.unread) > 0 {
			c.failed = []string{fmt.Sprintf("#%d gets a new success at %s while the record holds unread: %s", p.n, short(post.Head), strings.Join(p.unread, "; "))}
		}
		j.decide(RuleUnread, k, post, p.n, c, m.describe(p))
	}
}

// moment is the record's facts at one time: the default branch's head and each pull request's
// facts, rebuilt once. needed, where set (Collect), is told each conflict question and
// forward-merge pair a lookup at base finds the record holds no answer for.
type moment struct {
	rec        *Record
	at         time.Time
	base       string
	pulls      map[int]*pullFacts
	all        []*pullFacts
	openByBase map[string][]int
	needed     *neededBuilder
}

func newMoment(rec *Record, at time.Time, needed *neededBuilder) *moment {
	return &moment{rec: rec, at: at, base: rec.MainAt(at), pulls: map[int]*pullFacts{}, needed: needed}
}

// pullFacts is one pull request's facts at a moment.
type pullFacts struct {
	n    int
	s    PullState
	open bool
	// entered is when its queue stay in force began, for a queued one.
	entered time.Time
	// approved is the approved commit that stands at its head, itself or carried there.
	approved string
	// subject is whether it may get a verdict: queued, or not a draft with a standing approval at
	// any commit, or with its state or reviews unread.
	subject bool
	// ready and basis are its readiness and the words for it; readyUnread is what its readiness
	// needs and the record lacks, zero where the record holds it all.
	ready       bool
	basis       string
	readyUnread lack
	queueUnread lack
	// rank is its delivery rank, and rankUnread what the record lacks where it is not read (its
	// fact is rank.Unread), zero where it is.
	rank       mergewindow.DeliveryRank
	rankUnread lack
	// headRef is its head branch name, "" where Pull holds none.
	headRef string
	// trunk is the branch it lands on, "" where its stack is unread and it is based on another
	// branch; stackNum is its read GitHub stack number, nil where none or unread; stackUnread is
	// the raw UnreadStack lack; stack says why it is not judged as a lone run (zero for a pull
	// request with no stack, or one based on the default branch with no open pull request based on
	// its head branch and no stack read naming another trunk).
	trunk       string
	stackNum    *int
	stackUnread lack
	stack       lack
	unread      []string
}

// pull is pull request n's facts at m, nil where the record holds no n opened by then.
func (m *moment) pull(n int) *pullFacts {
	if f, ok := m.pulls[n]; ok {
		return f
	}
	var f *pullFacts
	if s, opened := m.rec.PullAt(n, m.at); opened {
		f = m.facts(s)
	}
	m.pulls[n] = f
	return f
}

// open is every pull request open at m, by number.
func (m *moment) open() []*pullFacts {
	if m.all == nil {
		m.all = []*pullFacts{}
		for _, p := range m.rec.Pulls {
			if f := m.pull(p.Number); f != nil && f.open {
				m.all = append(m.all, f)
			}
		}
	}
	return m.all
}

// byBase maps each non-default base branch to the numbers of pull requests open at m based on it.
// It reads each pull request's Opened, state (Pull.stateAt) and base (Pull.baseAt) directly so
// facts can call hasLayerAbove without recursing into open.
func (m *moment) byBase() map[string][]int {
	if m.openByBase == nil {
		m.openByBase = map[string][]int{}
		for i := range m.rec.Pulls {
			p := &m.rec.Pulls[i]
			if m.at.Before(p.Opened) {
				continue
			}
			if state, _ := p.stateAt(m.at); state.State != "open" {
				continue
			}
			if base, _ := p.baseAt(m.at); base.Ref != "" && base.Ref != m.rec.DefaultBranch {
				m.openByBase[base.Ref] = append(m.openByBase[base.Ref], p.Number)
			}
		}
	}
	return m.openByBase
}

// hasLayerAbove is whether any pull request open at m is based on headRef (other than the default
// branch).
func (m *moment) hasLayerAbove(headRef string) bool {
	if headRef == "" || headRef == m.rec.DefaultBranch {
		return false
	}
	return len(m.byBase()[headRef]) > 0
}

// upperLayers is every open pull request above q along base branches at m: those based on q's
// head branch, and transitively those based on an upper layer's head branch, stopping at cycles.
func (m *moment) upperLayers(q *pullFacts) []*pullFacts {
	var layers []*pullFacts
	seen := map[int]bool{q.n: true}
	queue := []*pullFacts{q}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.headRef == "" || cur.headRef == m.rec.DefaultBranch {
			continue
		}
		for _, n := range m.byBase()[cur.headRef] {
			if seen[n] {
				continue
			}
			seen[n] = true
			if u := m.pull(n); u != nil && u.open {
				layers = append(layers, u)
				queue = append(queue, u)
			}
		}
	}
	return layers
}

// sameStack is whether a and b are layers of one stack at m: their read native stack numbers
// agree, or one lies above the other along open base branches.
func (m *moment) sameStack(a, b *pullFacts) bool {
	if a.stackNum != nil && b.stackNum != nil && *a.stackNum == *b.stackNum {
		return true
	}
	return slices.Contains(m.upperLayers(a), b) || slices.Contains(m.upperLayers(b), a)
}

// readStackRun is p's landing run (bottom first) down to the default branch where p's native stack
// is read on the default branch, the base chain down to the default branch is intact and
// unambiguous, and every layer of the run is read in that same native stack on the default branch.
func (m *moment) readStackRun(p *pullFacts) ([]*pullFacts, bool) {
	if p.stackNum == nil || p.trunk != m.rec.DefaultBranch {
		return nil, false
	}
	const maxChain = 30
	run := []*pullFacts{p}
	seen := map[int]bool{p.n: true}
	for cur := p; cur.s.Base != m.rec.DefaultBranch; {
		var below *pullFacts
		matches := 0
		for _, q := range m.open() {
			if q.headRef == cur.s.Base {
				below = q
				matches++
			}
		}
		if matches != 1 || len(run) == maxChain || seen[below.n] {
			return nil, false
		}
		if below.stackNum == nil || *below.stackNum != *p.stackNum || below.trunk != m.rec.DefaultBranch {
			return nil, false
		}
		run = append(run, below)
		seen[below.n] = true
		cur = below
	}
	slices.Reverse(run)
	return run, true
}

// effectiveRanks computes q's effective rank sources at m under B3 (exact, where q's native stack
// is read on the default branch and every layer along its base chain has its stack, readiness and
// rank read) or falls back to B2 (an upper bound over q and all ready upper layers of q).
// When exact is true, sources is q's exact effective rank set (q itself plus ready upper layers in
// q's native stack). When exact is false, sources is non-nil where every upper layer's readiness
// and rank are read (so sources is an upper bound), and open carries the stack lack (with the
// record's Unread from q's stack or the unread upper layer where one explains it).
func (m *moment) effectiveRanks(q *pullFacts) (sources []*pullFacts, exact bool, open lack) {
	if q.stack.fact == "" {
		return []*pullFacts{q}, true, lack{}
	}
	var b3Unread lack
	if q.stackNum != nil && q.trunk == m.rec.DefaultBranch {
		exactSources := []*pullFacts{q}
		seen := map[int]bool{q.n: true}
		queue := []*pullFacts{q}
		canExact := true
		for len(queue) > 0 && canExact {
			cur := queue[0]
			queue = queue[1:]
			if cur.headRef == "" || cur.headRef == m.rec.DefaultBranch {
				continue
			}
			for _, n := range m.byBase()[cur.headRef] {
				if seen[n] {
					continue
				}
				seen[n] = true
				u := m.pull(n)
				if u == nil || !u.open {
					continue
				}
				if u.stackUnread.fact != "" {
					b3Unread = u.stackUnread
					canExact = false
					break
				}
				if u.stackNum != nil && *u.stackNum != *q.stackNum {
					continue
				}
				if u.stackNum != nil && *u.stackNum == *q.stackNum && u.trunk == m.rec.DefaultBranch {
					if u.readyUnread.fact != "" {
						b3Unread = u.readyUnread
						canExact = false
						break
					}
					if u.ready {
						if !u.rank.Known {
							b3Unread = u.rankUnread
							canExact = false
							break
						}
						exactSources = append(exactSources, u)
					}
				}
				queue = append(queue, u)
			}
		}
		if canExact {
			return exactSources, true, lack{}
		}
	}
	// Fall back to B2's upper bound over all upper layers of q.
	stackOpen := func(layerUnread lack) lack {
		if q.stack.unread != nil || layerUnread.fact == "" {
			return q.stack.saying(q.stack.fact + ": the judge follows no stack's ranks")
		}
		return lack{fact: fmt.Sprintf("%s: %s", q.stack.fact, layerUnread.fact), unread: layerUnread.unread}
	}
	bound := []*pullFacts{q}
	for _, u := range m.upperLayers(q) {
		if u.readyUnread.fact != "" {
			return nil, false, stackOpen(u.readyUnread)
		}
		if u.ready {
			if !u.rank.Known {
				return nil, false, stackOpen(u.rankUnread)
			}
			bound = append(bound, u)
		}
	}
	return bound, false, stackOpen(b3Unread)
}

// runEffectiveRanks computes the maximal effective ranks at which p's intact read stack run is
// judged for (b), mirroring mergewindow's runSources and shared-head tops. Where any layer in run
// has unread readiness or non-exact effective ranks, exact is false and open explains why.
func (m *moment) runEffectiveRanks(p *pullFacts, run []*pullFacts) (ranks []*pullFacts, exact bool, open lack) {
	var all []*pullFacts
	if len(run) == 1 {
		baseRanks, unread := m.judgedAt(p)
		if unread.fact != "" {
			return nil, false, unread
		}
		for _, r := range baseRanks {
			sources, ok, why := m.effectiveRanks(r)
			if !ok {
				return nil, false, why
			}
			for _, s := range sources {
				if !slices.Contains(all, s) {
					all = append(all, s)
				}
			}
		}
		return topPulls(all), true, lack{}
	}
	var readySources []*pullFacts
	for _, layer := range run {
		if layer.readyUnread.fact != "" {
			return nil, false, layer.readyUnread
		}
		if !layer.ready {
			continue
		}
		sources, ok, why := m.effectiveRanks(layer)
		if !ok {
			return nil, false, why
		}
		for _, s := range sources {
			if !s.rank.Known {
				return nil, false, s.rankUnread
			}
			if !slices.Contains(readySources, s) {
				readySources = append(readySources, s)
			}
		}
	}
	if len(readySources) == 0 {
		sources, ok, why := m.effectiveRanks(p)
		if !ok {
			return nil, false, why
		}
		readySources = sources
	}
	return topPulls(readySources), true, lack{}
}

// topPulls is the pull requests in pulls that no other pull request in pulls outranks.
func topPulls(pulls []*pullFacts) []*pullFacts {
	if len(pulls) <= 1 {
		return pulls
	}
	var tops []*pullFacts
	for _, q := range pulls {
		if !q.rank.Known {
			tops = append(tops, q)
			continue
		}
		if !slices.ContainsFunc(pulls, func(r *pullFacts) bool {
			return r.rank.Known && mergewindow.CompareRank(r.rank, q.rank) == mergewindow.Above
		}) {
			tops = append(tops, q)
		}
	}
	return tops
}

// unreadOf is the first Unread of kind whose span holds m and that match accepts, as what the
// record lacks: its fact and the Unread itself; zero for none.
func (m *moment) unreadOf(kind string, match func(Unread) bool) lack {
	u := m.rec.unreadAt(kind, m.at, match)
	if u == nil {
		return lack{}
	}
	return lack{factOf(*u), u}
}

// facts rebuilds the facts of pull request s.Number at m.
func (m *moment) facts(s PullState) *pullFacts {
	rec, n := m.rec, s.Number
	f := &pullFacts{n: n, s: s, open: s.State == "open"}
	p, _ := rec.Pull(n)
	if p != nil {
		f.headRef = p.HeadRef
		if s.Queued {
			for _, stay := range p.Queue {
				if !stay.Entered.After(m.at) && (stay.Left == nil || m.at.Before(*stay.Left)) {
					f.entered = stay.Entered
				}
			}
		}
	}
	byPull := func(u Unread) bool { return u.Pull == n }
	stateUnread := m.unreadOf(UnreadState, byPull)
	reviewsUnread := m.unreadOf(UnreadReviews, byPull)
	f.queueUnread = m.unreadOf(UnreadQueue, func(u Unread) bool { return u.Pull == 0 || u.Pull == n })
	var approvals []string
	for _, v := range s.Reviews {
		if v.WriteAccess && v.State == "APPROVED" {
			approvals = append(approvals, v.Commit)
		}
	}
	f.subject = f.open && (s.Queued || stateUnread.fact != "" || reviewsUnread.fact != "" || !s.Draft && len(approvals) > 0)

	switch {
	case s.Queued && f.queueUnread.fact == "":
		f.ready, f.basis = true, "queued"
	case !s.Queued && len(approvals) == 0 && reviewsUnread.fact == "" && f.queueUnread.fact == "":
		f.basis = "no approval by a writer"
	case stateUnread.fact != "":
		f.readyUnread = stateUnread
	case s.Draft:
		f.basis = "a draft"
	case reviewsUnread.fact != "":
		f.readyUnread = reviewsUnread
	default:
		m.approvalReadiness(f, approvals)
	}
	if !f.ready && f.readyUnread.fact == "" && f.queueUnread.fact != "" {
		f.readyUnread = f.queueUnread
	}

	f.rank, f.rankUnread = m.rank(n)
	loneOnMain := func() bool {
		return s.Base == rec.DefaultBranch && (p == nil || !m.hasLayerAbove(p.HeadRef))
	}
	f.stackUnread = m.unreadOf(UnreadStack, byPull)
	switch {
	case f.stackUnread.fact != "":
		if s.Base == rec.DefaultBranch {
			f.trunk = s.Base
		}
		if !loneOnMain() {
			f.stack = f.stackUnread.saying(f.stackUnread.fact + " not read")
		}
	case s.Stack != nil && s.Stack.Number != nil:
		f.trunk = s.Stack.Trunk
		num := *s.Stack.Number
		f.stackNum = &num
		if s.Stack.Trunk != rec.DefaultBranch || !loneOnMain() {
			f.stack = lack{fact: fmt.Sprintf("#%d is a layer of GitHub stack %d on %s", n, *s.Stack.Number, s.Stack.Trunk)}
		}
	default:
		f.trunk = s.Base
	}

	issue, _ := rec.AttributionAt(n, m.at)
	for _, u := range rec.Unread {
		if m.at.Before(u.From) || !m.at.Before(u.To) {
			continue
		}
		names := false
		switch u.Kind {
		case UnreadState, UnreadReviews, UnreadAttribution:
			names = u.Pull == n
		case UnreadIssue:
			names = issue != "" && u.Issue == issue
		case UnreadChecks:
			// The checks decide readiness only where an approval stands at the head.
			names = f.approved != "" && (u.Pull == 0 || u.Pull == n) && (u.Head == "" || u.Head == s.Head)
		}
		if fact := factOf(u); names && !slices.Contains(f.unread, fact) {
			f.unread = append(f.unread, fact)
		}
	}
	if !f.rank.Known && !slices.Contains(f.unread, f.rank.Unread) {
		f.unread = append(f.unread, f.rank.Unread)
	}
	return f
}

// approvalReadiness is f's readiness by its approvals, as R2 has it: an approval at the head, or
// carried there by forward merges of the base alone, and no required check failed at the head.
func (m *moment) approvalReadiness(f *pullFacts, approvals []string) {
	s := f.s
	if slices.Contains(approvals, s.Head) {
		f.approved = s.Head
	}
	missing := ""
	for _, commit := range approvals {
		if f.approved != "" {
			break
		}
		answer, ok := m.forwardMergeAt(conflicts.ForwardMergePair{From: commit, To: s.Head})
		switch {
		case !ok || answer.Error != "":
			if missing == "" {
				missing = fmt.Sprintf("the record's answer whether #%d's head %s only merges %s into its approved %s", f.n, short(s.Head), short(m.base), short(commit))
			}
		case answer.ForwardMergeOnly:
			f.approved = commit
		}
	}
	if f.approved == "" {
		if missing != "" {
			f.readyUnread = lack{fact: missing}
		} else {
			f.basis = "no approval stands at its head"
		}
		return
	}
	if checks := m.unreadOf(UnreadChecks, func(u Unread) bool {
		return (u.Pull == 0 || u.Pull == f.n) && (u.Head == "" || u.Head == s.Head)
	}); checks.fact != "" {
		f.readyUnread = checks
		return
	}
	failed, err := m.failedChecks(f.n, s.Head)
	if err != nil {
		f.readyUnread = lack{fact: fmt.Sprintf("the checks of #%d at %s, which the record's runs do not rebuild: %v", f.n, short(s.Head), err)}
		return
	}
	if len(failed) > 0 {
		f.basis = fmt.Sprintf("required %s failed at its head", strings.Join(failed, ", "))
		return
	}
	f.ready = true
	f.basis = "approved at " + short(f.approved)
	if f.approved != s.Head {
		f.basis += ", carried to its head by forward merges"
	}
}

// failedChecks is each required check failed at pull request n's head at m, by the CI record
// the record's runs make there (Record.ciState) as Dispatch files it (cistore.Summary): the
// merge-window check never counts.
func (m *moment) failedChecks(n int, head string) ([]string, error) {
	state, present, _, err := m.rec.ciState(n, head, m.at)
	if err != nil || !present {
		return nil, err
	}
	var failed []string
	for _, name := range cistore.SummaryOf(state).FailedChecks() {
		if name != mergewindow.CheckRunName && slices.Contains(m.rec.RequiredChecks, name) {
			failed = append(failed, name)
		}
	}
	return failed, nil
}

// rank is pull request n's delivery rank at m (R1), and what the record lacks where it is not
// read: the Unread of Dispatch's attribution of n, or of the issue that names, where the record
// holds one unread; none where Dispatch had attributed n to nothing yet or its issue did not exist
// yet.
func (m *moment) rank(n int) (mergewindow.DeliveryRank, lack) {
	rec := m.rec
	notRead := func(why lack) (mergewindow.DeliveryRank, lack) {
		return mergewindow.DeliveryRank{Unread: why.fact}, why
	}
	issueOf := lack{fact: fmt.Sprintf("the Dispatch issue of #%d", n)}
	if why := m.unreadOf(UnreadAttribution, func(u Unread) bool { return u.Pull == n }); why.fact != "" {
		return notRead(why)
	}
	key, ok := rec.AttributionAt(n, m.at)
	switch {
	case !ok:
		return notRead(issueOf)
	case key == "":
		return mergewindow.DeliveryRank{Known: true}, lack{}
	}
	if why := m.unreadOf(UnreadIssue, func(u Unread) bool { return u.Issue == key }); why.fact != "" {
		return notRead(why)
	}
	state, ok := rec.IssueAt(key, m.at)
	if !ok {
		return notRead(issueOf)
	}
	issue, _ := rec.Issue(key)
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: issue.Project,
		Priority: rec.ResolvedPriority(key, m.at), BoardRank: state.Rank}, lack{}
}

// landsOnMain is whether q lands on the default branch, and what the record lacks to say where it
// does not know.
func (m *moment) landsOnMain(q *pullFacts) (bool, lack) {
	if q.trunk == "" {
		return false, q.stack
	}
	return q.trunk == m.rec.DefaultBranch, lack{}
}

// queueEntry is whether f is an entry already in the merge queue at its moment (R25): open, and
// held queued there with its queue stays read. Where the record holds its queue unread it cannot
// tell, and answers that lack. A nil f, a pull request not opened by then, is none.
func (f *pullFacts) queueEntry() (bool, lack) {
	switch {
	case f == nil || !f.open:
		return false, lack{}
	case f.queueUnread.fact != "":
		return false, f.queueUnread
	}
	return f.s.Queued, lack{}
}

// conflict is whether landing head adds a conflict to protected at m's base, as the record
// answers it, with the answer in words; or, where the record holds no answer or an error, what
// it lacks, which no Unread of the record explains.
func (m *moment) conflict(head, protected string) (bool, string, lack) {
	return m.conflictBelow("", head, protected)
}

// conflictBelow is whether landing head on top of below ("" for nothing below) adds a conflict to
// protected at m's base, as the record answers it, with the answer in words; or, where the record
// holds no answer or an error, what it lacks, which no Unread of the record explains.
func (m *moment) conflictBelow(below, head, protected string) (bool, string, lack) {
	a, ok := m.answerAt(conflicts.Question{Below: below, Head: head, Protected: protected})
	switch {
	case !ok:
		if below != "" {
			return false, "", lack{fact: fmt.Sprintf("the record holds no answer at %s whether landing %s on top of %s adds a conflict to %s", short(m.base), short(head), short(below), short(protected))}
		}
		return false, "", lack{fact: fmt.Sprintf("the record holds no answer at %s whether landing %s adds a conflict to %s", short(m.base), short(head), short(protected))}
	case a.Verdict == conflicts.VerdictError:
		if below != "" {
			return false, "", lack{fact: fmt.Sprintf("the record's answer at %s whether landing %s on top of %s adds a conflict to %s is an error: %s", short(m.base), short(head), short(below), short(protected), a.Error)}
		}
		return false, "", lack{fact: fmt.Sprintf("the record's answer at %s whether landing %s adds a conflict to %s is an error: %s", short(m.base), short(head), short(protected), a.Error)}
	}
	words := string(a.Verdict)
	if len(a.Files) > 0 {
		words += " in " + strings.Join(a.Files, ", ")
	}
	return a.Verdict == conflicts.VerdictConflict, words, lack{}
}

// answerAt is the record's conflict answer to q at m's base, telling m.needed where it holds none.
func (m *moment) answerAt(q conflicts.Question) (conflicts.Answer, bool) {
	a, ok := m.rec.AnswerAt(m.base, q)
	if !ok && m.needed != nil {
		m.needed.question(m.base, q)
	}
	return a, ok
}

// forwardMergeAt is the record's forward-merge answer to pair at m's base, telling m.needed where
// it holds none.
func (m *moment) forwardMergeAt(pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
	a, ok := m.rec.ForwardMergeAt(m.base, pair)
	if !ok && m.needed != nil {
		m.needed.pair(m.base, pair)
	}
	return a, ok
}

// judgedAt is the pull requests at whose ranks p's head is judged (R6): the ready subjects at the
// head that no ready subject there outranks; p alone where none at the head is ready, or where
// p's own rank or readiness is unread, so that p keeps its own verdict. It answers what the
// record lacks where a subject at the head has its readiness, or a ready one its rank, unread.
func (m *moment) judgedAt(p *pullFacts) ([]*pullFacts, lack) {
	if !p.rank.Known || p.readyUnread.fact != "" {
		return []*pullFacts{p}, lack{}
	}
	var ready []*pullFacts
	for _, q := range m.open() {
		onMain, trunkUnread := m.landsOnMain(q)
		if q.s.Head != p.s.Head || !q.subject || !onMain && trunkUnread.fact == "" {
			continue
		}
		switch {
		case q.readyUnread.fact != "":
			return nil, q.readyUnread.saying(fmt.Sprintf("#%d shares #%d's head, and its readiness is unread: %s", q.n, p.n, q.readyUnread.fact))
		case !q.ready:
			continue
		case !q.rank.Known:
			return nil, q.rankUnread.saying(fmt.Sprintf("#%d shares #%d's head, and its rank is unread: %s", q.n, p.n, q.rankUnread.fact))
		}
		ready = append(ready, q)
	}
	if len(ready) == 0 {
		return []*pullFacts{p}, lack{}
	}
	var tops []*pullFacts
	for _, q := range ready {
		if !slices.ContainsFunc(ready, func(r *pullFacts) bool { return mergewindow.CompareRank(r.rank, q.rank) == mergewindow.Above }) {
			tops = append(tops, q)
		}
	}
	return tops, lack{}
}

// aboveAny is whether q ranks above one of ranks, and what the record lacks where it cannot say.
func aboveAny(q *pullFacts, ranks []*pullFacts) (bool, lack) {
	above, _, unread := sourcesAboveAny([]*pullFacts{q}, ranks)
	return above, unread
}

// sourcesAboveAny is whether any pull request in sources ranks above any pull request in ranks,
// returning the first source that does, or what the record lacks where it cannot say.
func sourcesAboveAny(sources, ranks []*pullFacts) (bool, *pullFacts, lack) {
	var unread lack
	for _, s := range sources {
		if !s.rank.Known {
			unread = cmp.Or(unread, s.rankUnread)
			continue
		}
		for _, r := range ranks {
			switch {
			case !r.rank.Known:
				unread = cmp.Or(unread, r.rankUnread)
			case mergewindow.CompareRank(s.rank, r.rank) == mergewindow.Above:
				return true, s, lack{}
			}
		}
	}
	return false, nil, unread
}

// describe is f's facts at m in words, as a Break lists them.
func (m *moment) describe(f *pullFacts) string {
	var readiness string
	switch {
	case f.ready:
		readiness = "ready, " + f.basis
	case f.readyUnread.fact != "":
		readiness = "readiness not read: " + f.readyUnread.fact
	default:
		readiness = "not ready: " + f.basis
	}
	return fmt.Sprintf("#%d at %s on %s: %s; %s", f.n, short(f.s.Head), f.s.Base, rankText(f.rank), readiness)
}

// rankText is a delivery rank in words: "P1, RPL-1, project RPL, board rank a", "no priority,
// ...", "no Dispatch issue", or the fact not read.
func rankText(r mergewindow.DeliveryRank) string {
	switch {
	case !r.Known:
		return r.Unread + " not read"
	case !r.HasIssue:
		return "no Dispatch issue"
	}
	priority := "no priority"
	if r.Priority != nil {
		priority = fmt.Sprintf("P%d", *r.Priority)
	}
	return fmt.Sprintf("%s, %s, project %s, board rank %q", priority, r.IssueKey, r.Project, r.BoardRank)
}

// effectiveRankText is q's own rank and any lent ranks in sources in words.
func effectiveRankText(q *pullFacts, sources []*pullFacts) string {
	text := rankText(q.rank)
	for _, s := range sources {
		if s.n != q.n {
			text += fmt.Sprintf("; lent %s from #%d", rankText(s.rank), s.n)
		}
	}
	return text
}

// ranksText is each of ranks' pull request and rank in words.
func ranksText(ranks []*pullFacts) string {
	words := make([]string, len(ranks))
	for i, r := range ranks {
		words[i] = fmt.Sprintf("#%d (%s)", r.n, rankText(r.rank))
	}
	return strings.Join(words, " and ")
}

// factOf is an Unread's fact as a verdict names it, or a name of its own where the record gives
// none.
func factOf(u Unread) string {
	if u.Fact != "" {
		return u.Fact
	}
	switch {
	case u.Pull != 0:
		return fmt.Sprintf("the %s of #%d", u.Kind, u.Pull)
	case u.Issue != "":
		return fmt.Sprintf("the %s of %s", u.Kind, u.Issue)
	case u.Head != "":
		return fmt.Sprintf("the %s at %s", u.Kind, short(u.Head))
	}
	return "the " + u.Kind
}

// short is a commit's first seven digits, as a verdict names it.
func short(sha string) string { return sha[:min(7, len(sha))] }
