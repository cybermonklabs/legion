//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestAMergeBotTextNamesNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	t.Run("comment", func(t *testing.T) {
		t.Parallel()
		holdMergeBotComments(t)
	})
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		holdMergeBotStagingPage(t)
	})
	t.Run("lender", func(t *testing.T) {
		t.Parallel()
		holdMergeBotLender(t)
	})
}

func holdMergeBotStagingPage(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{MergeWindowRepos: []string{"acme/widgets"}})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.CreateTestProject(t, handler, "OPEN")
	apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	apitest.SeedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 8, "departed-head")
	seedReadPullRequest(t, database, "acme/widgets", 9, "seen-head")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	departed := mergebot.Member{Number: 8, Head: "departed-head", Rank: mergewindow.DeliveryRank{Known: true}}
	hidden := mergebot.Member{Number: 7007, Head: "hidden-head", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7007", Project: "PRIV"}}

	departures := []struct {
		name, reason, test string
		named              []int
		cut                bool
	}{
		{"a conflict with a hidden pull request that is no member", mergebot.LeftNotReady,
			"#8 (P2; approved at 8888888): #8 would add a conflict to #7007 (P0; queued) in `pkg/hidden.go`. #7007 merges first.", []int{7007}, true},
		{"a wait for a hidden layer", mergebot.LeftNotReady, "waits_for_layer: #7007", []int{7007}, true},
		{"a wait for a layer that Dispatch never saw", mergebot.LeftNotReady, "waits_for_layer: #4242", []int{4242}, true},
		{"a text whose names nobody stored, as an older build writes it", mergebot.LeftNotReady, "waits_for_layer: #7007", nil, true},
		{"a wait for a layer that the reader sees", mergebot.LeftNotReady, "waits_for_layer: #9", []int{9}, false},
		{"a cause that names no other pull request", mergebot.LeftNotReady, "design_gate_not_open", []int{}, false},
		{"a failed test", mergebot.LeftOwnFailure, "//pkg:x_test", nil, false},
		{"failures alone", mergebot.LeftFailedAlone, "//pkg:x_test", nil, false},
		{"cancelled work", mergebot.LeftCancelledThrice, "shard (x86-64-3) of #8", nil, false},
		{"a file in conflict", mergebot.LeftConflict, "changes/OPEN-12-fix.yaml", nil, false},
		{"a file whose path names a hidden issue", mergebot.LeftConflict, "changes/PRIV-12-fix.yaml", nil, true},
		{"a file whose name holds a hidden issue in small letters", mergebot.LeftConflict, "changes/priv-7007-fix.yaml", nil, true},
		{"a file whose name gives a pull request outside the staging", mergebot.LeftConflict, "changes/pr77-Changed.yaml", nil, true},
		{"cancelled work that names a pull request outside the staging", mergebot.LeftCancelledThrice, "shard of #77", nil, true},
		{"cancelled work that names the same number of another repository", mergebot.LeftCancelledThrice, "shard of https://github.com/acme/other/pull/8", nil, true},
		{"a failed test that names no pull request", mergebot.LeftOwnFailure, "//pkg:x_test", []int{}, false},
	}
	stagings := make([]string, len(departures))
	for i, departure := range departures {
		id := stagingDayRow(t, database, "acme/widgets", day.Add(time.Duration(i)*time.Minute), []mergebot.Member{departed})
		stagings[i] = id.String()
		apitest.SeedExec(t, database, departure.name, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
			values ('acme/widgets', $1, 8, 'departed-head', '', $2, 41, $3, $4)`, id, departure.reason, departure.test, departure.named)
	}
	unseen := stagingDayRow(t, database, "acme/widgets", day.Add(2*time.Hour), []mergebot.Member{departed, {Number: 4242, Head: "unseen-head"}})
	apitest.SeedExec(t, database, "a failed test beside a member that Dispatch never saw", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ('acme/widgets', $1, 8, 'departed-head', '', 'own_failure', 41, '//pkg:x_test')`, unseen)
	above := stagingDayRow(t, database, "acme/widgets", day.Add(time.Hour), []mergebot.Member{hidden, {Number: 8, Head: "departed-head", Rank: departed.Rank, Lower: 7007}})
	apitest.SeedExec(t, database, "a layer above a hidden member", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
		values ('acme/widgets', $1, 8, 'departed-head', '', 'layer_below_left', 41, '#7007', '{7007}')`, above)

	read := func(login string) (map[string]api.MergeBotStagingLeftV2ForTest, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("the staging day as %s = %d %s", login, response.Code, response.Body)
		}
		raw := response.Body.String()
		left := map[string]api.MergeBotStagingLeftV2ForTest{}
		for _, staging := range apitest.DecodeBody[api.MergeBotStagingsV2ForTest](t, response).Stagings {
			if len(staging.Left) != 1 {
				t.Fatalf("staging %s lists the departures %+v to %s, want one", staging.ID, staging.Left, login)
			}
			left[staging.ID] = staging.Left[0]
		}
		return left, raw
	}
	require := func(login string, cuts bool) {
		t.Helper()
		left, raw := read(login)
		for i, departure := range departures {
			want := api.MergeBotStagingLeftV2ForTest{Number: 8, Head: "departed-head", Reason: departure.reason, Run: 41, Test: departure.test}
			if cuts && departure.cut {
				want.Test = ""
			}
			if got, shown := left[stagings[i]]; !shown || got != want {
				t.Errorf("%s: %s reads %+v, want %+v", departure.name, login, got, want)
			}
		}
		if got, shown := left[unseen.String()]; !shown || (got.Test == "") != cuts {
			t.Errorf("beside a member that Dispatch never saw %s reads %+v, want its test %t", login, got, !cuts)
		}
		if _, shown := left[above.String()]; shown == cuts {
			t.Errorf("%s reads the staging of a hidden member: %t, want %t", login, shown, !cuts)
		}
		if names := strings.Contains(raw, "#7007") || strings.Contains(raw, ":7007") || strings.Contains(raw, "pkg/hidden.go"); names == cuts {
			t.Errorf("the page names the hidden pull request to %s: %t, want %t: %s", login, names, !cuts, raw)
		}
	}
	require("alice", false)
	require("bob", true)

	apitest.SeedExec(t, database, "the control: texts that name nobody", `update merge_bot_staging_left set named_pull_requests = '{}'`)
	if left, _ := read("bob"); left[stagings[0]].Test != departures[0].test {
		t.Errorf("bob reads %q where the text names nobody, want the text %q", left[stagings[0]].Test, departures[0].test)
	}
	apitest.SeedExec(t, database, "the names as an older build leaves them", `update merge_bot_staging_left set named_pull_requests = null`)
	apitest.SeedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'PRIV'`)
	require("bob", false)
}

func holdMergeBotLender(t *testing.T) {
	inherits := func(rank string) string {
		return "#2 (HIDDEN-1 at board rank U, " + rank + " waits on it through blocked_by; approved at 2222222): " +
			"#2 would add a conflict to #41 (HIDDEN-2 at board rank a; queued) in `pkg/x.go`. #41 merges first."
	}
	named := inherits("inheriting the rank of OTHER-5 at board rank 0A, which")
	unnamed := inherits("inheriting a higher rank from an unfinished issue that")
	ownNamed := inherits("inheriting the rank of HIDDEN-5 at board rank 0A, which")
	moved := strings.Replace(ownNamed, "HIDDEN-1 at board rank U", "OTHER-5 at board rank 0A", 1)
	for _, tc := range []struct {
		name, other string
		limited     bool
		text, want  string
	}{
		{"an issue that a limited member who reads the comment may not see", "public", true, named, unnamed},
		{"an issue of a private project", "private", false, named, unnamed},
		{"an issue of the comment's own project", "public", true, ownNamed, ownNamed},
		{"an issue with everything public and nobody limited", "public", false, named, named},
		{"an issue that a limited member may not see and that #2 had before", "public", true, moved, ""},
		{"an issue that #2 had before, with everything public and nobody limited", "public", false, moved, moved},
	} {
		t.Run("comment on "+tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCase(t, mergebot.ModeLand)
			apitest.SeedExec(t, database, "the told project public", `update projects set visibility = 'public' where key = 'HIDDEN'`)
			apitest.SeedExec(t, database, "the lender's project", `insert into projects(key,name,default_assignee,visibility,owner) values('OTHER','Other','alice',$1,'alice')`, tc.other)
			if tc.limited {
				apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
			}
			seedLowerLayer(t, database, true, "HIDDEN-2")
			left.Reason, left.Test, left.Named = mergebot.LeftNotReady, tc.text, []int{41}
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			want := "\nNot ready:\n```\n" + strings.ReplaceAll(tc.want, ", ", "\n") + "\n```"
			if tc.want == "" {
				if strings.Contains(body, "OTHER-") || strings.Contains(body, "board rank") || strings.Contains(body, "Not ready:") {
					t.Errorf("the comment reads\n%q\nwant its cause left out", body)
				}
			} else if !strings.Contains(body, want) {
				t.Errorf("the comment reads\n%q\nwant in it\n%q", body, want)
			}
		})
	}
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{MergeWindowRepos: []string{"acme/widgets"}})
		apitest.SeedPeople(t, database, "alice", "bob")
		apitest.CreateTestProject(t, handler, "OTHER")
		apitest.CreateTestProject(t, handler, "HIDDEN")
		apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = 'acme/widgets' where key = 'HIDDEN'`)
		apitest.SeedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'OTHER'`)
		seedReadPullRequest(t, database, "acme/widgets", 2, "departed-head")
		seedReadPullRequest(t, database, "acme/widgets", 41, "seen-head")
		departed := mergebot.Member{Number: 2, Head: "departed-head", Rank: mergewindow.DeliveryRank{Known: true}}
		lines := []string{named, moved}
		for i, line := range lines {
			at := time.Date(2026, 12, 7, 0, i, 0, 0, time.UTC)
			id := stagingDayRow(t, database, "acme/widgets", at, []mergebot.Member{departed})
			apitest.SeedExec(t, database, "a departure whose text names an issue of OTHER", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test, named_pull_requests)
				values ('acme/widgets', $1, 2, 'departed-head', '', $2, 41, $3, '{41}')`, id, mergebot.LeftNotReady, line)
		}
		require := func(login string, want ...string) {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("the staging day as %s = %d %s", login, response.Code, response.Body)
			}
			var texts []string
			for _, staging := range apitest.DecodeBody[api.MergeBotStagingsV2ForTest](t, response).Stagings {
				for _, left := range staging.Left {
					if left.Reason != mergebot.LeftNotReady {
						t.Errorf("%s reads the reason %q, want %q", login, left.Reason, mergebot.LeftNotReady)
					}
					texts = append(texts, left.Test)
				}
			}
			if !slices.Equal(texts, want) {
				t.Errorf("%s reads the texts %q, want %q", login, texts, want)
			}
		}
		require("alice", lines...)
		require("bob", "", "")
		apitest.SeedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'OTHER'`)
		require("bob", lines...)
	})
}

func TestATextWithNoRecordOfItsNamesIsGivenOnlyToAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	const label, work, words = "//pkg:names_7007_test", "shard (7007)", "Required check \"names #7007\" is expected."
	departures := []string{mergebot.LeftOwnFailure, mergebot.LeftFailedAlone, mergebot.LeftCancelledThrice, mergebot.LeftConflict}
	group := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(7, 0), Size: 4, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{{Number: 8, Head: "h8", Rank: mergewindow.DeliveryRank{Known: true}}},
		LeftOut: []mergebot.LeftOut{{Number: 9, Head: "h9", Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutCheckNotPassed, Check: "check of #7007", Fact: "fact of #7007"},
			{Number: 10, Head: "h10", Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutCheckNotPassed, Check: "ci", Fact: "own CI", NamesKnown: true}}}
	handler, database := shadowServer(t, &shadowRecords{
		groups: []mergebot.Group{group},
		reads:  []mergebot.QueueRead{shadowQueueRead(shadowAt(8, 0), "group-readable", 8)},
		outcomes: []mergebot.Outcome{shadowOutcome(8, mergebot.OutcomeLeftOwnFailure, shadowAt(8, 30), 1, label),
			shadowOutcome(9, mergebot.OutcomeLeftOwnFailure, shadowAt(8, 31), 1, "//pkg:PRIV-12_test"),
			shadowOutcome(10, mergebot.OutcomeLeftOwnFailure, shadowAt(8, 32), 1, "//pkg:priv-12_test")},
		causes: []mergebot.RunCause{{Repo: shadowRepo, Run: 1, Attempt: 1, GroupSHA: "group-readable", At: shadowAt(8, 20), Verdict: "leaves", Named: []int{8}, Tests: []string{label}}},
	}, []shadowRun{{id: 1, sha: "group-readable", created: shadowAt(8, 1), conclusion: "failure"}}, nil)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.CreateTestProject(t, handler, "OPEN")
	apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = $1 where key = 'OPEN'`, shadowRepo)
	apitest.SeedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	var members []mergebot.Member
	for i := range departures {
		number, head := 8+i, fmt.Sprintf("h%d", 8+i)
		seedReadPullRequest(t, database, shadowRepo, number, head)
		members = append(members, mergebot.Member{Number: number, Head: head})
	}
	staging := stagingDayRow(t, database, shadowRepo, shadowAt(8, 0), members)
	for i, reason := range departures {
		apitest.SeedExec(t, database, reason, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
			values ($1, $2, $3, $4, '', $5, 41, $6)`, shadowRepo, staging, members[i].Number, members[i].Head, reason, reason+" of #7007")
	}
	apitest.SeedExec(t, database, "a push that retries a test", `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, retry, intended_at)
		values ($1, $2, 1, $3, 'retry', $4::jsonb, $5)`, shadowRepo, staging, api.MergeBotStagingBranchesForTest+staging.String()+"/1",
		fmt.Sprintf(`[{"Target":%q,"Key":"input"}]`, label), shadowAt(8, 1))
	apitest.SeedExec(t, database, "cancelled work", `insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ($1, $2, 1, 41, $3)`,
		shadowRepo, staging, work)
	apitest.SeedExec(t, database, "a refused merge", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, refused_kind, refused_reason, refused_at, layers)
		values ($1, $2, 'failure_posted', 'base', $3, $4, $5, $3, '[{"number":8,"head":"h8","commit":""}]')`,
		shadowRepo, staging, shadowAt(9, 0), mergebot.RefusedByGitHub, words)

	type field struct {
		route, path    string
		partial, every any
		stays          string
	}
	fields := []field{
		{"groups", "groups.0.left_out.0.check", "", "check of #7007", "groups.0.left_out.0.reason"},
		{"groups", "groups.0.left_out.0.fact", "", "fact of #7007", "groups.0.left_out.0.reason"},
		{"shadow", "groups.0.left_out.0.check", "", "check of #7007", "groups.0.left_out.0.reason"},
		{"shadow", "groups.0.left_out.0.fact", "", "fact of #7007", "groups.0.left_out.0.reason"},
		{"groups", "groups.0.left_out.1.check", "ci", "ci", "groups.0.left_out.1.reason"},
		{"groups", "groups.0.left_out.1.fact", "own CI", "own CI", "groups.0.left_out.1.reason"},
		{"shadow", "groups.0.left_out.1.check", "ci", "ci", "groups.0.left_out.1.reason"},
		{"shadow", "groups.0.left_out.1.fact", "own CI", "own CI", "groups.0.left_out.1.reason"},
		{"shadow", "outcomes.0.test", label, label, "outcomes.0.kind"},
		{"shadow", "outcomes.1.test", "//pkg:_test", "//pkg:PRIV-12_test", "outcomes.1.kind"},
		{"shadow", "outcomes.2.test", "//pkg:_test", "//pkg:priv-12_test", "outcomes.2.kind"},
		{"shadow", "runs.0.members.0.outcome.test", label, label, "runs.0.members.0.outcome.kind"},
		{"shadow", "runs.0.cause.tests", []any{}, []any{label}, "runs.0.cause.verdict"},
		{"staging", "stagings.0.cancels", []any{}, []any{map[string]any{"work": work, "count": 1.0}}, "stagings.0.verdict"},
		{"staging", "stagings.0.retried", []any{}, []any{"//pkg:retry"}, "stagings.0.verdict"},
		{"staging", "stagings.0.pushes.0.retry", []any{}, []any{map[string]any{"target": label, "key": "input"}}, "stagings.0.pushes.0.reason"},
		{"journal", "entries.0.refused_reason", "", words, "entries.0.refused_kind"},
	}
	for i, reason := range departures {
		row := fmt.Sprintf("stagings.0.left.%d.", i)
		fields = append(fields, field{"staging", row + "test", "", reason + " of #7007", row + "reason"})
	}
	at := func(answer any, path string) any {
		t.Helper()
		for step := range strings.SplitSeq(path, ".") {
			switch held := answer.(type) {
			case map[string]any:
				value, ok := held[step]
				if !ok {
					t.Fatalf("the answer holds no %s of %s: %v", step, path, held)
				}
				answer = value
			case []any:
				index, err := strconv.Atoi(step)
				if err != nil || index >= len(held) {
					t.Fatalf("the answer holds no row %s of %s: %v", step, path, held)
				}
				answer = held[index]
			default:
				t.Fatalf("the answer holds no %s of %s: %v", step, path, held)
			}
		}
		return answer
	}
	query := "repo=" + shadowRepo + "&day=" + shadowDay.Format(time.DateOnly)
	require := func(login string, every bool) {
		t.Helper()
		for _, field := range fields {
			member, answer := botDayJSON(t, handler, field.route, "alice", query), botDayJSON(t, handler, field.route, login, query)
			want := field.partial
			if every {
				want = field.every
			}
			if got := at(answer, field.path); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %s reads %s %#v, want %#v", field.route, login, field.path, got, want)
			}
			if got, want := at(answer, field.stays), at(member, field.stays); got != want || got == "" {
				t.Errorf("%s: %s reads %s %#v, want %#v beside %s", field.route, login, field.stays, got, want, field.path)
			}
		}
	}
	require("alice", true)
	require("bob", false)
	apitest.SeedExec(t, database, "every project public", `update projects set visibility = 'public' where key = 'PRIV'`)
	require("bob", true)
}

func TestAMergeBotCommentSaysTheTestOfAStagingThatItsReadersSee(t *testing.T) {
	t.Parallel()
	const own, failed = 41, "//pkg:x_test"
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	apitest.SeedExec(t, database, "the issue's project public", `update projects set visibility = 'public' where key = 'HIDDEN'`)
	apitest.SeedExec(t, database, "another public project and the one private project", `insert into projects(key,name,default_assignee,visibility,owner)
		values('OTHER','Other','alice','public','alice'),('SECRET','Secret','alice','private','alice')`)
	seedReadPullRequestOf(t, database, 2, left.Head, "HIDDEN-1")
	seedLowerLayer(t, database, true, "HIDDEN-2")
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "SECRET-1")
	apitest.SeedExec(t, database, "an issue of the other public project", `insert into issues(key,project_key,number,title,created_by,rank)
		values('OTHER-1','OTHER',1,'Other issue','{"kind":"user","id":"alice"}','a')`)
	seedReadPullRequestOf(t, database, 42, "other-public-head", "OTHER-1")
	bot := mergebotstore.New(database.Pool)
	for i, tc := range []struct {
		name, reason, text string
		beside             int
		limited, says      bool
	}{
		{"a failed test", mergebot.LeftOwnFailure, failed, own, false, true},
		{"failures alone", mergebot.LeftFailedAlone, failed, own, false, true},
		{"cancelled work", mergebot.LeftCancelledThrice, "shard (x86-64-3)", own, false, true},
		{"a file in conflict", mergebot.LeftConflict, "pkg/x.go", own, false, true},
		{"a failed test beside a hidden pull request", mergebot.LeftOwnFailure, failed, 7007, false, false},
		{"failures alone beside a hidden pull request", mergebot.LeftFailedAlone, failed, 7007, false, false},
		{"cancelled work beside a hidden pull request", mergebot.LeftCancelledThrice, "shard (x86-64-3)", 7007, false, false},
		{"a file in conflict beside a hidden pull request", mergebot.LeftConflict, "pkg/x.go", 7007, false, false},
		{"a failed test beside work of a second public project, while nobody is limited", mergebot.LeftOwnFailure, failed, 42, false, true},
		{"a failed test beside a pull request that Dispatch never saw", mergebot.LeftOwnFailure, failed, 4242, false, false},
		{"a file whose path names a hidden issue", mergebot.LeftConflict, "packages/x/.changes/unreleased/SECRET-12-fix-Fixed.yaml", own, false, false},
		{"a file whose path names an issue of the project", mergebot.LeftConflict, "packages/x/.changes/unreleased/HIDDEN-12-fix-Fixed.yaml", own, false, true},
		{"a job that names a pull request outside the staging", mergebot.LeftCancelledThrice, "shard of #77", own, false, false},
		{"a job that names a member of the staging", mergebot.LeftCancelledThrice, "shard of #41", own, false, true},
		{"a job with the address of a pull request outside the staging", mergebot.LeftCancelledThrice, "shard of https://github.com/acme/widgets/pull/77", own, false, false},
		{"a job with the address of a member of the staging", mergebot.LeftCancelledThrice, "shard of https://github.com/acme/widgets/pull/41", own, false, true},
		{"a job with a member's number in another repository", mergebot.LeftCancelledThrice, "shard of acme/other#41", own, false, false},
		{"a test whose label names a pull request outside the staging", mergebot.LeftOwnFailure, "//pkg:pr_77_test", own, false, false},
		{"a test whose label ends in a word with a number", mergebot.LeftOwnFailure, "//pkg:expr3_test", own, false, true},
		{"a file whose name gives a pull request outside the staging", mergebot.LeftConflict, "packages/x/.changes/unreleased/pr77-Changed.yaml", own, false, false},
		{"a file whose name gives a member of the staging", mergebot.LeftConflict, "packages/x/.changes/unreleased/pr41-Changed.yaml", own, false, true},
		{"a file whose name holds a hidden issue in small letters", mergebot.LeftConflict, "packages/x/.changes/unreleased/secret-1-one-pass-Fixed.yaml", own, false, false},
		{"a file whose name holds an issue of the project in small letters", mergebot.LeftConflict, "packages/x/.changes/unreleased/hidden-2-one-pass-Fixed.yaml", own, false, true},
		{"a failed test beside work of a second public project, once a member is limited", mergebot.LeftOwnFailure, failed, 42, true, false},
		{"a failed test once a member is limited", mergebot.LeftOwnFailure, failed, own, true, true},
	} {
		if tc.limited {
			apitest.SeedExec(t, database, "a limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted') on conflict do nothing`)
		}
		head := fmt.Sprintf("%040x", i+1)
		apitest.SeedExec(t, database, "what the staging held", `update merge_bot_stagings
			set members = jsonb_build_array(members->0 || jsonb_build_object('head', $1::text), jsonb_build_object('number', $2::int, 'head', 'other-head'))`, head, tc.beside)
		apitest.SeedExec(t, database, "how the pull request left it", `update merge_bot_staging_left
			set head = $1, reason = $2, test = $3, run = 405, named_pull_requests = null, told_at = null`, head, tc.reason, tc.text)
		untold, err := bot.UntoldLeft(t.Context(), "acme/widgets", 10)
		if err != nil || len(untold) != 1 {
			t.Fatalf("%s: the departures to tell are %+v, %v; want one", tc.name, untold, err)
		}
		if told, err := teller.Tell(t.Context(), untold[0]); !told || err != nil {
			t.Fatalf("%s: Tell = %t %v", tc.name, told, err)
		}
		want, err := api.MergeBotTellBodyForTest(untold[0], mergebot.ModeLand, !tc.says)
		if err != nil || strings.Contains(want, tc.text) != tc.says || !strings.Contains(want, "\nReason: ") || !strings.Contains(want, "\nRun: ") {
			t.Fatalf("%s: the wanted comment is %q, %v", tc.name, want, err)
		}
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from merge_bot_tells t join comments c on c.id::text = t.comment_id where t.head = $1`, head).Scan(&body); err != nil {
			t.Fatal(err)
		}
		if body != want {
			t.Errorf("%s: the comment reads\n%q\nwant\n%q", tc.name, body, want)
		}
	}
}
