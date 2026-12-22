package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The cost run's filtered first-page groups (the check c-continuation-cost of
// dispatch://INFRA-7641): each filter of continuationFilters on the largest list and on the
// project's list, in sort=status and in sort=rank, and priority= and priority=none on the largest
// list as the limited caller, continuationFilteredRequests first pages with continuation=true each,
// one request at a time, every group after a wait for a quiet database and a reading of the pages
// of issues. A group whose list holds more than one page makes a continuation with each first page
// and meets the read limits; a first page that does not answer within the client's two minutes is
// over them, and a group stops at its continuationFilteredUnanswered-th, so a form that never
// answers costs the run minutes, not hours.
const (
	continuationFilteredRequests   = 50
	continuationFilteredUnanswered = 2
	continuationFilteredPrefix     = "filtered-"
	continuationLimitedList        = "limited"
)

// continuationFilter is one filter of the filtered groups: its name in each group's form, its
// query, and the value the run chose from the database, which the report names. windowed marks a
// filter that holds a time window (updated_from or closed_from), whose groups also read their
// total without continuation=true (plainTotal), and windowAlone one that holds nothing else, whose
// largest list in sort=status gets a dirty group too (windowDirtyGroups).
type continuationFilter struct {
	Name        string `json:"name"`
	Query       string `json:"query"`
	Value       string `json:"value,omitempty"`
	windowed    bool
	windowAlone bool
}

// continuationFilteredGroup is one filtered group as the run sent it: its form (the User-Agent its
// requests carry and the judge groups them by), its target, the caller that read it, the pages of
// issues at its start, the count of keys its list holds (the largest total its first pages
// answered) and each total they answered, how many first pages it sent, how many did not answer,
// how many made a continuation, and how many answered a total above a page and made none. A group
// of a time window also holds the total of the same request read without continuation=true right
// after it (PlainTotal), which the plain list reads from issues and the continued one from
// issue_list_times, or why that read gave none (PlainUnread).
type continuationFilteredGroup struct {
	Form          string             `json:"form"`
	Target        string             `json:"target"`
	Caller        string             `json:"caller"`
	Pages         relationVisibility `json:"issues_pages_at_start"`
	Keys          int                `json:"keys"`
	Totals        []int              `json:"totals,omitempty"`
	Sent          int                `json:"sent"`
	Unanswered    int                `json:"unanswered"`
	Continuations int                `json:"continuations"`
	Unlinked      int                `json:"unlinked"`
	PlainTotal    *int               `json:"total_without_continuation,omitempty"`
	PlainUnread   string             `json:"total_without_continuation_unread,omitempty"`
}

// judged reports whether the read limits hold the group: a first page of it answered more keys
// than a page, or did not answer, so its list's size is not known.
func (g continuationFilteredGroup) judged() bool {
	return g.Keys > continuationLimit || g.Unanswered > 0
}

// continuationLimitedCaller is the caller who may read only the project's list: its login, and the
// counts of the issues it may and may not read, the largest list's total as it and as the run's
// caller read it.
type continuationLimitedCaller struct {
	Caller     string `json:"caller"`
	Readable   int    `json:"readable"`
	Unreadable int    `json:"unreadable"`
}

// chooseFilters chooses each filter's value from the database and the route's own totals: the
// label most issues hold, the priority level most issues resolve to, the priority whose list holds
// the most issues, the updated_from that keeps nine in ten, one in two and one in ten issues, and
// the closed_from that keeps every closed issue, one in two and one in ten issues
// (continuationFilterValues), and answers the filters in the report's order.
func (r *continuationCost) chooseFilters(ctx context.Context) ([]continuationFilter, error) {
	values, err := r.db.filterValues(ctx)
	if err != nil {
		return nil, err
	}
	largest := func(form string, values []string, query func(string) string) (string, error) {
		chosen, most := "", -1
		for _, value := range values {
			page, err := r.client.get(ctx, continuationIssues.Path+"?limit="+strconv.Itoa(continuationLimit)+"&"+query(value), "choose-"+form)
			if err != nil {
				return "", err
			}
			if page.Status != http.StatusOK {
				return "", fmt.Errorf("choose the %s filter: %s answered %s", form, query(value), page.answer())
			}
			if page.Total > most {
				chosen, most = value, page.Total
			}
		}
		if chosen == "" {
			return "", fmt.Errorf("choose the %s filter: no value to choose from", form)
		}
		return chosen, nil
	}
	level, err := largest("priority", []string{"0", "1", "2", "3"}, func(v string) string { return "priority=" + v })
	if err != nil {
		return nil, err
	}
	advances, err := largest("advances", values.Priorities, func(v string) string { return "advances=" + url.QueryEscape(v) })
	if err != nil {
		return nil, err
	}
	labelQuery := "label=" + url.QueryEscape(values.Label)
	filters := []continuationFilter{
		{Name: "open", Query: "open=true"},
		{Name: "label", Query: labelQuery, Value: values.Label},
		{Name: "priority", Query: "priority=" + level, Value: level},
		{Name: "priority-none", Query: "priority=none"},
		{Name: "priority-every", Query: "priority=0&priority=1&priority=2&priority=3&priority=none"},
		{Name: "priority-levels", Query: "priority=0&priority=1&priority=2&priority=3"},
		{Name: "advances", Query: "advances=" + url.QueryEscape(advances), Value: advances},
		{Name: "advances-every", Query: "advances=none&advances=any"},
		{Name: "advances-any", Query: "advances=any"},
	}
	for _, w := range []struct {
		key   string
		times []time.Time
	}{{"updated", values.Updated}, {"closed", values.Closed}} {
		for i, suffix := range []string{"", "50", "10"} {
			at := w.times[i].UTC().Format(time.RFC3339Nano)
			query := w.key + "_from=" + url.QueryEscape(at)
			filters = append(filters,
				continuationFilter{Name: w.key + suffix, Query: query, Value: at, windowed: true, windowAlone: true},
				continuationFilter{Name: w.key + suffix + "-label", Query: query + "&" + labelQuery, Value: at + ", " + values.Label, windowed: true})
		}
	}
	return append(filters, continuationFilter{Name: "route-no-holder", Query: "route_status=no_holder"}), nil
}

// filteredTarget is the target of a filtered group's first pages: list's path with the page's
// limit, sort, the filter's query and continuation=true.
func filteredTarget(list continuationList, sort string, filter continuationFilter) string {
	return list.Path + "?" + strings.Join([]string{"limit=" + strconv.Itoa(continuationLimit), "sort=" + sort, filter.Query, "continuation=true"}, "&")
}

// filteredPlan is one filtered group to send: its form, its target, the caller who reads it, and
// whether its filter holds a time window (continuationFilter.windowed).
type filteredPlan struct {
	form, target, caller string
	client               *continuationClient
	windowed             bool
}

// filteredGroups runs the filtered groups (the comment at the top of this file), each into
// summary.json as it ends: first the limited caller's counts, where the run has one, then every
// group of the run's caller, then the limited caller's.
func (r *continuationCost) filteredGroups(ctx context.Context) error {
	filters, err := r.chooseFilters(ctx)
	if err != nil {
		return err
	}
	r.summary.Filters = filters
	var plans []filteredPlan
	for _, list := range r.summary.Lists {
		for _, sort := range []string{"status", "rank"} {
			for _, filter := range filters {
				plans = append(plans, filteredPlan{continuationFilteredPrefix + list.Name + "-" + sort + "-" + filter.Name, filteredTarget(list.continuationList, sort, filter), r.summary.Caller, r.client, filter.windowed})
			}
		}
	}
	if r.limited != nil {
		everyone, err := r.client.get(ctx, continuationIssues.Path+"?limit="+strconv.Itoa(continuationLimit), "limited-count")
		if err != nil {
			return err
		}
		readable, err := r.limited.get(ctx, continuationIssues.Path+"?limit="+strconv.Itoa(continuationLimit), "limited-count")
		if err != nil {
			return err
		}
		if everyone.Status != http.StatusOK || readable.Status != http.StatusOK {
			return fmt.Errorf("count the limited caller's issues: %s answered %s, and %s answered %s", r.summary.Caller, everyone.answer(), r.summary.Limited.Caller, readable.answer())
		}
		r.summary.Limited.Readable, r.summary.Limited.Unreadable = readable.Total, everyone.Total-readable.Total
		if readable.Total >= everyone.Total-readable.Total {
			return fmt.Errorf("the limited caller %s may read %d issues and may not read %d: a caller who may read fewer than it may not is needed", r.summary.Limited.Caller, readable.Total, everyone.Total-readable.Total)
		}
		for _, filter := range filters {
			if filter.Name == "priority" || filter.Name == "priority-none" {
				plans = append(plans, filteredPlan{continuationFilteredPrefix + continuationLimitedList + "-" + filter.Name, filteredTarget(continuationIssues, "status", filter), r.summary.Limited.Caller, r.limited, false})
			}
		}
	}
	for _, p := range plans {
		if err := r.sendFilteredGroup(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// sendFilteredGroup sends p's continuationFilteredRequests first pages once the database is
// quiet, after a reading of the pages of issues, and keeps the group in summary.json.
func (r *continuationCost) sendFilteredGroup(ctx context.Context, p filteredPlan) error {
	if _, err := r.quiet(ctx, p.form); err != nil {
		return err
	}
	pages, err := r.db.issuesPages(ctx)
	if err != nil {
		return fmt.Errorf("before %s: %w", p.form, err)
	}
	g := continuationFilteredGroup{Form: p.form, Target: p.target, Caller: p.caller, Pages: pages}
	for range continuationFilteredRequests {
		page, err := p.client.get(ctx, p.target, p.form)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			g.Sent++
			g.Unanswered++
			if g.Unanswered == continuationFilteredUnanswered {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		g.Sent++
		if page.Status == http.StatusOK {
			g.Keys = max(g.Keys, page.Total)
			if !slices.Contains(g.Totals, page.Total) {
				g.Totals = append(g.Totals, page.Total)
			}
			switch {
			case page.Next != "":
				g.Continuations++
			case page.Total > continuationLimit:
				g.Unlinked++
			}
		}
	}
	slices.Sort(g.Totals)
	fmt.Printf("continuation-cost: %s: %d first pages, %d unanswered, %d made a continuation, %d answered more keys than a page and made none, totals %v\n",
		g.Form, g.Sent, g.Unanswered, g.Continuations, g.Unlinked, g.Totals)
	if p.windowed {
		if err := r.readPlainTotal(ctx, p, &g); err != nil {
			return err
		}
	}
	r.summary.FilteredGroups = append(r.summary.FilteredGroups, g)
	return r.writeSummary("filtered-" + p.form)
}

// windowDirtyGroups runs, for each time window alone whose group on the largest list in
// sort=status read at least half of the list's issues, one more filtered group of that window,
// form <its group's form>-dirty10, once a tenth of the pages of issues' heap are dirtied and with
// no vacuum (dirtyIssues): a window that keeps most of the list reads most of the heap, whose pages
// production's writes leave not all-visible between two autovacuums. Autovacuum goes back on
// issues after each group as the migration set it, also where the group failed, on a context that
// stays uncancelled.
func (r *continuationCost) windowDirtyGroups(ctx context.Context) error {
	half := r.summary.Lists[0].FirstTotal / 2
	for _, filter := range r.summary.Filters {
		form := continuationFilteredPrefix + continuationIssues.Name + "-status-" + filter.Name
		i := slices.IndexFunc(r.summary.FilteredGroups, func(g continuationFilteredGroup) bool { return g.Form == form })
		if !filter.windowAlone || i < 0 || r.summary.FilteredGroups[i].Keys < half {
			continue
		}
		phase := form + continuationDirtySuffix
		err := r.dirtyIssues(ctx, phase, nil)
		if err == nil {
			err = r.sendFilteredGroup(ctx, filteredPlan{phase, r.summary.FilteredGroups[i].Target, r.summary.Caller, r.client, true})
		}
		if _, rerr := r.statement(context.WithoutCancel(ctx), continuationAutovacuumResetStatement); rerr != nil {
			err = errors.Join(err, rerr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// addFilteredGroups adds to v a group of lines, by its form, for each filtered group of the run,
// taking its lines from those counted outside the groups. A group fails, whatever its list's size,
// where its lines do not account for the first pages it sent: each answered first page has exactly
// one line, and a first page the client gave up on at its two minutes has one or none, since the
// server writes a request's line when its handler ends, which can come after the client gave up and
// after the log was read; so a group's lines number from its answered first pages to all it sent,
// and the failure names both counts. A group fails where its first pages answered more than one
// total, naming each, and for each first page that answered more keys than a page and made no
// continuation. A group where any first page answered more keys than a page, or did not answer, is
// held to the read limits and fails for each first page that did not answer; any other is shown
// and judged by its total alone. A group with a first page answered another status than 200 fails,
// naming each status's count, whatever its list's size: a group refused whole reads no key, so its
// size would leave it unjudged. A group of a time window fails where the same request without
// continuation=true gave no total or another one than its first pages, whatever its list's size. v
// then passes only where every group it holds does.
func (v *continuationVerdict) addFilteredGroups(lines []accessLine, groups []continuationFilteredGroup) {
	byForm := map[string][]accessLine{}
	for _, l := range lines {
		if form, ok := strings.CutPrefix(l.UserAgent, continuationAgent); ok {
			byForm[form] = append(byForm[form], l)
		}
	}
	for _, fg := range groups {
		delete(v.Outside, fg.Form)
		delete(v.Outside, continuationPlainTotalPrefix+fg.Form)
		g := newContinuationGroup(fg.Form, byForm[fg.Form])
		answered := fg.Sent - fg.Unanswered
		if g.Lines < answered || g.Lines > fg.Sent {
			g.Failures = append(g.Failures, fmt.Sprintf("access lines: %d for its %d first pages sent, %d of them answered", g.Lines, fg.Sent, answered))
		}
		if len(fg.Totals) > 1 {
			totals := make([]string, len(fg.Totals))
			for i, total := range fg.Totals {
				totals[i] = strconv.Itoa(total)
			}
			g.Failures = append(g.Failures, fmt.Sprintf("its first pages answer %d totals: %s", len(fg.Totals), strings.Join(totals, ", ")))
		}
		if fg.Unlinked > 0 {
			g.Failures = append(g.Failures, fmt.Sprintf("%d of its first pages answered more keys than a page and made no continuation", fg.Unlinked))
		}
		if fg.judged() {
			g.judgeLatency()
			if fg.Unanswered > 0 {
				g.Failures = append(g.Failures, fmt.Sprintf("%d of its first pages did not answer within %s", fg.Unanswered, continuationClientTimeout))
			}
		}
		if refused := refusedAnswers(byForm[fg.Form]); refused != "" {
			g.Failures = append(g.Failures, refused)
		}
		switch {
		case fg.PlainUnread != "":
			g.Failures = append(g.Failures, "its request without continuation=true gave no total: "+fg.PlainUnread)
		case fg.PlainTotal != nil && *fg.PlainTotal != fg.Keys:
			g.Failures = append(g.Failures, fmt.Sprintf("its first pages answer a total of %d and the same request without continuation=true %d", fg.Keys, *fg.PlainTotal))
		}
		v.Groups = append(v.Groups, g)
	}
	v.settle()
}

// refusedAnswers names how many of a group's lines answered another status than 200, with the
// count of each status they answered, or "" where every one answered 200.
func refusedAnswers(lines []accessLine) string {
	counts := map[int]int{}
	refused := 0
	for _, l := range lines {
		if l.Status != http.StatusOK {
			counts[l.Status]++
			refused++
		}
	}
	if refused == 0 {
		return ""
	}
	var each []string
	for _, status := range slices.Sorted(maps.Keys(counts)) {
		each = append(each, fmt.Sprintf("%d of status %d", counts[status], status))
	}
	return fmt.Sprintf("%d of its %d first pages answered a status other than 200: %s", refused, len(lines), strings.Join(each, ", "))
}

// continuationPlainTotalPrefix begins the form of a window group's read of its request without
// continuation=true (readPlainTotal), so the judge counts that read in no group.
const continuationPlainTotalPrefix = "total-"

// readPlainTotal reads p's request once without continuation=true, right after its group, and
// keeps in g the total it answers, or why it answered none: a status other than 200, or no answer
// within the client's timeout.
func (r *continuationCost) readPlainTotal(ctx context.Context, p filteredPlan, g *continuationFilteredGroup) error {
	target, err := url.Parse(p.target)
	if err != nil {
		return fmt.Errorf("parse the target of %s: %w", p.form, err)
	}
	query := target.Query()
	query.Del("continuation")
	target.RawQuery = query.Encode()
	page, err := p.client.get(ctx, target.String(), continuationPlainTotalPrefix+p.form)
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		g.PlainUnread = fmt.Sprintf("no answer within %s", continuationClientTimeout)
	case err != nil:
		return err
	case page.Status != http.StatusOK:
		g.PlainUnread = "it answered " + page.answer()
	default:
		total := page.Total
		g.PlainTotal = &total
		fmt.Printf("continuation-cost: %s: %d keys without continuation=true\n", g.Form, total)
		return nil
	}
	fmt.Printf("continuation-cost: %s: without continuation=true no total: %s\n", g.Form, g.PlainUnread)
	return nil
}
