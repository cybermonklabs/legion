package mergebotstore_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestEachCarriedIssueGetsItsEntryChangeAndTheControllerNone(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee,default_repo) values ('QA','Queue A','alice','acme/widgets'),('QB','Queue B','alice','acme/widgets')`,
		`insert into issues(key,project_key,number,title,created_by,rank,mode) values
		 ('QA-1','QA',1,'First','{"kind":"system","id":"test"}','U','a2'),
		 ('QB-1','QB',1,'Second','{"kind":"system","id":"test"}','U','a1')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	g := group(t, pool, "acme/widgets", day)
	g.Members = []mergebot.Member{
		{Number: 7, Head: strings.Repeat("a", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "QA-1", Project: "QA"}},
		{Number: 8, Head: strings.Repeat("b", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "QB-1", Project: "QB"}},
	}
	g.LeftOut = nil
	record(t, s, g)
	staging := mergebot.Staging{Repo: g.Repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members, StartedMode: mergebot.ModeLand}
	if ok, err := s.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("stage members: %t, %v", ok, err)
	}
	if ok, err := s.RecordStagingBuild(ctx, g.Repo, staging.ID, strings.Repeat("d", 40), "tree", []string{"layer-one", "layer-two"}); err != nil || !ok {
		t.Fatalf("record group build: %t, %v", ok, err)
	}
	ref := "automation/merge-bot/" + staging.ID.String() + "/1"
	if ok, err := s.IntendPush(ctx, g.Repo, staging.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: ref, Reason: mergebot.PushFirst}); err != nil || !ok {
		t.Fatalf("intend push: %t, %v", ok, err)
	}
	if ok, err := s.MarkPushSent(ctx, g.Repo, staging.ID, 1); err != nil || !ok {
		t.Fatalf("send push: %t, %v", ok, err)
	}
	if ok, err := s.RecordStagingRun(ctx, g.Repo, staging.ID, 1, 101); err != nil || !ok {
		t.Fatalf("record the merge group start: %t, %v", ok, err)
	}
	if ok, err := s.EndStaging(ctx, g.Repo, staging.ID, 1, 101, mergebot.StagingSplits, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end staging: %t, %v", ok, err)
	}
	rows, err := pool.Query(ctx, `select issue_key,payload from events where type='merge_queue.entry_changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	states := make(map[string][]string)
	entries := make(map[string]string)
	for rows.Next() {
		var issue *string
		var event engineevent.MergeQueueEntryChangedArchitect
		if err := rows.Scan(&issue, &event); err != nil {
			t.Fatal(err)
		}
		if issue == nil || (*issue != "QA-1" && *issue != "QB-1") {
			t.Fatalf("queue event escaped its issue: %v", issue)
		}
		if event.Payload.EntryID == "" || (entries[*issue] != "" && entries[*issue] != event.Payload.EntryID) {
			t.Fatalf("%s entry ID changed: %s to %s", *issue, entries[*issue], event.Payload.EntryID)
		}
		entries[*issue] = event.Payload.EntryID
		states[*issue] = append(states[*issue], event.Payload.State)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if entries["QA-1"] == entries["QB-1"] || strings.Join(states["QA-1"], ",") != "queued,building,failed" || strings.Join(states["QB-1"], ",") != "queued,building,failed" {
		t.Fatalf("entry states = %v, IDs = %v; want queued, building and failed for both issues", states, entries)
	}
	var body json.RawMessage
	if err := pool.QueryRow(ctx, `select engine_payload->'payload' from events where type='merge_queue.entry_changed' and issue_key='QA-1' order by id limit 1`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var engine map[string]any
	if err := json.Unmarshal(body, &engine); err != nil || len(engine) != 2 || engine["entry_id"] != entries["QA-1"] || engine["state"] != "queued" {
		t.Fatalf("engine payload = %s (%v); want only entry_id and state", body, err)
	}
	if strings.Contains(string(body), "acme") || strings.Contains(string(body), g.Members[0].Head) {
		t.Fatalf("engine payload exposes the repository or head in its entry ID: %s", body)
	}
}

func TestQueueRefusalsNameOnlyTheMemberAndIssueThatOwnThem(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee,default_repo) values ('QA','Queue','alice','acme/widgets')`,
		`insert into issues(key,project_key,number,title,created_by,rank,mode,claimed_by,claimed_at) values
		 ('QA-1','QA',1,'First','{"kind":"system","id":"test"}','U','a2','{"kind":"session","id":"architect-one"}',clock_timestamp()),
		 ('QA-2','QA',2,'Second','{"kind":"system","id":"test"}','V','a2','{"kind":"session","id":"architect-two"}',clock_timestamp())`,
		`insert into work_records(issue_key,record_revision) values ('QA-2',1)`,
		`insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ('acme/widgets',7,'QA-2','carried','QA-1')`,
		`insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests) values
		 ('QA-2',1,1,'repository','[{"repo":"acme/widgets","number":7,"task_id":"carried","carrier_issue":"QA-1"}]')`,
		`insert into work_session_requests(request_id,issue_key,task_id,role,state,session_id,run_epoch,mode_epoch)
		 select '00000000-0000-4000-8000-000000000007',key,'work','tester','reported','replacement-tester',run_epoch,mode_epoch from issues where key='QA-1'`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const request = "00000000-0000-4000-8000-000000000007"
	g := group(t, pool, "acme/widgets", day)
	g.Members = nil
	g.LeftOut = []mergebot.LeftOut{
		{Number: 7, Head: strings.Repeat("a", 40), Rank: mergewindow.DeliveryRank{IssueKey: "QA-1", Project: "QA"},
			Reason: mergebot.LeftOutIssueResultsNotPassed, Failing: []string{"own-test"},
			Refusals: []mergebot.CheckRefusal{{CheckID: "own-test", Reason: "the recorded test failed", RequestID: request, SessionID: "tester-one"}}},
		{Number: 8, Head: strings.Repeat("b", 40), Rank: mergewindow.DeliveryRank{IssueKey: "QA-2", Project: "QA"},
			Reason: mergebot.LeftOutIssueResultsNotPassed, Failing: []string{"foreign-test"}},
	}
	record(t, s, g)
	stored, ok, err := s.LastGroup(ctx, g.Repo)
	if err != nil || !ok || len(stored.LeftOut) != 2 || len(stored.LeftOut[0].Refusals) != 1 || stored.LeftOut[0].Refusals[0].RequestID != request {
		t.Fatalf("the internal record lost its exact refusal: %+v, %t, %v", stored.LeftOut, ok, err)
	}
	for _, check := range []struct {
		issue       string
		number      int
		id, targets string
	}{
		{"QA-1", 7, "own-test", "architect-one,tester-one"},
		{"QA-2", 7, "", "architect-two"},
		{"QA-2", 8, "foreign-test", "architect-two"},
	} {
		var e engineevent.MergeQueueEntryChangedArchitect
		var targets string
		err := pool.QueryRow(ctx, `select e.payload,
			coalesce((select string_agg(r.session_id,',' order by r.session_id) from engine_session_recipients r where r.event_id=e.id),'')
			from events e where e.issue_key=$1 and e.type='merge_queue.entry_changed'
				and (e.payload #>> '{payload,number}')::integer=$2`, check.issue, check.number).Scan(&e, &targets)
		if err != nil || targets != check.targets {
			t.Fatalf("issue %s PR %d reached %q (%v); want %q", check.issue, check.number, targets, err, check.targets)
		}
		rows := e.Payload.Refusals
		switch {
		case check.id == "" && len(rows) != 0:
			t.Fatalf("the carrier's refusal leaked into its covered issue: %+v", rows)
		case check.id != "" && (len(rows) != 1 || rows[0].CheckID != check.id || rows[0].IssueKey != check.issue):
			t.Fatalf("issue %s PR %d refusals = %+v; want only %q", check.issue, check.number, rows, check.id)
		case check.id == "own-test" && (rows[0].RequestID == nil || *rows[0].RequestID != request):
			t.Fatalf("the owning issue's only refusal lost the request: %+v", rows)
		}
	}
}
