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

const (
	continuationFilteredRequests   = 50
	continuationFilteredUnanswered = 2
	continuationFilteredPrefix     = "filtered-"
	continuationLimitedList        = "limited"
)

type continuationFilter struct {
	Name     string `json:"name"`
	Query    string `json:"query"`
	Value    string `json:"value,omitempty"`
	windowed bool
}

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

func (g continuationFilteredGroup) judged() bool {
	return g.Keys > continuationLimit || g.Unanswered > 0
}

type continuationLimitedCaller struct {
	Caller     string `json:"caller"`
	Readable   int    `json:"readable"`
	Unreadable int    `json:"unreadable"`
}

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
				continuationFilter{Name: w.key + suffix, Query: query, Value: at, windowed: true},
				continuationFilter{Name: w.key + suffix + "-label", Query: query + "&" + labelQuery, Value: at + ", " + values.Label, windowed: true})
		}
	}
	return append(filters, continuationFilter{Name: "route-no-holder", Query: "route_status=no_holder"}), nil
}

func filteredTarget(list continuationList, sort string, filter continuationFilter) string {
	return list.Path + "?" + strings.Join([]string{"limit=" + strconv.Itoa(continuationLimit), "sort=" + sort, filter.Query, "continuation=true"}, "&")
}

type filteredPlan struct {
	form, target, caller string
	client               *continuationClient
	windowed             bool
}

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

func (r *continuationCost) windowDirtyGroups(ctx context.Context) error {
	total := r.summary.Lists[0].FirstTotal
	half := total/2 + total%2
	for _, filter := range r.summary.Filters {
		form := continuationFilteredPrefix + continuationIssues.Name + "-status-" + filter.Name
		i := slices.IndexFunc(r.summary.FilteredGroups, func(g continuationFilteredGroup) bool { return g.Form == form })
		if !filter.windowed || i < 0 || r.summary.FilteredGroups[i].Keys < half {
			continue
		}
		phase := form + continuationDirtySuffix
		err := r.dirtyIssues(ctx, phase, nil)
		if err == nil {
			err = r.sendFilteredGroup(ctx, filteredPlan{phase, r.summary.FilteredGroups[i].Target, r.summary.Caller, r.client, true})
		}
		if rerr := r.restore(ctx, continuationAutovacuumResetStatement); rerr != nil {
			err = errors.Join(err, rerr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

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

const continuationPlainTotalPrefix = "total-"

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
