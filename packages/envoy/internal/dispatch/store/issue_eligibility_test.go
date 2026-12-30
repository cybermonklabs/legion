package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type eligibilityRig struct {
	database         *store.Store
	request          *store.Pool
	outsider, member context.Context
	issues, waiting  int
}

func newEligibilityRig(t *testing.T) *eligibilityRig {
	t.Helper()
	rig := &eligibilityRig{database: store.OpenLatestMigratedTestStore(t)}
	rig.exec(t, "seed the projects", `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	rig.openRequests(t)
	rig.outsider = store.WithViewer(t.Context(), store.Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}})
	rig.member = store.WithViewer(t.Context(), store.Viewer{Person: "member@example.com", Sees: []string{"PRIV", "PUB"}})
	return rig
}

func (rig *eligibilityRig) openRequests(t *testing.T) {
	t.Helper()
	var err error
	if rig.request, err = store.OpenRequestPool(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
}

func (rig *eligibilityRig) exec(t *testing.T, what, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *eligibilityRig) event(t *testing.T, issue string, seq int, kind string, payload map[string]any) {
	t.Helper()
	rig.exec(t, "record "+kind+" of "+issue, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}', $4, false)`, issue, seq, kind, payload)
}

func (rig *eligibilityRig) issue(t *testing.T, status, parent string) string {
	t.Helper()
	rig.issues++
	key := fmt.Sprintf("PRIV-%d", rig.issues)
	rig.exec(t, "seed "+key, `insert into issues (key, project_key, number, title, status, closed_at, parent_key, last_seq, created_by, rank)
		values ($1, 'PRIV', $2, $1, $3, case when $3 = 'done' then now() end, nullif($4, ''), 2, '{"kind":"user","id":"alice"}', 'V')`, key, rig.issues, status, parent)
	return key
}

func (rig *eligibilityRig) visible(t *testing.T) string {
	t.Helper()
	rig.waiting++
	key := fmt.Sprintf("PUB-%d", rig.waiting)
	rig.exec(t, "seed "+key, `insert into issues (key, project_key, number, title, created_by, rank) values ($1, 'PUB', $2, $1, '{"kind":"user","id":"alice"}', 'V')`, key, rig.waiting)
	return key
}

func (rig *eligibilityRig) link(t *testing.T, dependent string, blockers ...string) {
	t.Helper()
	rig.exec(t, "block "+dependent, `insert into issue_links (issue_key, kind, target_key) select $1, 'blocked_by', unnest($2::text[])`, dependent, blockers)
}

func (rig *eligibilityRig) task(t *testing.T, key, task string, merges any) {
	t.Helper()
	rig.exec(t, "seed the task "+task+" of "+key, `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'spec#' || $2 || '@1', $2, $3)`, key, task, merges)
}

func (rig *eligibilityRig) pull(t *testing.T, key string, number int, state, head, merge string) {
	t.Helper()
	rig.exec(t, fmt.Sprintf("seed the pull request %d of %s", number, key), `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha, pull_repository_id, pull_request_id)
		values ('acme/' || lower($1), $2::integer, $4, 'main', $3, $1, $5, $6::bigint, $6::bigint * 100 + $2::integer)`, key, number, state, head, merge, int64(rig.issues))
}

func (rig *eligibilityRig) finalized(t *testing.T, key string, number int, head, merge string) {
	t.Helper()
	rig.event(t, key, 3, "pull_request.finalized", map[string]any{"repository": "acme/" + key, "number": number, "state": "merged",
		"head": head, "merge": merge, "base": "main", "protected": true})
}

func (rig *eligibilityRig) attempt(t *testing.T, key, task string, placed any) string {
	t.Helper()
	run := uuid.NewString()
	rig.exec(t, "attempt the task "+task+" of "+key, `update workflow_task_slots set attempt = $2 where issue_key = $1 and task_id = $3`, key, run, task)
	rig.exec(t, "launch the task "+task+" of "+key, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($1, $2, 1, $3, 'task', 0, 1, 'worker', gen_random_uuid(), $4)`, key, run, task, placed)
	return run
}

func (rig *eligibilityRig) report(t *testing.T, key, task, state string, resultPull, placedPull int) {
	t.Helper()
	repository := "ACME/" + key
	run := rig.attempt(t, key, task, map[string]any{"repository": repository, "pull_request": placedPull})
	var result any
	if resultPull != 0 {
		result = map[string]any{"repository": repository, "number": resultPull}
	}
	rig.exec(t, "report the task "+task+" of "+key, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, reason, result_pull_request)
		values ($1, $2, 1, 'The work.', 'pass', '', '{}', $3, case when $3 = 'returned' then 'Do it again.' else '' end, $4)`, key, run, state, result)
}

type blockerDelivery = func(*testing.T, *eligibilityRig, string)

func deliverOneMerge(t *testing.T, rig *eligibilityRig, key string) {
	t.Helper()
	rig.task(t, key, "build", true)
	rig.pull(t, key, 1, "merged", "head", "merge")
	rig.exec(t, "bind the pull request of "+key, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/' || lower($1), 1, $1, 'spec#build@1')`, key)
	rig.finalized(t, key, 1, "head", "merge")
}

func deliverThroughMerges(steps int) blockerDelivery {
	return func(t *testing.T, rig *eligibilityRig, key string) {
		t.Helper()
		rig.task(t, key, "build", true)
		run := rig.attempt(t, key, "build", nil)
		rig.exec(t, "accept the report of "+key, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, pull_repository_id, pull_request_id)
			values ($1, $2, 1, 'The work.', 'pass', 'commit-0', '{}', $3::bigint, $3::bigint * 100 + 1)`, key, run, int64(rig.issues))
		commit := func(step int) string { return fmt.Sprintf("commit-%d", step) }
		for step := range steps + 1 {
			rig.pull(t, key, step+1, "merged", commit(step), commit(step+1))
		}
		rig.finalized(t, key, steps+1, commit(steps), commit(steps+1))
	}
}

func deliverAsReported(resultPull, placedPull int) blockerDelivery {
	return func(t *testing.T, rig *eligibilityRig, key string) {
		t.Helper()
		deliverOneMerge(t, rig, key)
		rig.exec(t, "unbind the pull request of "+key, `delete from workflow_task_pull_requests where issue_key = $1`, key)
		rig.report(t, key, "build", "accepted", resultPull, placedPull)
	}
}

func deliverBesideAnOpenPull(state string, resultPull, placedPull int) blockerDelivery {
	return func(t *testing.T, rig *eligibilityRig, key string) {
		t.Helper()
		deliverOneMerge(t, rig, key)
		rig.pull(t, key, 2, "open", "other", "")
		rig.task(t, key, "review", false)
		rig.report(t, key, "review", state, resultPull, placedPull)
	}
}

func closeAgain(seq int, disposition string) blockerDelivery {
	return func(t *testing.T, rig *eligibilityRig, key string) {
		t.Helper()
		rig.event(t, key, seq, "issue.closed", map[string]any{"status": "done", "close": map[string]any{"disposition": disposition}})
	}
}

func addTask(taskKey, merges, cancelled string) string {
	return `insert into workflow_task_slots (issue_key, task_key, task_id, merges, cancelled) values ($1, '` + taskKey + `', 'second', ` + merges + `, ` + cancelled + `)`
}

func addPull(number int, state, issue, head, merge, repositoryID string) string {
	return fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha, pull_repository_id, pull_request_id)
		select repo, %[1]d, '%[2]s', base_ref, '%[3]s', %[4]s, '%[5]s', %[6]s, pull_repository_id * 100 + %[1]d from pull_request_heads where issue_key = $1 and number = 1`,
		number, head, state, issue, merge, repositoryID)
}

func changePull(number int, change string) string {
	return fmt.Sprintf(`update pull_request_heads set %s where repo = 'acme/' || lower($1) and number = %d`, change, number)
}

func bindSecondPull(issue string) string {
	return `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) select 'acme/' || lower($1), 2, ` + issue + `, 'spec#other@1'`
}

func placeAgain(pull int) string {
	return fmt.Sprintf(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		select issue_key, run_id, 2, task, kind, place, start_no, session, gen_random_uuid(), jsonb_set(placement, '{pull_request}', '%d') from workflow_run_launches where issue_key = $1`, pull)
}

func placeTheEarlierAttempt(pull int) string {
	return fmt.Sprintf(`with earlier as (
			insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
			select issue_key, gen_random_uuid(), 2, task, kind, place, start_no, session, gen_random_uuid(), jsonb_set(placement, '{pull_request}', '%d')
			from workflow_run_launches where issue_key = $1 returning run_id)
		update workflow_task_slots set result_attempt = earlier.run_id from earlier where issue_key = $1 and attempt is not null`, pull)
}

func changeReport(change string) string {
	return `update workflow_run_reports set ` + change + ` where issue_key = $1`
}

func changeAttempt(change string) string {
	return `update workflow_task_slots set ` + change + ` where issue_key = $1 and attempt is not null`
}

func changeFinalized(change string) string {
	return `update events set payload = payload || '` + change + `' where issue_key = $1 and type = 'pull_request.finalized'`
}

func judgeAgain(seq int, protected bool) string {
	return fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select issue_key, %d, type, actor, payload || '{"protected": %t}', notify from events where issue_key = $1 and type = 'pull_request.finalized' and seq = 3`, seq, protected)
}

func changeInclusion(change string) string {
	return `update workflow_merge_inclusions set ` + change + ` where repo = 'acme/' || lower($1)`
}

func changeCarriedHead(change string) string {
	return `update workflow_task_carried_heads set ` + change + ` where issue_key = $1`
}

type blockerVariant struct {
	name, status, closed string
	child                bool
	deliver              func(*testing.T, *eligibilityRig, string)
	byStatus, counted    bool
}

func blockerVariants() []blockerVariant {
	variants := []blockerVariant{
		{name: "done with a verified close", status: "done", closed: model.IssueCloseVerified},
		{name: "done with an ordinary close", status: "done", closed: model.IssueCloseOrdinary, counted: true},
		{name: "done with a cancelled close", status: "done", closed: model.IssueCloseCancelled, counted: true},
		{name: "done with no recorded close", status: "done"},
		{name: "its done child with a verified close", status: "done", child: true, closed: model.IssueCloseVerified},
		{name: "reopened after a verified close", status: "todo", closed: model.IssueCloseVerified, byStatus: true, counted: true},
		{name: "one delivered merge", status: "in_progress", deliver: deliverOneMerge, byStatus: true},
		{name: "its child with one delivered merge", status: "in_progress", child: true, deliver: deliverOneMerge, byStatus: true, counted: true},
		{name: "one delivered and one owed merge", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.task(t, key, "second", true)
		}, byStatus: true, counted: true},
		{name: "one delivered merge and an unstamped task", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.task(t, key, "second", nil)
		}, byStatus: true, counted: true},
		{name: "one delivered merge and an open pull request of no task", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.pull(t, key, 2, "open", "other", "")
		}, byStatus: true, counted: true},
		{name: "a merge that lands through no other", status: "in_progress", deliver: deliverThroughMerges(0), byStatus: true, counted: true},
		{name: "a merge that lands through eight more", status: "in_progress", deliver: deliverThroughMerges(8), byStatus: true},
		{name: "a merge that lands through nine more", status: "in_progress", deliver: deliverThroughMerges(9), byStatus: true, counted: true},
	}
	for _, close := range []struct {
		name, first string
		child       bool
		then        blockerDelivery
		counted     bool
	}{
		{"with an ordinary close and then a verified one", model.IssueCloseOrdinary, false, closeAgain(2, model.IssueCloseVerified), false},
		{"with a verified close and then an ordinary one", model.IssueCloseVerified, false, closeAgain(2, model.IssueCloseOrdinary), true},
		{"with an ordinary close and then an event of another type", model.IssueCloseOrdinary, false, func(t *testing.T, rig *eligibilityRig, key string) {
			t.Helper()
			rig.event(t, key, 2, "issue.updated", map[string]any{"status": "done", "changed": []string{"title"}})
		}, true},
		{"with an ordinary close past its last event", "", false, closeAgain(3, model.IssueCloseOrdinary), false},
		{"with an ordinary close and one delivered merge", model.IssueCloseOrdinary, false, deliverOneMerge, false},
		{"as a child with an ordinary close and one delivered merge", model.IssueCloseOrdinary, true, deliverOneMerge, true},
	} {
		variants = append(variants, blockerVariant{name: "done " + close.name, status: "done", closed: close.first, child: close.child, deliver: close.then, counted: close.counted})
	}
	variants = append(variants, deliveryVariants()...)
	for _, status := range model.IssueStatuses {
		if status != "done" {
			variants = append(variants, blockerVariant{name: "in " + status, status: status, byStatus: true, counted: true})
		}
	}
	return variants
}

func deliveryVariants() []blockerVariant {
	const (
		held, met = true, false

		reportAnotherCommit = `update workflow_run_reports set commit_id = 'reported', result_pull_request = jsonb_build_object('repository', 'ACME/' || $1, 'number', 1) where issue_key = $1`
		includeTheReport    = `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included, accepted_attempt, accepted_report, repository_id, pull_number, pull_request_id)
			select lower(h.repo), r.commit_id, h.head_sha, 'commit-2', true, r.run_id, r.id, h.pull_repository_id, h.number, h.pull_request_id
			from workflow_run_reports r join pull_request_heads h using (issue_key, pull_request_id) where r.issue_key = $1`
		carryTheHead = `insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
			select r.issue_key, r.id, lower(h.repo), h.number, h.base_ref, 'base', h.head_sha
			from workflow_run_reports r join pull_request_heads h using (issue_key, pull_request_id) where r.issue_key = $1`
		returnASecondReport = `insert into workflow_run_reports (issue_key, run_id, launch, after_receipt, summary, verdict, commit_id, failed_tasks, state, reason)
			select issue_key, run_id, launch, id, summary, verdict, commit_id, failed_tasks, 'returned', 'Do it again.' from workflow_run_reports where issue_key = $1`
		reportInAnotherIssue = `with slot as (update workflow_task_slots set issue_key = 'PUB-1' where issue_key = $1 and attempt is not null),
				launch as (update workflow_run_launches set issue_key = 'PUB-1' where issue_key = $1)
			update workflow_run_reports set issue_key = 'PUB-1' where issue_key = $1`
		finalizeInAnotherIssue = `update events set issue_key = 'PUB-1', seq = (select coalesce(max(seq), 0) + 1 from events where issue_key = 'PUB-1')
			where issue_key = $1 and type = 'pull_request.finalized'`

		sameRepository = "pull_repository_id"
	)
	through := deliverThroughMerges(1)
	var variants []blockerVariant
	add := func(name string, counted bool, deliver blockerDelivery, changes ...string) {
		variants = append(variants, blockerVariant{name: name, status: "in_progress", byStatus: true, counted: counted, deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			t.Helper()
			deliver(t, rig, key)
			for _, change := range changes {
				rig.exec(t, "change the delivery of "+key+", "+name, change, key)
			}
		}})
	}
	for _, merge := range []struct {
		name    string
		deliver blockerDelivery
	}{{"one merge", deliverOneMerge}, {"a merge through another", through}} {
		for _, finalized := range []struct{ name, change string }{
			{"unprotected", `{"protected": false}`}, {"at another head", `{"head": "other"}`}, {"at another merge", `{"merge": "other"}`},
			{"on another base", `{"base": "other"}`}, {"under another number", `{"number": 9}`}, {"in another state", `{"state": "closed"}`},
			{"in another repository", `{"repository": "acme/other"}`},
		} {
			add(merge.name+", finalized "+finalized.name, held, merge.deliver, changeFinalized(finalized.change))
		}
		add(merge.name+", finalized under another issue", held, merge.deliver, finalizeInAnotherIssue)
		add(merge.name+", never finalized", held, merge.deliver, `delete from events where issue_key = $1 and type = 'pull_request.finalized'`)
		add(merge.name+", later judged unprotected", held, merge.deliver, judgeAgain(4, false))
		add(merge.name+", judged unprotected and then protected", met, merge.deliver, judgeAgain(4, false), judgeAgain(5, true))
	}

	add("the merge of a cancelled task", held, deliverOneMerge, `update workflow_task_slots set cancelled = true where issue_key = $1`)
	add("the merge of a task that does not merge", held, deliverOneMerge, `update workflow_task_slots set merges = false where issue_key = $1`)
	add("a closed pull request", held, deliverOneMerge, changePull(1, `state = 'closed'`))
	add("a merge with no merge commit", held, deliverOneMerge, changePull(1, `merge_commit_sha = ''`), changeFinalized(`{"merge": ""}`))
	add("a merge bound to another task", held, deliverOneMerge, `update workflow_task_pull_requests set task_key = 'spec#other@1' where issue_key = $1`)
	add("a merge bound to another issue", held, deliverOneMerge, `update workflow_task_pull_requests set issue_key = 'PUB-1' where issue_key = $1`)

	add("one merge beside a cancelled task", met, deliverOneMerge, addTask("spec#second@1", "true", "true"))
	add("one merge beside a task that does not merge", met, deliverOneMerge, addTask("spec#second@1", "false", "false"))
	add("one merge beside a cancelled unstamped task", met, deliverOneMerge, addTask("spec#second@1", "null", "true"))
	add("one merge beside an unstamped slot of no plan task", met, deliverOneMerge, addTask("second", "null", "false"))
	add("one merge beside a closed pull request of no task", met, deliverOneMerge, addPull(2, "closed", "issue_key", "other", "", sameRepository))
	add("one merge beside an open pull request of no issue", met, deliverOneMerge, addPull(2, "open", "null", "other", "", sameRepository))
	add("one merge beside an open pull request of another task", met, deliverOneMerge, addPull(2, "open", "issue_key", "other", "", sameRepository), bindSecondPull("$1"))
	add("one merge beside an open pull request of another issue's task", met, deliverOneMerge, addPull(2, "open", "issue_key", "other", "", sameRepository), bindSecondPull("'PUB-1'"))

	add("a merge its report names", met, deliverAsReported(1, 0))
	add("a merge its launch was placed on", met, deliverAsReported(0, 1))
	add("a merge its report names from another placement", met, deliverAsReported(1, 9))
	add("a merge its launch was placed on and its report does not name", held, deliverAsReported(9, 1))
	add("a merge that neither its report nor its launch names", held, deliverAsReported(0, 0))
	add("a merge its newest launch was not placed on", held, deliverAsReported(0, 1), placeAgain(9))
	add("a merge its newest launch alone was placed on", met, deliverAsReported(0, 9), placeAgain(1))
	add("a merge that a returned report names", held, deliverAsReported(1, 0), changeReport(`state = 'returned', reason = 'Do it again.'`))
	add("a merge that the report of a released attempt names", met, deliverAsReported(1, 0), changeAttempt(`result_attempt = attempt, attempt = null`))
	add("a merge that the report of an earlier attempt names", held, deliverAsReported(1, 0), changeAttempt(`result_attempt = attempt, attempt = gen_random_uuid()`))
	add("a merge that a launch of a released attempt was placed on", met, deliverAsReported(0, 1), changeAttempt(`result_attempt = attempt, attempt = null`))
	add("a merge that a launch of an earlier attempt was placed on", held, deliverAsReported(0, 0), placeTheEarlierAttempt(1))

	add("an open pull request that an accepted report names", met, deliverBesideAnOpenPull("accepted", 2, 0))
	add("an open pull request that an applied report names", met, deliverBesideAnOpenPull("applied", 2, 0))
	add("an open pull request that a returned report names", held, deliverBesideAnOpenPull("returned", 2, 0))
	add("an open pull request that a historical report names", held, deliverBesideAnOpenPull("historical", 2, 0))
	add("an open pull request that a launch was placed on", met, deliverBesideAnOpenPull("accepted", 0, 2))
	add("an open pull request that a launch was placed on and its report does not name", held, deliverBesideAnOpenPull("accepted", 9, 2))
	add("an open pull request that no report names", held, deliverBesideAnOpenPull("accepted", 0, 0))
	add("an open pull request whose number a report names in another repository", held, deliverBesideAnOpenPull("accepted", 2, 0), changeReport(`result_pull_request = result_pull_request || '{"repository": "acme/other"}'`))
	add("an open pull request that the report of a released attempt names", met, deliverBesideAnOpenPull("accepted", 2, 0), changeAttempt(`result_attempt = attempt, attempt = null`))
	add("an open pull request that the report of an earlier attempt names", held, deliverBesideAnOpenPull("accepted", 2, 0), changeAttempt(`result_attempt = attempt, attempt = gen_random_uuid()`))
	add("an open pull request that another issue's report names", held, deliverBesideAnOpenPull("accepted", 2, 0), reportInAnotherIssue)
	add("an open pull request that the newest launch alone was placed on", met, deliverBesideAnOpenPull("accepted", 0, 9), placeAgain(2))
	add("an open pull request that a launch of a released attempt was placed on", met, deliverBesideAnOpenPull("accepted", 0, 2), changeAttempt(`result_attempt = attempt, attempt = null`))
	add("an open pull request that a launch of an earlier attempt was placed on", held, deliverBesideAnOpenPull("accepted", 0, 0), placeTheEarlierAttempt(2))

	add("a merge through another by an applied report", met, through, changeReport(`state = 'applied'`))
	add("a merge through another by a returned report", held, through, changeReport(`state = 'returned', reason = 'Do it again.'`))
	add("a merge through another by the report of a released attempt", met, through, changeAttempt(`result_attempt = attempt, attempt = null`))
	add("a merge through another by the report of an earlier attempt", held, through, changeAttempt(`result_attempt = attempt, attempt = gen_random_uuid()`))
	add("a report of another pull request", held, through, changeReport(`pull_request_id = pull_request_id + 90`))
	add("a report of another repository", held, through, changeReport(`pull_repository_id = pull_repository_id + 1000`))
	add("a report of no commit", held, through, changeReport(`commit_id = ''`), changePull(1, `head_sha = ''`))
	add("a report of another commit", held, through, reportAnotherCommit)
	add("a source pull request of incomplete attribution", held, through, changePull(1, `attribution_complete = false`))
	add("a source pull request of no issue", held, through, changePull(1, `issue_key = null`))
	add("a source pull request that is closed", held, through, changePull(1, `state = 'closed'`))
	add("a source pull request with no merge commit", held, through, changePull(1, `merge_commit_sha = ''`), changePull(2, `head_sha = ''`), changeFinalized(`{"head": ""}`))
	add("a source pull request with no identity", held, through, changePull(1, `pull_request_id = 0`), changeReport(`pull_request_id = 0`))
	add("a source pull request with no repository identity", held, through, changePull(1, `pull_repository_id = 0`), changePull(2, `pull_repository_id = 0`), changeReport(`pull_repository_id = 0`))
	add("a landed pull request of incomplete attribution", held, through, changePull(2, `attribution_complete = false`))
	add("a landed pull request of no issue", held, through, changePull(2, `issue_key = null`))
	add("a landed pull request finalized in another issue", met, through, changePull(2, `issue_key = 'PUB-1'`), finalizeInAnotherIssue)
	add("a landed pull request that is closed", held, through, changePull(2, `state = 'closed'`))
	add("a landed pull request with no merge commit", held, through, changePull(2, `merge_commit_sha = ''`), changeFinalized(`{"merge": ""}`))
	add("a landed pull request on another base", held, through, changePull(2, `base_ref = 'other'`), changeFinalized(`{"base": "other"}`))
	add("a landed pull request of another repository identity", held, through, changePull(2, `pull_repository_id = pull_repository_id + 1000`))
	add("a landed pull request with no identity", held, through, changePull(2, `pull_request_id = 0`))
	add("a landed pull request with the identity of its source", held, through, changePull(2, `pull_request_id = pull_request_id - 1`))
	add("a merge that a closed pull request stops", held, deliverThroughMerges(2), changePull(2, `state = 'closed'`))
	add("a merge beside a closed pull request at its commit", met, through, addPull(0, "closed", "issue_key", "commit-1", "commit-9", sameRepository))
	add("a merge beside a merged pull request with no merge commit at its commit", met, through, addPull(0, "merged", "issue_key", "commit-1", "", sameRepository))
	add("a merge beside a later merged pull request at its commit", met, through, addPull(9, "merged", "issue_key", "commit-1", "commit-9", sameRepository))
	add("a merge beside an earlier merged pull request at its commit", held, through, addPull(0, "merged", "issue_key", "commit-1", "commit-9", sameRepository))
	add("a landed merge that another repository identity's pull request carries on", held, through, addPull(9, "closed", "issue_key", "commit-2", "", "pull_repository_id + 1000"))
	add("a landed merge that another repository identity's pull request carries on to another base", met, through, addPull(9, "closed", "issue_key", "commit-2", "", "pull_repository_id + 1000"), changePull(9, `base_ref = 'other'`))

	add("another commit that the merge includes", met, through, reportAnotherCommit, includeTheReport)
	for _, change := range []string{
		`included = false`, `repo = 'acme/other'`, `reported_sha = 'other'`, `head_sha = 'other'`, `merge_sha = 'other'`, `accepted_attempt = gen_random_uuid()`,
		`accepted_report = gen_random_uuid()`, `repository_id = repository_id + 1`, `pull_number = pull_number + 1`, `pull_request_id = pull_request_id + 1`,
	} {
		add("another commit that the merge includes, but "+change, held, through, reportAnotherCommit, includeTheReport, changeInclusion(change))
	}
	add("another commit whose head is carried", met, through, reportAnotherCommit, carryTheHead)
	add("another commit whose head is carried and withdrawn after it landed", met, through, reportAnotherCommit, carryTheHead, changeCarriedHead(`joined_withdrawn = true, landed_sha = 'commit-1'`))
	add("another commit whose head is carried for another report", held, through, reportAnotherCommit, returnASecondReport, carryTheHead,
		changeCarriedHead(`receipt_id = (select id from workflow_run_reports where issue_key = $1 and state = 'returned')`))
	for _, change := range []string{
		`joined_withdrawn = true`, `joined_withdrawn = true, landed_sha = 'other'`, `repository = 'acme/other'`, `pull_request = pull_request + 1`,
		`base_ref = 'other'`, `head_sha = 'other'`, `issue_key = 'PUB-1'`,
	} {
		add("another commit whose head is carried, but "+change, held, through, reportAnotherCommit, carryTheHead, changeCarriedHead(change))
	}
	return variants
}

func (rig *eligibilityRig) countPlannedMerges(t *testing.T, counted bool) {
	t.Helper()
	rig.exec(t, "count planned merges", fmt.Sprintf(`create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select %t $$`, counted))
	rig.openRequests(t)
}

func TestWhetherAnUnseenBlockerHoldsAnIssueIsDecidedAsItsOwnerDecides(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	variants := blockerVariants()
	waiting, blockers := make([]string, len(variants)), make([]string, len(variants))
	for index, variant := range variants {
		parent := ""
		waiting[index] = rig.visible(t)
		if variant.child {
			parent = waiting[index]
		}
		blocker := rig.issue(t, variant.status, parent)
		blockers[index] = blocker
		if variant.closed != "" {
			rig.event(t, blocker, 1, "issue.closed", map[string]any{"status": "done", "close": map[string]any{"disposition": variant.closed}})
		}
		if variant.deliver != nil {
			variant.deliver(t, rig, blocker)
		}
		rig.link(t, waiting[index], blocker)
	}
	var seen int
	if err := rig.request.QueryRow(rig.outsider, `select count(*) from issues where project_key = 'PRIV'`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the outsider sees %d blockers, want none: %v", seen, err)
	}
	compare := func(when string, holds func(blockerVariant) bool) {
		t.Helper()
		bound := func(unmet string) string {
			return `select jsonb_object_agg(d.key, to_jsonb(` + unmet + `)) from issues d where d.key = any($1::text[])`
		}
		named, requested := bound(store.IssueUnmetBlockersOf("d.key")), bound(store.RequestUnmetBlockersOf("d.key"))
		var decided map[string]*bool
		var owner, member, outsider map[string][]*string
		read := func(who string, row pgx.Row, into any) {
			t.Helper()
			if err := row.Scan(into); err != nil {
				t.Fatalf("%s, as %s: %v", when, who, err)
			}
		}
		read("the owner", rig.database.Pool.QueryRow(t.Context(), named, waiting), &owner)
		read("a member", rig.request.QueryRow(rig.member, requested, waiting), &member)
		read("an outsider", rig.request.QueryRow(rig.outsider, requested, waiting), &outsider)
		read("an outsider who asks", rig.request.QueryRow(rig.outsider, `select jsonb_object_agg(key, public.dispatch_issue_has_unmet_blocker(key)) from unnest($1::text[]) key`,
			waiting), &decided)
		for index, variant := range variants {
			key, want := waiting[index], holds(variant)
			wantNamed, wantUnnamed := "[]", "[]"
			if want {
				wantNamed, wantUnnamed = "["+blockers[index]+"]", "[null]"
			}
			got := decisionText(decided[key])
			if got != fmt.Sprint(want) {
				t.Errorf("%s, a hidden blocker %s holds its issue: %s, want %t", when, variant.name, got, want)
			}
			if held := fmt.Sprint(len(owner[key]) > 0); got != held {
				t.Errorf("%s, with a hidden blocker %s, dispatch_issue_has_unmet_blocker decides %s and the texts of IssueBlockerFact and IssueBlockerDecisionJoin decide %s", when, variant.name, got, held)
			}
			for who, answer := range map[string]struct {
				unmet []*string
				want  string
			}{"the owner": {owner[key], wantNamed}, "a member": {member[key], wantNamed}, "an outsider": {outsider[key], wantUnnamed}} {
				if got := unmetText(answer.unmet); got != answer.want {
					t.Errorf("%s, with a hidden blocker %s, %s reads the unmet blockers %s, want %s", when, variant.name, who, got, answer.want)
				}
			}
		}
	}
	compare("by status alone", func(v blockerVariant) bool { return v.byStatus })
	rig.countPlannedMerges(t, true)
	compare("with planned merges", func(v blockerVariant) bool { return v.counted })
}

func decisionText(decision *bool) string {
	if decision == nil {
		return "null"
	}
	return fmt.Sprint(*decision)
}

func unmetText(unmet []*string) string {
	names := make([]string, len(unmet))
	for index, key := range unmet {
		names[index] = "null"
		if key != nil {
			names[index] = *key
		}
	}
	return "[" + strings.Join(names, " ") + "]"
}

const hasUnmetBlocker = `select public.dispatch_issue_has_unmet_blocker($1)`

func TestWhetherAnIssueIsHeldIsRefusedToACallerWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	held, free, hiddenHeld, hiddenFree := rig.visible(t), rig.visible(t), rig.issue(t, "todo", ""), rig.issue(t, "todo", "")
	open, done := rig.issue(t, "todo", ""), rig.issue(t, "done", "")
	for issue, blocker := range map[string]string{held: open, free: done, hiddenHeld: open, hiddenFree: done} {
		rig.link(t, issue, blocker)
	}
	nobody := store.WithViewer(t.Context(), store.Viewer{})
	for _, ask := range []struct {
		name   string
		caller context.Context
		issue  string
		want   string
	}{
		{"a visible issue that is held", rig.outsider, held, "true"},
		{"a visible issue that is free", rig.outsider, free, "false"},
		{"an issue that a member sees", rig.member, hiddenHeld, "true"},
		{"a free issue that a member sees", rig.member, hiddenFree, "false"},
		{"a hidden issue that is held", rig.outsider, hiddenHeld, "null"},
		{"a hidden issue that is free", rig.outsider, hiddenFree, "null"},
		{"a hidden blocker of a visible issue", rig.outsider, open, "null"},
		{"a caller who sees no project", nobody, held, "null"},
		{"a key that no issue has", rig.outsider, "NONE-1", "null"},
	} {
		t.Run(ask.name, func(t *testing.T) {
			var got *bool
			if err := rig.request.QueryRow(ask.caller, hasUnmetBlocker, ask.issue).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if text := decisionText(got); text != ask.want {
				t.Errorf("whether %s is held: %s, want %s", ask.issue, text, ask.want)
			}
		})
	}
	for _, issue := range []string{hiddenHeld, hiddenFree} {
		var unmet []*string
		if err := rig.request.QueryRow(rig.outsider, `select `+store.RequestUnmetBlockersOf("$1"), issue).Scan(&unmet); err != nil || unmetText(unmet) != "[null]" {
			t.Errorf("the unmet blockers of %s, which the caller does not see, are %s (%v), want [null]: what is not decided holds the issue", issue, unmetText(unmet), err)
		}
	}
}

func TestARequestCannotTellWhichHiddenBlockerHoldsAnIssue(t *testing.T) {
	t.Parallel()
	worlds := map[string][]string{
		"the first blocker done and the second open": {"done", "todo"},
		"the first blocker open and the second done": {"todo", "done"},
		"both blockers open":                         {"todo", "todo"},
		"one blocker alone, open":                    {"todo"},
	}
	answers := map[string]string{}
	for name, statuses := range worlds {
		rig := newEligibilityRig(t)
		issue := rig.visible(t)
		var blockers []string
		for _, status := range statuses {
			blockers = append(blockers, rig.issue(t, status, ""))
		}
		rig.link(t, issue, blockers...)
		var told strings.Builder
		for _, asked := range []string{issue, "PRIV-1", "PRIV-2", "NONE-1"} {
			var held *bool
			if err := rig.request.QueryRow(rig.outsider, hasUnmetBlocker, asked).Scan(&held); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&told, "%s: %s; ", asked, decisionText(held))
		}
		var unmet []*string
		if err := rig.request.QueryRow(rig.outsider, `select `+store.RequestUnmetBlockersOf("$1"), issue).Scan(&unmet); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&told, "unmet %s", unmetText(unmet))
		answers[name] = told.String()
		if !strings.HasPrefix(answers[name], issue+": true; ") {
			t.Errorf("with %s, a request is told %q, want its issue held", name, answers[name])
		}
	}
	for name, told := range answers {
		if other := answers["one blocker alone, open"]; told != other {
			t.Errorf("a request is told %q with %s, and %q with one blocker alone, open", told, name, other)
		}
	}
	rig := newEligibilityRig(t)
	rows, err := rig.database.Pool.Query(t.Context(), `select p.oid::regprocedure::text from pg_proc p
		where p.prosecdef and has_function_privilege($1::name, p.oid, 'execute') and (p.proname like '%blocker%' or p.prosrc like '%issue_unmet_blockers%') order by 1`, store.RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	callable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"dispatch_issue_has_unmet_blocker(text)"}; err != nil || !slices.Equal(callable, want) {
		t.Errorf("a request may call %v as the owner to judge blockers (%v), want %v alone", callable, err, want)
	}
}

func TestAReadOfWhetherAnIssueIsHeldNeedsItsOwnerRule(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	issue := rig.visible(t)
	rig.link(t, issue, rig.issue(t, "todo", ""))
	statement := `select ` + store.RequestUnmetBlockersOf("$1")
	for _, declared := range []struct {
		rules   []store.OwnerRule
		refused bool
	}{{nil, true}, {[]store.OwnerRule{store.OwnerReadsIssueInheritance}, true}, {[]store.OwnerRule{store.OwnerReadsIssueEligibility}, false}} {
		ctx := store.WithOwnerRules(rig.outsider, "GET /probe", declared.rules)
		var unmet []*string
		if err := rig.request.QueryRow(ctx, statement, issue).Scan(&unmet); errors.Is(err, store.ErrOwnerRuleNotDeclared) != declared.refused || !declared.refused && (err != nil || unmetText(unmet) != "[null]") {
			t.Errorf("a route that declares %q reads %s: %v, want it refused: %t", declared.rules, unmetText(unmet), err, declared.refused)
		}
	}
}
