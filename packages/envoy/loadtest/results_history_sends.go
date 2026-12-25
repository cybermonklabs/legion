package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyCensusTolerance = time.Second
	historyAmbiguousShare  = 10
)

var historyGetSendDependencies = []string{
	githubfake.DependencyCI, githubfake.DependencyCommitPulls, githubfake.DependencyDefaultBranch,
	githubfake.DependencyMergeState, githubfake.DependencyCommitMessages, githubfake.DependencyOnBranch,
}

func historyPermitted(dependency string) bool {
	return dependency == githubfake.DependencyFixedComparison || dependency == githubfake.DependencyToken
}

func (n historyIssueNames) named(r githubfake.RequestRecord) bool {
	if r.Repository == "" || !strings.EqualFold(r.Repository, n.Repo) {
		return false
	}
	return slices.ContainsFunc(r.Commits, func(c string) bool { return slices.Contains(n.Commits, c) }) ||
		slices.ContainsFunc(r.Pulls, func(p int) bool { return slices.Contains(n.Pulls, p) })
}

type historySerialCharges struct {
	sends       map[string]int
	examples    map[string][]string
	reads       int
	ambiguities []string
	unknown     []string
}

func historyRowsIn(rows []githubfake.RequestRecord, after, through int64) []githubfake.RequestRecord {
	from := sort.Search(len(rows), func(i int) bool { return rows[i].Seq > after })
	to := sort.Search(len(rows), func(i int) bool { return rows[i].Seq > through })
	return rows[from:max(from, to)]
}

func (h *resultsHistoryInput) serialCharges(labels ...string) historySerialCharges {
	out := historySerialCharges{sends: map[string]int{}, examples: map[string][]string{}}
	for _, label := range labels {
		a, held := h.Answers[label]
		if !held {
			out.unknown = append(out.unknown, historyNoFile(historyAnswersFile(label)))
			continue
		}
		rows := slices.Clone(a.Requests)
		slices.SortFunc(rows, func(x, y githubfake.RequestRecord) int { return int(x.Seq - y.Seq) })
		for _, r := range a.Reads {
			if r.Serial == nil {
				continue
			}
			s := *r.Serial
			out.reads++
			what := fmt.Sprintf("%s capture read %d (%s %s)", label, r.ID, r.Issue, r.Route)
			// The fake takes the next sequence for every request it counts, so a span whose rows
			// run from one sequence to the next lost nothing, whatever the fake has dropped from
			// the old end of its log since it started, and a span missing a sequence lost a row
			// the charging would have had to read.
			if got := int64(len(historyRowsIn(rows, s.BeforeFrom, s.AfterTo))); got != s.AfterTo-s.BeforeFrom {
				out.unknown = append(out.unknown, fmt.Sprintf("%s: the capture holds %d of the fake's requests %d to %d around it, %d of them gone from its log (the fake dropped %d of the classes other than the comparison since it started)",
					what, got, s.BeforeFrom+1, s.AfterTo, s.AfterTo-s.BeforeFrom-got, a.RequestsDropped))
				continue
			}
			names, tied := h.Names[r.Issue]
			if !tied {
				out.ambiguities = append(out.ambiguities, what+": the plan names no commit or pull request of its issue")
				continue
			}
			bracketed := slices.ContainsFunc(historyRowsIn(rows, s.BeforeFrom, s.From), names.named) ||
				slices.ContainsFunc(historyRowsIn(rows, s.To, s.AfterTo), names.named)
			if bracketed {
				out.ambiguities = append(out.ambiguities, fmt.Sprintf("%s: a request naming its issue came in a quiet bracket of %s beside it", what, s.Bracket))
				continue
			}
			for _, row := range historyRowsIn(rows, s.From, s.To) {
				if names.named(row) {
					out.sends[row.Dependency]++
					out.examples[row.Dependency] = append(out.examples[row.Dependency], fmt.Sprintf("%s: %s %s", what, row.Class, row.Path))
				}
			}
		}
	}
	return out
}

func (c historySerialCharges) unmeasured() string {
	switch {
	case len(c.unknown) > 0:
		return historyExamplesOf(c.unknown)
	case c.reads == 0:
		return "no capture read ran one at a time between quiet brackets of the fake's request log"
	case len(c.ambiguities)*historyAmbiguousShare > c.reads:
		return fmt.Sprintf("%d of %d serial capture reads are ambiguous, more than one in %d: %s", len(c.ambiguities), c.reads, historyAmbiguousShare, historyExamplesOf(c.ambiguities))
	}
	return ""
}

func (c historySerialCharges) about() string {
	return fmt.Sprintf("over %d capture reads one at a time between quiet brackets, %d ambiguous and not charged", c.reads, len(c.ambiguities))
}

func (h *resultsHistoryInput) nonComparisonMeasure() measure {
	g := h.Access.Get
	if g.Lines == 0 {
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, fmt.Sprintf("the step's Dispatch logs (%s) hold no access line of a results GET", strings.Join(h.Access.Files, ", ")))
	}
	var unknown []string
	for _, route := range historyRoutes {
		if g.Routes[route] == 0 {
			unknown = append(unknown, fmt.Sprintf("the step's Dispatch logs hold no access line of a %s results GET", route))
		}
	}
	charged := h.serialCharges(historyCaptureBefore, historyCaptureHead)
	why := charged.unmeasured()
	other := 0
	var named []string
	for _, d := range sortedKeys(charged.sends) {
		if !historyPermitted(d) && why == "" {
			other += charged.sends[d]
			named = append(named, historyExamplesOf(charged.examples[d]))
		}
	}
	if why != "" {
		unknown = append(unknown, why)
	}
	value := g.NonComparison + int64(other)
	reason := fmt.Sprintf("%d of %d results GET access lines (v1 %d, v2 %d) send other than comparisons (%d sends)", g.Differing, g.Lines, g.Routes[historyRouteV1], g.Routes[historyRouteV2], g.NonComparison)
	if g.First != "" {
		reason += ", first " + g.First
	}
	reason += fmt.Sprintf("; %s, the fake's log charges them %d requests other than %s", charged.about(), other, historyFixedComparisonAllowed)
	if len(named) > 0 {
		reason += ": " + strings.Join(named, "; ")
	}
	if value == 0 && g.NoCalls > 0 {
		unknown = append(unknown, fmt.Sprintf("%d of %d results GET access lines write no github_calls", g.NoCalls, g.Lines))
	}
	if value == 0 && len(unknown) > 0 {
		return historyGated(measureGetNonComparisonSends, 0, compareAtMost, nil, historyExamplesOf(unknown))
	}
	m := historyGated(measureGetNonComparisonSends, 0, compareAtMost, new(float64(value)), reason)
	m.Basis = &measureBasis{AtOrBelow: int64(g.Lines - g.Differing - g.NoCalls), Total: int64(g.Lines)}
	return m
}

func (h *resultsHistoryInput) getSendMeasures() []measure {
	charged := h.serialCharges(historyCaptureHead)
	why := charged.unmeasured()
	var out []measure
	for _, d := range historyGetSendDependencies {
		id := fmt.Sprintf(measureGetSendsFormat, d)
		switch {
		case why != "":
			reason := why
			if charged.sends[d] > 0 {
				reason += fmt.Sprintf("; the charged reads hold %d %s requests: %s", charged.sends[d], d, historyExamplesOf(charged.examples[d]))
			}
			out = append(out, historyGated(id, 0, compareAtMost, nil, reason))
		case charged.sends[d] > 0:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(charged.sends[d]),
				fmt.Sprintf("%s, the fake's log charges them %d %s requests naming the read's issue: %s", charged.about(), charged.sends[d], d, historyExamplesOf(charged.examples[d]))))
		default:
			out = append(out, historyGated(id, 0, compareAtMost, historyCount(0), charged.about()+fmt.Sprintf(" of the head capture, none charged a %s request; the quiet brackets are a sample, not proof of the caller", d)))
		}
	}
	return out
}

func historyClockSkew(readings []historySkew) (time.Duration, string) {
	var fake, dispatch []historySkew
	for _, r := range readings {
		if r.Error != "" || r.Date.IsZero() || r.Answered.IsZero() {
			continue
		}
		switch r.Source {
		case "fake":
			fake = append(fake, r)
		case "dispatch":
			dispatch = append(dispatch, r)
		}
	}
	if len(fake) == 0 || len(dispatch) == 0 {
		return 0, fmt.Sprintf("%s holds no reading of both the fake's clock and Dispatch's (%d fake, %d Dispatch of %d)", resultsHistoryWindowFile, len(fake), len(dispatch), len(readings))
	}
	offset := func(r historySkew) time.Duration { return r.Date.Sub(r.Sent.Add(r.Answered.Sub(r.Sent) / 2)) }
	abs := func(d time.Duration) time.Duration { return max(d, -d) }
	var worst time.Duration
	for _, f := range fake {
		nearest := slices.MinFunc(dispatch, func(a, b historySkew) int {
			return int(abs(a.Sent.Sub(f.Sent)) - abs(b.Sent.Sub(f.Sent)))
		})
		worst = max(worst, abs(offset(f)-offset(nearest)))
	}
	return worst, ""
}

func (h *resultsHistoryInput) censusMeasure() measure {
	var v historyVerdict
	if h.Window == nil {
		v.none = historyNoFile(resultsHistoryWindowFile)
		return v.measure(measureGetComparisonCensus)
	}
	skew, unread := historyClockSkew(h.Window.Skew)
	claims := h.Access.Get.Claims
	switch {
	case unread != "":
		v.none = unread
	case skew > historyCensusTolerance:
		v.none = fmt.Sprintf("the fake's clock and Dispatch's differ by %s, above the census's tolerance of %s", skew, historyCensusTolerance)
	case h.Access.Get.InWindow == 0:
		v.none = "the step's Dispatch logs hold no results GET in the window"
	case h.Window.RequestsUnread != "":
		v.none = fmt.Sprintf("the fake's request log could not be read whole, to sequence %d: %s", h.Window.RequestsSeq, h.Window.RequestsUnread)
	case len(claims) > 0 && h.Window.Requests == nil:
		v.none = resultsHistoryWindowFile + " holds no request log of the fake"
	}
	if v.none != "" {
		return v.measure(measureGetComparisonCensus)
	}
	owners := map[string][]string{}
	for key, n := range h.Names {
		for _, c := range n.Commits {
			owners[c] = append(owners[c], key)
		}
	}
	var rows []githubfake.RequestRecord
	for _, r := range h.Window.Requests {
		if r.Dependency == githubfake.DependencyFixedComparison && len(r.Commits) == 2 {
			rows = append(rows, r)
		}
	}
	slices.SortFunc(rows, func(a, b githubfake.RequestRecord) int { return a.At.Compare(b.At) })
	eligible := func(c historyGetClaim, r githubfake.RequestRecord) bool {
		names, planned := h.Names[c.Issue]
		if !planned {
			return !slices.ContainsFunc(r.Commits, func(sha string) bool { return len(owners[sha]) > 0 })
		}
		if r.Repository != "" && !strings.EqualFold(r.Repository, names.Repo) {
			return false
		}
		ours := 0
		for _, sha := range r.Commits {
			switch {
			case slices.Contains(owners[sha], c.Issue):
				ours++
			case len(owners[sha]) > 0:
				return false
			}
		}
		return ours > 0
	}
	uses := map[int64]int{}
	held := make([][]githubfake.RequestRecord, len(claims))
	outside := 0
	for i, c := range claims {
		if _, planned := h.Names[c.Issue]; !planned {
			outside++
		}
		from := sort.Search(len(rows), func(j int) bool { return !rows[j].At.Before(c.Start.Add(-historyCensusTolerance)) })
		for _, r := range rows[from:] {
			if r.At.After(c.End.Add(historyCensusTolerance)) {
				break
			}
			if eligible(c, r) {
				held[i] = append(held[i], r)
				uses[r.Seq]++
			}
		}
	}
	var ambiguous, extra []string
	for i, c := range claims {
		what := fmt.Sprintf("GET %s of %s ending %s claiming %d", c.Route, c.Issue, c.End.Format(time.RFC3339Nano), c.Claimed)
		if slices.ContainsFunc(held[i], func(r githubfake.RequestRecord) bool { return uses[r.Seq] > 1 }) {
			ambiguous = append(ambiguous, what+": a comparison in its span is eligible for another GET too")
			continue
		}
		switch n := int64(len(held[i])); {
		case n < c.Claimed:
			v.violations = append(v.violations, fmt.Sprintf("%s: the fake's log holds %d fixed comparisons of its issue within %s of its span", what, n, historyCensusTolerance))
		case n > c.Claimed:
			extra = append(extra, fmt.Sprintf("%s: %d", what, n))
		}
	}
	if len(ambiguous)*historyAmbiguousShare > len(claims) {
		v.none = fmt.Sprintf("%d of %d GETs claiming comparisons are ambiguous, more than one in %d: %s", len(ambiguous), len(claims), historyAmbiguousShare, historyExamplesOf(ambiguous))
		if len(v.violations) > 0 {
			v.none += fmt.Sprintf("; %d claims the fake's log did not match: %s", len(v.violations), historyExamplesOf(v.violations))
			v.violations = nil
		}
	}
	v.passed = fmt.Sprintf("over %d window GETs claiming comparisons of %d results GETs in the window (%d of issues the plan does not name, tied by time alone), each matched by fixed comparisons in the fake's log within %s of its span; clock skew %s; %d ambiguous; %d with more comparisons than claimed: %s; the fake dropped %d requests of the classes other than the comparison from its log, and holds every comparison whatever its age",
		len(claims), h.Access.Get.InWindow, outside, historyCensusTolerance, skew, len(ambiguous), len(extra), historyExamplesOf(extra), h.Window.RequestsDropped)
	return v.measure(measureGetComparisonCensus)
}
