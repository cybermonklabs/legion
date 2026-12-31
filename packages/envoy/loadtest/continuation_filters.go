package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	continuationFilteredPrefix = "filtered-"
	continuationLimitedList    = "limited"
	continuationRootList       = "root-project"
	continuationSmallLimit     = 50
	continuationPinnedLimit    = 5
	continuationNamedKeys      = 250
	continuationTitleWord      = "Cursor"
	continuationKeysLZ4        = "lz4"
)

type continuationFilter struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	Value string `json:"value,omitempty"`

	compared   bool
	dirtied    bool
	mayBeShort bool
	narrows    bool
	keepsTenth bool
	keepsAll   bool
}

func (f continuationFilter) with(other continuationFilter) continuationFilter {
	return continuationFilter{
		Name: f.Name + "-" + other.Name, Query: f.Query + "&" + other.Query,
		Value: strings.Trim(f.Value+", "+other.Value, ", "),
	}
}

type filteredPlan struct {
	form, target, caller string
	client               *continuationClient
	limit                int
	filter               continuationFilter
	listTotal            int
}

func filteredTarget(list continuationList, sort string, filter continuationFilter, limit int) string {
	query := []string{"limit=" + strconv.Itoa(limit), "sort=" + sort}
	if filter.Query != "" {
		query = append(query, filter.Query)
	}
	return list.Path + "?" + strings.Join(append(query, "continuation=true"), "&")
}

func filteredForm(list, sort, filter string) string {
	if reversed, ok := strings.CutPrefix(sort, "-"); ok {
		sort = reversed + "-desc"
	}
	return continuationFilteredPrefix + list + "-" + sort + "-" + filter
}

func (r *continuationCost) largestFilter(ctx context.Context, name string, values []string) (continuationFilter, error) {
	var chosen continuationFilter
	most := -1
	for _, value := range values {
		filter := continuationFilter{Name: name, Query: name + "=" + url.QueryEscape(value), Value: value}
		form := "choose-" + name
		page, err := r.client.get(ctx, continuationIssues.Path+"?limit="+strconv.Itoa(continuationLimit)+"&"+filter.Query, form)
		if err != nil {
			return chosen, err
		}
		if page.Status != http.StatusOK {
			return chosen, fmt.Errorf("choose the %s filter: %s answered %s", name, filter.Query, page.answer())
		}
		if err := newContinuationPageCheck(form, 0, continuationLimit, page.Total).hold(page); err != nil {
			return chosen, err
		}
		if page.Total > most {
			chosen, most = filter, page.Total
		}
	}
	if most < 0 {
		return chosen, fmt.Errorf("choose the %s filter: no value to choose from", name)
	}
	return chosen, nil
}

func windowFilter(key string, at time.Time) continuationFilter {
	value := at.UTC().Format(time.RFC3339Nano)
	return continuationFilter{Name: key, Query: key + "=" + url.QueryEscape(value), Value: value, compared: true}
}

func (r *continuationCost) planFilteredGroups(ctx context.Context) error {
	values, err := r.db.filterValues(ctx)
	if err != nil {
		return err
	}
	priority, err := r.largestFilter(ctx, "priority", []string{"0", "1", "2", "3"})
	if err != nil {
		return err
	}
	advances, err := r.largestFilter(ctx, "advances", values.Priorities)
	if err != nil {
		return err
	}
	label := continuationFilter{Name: "label", Query: "label=" + url.QueryEscape(values.Label), Value: values.Label}
	priorityNone := continuationFilter{Name: "priority-none", Query: "priority=none"}
	noHolder := continuationFilter{Name: "route-no-holder", Query: "route_status=no_holder"}
	pinned := continuationFilter{Name: "pinned", Query: "pinned=true"}
	ancestor := continuationFilter{Name: "ancestor", Query: "ancestor=" + url.QueryEscape(values.Subtree.Root), Value: values.Subtree.Root}
	named := continuationFilter{Name: "key", Query: url.Values{"key": values.Keys}.Encode(), Value: strconv.Itoa(len(values.Keys)) + " keys"}

	filters := []continuationFilter{
		{Name: "open", Query: "open=true"},
		label,
		priority,
		priorityNone,
		{Name: "priority-every", Query: "priority=0&priority=1&priority=2&priority=3&priority=none", keepsAll: true},
		{Name: "priority-levels", Query: "priority=0&priority=1&priority=2&priority=3"},
		advances,
		{Name: "advances-every", Query: "advances=none&advances=any", keepsAll: true},
		{Name: "advances-any", Query: "advances=any"},
	}
	for _, w := range []struct {
		name, key string
		times     []time.Time
	}{{"updated", "updated_from", values.Updated}, {"closed", "closed_from", values.Closed}} {
		for i, suffix := range []string{"", "50", "10"} {
			window := windowFilter(w.key, w.times[i])
			window.Name = w.name + suffix
			labelled := window.with(label)
			window.dirtied, labelled.compared, labelled.dirtied = true, true, true
			filters = append(filters, window, labelled)
		}
	}
	own := advances.with(continuationFilter{Name: "own", Query: "own=true"})
	updatedTo, closedTo := windowFilter("updated_to", values.Updated[1]), windowFilter("closed_to", values.ClosedMedian)
	updatedTo.Name, closedTo.Name = "updated-to", "closed-to"
	filters = append(filters, noHolder, updatedTo, closedTo, own,
		continuationFilter{Name: "q", Query: "q=" + url.QueryEscape(r.titleWord), Value: r.titleWord, keepsTenth: true},
		continuationFilter{Name: "open-asks", Query: "open_asks=true"},
		continuationFilter{Name: "unread", Query: "unread=true", narrows: true},
		continuationFilter{Name: "claim-takeable", Query: "claim=takeable"},
		continuationFilter{Name: "claim-unclaimed", Query: "claim=unclaimed", narrows: true},
		continuationFilter{Name: "roots", Query: "roots=true"})

	plan := func(list continuationList, sort string, filter continuationFilter, limit, listTotal int) {
		r.plans = append(r.plans, filteredPlan{
			form: filteredForm(list.Name, sort, filter.Name), target: filteredTarget(list, sort, filter, limit),
			caller: r.summary.Caller, client: r.client, limit: limit, filter: filter, listTotal: listTotal,
		})
		if !slices.ContainsFunc(r.summary.Filters, func(f continuationFilter) bool { return f.Name == filter.Name }) {
			r.summary.Filters = append(r.summary.Filters, filter)
		}
	}
	for _, list := range r.summary.Lists {
		for _, sort := range []string{"status", "rank"} {
			for _, filter := range filters {
				filter.mayBeShort = filter.Name == noHolder.Name && list.Name != continuationIssues.Name
				plan(list.continuationList, sort, filter, continuationLimit, list.FirstTotal)
			}
		}
		for _, sort := range []string{"-status", "-rank"} {
			plan(list.continuationList, sort, continuationFilter{Name: "unfiltered", keepsAll: true}, continuationLimit, list.FirstTotal)
		}
	}
	rootProject := newContinuationProjectList(values.Subtree.Project)
	rootProject.Name = continuationRootList
	for _, list := range []continuationList{continuationIssues, rootProject} {
		for _, sort := range []string{"status", "rank"} {
			plan(list, sort, ancestor, continuationLimit, 0)
		}
	}
	plan(continuationIssues, "status", named, continuationSmallLimit, 0)
	for _, paired := range []struct {
		filter continuationFilter
		limit  int
	}{
		{noHolder.with(priority), continuationSmallLimit}, {noHolder.with(advances), continuationSmallLimit},
		{pinned.with(priority), continuationPinnedLimit}, {pinned.with(advances), continuationPinnedLimit},
		{ancestor.with(priority), continuationLimit}, {ancestor.with(advances), continuationLimit},
	} {
		paired.filter.compared = true
		plan(continuationIssues, "status", paired.filter, paired.limit, 0)
	}
	if r.limited == nil {
		return nil
	}
	if err := r.countLimitedCaller(ctx); err != nil {
		return err
	}
	for _, filter := range []continuationFilter{priority, priorityNone} {
		r.plans = append(r.plans, filteredPlan{
			form: continuationFilteredPrefix + continuationLimitedList + "-" + filter.Name, target: filteredTarget(continuationIssues, "status", filter, continuationLimit),
			caller: r.summary.Limited.Caller, client: r.limited, limit: continuationLimit, filter: filter,
		})
	}
	return nil
}

func (r *continuationCost) countLimitedCaller(ctx context.Context) error {
	const form = "limited-count"
	target := continuationIssues.Path + "?limit=" + strconv.Itoa(continuationLimit)
	everyone, err := r.client.get(ctx, target, form)
	if err != nil {
		return err
	}
	readable, err := r.limited.get(ctx, target, form)
	if err != nil {
		return err
	}
	if everyone.Status != http.StatusOK || readable.Status != http.StatusOK {
		return fmt.Errorf("count the limited caller's issues: %s answered %s, and %s answered %s", r.summary.Caller, everyone.answer(), r.summary.Limited.Caller, readable.answer())
	}
	for i, page := range []continuationPage{everyone, readable} {
		if err := newContinuationPageCheck(form, 0, continuationLimit, r.summary.Lists[i].FirstTotal).hold(page); err != nil {
			return err
		}
	}
	r.summary.Limited.Readable, r.summary.Limited.Unreadable = readable.Total, everyone.Total-readable.Total
	if readable.Total >= everyone.Total-readable.Total {
		return fmt.Errorf("the limited caller %s may read %d issues and may not read %d: a caller who may read fewer than it may not is needed", r.summary.Limited.Caller, readable.Total, everyone.Total-readable.Total)
	}
	return nil
}

type continuationCounted struct {
	Form  string `json:"form"`
	Keys  int    `json:"keys"`
	Limit int    `json:"limit"`
}

func (r *continuationCost) countFilteredGroups(ctx context.Context) error {
	var short, refused []string
	for _, p := range r.plans {
		target, err := withoutContinuation(p.target)
		if err != nil {
			return err
		}
		form := "count-" + p.form
		page, err := p.client.get(ctx, target, form)
		if err != nil {
			return err
		}
		if page.Status != http.StatusOK {
			return fmt.Errorf("count the keys of %s: it answered %s", p.form, page.answer())
		}
		total := page.Total
		if p.filter.keepsAll {
			total = p.listTotal
		}
		if err := newContinuationPageCheck(form, 0, p.limit, total).hold(page); err != nil {
			return err
		}
		r.summary.Counted = append(r.summary.Counted, continuationCounted{Form: p.form, Keys: page.Total, Limit: p.limit})
		fmt.Printf("continuation-cost: %s holds %d keys at limit %d\n", p.form, page.Total, p.limit)
		if page.Total <= p.limit && !p.filter.mayBeShort {
			short = append(short, fmt.Sprintf("%s holds %d keys, no more than its limit of %d", p.form, page.Total, p.limit))
		}
		if p.filter.narrows && page.Total >= p.listTotal {
			refused = append(refused, fmt.Sprintf("%s holds %d keys, no fewer than the %d of its list with no filter", p.form, page.Total, p.listTotal))
		}
		if p.filter.keepsTenth && page.Total*10 < p.listTotal {
			refused = append(refused, fmt.Sprintf("%s holds %d keys, fewer than one in ten of the %d of its list with no filter", p.form, page.Total, p.listTotal))
		}
	}
	if r.summary.ExpectTotal > 0 {
		refused = slices.Concat(short, refused)
	} else {
		r.summary.Short = short
	}
	if len(refused) > 0 {
		return fmt.Errorf("the filtered groups would not time what they are for: %s", strings.Join(refused, "; "))
	}
	return nil
}

func withoutContinuation(target string) (string, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return "", fmt.Errorf("parse the target of a filtered group: %w", err)
	}
	query := parsed.Query()
	query.Del("continuation")
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func (r *continuationCost) requireLZ4Keys(ctx context.Context) error {
	compression, err := r.db.keysCompression(ctx)
	if err != nil {
		return err
	}
	r.summary.KeysCompression = compression
	fmt.Printf("continuation-cost: %s.keys is compressed by %s\n", keysTable, compression)
	if compression != continuationKeysLZ4 {
		return fmt.Errorf("%s.keys is compressed by %s, not %s, so the run would time another write of the first pages", keysTable, compression, continuationKeysLZ4)
	}
	return nil
}
