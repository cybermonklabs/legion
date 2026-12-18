package mergebot_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// wireIssueTeller gives r's bot the API's Teller, over a project TEST with the issue TEST-1.
func wireIssueTeller(t *testing.T, r *stagingRig) {
	t.Helper()
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee) values('TEST','Test','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-1','TEST',1,'A change','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	database := &store.Store{Pool: r.p}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	r.b.Teller = api.NewMergeBotTeller(api.Deps{Store: database, Docs: documents, Events: broker})
}

func issueTellingRig(t *testing.T, key string) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	wireIssueTeller(t, r)
	r.group.Members[1].Head = strings.Repeat("b", 40)
	r.group.Members[1].Rank.IssueKey = key
	r.recordGroup(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	return r
}

func issueCommentBodies(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select body from comments where issue_key='TEST-1' order by created_at,id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bodies
}

func TestMergeBotTellsTheIssueTheReasonTheRunAndTheTest(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	r.step(t)
	bodies := issueCommentBodies(t, r)
	if len(bodies) != 1 {
		t.Fatalf("comments = %q; want exactly one; logs %s", bodies, r.logs.String())
	}
	for _, text := range []string{"#2 at bbbbbbbbbbbb left merge bot staging " + r.first(t).ID.String() + " on acme/widgets.", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/100", "Failed test:\n```\n//pkg:x_test\n```", "The merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."} {
		if !strings.Contains(bodies[0], text) {
			t.Errorf("comment does not contain %q:\n%s", text, bodies[0])
		}
	}
	var commentID, author string
	if err := r.p.QueryRow(t.Context(), `select t.comment_id,c.author->>'id' from merge_bot_tells t join comments c on c.id::text=t.comment_id`).Scan(&commentID, &author); err != nil || commentID == "" || author != "merge-bot" {
		t.Fatalf("tell comment = %q by %q: %v", commentID, author, err)
	}
}

func TestMergeBotTellsTheIssueOncePerHeadAndGroup(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	// End the staging without telling, then let two independent pods see the same untold row.
	teller := r.b.Teller
	r.b.Teller = nil
	r.step(t)
	r.b.Teller = teller
	second := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: teller}
	var wg sync.WaitGroup
	for _, bot := range []*mergebot.Bot{r.b, second} {
		wg.Add(1)
		go func() { defer wg.Done(); mergebot.StagingStepForTest(t.Context(), bot, stagingRepo) }()
	}
	wg.Wait()
	r.step(t)
	if bodies := issueCommentBodies(t, r); len(bodies) != 1 {
		t.Fatalf("comments = %q; want one", bodies)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsTheIssueAgainForANewGroup(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	r.step(t)
	r.group.BaseSHA = "new-base"
	r.recordGroup(t)
	// Test the tell identity independently of admission's exclusion of failed heads.
	next := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members}
	if ok, err := r.s.StartStaging(t.Context(), next, 1); err != nil || !ok {
		t.Fatalf("start next = %t %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: stagingRepo, Staging: next.ID, Number: 2, Head: r.group.Members[1].Head, IssueKey: "TEST-1", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, next.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end next = %t %v", ok, err)
	}
	if told, err := r.b.Teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("tell next = %t %v", told, err)
	}
	if bodies := issueCommentBodies(t, r); len(bodies) != 2 || bodies[0] == bodies[1] {
		t.Fatalf("new staging comments = %q; want two distinct staging comments", bodies)
	}
}

func TestMergeBotTellsTheIssueNothingForAPullRequestWithNoIssue(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "")
	r.step(t)
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where comment_id is null`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("unlinked tell rows = %d: %v", n, err)
	}
	if bodies := issueCommentBodies(t, r); len(bodies) != 0 {
		t.Fatalf("unexpected comments %q", bodies)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsTheIssueRollsBackTheRowWhenTheCommentFails(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-999")
	r.step(t)
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed comment left %d tell rows: %v", n, err)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 1 || left[0].IssueKey != "TEST-999" {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}
