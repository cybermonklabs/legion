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

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyDefaultBranch = "main"
	historySideBranch    = "loadgen-side-1"
	historyAuthor        = "loadgen-results-history"
	historyWindowMerges  = 4
	historyMainMoves     = 3
	historyFollowUps     = 4
	historyOffBranch     = 2
	historyStaleBound    = 20
	historyStaleNos      = 24
	historyWithheldReads = 10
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
	historyAtForced      = 0.66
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
	facts            *seededIssue
	heads            []int
	all              []int
	ci               bool
	result           []string
}

func (info *historyIssueInfo) closed() bool {
	return info.facts != nil && info.facts.ClosedAt != nil
}

type historySideMove struct {
	repo, base string
	info       *historyIssueInfo
	number     int
}

type historyPlanner struct {
	seed       uint64
	readAt     time.Time
	heads      []prHead
	planned    []historyHead
	repos      map[string]*historyRepoPlan
	order      []string
	issues     map[string]*historyIssueInfo
	keys       []string
	named      map[string]map[string]bool
	seeded     int
	writtenKey string
	synthetic  string
	sideMoves  []historySideMove
	plan       resultsHistoryPlan
}

func planResultsHistory(seeded seededHeads, written historyWrittenRecord, seed uint64, results, capture int) (resultsHistoryPlan, error) {
	if len(seeded.Heads) == 0 {
		return resultsHistoryPlan{}, errors.New("the seeded heads list no head")
	}
	p := &historyPlanner{seed: seed, readAt: seeded.ReadAt, heads: slices.Clone(seeded.Heads), repos: map[string]*historyRepoPlan{},
		issues: map[string]*historyIssueInfo{}, named: map[string]map[string]bool{}, seeded: len(seeded.Heads)}
	p.plan = resultsHistoryPlan{Schema: resultsHistorySchema, Seed: seed, Checks: historyCheckIDs,
		Verification: historyVerificationOf(historyCheckIDs, true), Watches: []githubfake.Rule{}, Window: []historyStep{},
		LeftOut:    historyLeftOut{ReadAt: seeded.ReadAt, Rule: historyLeftOutRule, Refused: map[string]int{}},
		CISubjects: []historyCISubject{}, CISubjectsExcluded: []historyCIExcluded{}, SideBasesNotMoved: []historySideBase{},
		Prewindow: historyPrewindow{CIHeads: []historyCIHead{}, Events: []historyEvent{}, Results: []historyResult{}},
		Counts:    historyPlanCounts{Events: map[string]int{}, Results: map[string]int{}}}
	facts := slices.Clone(seeded.Issues)
	p.plan.WrittenWhy = p.addWritten(written, &facts)
	slices.SortFunc(p.heads, func(a, b prHead) int { return cmp.Or(strings.Compare(a.Repo, b.Repo), a.Number-b.Number) })
	p.gather(facts)
	p.classify()
	p.chooseSideBases()
	for _, repo := range p.order {
		p.buildRepository(p.repos[repo])
	}
	window := p.windowRepository()
	selection := p.selectResults(window, results)
	p.buildWindow(window, selection)
	p.chooseIssues(selection, capture)
	p.watch()
	p.ciSubjects()
	for _, repo := range p.order {
		p.plan.History.Repositories = append(p.plan.History.Repositories, p.repos[repo].history)
	}
	p.plan.Heads = p.planned
	p.count()
	return p.plan, nil
}

const historyLeftOutRule = "A left-out head is merged more than 30 days before pr-heads read the copy, or closed unmerged, " +
	"on an issue that is closed, either more than 30 days before that read or holding no merged pull request, that holds no explicit link, " +
	"and whose Verification document holds at least one check, since a closed issue takes no new document; " +
	"each head of the issue holds a checked_at and an attribution_rule at least the build's, so the delivery reconcile does not read it, " +
	"and no other issue's head or stored result names a head or merge commit of the issue. " +
	"envoy-dispatch results-fill settles open issues, issues with explicit links and issues closed in the last 30 days that hold a merged pull request, " +
	"the CI lane's backfill lists open heads, the former heads of open pull requests and heads merged in the last 30 days, " +
	"and the reconcile reads open and merged rows with no checked_at or an older attribution rule, so none of them reaches such a head. " +
	"The history places a commit after each left-out merge, so no fed push or merge names it, and the issue loadgen results-history-written " +
	"writes for the run is left out besides."

const historyRecentDays = 30 * 24 * time.Hour

func (p *historyPlanner) addWritten(w historyWrittenRecord, facts *[]seededIssue) string {
	old := p.readAt.Add(-historyRecentDays)
	switch {
	case w.Error != "":
		return w.Error
	case w.Key == "" || w.Repo == "" || w.Number <= 0 || w.SHA == "" || w.MergeCommit == "":
		return "the written issue's record names no issue key, repository, pull request number, head and merge commit"
	case p.readAt.IsZero():
		return "the seeded heads say when they were read of no copy, so the written issue cannot be shown out of every reader's reach"
	case !slices.ContainsFunc(p.heads, func(h prHead) bool { return h.Repo == w.Repo }):
		return fmt.Sprintf("the written issue's repository %s holds no seeded head, so the history models none of it", w.Repo)
	case slices.ContainsFunc(p.heads, func(h prHead) bool {
		return h.Repo == w.Repo && h.Number == w.Number || h.IssueKey == w.Key || h.SHA == w.SHA || h.MergeCommit == w.MergeCommit
	}):
		return fmt.Sprintf("the written issue %s names a pull request, issue, head or merge commit a seeded head names", w.Key)
	case w.ClosedAt.IsZero() || w.ClosedAt.After(old):
		return fmt.Sprintf("the written issue %s closed at %s, which is not more than 30 days before the heads were read at %s: the fill reaches it",
			w.Key, w.ClosedAt.Format(time.RFC3339), p.readAt.Format(time.RFC3339))
	case w.MergedAt.IsZero() || w.MergedAt.After(old):
		return fmt.Sprintf("the head of the written issue %s merged at %s, which is not more than 30 days before the heads were read at %s: the CI backfill lists it",
			w.Key, w.MergedAt.Format(time.RFC3339), p.readAt.Format(time.RFC3339))
	case w.CheckedAt.IsZero() || w.AttributionRule < delivery.AttributionRuleVersion:
		return fmt.Sprintf("the head of the written issue %s was checked at %s under the attribution rule %d: the delivery reconcile reads it, since this build's rule is %d",
			w.Key, w.CheckedAt.Format(time.RFC3339), w.AttributionRule, delivery.AttributionRuleVersion)
	case len(w.Checks) == 0:
		return fmt.Sprintf("the written issue %s holds a Verification document of no check", w.Key)
	}
	closed, checked := w.ClosedAt, w.CheckedAt
	p.heads = append(p.heads, prHead{Repo: w.Repo, Number: w.Number, SHA: w.SHA, State: "merged", IssueKey: w.Key, BaseRef: w.BaseRef, HeadRef: w.HeadRef,
		Title: w.Title, MergeCommit: w.MergeCommit, MergedAt: w.MergedAt, CheckedAt: &checked, AttributionRule: w.AttributionRule})
	*facts = append(*facts, seededIssue{Key: w.Key, ClosedAt: &closed, VerificationChecks: len(w.Checks)})
	p.writtenKey = w.Key
	p.plan.Written = new(w.historyWritten)
	return ""
}

func (p *historyPlanner) gather(facts []seededIssue) {
	byKey := make(map[string]*seededIssue, len(facts))
	for i := range facts {
		byKey[facts[i].Key] = &facts[i]
	}
	for i, h := range p.heads {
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
		for _, sha := range []string{h.SHA, h.MergeCommit} {
			if sha == "" {
				continue
			}
			if p.named[h.Repo+"@"+sha] == nil {
				p.named[h.Repo+"@"+sha] = map[string]bool{}
			}
			p.named[h.Repo+"@"+sha][historyKeyOf(h)] = true
		}
		if h.IssueKey == "" {
			continue
		}
		info := p.issues[h.IssueKey]
		if info == nil {
			info = &historyIssueInfo{key: h.IssueKey, repo: h.Repo, facts: byKey[h.IssueKey]}
			p.issues[h.IssueKey] = info
			p.keys = append(p.keys, h.IssueKey)
		}
		info.all = append(info.all, i)
		if h.Repo == info.repo {
			info.heads = append(info.heads, i)
			info.ci = info.ci || h.CheckRuns > 0
		}
	}
	slices.Sort(p.keys)
}

func (p *historyPlanner) holdsMerge(info *historyIssueInfo) bool {
	return slices.ContainsFunc(info.all, func(i int) bool { return p.heads[i].State == "merged" })
}

func (p *historyPlanner) namedElsewhere(i int) bool {
	h := p.heads[i]
	if len(h.NamedBy) > 0 {
		return true
	}
	for _, sha := range []string{h.SHA, h.MergeCommit} {
		for key := range p.named[h.Repo+"@"+sha] {
			if sha != "" && key != historyKeyOf(h) {
				return true
			}
		}
	}
	return false
}

func (p *historyPlanner) leftOutRefusals(info *historyIssueInfo) []string {
	if info.facts == nil || p.readAt.IsZero() {
		return []string{"facts_unread"}
	}
	recent := p.readAt.Add(-historyRecentDays)
	var refused []string
	switch {
	case info.facts.ClosedAt == nil:
		refused = append(refused, "issue_open")
	case info.facts.ClosedAt.After(recent) && p.holdsMerge(info):
		refused = append(refused, "closed_recently_holding_a_merged_pull_request")
	}
	if info.facts.ExternalLinks > 0 {
		refused = append(refused, "explicit_links")
	}
	if info.facts.VerificationChecks == 0 {
		refused = append(refused, "no_verification_check")
	}
	if slices.ContainsFunc(info.all, func(i int) bool {
		h := p.heads[i]
		return h.State != "closed" && (h.State != "merged" || h.MergedAt.IsZero() || h.MergedAt.After(recent))
	}) {
		refused = append(refused, "head_open_or_merged_recently")
	}
	if slices.ContainsFunc(info.all, func(i int) bool { return p.heads[i].CheckedAt == nil }) {
		refused = append(refused, "head_checked_at_null")
	}
	if slices.ContainsFunc(info.all, func(i int) bool { return p.heads[i].AttributionRule < delivery.AttributionRuleVersion }) {
		refused = append(refused, "head_attribution_rule_below_the_build")
	}
	if slices.ContainsFunc(info.all, p.namedElsewhere) {
		refused = append(refused, "head_commits_named_elsewhere")
	}
	return refused
}

func (p *historyPlanner) fillReaches(info *historyIssueInfo) bool {
	if info.facts == nil || p.readAt.IsZero() {
		return true
	}
	return info.facts.ClosedAt == nil || info.facts.ExternalLinks > 0 ||
		(info.facts.ClosedAt.After(p.readAt.Add(-historyRecentDays)) && p.holdsMerge(info))
}

func (p *historyPlanner) classify() {
	var eligible []*historyIssueInfo
	copied := 0
	for _, key := range p.keys {
		info := p.issues[key]
		refused := p.leftOutRefusals(info)
		if key == p.writtenKey {
			info.class = historyClassLeftOut
			if len(refused) > 0 {
				p.plan.Written = nil
				p.plan.WrittenWhy = fmt.Sprintf("the written issue %s is one a reader of Dispatch reaches: %s", key, strings.Join(refused, ", "))
			}
			continue
		}
		copied++
		for _, reason := range refused {
			p.plan.LeftOut.Refused[reason]++
		}
		if len(refused) == 0 {
			eligible = append(eligible, info)
		}
	}
	p.plan.LeftOut.Eligible = len(eligible)
	slices.SortStableFunc(eligible, func(a, b *historyIssueInfo) int {
		return cmp.Compare(historyHash(p.seed, "left out", a.key), historyHash(p.seed, "left out", b.key))
	})
	for _, info := range eligible[:min(len(eligible), (copied+10)/20)] {
		info.class = historyClassLeftOut
		p.plan.LeftOut.Issues++
	}
	for _, key := range p.keys {
		info := p.issues[key]
		switch {
		case info.class != "":
		case p.fillReaches(info) && historyHash(p.seed, "fill", key)%10 == 0:
			info.class = historyClassFill
		default:
			info.class = historyClassFed
		}
	}
	for _, h := range p.heads {
		class := historyClassFed
		closed := false
		if info := p.issues[h.IssueKey]; info != nil {
			class, closed = info.class, info.closed()
		}
		whole := class == historyClassFed && h.CheckRuns > 0
		p.planned = append(p.planned, historyHead{Repo: h.Repo, Number: h.Number, SHA: h.SHA, State: h.State, IssueKey: h.IssueKey,
			IssueClosed: closed, BaseRef: historyBaseOf(h), Class: class, CheckRuns: h.CheckRuns, Whole: whole})
		if whole {
			p.plan.Prewindow.CIHeads = append(p.plan.Prewindow.CIHeads, historyCIHead{Repo: h.Repo, SHA: h.SHA, Number: h.Number})
		}
	}
}

func (p *historyPlanner) carriesSideResult(info *historyIssueInfo) bool {
	return info != nil && info.class != historyClassLeftOut && !info.closed() && len(info.result) == 0
}

func (p *historyPlanner) chooseSideBases() {
	for _, repo := range p.order {
		r := p.repos[repo]
		bases := map[string][]int{}
		for _, i := range r.heads {
			if base := historyBaseOf(p.heads[i]); base != historyDefaultBranch {
				bases[base] = append(bases[base], i)
			}
		}
		for _, base := range slices.Sorted(maps.Keys(bases)) {
			var candidates []int
			for _, i := range bases[base] {
				h := p.heads[i]
				if info := p.issues[h.IssueKey]; h.State == "merged" && p.carriesSideResult(info) && info.repo == h.Repo {
					candidates = append(candidates, i)
				}
			}
			if len(candidates) == 0 {
				p.plan.SideBasesNotMoved = append(p.plan.SideBasesNotMoved, historySideBase{Repo: repo, Base: base,
					Reason: "no pull request merged into it is on an issue that can take an after_merge result: open, not left out and holding no other planned result"})
				continue
			}
			slices.SortStableFunc(candidates, func(a, b int) int {
				return cmp.Compare(historyHash(p.seed, "side", repo, strconv.Itoa(p.heads[a].Number)), historyHash(p.seed, "side", repo, strconv.Itoa(p.heads[b].Number)))
			})
			h := p.heads[candidates[0]]
			info := p.issues[h.IssueKey]
			info.result = append(info.result, historyResultSideOwn)
			p.sideMoves = append(p.sideMoves, historySideMove{repo: repo, base: base, info: info, number: h.Number})
		}
	}
	if len(p.sideMoves) > 0 {
		return
	}
	candidates := p.shuffled("side base", func(info *historyIssueInfo) bool {
		return info.class == historyClassFed && p.carriesSideResult(info) && len(info.heads) > 0
	})
	if len(candidates) == 0 {
		p.plan.SideBasesNotMoved = append(p.plan.SideBasesNotMoved, historySideBase{Base: historySideBranch,
			Reason: "no fed open issue can title the synthetic side base's pull request"})
		return
	}
	info := candidates[0]
	r := p.repos[info.repo]
	number := 0
	for _, i := range r.heads {
		number = max(number, p.heads[i].Number)
	}
	number++
	head := prHead{Repo: info.repo, Number: number, SHA: historyPlanSHA(info.repo, "side pull "+strconv.Itoa(number)), State: "merged",
		IssueKey: info.key, BaseRef: historySideBranch, HeadRef: "loadgen-side-" + strconv.Itoa(number), Title: info.key + ": a change of " + historySideBranch}
	i := len(p.heads)
	p.heads = append(p.heads, head)
	p.planned = append(p.planned, historyHead{Repo: head.Repo, Number: number, SHA: head.SHA, State: head.State, IssueKey: info.key,
		BaseRef: historySideBranch, Class: historyClassFed})
	r.heads = append(r.heads, i)
	r.headSHAs[head.SHA] = true
	info.all, info.heads = append(info.all, i), append(info.heads, i)
	info.result = append(info.result, historyResultSideOwn)
	p.synthetic = head.Repo + "#" + strconv.Itoa(number)
	p.sideMoves = append(p.sideMoves, historySideMove{repo: info.repo, base: historySideBranch, info: info, number: number})
	p.plan.SideBase = &historySideBase{Repo: info.repo, Base: historySideBranch, Number: number, Issue: info.key}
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
		if p.planned[i].Class == historyClassLeftOut {
			filler := historyPlanSHA(r.repo, "filler after "+merge)
			r.add(filler, at.Add(time.Second), fmt.Sprintf("loadgen: a commit after the merge of #%d", h.Number), merge)
			r.history.Branches[base] = filler
			if w := p.plan.Written; w != nil && h.IssueKey == p.writtenKey {
				w.Commits, w.MergeCommit, w.Filler = commits, merge, filler
			}
			continue
		}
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
	return info.class != historyClassLeftOut && !info.closed() && len(info.result) == 0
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
	need := historyWindowMerges + historyMainMoves + historyOffBranch + 2 + historyStaleNos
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
		better := cmp.Or(cmp.Compare(min(merged, need), min(bestMerged, need)), cmp.Compare(min(open, historyWindowMerges), min(bestOpen, historyWindowMerges)),
			cmp.Compare(merged, bestMerged))
		if better > 0 {
			best, bestOpen, bestMerged = repo, open, merged
		}
	}
	return best
}

type historySelection struct {
	merges     []prHead
	mergeIssue []*historyIssueInfo
	own        []*historyIssueInfo
	stale      []*historyIssueInfo
	offBranch  []*historyIssueInfo
	late       *historyIssueInfo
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
	merged := p.shuffled("window results", func(info *historyIssueInfo) bool {
		_, ok := p.mergedOnMain(info)
		return inWindow(info) && ok
	})
	take := func(kind string) *historyIssueInfo {
		if len(merged) == 0 {
			return nil
		}
		info := merged[0]
		merged = merged[1:]
		info.result = append(info.result, kind)
		return info
	}
	if window != "" {
		for range len(s.merges) + historyMainMoves {
			if info := take(historyResultMoveOwn); info != nil {
				s.own = append(s.own, info)
			}
		}
	}
	for len(s.offBranch) < historyOffBranch && len(merged) > 0 {
		s.offBranch = append(s.offBranch, take(historyResultOffBranch))
	}
	s.late = take(historyResultLatePush)
	s.refused = take(historyResultRefusedWrite)
	if len(merged) > historyStaleBound {
		for range min(historyStaleNos, len(merged)) {
			s.stale = append(s.stale, take(historyResultStaleNo))
		}
	}
	left := results - 2*len(s.merges) - len(s.own) - len(s.stale) - len(s.offBranch) - len(p.sideMoves)
	if s.late != nil {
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
		p.baseMoves()
		slices.SortStableFunc(p.plan.Window, func(a, b historyStep) int { return cmp.Compare(a.At, b.At) })
		return
	}
	owns := s.own
	own := func(commit, tip string) *historyResult {
		if len(owns) == 0 {
			return nil
		}
		info := owns[0]
		owns = owns[1:]
		h, _ := p.mergedOnMain(info)
		result := p.result(info, historyResultMoveOwn, historyCheckIDs.AfterMerge, commit, h.Number)
		result.Carried, result.Merge = tip, r.mergedOf[h.Number]
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, result)
		return &result
	}
	owned := func(result *historyResult, issues ...string) []string {
		if result != nil {
			issues = append(issues, result.Issue)
		}
		return issues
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
		mergeOwn := own(merge, merge)
		mergeSteps = append(mergeSteps, historyStep{At: mergeAt, Kind: historyStepMerge,
			Move:   &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: merge, Merge: &githubfake.MoveMerge{Number: h.Number, Author: historyAuthor}},
			Own:    mergeOwn,
			Issues: owned(mergeOwn, info.key),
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
	pushed := follow[historyFollowUps-1]
	forced := historyPlanSHA(window, "forced follow-up")
	carried := historyPlanSHA(window, "carried by the late push")
	late := []string{historyPlanSHA(window, "late 1"), historyPlanSHA(window, "late 2")}
	r.add(forced, at.Add(time.Minute), "loadgen: the forced follow-up", follow[historyFollowUps-2])
	r.add(carried, at.Add(2*time.Minute), "loadgen: a commit the late push carries", forced)
	r.add(late[0], at.Add(3*time.Minute), "loadgen: late push 1", carried)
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
		result := p.result(info, historyResultOffBranch, historyCheckIDs.AfterMerge, follow[i], h.Number)
		result.Carried = pushed
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, result)
		offBranch = append(offBranch, info.key)
	}
	var stale []string
	for _, info := range s.stale {
		h, _ := p.mergedOnMain(info)
		commit := historyPlanSHA(window, "stale no of "+info.key)
		r.add(commit, at.Add(5*time.Minute), "loadgen: a commit of "+info.key+" no push carries", r.mergedOf[h.Number])
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, p.result(info, historyResultStaleNo, historyCheckIDs.AfterMerge, commit, h.Number))
		stale = append(stale, info.key)
	}
	pushOwn := own(follow[historyFollowUps-2], pushed)
	p.step(historyAtMainPush, historyStepPush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: pushed},
		Own: pushOwn, Issues: owned(pushOwn, offBranch...),
		Events: []historyEvent{{Kind: "push", Repo: window, Ref: mainRef, Before: afterMerges, After: pushed, Commits: slices.Clone(follow)}}})
	if len(stale) > 0 {
		p.step(historyAtMainPush, historyStepStaleOpen, historyStep{Issues: stale, After: pushed})
	}
	p.baseMoves()
	var lateIssue []string
	if s.late != nil {
		h, _ := p.mergedOnMain(s.late)
		result := p.result(s.late, historyResultLatePush, historyCheckIDs.AfterMerge, late[0], h.Number)
		result.Carried, result.Merge = late[0], r.mergedOf[h.Number]
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, result)
		lateIssue = []string{s.late.key}
	}
	forcedOwn := own(forced, forced)
	p.step(historyAtForced, historyStepForced, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: forced},
		Own: forcedOwn, Issues: owned(forcedOwn),
		Rule: &githubfake.Rule{ID: historyForcedRule, Class: historyCompareClass, Repository: window, Names: []string{pushed, forced},
			Match: githubfake.RuleMatchAll, Status: 502, Times: 1},
		Events: []historyEvent{{Kind: "push", Repo: window, Ref: mainRef, Before: pushed, After: forced, Commits: []string{forced}, Forced: true}}})
	p.step(historyAtLateFirst, historyStepLatePush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: late[0]}, Issues: lateIssue})
	lateOwn := own(late[1], late[1])
	p.step(historyAtLateSecond, historyStepLatePush, historyStep{Move: &githubfake.Move{Repository: window, Branch: historyDefaultBranch, Tip: late[1]},
		Own: lateOwn, Issues: owned(lateOwn),
		Events: []historyEvent{
			{Kind: "push", Repo: window, Ref: mainRef, Before: late[0], After: late[1], Commits: []string{late[1]}},
			{Kind: "push", Repo: window, Ref: mainRef, Before: forced, After: late[0], Commits: []string{carried, late[0]}},
		}})
	slices.SortStableFunc(p.plan.Window, func(a, b historyStep) int { return cmp.Compare(a.At, b.At) })
}

func (p *historyPlanner) baseMoves() {
	for n, m := range p.sideMoves {
		r := p.repos[m.repo]
		tip := r.t0[m.base]
		moved := historyPlanSHA(m.repo, "move "+m.base)
		r.add(moved, r.t0At.Add(time.Hour), "loadgen: a move of "+m.base, tip)
		result := p.result(m.info, historyResultSideOwn, historyCheckIDs.AfterMerge, moved, m.number)
		result.Carried, result.Merge = moved, r.mergedOf[m.number]
		p.plan.Prewindow.Results = append(p.plan.Prewindow.Results, result)
		at := historyAtBasePushes + historyBasePushSpan*float64(n)/float64(len(p.sideMoves))
		p.step(at, historyStepBasePush, historyStep{Move: &githubfake.Move{Repository: m.repo, Branch: m.base, Tip: moved},
			Own: &result, Issues: []string{m.info.key},
			Events: []historyEvent{{Kind: "push", Repo: m.repo, Ref: "refs/heads/" + m.base, Before: tip, After: moved, Commits: []string{moved}}}})
	}
}

func (p *historyPlanner) wholeHead(info *historyIssueInfo) bool {
	return slices.ContainsFunc(info.all, func(i int) bool { return p.planned[i].Whole })
}

func (p *historyPlanner) chooseIssues(s historySelection, capture int) {
	chosen := map[string]*historyIssue{}
	var order []string
	add := func(info *historyIssueInfo) *historyIssue {
		if issue := chosen[info.key]; issue != nil {
			return issue
		}
		whole := p.wholeHead(info)
		issue := &historyIssue{Key: info.key, Class: info.class, Repo: info.repo, Pulls: []int{}, CI: whole,
			Document: info.key != p.writtenKey && (len(info.result) > 0 || (whole && !info.closed()))}
		for _, i := range info.heads {
			issue.Pulls = append(issue.Pulls, p.heads[i].Number)
		}
		chosen[info.key] = issue
		order = append(order, info.key)
		return issue
	}
	if info := p.issues[p.writtenKey]; info != nil {
		issue := add(info)
		issue.Withheld, issue.Written = true, p.plan.Written != nil
	}
	for _, info := range s.own {
		add(info).Moved = true
	}
	for _, info := range s.stale {
		add(info).Stale = true
	}
	for _, info := range slices.Concat(s.mergeIssue, s.offBranch) {
		add(info).Moved = true
	}
	if s.late != nil {
		add(s.late).Moved = true
	}
	for _, m := range p.sideMoves {
		add(m.info).Moved = true
	}
	if s.refused != nil {
		add(s.refused)
	}
	for _, info := range s.complete {
		add(info).Complete = true
	}
	withheld := p.shuffled("withheld", func(info *historyIssueInfo) bool { return info.class == historyClassLeftOut && info.key != p.writtenKey })
	for _, info := range withheld[:min(historyWithheldReads, len(withheld))] {
		add(info).Withheld = true
	}
	for _, key := range p.keys {
		add(p.issues[key])
	}
	for n, key := range order {
		issue := chosen[key]
		issue.Capture = capture == 0 || n < capture
		p.plan.Issues = append(p.plan.Issues, *issue)
	}
}

var historyWatchKinds = []string{"commit-pulls", "pull", "check-runs"}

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
		p.plan.Watches = append(p.plan.Watches,
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[0], h.Repo, h.Number), Class: historyCommitPullsClass, Repository: h.Repo, Names: []string{h.SHA}},
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[1], h.Repo, h.Number), Class: historyPullClass, Repository: h.Repo, Names: []string{strconv.Itoa(h.Number)}},
			githubfake.Rule{ID: historyWatchID(historyWatchKinds[2], h.Repo, h.Number), Class: historyCheckRunsClass, Repository: h.Repo, Names: []string{h.SHA}},
		)
	}
}

func (p *historyPlanner) ciSubjects() {
	documented := map[string]bool{}
	for _, issue := range p.plan.Issues {
		documented[issue.Key] = issue.Document && issue.CI
	}
	for _, h := range p.planned {
		if !h.Whole {
			continue
		}
		reason := ""
		switch info := p.issues[h.IssueKey]; {
		case info == nil:
			reason = "its pull request links no issue"
		case info.closed():
			reason = "its issue is closed, so the run writes it no Verification document, and the plan does not read the ci_check checks of the copy's own"
		case !documented[h.IssueKey]:
			reason = "its issue gets no Verification document with a ci_check check"
		}
		if reason != "" {
			p.plan.CISubjectsExcluded = append(p.plan.CISubjectsExcluded, historyCIExcluded{Repo: h.Repo, SHA: h.SHA, Number: h.Number, Reason: reason})
			continue
		}
		p.plan.CISubjects = append(p.plan.CISubjects, historyCISubject{Issue: h.IssueKey, Check: historyCheckIDs.CI, Repo: h.Repo, SHA: h.SHA})
	}
}

func (p *historyPlanner) count() {
	c := &p.plan.Counts
	c.SeededHeads = p.seeded
	for _, h := range p.planned {
		switch {
		case h.Repo+"#"+strconv.Itoa(h.Number) == p.synthetic:
		case h.Class == historyClassFed:
			c.FedHeads++
		case h.Class == historyClassFill:
			c.FillHeads++
		default:
			c.LeftOutHeads++
		}
		if h.Whole {
			c.WholeHeads++
			c.Runs += h.CheckRuns
		}
	}
	for _, key := range p.keys {
		if p.issues[key].class == historyClassLeftOut {
			c.LeftOutIssues++
		}
	}
	if p.plan.Written != nil {
		c.LeftOutWritten = 1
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
		if issue.Stale {
			c.StaleIssues++
		}
		if issue.Capture {
			c.CaptureIssues++
		}
	}
	for _, key := range p.keys {
		if info := p.issues[key]; info.closed() && info.class != historyClassLeftOut {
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
	line("left_out_issues", c.LeftOutIssues)
	line("left_out_written", c.LeftOutWritten)
	line("commits", c.Commits)
	line("branch_moves", c.BranchMoves)
	line("late_pushes", c.LatePushes)
	line("issues", c.Issues)
	line("closed_issues", c.ClosedIssues)
	line("complete_issues", c.CompleteIssues)
	line("moved_issues", c.MovedIssues)
	line("stale_issues", c.StaleIssues)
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

func readHistoryWrittenRecord(path string) historyWrittenRecord {
	if path == "" {
		return historyWrittenRecord{Error: "results-history-plan ran with no -written, so no issue loadgen results-history-written wrote is left out"}
	}
	rec, found, err := readStepFile[historyWrittenRecord](path, "written issue's record", "loadgen results-history-written's record", true)
	switch {
	case err != nil:
		return historyWrittenRecord{Error: err.Error()}
	case !found:
		return historyWrittenRecord{Error: "-written " + path + " does not exist: loadgen results-history-written wrote no record"}
	case rec.Error != "":
		return historyWrittenRecord{Error: "loadgen results-history-written wrote no issue: " + rec.Error}
	}
	return rec
}

func runResultsHistoryPlan(args []string) error {
	return runResultsHistoryPlanTo(args, os.Stdout)
}

func runResultsHistoryPlanTo(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("results-history-plan", "-heads seeded-heads.json [-written results-history-written.json] -out results-history-plan.json [-seed 1] [-results 120] [-capture 0]",
		"Plans, with no network, the one history a results-history run tells the GitHub fake and feeds Dispatch: each seeded head's class\n"+
			"(by issue: left out of both the events and the fill where neither the fill, the CI backfill nor the delivery reconcile reaches\n"+
			"it and no other issue names its commits, up to one issue in twenty, rounded, as many as qualify; left to the fill; or fed by\n"+
			"events), the issue loadgen results-history-written wrote for the run, left out besides, its merge and a commit after it placed in\n"+
			"the history, the commits, branches and pull requests of each repository, a commit after each left-out merge so no fed push names\n"+
			"it, the Verification document and results of each chosen issue, the CI subjects of the whole heads, the events and CI fed before\n"+
			"the window (no CI for heads left to the fill), the window's moves, each move of main but the overtaken late push with a result of\n"+
			"its own written before the window at a commit the move brings, each moved side base with one at the commit its push brings (a\n"+
			"synthetic "+historySideBranch+" where no seeded base can take one), the events and result writes, and the fake's watches on the\n"+
			"left-out heads' commit pulls, pull requests and check runs. Writes the plan and prints its counts, one per line. Without\n"+
			"-written, or where its record holds no issue, the plan says why it leaves no written issue out.")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads (required)")
	writtenPath := fs.String("written", "", "loadgen results-history-written's record of the issue it wrote for the run")
	out := fs.String("out", "", "where the plan is written (required)")
	seed := fs.Uint64("seed", 1, "the seed of the plan's choices")
	results := fs.Int("results", 120, "how many results the plan writes before and in the window")
	capture := fs.Int("capture", 0, "how many issues the answers captures read at most; 0 captures every issue of a seeded head")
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
	case *capture < 0:
		return fmt.Errorf("-capture must be at least 0, not %d", *capture)
	}
	seeded, err := readSeededHeadsFile("-heads", *headsPath)
	if err != nil {
		return err
	}
	plan, err := planResultsHistory(seeded, readHistoryWrittenRecord(*writtenPath), *seed, *results, *capture)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, plan); err != nil {
		return err
	}
	printHistoryPlanCounts(stdout, plan.Counts)
	return nil
}
