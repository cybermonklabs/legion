//go:build testhooks

package projects_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	bulkFaultProject = "BULK"
	bulkFaultRows    = 60
)

const (
	priorityMemberIssueTerm = "member_issue"
	priorityMemberIssueCTE  = "CTE " + priorityMemberIssueTerm
	priorityNewestEventCTE  = "CTE " + apiissues.PriorityNewestEventTermForTest
	priorityBacklogListCTE  = "CTE " + apiissues.PriorityBacklogListTermForTest
)

func priorityBacklogTerms(stated string) string {
	return `backlog_keys as (
		select distinct s.key
		from ` + stated + `
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(apiissues.PriorityBacklogStatusesForTest) + `)
	), backlog_stated as materialized (
		select s.key, s.priority
		from members_seed s
		where s.key in (select key from backlog_keys)
	), backlog_above as (
		select k.key, i.parent_key as above, 1 as depth
		from backlog_keys k join issues i on i.key = k.key
		where i.parent_key is not null
		union all
		select a.key, p.parent_key, a.depth + 1
		from backlog_above a join issues p on p.key = a.above
		where p.parent_key is not null and a.depth < ` + core.ParentDepthCapSQLForTest + `
	), backlog_carried as (
		select distinct a.key, up.priority
		from backlog_above a
		join members_seed up on up.key = a.above
	), backlog_origins as (
		select r.key, r.priority
		from backlog_stated r
		left join backlog_carried c on c.key = r.key and c.priority = r.priority
		where c.key is null
	)`
}

var priorityReadWalkQuery = `with recursive ` + issuestest.PriorityMemberTerms + `, ` + priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + apiissues.PriorityProjectFilterForTest + `
	), ` + priorityNewestEventTerms + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(apiissues.PriorityInFlightStatusesForTest) + `)
			and ` + apiissues.PriorityProjectFilterForTest + `
			and not exists (select 1 from members m where m.key = i.key)
	), ` + priorityReadParts

var priorityNewestEventTerms = apiissues.PriorityNewestEventTermForTest + ` as materialized (
		select member_issue.key,
		       case when member_issue.last_event_at_seq = member_issue.last_seq then member_issue.last_event_at
		            else (select last_seq_event.created_at
		                  from events last_seq_event
		                  where last_seq_event.issue_key = member_issue.key and last_seq_event.seq = member_issue.last_seq)
		       end as created_at
		from member_issue
		where member_issue.last_seq > 0
	)`

var priorityReadParts = priorityBacklogTerms(`members_seed s join member_issue i on i.key = s.key`) + `, in_backlog as (
		select p.key, p.title, p.project_key, p.status, p.assignee, p.claimed_by, p.claimed_at, p.updated_at
		from member_issue p
		where p.key in (select key from backlog_origins)
	), ` + apiissues.PriorityBacklogListTermForTest + ` as (
		select p.*, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + apiissues.BacklogMoveLateralForTest("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(apiissues.PriorityFaultRowsForTest) + `
	), subjects as (
		select key from backlog_listed
	), ` + issuekit.IssueAdvancesTermsForTest + apiissues.PriorityReadSelectForTest(
	`(
			select m.priority, i.status,
			       count(*) filter (where i.closed_at is null) as open,
			       count(*) filter (where i.closed_at is null and i.claimed_by is not null) as claimed,
			       coalesce(sum(open_asks.total) filter (where i.closed_at is null), 0)::bigint as asks,
			       count(*) filter (where i.closed_at >= now() - interval '`+apiissues.PriorityClosedWindowForTest+`') as closed
			from members m
			join member_issue i on i.key = m.key
			left join (
				select a.issue_key, count(*) as total
				from asks a
				where a.state = 'open' and a.issue_key in (select key from member_issue)
				group by a.issue_key
			) open_asks on open_asks.issue_key = i.key
			group by m.priority, i.status
		 ) counted`,
	`
			select m.priority, max(member_event.created_at) as newest_at
			from members m
			join member_event on member_event.key = m.key
			group by m.priority`,
	`(
			           select * from unplaced
			           order by updated_at desc, key collate "C" asc
			           limit `+strconv.Itoa(apiissues.PriorityFaultRowsForTest)+`
			         ) i`,
	`i`,
	`backlog_listed i`)

var prioritySummaryWalkQuery = `with recursive ` + issuestest.PriorityMemberTerms + `, ` +
	priorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+apiissues.PriorityProjectFilterForTest) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + store.QuoteLiterals(apiissues.PriorityInFlightStatusesForTest) + `)
		and ` + apiissues.PriorityProjectFilterForTest

func TestPrioritiesRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"CORE", "OPS", "WEB"} {
		apitest.CreateTestProject(t, handler, project)
	}
	written := []struct{ id, title, description, owner string }{
		{"ship-the-daemon", "Ship the daemon", "# Why\n\nThe daemon runs every workspace.", "alice"},
		{"cut-the-queue", "Cut the queue", "Nobody waits a day for a review.", "bob"},
		{"hold-the-line", "Hold the line", "The oldest work is finished first.", "alice"},
		{"keep-the-lights-on", "Keep the lights on", "The deployment answers every hour.", "bob"},
		{"pace-the-work", "Pace the work", "Work that waits says what it waits on.", "alice"},
		{"two-at-once", "Two at once", "Work may advance more than one priority.", "bob"},
	}
	ids := make([]string, 0, len(written))
	for _, priority := range written {
		ids = append(ids, apitest.CreateTestPriority(t, handler, map[string]any{
			"id": priority.id, "title": priority.title,
			"description": priority.description, "owner": priority.owner,
		}, "alice").ID)
	}

	coreRoot := apitest.SeedPriorityIssue(t, handler, "CORE", "Daemon work", "in_progress", "", []string{"ship-the-daemon"})
	coreChild := apitest.SeedPriorityIssue(t, handler, "CORE", "Daemon packaging", "todo", coreRoot, nil)
	apitest.SeedPriorityIssue(t, handler, "OPS", "Runner work", "testing", "", []string{"ship-the-daemon"})
	webRoot := apitest.SeedPriorityIssue(t, handler, "WEB", "Dashboard work", "needs_review", "", []string{"ship-the-daemon"})
	apitest.SeedPriorityIssue(t, handler, "WEB", "Dashboard groundwork", "done", webRoot, nil)
	webChild := apitest.SeedPriorityIssue(t, handler, "WEB", "Dashboard packaging", "todo", webRoot, nil)
	if claimed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+coreRoot+"/claim",
		map[string]any{}, "alice"); claimed.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", coreRoot, claimed.Code, claimed.Body.String())
	}
	// Two issues of one status with two questions each: a sum over distinct counts answers two.
	for _, key := range []string{coreChild, webChild} {
		for _, question := range []string{"Which packaging?", "Which release?"} {
			if asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks",
				map[string]any{"question": question}, "alice"); asked.Code != http.StatusCreated {
				t.Fatalf("ask on %s: status=%d body=%s", key, asked.Code, asked.Body.String())
			}
		}
	}

	queueRoot := apitest.SeedPriorityIssue(t, handler, "CORE", "Queue work", "todo", "", []string{"cut-the-queue"})
	apitest.SeedPriorityIssue(t, handler, "CORE", "Queue groundwork", "todo", queueRoot, nil)

	staleWork := apitest.SeedPriorityIssue(t, handler, "CORE", "Old finished work", "done", "", []string{"hold-the-line"})
	recentWork := apitest.SeedPriorityIssue(t, handler, "OPS", "Recent finished work", "done", "", []string{"keep-the-lights-on"})
	agedFrom := testserver.DatabaseNow(t, database.Pool).UTC()
	eightDaysAgo := agedFrom.Add(-8 * 24 * time.Hour)
	sixDaysAgo := agedFrom.Add(-6 * 24 * time.Hour)
	ageSeededIssue(t, database, staleWork, eightDaysAgo)
	ageSeededIssue(t, database, recentWork, sixDaysAgo)

	backlogOwn := apitest.SeedPriorityIssue(t, handler, "CORE", "Backlog work", "todo", "", []string{"pace-the-work"})
	movedFrom := testserver.DatabaseNow(t, database.Pool)
	apitest.MoveTestIssue(t, handler, backlogOwn, "backlog", "bob")
	inheritedOnly := apitest.SeedPriorityIssue(t, handler, "CORE", "In backlog under its parent's priority alone", "todo", backlogOwn, nil)
	apitest.MoveTestIssue(t, handler, inheritedOnly, "backlog", "bob")
	restated := apitest.SeedPriorityIssue(t, handler, "CORE", "In backlog restating its parent's priority", "todo", backlogOwn, []string{"pace-the-work"})
	apitest.MoveTestIssue(t, handler, restated, "backlog", "bob")

	bothParent := apitest.SeedPriorityIssue(t, handler, "WEB", "Both arms' parent", "todo", "", []string{"pace-the-work"})
	bothArms := apitest.SeedPriorityIssue(t, handler, "WEB", "Both arms", "todo", bothParent, []string{"two-at-once"})
	apitest.MoveTestIssue(t, handler, bothArms, "backlog", "alice")

	unplaced := map[string]string{
		"in_progress":  apitest.SeedPriorityIssue(t, handler, "CORE", "Unplaced work in progress", "in_progress", "", nil),
		"testing":      apitest.SeedPriorityIssue(t, handler, "OPS", "Unplaced work in testing", "testing", "", nil),
		"needs_review": apitest.SeedPriorityIssue(t, handler, "WEB", "Unplaced work in review", "needs_review", "", nil),
		"retro":        apitest.SeedPriorityIssue(t, handler, "CORE", "Unplaced root in retro", "retro", "", nil),
	}
	apitest.SeedPriorityIssue(t, handler, "CORE", "The child that carries the relation", "todo",
		unplaced["retro"], []string{"two-at-once"})

	bulkUnplaced, bulkBacklog := seedBulkFaults(t, database, "pace-the-work")

	body := apitest.ReadPriorities(t, handler, apitest.PrioritiesTarget)
	if body.Empty != "" {
		t.Fatalf("the body of a deployment holding six priorities says %q, want no such sentence", body.Empty)
	}
	if got := priorityIDsOf(body); !slices.Equal(got, ids) {
		t.Fatalf("the priorities are drawn %v, want the rank order %v", got, ids)
	}
	for index, priority := range written {
		row := body.Priorities[index]
		if row.Description != priority.description || row.Owner != priority.owner {
			t.Fatalf("%s is drawn with description %q and owner %q, want %q and %q",
				row.ID, row.Description, row.Owner, priority.description, priority.owner)
		}
	}

	ship := priorityRow(t, body, "ship-the-daemon")
	assertStatusCounts(t, ship, map[string]int{"in_progress": 1, "todo": 2, "testing": 1, "needs_review": 1})
	if ship.Work.Claimed != 1 || ship.Work.OpenAsks != 4 || ship.Work.ClosedLast7Days != 1 {
		t.Fatalf("ship-the-daemon's work = claimed %d, open asks %d, closed in seven days %d, want 1, 4 and 1",
			ship.Work.Claimed, ship.Work.OpenAsks, ship.Work.ClosedLast7Days)
	}
	if ship.Work.NewestEventAt == nil {
		t.Fatal("ship-the-daemon carries no newest event, want the newest event on an issue that advances it")
	}

	beforeComment := *ship.Work.NewestEventAt
	if commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+coreChild+"/comments",
		map[string]any{"body": "The packaging is ready."}, "bob"); commented.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", coreChild, commented.Code, commented.Body.String())
	}
	afterComment := priorityRow(t, apitest.ReadPriorities(t, handler, apitest.PrioritiesTarget), "ship-the-daemon").Work.NewestEventAt
	if afterComment == nil || !afterComment.After(beforeComment) {
		t.Fatalf("the newest event under ship-the-daemon is %v after a comment on %s, want it past %v",
			afterComment, coreChild, beforeComment)
	}

	assertStatusCounts(t, priorityRow(t, body, "cut-the-queue"), map[string]int{"todo": 2})

	stale := priorityRow(t, body, "hold-the-line")
	if stale.Work.ClosedLast7Days != 0 {
		t.Fatalf("hold-the-line counts %d issues closed in the last seven days, want none: its work closed eight days ago",
			stale.Work.ClosedLast7Days)
	}
	assertNewestEvent(t, stale, eightDaysAgo)
	recent := priorityRow(t, body, "keep-the-lights-on")
	if recent.Work.ClosedLast7Days != 1 {
		t.Fatalf("keep-the-lights-on counts %d issues closed in the last seven days, want the one closed six days ago",
			recent.Work.ClosedLast7Days)
	}
	assertNewestEvent(t, recent, sixDaysAgo)

	wantUnplaced := len(unplaced) + bulkFaultRows
	if body.WorkUnderNoPriority.Count != wantUnplaced {
		t.Fatalf("the work in flight under no priority = %d, want %d", body.WorkUnderNoPriority.Count, wantUnplaced)
	}
	if got := body.WorkUnderNoPriority.ByProject; got["CORE"] != 2 || got["OPS"] != 1 ||
		got["WEB"] != 1 || got[bulkFaultProject] != bulkFaultRows {
		t.Fatalf("the work in flight under no priority by project = %v, want CORE 2, OPS 1, WEB 1 and %s %d",
			got, bulkFaultProject, bulkFaultRows)
	}
	if len(body.WorkUnderNoPriority.Issues) != apiissues.PriorityFaultRowsForTest {
		t.Fatalf("the work in flight under no priority draws %d rows, want %d",
			len(body.WorkUnderNoPriority.Issues), apiissues.PriorityFaultRowsForTest)
	}
	drawn := map[string]model.PriorityIssue{}
	for _, issue := range body.WorkUnderNoPriority.Issues {
		drawn[issue.Key] = issue
		if issue.Advances == nil || len(issue.Advances) != 0 {
			t.Fatalf("%s is listed as work under no priority and advances %v, want the empty list",
				issue.Key, apitest.AdvanceEntries(issue.Advances))
		}
	}
	for status, key := range unplaced {
		row, listed := drawn[key]
		if !listed {
			t.Fatalf("the work in flight under no priority does not draw %s, which stands in %s", key, status)
		}
		if row.Status != status {
			t.Fatalf("the work in flight under no priority draws %s in %q, want %s", key, row.Status, status)
		}
	}

	notFaulted := map[string]string{
		inheritedOnly: "it names no priority itself",
		restated:      "the issue above it carries the priority it names",
	}
	for key, why := range notFaulted {
		if slices.Contains(apitest.FaultKeys(body.PriorityWorkParked.Issues), key) {
			t.Fatalf("the priority work in backlog or icebox lists %s, want it left out: %s", key, why)
		}
	}
	wantBacklog := 2 + bulkFaultRows
	if body.PriorityWorkParked.Count != wantBacklog {
		t.Fatalf("the priority work in backlog or icebox = %d, want %d", body.PriorityWorkParked.Count, wantBacklog)
	}
	if len(body.PriorityWorkParked.Issues) != apiissues.PriorityFaultRowsForTest {
		t.Fatalf("the priority work in backlog or icebox draws %d rows, want %d",
			len(body.PriorityWorkParked.Issues), apiissues.PriorityFaultRowsForTest)
	}
	own := apitest.BacklogRow(t, body, backlogOwn)
	if got := apitest.AdvanceEntries(own.Advances); own.Status != "backlog" ||
		!slices.Equal(got, []string{"pace-the-work own"}) {
		t.Fatalf("%s stands in %q advancing %v, want backlog under pace-the-work, which it states itself",
			backlogOwn, own.Status, got)
	}
	if own.MovedAt == nil || own.MovedBy == nil || *own.MovedBy != (model.Actor{Kind: "user", ID: "bob", Proven: true}) {
		t.Fatalf("%s was moved at %v by %v, want the moment and the person the events record",
			backlogOwn, own.MovedAt, own.MovedBy)
	}
	if movedBy := testserver.DatabaseNow(t, database.Pool); own.MovedAt.Before(movedFrom) || own.MovedAt.After(movedBy) {
		t.Fatalf("%s says it was moved at %v, want the moment of the write this test made, between %v and %v on the database's clock",
			backlogOwn, own.MovedAt, movedFrom, movedBy)
	}
	assertNoReason(t, handler)

	together := apitest.BacklogRow(t, body, bothArms)
	if got := apitest.AdvanceEntries(together.Advances); !slices.Equal(got, []string{"pace-the-work inherited", "two-at-once own"}) {
		t.Fatalf("%s stands in backlog under %v, want the priority it inherits and the one it states, each marked",
			bothArms, got)
	}
	if got := body.PriorityWorkParked.ByPriority; len(got) != 2 || got["two-at-once"] != 1 || got["pace-the-work"] != 1+bulkFaultRows {
		t.Fatalf("the work in backlog or icebox by priority = %v, want two-at-once 1 and pace-the-work %d",
			got, 1+bulkFaultRows)
	}
	if got := priorityRow(t, body, "pace-the-work").Work.ByStatus["backlog"]; got != 4+bulkFaultRows {
		t.Fatalf("pace-the-work counts %d issues in backlog, want %d: the parent, its two children, the issue of both arms and the bulk rows",
			got, 4+bulkFaultRows)
	}

	listedBacklog := apitest.ListedIssueKeys(t, handler, apitest.BacklogTabListing)
	for key, why := range notFaulted {
		if slices.Contains(listedBacklog, key) {
			t.Fatalf("the issues of %s hold %s, want it left out: %s", apitest.BacklogTabListing, key, why)
		}
	}
	if len(listedBacklog) != wantBacklog {
		t.Fatalf("the filters %s keep %d issues, want the read's %d", apitest.BacklogTabListing, len(listedBacklog), wantBacklog)
	}
	const scoped = "advances=pace-the-work&open=true"
	scopedKeys := apitest.ListedIssueKeys(t, handler, scoped)
	for key := range notFaulted {
		if !slices.Contains(scopedKeys, key) {
			t.Fatalf("the issues of %s are %v, want %s among them: it advances pace-the-work", scoped, scopedKeys, key)
		}
	}

	bulk := apitest.ReadPriorities(t, handler, apitest.PrioritiesTarget+"&project="+bulkFaultProject)
	if bulk.WorkUnderNoPriority.Count != bulkFaultRows || len(bulk.WorkUnderNoPriority.Issues) != apiissues.PriorityFaultRowsForTest {
		t.Fatalf("the bulk project's work under no priority = %d issues drawn %d, want %d drawn %d",
			bulk.WorkUnderNoPriority.Count, len(bulk.WorkUnderNoPriority.Issues), bulkFaultRows, apiissues.PriorityFaultRowsForTest)
	}
	if got := apitest.FaultKeys(bulk.WorkUnderNoPriority.Issues); !slices.Equal(got, bulkUnplaced[:apiissues.PriorityFaultRowsForTest]) {
		t.Fatalf("the bulk project's work under no priority is drawn %v, want the newest %d by the time each issue changed: %v",
			got, apiissues.PriorityFaultRowsForTest, bulkUnplaced[:apiissues.PriorityFaultRowsForTest])
	}
	if bulk.PriorityWorkParked.Count != bulkFaultRows || len(bulk.PriorityWorkParked.Issues) != apiissues.PriorityFaultRowsForTest {
		t.Fatalf("the bulk project's work in backlog or icebox = %d issues drawn %d, want %d drawn %d",
			bulk.PriorityWorkParked.Count, len(bulk.PriorityWorkParked.Issues), bulkFaultRows, apiissues.PriorityFaultRowsForTest)
	}
	if got := apitest.FaultKeys(bulk.PriorityWorkParked.Issues); !slices.Equal(got, bulkBacklog[:apiissues.PriorityFaultRowsForTest]) {
		t.Fatalf("the bulk project's work in backlog or icebox is drawn %v, want the newest %d by the time each was moved: %v",
			got, apiissues.PriorityFaultRowsForTest, bulkBacklog[:apiissues.PriorityFaultRowsForTest])
	}

	narrowed := apitest.ReadPriorities(t, handler, apitest.PrioritiesTarget+"&project=CORE")
	if got := priorityIDsOf(narrowed); !slices.Equal(got, ids) {
		t.Fatalf("the narrowed read draws the priorities %v, want all six: a priority belongs to no project", got)
	}
	assertStatusCounts(t, priorityRow(t, narrowed, "ship-the-daemon"), map[string]int{"in_progress": 1, "todo": 1})
	if row := priorityRow(t, narrowed, "ship-the-daemon"); row.Work.Claimed != 1 || row.Work.ClosedLast7Days != 0 {
		t.Fatalf("ship-the-daemon narrowed to CORE = claimed %d, closed in seven days %d, want 1 and 0",
			row.Work.Claimed, row.Work.ClosedLast7Days)
	}
	if narrowed.WorkUnderNoPriority.Count != 2 || len(narrowed.WorkUnderNoPriority.ByProject) != 1 {
		t.Fatalf("the work under no priority narrowed to CORE = %d by %v, want the two of that project alone",
			narrowed.WorkUnderNoPriority.Count, narrowed.WorkUnderNoPriority.ByProject)
	}
	if got := apitest.FaultKeys(narrowed.PriorityWorkParked.Issues); narrowed.PriorityWorkParked.Count != 1 ||
		!slices.Equal(got, []string{backlogOwn}) {
		t.Fatalf("the work in backlog or icebox narrowed to CORE = %d rows %v, want %s alone",
			narrowed.PriorityWorkParked.Count, got, backlogOwn)
	}

	summary := apitest.ReadPriorities(t, handler, apitest.PrioritySummaryTarget)
	if len(summary.Priorities) != 0 {
		t.Fatalf("the summary draws %d priorities, want none", len(summary.Priorities))
	}
	if summary.WorkUnderNoPriority.Count != wantUnplaced || summary.PriorityWorkParked.Count != wantBacklog {
		t.Fatalf("the summary counts %d and %d, want the whole read's %d and %d",
			summary.WorkUnderNoPriority.Count, summary.PriorityWorkParked.Count, wantUnplaced, wantBacklog)
	}
	if len(summary.WorkUnderNoPriority.Issues) != 0 || len(summary.PriorityWorkParked.Issues) != 0 {
		t.Fatalf("the summary draws %d and %d rows, want none of either",
			len(summary.WorkUnderNoPriority.Issues), len(summary.PriorityWorkParked.Issues))
	}
	if len(summary.WorkUnderNoPriority.ByProject) != 0 || len(summary.PriorityWorkParked.ByPriority) != 0 {
		t.Fatalf("the summary groups %v and %v, want neither grouping",
			summary.WorkUnderNoPriority.ByProject, summary.PriorityWorkParked.ByPriority)
	}

	for _, read := range []struct {
		target   string
		projects []string
		summary  bool
	}{
		{apitest.PrioritiesTarget, []string{}, false},
		{apitest.PrioritiesTarget + "&project=" + bulkFaultProject, []string{bulkFaultProject}, false},
		{apitest.PrioritiesTarget + "&project=CORE", []string{"CORE"}, false},
		{apitest.PrioritySummaryTarget, []string{}, true},
		{apitest.PrioritySummaryTarget + "&project=CORE", []string{"CORE"}, true},
	} {
		got := apitest.ReadPrioritiesResponse(t, handler, read.target).Body.Bytes()
		walked := walkedPrioritiesBytes(t, database, read.projects, read.summary)
		if differing := prioritiesPartsDiffering(got, walked, read.summary); len(differing) > 0 {
			t.Errorf("GET %s over the stored membership answers otherwise than the walk: %s", read.target, strings.Join(differing, "; "))
		}
	}

	empty, _ := testserver.NewTestHandlerWithStore(t)
	emptyBody := apitest.ReadPriorities(t, empty, apitest.PrioritiesTarget)
	if len(emptyBody.Priorities) != 0 || emptyBody.Empty != apiissues.PriorityNoneWrittenForTest {
		t.Fatalf("the body of a deployment with no priority = %d priorities, empty %q, want none and %q",
			len(emptyBody.Priorities), emptyBody.Empty, apiissues.PriorityNoneWrittenForTest)
	}
	if emptyBody.WorkUnderNoPriority.Count != 0 || emptyBody.PriorityWorkParked.Count != 0 {
		t.Fatalf("the body of a deployment with no priority counts %d and %d faults, want none of either",
			emptyBody.WorkUnderNoPriority.Count, emptyBody.PriorityWorkParked.Count)
	}
}

func TestThePrioritiesReadCountsWorkWhenNoPriorityIsLive(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "only-goal", "title": "Only goal", "description": "The one priority.", "owner": "alice",
	}, "alice")
	issue := apitest.SeedPriorityIssue(t, handler, "CORE", "Work under the only goal", "in_progress", "", []string{"only-goal"})
	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/priorities/only-goal", nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete only-goal: status=%d body=%s", deleted.Code, deleted.Body.String())
	}

	full := apitest.ReadPriorities(t, handler, apitest.PrioritiesTarget)
	if len(full.Priorities) != 0 {
		t.Fatalf("the read draws %v, want no priority once the only one is deleted", priorityIDsOf(full))
	}
	if full.WorkUnderNoPriority.Count != 1 {
		t.Fatalf("the work in flight under no priority = %d, want 1", full.WorkUnderNoPriority.Count)
	}
	if got := apitest.FaultKeys(full.WorkUnderNoPriority.Issues); !slices.Equal(got, []string{issue}) {
		t.Fatalf("the work under no priority lists %v, want [%s]", got, issue)
	}

	summary := apitest.ReadPriorities(t, handler, apitest.PrioritySummaryTarget)
	if summary.WorkUnderNoPriority.Count != 1 {
		t.Fatalf("the summary counts %d issues in flight under no priority, want 1", summary.WorkUnderNoPriority.Count)
	}
}

func walkedPrioritiesBytes(t *testing.T, database *store.Store, projects []string, summary bool) []byte {
	t.Helper()
	ctx := context.Background()
	nodes, err := prioritystore.List(ctx, database.Pool)
	if err != nil {
		t.Fatalf("list the live priorities: %v", err)
	}
	body := displaymodel.Priorities{
		Priorities:          []displaymodel.PriorityRow{},
		WorkUnderNoPriority: model.WorkUnderNoPriority{ByProject: map[string]int{}, Issues: []model.PriorityIssue{}},
		PriorityWorkParked:  model.PriorityWorkParked{ByPriority: map[string]int{}, Issues: []model.PriorityIssue{}},
	}
	ids, at := make([]string, len(nodes)), make(map[string]int, len(nodes))
	for index, node := range nodes {
		ids[index], at[node.ID] = node.ID, index
	}
	if summary {
		if err := database.Pool.QueryRow(ctx, prioritySummaryWalkQuery, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			t.Fatalf("count the faults by the walk: %v", err)
		}
	} else {
		var answer apiissues.PriorityReadAnswerForTest
		if err := database.Pool.SendBatch(ctx, apiissues.PriorityReadBatchForTest(priorityReadWalkQuery, ids, projects, &answer)).Close(); err != nil {
			t.Fatalf("read the priorities by the walk: %v", err)
		}
		for _, node := range nodes {
			body.Priorities = append(body.Priorities, displaymodel.PriorityRow{
				Priority: apiissues.PriorityFromForTest(node), Work: model.PriorityWork{ByStatus: apiissues.ZeroPriorityStatusCountsForTest()},
			})
		}
		apiissues.PriorityReadAnswerFillForTest(answer, &body, at)
	}
	response := httptest.NewRecorder()
	core.WriteJSON(response, http.StatusOK, body)
	return response.Body.Bytes()
}

func prioritiesPartsDiffering(answer, walked []byte, summary bool) []string {
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal(answer, &got); err != nil {
		return []string{fmt.Sprintf("decode the answer: %v", err)}
	}
	if err := json.Unmarshal(walked, &want); err != nil {
		return []string{fmt.Sprintf("decode the walk: %v", err)}
	}
	var differing []string
	same := func(path string, got, want json.RawMessage) {
		if !bytes.Equal(got, want) {
			differing = append(differing, fmt.Sprintf("%s holds %.200s, want %.200s", path, got, want))
		}
	}
	same("items", got["items"], want["priorities"])
	same("empty", got["empty"], want["empty"])
	for _, fault := range []string{"work_under_no_priority", "priority_work_parked"} {
		var gotParts, wantParts map[string]json.RawMessage
		if err := json.Unmarshal(got[fault], &gotParts); err != nil {
			differing = append(differing, fmt.Sprintf("decode %s of the answer: %v", fault, err))
			continue
		}
		if err := json.Unmarshal(want[fault], &wantParts); err != nil {
			differing = append(differing, fmt.Sprintf("decode %s of the walk: %v", fault, err))
			continue
		}
		compared := map[string]json.RawMessage{"count": nil}
		maps.Copy(compared, gotParts)
		if !summary {
			maps.Copy(compared, wantParts)
		}
		for _, part := range slices.Sorted(maps.Keys(compared)) {
			same(fault+"."+part, gotParts[part], wantParts[part])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		switch key {
		case "items", "empty", "work_under_no_priority", "priority_work_parked", "total", "limit", "offset":
		default:
			differing = append(differing, fmt.Sprintf("%s is a key this comparison does not know", key))
		}
	}
	return differing
}

func priorityIDsOf(body displaymodel.Priorities) []string {
	ids := make([]string, 0, len(body.Priorities))
	for _, row := range body.Priorities {
		ids = append(ids, row.ID)
	}
	return ids
}

func priorityRow(t *testing.T, body displaymodel.Priorities, id string) displaymodel.PriorityRow {
	t.Helper()
	for _, row := range body.Priorities {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("the body draws no priority %q: %v", id, priorityIDsOf(body))
	return displaymodel.PriorityRow{}
}

func assertStatusCounts(t *testing.T, row displaymodel.PriorityRow, want map[string]int) {
	t.Helper()
	if len(row.Work.ByStatus) != len(model.IssueStatuses) {
		t.Fatalf("%s counts %d statuses, want every status of the lifecycle: %v",
			row.ID, len(row.Work.ByStatus), row.Work.ByStatus)
	}
	for _, status := range model.IssueStatuses {
		if got := row.Work.ByStatus[status]; got != want[status] {
			t.Fatalf("%s counts %d issues in %s, want %d (%v)", row.ID, got, status, want[status], row.Work.ByStatus)
		}
	}
}

func assertNewestEvent(t *testing.T, row displaymodel.PriorityRow, want time.Time) {
	t.Helper()
	if row.Work.NewestEventAt == nil {
		t.Fatalf("%s carries no newest event, want one at %v", row.ID, want)
	}
	if row.Work.NewestEventAt.Sub(want).Abs() > time.Minute {
		t.Fatalf("%s's newest event is %v, want the %v its members' events carry",
			row.ID, row.Work.NewestEventAt, want)
	}
}

func assertNoReason(t *testing.T, handler http.Handler) {
	t.Helper()
	response := apitest.ReadPrioritiesResponse(t, handler, apitest.PrioritiesTarget)
	var body struct {
		PriorityWorkParked struct {
			Issues []map[string]json.RawMessage `json:"issues"`
		} `json:"priority_work_parked"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the priorities: %v", err)
	}
	if len(body.PriorityWorkParked.Issues) == 0 {
		t.Fatal("the parked work draws no row; a reading of its fields proves nothing")
	}
	for _, issue := range body.PriorityWorkParked.Issues {
		for field := range issue {
			if field == "reason" {
				t.Fatalf("a parked row carries a reason: %v", issue)
			}
			if field == "priorities" {
				t.Fatalf("a parked row carries a bare priorities list: %v", issue)
			}
		}
		for _, field := range []string{"moved_at", "moved_by", "advances", "changed_at"} {
			if _, carried := issue[field]; !carried {
				t.Fatalf("a parked row carries no %s: %v", field, issue)
			}
		}
	}
}

func mustPriorityWrite(t *testing.T, handler http.Handler, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.WantStatus(t, method+" "+path, apitest.DispatchRequest(t, handler, method, path, body, "alice"), want)
}

func ageSeededIssue(t *testing.T, database *store.Store, key string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update issues
		set created_at = $2::timestamptz, updated_at = $2::timestamptz,
		    closed_at = case when closed_at is null then null else $2::timestamptz end,
		    last_event_at = case when last_event_at is null then null else $2::timestamptz end
		where key = $1
	`, key, at); err != nil {
		t.Fatalf("age %s: %v", key, err)
	}
	if _, err := database.Pool.Exec(ctx, `update priority_members set created_at = $2 where issue_key = $1`, key, at); err != nil {
		t.Fatalf("age %s's rows of priority_members: %v", key, err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $2 where issue_key = $1`, key, at); err != nil {
		t.Fatalf("age %s's events: %v", key, err)
	}
}

func seedBulkFaults(t *testing.T, database *store.Store, priority string) (unplaced, parked []string) {
	t.Helper()
	base := testserver.DatabaseNow(t, database.Pool).UTC().Add(-time.Hour)
	inFlight := apiissues.PriorityInFlightStatusesForTest
	issues := make([][]any, 0, 2*bulkFaultRows)
	events := make([][]any, 0, bulkFaultRows)
	tuples := make([][]any, 0, bulkFaultRows)
	moved := issuestest.SeededIssuePayload(t, "backlog", "status")
	for index := range bulkFaultRows {
		at := base.Add(-time.Duration(index) * time.Minute)
		unplacedKey := apitest.SeededIssueKey(bulkFaultProject, index+1)
		issues = append(issues, apitest.SeededIssueRow{
			Key: unplacedKey, Project: bulkFaultProject, Number: index + 1,
			Title:  fmt.Sprintf("Bulk work in flight %02d", index),
			Status: inFlight[index%len(inFlight)], Rank: apitest.SeededRank(index), At: at,
		}.Values())
		unplaced = append(unplaced, unplacedKey)

		parkedKey := apitest.SeededIssueKey(bulkFaultProject, bulkFaultRows+index+1)
		issues = append(issues, apitest.SeededIssueRow{
			Key: parkedKey, Project: bulkFaultProject, Number: bulkFaultRows + index + 1,
			Title: fmt.Sprintf("Bulk parked work %02d", index), Status: "backlog",
			Rank: apitest.SeededRank(bulkFaultRows + index), At: at, LastSeq: 1,
		}.Values())
		events = append(events, apitest.SeededEvent(parkedKey, 1, "issue.updated", moved, at))
		tuples = append(tuples, apitest.SeededAdvancesTuple(parkedKey, priority, at))
		parked = append(parked, parkedKey)
	}
	apitest.CopySeededRows(t, database, "projects", apitest.SeededProjectColumns,
		[][]any{apitest.SeededProject(bulkFaultProject, 2*bulkFaultRows, base)})
	apitest.CopySeededRows(t, database, "issues", apitest.SeededIssueColumns, issues)
	apitest.CopySeededEvents(t, database, events)
	apitest.CopySeededRows(t, database, "priority_tuples", apitest.SeededTupleColumns, tuples)
	return unplaced, parked
}
