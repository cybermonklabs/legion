//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
		{"conflict_at_landing", mergebot.ModeLand, mergebot.LeftConflict, "pkg/x.go", "Reason: it conflicts with main and the pull requests before it in the staging.", "Run: build:<staging>/2\nFiles:\n```\npkg/x.go\n```", 0},
		{"refused", mergebot.ModeLand, mergebot.LeftRefused, "Approval withdrawn", "Reason: GitHub refused or failed the merge of its stack.", "Run: build:<staging>/2\nGitHub's reason:\n```\nApproval withdrawn\n```", 0},
		{"cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "shard (x86-64-3)", "Reason: the staging work was cancelled 3 times.\nRun: https://github.com/acme/widgets/actions/runs/401\n", "Cancelled work:\n```\nshard (x86-64-3)\n```", 401},
		{"start cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "start", "Reason: the staging work was cancelled 3 times.\nRun: none (no staging run was selected)\n", "Cancelled work:\n```\nstart\n```", 0},
		{"land", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```", 402},
		{"build_service_failure", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: build:<staging>/2\nFailed test:\n```\n//pkg:x_test\n```", 0},
		{"not ready", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Run: https://github.com/acme/widgets/actions/runs/403\nNot ready:\n```\ndesign_gate_not_open\n```", 403},
		{"not_ready_before_run", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"not_ready_after_build_ref", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"not_ready_after_retried_build_ref", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Not ready:\n```\ndesign_gate_not_open\n```", 0},
		{"failed alone", mergebot.ModeLand, mergebot.LeftFailedAlone, "//pkg:x_test, //z:z_test", "Reason: its staging held only it, or only its stack's layers, and its failure names no other cause.", "Run: https://github.com/acme/widgets/actions/runs/404\nThe merge bot holds these heads until a head of this unit changes.\nFailed tests:\n```\n//pkg:x_test\n//z:z_test\n```", 404},
		{"layer below left", mergebot.ModeLand, mergebot.LeftLayerBelow, "#2", "Reason: the layer it stands on left this staging, and a layer cannot stay in a group without it.", "Run: https://github.com/acme/widgets/actions/runs/405\nLayer below:\n```\n#2\n```", 405},
		{"check not proven", mergebot.ModeLand, "check_not_proven", "c-exact", "Reason: the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass.", "Run: https://github.com/acme/widgets/actions/runs/406\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```", 406},
		{"check_not_proven_build", mergebot.ModeLand, "check_not_proven", "c-exact", "Reason: the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass.", "Run: build:<staging>/2\nThe merge bot holds this head until it changes.\nCheck:\n```\nc-exact\n```", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buildPushes, createdOnPush int
			switch tc.name {
			case "build_service_failure", "check_not_proven_build", "conflict_at_landing", "refused":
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
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from merge_bot_tells where told_at is not null)+(select count(*) from comments)+(select count(*) from events where type='comment.created')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed transaction left %d rows: %v", n, err)
	}
	var tries int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_tells where told_at is null and failed_at is not null and failure<>''`).Scan(&tries); err != nil || tries != 1 {
		t.Fatalf("merge_bot_tells holds %d untold rows with a failure after the failed transaction (%v); want the one try", tries, err)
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
				err := database.Pool.QueryRow(ctx, `select count(*) from merge_bot_tells where told_at is not null`).Scan(&receipts)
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

type failingComments struct {
	err    error
	writes int
}

func (c *failingComments) AppIdentity(context.Context) (int64, string, error) {
	return 7341, "dispatch-merge-bot", nil
}

func (c *failingComments) Comments(context.Context, string, int) ([]githubapp.IssueComment, error) {
	return nil, nil
}

func (c *failingComments) Comment(context.Context, string, int, string) (githubapp.IssueComment, error) {
	c.writes++
	return githubapp.IssueComment{}, c.err
}

func TestMergeBotTellerGivesUpOnlyWhenGitHubRefusesTheComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"no_pull_requests_write", fmt.Errorf("mint: %w", &githubapp.PullRequestsGrantError{InstallationID: 1}), true},
		{"forbidden", fmt.Errorf("POST comments: %w", &githubapp.StatusError{Status: http.StatusForbidden, Body: `{"message":"Resource not accessible by integration"}`}), true},
		{"not_found", &githubapp.StatusError{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}, true},
		{"gone", &githubapp.StatusError{Status: http.StatusGone, Body: `{"message":"Issues are disabled for this repo"}`}, true},
		{"spammed", &githubapp.StatusError{Status: http.StatusUnprocessableEntity, Body: `{"message":"Validation Failed","errors":["The endpoint has been spammed."]}`}, false},
		{"server_error", &githubapp.StatusError{Status: http.StatusBadGateway}, false},
		{"unauthorized", &githubapp.StatusError{Status: http.StatusUnauthorized, Body: `{"message":"Bad credentials"}`}, false},
		{"rate_limited", &githubapp.RateLimitError{Status: http.StatusForbidden, Wait: time.Minute}, false},
		{"secondary_rate_limit", fmt.Errorf("POST comments: %w", &githubapp.RateLimitError{Status: http.StatusForbidden, Wait: 30 * time.Second, Body: `{"message":"You have exceeded a secondary rate limit."}`}), false},
		{"proxy_did_not_forward", &githubapp.StatusError{Status: http.StatusForbidden, ProxyNotForwarded: true}, false},
		{"proxy_outcome_unknown", &githubapp.StatusError{Status: http.StatusForbidden, ProxyOutcomeUnknown: true}, false},
		{"proxy_outcome_unknown_not_found", fmt.Errorf("POST comments: %w", &githubapp.StatusError{Status: http.StatusNotFound, ProxyOutcomeUnknown: true}), false},
		{"no_answer", errors.New("connection reset by peer"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
			comments := &failingComments{err: tc.err}
			teller.WithPullRequestComments(comments)
			told, err := teller.Tell(t.Context(), left)
			if tc.refused && (told || err != nil) {
				t.Fatalf("Tell over GitHub's refusal %v = %t, %v; want no comment and no error, the refusal recorded", tc.err, told, err)
			}
			if !tc.refused && (told || !errors.Is(err, tc.err)) {
				t.Fatalf("Tell over the answer %v = %t, %v; want that answer's error", tc.err, told, err)
			}
			if comments.writes != 1 {
				t.Fatalf("Tell wrote the comment %d times; want one write", comments.writes)
			}
			untold, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 10)
			if err != nil {
				t.Fatal(err)
			}
			if pending := len(untold) == 1 && untold[0].Number == left.Number; pending == tc.refused {
				t.Fatalf("departures to tell after the answer %v = %+v; want the departure still to tell: %t", tc.err, untold, !tc.refused)
			}
			var rows int
			var comment *string
			if err := database.Pool.QueryRow(t.Context(), `select count(*), max(comment_id) from merge_bot_tells where repo=$1 and number=$2 and head=$3 and staging=$4 and told_at is not null`,
				left.Repo, left.Number, left.Head, left.Staging).Scan(&rows, &comment); err != nil {
				t.Fatal(err)
			}
			if (rows == 1 && comment == nil) != tc.refused || rows > 1 {
				t.Fatalf("after the answer %v merge_bot_tells holds %d rows of the departure, comment %v; want it recorded as told with no comment: %t", tc.err, rows, comment, tc.refused)
			}
		})
	}
}

func TestMergeBotTellerReadsANewUnitNoticePastAHundredItCannotTell(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"refused", &githubapp.StatusError{Status: http.StatusForbidden, Body: `{"message":"Resource not accessible by integration"}`}, true},
		{"failing", &githubapp.StatusError{Status: http.StatusBadGateway}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, 0, 0, func(l *mergebot.StagingLeft) { l.IssueKey = "" })
			teller.WithPullRequestComments(&failingComments{err: tc.err})
			unit := func(n int) string { return fmt.Sprintf("00000000-0000-7000-8000-%012d", n) }
			if _, err := database.Pool.Exec(t.Context(), `
				insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,unknown_reason,ended_at)
				select s.repo,('00000000-0000-7000-8000-'||lpad(n::text,12,'0'))::uuid,s.group_id,'base',
					jsonb_build_array(jsonb_build_object('number',2000+n,'head','unit-'||n)),'[]','unknown','unreadable',now()
				from merge_bot_stagings s cross join generate_series(1,101) n where s.repo=$1 and s.id=$2`, left.Repo, left.Staging); err != nil {
				t.Fatal(err)
			}
			untold, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 100)
			if err != nil || len(untold) != 100 {
				t.Fatalf("first read of the notices to tell = %d, %v; want 100", len(untold), err)
			}
			for _, l := range untold {
				told, err := teller.Tell(t.Context(), l)
				if told || (err == nil) != tc.refused {
					t.Fatalf("Tell #%d in %s = %t, %v; want no comment, and an error unless GitHub refused the comment for good (%v)", l.Number, l.Staging, told, err, tc.err)
				}
			}
			var refused int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_tells where repo=$1 and number between 2001 and 2100 and comment_id is null and told_at is not null`,
				left.Repo).Scan(&refused); err != nil || (refused == 100) != tc.refused || (refused != 0 && refused != 100) {
				t.Fatalf("%d of the 100 unit notices are recorded as told with no comment (%v); want all of them where GitHub refused, else none", refused, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `
				insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,unknown_reason,ended_at)
				select repo,$3::uuid,group_id,'base','[{"number":3999,"head":"unit-new"}]','[]','unknown','unreadable',now()
				from merge_bot_stagings where repo=$1 and id=$2`, left.Repo, left.Staging, unit(9999)); err != nil {
				t.Fatal(err)
			}
			untold, err = mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 100)
			if err != nil {
				t.Fatal(err)
			}
			var numbers []int
			for _, l := range untold {
				numbers = append(numbers, l.Number)
			}
			if !slices.Contains(numbers, 3999) || !slices.Contains(numbers, 2101) {
				t.Fatalf("notices to tell after 100 failed = %v; want the new unit's #3999 and #2101, which no try failed", numbers)
			}
			failed := slices.ContainsFunc(numbers, func(n int) bool { return n > 2000 && n <= 2100 })
			if tc.refused && failed {
				t.Fatalf("notices to tell after GitHub refused 100 = %v; want none of the refused", numbers)
			}
			if !tc.refused && (!failed || len(numbers) != 100) {
				t.Fatalf("notices to tell after 100 failed for a time = %v; want 100, the failed ones tried again after the new ones", numbers)
			}
		})
	}
}
