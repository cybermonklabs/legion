package main

import (
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyDefaultBranch = "main"
	historyAuthor        = "loadgen-results-history"
	historyWindowMerges  = 4
	historyFollowUps     = 3
	historyOffBranch     = historyFollowUps - 1
)

var historyEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

var historyCheckIDs = historyChecks{CI: "loadgen-ci", CIRun: "check-1", BeforeMerge: "loadgen-before", AfterMerge: "loadgen-after"}

const (
	historyCompareClass     = "GET /repos/{owner}/{repo}/compare/{basehead}"
	historyCommitPullsClass = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	historyPullClass        = "GET /repos/{owner}/{repo}/pulls/{number}"
	historyCheckRunsClass   = "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"
)

const (
	historyAtBeforeMerge = 0.04
	historyAtRefused     = 0.08
	historyAtMerge       = 0.12
	historyMergeEvery    = 0.05
	historyAfterMerge    = 0.02
	historyAtMainPush    = 0.40
	historyAtBasePushes  = 0.44
	historyBasePushSpan  = 0.08
	historyAtForced      = 0.58
	historyAtLateFirst   = 0.75
	historyAtLateSecond  = 0.80
)

const (
	historyRefusedRule = "refused-write"
	historyForcedRule  = "forced-push"
)

func historyPlanSHA(repo, what string) string {
	sum := sha1.Sum([]byte("loadgen-results-history\x00" + repo + "\x00" + what))
	return hex.EncodeToString(sum[:])
}

func historyHash(seed uint64, parts ...string) uint64 {
	sum := sha256.Sum256([]byte(strconv.FormatUint(seed, 10) + "\x00" + strings.Join(parts, "\x00")))
	return binary.BigEndian.Uint64(sum[:8])
}

func historyKeyOf(h prHead) string {
	if h.IssueKey != "" {
		return h.IssueKey
	}
	return h.Repo + "#" + strconv.Itoa(h.Number)
}

func historyClassOf(key string, seed uint64) string {
	switch historyHash(seed, "class", key) % 20 {
	case 0:
		return historyClassLeftOut
	case 1, 2:
		return historyClassFill
	}
	return historyClassFed
}

func historyBaseOf(h prHead) string {
	return cmp.Or(h.BaseRef, historyDefaultBranch)
}

func historyTitleOf(h prHead, key string) string {
	return cmp.Or(h.Title, key+": change")
}

func historyHeadRefOf(h prHead) string {
	return cmp.Or(h.HeadRef, "loadgen-"+strconv.Itoa(h.Number))
}

func historyVerificationOf(checks historyChecks, ci bool) string {
	var b strings.Builder
	b.WriteString("# Verification\n\n")
	if ci {
		fmt.Fprintf(&b, ":::check{#%s when=\"before_merge\" ci_check=%q negative_control=\"Break the check and watch its run fail.\"}\nThe head's check run %s passes.\n:::\n\n", checks.CI, checks.CIRun, checks.CIRun)
	}
	fmt.Fprintf(&b, ":::check{#%s when=\"before_merge\" negative_control=\"Revert the change and watch the check fail.\"}\nThe change holds at the pull request's head.\n:::\n\n", checks.BeforeMerge)
	fmt.Fprintf(&b, ":::check{#%s when=\"after_merge\"}\nThe change holds on the default branch once it merged.\n:::\n", checks.AfterMerge)
	return b.String()
}

type historyRepoPlan struct {
	repo       string
	history    githubfake.RepositoryHistory
	has        map[string]bool
	headSHAs   map[string]bool
	pullIndex  map[int]int
	t0         map[string]string
	t0At       time.Time
	mergeOrder map[int]int
	mergedOf   map[int]string
	beforeOf   map[int]string
	heads      []int
}

func (r *historyRepoPlan) add(sha string, at time.Time, message string, parents ...string) bool {
	if r.has[sha] {
		return false
	}
	r.has[sha] = true
	if parents == nil {
		parents = []string{}
	}
	r.history.Commits = append(r.history.Commits, githubfake.Commit{SHA: sha, Parents: parents, Message: message, At: at.UTC()})
	return true
}

func (r *historyRepoPlan) pullCommits(h prHead, key, title, tip string, at time.Time) []string {
	if r.has[h.SHA] {
		return []string{h.SHA}
	}
	first := historyPlanSHA(r.repo, "pull "+strconv.Itoa(h.Number)+" part 1")
	r.add(first, at.Add(-2*time.Minute), fmt.Sprintf("%s: %s (part 1)", key, title), tip)
	r.add(h.SHA, at.Add(-time.Minute), fmt.Sprintf("%s: %s (part 2)", key, title), first)
	return []string{first, h.SHA}
}

func (r *historyRepoPlan) freeSHA(candidates ...string) string {
	for _, sha := range candidates {
		if sha != "" && !r.has[sha] && !r.headSHAs[sha] {
			return sha
		}
	}
	return ""
}

func (r *historyRepoPlan) pull(number int) *githubfake.Pull {
	i, ok := r.pullIndex[number]
	if !ok {
		return nil
	}
	return &r.history.Pulls[i]
}

func historyMergeMessage(repo string, h prHead, title string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return fmt.Sprintf("Merge pull request #%d from %s/%s\n\n%s", h.Number, owner, historyHeadRefOf(h), title)
}

type historyIssueInfo struct {
	key, class, repo string
	closed           bool
	heads            []int
	ci               bool
	result           []string
}

type historyPlanner struct {
	seed    uint64
	heads   []prHead
	planned []historyHead
	repos   map[string]*historyRepoPlan
	order   []string
	issues  map[string]*historyIssueInfo
	keys    []string
	plan    resultsHistoryPlan
}

func planResultsHistory(heads []prHead, seed uint64, results, capture int) (resultsHistoryPlan, error) {
	if len(heads) == 0 {
		return resultsHistoryPlan{}, errors.New("the seeded heads list no head")
	}
	p := &historyPlanner{seed: seed, heads: slices.Clone(heads), repos: map[string]*historyRepoPlan{}, issues: map[string]*historyIssueInfo{}}
	slices.SortFunc(p.heads, func(a, b prHead) int { return cmp.Or(strings.Compare(a.Repo, b.Repo), a.Number-b.Number) })
	p.plan = resultsHistoryPlan{Schema: resultsHistorySchema, Seed: seed, Checks: historyCheckIDs,
		Verification: historyVerificationOf(historyCheckIDs, true), Watches: []githubfake.Rule{}, Window: []historyStep{},
		Prewindow: historyPrewindow{CIHeads: []historyCIHead{}, Events: []historyEvent{}, Results: []historyResult{}},
		Counts:    historyPlanCounts{Events: map[string]int{}, Results: map[string]int{}}}
	p.classify()
	for _, repo := range p.order {
		p.buildRepository(p.repos[repo])
	}
	window := p.windowRepository()
	selection := p.selectResults(window, results)
	p.buildWindow(window, selection)
	p.chooseIssues(selection, capture)
	p.watch()
	for _, repo := range p.order {
		p.plan.History.Repositories = append(p.plan.History.Repositories, p.repos[repo].history)
	}
	p.plan.Heads = p.planned
	p.count()
	return p.plan, nil
}

func (p *historyPlanner) classify() {
	for i, h := range p.heads {
		key := historyKeyOf(h)
		class := historyClassOf(key, p.seed)
		whole := class != historyClassLeftOut && h.CheckRuns > 0
		p.planned = append(p.planned, historyHead{Repo: h.Repo, Number: h.Number, SHA: h.SHA, State: h.State, IssueKey: h.IssueKey,
			IssueClosed: h.IssueClosed, BaseRef: historyBaseOf(h), Class: class, CheckRuns: h.CheckRuns, Whole: whole})
		r := p.repos[h.Repo]
		if r == nil {
			r = &historyRepoPlan{repo: h.Repo, has: map[string]bool{}, headSHAs: map[string]bool{}, pullIndex: map[int]int{},
				t0: map[string]string{}, mergeOrder: map[int]int{}, mergedOf: map[int]string{}, beforeOf: map[int]string{},
				history: githubfake.RepositoryHistory{Repository: h.Repo, DefaultBranch: historyDefaultBranch, Branches: map[string]string{}}}
			p.repos[h.Repo] = r
			p.order = append(p.order, h.Repo)
		}
		r.heads = append(r.heads, i)
		r.headSHAs[h.SHA] = true
		if whole {
			p.plan.Prewindow.CIHeads = append(p.plan.Prewindow.CIHeads, historyCIHead{Repo: h.Repo, SHA: h.SHA, Number: h.Number})
		}
		if h.IssueKey == "" {
			continue
		}
		info := p.issues[key]
		if info == nil {
			info = &historyIssueInfo{key: key, class: class, repo: h.Repo, closed: h.IssueClosed}
			p.issues[key] = info
			p.keys = append(p.keys, key)
		}
		info.closed = info.closed || h.IssueClosed
		if h.Repo == info.repo {
			info.heads = append(info.heads, i)
			info.ci = info.ci || h.CheckRuns > 0
		}
	}
	slices.Sort(p.keys)
}

func (p *historyPlanner) buildRepository(r *historyRepoPlan) {
	root := historyPlanSHA(r.repo, "root")
	r.add(root, historyEpoch, "loadgen: the root of "+r.repo)
	bases := []string{historyDefaultBranch}
	var merged, rest []int
	for _, i := range r.heads {
		if base := historyBaseOf(p.heads[i]); !slices.Contains(bases, base) {
			bases = append(bases, base)
		}
		if p.heads[i].State == "merged" {
			merged = append(merged, i)
		} else {
			rest = append(rest, i)
		}
	}
	slices.Sort(bases[1:])
	for _, base := range bases {
		r.history.Branches[base] = root
	}
	slices.SortStableFunc(merged, func(a, b int) int {
		return cmp.Or(p.heads[a].MergedAt.Compare(p.heads[b].MergedAt), p.heads[a].Number-p.heads[b].Number)
	})
	clock := historyEpoch
	for order, i := range merged {
		h := p.heads[i]
		key, base := historyKeyOf(h), historyBaseOf(h)
		title := historyTitleOf(h, key)
		at := h.MergedAt
		if at.IsZero() {
			at = clock.Add(3 * time.Minute)
		}
		if at.After(clock) {
			clock = at
		}
		tip := r.history.Branches[base]
		commits := r.pullCommits(h, key, title, tip, at)
		merge := r.freeSHA(h.MergeCommit, githubfake.MergeCommitSHA(r.repo, h.Number), historyPlanSHA(r.repo, "merge "+strconv.Itoa(h.Number)))
		r.add(merge, at, historyMergeMessage(r.repo, h, title), tip, h.SHA)
		r.history.Branches[base] = merge
		r.mergeOrder[h.Number] = order
		r.mergedOf[h.Number] = merge
		r.beforeOf[h.Number] = tip
		r.pullIndex[h.Number] = len(r.history.Pulls)
		r.history.Pulls = append(r.history.Pulls, githubfake.Pull{Number: h.Number, Title: title, Author: historyAuthor, HeadRef: historyHeadRefOf(h),
			BaseRef: base, Commits: commits, State: "merged", MergeCommit: merge, MergedAt: at})
		if p.planned[i].Class != historyClassFed {
			continue
		}
		p.event(historyEvent{Kind: "pull_request", Action: "opened", Repo: r.repo, Number: h.Number, HeadSHA: h.SHA, BaseSHA: tip})
		p.event(historyEvent{Kind: "merge_group", Action: "checks_requested", Repo: r.repo, Number: h.Number, Ref: base, HeadSHA: merge, BaseSHA: tip})
		p.event(historyEvent{Kind: "pull_request", Action: "closed", Repo: r.repo, Number: h.Number, HeadSHA: h.SHA, BaseSHA: tip, Merged: true, MergeCommit: merge, At: at})
		p.event(historyEvent{Kind: "push", Repo: r.repo, Ref: "refs/heads/" + base, Before: tip, After: merge, Commits: append(slices.Clone(commits), merge)})
	}
	r.t0At = clock.Add(time.Minute)
	for _, base := range bases {
		tip := r.history.Branches[base]
		t0 := historyPlanSHA(r.repo, "t0 "+base)
		r.add(t0, r.t0At, "loadgen: the tip of "+base+" before the window", tip)
		r.history.Branches[base] = t0
		r.t0[base] = t0
		p.event(historyEvent{Kind: "push", Repo: r.repo, Ref: "refs/heads/" + base, Before: tip, After: t0, Commits: []string{t0}})
	}
	for _, i := range rest {
		h := p.heads[i]
		key, base := historyKeyOf(h), historyBaseOf(h)
		title := historyTitleOf(h, key)
		tip := r.history.Branches[base]
		commits := r.pullCommits(h, key, title, tip, r.t0At.Add(2*time.Minute))
		r.pullIndex[h.Number] = len(r.history.Pulls)
		r.history.Pulls = append(r.history.Pulls, githubfake.Pull{Number: h.Number, Title: title, Author: historyAuthor, HeadRef: historyHeadRefOf(h),
			BaseRef: base, Commits: commits, State: h.State})
		if p.planned[i].Class != historyClassFed {
			continue
		}
		p.event(historyEvent{Kind: "pull_request", Action: "opened", Repo: r.repo, Number: h.Number, HeadSHA: h.SHA, BaseSHA: tip})
		if h.State == "closed" {
			p.event(historyEvent{Kind: "pull_request", Action: "closed", Repo: r.repo, Number: h.Number, HeadSHA: h.SHA, BaseSHA: tip})
		}
	}
}

func (p *historyPlanner) event(e historyEvent) {
	p.plan.Prewindow.Events = append(p.plan.Prewindow.Events, e)
}

func (p *historyPlanner) eligible(info *historyIssueInfo) bool {
	return info.class != historyClassLeftOut && !info.closed && len(info.result) == 0
}

func (p *historyPlanner) openHead(info *historyIssueInfo, base string) (prHead, bool) {
	for _, i := range info.heads {
		if h := p.heads[i]; h.State == "open" && (base == "" || historyBaseOf(h) == base) {
			return h, true
		}
	}
	return prHead{}, false
}

func (p *historyPlanner) mergedOnMain(info *historyIssueInfo) (prHead, bool) {
	r := p.repos[info.repo]
	var found prHead
	ok := false
	for _, i := range info.heads {
		h := p.heads[i]
		if h.State != "merged" || historyBaseOf(h) != historyDefaultBranch {
			continue
		}
		if !ok || r.mergeOrder[h.Number] > r.mergeOrder[found.Number] {
			found, ok = h, true
		}
	}
	return found, ok
}

func (p *historyPlanner) shuffled(tag string, keep func(*historyIssueInfo) bool) []*historyIssueInfo {
	var out []*historyIssueInfo
	for _, key := range p.keys {
		if info := p.issues[key]; keep(info) {
			out = append(out, info)
		}
	}
	slices.SortStableFunc(out, func(a, b *historyIssueInfo) int {
		return cmp.Compare(historyHash(p.seed, tag, a.key), historyHash(p.seed, tag, b.key))
	})
	return out
}

func (p *historyPlanner) windowRepository() string {
	best, bestOpen, bestMerged := "", -1, -1
	for _, repo := range p.order {
		open, merged := 0, 0
		for _, key := range p.keys {
			info := p.issues[key]
			if info.repo != repo || !p.eligible(info) {
				continue
			}
			if _, ok := p.openHead(info, historyDefaultBranch); ok && info.class == historyClassFed {
				open++
			}
			if _, ok := p.mergedOnMain(info); ok {
				merged++
			}
		}
		if min(open, historyWindowMerges) > min(bestOpen, historyWindowMerges) ||
			(min(open, historyWindowMerges) == min(bestOpen, historyWindowMerges) && merged > bestMerged) {
			best, bestOpen, bestMerged = repo, open, merged
		}
	}
	return best
}

type historySelection struct {
	merges     []prHead
	mergeIssue []*historyIssueInfo
	stale      *historyIssueInfo
	offBranch  []*historyIssueInfo
	refused    *historyIssueInfo
	complete   []*historyIssueInfo
}

func (p *historyPlanner) selectResults(window string, results int) historySelection {
	var s historySelection
	inWindow := func(info *historyIssueInfo) bool { return info.repo == window && p.eligible(info) }
	for _, info := range p.shuffled("merge", inWindow) {
		if len(s.merges) == historyWindowMerges {
			break
		}
		if h, ok := p.openHead(info, historyDefaultBranch); ok && info.class == historyClassFed {
			s.merges = append(s.merges, h)
			s.mergeIssue = append(s.mergeIssue, info)
			info.result = append(info.result, historyResultBeforeMerge, historyResultAfterMerge)
		}
	}
	mergedInWindow := func(info *historyIssueInfo) bool {
		_, ok := p.mergedOnMain(info)
		return inWindow(info) && ok
	}
	for _, info := range p.shuffled("window results", mergedInWindow) {
		switch {
		case s.stale == nil:
			s.stale = info
			info.result = append(info.result, historyResultStaleNo)
		case len(s.offBranch) < historyOffBranch:
			s.offBranch = append(s.offBranch, info)
			info.result = append(info.result, historyResultOffBranch)
		case s.refused == nil:
			s.refused = info
			info.result = append(info.result, historyResultRefusedWrite)
		}
	}
	left := results - 2*len(s.merges) - len(s.offBranch)
	if s.stale != nil {
		left--
	}
	if s.refused != nil {
		left--
	}
	atHead := p.shuffled("at_head", func(info *historyIssueInfo) bool {
		_, ok := p.openHead(info, "")
		return p.eligible(info) && ok
	})
	onMain := p.shuffled("holds or lacks", func(info *historyIssueInfo) bool {
		_, ok := p.mergedOnMain(info)
		return p.eligible(info) && ok
	})
	kinds := []string{historyResultAtHead, historyResultHoldsMerge, historyResultLacksMerge}
	for turn := 0; left > 0; turn++ {
		pool := &onMain
		if kinds[turn%3] == historyResultAtHead {
			pool = &atHead
		}
		for len(*pool) > 0 && !p.eligible((*pool)[0]) {
			*pool = (*pool)[1:]
		}
		if len(atHead) == 0 && len(onMain) == 0 {
			break
		}
		if len(*pool) == 0 {
			continue
		}
		info := (*pool)[0]
		*pool = (*pool)[1:]
		info.result = append(info.result, kinds[turn%3])
		s.complete = append(s.complete, info)
		left--
	}
	return s
}

func (p *historyPlanner) result(info *historyIssueInfo, kind, check, commit string, number int) historyResult {
	verdict := "pass"
	if kind == historyResultAtHead && historyHash(p.seed, "verdict", info.key)%6 == 0 {
		verdict = "fail"
	}
	return historyResult{Issue: info.key, Repo: info.repo, Number: number, Check: check, Commit: commit, Verdict: verdict, Kind: kind}
}

func (p *historyPlanner) step(at float64, kind string, s historyStep) {
	s.At, s.Kind = at, kind
	p.plan.Window = append(p.plan.Window, s)
}

func (p *historyPlanner) buildWindow(window string, s historySelection) {
	for _, info := range s.complete {
		r := p.repos[info.repo]
		switch kind := info.result[0]; kind {
		case historyResultAtHead:
			h, _ := p.openHead(info, "")
			p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(info, kind, historyCheckIDs.BeforeMerge, h.SHA, h.Number))
		case historyResultHoldsMerge:
			h, _ := p.mergedOnMain(info)
			p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(info, kind, historyCheckIDs.AfterMerge, r.t0[historyDefaultBranch], h.Number))
		case historyResultLacksMerge:
			h, _ := p.mergedOnMain(info)
			p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(info, kind, historyCheckIDs.AfterMerge, r.beforeOf[h.Number], h.Number))
		}
	}
	r := p.repos[window]
	if r == nil {
		return
	}
	at := r.t0At.Add(10 * time.Minute)
	tip := r.t0[historyDefaultBranch]
	mainRef := "refs/heads/" + historyDefaultBranch
	var mergeSteps []historyStep
	for i, h := range s.merges {
		info := s.mergeIssue[i]
		merge := r.freeSHA(githubfake.MergeCommitSHA(window, h.Number), historyPlanSHA(window, "window merge "+strconv.Itoa(h.Number)))
		key := historyKeyOf(h)
		at = at.Add(time.Minute)
		r.add(merge, at, historyMergeMessage(window, h, historyTitleOf(h, key)), tip, h.SHA)
		pull := r.pull(h.Number)
		before := tip
		tip = merge
		p.step(historyAtBeforeMerge+0.01*float64(i), historyStepResult, historyStep{Result: new(p.result(info, historyResultBeforeMerge, historyCheckIDs.AfterMerge, h.SHA, h.Number))})
		mergeAt := historyAtMerge + historyMergeEvery*float64(i)
		mergeSteps = append(mergeSteps, historyStep{At: mergeAt, Kind: historyStepMerge,
			Move:   &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: merge, Merge: &githubfake.MoveMerge{Number: h.Number, Author: historyAuthor}},
			Issues: []string{info.key},
			Events: []historyEvent{
				{Kind: "pull_request", Action: "closed", Repo: window, Number: h.Number, HeadSHA: h.SHA, BaseSHA: before, Merged: true, MergeCommit: merge},
				{Kind: "push", Repo: window, Ref: mainRef, Before: before, After: merge, Commits: append(slices.Clone(pull.Commits), merge)},
			}})
		mergeSteps = append(mergeSteps, historyStep{At: mergeAt + historyAfterMerge, Kind: historyStepResult,
			Result: new(p.result(info, historyResultAfterMerge, historyCheckIDs.AfterMerge, merge, h.Number))})
	}
	afterMerges := tip
	follow := make([]string, historyFollowUps)
	for i := range follow {
		follow[i] = historyPlanSHA(window, "follow-up "+strconv.Itoa(i+1))
		at = at.Add(time.Minute)
		r.add(follow[i], at, fmt.Sprintf("loadgen: follow-up %d", i+1), tip)
		tip = follow[i]
	}
	forced := historyPlanSHA(window, "forced follow-up")
	stale := historyPlanSHA(window, "stale")
	late := []string{historyPlanSHA(window, "late 1"), historyPlanSHA(window, "late 2")}
	r.add(forced, at.Add(time.Minute), "loadgen: the forced follow-up", follow[historyFollowUps-2])
	r.add(stale, at.Add(2*time.Minute), "loadgen: the commit of a stale no", forced)
	r.add(late[0], at.Add(3*time.Minute), "loadgen: late push 1", stale)
	r.add(late[1], at.Add(4*time.Minute), "loadgen: late push 2", late[0])

	if s.refused != nil {
		h, _ := p.mergedOnMain(s.refused)
		t0, merge := r.t0[historyDefaultBranch], r.mergedOf[h.Number]
		result := p.result(s.refused, historyResultRefusedWrite, historyCheckIDs.AfterMerge, t0, h.Number)
		result.Refuse = &githubfake.Rule{ID: historyRefusedRule, Class: historyCompareClass, Repository: window, Names: []string{t0, merge},
			Match: githubfake.RuleMatchAll, Status: 502, Times: 1}
		p.step(historyAtRefused, historyStepResult, historyStep{Result: &result})
	}
	p.plan.Window = append(p.plan.Window, mergeSteps...)
	var offBranch []string
	for i, info := range s.offBranch {
		h, _ := p.mergedOnMain(info)
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(info, historyResultOffBranch, historyCheckIDs.AfterMerge, follow[i], h.Number))
		offBranch = append(offBranch, info.key)
	}
	p.step(historyAtMainPush, historyStepPush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: follow[historyFollowUps-1]},
		Issues: offBranch,
		Events: []historyEvent{{Kind: "push", Repo: window, Ref: mainRef, Before: afterMerges, After: follow[historyFollowUps-1], Commits: slices.Clone(follow)}}})
	p.baseMoves()
	var staleIssue []string
	if s.stale != nil {
		h, _ := p.mergedOnMain(s.stale)
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(s.stale, historyResultStaleNo, historyCheckIDs.AfterMerge, stale, h.Number))
		staleIssue = []string{s.stale.key}
	}
	p.step(historyAtForced, historyStepForced, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: forced},
		Rule: &githubfake.Rule{ID: historyForcedRule, Class: historyCompareClass, Repository: window, Names: []string{forced, stale},
			Match: githubfake.RuleMatchAny, Status: 502, Times: 1},
		Events: []historyEvent{{Kind: "push", Repo: window, Ref: mainRef, Before: follow[historyFollowUps-1], After: forced, Commits: []string{forced}, Forced: true}}})
	p.step(historyAtForced, historyStepStaleOpen, historyStep{Issues: staleIssue})
	p.step(historyAtLateFirst, historyStepLatePush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: late[0]}, Issues: staleIssue})
	p.step(historyAtLateSecond, historyStepLatePush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: late[1]},
		Events: []historyEvent{
			{Kind: "push", Repo: window, Ref: mainRef, Before: late[0], After: late[1], Commits: []string{late[1]}},
			{Kind: "push", Repo: window, Ref: mainRef, Before: forced, After: late[0], Commits: []string{stale, late[0]}},
		}})
	slices.SortStableFunc(p.plan.Window, func(a, b historyStep) int { return cmp.Compare(a.At, b.At) })
}

func (p *historyPlanner) baseMoves() {
	type baseMove struct{ repo, base string }
	var moves []baseMove
	for _, repo := range p.order {
		r := p.repos[repo]
		held, leftOut := map[string]bool{}, map[string]bool{}
		for _, i := range r.heads {
			base := historyBaseOf(p.heads[i])
			held[base] = true
			leftOut[base] = leftOut[base] || p.planned[i].Class == historyClassLeftOut
		}
		for _, base := range slices.Sorted(maps.Keys(held)) {
			if base != historyDefaultBranch && !leftOut[base] {
				moves = append(moves, baseMove{repo, base})
			}
		}
	}
	for n, m := range moves {
		r := p.repos[m.repo]
		tip := r.t0[m.base]
		moved := historyPlanSHA(m.repo, "move "+m.base)
		r.add(moved, r.t0At.Add(time.Hour), "loadgen: a move of "+m.base, tip)
		at := historyAtBasePushes + historyBasePushSpan*float64(n)/float64(len(moves))
		p.step(at, historyStepBasePush, historyStep{Move: &githubfake.Move{Repository: m.repo, Branch: m.base, Tip: moved},
			Events: []historyEvent{{Kind: "push", Repo: m.repo, Ref: "refs/heads/" + m.base, Before: tip, After: moved, Commits: []string{moved}}}})
	}
}

func (p *historyPlanner) chooseIssues(s historySelection, capture int) {
	chosen := map[string]*historyIssue{}
	var order []string
	add := func(info *historyIssueInfo) *historyIssue {
		if issue := chosen[info.key]; issue != nil {
			return issue
		}
		issue := &historyIssue{Key: info.key, Class: info.class, Repo: info.repo, Pulls: []int{}, CI: info.ci}
		for _, i := range info.heads {
			issue.Pulls = append(issue.Pulls, p.heads[i].Number)
		}
		chosen[info.key] = issue
		order = append(order, info.key)
		return issue
	}
	captured := 0
	take := func(issue *historyIssue) {
		if !issue.Capture && captured < capture {
			issue.Capture = true
			captured++
		}
	}
	if s.stale != nil {
		issue := add(s.stale)
		issue.Stale, issue.Moved = true, true
		take(issue)
	}
	for _, info := range s.mergeIssue {
		issue := add(info)
		issue.Moved = true
		take(issue)
	}
	for _, info := range s.offBranch {
		issue := add(info)
		issue.Moved = true
		take(issue)
	}
	if s.refused != nil {
		take(add(s.refused))
	}
	samples := max(1, capture/10)
	fill := p.shuffled("fill sample", func(info *historyIssueInfo) bool {
		return info.class == historyClassFill && !info.closed && len(info.result) == 0
	})
	leftOut := p.shuffled("left-out sample", func(info *historyIssueInfo) bool {
		return info.class == historyClassLeftOut && !info.closed
	})
	fill, leftOut = fill[:min(samples, len(fill))], leftOut[:min(samples, len(leftOut))]
	room := max(capture-captured-len(fill)-len(leftOut), 0)
	for _, info := range s.complete {
		issue := add(info)
		issue.Complete = true
		if room > 0 {
			take(issue)
			room--
		}
	}
	for _, info := range slices.Concat(fill, leftOut) {
		if captured < capture {
			take(add(info))
		}
	}
	for _, key := range order {
		p.plan.Issues = append(p.plan.Issues, *chosen[key])
	}
}

var historyWatchKinds = []string{"compare", "commit-pulls", "pull", "check-runs"}

func historyWatchID(kind, repo string, number int) string {
	return "withheld-" + kind + " " + repo + "#" + strconv.Itoa(number)
}

func historyWatchesOf(repo string, number int) []string {
	ids := make([]string, 0, len(historyWatchKinds))
	for _, kind := range historyWatchKinds {
		ids = append(ids, historyWatchID(kind, repo, number))
	}
	return ids
}

func (p *historyPlanner) watch() {
	for i, h := range p.heads {
		if p.planned[i].Class != historyClassLeftOut {
			continue
		}
		names := []string{h.SHA}
		if merge := p.repos[h.Repo].mergedOf[h.Number]; merge != "" {
			names = append(names, merge)
		}
		p.plan.Watches = append(p.plan.Watches,
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[0], h.Repo, h.Number), Class: historyCompareClass, Repository: h.Repo, Names: names, Match: githubfake.RuleMatchAny},
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[1], h.Repo, h.Number), Class: historyCommitPullsClass, Repository: h.Repo, Names: []string{h.SHA}},
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[2], h.Repo, h.Number), Class: historyPullClass, Repository: h.Repo, Names: []string{strconv.Itoa(h.Number)}},
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[3], h.Repo, h.Number), Class: historyCheckRunsClass, Repository: h.Repo, Names: []string{h.SHA}},
		)
	}
}

func (p *historyPlanner) count() {
	c := &p.plan.Counts
	c.SeededHeads = len(p.heads)
	for _, h := range p.planned {
		switch h.Class {
		case historyClassFed:
			c.FedHeads++
		case historyClassFill:
			c.FillHeads++
		default:
			c.LeftOutHeads++
		}
		if h.Whole {
			c.WholeHeads++
			c.Runs += h.CheckRuns
		}
	}
	c.Events["check_run"] = c.Runs
	c.Events["check_suite"] = c.WholeHeads
	c.Events["workflow_run"] = c.WholeHeads
	for _, e := range p.plan.Prewindow.Events {
		c.Events[e.Kind]++
	}
	for _, r := range p.plan.Prewindow.Results {
		c.Results[r.Kind]++
	}
	for _, s := range p.plan.Window {
		for _, e := range s.Events {
			c.Events[e.Kind]++
		}
		if s.Move != nil {
			c.BranchMoves++
		}
		if s.Result != nil {
			c.Results[s.Result.Kind]++
		}
		if s.Kind == historyStepLatePush && len(s.Events) > 1 {
			c.LatePushes++
		}
	}
	for _, issue := range p.plan.Issues {
		c.Issues++
		if issue.Complete {
			c.CompleteIssues++
		}
		if issue.Moved {
			c.MovedIssues++
		}
		if issue.Capture {
			c.CaptureIssues++
		}
	}
	for _, key := range p.keys {
		if info := p.issues[key]; info.closed && info.class != historyClassLeftOut {
			c.ClosedIssues++
		}
	}
	c.Watches = len(p.plan.Watches)
	for _, r := range p.plan.History.Repositories {
		c.Commits += len(r.Commits)
	}
}

func printHistoryPlanCounts(w io.Writer, c historyPlanCounts) {
	line := func(name string, n int) { _, _ = fmt.Fprintf(w, "%s %d\n", name, n) }
	line("seeded_heads", c.SeededHeads)
	line("whole_heads", c.WholeHeads)
	line("runs", c.Runs)
	line("fed_heads", c.FedHeads)
	line("fill_heads", c.FillHeads)
	line("left_out_heads", c.LeftOutHeads)
	line("commits", c.Commits)
	line("branch_moves", c.BranchMoves)
	line("late_pushes", c.LatePushes)
	line("issues", c.Issues)
	line("closed_issues", c.ClosedIssues)
	line("complete_issues", c.CompleteIssues)
	line("moved_issues", c.MovedIssues)
	line("capture_issues", c.CaptureIssues)
	line("watches", c.Watches)
	for _, kind := range slices.Sorted(maps.Keys(c.Events)) {
		line("events."+kind, c.Events[kind])
	}
	for _, kind := range slices.Sorted(maps.Keys(c.Results)) {
		line("results."+kind, c.Results[kind])
	}
}

func readResultsHistoryPlan(path string) (resultsHistoryPlan, error) {
	var plan resultsHistoryPlan
	b, err := os.ReadFile(path)
	if err != nil {
		return plan, err
	}
	if err := json.Unmarshal(b, &plan); err != nil {
		return plan, fmt.Errorf("%s is not loadgen results-history-plan's plan: %w", path, err)
	}
	if plan.Schema != resultsHistorySchema || len(plan.History.Repositories) == 0 {
		return plan, fmt.Errorf("%s is not a plan of schema %d with a history: schema %d, %d repositories", path, resultsHistorySchema, plan.Schema, len(plan.History.Repositories))
	}
	return plan, nil
}

func readSeededHeads(path string) ([]prHead, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-heads: %w", err)
	}
	var seeded seededHeads
	if err := json.Unmarshal(b, &seeded); err != nil {
		return nil, fmt.Errorf("-heads %s is not seeded-heads.json: %w", path, err)
	}
	if len(seeded.Heads) == 0 {
		return nil, fmt.Errorf("-heads %s lists no head", path)
	}
	return seeded.Heads, nil
}

func runResultsHistoryPlan(args []string) error {
	return runResultsHistoryPlanTo(args, os.Stdout)
}

func runResultsHistoryPlanTo(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("results-history-plan", "-heads seeded-heads.json -out results-history-plan.json [-seed 1] [-results 120] [-capture 400]",
		"Plans, with no network, the one history a results-history run tells the GitHub fake and feeds Dispatch: each seeded head's class\n"+
			"(fed by events, left to the history fill, or left out of both, by issue), the commits, branches and pull requests of each\n"+
			"repository, the Verification document and results of each chosen issue, the events and CI fed before the window, the window's\n"+
			"moves, events and result writes, and the fake's watches on the left-out heads. Writes the plan and prints its counts, one per line.")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads (required)")
	out := fs.String("out", "", "where the plan is written (required)")
	seed := fs.Uint64("seed", 1, "the seed of each head's class and of the plan's choices")
	results := fs.Int("results", 120, "how many results the plan writes before and in the window")
	capture := fs.Int("capture", 400, "how many issues the answers captures read at most")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *headsPath == "":
		return errors.New("-heads is required: seeded-heads.json of loadgen pr-heads")
	case *out == "":
		return errors.New("-out is required: where the plan is written")
	case *results < 0:
		return fmt.Errorf("-results must be at least 0, not %d", *results)
	case *capture < 1:
		return fmt.Errorf("-capture must be at least 1, not %d", *capture)
	}
	heads, err := readSeededHeads(*headsPath)
	if err != nil {
		return err
	}
	plan, err := planResultsHistory(heads, *seed, *results, *capture)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, plan); err != nil {
		return err
	}
	printHistoryPlanCounts(stdout, plan.Counts)
	return nil
}
