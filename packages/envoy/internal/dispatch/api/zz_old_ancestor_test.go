package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func zzOldAncestorFilter(t *testing.T, member bool) {
	ctx := t.Context()
	roster := &fakeRoster{}
	handler, database := routeStatusServer(t, roster)

	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}

	const link33 = "PA-99933"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ($1, 'PA', 99933, 'Link 33 past depth cap', 'todo', $2, '{"kind":"user","id":"person-0"}', 'z')
	`, link33, corpus.ChainEnd); err != nil {
		t.Fatalf("insert 33rd chain link: %v", err)
	}

	sees := map[string]func(storedIssueMeta) bool{
		corpus.Member:   readerSees(t, database, corpus, corpus.Member),
		corpus.Outsider: readerSees(t, database, corpus, corpus.Outsider),
	}

	issues := loadStoredIssues(t, database)
	rootSubtree := oracleReadableSubtree(issues, corpus.Root, sees[corpus.Outsider])
	var liveRouteIssue, noHolderRouteIssue string
	var sampleStatus, sampleLabel string
	for _, k := range slices.Sorted(maps.Keys(rootSubtree)) {
		m := issues[k]
		if m.Project == corpus.PublicProject && m.ClosedAt == nil {
			if liveRouteIssue == "" {
				liveRouteIssue = k
			} else if noHolderRouteIssue == "" {
				noHolderRouteIssue = k
			}
			if sampleStatus == "" {
				sampleStatus = m.Status
			}
			if sampleLabel == "" && len(m.Labels) > 0 {
				sampleLabel = m.Labels[0]
			}
		}
	}
	if liveRouteIssue == "" || noHolderRouteIssue == "" {
		t.Fatalf("AccessTree did not provide two open PA descendants under %s that the outsider reaches", corpus.Root)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:v2-test-live' where key = $1`, liveRouteIssue); err != nil {
		t.Fatalf("set live route on %s: %v", liveRouteIssue, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:v2-test-dead' where key = $1`, noHolderRouteIssue); err != nil {
		t.Fatalf("set dead route on %s: %v", noHolderRouteIssue, err)
	}
	roster.set("ses_v2_live_holder", "v2-test-live")

	issues = loadStoredIssues(t, database)
	blockers := loadIssueBlockers(t, database)
	stated := loadIssueAdvances(t, database)

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}

	checkOracle := func(t *testing.T, label, login, baseTarget, anchor string, filterFn func(storedIssueMeta) bool) []v2IssueListTestItem {
		t.Helper()
		sub := oracleReadableSubtree(issues, anchor, sees[login])
		var want []storedIssueMeta
		for k := range sub {
			m := issues[k]
			if filterFn != nil && !filterFn(m) {
				continue
			}
			want = append(want, m)
		}
		slices.SortFunc(want, oracleCompareIssues)

		got, total := fetchAllV2IssuePages(t, asBrowser(login), baseTarget, 50)
		if total != len(want) {
			t.Fatalf("%s (%s): total=%d, want %d", label, login, total, len(want))
		}
		for i, item := range got {
			if item.Key == anchor {
				t.Fatalf("%s (%s): anchor %s appeared in results", label, login, anchor)
			}
			if item.Key != want[i].Key {
				t.Fatalf("%s (%s): item[%d].Key=%s, want %s (got %d items, want %d)", label, login, i, item.Key, want[i].Key, len(got), len(want))
			}
			switch {
			case want[i].LastEventID == nil && item.LastEventID != nil:
				t.Errorf("%s (%s): item %s last_event_id=%d, want null", label, login, item.Key, *item.LastEventID)
			case want[i].LastEventID != nil && (item.LastEventID == nil || *item.LastEventID != *want[i].LastEventID):
				t.Errorf("%s (%s): item %s last_event_id=%v, want %d", label, login, item.Key, item.LastEventID, *want[i].LastEventID)
			}
		}
		checkReadableFields(t, label+" ("+login+")", got, issues, blockers, stated, sees[login])
		return got
	}
	find := func(items []v2IssueListTestItem, key string) (v2IssueListTestItem, bool) {
		at := slices.IndexFunc(items, func(item v2IssueListTestItem) bool { return item.Key == key })
		if at < 0 {
			return v2IssueListTestItem{}, false
		}
		return items[at], true
	}
	type wholeRead struct {
		login, target string
		cursor        int64
	}
	wholes := struct {
		sync.Mutex
		held map[wholeRead][]v2IssueListTestItem
	}{held: map[wholeRead][]v2IssueListTestItem{}}
	readWhole := func(t *testing.T, label, login, target string, cursor int64) []v2IssueListTestItem {
		t.Helper()
		wholes.Lock()
		items, sent := wholes.held[wholeRead{login, target, cursor}]
		wholes.Unlock()
		if sent {
			return items
		}
		if cursor >= 0 {
			items, _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
				return decodeChangedAfterPage(t, asBrowser(login)(target))
			}, withQuery(target, "limit=250"), cursor)
		} else {
			items, _ = fetchAllV2IssuePages(t, asBrowser(login), target, 250)
		}
		checkReadableFields(t, label+" ("+login+")", items, issues, blockers, stated, sees[login])
		wholes.Lock()
		wholes.held[wholeRead{login, target, cursor}] = items
		wholes.Unlock()
		return items
	}
	priorityOf := func(key string) string {
		priority := issues[key].Priority
		if priority == nil {
			t.Fatalf("%s holds no priority of its own, which the corpus says it does", key)
		}
		return strconv.Itoa(int(*priority))
	}
	before := func(key string) int64 {
		last := issues[key].LastEventID
		if last == nil {
			t.Fatalf("%s has no event to read changed_after below", key)
		}
		return *last - 1
	}
	type priorityText struct {
		name, target string
		cursor       int64
	}
	requirePriorityFilters := func(t *testing.T, login, key, level string, texts []priorityText) {
		t.Helper()
		if priority, _ := oracleReadablePriority(issues, key, sees[login]); cutChainLevel(priority) != level {
			t.Fatalf("the oracle reads %s's resolved_priority as %s to %s, want %s", key, cutChainLevel(priority), login, level)
		}
		for _, text := range texts {
			for _, filter := range []string{level, "none"} {
				want := filter == level
				label := text.name + " with priority=" + filter
				_, got := find(readWhole(t, label, login, withQuery(text.target, "priority="+filter), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it resolves %s to priority %s)", label, login, key, got, want, key, level)
				}
			}
		}
	}
	requireResolved := func(t *testing.T, label, key string, item v2IssueListTestItem, found bool, level, from string) {
		t.Helper()
		got := "none"
		if item.ResolvedPriority != nil {
			got = strconv.Itoa(*item.ResolvedPriority)
		}
		if !found || got != level || deref(item.PriorityFrom) != from {
			t.Errorf("%s: %s found %v with resolved_priority %s from %q, want %s from %q", label, key, found, got, deref(item.PriorityFrom), level, from)
		}
	}
	requireAdvancesFilters := func(t *testing.T, login, key string, ownOnly bool, filters []string, texts []priorityText) {
		t.Helper()
		own, inherited := oracleReadableAdvances(issues, stated, key, sees[login])
		for _, text := range texts {
			for _, filter := range filters {
				query := "advances=" + filter
				if ownOnly {
					query += "&own=true"
				}
				want := oracleMatchesAdvances(filter, ownOnly, own, inherited)
				label := text.name + " with " + query
				_, got := find(readWhole(t, label, login, withQuery(text.target, query), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it reads %s to advance %v and inherit %v)", label, login, key, got, want, key, own, inherited)
				}
			}
		}
	}
	requireEntries := func(t *testing.T, label, login, target, key string, want ...string) {
		t.Helper()
		item, found := find(readWhole(t, label, login, target, -1), key)
		got := make([]string, len(item.Advances))
		for i, entry := range item.Advances {
			got[i] = entry.ID + ":" + strconv.FormatBool(entry.Inherited)
		}
		if !found || !slices.Equal(got, want) {
			t.Errorf("%s as %s: %s found %v with advances %v, want %v", label, login, key, found, got, want)
		}
	}

	reader := struct{ name, login string }{"outsider", corpus.Outsider}
	if member {
		reader.name, reader.login = "member", corpus.Member
	}
	routes := []struct {
		name, path string
		keep       func(storedIssueMeta) bool
	}{
		{"every project", "/api/v2/issues", nil},
		{"project PA", "/api/v2/projects/" + corpus.PublicProject + "/issues", func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject }},
	}

	run, wait := sideBySide(t)
	run("root/"+reader.name, func(t *testing.T) {
		checkOracle(t, "all-projects root", reader.login, "/api/v2/issues?ancestor="+corpus.Root, corpus.Root, nil)
		checkOracle(t, "project PA root", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
			func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
	})

	run("three-below-root/"+reader.name, func(t *testing.T) {
		checkOracle(t, "all-projects 3-below", reader.login, "/api/v2/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot, nil)
		checkOracle(t, "project PA 3-below", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot,
			func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
	})

	run("leaf/"+reader.name, func(t *testing.T) {
		for _, route := range []string{"/api/v2/issues?ancestor=" + corpus.Leaf, "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.Leaf} {
			got := checkOracle(t, "leaf "+route, reader.login, route, corpus.Leaf, nil)
			if len(got) != 0 {
				t.Fatalf("%s (%s): leaf returned %d items, want 0", route, reader.name, len(got))
			}
		}
	})

	run("missing-key/"+reader.name, func(t *testing.T) {
		for _, route := range []string{"/api/v2/issues?ancestor=NOPE-999", "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=NOPE-999"} {
			got := checkOracle(t, "missing "+route, reader.login, route, "NOPE-999", nil)
			if len(got) != 0 {
				t.Fatalf("%s (%s): missing key returned %d items, want 0", route, reader.name, len(got))
			}
		}
	})

	run("hidden-middle/"+reader.name, func(t *testing.T) {
		for _, route := range routes {
			got := checkOracle(t, route.name+" ancestor of the hidden middle's parent", reader.login,
				route.path+"?ancestor="+corpus.AboveHidden, corpus.AboveHidden, route.keep)
			g2, found := find(got, corpus.VisibleChild)
			switch {
			case member && (!found || g2.Parent == nil || *g2.Parent != corpus.HiddenMiddle):
				t.Errorf("%s ancestor=%s as the member: %s found %v with parent %v, want it under %s", route.name, corpus.AboveHidden, corpus.VisibleChild, found, g2.Parent, corpus.HiddenMiddle)
			case !member && found:
				t.Errorf("%s ancestor=%s as the outsider answered %s, which hangs under the hidden %s", route.name, corpus.AboveHidden, corpus.VisibleChild, corpus.HiddenMiddle)
			}

			for _, target := range []string{route.path, route.path + "?key=" + corpus.VisibleChild} {
				g2, found := find(readWhole(t, target, reader.login, target, -1), corpus.VisibleChild)
				if !found {
					t.Fatalf("%s as %s did not answer %s", target, reader.name, corpus.VisibleChild)
				}
				if !member && g2.Parent != nil {
					t.Errorf("%s as the outsider answered %s with parent %s, which it may not read", target, corpus.VisibleChild, *g2.Parent)
				}
			}

			for _, filter := range []string{"parent", "ancestor"} {
				hidden := asBrowser(reader.login)(route.path + "?" + filter + "=" + corpus.HiddenMiddle)
				missing := asBrowser(reader.login)(route.path + "?" + filter + "=NOPE-999")
				page := decodeV2IssueListPage(t, hidden)
				if !member {
					if page.Total == nil || *page.Total != 0 || len(page.Items) != 0 || hidden.Body.String() != missing.Body.String() {
						t.Errorf("%s %s=%s as the outsider answered %s, want what %s=NOPE-999 answers: %s",
							route.name, filter, corpus.HiddenMiddle, hidden.Body.String(), filter, missing.Body.String())
					}
					continue
				}
				if _, found := find(page.Items, corpus.VisibleChild); !found {
					t.Errorf("%s %s=%s as the member did not answer %s", route.name, filter, corpus.HiddenMiddle, corpus.VisibleChild)
				}
			}
			if member {
				checkOracle(t, route.name+" ancestor of the hidden middle", reader.login, route.path+"?ancestor="+corpus.HiddenMiddle, corpus.HiddenMiddle, route.keep)
			}
		}
	})

	run("no-row-names-or-counts-the-hidden-middle/"+reader.name, func(t *testing.T) {
		for _, route := range routes {
			keys := url.Values{"key": {corpus.AboveHidden, corpus.VisibleChild, corpus.BlockedByHidden, corpus.BlockedThrice}}.Encode()
			items := readWhole(t, route.name+" key= of the rows beside the hidden middle", reader.login, route.path+"?"+keys, -1)
			byKey := map[string]v2IssueListTestItem{}
			for _, item := range items {
				byKey[item.Key] = item
			}
			if len(byKey) != 4 {
				t.Fatalf("%s key=%s as %s answered %d issues, want 4", route.name, keys, reader.name, len(byKey))
			}
			children := 0
			for _, m := range issues {
				if m.Parent != nil && *m.Parent == corpus.AboveHidden && m.Project != corpus.PrivateProject {
					children++
				}
			}
			counted := 0
			if progress := byKey[corpus.AboveHidden].Progress.Children; progress != nil {
				counted = progress.Total
			}
			wantBlocked, wantThrice := []string{}, slices.Sorted(slices.Values([]string{corpus.AboveHidden, corpus.PriorityTop}))
			wantPriority, wantFrom := priorityOf(corpus.HiddenMiddle), "null"
			if member {
				children++
				wantBlocked = []string{corpus.HiddenMiddle}
				wantThrice = slices.Sorted(slices.Values([]string{corpus.HiddenMiddle, corpus.AboveHidden, corpus.PriorityTop}))
				wantFrom = corpus.HiddenMiddle
			}
			if counted != children {
				t.Errorf("%s as %s: %s counts %d children, want %d", route.name, reader.name, corpus.AboveHidden, counted, children)
			}
			for _, blocked := range []struct {
				key  string
				want []string
			}{{corpus.BlockedByHidden, wantBlocked}, {corpus.BlockedThrice, wantThrice}} {
				item := byKey[blocked.key]
				if !slices.Equal(slices.Sorted(slices.Values(item.BlockedBy)), blocked.want) || !slices.Equal(slices.Sorted(slices.Values(item.Needs)), blocked.want) {
					t.Errorf("%s as %s: %s answers blocked_by %v and needs %v, want %v", route.name, reader.name, blocked.key, item.BlockedBy, item.Needs, blocked.want)
				}
			}
			g2 := byKey[corpus.VisibleChild]
			gotPriority, gotFrom := "null", "null"
			if g2.ResolvedPriority != nil {
				gotPriority = strconv.Itoa(*g2.ResolvedPriority)
			}
			if g2.PriorityFrom != nil {
				gotFrom = *g2.PriorityFrom
			}
			if gotPriority != wantPriority || gotFrom != wantFrom {
				t.Errorf("%s as %s: %s answers resolved_priority %s from %s, want %s from %s", route.name, reader.name, corpus.VisibleChild, gotPriority, gotFrom, wantPriority, wantFrom)
			}
		}
	})

	run("priority-through-the-hidden-middle/"+reader.name, func(t *testing.T) {
		level := priorityOf(corpus.HiddenMiddle)
		for _, route := range routes {
			texts := []priorityText{
				{route.name + " plain list", route.path, -1},
				{route.name + " key=" + corpus.VisibleChild, route.path + "?key=" + corpus.VisibleChild, -1},
				{route.name + " changed_after below " + corpus.VisibleChild, route.path, before(corpus.VisibleChild)},
			}
			if member {
				texts = append(texts, priorityText{route.name + " ancestor=" + corpus.AboveHidden, route.path + "?ancestor=" + corpus.AboveHidden, -1})
			}
			requirePriorityFilters(t, reader.login, corpus.VisibleChild, level, texts)
			requirePriorityFilters(t, reader.login, corpus.VisibleGrandchild, level, []priorityText{
				{route.name + " ancestor=" + corpus.VisibleChild, route.path + "?ancestor=" + corpus.VisibleChild, -1},
			})
			h1, found := find(checkOracle(t, route.name+" ancestor of the visible child", reader.login,
				route.path+"?ancestor="+corpus.VisibleChild, corpus.VisibleChild, route.keep), corpus.VisibleGrandchild)
			wantFrom := ""
			if member {
				wantFrom = corpus.HiddenMiddle
			}
			requireResolved(t, route.name+" ancestor="+corpus.VisibleChild+" as "+reader.name, corpus.VisibleGrandchild, h1, found, level, wantFrom)
		}
	})

	run("priority-past-the-hidden-link/"+reader.name, func(t *testing.T) {
		level := priorityOf(corpus.PriorityTop)
		for _, route := range routes {
			texts := []priorityText{
				{route.name + " plain list", route.path, -1},
				{route.name + " key=" + corpus.BelowHiddenLink, route.path + "?key=" + corpus.BelowHiddenLink, -1},
				{route.name + " changed_after below " + corpus.BelowHiddenLink, route.path, before(corpus.BelowHiddenLink)},
			}
			if member {
				texts = append(texts, priorityText{route.name + " ancestor=" + corpus.PriorityTop, route.path + "?ancestor=" + corpus.PriorityTop, -1})
			}
			requirePriorityFilters(t, reader.login, corpus.BelowHiddenLink, level, texts)
			requirePriorityFilters(t, reader.login, corpus.UnderBelowHiddenLink, level, []priorityText{
				{route.name + " ancestor=" + corpus.BelowHiddenLink, route.path + "?ancestor=" + corpus.BelowHiddenLink, -1},
			})
			e5, found := find(readWhole(t, route.name+" key="+corpus.BelowHiddenLink, reader.login, route.path+"?key="+corpus.BelowHiddenLink, -1), corpus.BelowHiddenLink)
			wantParent := ""
			if member {
				wantParent = corpus.HiddenLink
			}
			if gotParent := deref(e5.Parent); gotParent != wantParent {
				t.Errorf("%s key=%s as %s: found %v with parent %q, want parent %q",
					route.name, corpus.BelowHiddenLink, reader.name, found, gotParent, wantParent)
			}
			requireResolved(t, route.name+" key="+corpus.BelowHiddenLink+" as "+reader.name, corpus.BelowHiddenLink, e5, found, level, corpus.PriorityTop)
			f6, found := find(checkOracle(t, route.name+" ancestor of the link below the hidden one", reader.login,
				route.path+"?ancestor="+corpus.BelowHiddenLink, corpus.BelowHiddenLink, route.keep), corpus.UnderBelowHiddenLink)
			requireResolved(t, route.name+" ancestor="+corpus.BelowHiddenLink+" as "+reader.name, corpus.UnderBelowHiddenLink, f6, found, level, corpus.PriorityTop)
		}
	})

	run("advances-through-a-hidden-issue/"+reader.name, func(t *testing.T) {
		for _, route := range routes {
			for _, row := range []struct {
				key, anchor, below string
				entries, filters   []string
			}{
				{corpus.VisibleChild, corpus.AboveHidden, corpus.VisibleGrandchild, []string{"access-01:true"}, []string{"access-01", "none"}},
				{corpus.BelowHiddenLink, corpus.PriorityTop, corpus.UnderBelowHiddenLink, []string{"access-01:true", "access-03:true"}, []string{"access-01", "access-03", "none"}},
			} {
				want := []string{}
				if member {
					want = row.entries
				}
				texts := []priorityText{
					{route.name + " plain list", route.path, -1},
					{route.name + " key=" + row.key, route.path + "?key=" + row.key, -1},
					{route.name + " changed_after below " + row.key, route.path, before(row.key)},
				}
				if member {
					texts = append(texts, priorityText{route.name + " ancestor=" + row.anchor, route.path + "?ancestor=" + row.anchor, -1})
				}
				requireAdvancesFilters(t, reader.login, row.key, false, row.filters, texts)
				requireEntries(t, route.name+" key="+row.key, reader.login, route.path+"?key="+row.key, row.key, want...)
				under := []priorityText{{route.name + " ancestor=" + row.key, route.path + "?ancestor=" + row.key, -1}}
				requireAdvancesFilters(t, reader.login, row.below, false, row.filters, under)
				requireEntries(t, under[0].name, reader.login, under[0].target, row.below, want...)
			}
			texts := []priorityText{
				{route.name + " plain list", route.path, -1},
				{route.name + " key=" + corpus.RestatingChild, route.path + "?key=" + corpus.RestatingChild, -1},
				{route.name + " changed_after below " + corpus.RestatingChild, route.path, before(corpus.RestatingChild)},
			}
			if member {
				texts = append(texts, priorityText{route.name + " ancestor=" + corpus.PriorityTop, route.path + "?ancestor=" + corpus.PriorityTop, -1})
			}
			own, inherited := oracleReadableAdvances(issues, stated, corpus.RestatingChild, sees[reader.login])
			if originates := oracleMatchesAdvances("access-01", true, own, inherited); originates == member {
				t.Fatalf("the oracle reads %s to originate access-01 for the %s: %v, which the corpus does not say", corpus.RestatingChild, reader.name, originates)
			}
			requireAdvancesFilters(t, reader.login, corpus.RestatingChild, true, []string{"access-01"}, texts)
		}
	})

	run("stated-below-a-hidden-issue/"+reader.name, func(t *testing.T) {
		want := []string{"access-02:true"}
		if member {
			want = []string{"access-01:true", "access-02:true"}
		}
		level := priorityOf(corpus.StatingChild)
		for _, route := range routes {
			texts := []priorityText{
				{route.name + " plain list", route.path, -1},
				{route.name + " key=" + corpus.BelowStatingChild, route.path + "?key=" + corpus.BelowStatingChild, -1},
				{route.name + " ancestor=" + corpus.StatingChild, route.path + "?ancestor=" + corpus.StatingChild, -1},
			}
			for _, text := range texts {
				requireEntries(t, text.name, reader.login, text.target, corpus.BelowStatingChild, want...)
				h3, _ := find(readWhole(t, text.name, reader.login, text.target, -1), corpus.BelowStatingChild)
				if h3.ResolvedPriority == nil || strconv.Itoa(*h3.ResolvedPriority) != level || h3.PriorityFrom == nil || *h3.PriorityFrom != corpus.StatingChild {
					t.Errorf("%s as %s: %s answers resolved_priority %v from %v, want %s from %s",
						text.name, reader.name, corpus.BelowStatingChild, h3.ResolvedPriority, h3.PriorityFrom, level, corpus.StatingChild)
				}
			}
			requireAdvancesFilters(t, reader.login, corpus.BelowStatingChild, false, []string{"access-01", "access-02", "none"}, texts)
			requirePriorityFilters(t, reader.login, corpus.BelowStatingChild, level, texts)
		}
	})

	run("cross-project-through-PB-on-PA-route/"+reader.name, func(t *testing.T) {
		got := checkOracle(t, "PA route through PB", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
			func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
		if _, found := find(got, corpus.VisibleChild); found != member {
			t.Fatalf("%s: PA route ancestor=%s answered PA child %s under PB parent %s: %v, want %v",
				reader.name, corpus.Root, corpus.VisibleChild, corpus.HiddenMiddle, found, member)
		}
	})

	run("depth-cap-32/"+reader.name, func(t *testing.T) {
		got := checkOracle(t, "chain cap", reader.login, "/api/v2/issues?ancestor="+corpus.ChainTop, corpus.ChainTop, nil)
		if !slices.ContainsFunc(got, func(it v2IssueListTestItem) bool { return it.Key == corpus.ChainEnd }) {
			t.Fatalf("%s: 32nd link %s missing from ancestor=%s", reader.name, corpus.ChainEnd, corpus.ChainTop)
		}
		if slices.ContainsFunc(got, func(it v2IssueListTestItem) bool { return it.Key == link33 }) {
			t.Fatalf("%s: 33rd link %s must not be answered by ancestor=%s", reader.name, link33, corpus.ChainTop)
		}
	})

	run("combined-filters/"+reader.name, func(t *testing.T) {
		checkOracle(t, "status", reader.login,
			"/api/v2/issues?ancestor="+corpus.Root+"&status="+url.QueryEscape(sampleStatus),
			corpus.Root, func(m storedIssueMeta) bool { return m.Status == sampleStatus })
		if sampleLabel != "" {
			checkOracle(t, "label", reader.login,
				"/api/v2/issues?ancestor="+corpus.Root+"&label="+url.QueryEscape(sampleLabel),
				corpus.Root, func(m storedIssueMeta) bool { return oracleHasLabel(m.Labels, sampleLabel) })
		}
		checkOracle(t, "priority=1", reader.login,
			"/api/v2/issues?ancestor="+corpus.Root+"&priority=1",
			corpus.Root, func(m storedIssueMeta) bool {
				p, _ := oracleReadablePriority(issues, m.Key, sees[reader.login])
				return p != nil && *p == 1
			})
		q := url.Values{
			"ancestor": {corpus.Root},
			"key":      {corpus.VisibleChild, corpus.HiddenMiddle, corpus.ChainTop, "NOPE-999"},
		}
		wantKeys := map[string]bool{corpus.VisibleChild: true, corpus.HiddenMiddle: true}
		checkOracle(t, "ancestor+key", reader.login, "/api/v2/issues?"+q.Encode(), corpus.Root,
			func(m storedIssueMeta) bool { return wantKeys[m.Key] })
	})

	run("route_status/"+reader.name, func(t *testing.T) {
		gotLive, totalLive := fetchAllV2IssuePages(t, asBrowser(reader.login),
			"/api/v2/issues?ancestor="+corpus.Root+"&route_status=live", 50)
		if totalLive != 1 || len(gotLive) != 1 || gotLive[0].Key != liveRouteIssue {
			t.Fatalf("%s: ancestor+route_status=live got %d (total=%d), want [%s]", reader.name, len(gotLive), totalLive, liveRouteIssue)
		}
		gotDead, totalDead := fetchAllV2IssuePages(t, asBrowser(reader.login),
			"/api/v2/issues?ancestor="+corpus.Root+"&route_status=no_holder", 1)
		if !slices.ContainsFunc(gotDead, func(it v2IssueListTestItem) bool { return it.Key == noHolderRouteIssue }) {
			t.Fatalf("%s: ancestor+route_status=no_holder (total=%d) missed %s", reader.name, totalDead, noHolderRouteIssue)
		}
		if slices.ContainsFunc(gotDead, func(it v2IssueListTestItem) bool { return it.Key == liveRouteIssue }) {
			t.Fatalf("%s: ancestor+route_status=no_holder included live issue %s", reader.name, liveRouteIssue)
		}
		checkReadableFields(t, "route_status ("+reader.login+")", slices.Concat(gotLive, gotDead), issues, blockers, stated, sees[reader.login])
	})
	wait()

	if !member {
		return
	}
	t.Run("reparent-moves-branch-out", func(t *testing.T) {
		var movedChild string
		for _, k := range slices.Sorted(maps.Keys(issues)) {
			m := issues[k]
			if m.Parent != nil && *m.Parent == corpus.ThreeBelowRoot && m.Project == corpus.PublicProject && m.ClosedAt == nil {
				movedChild = k
				break
			}
		}
		if movedChild == "" {
			cResp := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch to move out", "parent": corpus.ThreeBelowRoot, "force": true}, corpus.Owner)
			if cResp.Code != http.StatusCreated {
				t.Fatalf("create branch child: status=%d body=%s", cResp.Code, cResp.Body.String())
			}
			movedChild = decodeBody[model.Issue](t, cResp).Key
			gResp := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch grandchild", "parent": movedChild, "force": true}, corpus.Owner)
			if gResp.Code != http.StatusCreated {
				t.Fatalf("create branch grandchild: status=%d body=%s", gResp.Code, gResp.Body.String())
			}
			issues = loadStoredIssues(t, database)
		}
		branch := oracleSubtree(issues, movedChild)
		branch[movedChild] = true
		patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+movedChild,
			map[string]any{"parent": nil}, corpus.Owner)
		if patch.Code != http.StatusOK {
			t.Fatalf("reparent %s to root: status=%d body=%s", movedChild, patch.Code, patch.Body.String())
		}
		issues = loadStoredIssues(t, database)
		got := checkOracle(t, "after reparent", corpus.Member, "/api/v2/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot, nil)
		for _, item := range got {
			if branch[item.Key] {
				t.Errorf("moved branch issue %s still answered under %s after reparent", item.Key, corpus.ThreeBelowRoot)
			}
		}
	})
}

func TestZZOldMember(t *testing.T) {
	t.Parallel()
	zzOldAncestorFilter(t, true)
}
