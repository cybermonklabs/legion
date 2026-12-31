//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	vaultRankedPull   = 907101
	hubRankedPull     = 907102
	vaultUnrankedPull = 907103
	hubLeftPull       = 907104
	vaultLeftPull     = 907105
	noIssuePull       = 907106
	deliveredPull     = 907107
	rankAlonePull     = 907108
)

func outsiderPullHead(number int) string { return fmt.Sprintf("head-%d", number) }

func outsiderRank(key, project string) mergewindow.DeliveryRank {
	priority := 1
	own := deliveryrank.Base{Issue: key, Project: project, Board: "a0", CreatedAt: shadowDay}
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: project, Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
}

func mergeBotOutsiderHandler(t *testing.T) (http.Handler, func(visibility string)) {
	t.Helper()
	members := []mergebot.Member{
		{Number: vaultRankedPull, Head: outsiderPullHead(vaultRankedPull), Rank: outsiderRank("VAULT-1", "VAULT")},
		{Number: hubRankedPull, Head: outsiderPullHead(hubRankedPull), Rank: outsiderRank("HUB-1", "HUB")},
	}
	underVault := outsiderRank("HUB-2", "HUB")
	underVault.Ranked.Effective = outsiderRank("VAULT-1", "VAULT").Ranked.Own
	queued := func(at time.Time, sha string, numbers ...int) mergebot.QueueRead {
		read := shadowQueueRead(at, sha, numbers...)
		for i, number := range numbers {
			read.Groups[0].Entries[i].Head = outsiderPullHead(number)
		}
		return read
	}
	ended := func(number int, kind string, at time.Time, run int64, test string) mergebot.Outcome {
		outcome := shadowOutcome(number, kind, at, run, test)
		outcome.Head = outsiderPullHead(number)
		return outcome
	}
	records := &shadowRecords{
		groups: []mergebot.Group{{
			Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base1", Size: 4, Mode: mergebot.ModePrint, Members: members,
			LeftOut: []mergebot.LeftOut{
				{Number: vaultUnrankedPull, Head: outsiderPullHead(vaultUnrankedPull), Reason: mergebot.LeftOutCheckNotPassed, Check: "the wombat check of VAULT-1"},
				{Number: hubLeftPull, Head: outsiderPullHead(hubLeftPull), Rank: underVault, Reason: mergebot.LeftOutCheckNotPassed, Check: "the plum check"},
				{Number: vaultLeftPull, Head: outsiderPullHead(vaultLeftPull), Rank: outsiderRank("VAULT-3", "VAULT"), Reason: mergebot.LeftOutCheckNotPassed, Check: "the ocelot check"},
				{Number: noIssuePull, Head: outsiderPullHead(noIssuePull), Reason: mergebot.LeftOutCheckNotPassed, Check: "the plum lint of no issue"},
				{Number: deliveredPull, Head: outsiderPullHead(deliveredPull), Reason: mergebot.LeftOutCheckNotPassed, Check: "the civet check"},
				{Number: rankAlonePull, Head: outsiderPullHead(rankAlonePull), Rank: outsiderRank("VAULT-1", "VAULT"), Reason: mergebot.LeftOutCheckNotPassed, Check: "the gharial check"},
			},
		}},
		reads: []mergebot.QueueRead{
			queued(shadowAt(0, 59), "g1", vaultRankedPull, hubRankedPull),
			queued(shadowAt(2, 59), "g2", vaultUnrankedPull),
			queued(shadowAt(4, 59), "g3", vaultRankedPull, hubRankedPull),
			queued(shadowAt(6, 59), "g4", vaultRankedPull, hubRankedPull),
			queued(shadowAt(8, 59), "g5", vaultRankedPull, hubRankedPull),
		},
		outcomes: []mergebot.Outcome{
			ended(vaultRankedPull, mergebot.OutcomeLeftOwnFailure, shadowAt(1, 30), 101, "//vault:narwhal_test"),
			ended(vaultUnrankedPull, mergebot.OutcomeLeftOwnFailure, shadowAt(3, 30), 102, "//vault:wombat_test"),
			ended(hubRankedPull, mergebot.OutcomeLeftOwnFailure, shadowAt(7, 30), 104, "//hub:plum_test"),
			ended(noIssuePull, mergebot.OutcomeLeftOwnFailure, shadowAt(11, 30), 106, "//tools:plum_lint"),
			ended(deliveredPull, mergebot.OutcomeLeftOwnFailure, shadowAt(11, 31), 107, "//vault:civet_test"),
			ended(rankAlonePull, mergebot.OutcomeLeftOwnFailure, shadowAt(11, 32), 108, "//vault:gharial_test"),
		},
		causes: []mergebot.RunCause{
			{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(1, 30), Verdict: "leaves", Named: []int{vaultRankedPull}, Tests: []string{"//vault:narwhal_test"}},
			{Repo: shadowRepo, Run: 102, Attempt: 1, GroupSHA: "g2", At: shadowAt(3, 30), Verdict: "leaves", Named: []int{vaultUnrankedPull}, Tests: []string{"//vault:wombat_test"}},
			{Repo: shadowRepo, Run: 103, Attempt: 1, GroupSHA: "g3", At: shadowAt(5, 30), Verdict: "leaves", Named: []int{vaultRankedPull, hubRankedPull}, Tests: []string{"//shared:manatee_test"}},
			{Repo: shadowRepo, Run: 104, Attempt: 1, GroupSHA: "g4", At: shadowAt(7, 30), Verdict: "leaves", Named: []int{hubRankedPull}, Tests: []string{"//hub:plum_test"}},
			{Repo: shadowRepo, Run: 105, Attempt: 1, GroupSHA: "g5", At: shadowAt(9, 30), Verdict: "runs_again", Tests: []string{"//shared:dugong_test"}},
		},
		bases: map[string]string{"g1": "base1", "g2": "base2", "g3": "base1", "g4": "base1", "g5": "base1"},
	}
	queueBranch := fmt.Sprintf("gh-readonly-queue/main/pr-%d-base1", hubRankedPull)
	handler, database := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", branch: queueBranch, created: shadowAt(1, 0), conclusion: "failure"},
		{id: 102, sha: "g2", branch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-base2", vaultUnrankedPull), created: shadowAt(3, 0), conclusion: "failure"},
		{id: 103, sha: "g3", branch: queueBranch, created: shadowAt(5, 0), conclusion: "failure"},
		{id: 104, sha: "g4", branch: queueBranch, created: shadowAt(7, 0), conclusion: "failure"},
		{id: 105, sha: "g5", branch: queueBranch, created: shadowAt(9, 0), conclusion: "failure"},
	}, []shadowRun{{id: 201, sha: "s1", branch: "automation/merge-bot/" + uuid.NewString() + "/1", created: shadowAt(10, 0), conclusion: "success"}})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "HUB", "VAULT")
	for _, pull := range []struct {
		number         int
		project, title string
	}{{vaultRankedPull, "VAULT", "Quokka ledger"}, {hubRankedPull, "HUB", "Plum harvest"}, {vaultUnrankedPull, "VAULT", "Axolotl outage"},
		{hubLeftPull, "HUB", "Damson tart"}, {vaultLeftPull, "VAULT", "Kakapo census"}} {
		issue := apitest.CreatedIssue(t, "file "+pull.title, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": pull.project, "title": pull.title, "force": true}, "alice")).Key
		apitest.WriteHeadOnBase(t, database, shadowRepo, pull.number, outsiderPullHead(pull.number), "open", issue, "main")
		apitest.SeedExec(t, database, "the pull request's title", `update pull_request_heads set title = $1 where number = $2`, "feat: "+pull.title, pull.number)
	}
	for _, number := range []int{noIssuePull, deliveredPull, rankAlonePull} {
		apitest.WriteHeadOnBase(t, database, shadowRepo, number, outsiderPullHead(number), "open", "", "main")
	}
	delivered, vaultIssue := apitest.HubPR(deliveredPull, shadowAt(12, 0)), "VAULT-1"
	delivered.Repo, delivered.Title, delivered.IssueKey = shadowRepo, "feat: Quokka ledger", &vaultIssue
	apitest.UpsertPR(t, database, delivered)

	staging := stagingDayRow(t, database, shadowRepo, shadowAt(4, 0), members)
	apitest.SeedExec(t, database, "the departures", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test) values
		($1, $2, 907101, 'head-907101', 'VAULT-1', 'own_failure', 41, '//vault:narwhal_test'),
		($1, $2, 907102, 'head-907102', 'HUB-1', 'own_failure', 41, '//hub:plum_test'),
		($1, $2, 907103, 'head-907103', '', 'own_failure', 41, '//vault:wombat_test')`, shadowRepo, staging)
	apitest.SeedExec(t, database, "the comments that told them", `insert into merge_bot_tells (repo, staging, number, head, comment_id) values
		($1, $2, 907101, 'head-907101', 'comment-one'), ($1, $2, 907102, 'head-907102', 'comment-two')`, shadowRepo, staging)
	apitest.SeedExec(t, database, "the merge journal", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, refused_kind, refused_reason, refused_at, stack_request, layers) values
		($1, $2, 'success_posted', 'main-1', $3, '', '', null, 'request-1',
			'[{"number":907101,"head":"head-907101","commit":""},{"number":907102,"head":"head-907102","commit":""}]'),
		($1, $2, 'failure_posted', 'main-1', $3::timestamptz + interval '1 hour', 'github_refused', 'Pull request #907103 is not mergeable', $3, '',
			'[{"number":907103,"head":"head-907103","commit":""}]')`, shadowRepo, staging, shadowAt(5, 0))
	apitest.SeedExec(t, database, "the tested trees' checks", `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, state, intended_at) values
		($1, $2, 'merge_group', 'g1', 'refs/heads/gh-readonly-queue/main/pr-907102-base1', 'base1',
			'[{"number":907101,"head":"head-907101","position":1},{"number":907102,"head":"head-907102","position":2}]', 'runs_ci', 'ci_running', $4),
		($1, $3, 'merge_group', 'g2', 'refs/heads/gh-readonly-queue/main/pr-907103-base2', 'base2',
			'[{"number":907103,"head":"head-907103","position":1}]', 'runs_ci', 'ci_running', $4::timestamptz + interval '1 hour')`,
		shadowRepo, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), shadowAt(6, 0))

	return handler, func(visibility string) {
		t.Helper()
		apitest.SeedExec(t, database, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}
}

// TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages: a batch holds a pull request of
// VAULT's and one of HUB's. It leaves out four more of VAULT's, which the head, the delivery, the
// rank alone or the head and the rank give to VAULT, one of HUB's that ranks by an issue of VAULT's,
// and one that names no issue; the staging, the journal, the tested trees and the shadow report hold
// them too. Once VAULT is private, bob, whom its list does not name, finds on none of the five pages
// VAULT's key, a title, or a test or check that one of its pull requests failed. A test that a run
// lays to pull requests of both projects, or to none of its members, is one of VAULT's. The tests and
// checks of HUB's pull request and of the one with no issue stay as often as before, and so do the
// numbers of VAULT's pull requests. Alice, whom the list names, is answered the bytes of before, and
// so is bob while VAULT is public.
func TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages(t *testing.T) {
	t.Parallel()
	handler, makeVault := mergeBotOutsiderHandler(t)
	routes := []string{"groups", "staging", "journal", "tree-checks", "shadow"}
	markers := []string{"VAULT", "vault", "Quokka", "Axolotl", "Kakapo", "narwhal", "wombat", "ocelot", "manatee", "dugong", "civet", "gharial"}
	kept := []string{"plum"}
	for _, number := range []int{vaultRankedPull, vaultUnrankedPull, vaultLeftPull, deliveredPull, rankAlonePull} {
		kept = append(kept, fmt.Sprintf(`"number":%d`, number))
	}
	read := func(login string) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for _, route := range routes {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/"+route+"?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s = %d %s, want 200", route, login, response.Code, response.Body)
			}
			answers[route] = response.Body.String()
		}
		return answers
	}
	requireSame := func(what string, got, want map[string]string) {
		t.Helper()
		for _, route := range routes {
			if got[route] != want[route] {
				t.Errorf("%s: %s is\n%s\nwant\n%s", what, route, got[route], want[route])
			}
		}
	}

	before := read("alice")
	for route, words := range map[string][]string{
		"groups":  {"VAULT-1", "the wombat check", "the ocelot check", "the civet check", "the gharial check", "the plum check", "the plum lint"},
		"staging": {"dispatch://VAULT-1/comment/comment-one", "//vault:narwhal_test", "//vault:wombat_test", "//hub:plum_test"},
		"shadow": {"VAULT-1", "the wombat check", "the ocelot check", "the plum check", "//vault:narwhal_test", "//vault:wombat_test",
			"//vault:civet_test", "//vault:gharial_test", "//shared:manatee_test", "//shared:dugong_test", "//hub:plum_test", "//tools:plum_lint", "bot_ran_ci"},
		"journal": {outsiderPullHead(vaultRankedPull)}, "tree-checks": {outsiderPullHead(vaultRankedPull)},
	} {
		for _, word := range words {
			if !strings.Contains(before[route], word) {
				t.Fatalf("%s lacks %q before VAULT is private: %s", route, word, before[route])
			}
		}
	}
	requireSame("bob before VAULT is private", read("bob"), before)

	makeVault("private")
	requireSame("alice once VAULT is private", read("alice"), before)
	for route, body := range read("bob") {
		if fields := apitest.LeakedFields(body, markers, apitest.SightCall{}); len(fields) > 0 {
			t.Errorf("%s shows bob %q of VAULT's in %s", route, apitest.HeldMarkers(markers, apitest.SightCall{}, body), strings.Join(fields, ", "))
		}
		if !strings.Contains(body, outsiderPullHead(hubRankedPull)) {
			t.Errorf("%s no longer shows bob HUB's pull request: %s", route, body)
		}
		for _, word := range kept {
			if got, want := strings.Count(body, word), strings.Count(before[route], word); got != want {
				t.Errorf("%s shows bob %q %d times, want %d as before: %s", route, word, got, want, body)
			}
		}
	}

	makeVault("public")
	requireSame("bob once VAULT is public again", read("bob"), before)
}
