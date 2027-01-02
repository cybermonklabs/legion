//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newTellerCase(t *testing.T, mode string) (*delivery.MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	return newTellerCaseLeaving(t, mode, 0, 0, nil)
}

func newTellerCaseLeaving(t *testing.T, mode string, buildPushes, createdOnPush int, leave func(*mergebot.StagingLeft)) (*delivery.MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('HIDDEN','Hidden project','alice','private','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('HIDDEN-1','HIDDEN',1,'Hidden issue','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	priority := 2
	group := mergebot.Group{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Mode: mode, Size: 4, PassAt: now, Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: 2, Head: strings.Repeat("b", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "HIDDEN-1", Project: "HIDDEN", Priority: &priority, BoardRank: "secret-rank"}}}}
	s := mergebotstore.New(database.Pool)
	if ok, err := s.RecordGroup(ctx, group); err != nil || !ok {
		t.Fatalf("group: %t %v", ok, err)
	}
	var tester string
	if buildPushes > 0 {
		tester = mergebot.TesterBuild
	}
	staging := mergebot.Staging{Repo: group.Repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members, Tester: tester}
	if ok, err := s.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("staging: %t %v", ok, err)
	}
	buildPush := 0
	if buildPushes > 0 {
		if ok, err := s.RecordStagingBuild(ctx, group.Repo, staging.ID, "sha", "tree", []string{"sha"}); err != nil || !ok {
			t.Fatalf("record staging build: %t %v", ok, err)
		}
		for i := range buildPushes {
			buildPush = i + 1
			reason := mergebot.PushFirst
			if i > 0 {
				reason = mergebot.PushOutsideCancel
			}
			push := mergebot.StagingPush{N: buildPush, Ref: "automation/merge-bot-build/" + staging.ID.String() + "/" + strconv.Itoa(buildPush), Reason: reason}
			if ok, err := s.IntendPush(ctx, group.Repo, staging.ID, i, 0, push); err != nil || !ok {
				t.Fatalf("intend push %d: %t %v", buildPush, ok, err)
			}
			if ok, err := s.MarkPushSent(ctx, group.Repo, staging.ID, buildPush); err != nil || !ok {
				t.Fatalf("mark push %d sent: %t %v", buildPush, ok, err)
			}
			if buildPush == createdOnPush {
				intent := mergebot.BuildEvent{Repo: group.Repo, Staging: staging.ID, Push: buildPush, Kind: mergebot.BuildJobIntent, Job: "fixture-plan", Token: "fixture-token", Role: mergebot.BuildRolePlan}
				if err := s.AppendBuildEvent(ctx, intent); err != nil {
					t.Fatal(err)
				}
				receipt := mergebot.BuildEvent{Repo: group.Repo, Staging: staging.ID, Push: buildPush, Kind: mergebot.BuildJobCreated, Job: intent.Job, Name: "fixture-plan-1", UID: "fixture-uid"}
				if err := s.AppendBuildEvent(ctx, receipt); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	left := mergebot.StagingLeft{Repo: group.Repo, Staging: staging.ID, Number: 2, Head: group.Members[0].Head, IssueKey: "HIDDEN-1", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	verdict := mergebot.StagingConflict
	if leave != nil {
		leave(&left)
		verdict = mergebot.StagingLeaves
	}
	if ok, err := s.EndStaging(ctx, staging.Repo, staging.ID, buildPush, 0, verdict, []mergebot.StagingLeft{left}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end: %t %v", ok, err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	return delivery.NewMergeBotTeller(core.Deps{Store: database, Docs: documents, Events: broker}), database, left
}

func TestMergeBotTellerExplainsEachDepartureWithoutPrivateRankText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, reason, test, explanation, evidence string
		run                                             int64
	}{
		{"conflict", mergebot.ModeStage, mergebot.LeftConflict, "pkg/x.go", "Reason: it conflicts with main and the pull requests before it in the staging.", "Run: none (no commit was built)\nFiles:\n```\npkg/x.go\n```", 0},
		{"conflict just before the merge", mergebot.ModeLand, mergebot.LeftConflict, "pkg/x.go, pkg/y.go", "Reason: it conflicts with main, as git found just before its merge.", "Run: https://github.com/acme/widgets/actions/runs/406\nFiles:\n```\npkg/x.go\npkg/y.go\n```", 406},
		{"cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "shard (x86-64-3)", "Reason: the staging work was cancelled 3 times.\nRun: https://github.com/acme/widgets/actions/runs/401\n", "Cancelled work:\n```\nshard (x86-64-3)\n```", 401},
		{"start cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "start", "Reason: the staging work was cancelled 3 times.\nRun: none (no staging run was selected)\n", "Cancelled work:\n```\nstart\n```", 0},
		{"land", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```", 402},
		{"failed target named as a check could be", mergebot.ModeLand, mergebot.LeftOwnFailure, "lint", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\nlint\n```", 402},
		{"build_service_failure", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: build:<staging>/2\nFailed test:\n```\n//pkg:x_test\n```", 0},
		{"not ready", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Run: https://github.com/acme/widgets/actions/runs/403\nNot ready:\n```\ndesign_gate_not_open\n```", 403},
		{"not_ready_before_run", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"not_ready_after_build_ref", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"not_ready_after_retried_build_ref", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"failed alone", mergebot.ModeLand, mergebot.LeftFailedAlone, "//pkg:x_test, //z:z_test", "Reason: its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause.", "Run: https://github.com/acme/widgets/actions/runs/404\nThe merge bot holds these heads until a head of this unit changes.\nFailed tests:\n```\n//pkg:x_test\n//z:z_test\n```", 404},
		{"layer below left", mergebot.ModeLand, mergebot.LeftLayerBelow, "#2", "Reason: the layer it stands on left this staging, and a layer cannot stay in a group without it.", "Run: https://github.com/acme/widgets/actions/runs/405\nLayer below:\n```\n#2\n```", 405},
		{"check not proven", mergebot.ModeLand, "check_not_proven", "c-exact", "Reason: the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass.", "Run: https://github.com/acme/widgets/actions/runs/406\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```", 406},
		{"check_not_proven_build", mergebot.ModeLand, "check_not_proven", "c-exact", "Reason: the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass.", "Run: build:<staging>/2\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```", 0},
		{"refused", mergebot.ModeLand, mergebot.LeftRefused, "GitHub failed the stack merge of #3: Merge conflict, base and head differ", "Reason: GitHub failed the merge of its stack.", "Run: build:<staging>/2\nGitHub's reason:\n```\nGitHub failed the stack merge of #3: Merge conflict, base and head differ\n```", 0},
		{"stale stack", mergebot.ModeStage, mergebot.LeftStaleStack, "", "Reason: this stacked pull request does not include its current lower layer.", "Run: none (the worker refused the stack before a staging run started)\nThe merge bot holds this head until it changes.\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buildPushes, createdOnPush int
			switch tc.name {
			case "build_service_failure", "check_not_proven_build", "refused":
				buildPushes, createdOnPush = 2, 2
			case "not_ready_after_build_ref":
				buildPushes = 1
			case "not_ready_after_retried_build_ref":
				buildPushes, createdOnPush = 2, 1
			}
			teller, database, left := newTellerCaseLeaving(t, tc.mode, buildPushes, createdOnPush, func(l *mergebot.StagingLeft) {
				l.Reason, l.Test, l.Run = tc.reason, tc.test, tc.run
			})
			pending, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 10)
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending departures = %+v: %v", pending, err)
			}
			left = pending[0]
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell = %t %v", told, err)
			}
			var body, kind, actor, commentID string
			if err := database.Pool.QueryRow(t.Context(), `select body,author->>'kind',author->>'id',id::text from comments`).Scan(&body, &kind, &actor, &commentID); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{tc.explanation, strings.ReplaceAll(tc.evidence, "<staging>", left.Staging.String())} {
				if !strings.Contains(body, text) {
					t.Errorf("missing %q in %q", text, body)
				}
			}
			if tc.run == 0 && strings.Contains(body, "/actions/runs/") {
				t.Errorf("departure with no GitHub run links to Actions: %s", body)
			}
			if tc.reason == mergebot.LeftNotReady && tc.run == 0 && strings.Contains(body, "Run:") {
				t.Errorf("readiness departure before a run includes a run line: %s", body)
			}
			for _, secret := range []string{"HIDDEN", "secret-rank", "priority", "P2"} {
				if strings.Contains(body, secret) {
					t.Errorf("private text %q leaked in %q", secret, body)
				}
			}
			if strings.Contains(body, "The merge bot is in stage mode:") != (tc.mode == mergebot.ModeStage) {
				t.Errorf("wrong stage notice: %s", body)
			}
			if tc.mode == mergebot.ModeStage && (strings.Contains(body, "merge queue") || !strings.Contains(body, "The merge bot is in stage mode: it merges nothing")) {
				t.Errorf("stage notice names who lands pull requests, or not that the bot merges nothing: %s", body)
			}
			node, held, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindComment, commentID)
			if err != nil || !held || node.Visibility != graphstore.VisibilityProject {
				t.Fatalf("comment node = %+v, held %t: %v", node, held, err)
			}
			if kind != "system" || actor != "merge-bot" {
				t.Errorf("comment actor = %s/%s", kind, actor)
			}
			var n int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type='comment.created' and actor->>'id'='merge-bot'`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("comment events = %d: %v", n, err)
			}
		})
	}
}

func TestATellReturnsOnceItsHeldTreeStoreEnded(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeStage)
	holder := apitest.LockedTable(t, database, "text_trees")
	told := make(chan error, 1)
	go func() {
		_, err := teller.Tell(context.Background(), left)
		told <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	testwait.Quiet(t, "the tell's return", told, apitest.HeldTreeStoreQuiet,
		"the tell's tree store waits on the test's lock of text_trees, and no state shows a return that the store's end did not precede")
	apitest.ReleaseLock(t, holder)
	if err := testwait.Receive(t, "the tell to return once its tree store ended", told); err != nil {
		t.Fatalf("Tell: %v", err)
	}
	if stored := apitest.CountRows(t, database, `select count(*) from text_trees`); stored == 0 {
		t.Fatal("the tell returned with no display tree stored, want its tree store ended before it returned")
	}
}

func confirmedMerge(t *testing.T, s *mergebotstore.Store, database *store.Store, left mergebot.StagingLeft) (int64, []mergebot.MergeLayer) {
	t.Helper()
	layers := []mergebot.MergeLayer{{Number: 2, Head: strings.Repeat("b", 40)}}
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,layers) values($1,$2,'success_posted','base',$3) returning id`,
		left.Repo, left.Staging, layers).Scan(&id); err != nil {
		t.Fatal(err)
	}
	layers[0].Commit, layers[0].Parent, layers[0].Tree = strings.Repeat("c", 40), "base", "merged-tree"
	if err := s.ConfirmMerge(t.Context(), id, layers, false); err != nil {
		t.Fatal(err)
	}
	return id, layers
}

func recordTestedTree(t *testing.T, s *mergebotstore.Store, id int64, layers []mergebot.MergeLayer, tree string) {
	t.Helper()
	layers = slices.Clone(layers)
	layers[0].TestedTree = tree
	if err := s.RecordTestedTrees(t.Context(), id, layers); err != nil {
		t.Fatalf("record the tested tree %s: %v", tree, err)
	}
}

// A merge that did not give the change that its staging tested owes its pull request's issue one
// comment, and the merge stands. Two processes can compare one merge: the first record stands, and
// the second one owes nothing. The rows of newer merges hide neither the comparison nor the notice.
func TestMergeBotTellerTellsAnUntestedTreeOnce(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	s, ctx := mergebotstore.New(database.Pool), t.Context()
	id, layers := confirmedMerge(t, s, database, left)
	if _, err := database.Pool.Exec(ctx, `insert into merge_bot_merges(repo,staging,action,layers)
		select $1,$2,'failure_posted','[{"number":9,"head":"newer"}]' from generate_series(1,600)`, left.Repo, left.Staging); err != nil {
		t.Fatal(err)
	}
	if stagings, err := s.UncomparedStagings(ctx, left.Repo); err != nil || !slices.Equal(stagings, []uuid.UUID{left.Staging}) {
		t.Fatalf("not compared: %v (%v), want %s", stagings, err, left.Staging)
	}
	if owed, err := s.UntoldMerges(ctx, left.Repo, 10); err != nil || len(owed) != 0 {
		t.Fatalf("control: a merge whose trees were not compared owes %+v (%v)", owed, err)
	}
	recordTestedTree(t, s, id, layers, "tested-tree")
	recordTestedTree(t, s, id, layers, "another-tree")
	if stagings, err := s.UncomparedStagings(ctx, left.Repo); err != nil || len(stagings) != 0 {
		t.Fatalf("not compared: %v (%v), want none", stagings, err)
	}
	owed, err := s.UntoldMerges(ctx, left.Repo, 10)
	if err != nil || len(owed) != 1 || owed[0].IssueKey != "HIDDEN-1" || owed[0].Number != 2 {
		t.Fatalf("owed notices = %+v (%v), want one to HIDDEN-1 about #2", owed, err)
	}
	for i, want := range []bool{true, false} {
		if told, err := teller.TellMerge(ctx, owed[0]); err != nil || told != want {
			t.Fatalf("TellMerge %d = %t %v, want %t", i+1, told, err, want)
		}
	}
	var body, issue, actor string
	if err := database.Pool.QueryRow(ctx, `select body,issue_key,author->>'id' from comments`).Scan(&body, &issue, &actor); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#2 at bbbbbbbbbbbb merged on acme/widgets as cccccccccccc,", left.Staging.String(), "Tree: merged-tree\nExpected tree: tested-tree\n", "The merge stands, and the merge bot goes on."} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
	if issue != "HIDDEN-1" || actor != "merge-bot" || strings.Contains(body, "HIDDEN") {
		t.Errorf("comment by %s on %s: %q", actor, issue, body)
	}
	if err := itemblocks.Check("body", body); err != nil {
		t.Errorf("the body validator refused the comment: %v", err)
	}
	if owed, err := s.UntoldMerges(ctx, left.Repo, 10); err != nil || len(owed) != 0 {
		t.Fatalf("a told merge still owes %+v (%v)", owed, err)
	}
}

// A merge that did not give the tested change tells the issue that its pull request claimed when the
// bot merged it (R6, "tells the member's owner"). A pull request linked to another issue after its
// staging started merges under that issue, since the landing's guard reads the claim at the merge,
// so that issue is the one told, not the claim that the staging started with.
func TestMergeBotTellerTellsTheIssueThatAMergeLandedUnder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	head := strings.Repeat("b", 40)
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('HIDDEN','Hidden project','alice','private','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('HIDDEN-1','HIDDEN',1,'Hidden issue','todo','{"kind":"user","id":"alice"}','U')`,
		`insert into projects(key,name,default_assignee) values('NEXT','Next project','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('NEXT-1','NEXT',1,'Next issue','todo','{"kind":"user","id":"alice"}','V')`,
		`insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,url,checked_at) values('acme/widgets',2,'` + head + `','branch-2','main','open','https://github.com/acme/widgets/pull/2',now())`,
		`insert into issue_external_links(issue_key,url,kind) values('NEXT-1','https://github.com/acme/widgets/pull/2','pull_request')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	s := mergebotstore.New(database.Pool)
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", StartedMode: mergebot.ModeLand,
		Members: []mergebot.Member{{Number: 2, Head: head, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "HIDDEN-1", Project: "HIDDEN"}}}}
	if ok, err := s.StartStaging(ctx, staging, nil); !ok || err != nil {
		t.Fatalf("StartStaging = %t %v", ok, err)
	}
	if ok, err := s.RecordStagingBuild(ctx, staging.Repo, staging.ID, "sha", "tree", []string{"sha"}); !ok || err != nil {
		t.Fatalf("RecordStagingBuild = %t %v", ok, err)
	}
	if ok, err := s.IntendPush(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + staging.ID.String() + "/1", Reason: mergebot.PushFirst}); !ok || err != nil {
		t.Fatalf("IntendPush = %t %v", ok, err)
	}
	if ok, err := s.MarkPushSent(ctx, staging.Repo, staging.ID, 1); !ok || err != nil {
		t.Fatalf("MarkPushSent = %t %v", ok, err)
	}
	if ok, err := s.RecordStagingRun(ctx, staging.Repo, staging.ID, 1, 101); !ok || err != nil {
		t.Fatalf("RecordStagingRun = %t %v", ok, err)
	}
	if ok, err := s.EndStaging(ctx, staging.Repo, staging.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("EndStaging = %t %v", ok, err)
	}
	id, err := s.IntendMerge(ctx, staging.Repo, staging.ID, staging.Members, "base")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PostedSuccess(ctx, id); err != nil {
		t.Fatal(err)
	}
	layers := []mergebot.MergeLayer{{Number: 2, Head: head, Commit: strings.Repeat("c", 40), Parent: "base", Tree: "merged-tree"}}
	if err := s.ConfirmMerge(ctx, id, layers, false); err != nil {
		t.Fatal(err)
	}
	recordTestedTree(t, s, id, layers, "tested-tree")
	owed, err := s.UntoldMerges(ctx, staging.Repo, 10)
	if err != nil || len(owed) != 1 || owed[0].IssueKey != "NEXT-1" {
		t.Fatalf("owed notices = %+v (%v); want one to NEXT-1, the issue #2 merged under", owed, err)
	}
}

func TestMergeBotTellerRollsBackAQueuedCommentFailure(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeStage)
	if _, err := database.Pool.Exec(t.Context(), `alter table comments add constraint planted_tell_failure check (author->>'id' <> 'merge-bot')`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); err == nil || told {
		t.Fatalf("refused Tell = %t %v", told, err)
	}
	var n int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from merge_bot_tells)+(select count(*) from comments)+(select count(*) from events where type='comment.created')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed transaction left %d rows: %v", n, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table comments drop constraint planted_tell_failure`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("retry Tell = %t %v", told, err)
	}
	if told, err := teller.Tell(t.Context(), left); told || err != nil {
		t.Fatalf("duplicate Tell = %t %v", told, err)
	}
}

func TestMergeBotTellerUsesTheOldProposalModeAfterPruning(t *testing.T) {
	t.Parallel()
	for _, deleteProposal := range []bool{true, false} {
		t.Run(map[bool]string{true: "missing proposal control", false: "ordinary retention"}[deleteProposal], func(t *testing.T) {
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			ctx := t.Context()
			now := time.Now().UTC()
			oldAt, floorAt := now.Add(-32*24*time.Hour), now.Add(-31*24*time.Hour)
			var proposed uuid.UUID
			if err := database.Pool.QueryRow(ctx, `update merge_bot_groups set pass_at=$2 where repo=$1 returning id`,
				left.Repo, oldAt).Scan(&proposed); err != nil {
				t.Fatal(err)
			}
			s := mergebotstore.New(database.Pool)
			for _, pass := range []struct {
				at   time.Time
				base string
			}{{floorAt, "floor"}, {now, "new-base"}} {
				group := mergebot.Group{Repo: left.Repo, ID: uuid.Must(uuid.NewV7()), PassAt: pass.at,
					Judgement: storetest.Judgement(t, database.Pool, pass.at), BaseSHA: pass.base, Size: 4, Mode: mergebot.ModeLand}
				if recorded, err := s.RecordGroup(ctx, group); err != nil || !recorded {
					t.Fatalf("record %s: %t, %v", pass.base, recorded, err)
				}
			}
			if deleteProposal {
				if tag, err := database.Pool.Exec(ctx, `delete from merge_bot_groups where repo=$1 and id=$2`, left.Repo, proposed); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the old proposal for the control: %v, %v", tag, err)
				}
			}
			told, tellErr := teller.Tell(ctx, left)
			if deleteProposal {
				var receipts int
				err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_tells`).Scan(&receipts)
				if told || tellErr == nil || err != nil || receipts != 0 {
					t.Fatalf("Tell with a missing proposal = %t %v, receipts %d %v, want rollback", told, tellErr, receipts, err)
				}
				return
			}
			if !told || tellErr != nil {
				t.Fatalf("Tell after group pruning = %t %v", told, tellErr)
			}
			var body string
			if err := database.Pool.QueryRow(ctx, `select body from comments where author->>'id'='merge-bot'`).Scan(&body); err != nil ||
				!strings.Contains(body, "The merge bot is in stage mode:") {
				t.Fatalf("comment = %q %v, want stage mode from the protected proposal", body, err)
			}
		})
	}
}

func TestMergeBotTellerQuotesUntrustedEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, fenced string
	}{
		{"ask_path", "pkg/a.go, x\n\n:::ask\nquestion?\n:::\r\x00\t", "```\npkg/a.go\nx:::askquestion?:::\n```"},
		{"fence_path", "```, \n\n:::ask\nquestion?\n:::", "````\n```\n:::askquestion?:::\n````"},
		{"unicode_controls", "pkg/\u202ex\u200b.go\u0085\u2028\u2029", "```\npkg/x.go\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			left.Test = tc.input
			if tc.name == "ask_path" && itemblocks.Check("body", "Files: "+tc.input) == nil {
				t.Fatal("the unfenced control did not expose the injected ask")
			}
			if told, err := teller.Tell(t.Context(), left); err != nil || !told {
				t.Fatalf("Tell untrusted path = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, "Files:\n"+tc.fenced+"\nThe merge bot is in stage mode:") {
				t.Errorf("path was not kept as sanitized code:\n%q", body)
			}
			if err := itemblocks.Check("body", body); err != nil {
				t.Errorf("the real body validator refused the comment: %v", err)
			}
		})
	}
}

func TestMergeBotTellerCapsUntrustedEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, prefix string
		total, omitted      int
	}{
		{"labels", strings.TrimSuffix(strings.Repeat("//pkg:x_test, ", 4000), ", "), "//pkg:x_test", 4000, 0},
		{"long_unicode_item", "first, second, " + strings.Repeat("😀", contracts.DispatchBlockUnits) + ", fourth", "first\nsecond", 4, 2},
		{"long_fence_item", strings.Repeat("`", contracts.DispatchBlockUnits), "", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if itemblocks.Check("body", "Failed test: "+tc.input) == nil {
				t.Fatal("the over-limit control was accepted")
			}
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			left.Reason, left.Run, left.Test = mergebot.LeftOwnFailure, 402, tc.input
			if told, err := teller.Tell(t.Context(), left); err != nil || !told {
				t.Fatalf("Tell long evidence = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if units := text.Units16(body); units > contracts.DispatchBlockUnits {
				t.Errorf("whole body = %d units; limit %d", units, contracts.DispatchBlockUnits)
			}
			if err := itemblocks.Check("body", body); err != nil {
				t.Errorf("the real body validator refused the bounded comment: %v", err)
			}
			_, code, opened := strings.Cut(body, "Failed test:\n```\n")
			content, after, closed := strings.Cut(code, "\n```")
			if !opened || !closed || !strings.HasPrefix(content, tc.prefix) {
				t.Fatalf("missing fenced evidence prefix %q: %.300q", tc.prefix, body)
			}
			marker, _, _ := strings.Cut(strings.TrimPrefix(after, "\n... "), " items omitted")
			omitted, err := strconv.Atoi(marker)
			if err != nil || omitted < 1 {
				t.Fatalf("missing omitted-item count in %.200q: %v", after, err)
			}
			kept := 0
			if content != "" {
				kept = strings.Count(content, "\n") + 1
			}
			if kept+omitted != tc.total || tc.omitted != 0 && omitted != tc.omitted {
				t.Errorf("kept %d + omitted %d; total %d, exact omitted %d", kept, omitted, tc.total, tc.omitted)
			}
		})
	}
}

func TestMergeBotTellPrintsTheBuildFailuresLogLine(t *testing.T) {
	t.Parallel()
	const line = "pkg/x.go:3:2: undefined: y, as `go vet` says"
	teller, database, _ := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) {
		l.Reason, l.Run, l.Test, l.Log = mergebot.LeftOwnFailure, 402, "//pkg:x_test", line
	})
	left, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), "acme/widgets", 10)
	if err != nil || len(left) != 1 || left[0].Log != line {
		t.Fatalf("stored departures %+v, %v; want one with the log line %q", left, err, line)
	}
	if told, err := teller.Tell(t.Context(), left[0]); !told || err != nil {
		t.Fatalf("Tell = %t %v", told, err)
	}
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```\nLog line:\n```\n" + line + "\n```"
	if !strings.Contains(body, want) {
		t.Fatalf("comment %q; want %q", body, want)
	}
	if err := itemblocks.Check("body", body); err != nil {
		t.Errorf("the real body validator refused the comment: %v", err)
	}
	plain := left[0]
	plain.Log = ""
	if body, err := delivery.MergeBotTellBodyForTest(plain, mergebot.ModeLand); err != nil || strings.Contains(body, "Log line") {
		t.Fatalf("a departure with no log line: %q, %v", body, err)
	}
}

type pullRequestComments struct {
	err          error
	lose         int
	calls, asked int
	sent         []string
	comments     []githubapp.IssueComment
	on           func()
}

const tellerAppID, tellerAppSlug = 41, "dispatch-test"

func (p *pullRequestComments) RepositoryPullRequestsToken(context.Context, string, string) (string, time.Time, error) {
	p.asked++
	return "token", time.Time{}, nil
}

func (p *pullRequestComments) AppIdentity(context.Context) (int64, string, error) {
	p.asked++
	return tellerAppID, tellerAppSlug, nil
}

func pullRequestCommentURL(owner, repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-", owner, repo, number)
}

func (p *pullRequestComments) ListIssueCommentsSince(_ context.Context, token, owner, repo string, number int, since time.Time) ([]githubapp.IssueComment, error) {
	p.asked++
	if token != "token" {
		return nil, errors.New("a read with no token")
	}
	var listed []githubapp.IssueComment
	for _, c := range p.comments {
		if !c.CreatedAt.Before(since) && strings.HasPrefix(c.HTMLURL, pullRequestCommentURL(owner, repo, number)) {
			listed = append(listed, c)
		}
	}
	return listed, nil
}

func (p *pullRequestComments) CreateIssueComment(_ context.Context, token, owner, repo string, number int, body string) (githubapp.IssueComment, error) {
	if token != "token" {
		return githubapp.IssueComment{}, errors.New("a comment with no token")
	}
	p.calls++
	var comment githubapp.IssueComment
	if p.err == nil {
		id := int64(1000 + len(p.comments))
		comment = githubapp.IssueComment{ID: id, Body: body, CreatedAt: time.Now(), HTMLURL: pullRequestCommentURL(owner, repo, number) + strconv.FormatInt(id, 10),
			UserLogin: tellerAppSlug + "[bot]", AppID: tellerAppID}
		p.comments = append(p.comments, comment)
		p.sent = append(p.sent, fmt.Sprintf("%s/%s#%d: %s", owner, repo, number, body))
	}
	if p.on != nil {
		p.on()
	}
	if p.err == nil && p.lose > 0 {
		p.lose--
		return githubapp.IssueComment{}, &githubapp.StatusError{Status: 502}
	}
	return comment, p.err
}

// GitHub can take a comment and lose its answer. The bot's next try finds its own comment by the
// marker at the comment's end and sends no second one. A comment of another author that ends with the
// same marker is not the bot's, and holds back no comment.
func TestMergeBotTellerSendsNoSecondCommentAfterALostAnswer(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
	records, ctx := mergebotstore.New(database.Pool), t.Context()
	pulls := &pullRequestComments{lose: 1, comments: []githubapp.IssueComment{{ID: 99, UserLogin: "mallory", CreatedAt: time.Now(),
		HTMLURL: pullRequestCommentURL("acme", "widgets", 2) + "99", Body: fmt.Sprintf("quoted\n<!-- dispatch-merge-bot-left: %s %s -->", left.Staging, left.Head)}}}
	teller = teller.OnPullRequests(pulls)
	if told, err := teller.Tell(ctx, left); told || err == nil {
		t.Fatalf("Tell while GitHub's answer is lost = %t %v; want an error", told, err)
	}
	if owed, err := records.UntoldLeft(ctx, left.Repo, 10); err != nil || len(owed) != 1 {
		t.Fatalf("owed after a lost answer: %+v (%v); want the notice", owed, err)
	}
	for i, want := range []bool{true, false} {
		if told, err := teller.Tell(ctx, left); told != want || err != nil {
			t.Fatalf("Tell %d after the lost answer = %t %v; want %t", i+1, told, err, want)
		}
	}
	if len(pulls.sent) != 1 {
		t.Fatalf("comments on the pull request = %q; want one, the comment whose answer GitHub lost", pulls.sent)
	}
	id, layers := confirmedMerge(t, records, database, left)
	recordTestedTree(t, records, id, layers, "tested-tree")
	owed, err := records.UntoldMerges(ctx, left.Repo, 10)
	if err != nil || len(owed) != 1 {
		t.Fatalf("setup: owed notices = %+v (%v)", owed, err)
	}
	owed[0].IssueKey = ""
	pulls.lose = 1
	if told, err := teller.TellMerge(ctx, owed[0]); told || err == nil {
		t.Fatalf("TellMerge while GitHub's answer is lost = %t %v; want an error", told, err)
	}
	for i, want := range []bool{true, false} {
		if told, err := teller.TellMerge(ctx, owed[0]); told != want || err != nil {
			t.Fatalf("TellMerge %d after the lost answer = %t %v; want %t", i+1, told, err, want)
		}
	}
	if len(pulls.sent) != 2 || !strings.Contains(pulls.sent[1], "Expected tree: tested-tree") {
		t.Fatalf("comments on the pull request = %q; want the departure's and one merge notice", pulls.sent)
	}
}

// A pull request with no Dispatch issue is told on the pull request itself
// (dispatch://INFRA-7964/spec#b-r-tell). The repository can be public, so the
// comment holds no line of a log.
func TestMergeBotTellerTellsAPullRequestWithNoIssueOnThePullRequest(t *testing.T) {
	t.Parallel()
	const line = "a line of the test's log"
	teller, database, _ := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) {
		l.IssueKey, l.Reason, l.Run, l.Test, l.Log = "", mergebot.LeftOwnFailure, 402, "//pkg:x_test", line
	})
	records := mergebotstore.New(database.Pool)
	untold := func() []mergebot.StagingLeft {
		t.Helper()
		left, err := records.UntoldLeft(t.Context(), "acme/widgets", 10)
		if err != nil {
			t.Fatal(err)
		}
		return left
	}
	left := untold()
	if len(left) != 1 || left[0].IssueKey != "" || left[0].Log != line {
		t.Fatalf("setup: stored departures %+v", left)
	}
	pulls := &pullRequestComments{}
	teller = teller.OnPullRequests(pulls)
	for _, status := range []int{502, 408, 401} {
		pulls.err = &githubapp.StatusError{Status: status}
		if told, err := teller.Tell(t.Context(), left[0]); told || err == nil || len(untold()) != 1 {
			t.Fatalf("Tell while GitHub answers %d = %t %v; want an error and the notice still owed", status, told, err)
		}
	}
	pulls.err = nil
	if told, err := teller.Tell(t.Context(), left[0]); !told || err != nil || len(untold()) != 0 {
		t.Fatalf("Tell = %t %v; want the notice told", told, err)
	}
	if told, err := teller.Tell(t.Context(), left[0]); told || err != nil {
		t.Fatalf("a second Tell = %t %v; want nothing told", told, err)
	}
	if len(pulls.sent) != 1 || !strings.HasPrefix(pulls.sent[0], "acme/widgets#2: #2 at bbbbbbbbbbbb left merge bot staging ") ||
		!strings.Contains(pulls.sent[0], "\nReason: the failed test reads a file that this pull request changes.\n") ||
		!strings.Contains(pulls.sent[0], "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```\n\n<!-- dispatch-merge-bot-left: ") {
		t.Fatalf("comments on the pull request = %q; want one, with the reason, the run and the failed test, and no line of its log", pulls.sent)
	}
	id, layers := confirmedMerge(t, records, database, left[0])
	recordTestedTree(t, records, id, layers, "tested-tree")
	owed, err := records.UntoldMerges(t.Context(), "acme/widgets", 10)
	if err != nil || len(owed) != 1 {
		t.Fatalf("setup: owed notices = %+v (%v)", owed, err)
	}
	owed[0].IssueKey = ""
	for i, want := range []bool{true, false} {
		if told, err := teller.TellMerge(t.Context(), owed[0]); told != want || err != nil {
			t.Fatalf("TellMerge %d = %t %v, want %t", i+1, told, err, want)
		}
	}
	if len(pulls.sent) != 2 || !strings.Contains(pulls.sent[1], "Tree: merged-tree\nExpected tree: tested-tree\n") {
		t.Fatalf("comments %q; want a second one, with both trees", pulls.sent)
	}
	var comments int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&comments); err != nil || comments != 0 {
		t.Fatalf("%d comments on issues (%v), want none", comments, err)
	}
}

// A bot that stops right after GitHub took the comment still marks the notice as told.
func TestMergeBotTellerMarksACommentThatGitHubTookAsTheBotStops(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	pulls := &pullRequestComments{on: stop}
	if told, err := teller.OnPullRequests(pulls).Tell(ctx, left); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("Tell = %t %v, comments %q; want one that is told", told, err, pulls.sent)
	}
	if owed, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 10); err != nil || len(owed) != 0 {
		t.Fatalf("still owed %+v (%v)", owed, err)
	}
}

// While GitHub takes a comment, the bot holds no transaction open: its GitHub client reads the rate limits
// from the same pool of connections.
func TestMergeBotTellerHoldsNoTransactionWhileGitHubTakesAComment(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
	open := -1
	pulls := &pullRequestComments{on: func() {
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and state like 'idle in transaction%'`).Scan(&open); err != nil {
			t.Error(err)
		}
	}}
	if told, err := teller.OnPullRequests(pulls).Tell(t.Context(), left); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("setup: Tell = %t %v, comments %q", told, err, pulls.sent)
	}
	if open != 0 {
		t.Fatalf("%d transactions are open while GitHub takes the comment, want none", open)
	}
}

// GitHub refuses a comment for good where a pull request is locked, or the App may not write there,
// and a teller with no GitHub client cannot send one. The notice is then owed no more, since each
// further try would get the same answer, but it is not told: the staging's page says so, and the
// store keeps the refusal's words. The merge notice of the same pull request goes the same way.
func TestMergeBotTellerSendsNoCommentAgainThatGitHubRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pulls *pullRequestComments
		words string
	}{
		{"locked", &pullRequestComments{err: &githubapp.StatusError{Status: 403, Body: "Unable to create comment because issue is locked."}}, "403"},
		{"no_client", nil, "no GitHub client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
			if tc.pulls != nil {
				teller = teller.OnPullRequests(tc.pulls)
			}
			records, ctx := mergebotstore.New(database.Pool), t.Context()
			if told, err := teller.Tell(ctx, left); told || err != nil {
				t.Fatalf("Tell that GitHub refuses = %t %v; want the notice not told, and no error", told, err)
			}
			if owed, err := records.UntoldLeft(ctx, left.Repo, 10); err != nil || len(owed) != 0 {
				t.Fatalf("still owed %+v (%v)", owed, err)
			}
			if told, err := teller.Tell(ctx, left); told || err != nil || tc.pulls != nil && tc.pulls.calls != 1 {
				t.Fatalf("a second Tell = %t %v; want no second try", told, err)
			}
			var refused string
			var ended time.Time
			if err := database.Pool.QueryRow(ctx, `select coalesce(t.refused,''),s.ended_at from merge_bot_tells t join merge_bot_stagings s on (s.repo,s.id)=(t.repo,t.staging)
				where t.repo=$1 and t.staging=$2 and t.number=$3`, left.Repo, left.Staging, left.Number).Scan(&refused, &ended); err != nil || !strings.Contains(refused, tc.words) {
				t.Fatalf("stored refusal %q (%v); want GitHub's words, %q", refused, err, tc.words)
			}
			day, err := records.DayEndedStagingLeft(ctx, left.Repo, ended)
			if err != nil || len(day) != 1 || day[0].Told {
				t.Fatalf("the staging's departures %+v (%v); want one, not told", day, err)
			}
			id, layers := confirmedMerge(t, records, database, left)
			recordTestedTree(t, records, id, layers, "tested-tree")
			owed, err := records.UntoldMerges(ctx, left.Repo, 10)
			if err != nil || len(owed) != 1 {
				t.Fatalf("setup: owed notices = %+v (%v)", owed, err)
			}
			owed[0].IssueKey = ""
			if told, err := teller.TellMerge(ctx, owed[0]); told || err != nil {
				t.Fatalf("TellMerge that GitHub refuses = %t %v; want the notice not told, and no error", told, err)
			}
			if owed, err := records.UntoldMerges(ctx, left.Repo, 10); err != nil || len(owed) != 0 {
				t.Fatalf("a refused merge notice is still owed: %+v (%v)", owed, err)
			}
			if err := database.Pool.QueryRow(ctx, `select coalesce(refused_notices->>'2','') from merge_bot_merges where id=$1`, id).Scan(&refused); err != nil || !strings.Contains(refused, tc.words) {
				t.Fatalf("stored merge notice refusal %q (%v); want %q", refused, err, tc.words)
			}
		})
	}
}

// The group and the staging can each leave out the same head from a fork. The pull request gets one
// comment.
func TestMergeBotTellerTellsAForkWithNoIssueOnce(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) {
		l.IssueKey, l.Reason, l.Test = "", mergebot.LeftFromFork, ""
	})
	pulls := &pullRequestComments{}
	teller = teller.OnPullRequests(pulls)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("Tell = %t %v, comments %q; want one", told, err, pulls.sent)
	}
	again := left
	again.Staging, again.Reason, again.Test = uuid.Must(uuid.NewV7()), mergebot.LeftNotReady, string(mergebot.LeftOutFromFork)
	if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,$3,$4,'',$5,0,$6)`,
		again.Repo, again.Staging, again.Number, again.Head, again.Reason, again.Test); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), again); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("Tell of the staging's departure = %t %v, comments %q; want it told with no second comment", told, err, pulls.sent)
	}
}

// In stage mode the merge bot merges nothing and only tests pull requests, so it writes no comment on
// them. A pull request with no Dispatch issue that leaves a stage-mode staging, or that a stage-mode
// group leaves out as a fork, is told nothing on GitHub, as before the bot could land, and its notice
// is owed no more. In land mode the same two departures are told on their pull requests.
func TestMergeBotTellerCommentsOnNoPullRequestInStageMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCaseLeaving(t, mode, 0, 0, func(l *mergebot.StagingLeft) {
				l.IssueKey, l.Reason, l.Run, l.Test = "", mergebot.LeftOwnFailure, 402, "//pkg:x_test"
			})
			ctx := t.Context()
			var group uuid.UUID
			if err := database.Pool.QueryRow(ctx, `select group_id from merge_bot_stagings where repo=$1 and id=$2`, left.Repo, left.Staging).Scan(&group); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,3,$3,'',$4,0,'')`,
				left.Repo, group, strings.Repeat("c", 40), mergebot.LeftFromFork); err != nil {
				t.Fatal(err)
			}
			records := mergebotstore.New(database.Pool)
			owed, err := records.UntoldLeft(ctx, left.Repo, 10)
			if err != nil || len(owed) != 2 {
				t.Fatalf("setup: owed notices %+v (%v); want the staging's departure and the group's fork", owed, err)
			}
			pulls := &pullRequestComments{}
			teller = teller.OnPullRequests(pulls)
			for _, l := range owed {
				if told, err := teller.Tell(ctx, l); !told || err != nil {
					t.Fatalf("Tell #%d (%s) = %t %v; want it told", l.Number, l.Reason, told, err)
				}
			}
			if owed, err := records.UntoldLeft(ctx, left.Repo, 10); err != nil || len(owed) != 0 {
				t.Fatalf("still owed %+v (%v)", owed, err)
			}
			var told int
			if err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_tells where repo=$1 and refused is null`, left.Repo).Scan(&told); err != nil || told != 2 {
				t.Fatalf("%d notices told (%v); want 2", told, err)
			}
			if mode == mergebot.ModeStage && (pulls.calls != 0 || pulls.asked != 0) {
				t.Fatalf("stage mode asked GitHub %d times and sent the comments %q; want no GitHub call", pulls.asked+pulls.calls, pulls.sent)
			}
			if mode == mergebot.ModeLand && len(pulls.sent) != 2 {
				t.Fatalf("land mode sent the comments %q; want one on each pull request", pulls.sent)
			}
		})
	}
}

// A pull request with no issue can be in a public repository, so its comment holds none of the cause
// details that Dispatch keeps with a staging that ended with no result: they can name private issues,
// heads or log lines. The comment says that Dispatch holds them.
func TestMergeBotTellerKeepsTheCauseDetailsOfAStalledStagingOffThePullRequest(t *testing.T) {
	t.Parallel()
	const private = "runner log: HIDDEN-1 secret-rank token ghp_private"
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, nil)
	ctx := t.Context()
	for _, sql := range []string{
		`delete from merge_bot_staging_left where repo=$1 and staging=$2`,
		`update merge_bot_stagings set verdict='stalled',unknown_reason=$3,departure_issues='{"2":""}' where repo=$1 and id=$2`,
	} {
		args := []any{left.Repo, left.Staging}
		if strings.Contains(sql, "$3") {
			args = append(args, private)
		}
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	untold, err := mergebotstore.New(database.Pool).UntoldLeft(ctx, left.Repo, 10)
	if err != nil || len(untold) != 1 || untold[0].Reason != mergebot.LeftStalled || untold[0].IssueKey != "" || untold[0].Detail != private {
		t.Fatalf("setup: owed notices %+v (%v); want the stalled member, with no issue and the private details", untold, err)
	}
	pulls := &pullRequestComments{}
	if told, err := teller.OnPullRequests(pulls).Tell(ctx, untold[0]); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("Tell = %t %v, comments %q; want one", told, err, pulls.sent)
	}
	for _, secret := range []string{"HIDDEN", "secret-rank", "ghp_private", "runner log"} {
		if strings.Contains(pulls.sent[0], secret) {
			t.Errorf("the pull request's comment holds %q: %q", secret, pulls.sent[0])
		}
	}
	if !strings.Contains(pulls.sent[0], "Reason: this staging ended without a result that lets it merge.\n") ||
		!strings.Contains(pulls.sent[0], "Cause details:\n```\nDispatch holds them with this staging\n```") {
		t.Fatalf("the pull request's comment %q; want the reason, and that Dispatch holds the cause details", pulls.sent[0])
	}
}

// A stack layer that left because the layer below it left is told the failed test that made the
// lowest of those layers leave (R8: "The comment gives the run and the failed test"), as well as the
// layer below it.
func TestMergeBotTellerTellsALayerTheFailedTestOfTheLayerBelow(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) {
		l.Reason, l.Run, l.Test = mergebot.LeftOwnFailure, 402, "//pkg:x_test"
	})
	ctx := t.Context()
	for _, number := range []int{3, 4} {
		if _, err := database.Pool.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
			values($1,$2,$3,$4,'HIDDEN-1',$5,402,$6,$7)`, left.Repo, left.Staging, number, strings.Repeat(strconv.Itoa(number), 40), mergebot.LeftLayerBelow,
			fmt.Sprintf("#%d", number-1), []int{number - 1}); err != nil {
			t.Fatal(err)
		}
	}
	untold, err := mergebotstore.New(database.Pool).UntoldLeft(ctx, left.Repo, 10)
	if err != nil || len(untold) != 3 {
		t.Fatalf("setup: owed notices %+v (%v); want #2 and the two layers above it", untold, err)
	}
	for _, l := range untold {
		if told, err := teller.Tell(ctx, l); !told || err != nil {
			t.Fatalf("Tell #%d = %t %v", l.Number, told, err)
		}
	}
	for _, number := range []int{3, 4} {
		var body string
		if err := database.Pool.QueryRow(ctx, `select body from comments where body like $1`, fmt.Sprintf("#%d at %%", number)).Scan(&body); err != nil {
			t.Fatalf("the comment of #%d: %v", number, err)
		}
		for _, want := range []string{fmt.Sprintf("Layer below:\n```\n#%d\n```", number-1), "Failed test of #2:\n```\n//pkg:x_test\n```"} {
			if !strings.Contains(body, want) {
				t.Errorf("the comment of #%d lacks %q: %q", number, want, body)
			}
		}
	}
}

// A layer whose pull request has no issue is told on the pull request, which can be public, and a
// check belongs to an issue of Dispatch, which can be private. Where the layer below left for a check
// of its issue that the test of its group did not prove, the comment says that a check of the layer
// below is unproven and that Dispatch holds it, and names no check: the comment of a stalled staging
// keeps its cause details off the pull request so too.
func TestMergeBotTellerKeepsTheUnprovenCheckOfALayerBelowOffThePullRequest(t *testing.T) {
	t.Parallel()
	const check = "c-hidden-check"
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) {
		l.Reason, l.Run, l.Test = mergebot.LeftCheckNotProven, 402, check
	})
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
		values($1,$2,3,$3,'',$4,402,'#2','{2}')`, left.Repo, left.Staging, strings.Repeat("3", 40), mergebot.LeftLayerBelow); err != nil {
		t.Fatal(err)
	}
	untold, err := mergebotstore.New(database.Pool).UntoldLeft(ctx, left.Repo, 10)
	if err != nil || len(untold) != 2 || untold[0].Number != 2 || untold[0].Reason != mergebot.LeftCheckNotProven || untold[1].Number != 3 || untold[1].IssueKey != "" {
		t.Fatalf("setup: owed notices %+v (%v); want #2, for an unproven check, and #3 above it with no issue", untold, err)
	}
	pulls := &pullRequestComments{}
	if told, err := teller.OnPullRequests(pulls).Tell(ctx, untold[1]); !told || err != nil || len(pulls.sent) != 1 {
		t.Fatalf("Tell #3 = %t %v, comments %q; want one", told, err, pulls.sent)
	}
	comment := pulls.sent[0]
	for _, secret := range []string{check, "HIDDEN"} {
		if strings.Contains(comment, secret) {
			t.Errorf("the pull request's comment holds %q: %q", secret, comment)
		}
	}
	for _, want := range []string{"Layer below:\n```\n#2\n```", "Unproven check of #2:\n```\nDispatch holds it with this staging\n```"} {
		if !strings.Contains(comment, want) {
			t.Errorf("the pull request's comment lacks %q: %q", want, comment)
		}
	}
}
