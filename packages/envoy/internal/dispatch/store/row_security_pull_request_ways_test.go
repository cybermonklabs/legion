package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// itemWay is a write that changes the keys of the rows about pull request 1, and the one thing that carries it to them.
// Such a row takes its keys from the item alone, so a fresh stamp of the row cannot show that the write was missed.
type itemWay struct {
	name string
	// without takes that one thing out. An empty one leaves out the settlement of the write's mark.
	without string
	before  []string
	write   []string
	// ofCommit reads the run of the commit early in place of the review of the number.
	ofCommit bool
	project  string
	// held is whether the row holds project before the write, and holds whether it does after it.
	held, holds bool
}

const (
	wayRows = `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
			values (7, 1, 'acme/widgets', 'early', now(), now(), 1, 1, 'early', true);
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) values ('acme/widgets', 1, 'carol', 1, 'APPROVED', 'first', now())`

	openedFirst = `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source) values ('acme/widgets', 1, 'first', 'work', 'open', 'KEYCASE-1', 'title_body')`
	openedEarly = `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source) values ('acme/widgets', 1, 'early', 'work', 'open', 'KEYCASE-1', 'title_body')`
	pushedEarly = `update pull_request_heads set head_sha = 'early' where number = 1`
	formerEarly = `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 1, 'early')`
	formerOther = `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 1, 'other')`
	linkedOther = `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-2', 'https://github.com/acme/widgets/pull/1', 'url')`
	boundOther  = `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', 1, 'KEYCASE-2', 'default/work')`
	delivered   = `insert into delivery_pull_requests (repo, number, title, url, author, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo, attribution_inputs_stale)
		values ('acme/widgets', 1, 'Work', 'https://github.com/acme/widgets/pull/1', 'carol', 'KEYCASE-1', '{KEYCASE-1}', '{}', '{}', '{}', '{}', '{}', '{}', 'acme/widgets', false)`
	namesAnother = `update delivery_pull_requests set issue_key = null, attribution_title_keys = '{KEYCASE-9}' where number = 1`
	ownIssueHeld = `update issues set repo = 'acme/widgets' where key = 'KEYCASE-1'`
	citedAway    = `update projects set default_repo = 'acme/elsewhere' where key = 'SEEDB'`
	citesAnother = `update delivery_pull_requests set attribution_cited_issues = '{https://github.com/acme/widgets/issues/60}' where number = 1`
	linkedCited  = `insert into issue_external_links (issue_key, url, kind) values ('KEYCASE-2', 'https://github.com/acme/widgets/issues/60', 'url')`
	// unstoredItem leaves the pull request as a release before the items stored it.
	unstoredItem = `set local session_replication_role = replica; delete from pull_request_item_heads; delete from pull_request_items;
		update pull_request_heads set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null;
		update ci_workflow_runs set target_project_keys = '{}'; set local session_replication_role = origin`
	filledClaims = `select fill_pull_request_item_claims('acme/widgets', 1)`

	withoutNewItems    = `create or replace trigger zz_row_security_propagate after update on pull_request_items for each row execute function pull_request_items_row_security_propagate()`
	withoutItemChanges = `create or replace trigger zz_row_security_propagate after insert on pull_request_items for each row execute function pull_request_items_row_security_propagate()`
	withoutNewCommits  = `create or replace trigger zz_row_security_propagate after update on pull_request_item_heads for each row execute function pull_request_item_heads_row_security_propagate()`
	withoutHeadChanges = `create or replace trigger zz_row_security_propagate after insert on pull_request_item_heads for each row execute function pull_request_item_heads_row_security_propagate()`
)

func withoutTrigger(table, name string) string {
	return "alter table " + table + " disable trigger " + name
}

var itemWays = []itemWay{
	{name: "a new pull request", without: withoutTrigger("pull_request_heads", "pull_request_heads_item_claims_insert"), write: []string{openedEarly}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a pushed commit", without: withoutTrigger("pull_request_heads", "pull_request_heads_item_claims_update"), before: []string{openedFirst}, write: []string{pushedEarly}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a head that is gone keeps its claim", without: withoutTrigger("pull_request_heads", "pull_request_heads_item_claims_delete"), before: []string{openedFirst}, write: []string{`delete from pull_request_heads`, linkedOther}, project: "SEEDA", held: true, holds: true},
	{name: "a commit that only an older push names", without: withoutTrigger("pull_request_former_heads", "pull_request_former_heads_item_heads_insert"), before: []string{openedFirst}, write: []string{formerEarly}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a former head that changes", without: withoutTrigger("pull_request_former_heads", "pull_request_former_heads_item_heads_update"), before: []string{openedFirst, formerOther}, write: []string{`update pull_request_former_heads set head_sha = 'early'`}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a former head that goes before its item is stored", without: withoutTrigger("pull_request_former_heads", "pull_request_former_heads_item_heads_delete"), before: []string{openedFirst, formerEarly, unstoredItem}, write: []string{`delete from pull_request_former_heads`, filledClaims}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a delivery row", without: withoutTrigger("delivery_pull_requests", "delivery_pull_requests_item_claims_insert"), write: []string{delivered}, project: "SEEDA", holds: true},
	{name: "a delivery row that names another issue", without: withoutTrigger("delivery_pull_requests", "delivery_pull_requests_item_claims_update"), before: []string{delivered}, write: []string{`update delivery_pull_requests set issue_key = 'KEYCASE-2', attribution_title_keys = '{KEYCASE-2}'`}, project: "SEEDB", holds: true},
	{name: "a delivery row that is gone keeps its claim", without: withoutTrigger("delivery_pull_requests", "delivery_pull_requests_item_claims_delete"), before: []string{delivered}, write: []string{`delete from delivery_pull_requests`, linkedOther}, project: "SEEDA", held: true, holds: true},
	{name: "a link that joins", without: withoutTrigger("issue_external_links", "issue_external_links_item_claims_insert"), before: []string{openedFirst}, write: []string{linkedOther}, project: "SEEDB", holds: true},
	{name: "a link that moves to another issue", without: withoutTrigger("issue_external_links", "issue_external_links_item_claims_update"), before: []string{openedFirst, linkedOther}, write: []string{`update issue_external_links set issue_key = 'KEYCASE-3' where issue_key = 'KEYCASE-2'`}, project: "GAMMA", holds: true},
	{name: "a link that goes", without: withoutTrigger("issue_external_links", "issue_external_links_item_claims_delete"), before: []string{openedFirst, linkedOther}, write: []string{`delete from issue_external_links where issue_key = 'KEYCASE-2'`}, project: "SEEDB", held: true},
	{name: "a task that binds it", without: withoutTrigger("workflow_task_pull_requests", "workflow_task_pull_requests_item_claims_insert"), before: []string{openedFirst}, write: []string{boundOther}, project: "SEEDB", holds: true},
	{name: "a binding that moves to another issue", without: withoutTrigger("workflow_task_pull_requests", "workflow_task_pull_requests_item_claims_update"), before: []string{openedFirst, boundOther}, write: []string{`update workflow_task_pull_requests set issue_key = 'KEYCASE-3' where issue_key = 'KEYCASE-2'`}, project: "GAMMA", holds: true},
	{name: "a binding that goes", without: withoutTrigger("workflow_task_pull_requests", "workflow_task_pull_requests_item_claims_delete"), before: []string{openedFirst, boundOther}, write: []string{`delete from workflow_task_pull_requests where issue_key = 'KEYCASE-2'`}, project: "SEEDB", held: true},
	{name: "an issue that is named before it is stored", without: withoutTrigger("issues", "issues_item_claims_insert"), before: []string{delivered, namesAnother}, write: []string{`insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-9', 'SEEDB', 9, 'named early', '00000000000000000009', '{"kind":"user","id":"carol"}')`}, project: "SEEDB", holds: true},
	{name: "a cited issue that moves into the repository", without: withoutTrigger("issues", "issues_item_claims_update"), before: []string{ownIssueHeld, citedAway, delivered, linkedCited, citesAnother}, write: []string{`update issues set repo = 'acme/widgets' where key = 'KEYCASE-2'`}, project: "SEEDB", holds: true},
	{name: "a cited issue whose project moves into the repository", without: withoutTrigger("projects", "projects_item_claims_update"), before: []string{ownIssueHeld, citedAway, delivered, linkedCited, citesAnother}, write: []string{`update projects set default_repo = 'acme/widgets' where key = 'SEEDB'`}, project: "SEEDB", holds: true},
	{name: "a new item passes its keys on", without: withoutNewItems, write: []string{openedFirst}, project: "SEEDA", holds: true},
	{name: "a changed item passes its keys on", without: withoutItemChanges, before: []string{openedFirst}, write: []string{linkedOther}, project: "SEEDB", holds: true},
	{name: "a new commit of an item passes its keys on", without: withoutNewCommits, before: []string{openedFirst}, write: []string{formerEarly}, ofCommit: true, project: "SEEDA", holds: true},
	{name: "a changed commit of an item passes its keys on", without: withoutHeadChanges, before: []string{openedEarly}, write: []string{linkedOther}, ofCommit: true, project: "SEEDB", holds: true},
	{name: "the settled mark of an earlier build", before: []string{openedFirst}, write: []string{formerEarly}, ofCommit: true, project: "SEEDA", holds: true},
}

func TestEachWayIntoARowAboutAPullRequestIsTheOnlyOne(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedMoveIssues(t, database)
	holds := func(tx pgx.Tx, way itemWay) bool {
		t.Helper()
		row := `select 'row' as place, to_jsonb(t) as held from pull_request_reviews t where t.number = 1`
		if way.ofCommit {
			row = `select 'row' as place, to_jsonb(t) as held from ci_workflow_runs t where t.run_id = 7`
		}
		held := itemTargetsOf(t, tx, row)["row"]
		if len(held) != 1 || held[0] == nil {
			t.Fatalf("%s: the row targets %v, want one row with keys", way.name, held)
		}
		return slices.Contains(held[0], way.project)
	}
	for _, way := range itemWays {
		for _, taken := range []bool{false, true} {
			inRolledBack(t, database, func(tx pgx.Tx) {
				asWriter(t, tx, false, 1, append([]string{wayRows}, way.before...)...)
				ownerExec(t, tx, `select settle_pull_request_item_claim_marks('acme/widgets', 1)`)
				if held := holds(tx, way); held != way.held {
					t.Fatalf("%s: before the write the row holds %s: %t, want %t", way.name, way.project, held, way.held)
				}
				settles := true
				if taken && way.without == "" {
					settles = false
				} else if taken {
					ownerExec(t, tx, `set constraints all immediate`)
					ownerExec(t, tx, way.without)
				}
				ownerExec(t, tx, `select set_config('dispatch.pull_request_item_writers', $1, true)`, map[bool]string{true: "[]", false: `["acme/widgets#1"]`}[way.without == ""])
				for _, statement := range way.write {
					ownerExec(t, tx, statement)
				}
				if settles {
					ownerExec(t, tx, `select settle_pull_request_item_claim_marks('acme/widgets', 1)`)
				}
				if held := holds(tx, way); held != (way.holds != taken) {
					t.Errorf("%s, with its one way in taken out: %t: the row holds %s: %t", way.name, taken, way.project, held)
				}
			})
		}
	}

	var installed []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(format('alter table %s disable trigger %s', tgrelid::regclass, tgname)) from pg_trigger t join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and p.prosrc ~ '(maintain|refresh_issue)_pull_request_item_claims'`).Scan(&installed); err != nil {
		t.Fatal(err)
	}
	var covered []string
	for _, way := range itemWays {
		if strings.HasPrefix(way.without, "alter table ") {
			covered = append(covered, way.without)
		}
	}
	slices.Sort(installed)
	slices.Sort(covered)
	if !slices.Equal(covered, installed) {
		t.Errorf("the ways take out %v, and the triggers that write an item are %v", covered, installed)
	}
}

func TestTheCheckOfTheItemsFindsAWriteThatNoItemTook(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 1, "first", "KEYCASE-1", "title_body")
	apart := func(want ...string) {
		t.Helper()
		found, err := database.ItemsApartFromTheirSourcesForTest(t.Context())
		if err != nil || !slices.Equal(found, want) {
			t.Errorf("the check finds %q (%v), want %q", found, err, want)
		}
	}
	missed := func(table, trigger, write string) {
		t.Helper()
		changeRow(t, database, withoutTrigger(table, trigger))
		changeRow(t, database, write)
		changeRow(t, database, "alter table "+table+" enable trigger "+trigger)
	}
	settleItems(t, database)
	apart()
	changeRow(t, database, linkedOther)
	apart()
	settleItems(t, database)
	apart()
	missed("pull_request_former_heads", "pull_request_former_heads_item_heads_insert", formerEarly)
	commit := "the item of acme/widgets#1 holds no commit early, which pull_request_former_heads names"
	apart(commit)
	missed("issue_external_links", "issue_external_links_item_claims_delete", `delete from issue_external_links where issue_key = 'KEYCASE-2'`)
	apart(commit, "the item of acme/widgets#1 holds the claims {KEYCASE-1,KEYCASE-2} f t t, and its sources give {KEYCASE-1} f t t")
}
