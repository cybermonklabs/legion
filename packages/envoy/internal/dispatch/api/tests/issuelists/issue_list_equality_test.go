//go:build testhooks

package issuelists_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveIssues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const mainIssueComponentsLateral = `
	left join lateral (
		with recursive chain as (
			select i.key as key, i.parent_key, 0 as depth
			union
			select p.key, p.parent_key, c.depth + 1
			from issues p join chain c on p.key = c.parent_key
			where c.depth < 32
		), owner as (
			select c.key, ic.mode, ic.reason
			from chain c join issue_components ic on ic.issue_key = c.key
			order by c.depth limit 1
		)
		select o.key as owner_key, o.mode, o.reason,
		       coalesce((select array_agg(m.component_id order by m.component_id)
		                 from issue_component_members m
		                 join components x on x.project_key = m.project_key and x.id = m.component_id
		                 where m.issue_key = o.key), '{}'::text[]) as ids,
		       coalesce((select array_agg(m.component_id order by m.component_id)
		                 from issue_component_members m
		                 where m.issue_key = o.key
		                   and not exists (select 1 from components x where x.project_key = m.project_key and x.id = m.component_id)), '{}'::text[]) as unknown
		from owner o
	) comp on true`

const mainIssueRepoLateral = `
	left join lateral (
		with recursive chain as (
			select i.parent_key, i.repo, 0 as depth
			union all
			select p.parent_key, p.repo, c.depth + 1
			from issues p join chain c on p.key = c.parent_key
			where c.repo is null and c.depth < 32
		)
		select
			coalesce(
				(select c.repo from chain c where c.repo is not null order by c.depth limit 1),
				(select d.default_repo from projects d where d.key = i.project_key)
			) as resolved,
			exists (
				select 1 from chain c
				where c.depth = 32 and c.repo is null and c.parent_key is not null
			) as too_deep
	) repo on true`

const mainIssueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

const mainIssueStatusCase = `case i.status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end`

const mainIssueSummaryHead = `
	select i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
	       i.assignee, i.route, i.updated_at, i.last_seq,
	       coalesce((select r.revision from delivery_rank_issue_revisions r where r.issue_key = i.key), 0),
	       i.created_by, i.created_at,
	       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
	       i.claimed_by, i.claimed_at,
	       count(a.id) filter (where i.closed_at is null),
	       i.tasks_done, i.tasks_total, progress.children_done, progress.children_total,
	       comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
	       i.repo, repo.resolved, repo.too_deep, to_char(i.due_date, 'YYYY-MM-DD'), i.closed_at,
	       ` + mainListingCancelledCloseSequence + `
	from issues i`

const mainListingCancelledCloseSequence = `coalesce((select e.seq from events e
	where i.status = 'done' and e.issue_key = i.key
	  and e.payload @> '{"close":{"disposition":"cancelled"}}'::jsonb
	  and e.seq = (select max(c.seq) from events c
	               where c.issue_key = i.key and c.type = 'issue.closed' and c.seq <= i.last_seq)), 0)`

const mainIssueSummaryTail = `
	left join asks a on a.issue_key = i.key and a.state = 'open'
	` + mainIssueProgressLateral + `
	` + mainIssueComponentsLateral + `
	` + mainIssueRepoLateral + `
	where ($1 = '' or i.project_key = $1)
	  and ($2 = '' or i.status = $2)
	  and ($3 = '' or i.parent_key = $3)
	  and ($4::timestamptz is null or i.updated_at >= $4)
	  and ($5::text[] = '{}' or (select array_agg(lower(label)) from unnest(i.labels) as label) @> $5)
	  and (not $6::boolean or i.closed_at is null)
	  and ((cardinality($7::smallint[]) = 0 and not $8::boolean)
	       or i.priority = any($7::smallint[])
	       or ($8::boolean and i.priority is null))
	group by i.key, progress.children_done, progress.children_total, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown, repo.resolved, repo.too_deep
	order by ` + mainIssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc
`

const (
	mainListIssuesQuery       = mainIssueSummaryHead + mainIssueSummaryTail
	mainListPinnedIssuesQuery = mainIssueSummaryHead + `
	join user_issue_state s on s.issue_key = i.key and s.login = $9 and s.pinned` + mainIssueSummaryTail
)

const (
	mainIssueReadFacts = `
		select i.key, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
		       i.repo, repo.resolved, repo.too_deep,
		       i.tasks_done, i.tasks_total, progress.children_done, progress.children_total
		from issues i` + mainIssueProgressLateral + mainIssueComponentsLateral + mainIssueRepoLateral + `
		where i.key = $1`
	mainTreeIssueFacts = `
		select i.key, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown
		from issues i` + mainIssueComponentsLateral + `
		where i.project_key = $1
		order by ` + mainIssueStatusCase + `, i.rank asc, i.created_at asc`
	mainDeliveryIssueFacts = `
		select i.key, coalesce(comp.ids, '{}'::text[])
		from issues i` + mainIssueComponentsLateral + `
		where i.key = any($1)`
)

const mainProjectList = `
		select p.key, p.name, (
			select count(*)
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where a.state = 'open'
			  and coalesce(i.project_key, ar.project_key) = p.key
			  and (i.key is null or i.closed_at is null)
		), p.created_at
		from projects p
		order by p.key
	`

// If this test fails because it is brittle, delete it.
func TestTheIssueListAnswersWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	var cancelledSeq int64
	if err := fixture.database.Pool.QueryRow(t.Context(), `
		with closed as (
			update issues set last_seq = last_seq + 1 where key = $1 and status = 'done'
			returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select key, last_seq, 'issue.closed', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('key', key, 'status', 'done', 'close', jsonb_build_object('disposition', $2::text)), false, now()
		from closed returning seq`, fixture.closed, model.IssueCloseCancelled).Scan(&cancelledSeq); err != nil || cancelledSeq <= 0 {
		t.Fatalf("seed the cancelled close of %s: sequence %d, error %v", fixture.closed, cancelledSeq, err)
	}
	filters := []any{"LIST", "", "", nil, []string{}, false, []int16{}, false}
	for _, listing := range []struct {
		name     string
		oracle   string
		text     apiMoveIssues.ListingTextForTest
		pinnedBy string
	}{
		{name: "the listing", oracle: mainListIssuesQuery, text: (*apiMoveIssues.ListingTextPairEveryForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest)))},
		{name: "the pinned listing", oracle: mainListPinnedIssuesQuery, text: (*apiMoveIssues.ListingTextPairPinnedForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))), pinnedBy: "alice"},
	} {
		t.Run(listing.name, func(t *testing.T) {
			oracleArguments := slices.Clone(filters)
			arguments := append(slices.Clone(filters), nil, nil, []string{}, false, false, false, false, "", "")
			arguments[1] = []string{}
			if listing.pinnedBy != "" {
				oracleArguments = append(oracleArguments, listing.pinnedBy)
				arguments = append(arguments, listing.pinnedBy)
			}
			want := mainIssues(t, fixture.database, listing.oracle, oracleArguments)
			if len(want) < 4 {
				t.Fatalf("%s answered %d rows, too few for the comparison to decide anything", listing.name, len(want))
			}
			whole, total, err := readKeyedListing(t.Context(), fixture.server, apiMoveIssues.ListingTextKeysForTest(&listing.text), arguments, nil)
			if err != nil || total != len(want) {
				t.Fatalf("read %s: %d issues (%v), want %d", listing.name, total, err, len(want))
			}
			holdToMainsIssues(t, listing.name, whole, want)
			for _, page := range []struct{ limit, offset int }{{2, 0}, {2, 2}, {3, 1}, {len(want), 0}, {2, len(want)}, {2, len(want) + 40}} {
				issues, total, err := api.ServerReadIssuePageForTest(fixture.server, t.Context(), listing.text, arguments, apiMoveIssues.NewIssuePageForTest(apiMoveIssues.IssuePageFieldsForTest{Limit: page.limit, Offset: page.offset}), false)
				if err != nil {
					t.Fatalf("read %s limit %d offset %d: %v", listing.name, page.limit, page.offset, err)
				}
				start := min(page.offset, len(want))
				holdToMainsIssues(t, fmt.Sprintf("%s limit %d offset %d", listing.name, page.limit, page.offset),
					issues, want[start:min(start+page.limit, len(want))])
				if total != len(want) {
					t.Errorf("%s limit %d offset %d counted %d, want main's %d", listing.name, page.limit, page.offset, total, len(want))
				}
			}
		})
	}
}

func TestAPriorityPageKeepsNativeEligibilityAndCancelledCloseSequence(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project, priority = "WITNESS", "listing-witness"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": project}, "alice")
	apitest.CreateTestPriority(t, handler, map[string]any{"id": priority, "title": "Listing witness"}, "alice")
	blocker := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Cancelled prerequisite", "advances": []string{priority}})
	issuestest.CloseTestIssue(t, handler, blocker.Key)
	issuestest.RecordCloseDisposition(t, database, blocker.Key, model.IssueCloseCancelled)
	waiter := apitest.AsOfIssue(t, handler, map[string]any{
		"project": project, "title": "Dependent issue", "advances": []string{priority}, "blocked_by": []string{blocker.Key},
	})
	var cancelledSeq int64
	if err := database.Pool.QueryRow(t.Context(), `select max(seq) from events where issue_key = $1 and type = 'issue.closed'`,
		blocker.Key).Scan(&cancelledSeq); err != nil || cancelledSeq <= 0 {
		t.Fatalf("read the cancelled close of %s: sequence %d, error %v", blocker.Key, cancelledSeq, err)
	}

	assertPage := func(t *testing.T, eligible bool, unmet []string) {
		t.Helper()
		page := readPriorityPageAnswer(t, handler, "/api/v1/issues?advances="+priority+"&limit=2")
		if len(page.Issues) != 2 || page.Total != 2 {
			t.Fatalf("priority page answers %d issues of %d, want 2 of 2", len(page.Issues), page.Total)
		}
		closed, found := issuestest.ListedRow(page.Issues, blocker.Key)
		if !found || closed.CancelledCloseSeq != cancelledSeq {
			t.Fatalf("%s present=%t with cancelled_close_seq=%d, want %d", blocker.Key, found, closed.CancelledCloseSeq, cancelledSeq)
		}
		dependent, found := issuestest.ListedRow(page.Issues, waiter.Key)
		if !found || !slices.Equal(dependent.BlockedBy, []string{blocker.Key}) {
			t.Fatalf("%s present=%t with blocked_by=%v, want [%s]", waiter.Key, found, dependent.BlockedBy, blocker.Key)
		}
		target := "/api/v2/issues?advances=" + priority
		items := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)).Items
		at := slices.IndexFunc(items, func(item apitest.V2IssueListTestItem) bool { return item.Key == waiter.Key })
		if at < 0 {
			t.Fatalf("GET %s lists no %s", target, waiter.Key)
		}
		if got := items[at].IssueEligibility; got.Eligible == nil || *got.Eligible != eligible || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Fatalf("GET %s answers %s with eligibility %+v, want eligible=%t, unmet_blockers=%v", target, waiter.Key, got, eligible, unmet)
		}
	}
	t.Run("the done-only rule", func(t *testing.T) { assertPage(t, true, []string{}) })
	apitest.EnablePlannedBlockerDelivery(t, database)
	t.Run("the planned delivery rule", func(t *testing.T) { assertPage(t, false, []string{blocker.Key}) })

	path := "/api/v2/issues/" + blocker.Key + "?exclude=artifacts"
	read := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	if read.CancelledCloseSeq != cancelledSeq {
		t.Errorf("GET %s answers cancelled_close_seq=%d, want %d", path, read.CancelledCloseSeq, cancelledSeq)
	}
}

func TestTheListAnswersACloseSequenceOnlyWhereTheLastCloseCancelled(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "CANCELS"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": project}, "alice")
	const cancelled, ordinary, reopened = "cancelled", "ordinary", "reopened"
	want := map[string]int64{}
	for _, history := range [][]string{
		{cancelled},
		{ordinary},
		{cancelled, reopened},
		{cancelled, reopened, ordinary},
		{ordinary, reopened, cancelled},
		{cancelled, reopened, cancelled},
	} {
		key := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": strings.Join(history, ", then ")}).Key
		for _, step := range history {
			if step == reopened {
				apitest.MoveTestIssue(t, handler, key, "todo", "alice")
				continue
			}
			issuestest.CloseTestIssue(t, handler, key)
			if step == cancelled {
				issuestest.RecordCloseDisposition(t, database, key, model.IssueCloseCancelled)
			}
		}
		want[key] = 0
		if history[len(history)-1] == cancelled {
			var last int64
			if err := database.Pool.QueryRow(t.Context(), `select max(seq) from events where issue_key = $1 and type = 'issue.closed'`, key).Scan(&last); err != nil || last <= 0 {
				t.Fatalf("read the last close of %s: sequence %d, error %v", key, last, err)
			}
			want[key] = last
		}
	}
	check := func(form string, issues []displaymodel.IssueSummary) {
		t.Helper()
		if len(issues) != len(want) {
			t.Fatalf("%s answers %d issues, want %d", form, len(issues), len(want))
		}
		for _, issue := range issues {
			if issue.CancelledCloseSeq != want[issue.Key] {
				t.Errorf("%s: %s (%s) has cancelled_close_seq=%d, want %d", form, issue.Key, issue.Title, issue.CancelledCloseSeq, want[issue.Key])
			}
		}
	}
	path := "/api/v1/issues?project=" + project
	check("the whole list", apitest.DecodeBody[[]displaymodel.IssueSummary](t, apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)))
	check("a page", readPriorityPageAnswer(t, handler, path+"&limit=10").Issues)
}

//go:embed testdata/listing-main-8d354c25-unpaged.sql
var main8d354c25Listing string

//go:embed testdata/listing-main-8d354c25-paged.sql
var main8d354c25PagedListing string

//go:embed testdata/listing-main-8d354c25-pinned.sql
var main8d354c25PinnedListing string

//go:embed testdata/listing-main-8d354c25-pinned-paged.sql
var main8d354c25PinnedPagedListing string

func mainListing(t *testing.T, sent apitest.SpeedStatement) apitest.SpeedStatement {
	t.Helper()
	switch sent.Sql {
	case apiMoveIssues.ListingTextKeysForTest(apiMoveIssues.ListingTextPairEveryForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))), apiMoveIssues.ListingTextKeysForTest(apiMoveIssues.ListingTextPairEveryForTest(apiMoveIssues.ListingTextsRoutedForTest(&apiMoveIssues.ListingTextsV1ForTest))):
		return apitest.SpeedStatement{Sql: main8d354c25Listing, Arguments: sent.Arguments[:apiMoveIssues.IssueListFiltersParametersForTest]}
	case apiMoveIssues.ListingTextPageForTest(apiMoveIssues.ListingTextPairEveryForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))):
		return apitest.SpeedStatement{Sql: main8d354c25PagedListing, Arguments: sent.Arguments}
	case apiMoveIssues.ListingTextKeysForTest(apiMoveIssues.ListingTextPairPinnedForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))):
		return apitest.SpeedStatement{Sql: main8d354c25PinnedListing, Arguments: sent.Arguments}
	case apiMoveIssues.ListingTextPageForTest(apiMoveIssues.ListingTextPairPinnedForTest(apiMoveIssues.ListingTextsNowForTest(&apiMoveIssues.ListingTextsV1ForTest))):
		return apitest.SpeedStatement{Sql: main8d354c25PinnedPagedListing, Arguments: sent.Arguments}
	case apiMoveIssues.PriorityListingTextsKeysForTest(&apiMoveIssues.PriorityListingsForTest):
		return apitest.SpeedStatement{Sql: main8d354c25Listing, Arguments: priorityListingArguments(t, sent.Arguments)}
	case apiMoveIssues.PriorityListingTextsAtOffsetForTest(&apiMoveIssues.PriorityListingsForTest):
		return apitest.SpeedStatement{Sql: main8d354c25PagedListing, Arguments: priorityListingArguments(t, sent.Arguments)}
	}
	t.Fatalf("the listing sent a statement that is none of its keys' and no indexed page of one priority from an offset")
	return apitest.SpeedStatement{}
}

func frozenSummaryTargets(row *apiMoveIssues.IssueSummaryRowForTest, leading ...any) []any {
	return slices.DeleteFunc(apiMoveIssues.IssueSummaryRowTargetsForTest(row, leading...), func(target any) bool {
		return target == &apiMoveIssues.IssueSummaryRowIssueForTest(row).CancelledCloseSeq
	})
}

func isMainListingText(statement string) bool {
	switch statement {
	case main8d354c25Listing, main8d354c25PagedListing, main8d354c25PinnedListing, main8d354c25PinnedPagedListing:
		return true
	}
	return false
}

func scanMainListing(ctx context.Context, s *api.ServerForTest, statement string, arguments []any, paged bool) ([]displaymodel.IssueSummary, int, error) {
	issues := []displaymodel.IssueSummary{}
	total, inPage := 0, true
	rows, err := api.ServerDepsForTest(s).Store.Pool.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	actors := make(issuekit.ActorDecodeCacheForTest)
	var row apiMoveIssues.IssueSummaryRowForTest
	var leading []any
	if paged {
		leading = []any{&total, &inPage}
	}
	targets := frozenSummaryTargets(&row, leading...)
	for rows.Next() {
		row = apiMoveIssues.IssueSummaryRowForTest{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, err
		}
		if !inPage {
			continue
		}
		issue, err := apiMoveIssues.IssueSummaryRowResolveWithForTest(&row, actors)
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if !paged {
		total = len(issues)
	}
	summaries := make([]*displaymodel.IssueSummary, len(issues))
	for i := range issues {
		summaries[i] = &issues[i]
	}
	return issues, total, fillHistoricalSummaryFields(ctx, api.ServerDepsForTest(s).Store, summaries)
}

func fillHistoricalSummaryFields(ctx context.Context, database *store.Store, issues []*displaymodel.IssueSummary) error {
	if len(issues) == 0 {
		return nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	rows, err := database.Pool.Query(ctx, `select i.key, `+mainListingCancelledCloseSequence+`
		from unnest($1::text[]) with ordinality listed(key, position)
		join issues i on i.key = listed.key order by listed.position`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	read := 0
	for ; rows.Next(); read++ {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			return err
		}
		if read >= len(issues) || issues[read].Key != key {
			return fmt.Errorf("the added fields' oracle returned an unexpected key %s at row %d", key, read+1)
		}
		issues[read].CancelledCloseSeq = seq
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if read != len(issues) {
		return fmt.Errorf("the added fields' oracle read %d of %d issues", read, len(issues))
	}
	return nil
}

func priorityListingArguments(t *testing.T, sent []any) []any {
	t.Helper()
	if len(sent) != 2 && len(sent) != 4 {
		t.Fatalf("a listing of one priority sent arguments %v, want the priority and open, and a page's limit and offset", sent)
	}
	priority, named := sent[0].(string)
	open, opened := sent[1].(bool)
	if !named || !opened {
		t.Fatalf("a listing of one priority sent arguments %v, want the priority and open first", sent)
	}
	var none *time.Time
	arguments := []any{"", []string{}, "", none, []string{}, open, []int16{}, false, none, none,
		[]string{priority}, false, false, false, false, "", ""}
	if len(sent) == 2 {
		return arguments
	}
	return append(arguments, sent[2].(int)-1, sent[3])
}

func factsResolvedApart(t *testing.T) string {
	t.Helper()
	apart := strings.Replace(apiMoveIssues.IssueFactsQueryForTest, "listed as materialized", "listed as not materialized", 1)
	if apart == apiMoveIssues.IssueFactsQueryForTest {
		t.Fatal("the values beside a listing's rows hold no materialized read of issue_resolved to take apart")
	}
	return apart
}

// A listing is held by its statements together: its keys, a page's total, the values beside its rows
// and the rows. The values beside the rows are read through one read of issue_resolved, and cost no
// more than when each of them looks its issue up there again. The counts are of plans that run in one
// process, since the workers of a parallel scan divide its pages differently each time.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each count is two reads of one plan that must agree to the buffer, with no allowance (countSpeedStatement), and a reset of the backend's catalog caches between them, which the package's parallel tests cause as they create and drop databases on the same Postgres server, charges a scan node with the catalog pages it reads again.
func TestNoListingShapeReadsMoreThanMainsText(t *testing.T) {
	corpus := seedListCorpus(t)
	attachListCorpusComponents(t, corpus)
	trace := &testserver.SpeedTrace{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: corpus.database, Tracer: trace, Identity: apitest.HeaderIdentity(corpus.database)})
	custom := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: apitest.PlanCacheStore(t, corpus.database, "force_custom_plan", 4)}})
	genericPlan := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: apitest.PlanCacheStore(t, corpus.database, "force_generic_plan", 4)}})
	largest := corpus.priorities[0]
	for _, shape := range []struct {
		name, target string
		cheaper      bool
	}{
		{"an unfiltered page of 50", "/api/v1/issues?limit=50", false},
		{"the open issues' page of 50", "/api/v1/issues?open=true&limit=50", false},
		{"a project's page of 50", "/api/v1/issues?project=PRD02&limit=50", false},
		{"a priority's list", "/api/v1/issues?advances=" + largest, true},
		{"a priority's open list", "/api/v1/issues?advances=" + largest + "&open=true", true},
		{"a priority's page of 50", "/api/v1/issues?advances=" + largest + "&limit=50", false},
	} {
		_, listing := compareWithMergeBase(t, handler, trace, custom, genericPlan, shape.target)
		main := mainListing(t, listing)
		_, sent := listingStatementsSent(t, handler, trace, shape.target)
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			connection, err := corpus.database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("take a connection of the corpus: %v", err)
			}
			defer connection.Release()
			if _, err := connection.Exec(t.Context(), "set max_parallel_workers_per_gather = 0"); err != nil {
				t.Fatalf("count each read in one process: %v", err)
			}
			var today, facts, apart float64
			for _, statement := range sent {
				read := countSpeedStatement(t, connection.Conn(), shape.name, statement.Sql, statement.Arguments, false).Buffers
				today += read
				if statement.Sql == apiMoveIssues.IssueFactsQueryForTest {
					facts += read
					apart += countSpeedStatement(t, connection.Conn(), shape.name+" with a lookup in issue_resolved for each value",
						factsResolvedApart(t), statement.Arguments, false).Buffers
				}
			}
			then := countSpeedStatement(t, connection.Conn(), shape.name+" in main's text", main.Sql, main.Arguments, false).Buffers
			t.Logf("%s (%s) answers main's bytes and the scans of its %d statements read %.0f shared buffers against %.0f in main's text, %.2fx, at most 1.00x",
				shape.name, shape.target, len(sent), today, then, today/then)
			if today > then {
				t.Errorf("%s (%s): its scans read %.0f shared buffers against %.0f in main's text (%.2fx), want no more",
					shape.name, shape.target, today, then, today/then)
			}
			t.Logf("%s (%s) reads the values beside its rows in %.0f shared buffers against %.0f with a lookup in issue_resolved for each value, %.2fx",
				shape.name, shape.target, facts, apart, facts/apart)
			if facts == 0 || facts > apart || (shape.cheaper && facts == apart) {
				want := "no more"
				if shape.cheaper {
					want = "strictly fewer"
				}
				t.Errorf("%s (%s) reads the values beside its rows in %.0f shared buffers against %.0f with a lookup in issue_resolved for each value, want %s",
					shape.name, shape.target, facts, apart, want)
			}
		})
	}
}

func TestTheListedClosedIssueHoldsAnOpenAsk(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	var open int
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select count(*) from asks where issue_key = $1 and state = 'open'`, fixture.closed).Scan(&open); err != nil {
		t.Fatalf("count %s's open asks: %v", fixture.closed, err)
	}
	if open == 0 {
		t.Fatalf("%s holds no open ask, so the listing's closed-issue rule is not under test", fixture.closed)
	}
	listed := apitest.DecodeBody[[]displaymodel.IssueSummary](t, apitest.DispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/issues?project=LIST", nil, "alice"))
	for _, issue := range listed {
		if issue.Key == fixture.closed && issue.OpenAsks != 0 {
			t.Fatalf("the closed %s lists %d open asks, want 0 while it holds %d", issue.Key, issue.OpenAsks, open)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOtherResolvedReadsAnswerWhatMainsLateralsDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	ctx := context.Background()
	pool := fixture.database.Pool

	for _, key := range fixture.keys {
		var components issuekit.ComponentsScanForTest
		var repo core.RepoScanForTest
		var progress issuekit.ProgressScanForTest
		var scanned string
		targets := []any{&scanned}
		targets = append(targets, issuekit.ComponentsScanTargetsForTest(&components)...)
		targets = append(targets, core.RepoScanTargetsForTest(&repo)...)
		targets = append(targets, issuekit.ProgressScanTargetsForTest(&progress)...)
		if err := pool.QueryRow(ctx, mainIssueReadFacts, key).Scan(targets...); err != nil {
			t.Fatalf("read main's facts for %s: %v", key, err)
		}
		own, resolved, err := core.RepoScanResolveForTest(&repo, key)
		if err != nil {
			t.Fatalf("resolve main's repository for %s: %v", key, err)
		}
		issue, read, err := api.ServerLoadIssueWithProgressForTest(fixture.server, ctx, pool, key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if got, want := issueFactText(t, issue.Components), issueFactText(t, issuekit.ComponentsScanResolveForTest(components, key)); got != want {
			t.Errorf("the read of %s answers components %s, want main's %s", key, got, want)
		}
		if got, want := issueFactText(t, []any{issue.Repo, issue.ResolvedRepo}), issueFactText(t, []any{own, resolved}); got != want {
			t.Errorf("the read of %s answers repository %s, want main's %s", key, got, want)
		}
		if got, want := issueFactText(t, read), issueFactText(t, issuekit.ProgressScanResolveForTest(&progress)); got != want {
			t.Errorf("the read of %s answers progress %s, want main's %s", key, got, want)
		}
	}

	treeWant := map[string]string{}
	rows, err := pool.Query(ctx, mainTreeIssueFacts, "LIST")
	if err != nil {
		t.Fatalf("read main's tree facts: %v", err)
	}
	order := []string{}
	for rows.Next() {
		var key string
		var components issuekit.ComponentsScanForTest
		if err := rows.Scan(append([]any{&key}, issuekit.ComponentsScanTargetsForTest(&components)...)...); err != nil {
			t.Fatalf("scan main's tree facts: %v", err)
		}
		treeWant[key] = issueFactText(t, issuekit.ComponentsScanResolveForTest(components, key))
		order = append(order, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's tree facts: %v", err)
	}
	tree, err := checks.LoadTreeIssuesForTest(ctx, pool, "LIST")
	if err != nil {
		t.Fatalf("read the tree's issues: %v", err)
	}
	if len(tree) != len(order) {
		t.Fatalf("the tree reads %d issues, want main's %d", len(tree), len(order))
	}
	for index, issue := range tree {
		if issue.Key != order[index] {
			t.Fatalf("the tree reads %s at %d, want main's %s", issue.Key, index, order[index])
		}
		if got := issueFactText(t, issue.Components); got != treeWant[issue.Key] {
			t.Errorf("the tree reads %s with components %s, want main's %s", issue.Key, got, treeWant[issue.Key])
		}
	}

	deliveryWant := map[string]string{}
	rows, err = pool.Query(ctx, mainDeliveryIssueFacts, fixture.keys)
	if err != nil {
		t.Fatalf("read main's delivery facts: %v", err)
	}
	for rows.Next() {
		var key string
		var ids []string
		if err := rows.Scan(&key, &ids); err != nil {
			t.Fatalf("scan main's delivery facts: %v", err)
		}
		qualified := make([]string, len(ids))
		for index, id := range ids {
			qualified[index] = core.DeliveryComponentKeyForTest("LIST", id)
		}
		deliveryWant[key] = fmt.Sprint(qualified)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's delivery facts: %v", err)
	}
	facts, err := api.ServerDeliveryIssueFactsForTest(fixture.server, ctx, fixture.keys)
	if err != nil {
		t.Fatalf("read the delivery facts: %v", err)
	}
	if len(facts) != len(deliveryWant) {
		t.Fatalf("the delivery facts cover %d issues, want main's %d", len(facts), len(deliveryWant))
	}
	for key, issue := range facts {
		if got := fmt.Sprint(core.DeliveryIssueComponentsForTest(&issue)); got != deliveryWant[key] {
			t.Errorf("the delivery facts give %s components %s, want main's %s", key, got, deliveryWant[key])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProjectListCountsWhatMainsSubqueryDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	rows, err := fixture.database.Pool.Query(context.Background(), mainProjectList)
	if err != nil {
		t.Fatalf("read main's project list: %v", err)
	}
	want := []string{}
	counted := 0
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("scan main's project list: %v", err)
		}
		want = append(want, fmt.Sprint(values...))
		if fmt.Sprint(values[2]) != "0" {
			counted++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's project list: %v", err)
	}
	if len(want) < 2 || counted == 0 {
		t.Fatalf("main's project list answered %v, want several projects and at least one open ask among them", want)
	}
	listed := apitest.DecodeBody[core.PageForTest[model.Project]](t, apitest.DispatchRequest(t, fixture.handler, http.MethodGet, "/api/v2/projects?limit=200", nil, "alice")).Items
	got := make([]string, 0, len(listed))
	for _, project := range listed {
		got = append(got, fmt.Sprint(project.Key, project.Name, project.OpenAsks, project.CreatedAt))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the project list answered\n%v\nwant main's rows\n%v", got, want)
	}
}

func TestARouteStatusPageIsStillCutAfterTheRosterFilter(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	handler, _ := testserver.RouteStatusServer(t, roster)
	keys := apitest.CreateListedIssues(t, handler, "ROUTED", 6)
	for index, key := range keys {
		if index%2 == 1 {
			continue
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"route": "role:reviewer"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("route %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	roster.Set("reviewer-session", "reviewer")
	whole := issuestest.ListedKeys(t, handler, "project=ROUTED&route_status=live")
	if len(whole) != 3 {
		t.Fatalf("the routed listing is %v, want the three routed issues", whole)
	}
	for _, page := range []struct{ limit, offset int }{{2, 0}, {2, 2}, {2, 9}} {
		query := "project=ROUTED&route_status=live&limit=" + strconv.Itoa(page.limit) + "&offset=" + strconv.Itoa(page.offset)
		read, ok := issuestest.ReadPage(t, handler, query)
		if !ok {
			continue
		}
		start := min(page.offset, len(whole))
		end := min(start+page.limit, len(whole))
		if got := issuestest.SummaryKeys(read.Issues); !slices.Equal(got, whole[start:end]) || read.Total != len(whole) {
			t.Errorf("?%s answered %v total %d, want %v total %d", query, got, read.Total, whole[start:end], len(whole))
		}
	}
}

func TestAPagedListingFailsOnlyOnABadChainOfItsOwnRows(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	keys := apitest.CreateListedIssues(t, handler, "LOOP", 6)
	bad := keys[len(keys)-1]
	above := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOOP", "title": "Above the loop", "parent": bad, "force": true,
	}, "alice"))
	if _, err := database.Pool.Exec(context.Background(),
		`update issues set parent_key = $1 where key = $2`, above.Key, bad); err != nil {
		t.Fatalf("loop %s's parent chain: %v", bad, err)
	}
	for query, want := range map[string]int{
		"project=LOOP":                   http.StatusInternalServerError,
		"project=LOOP&limit=3&offset=0":  http.StatusOK,
		"project=LOOP&limit=3&offset=3":  http.StatusInternalServerError,
		"project=LOOP&limit=3&offset=90": http.StatusOK,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != want {
			t.Errorf("?%s: status=%d body=%s, want %d", query, response.Code, response.Body.String(), want)
		}
	}
	if page, ok := issuestest.ReadPage(t, handler, "project=LOOP&limit=3&offset=0"); ok {
		if got := issuestest.SummaryKeys(page.Issues); !slices.Equal(got, keys[0:3]) || page.Total != len(keys)+1 {
			t.Errorf("the page before the loop answered %v total %d, want %v total %d", got, page.Total, keys[0:3], len(keys)+1)
		}
	}
}

func issueFactText(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("render %v: %v", value, err)
	}
	return string(encoded)
}

func mainIssues(t *testing.T, database *store.Store, statement string, arguments []any) []displaymodel.IssueSummary {
	t.Helper()
	const advances, resolvedPriority = 8, 15
	rows, err := database.Pool.Query(t.Context(), statement, arguments...)
	if err != nil {
		t.Fatalf("run main's listing: %v", err)
	}
	defer rows.Close()
	var row apiMoveIssues.IssueSummaryRowForTest
	targets := slices.Delete(apiMoveIssues.IssueSummaryRowTargetsForTest(&row), advances, resolvedPriority)
	issues := []displaymodel.IssueSummary{}
	for rows.Next() {
		row = apiMoveIssues.IssueSummaryRowForTest{}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("read a row of main's listing: %v", err)
		}
		issue, err := apiMoveIssues.IssueSummaryRowResolveWithForTest(&row, nil)
		if err != nil {
			t.Fatalf("resolve a row of main's listing: %v", err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate main's listing: %v", err)
	}
	return issues
}

func holdToMainsIssues(t *testing.T, what string, got, want []displaymodel.IssueSummary) {
	t.Helper()
	if !slices.Equal(issuestest.SummaryKeys(got), issuestest.SummaryKeys(want)) {
		t.Fatalf("%s answers %v, want main's %v", what, issuestest.SummaryKeys(got), issuestest.SummaryKeys(want))
	}
	for index, issue := range got {
		if len(issue.Advances) != 0 || issue.AdvancesRevision != 0 || issue.MovedAt != nil || issue.MovedBy != nil {
			t.Fatalf("%s: %s advances %v at revision %d and was moved at %v by %v, want none of them in this fixture",
				what, issue.Key, issue.Advances, issue.AdvancesRevision, issue.MovedAt, issue.MovedBy)
		}
		issue.ResolvedPriority, issue.PriorityFrom = nil, nil
		if answered, stated := issueFactText(t, issue), issueFactText(t, want[index]); answered != stated {
			t.Errorf("%s answers\n%s\nwant main's\n%s", what, answered, stated)
		}
	}
}

type issueListFixture struct {
	handler  http.Handler
	server   *api.ServerForTest
	database *store.Store
	keys     []string
	closed   string
}

func newIssueListFixture(t *testing.T) issueListFixture {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	for _, project := range []string{"LIST", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	testserver.SetDefaultRepository(t, handler, "LIST", "acme/widgets")
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('LIST', 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (902, 'LIST', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('LIST', 'platform', 'The platform', '', null, 902, 1), ('LIST', 'api', 'Public API', '', 'platform', 902, 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the component model: %v", err)
		}
	}

	create := func(body map[string]any) string {
		t.Helper()
		body["project"], body["force"] = "LIST", true
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response).Key
	}
	root := create(map[string]any{"title": "Platform work", "repo": "acme/gadgets",
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}}})
	child := create(map[string]any{"title": "Service work", "parent": root, "priority": 1})
	grandchild := create(map[string]any{"title": "Endpoint work", "parent": child,
		"components": map[string]any{"mode": "explicit", "ids": []string{"api"}}})
	done := create(map[string]any{"title": "Finished child", "parent": child})
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+done,
		map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("finish %s: status=%d body=%s", done, response.Code, response.Body.String())
	}
	blocked := create(map[string]any{"title": "Blocked on two", "blocked_by": []string{root, child},
		"labels": []string{"frontend"}, "assignee": "bob"})
	create(map[string]any{"title": "Not architectural", "components": map[string]any{"mode": "none", "reason": "process"}})
	withSpec := create(map[string]any{"title": "Issue with a spec", "spec": "A spec\n"})
	closed := create(map[string]any{"title": "Closed with a question"})
	keys := []string{root, child, grandchild, done, blocked, withSpec, closed}

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked,
		map[string]any{"route": "role:reviewer"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("route %s: status=%d body=%s", blocked, response.Code, response.Body.String())
	}
	for _, key := range []string{root, grandchild, closed} {
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "What next on " + key + "?",
			"actor":    apitest.SessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("ask on %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx,
		`update issues set status = 'done', closed_at = now() where key = $1`, closed); err != nil {
		t.Fatalf("close %s: %v", closed, err)
	}
	if _, err := database.Pool.Exec(ctx,
		`insert into issue_component_members (issue_key, project_key, component_id) values ($1, 'LIST', 'retired-thing')`,
		grandchild); err != nil {
		t.Fatalf("retire a member of %s: %v", grandchild, err)
	}
	for _, key := range []string{root, grandchild, blocked, closed} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state",
			map[string]bool{"pinned": true}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("pin %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim",
		map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", child, response.Code, response.Body.String())
	}

	for _, bulk := range []struct {
		what      string
		statement string
	}{
		{"the other issues", `
			insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			select 'LIST-' || n, 'LIST', n, 'Bulk issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0'),
			       case when n % 5 = 0 then $1 else null end
			from generate_series(1000, 1300) n
		`},
		{"their blockers", `
			insert into issue_links (issue_key, target_key, kind)
			select 'LIST-' || n, $1, 'blocked_by' from generate_series(1000, 1300) n where n % 7 = 0
		`},
		{"their open asks", `
			insert into asks (issue_key, author, question)
			select 'LIST-' || n, '{"kind":"user","id":"alice"}', 'Bulk question ' || n
			from generate_series(1000, 1300) n where n % 11 = 0 and $1 <> ''
		`},
		{"another project's issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'OTHER-' || n, 'OTHER', n, 'Other issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0')
			from generate_series(1000, 1300) n where $1 <> ''
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement, root); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the seeded fixture: %v", err)
	}
	return issueListFixture{handler: handler, server: served, database: database, keys: keys, closed: closed}
}
