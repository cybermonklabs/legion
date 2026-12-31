//go:build testhooks

package delivery_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
	hubBesideVault    = 907113
	vaultRankOnlyPull = 907108
	vaultTitlePull    = 907111
	vaultBranchPull   = 907112
	vaultLinkedPull   = 907114
	vaultEarlierPull  = 907115
	vaultLatePull     = 907118
	vaultMidnightPull = 907119
	vaultFrontPull    = 907120
	vaultWaitingPull  = 907121
)

type outsiderLeftPull struct {
	number                int
	word                  string
	head, delivered, rank string
	title, branch         string
	deliveredTitle        string
	deliveredBranchKey    string
	linked                string
	namesVault            bool
}

var outsiderLeftPulls = []outsiderLeftPull{
	{number: vaultUnrankedPull, word: "wombat", head: "VAULT-2", title: "feat: axolotl outage", namesVault: true},
	{number: hubLeftPull, word: "plum_tart", head: "HUB-2", rank: "HUB-2", title: "feat: damson tart"},
	{number: 907105, word: "ocelot", head: "VAULT-3", rank: "VAULT-3", title: "feat: kakapo census", namesVault: true},
	{number: 907106, word: "plum_lint", title: "chore: kiwi bump"},
	{number: 907107, word: "civet", delivered: "VAULT-1", namesVault: true},
	{number: vaultRankOnlyPull, word: "gharial", rank: "VAULT-1", namesVault: true},
	{number: 907109, word: "serval", head: "HUB-1", delivered: "VAULT-1", namesVault: true},
	{number: 907110, word: "dingo", head: "VAULT-1", delivered: "HUB-1", namesVault: true},
	{number: vaultTitlePull, word: "tayra", head: "HUB-1", title: "fix: HUB-1 and the wording of VAULT-1", namesVault: true},
	{number: vaultBranchPull, word: "fossa", branch: "legion/VAULT-1-export", namesVault: true},
	{number: hubBesideVault, word: "lychee", head: "HUB-1"},
	{number: vaultLinkedPull, word: "margay", head: "HUB-1", linked: "VAULT-1", namesVault: true},
	{number: 907116, word: "bilby", deliveredTitle: "fix: the wording of VAULT-1", namesVault: true},
	{number: 907117, word: "pika", deliveredBranchKey: "VAULT-1", namesVault: true},
}

const (
	outsiderStagingBranch = "automation/merge-bot/019a1c0b-7777-7000-8000-000000000001/1"
	outsiderRefusal       = `"refused_reason":"The words of this refusal can name a pull request that you do not see."`
)

func outsiderPullHead(number int) string { return fmt.Sprintf("head-%d", number) }

func outsiderRank(key string) mergewindow.DeliveryRank {
	if key == "" {
		return mergewindow.DeliveryRank{}
	}
	project, _, _ := strings.Cut(key, "-")
	priority := 1
	own := deliveryrank.Base{Issue: key, Project: project, Board: "a0", CreatedAt: shadowDay}
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: project, Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
}

func outsiderPerson(t *testing.T, login string) func(target string) *http.Request {
	return func(target string) *http.Request {
		t.Helper()
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	}
}

func outsiderAgent(t *testing.T, handler http.Handler, person string, projects ...string) func(target string) *http.Request {
	t.Helper()
	token := apitest.MintListingToken(t, handler, person, "an agent of "+person+"'s", projects)
	return func(target string) *http.Request {
		t.Helper()
		return apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, "")
	}
}

func outsiderQueueRead(at time.Time, sha string, numbers ...int) mergebot.QueueRead {
	read := shadowQueueRead(at, sha, numbers...)
	for i, number := range numbers {
		read.Groups[0].Entries[i].Head = ""
		if number != 0 {
			read.Groups[0].Entries[i].Head = outsiderPullHead(number)
		}
	}
	return read
}

func outsiderOutOfOrder(read mergebot.QueueRead) mergebot.QueueRead {
	read.Groups[0].Entries[0].Position = len(read.Groups[0].Entries) + 1
	return read
}

func outsiderOutcome(number int, at time.Time, run int64, test string) mergebot.Outcome {
	outcome := shadowOutcome(number, mergebot.OutcomeLeftOwnFailure, at, run, test)
	outcome.Head = outsiderPullHead(number)
	return outcome
}

func mergeBotOutsiderHandler(t *testing.T) (http.Handler, func(visibility string)) {
	t.Helper()
	members := []mergebot.Member{
		{Number: vaultRankedPull, Head: outsiderPullHead(vaultRankedPull), Rank: outsiderRank("VAULT-1")},
		{Number: hubRankedPull, Head: outsiderPullHead(hubRankedPull), Rank: outsiderRank("HUB-1")},
	}
	records := &shadowRecords{
		groups: []mergebot.Group{{
			Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base1", Size: 4, Mode: mergebot.ModePrint, Members: members,
		}, {
			Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(-1, 30), BaseSHA: "base0", Size: 4, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: vaultEarlierPull, Head: outsiderPullHead(vaultEarlierPull), Rank: outsiderRank("VAULT-1")}},
		}},
		reads: []mergebot.QueueRead{
			outsiderQueueRead(shadowAt(0, 9), "g9", vaultEarlierPull),
			outsiderQueueRead(shadowAt(0, 59), "g1", vaultRankedPull, hubRankedPull),
			outsiderQueueRead(shadowAt(2, 59), "g2", vaultUnrankedPull),
			outsiderQueueRead(shadowAt(4, 59), "g3", vaultRankedPull, hubBesideVault),
			outsiderQueueRead(shadowAt(6, 59), "g4", vaultRankedPull, hubRankedPull),
			outsiderQueueRead(shadowAt(8, 59), "g5", vaultRankedPull, hubRankedPull),
			outsiderQueueRead(shadowAt(12, 59), "g6", hubRankedPull),
			outsiderQueueRead(shadowAt(14, 59), "g8", hubRankedPull, vaultBranchPull),
			outsiderQueueRead(shadowAt(15, 59), "g10", hubRankedPull, 0),
			outsiderQueueRead(shadowAt(16, 59), "g11", hubRankedPull),
			outsiderOutOfOrder(outsiderQueueRead(shadowAt(17, 50), "g12", vaultTitlePull, hubRankedPull)),
			outsiderQueueRead(shadowAt(17, 59), "g12", hubRankedPull),
		},
		outcomes: []mergebot.Outcome{
			outsiderOutcome(vaultRankedPull, shadowAt(1, 30), 101, "//vault:narwhal_test"),
			outsiderOutcome(hubRankedPull, shadowAt(7, 30), 104, "//hub:plum_test"),
			outsiderOutcome(vaultEarlierPull, shadowAt(0, 25), 109, "//left:bongo_test"),
		},
		causes: []mergebot.RunCause{
			{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(1, 30), Verdict: "leaves", Named: []int{vaultRankedPull}, Tests: []string{"//vault:narwhal_test"}},
			{Repo: shadowRepo, Run: 102, Attempt: 1, GroupSHA: "g2", At: shadowAt(3, 30), Verdict: "leaves", Named: []int{vaultUnrankedPull}, Tests: []string{"//left:wombat_test"}},
			{Repo: shadowRepo, Run: 103, Attempt: 1, GroupSHA: "g3", At: shadowAt(5, 30), Verdict: "leaves", Named: []int{vaultRankedPull, hubBesideVault}, Tests: []string{"//left:lychee_test", "//shared:manatee_test"}},
			{Repo: shadowRepo, Run: 104, Attempt: 1, GroupSHA: "g4", At: shadowAt(7, 30), Verdict: "leaves", Named: []int{hubRankedPull}, Tests: []string{"//shared:okapi_test"}},
			{Repo: shadowRepo, Run: 105, Attempt: 1, GroupSHA: "g5", At: shadowAt(9, 30), Verdict: "runs_again", Tests: []string{"//shared:dugong_test"}},
			{Repo: shadowRepo, Run: 106, Attempt: 1, GroupSHA: "g6", At: shadowAt(13, 30), Verdict: "runs_again", Tests: []string{"//hub:plum_rerun_test"}},
			{Repo: shadowRepo, Run: 107, Attempt: 1, GroupSHA: "g7", At: shadowAt(14, 30), Verdict: "runs_again", Tests: []string{"//shared:quoll_test"}},
			{Repo: shadowRepo, Run: 108, Attempt: 1, GroupSHA: "g8", At: shadowAt(15, 30), Verdict: "runs_again", Tests: []string{"//shared:vicuna_test"}},
			{Repo: shadowRepo, Run: 109, Attempt: 1, GroupSHA: "g9", At: shadowAt(0, 25), Verdict: "leaves", Named: []int{vaultEarlierPull}, Tests: []string{"//left:bongo_test"}},
			{Repo: shadowRepo, Run: 110, Attempt: 1, GroupSHA: "g10", At: shadowAt(16, 30), Verdict: "runs_again", Tests: []string{"//shared:kudu_test"}},
			{Repo: shadowRepo, Run: 111, Attempt: 1, GroupSHA: "g11", At: shadowAt(17, 30), Verdict: "leaves", Named: []int{vaultLatePull}, Tests: []string{"//shared:loris_test"}},
			{Repo: shadowRepo, Run: 112, Attempt: 1, GroupSHA: "g12", At: shadowAt(18, 30), Verdict: "leaves", Named: []int{hubRankedPull}, Tests: []string{"//shared:tapir_test"}},
		},
		bases: map[string]string{"g1": "base1", "g2": "base2", "g3": "base1", "g4": "base1", "g5": "base1", "g6": "base1", "g7": "base1", "g8": "base1", "g9": "base0", "g10": "base1", "g11": "base1", "g12": "base1"},
	}
	tested := slices.Clone(members)
	for i, pull := range outsiderLeftPulls {
		rank := outsiderRank(pull.rank)
		if pull.number == hubLeftPull {
			rank.Ranked.Effective = outsiderRank("VAULT-1").Ranked.Own
		}
		records.groups[0].LeftOut = append(records.groups[0].LeftOut, mergebot.LeftOut{Number: pull.number, Head: outsiderPullHead(pull.number), Rank: rank,
			Reason: mergebot.LeftOutCheckNotPassed, Check: "the " + pull.word + " check"})
		records.outcomes = append(records.outcomes, outsiderOutcome(pull.number, shadowAt(11, i), int64(120+i), "//left:"+pull.word+"_test"))
		tested = append(tested, mergebot.Member{Number: pull.number, Head: outsiderPullHead(pull.number), Rank: rank})
	}
	queueBranch := fmt.Sprintf("gh-readonly-queue/main/pr-%d-base1", hubRankedPull)
	handler, database := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", branch: queueBranch, created: shadowAt(1, 0), conclusion: "failure"},
		{id: 102, sha: "g2", branch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-base2", vaultUnrankedPull), created: shadowAt(3, 0), conclusion: "failure"},
		{id: 103, sha: "g3", branch: queueBranch, created: shadowAt(5, 0), conclusion: "failure"},
		{id: 104, sha: "g4", branch: queueBranch, created: shadowAt(7, 0), conclusion: "failure"},
		{id: 105, sha: "g5", branch: queueBranch, created: shadowAt(9, 0), conclusion: "failure"},
		{id: 106, sha: "g6", branch: queueBranch, created: shadowAt(13, 0), conclusion: "failure"},
		{id: 107, sha: "g7", branch: queueBranch, created: shadowAt(14, 0), conclusion: "failure"},
		{id: 108, sha: "g8", branch: queueBranch, created: shadowAt(15, 0), conclusion: "failure"},
		{id: 109, sha: "g9", branch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-base0", vaultEarlierPull), created: shadowAt(0, 10), conclusion: "failure"},
		{id: 110, sha: "g10", branch: queueBranch, created: shadowAt(16, 0), conclusion: "failure"},
		{id: 111, sha: "g11", branch: queueBranch, created: shadowAt(17, 0), conclusion: "failure"},
		{id: 112, sha: "g12", branch: queueBranch, created: shadowAt(18, 0), conclusion: "failure"},
	}, []shadowRun{
		{id: 201, sha: "s1", branch: outsiderStagingBranch, created: shadowAt(10, 0), conclusion: "success"},
		{id: 202, sha: "s2", branch: "automation/merge-bot/VAULT-1-fix", created: shadowAt(10, 30), conclusion: "success"},
	})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "HUB", "VAULT")
	for _, issue := range []struct{ key, title string }{{"VAULT-1", "Quokka ledger"}, {"HUB-1", "Plum harvest"}, {"VAULT-2", "Axolotl outage"},
		{"HUB-2", "Damson tart"}, {"VAULT-3", "Kakapo census"}} {
		project, _, _ := strings.Cut(issue.key, "-")
		if key := apitest.CreatedIssue(t, "file "+issue.title, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": issue.title, "force": true}, "alice")).Key; key != issue.key {
			t.Fatalf("%s is filed as %s, want %s", issue.title, key, issue.key)
		}
	}
	for _, pull := range slices.Concat([]outsiderLeftPull{
		{number: vaultRankedPull, head: "VAULT-1", title: "feat: quokka ledger"}, {number: hubRankedPull, head: "HUB-1", title: "feat: plum harvest"},
		{number: vaultLatePull, title: "fix: the last words of VAULT-1"},
	}, outsiderLeftPulls) {
		apitest.WriteHeadOnBase(t, database, shadowRepo, pull.number, outsiderPullHead(pull.number), "open", pull.head, "main")
		apitest.SeedExec(t, database, "the pull request's title and branch", `update pull_request_heads set title = $1, head_ref = coalesce(nullif($2, ''), head_ref)
			where number = $3`, pull.title, pull.branch, pull.number)
		if pull.delivered != "" || pull.deliveredTitle != "" || pull.deliveredBranchKey != "" {
			delivered := apitest.HubPR(pull.number, shadowAt(12, 0))
			delivered.Repo, delivered.Title = shadowRepo, cmp.Or(pull.deliveredTitle, delivered.Title)
			if pull.delivered != "" {
				delivered.IssueKey = &pull.delivered
			}
			apitest.UpsertPR(t, database, delivered)
		}
		if pull.deliveredBranchKey != "" {
			apitest.SeedExec(t, database, "the key in the branch of the delivery", `update delivery_pull_requests set attribution_title_keys = '{}', attribution_cited_issues = '{}',
				attribution_branch_keys = array[$1::text], attribution_commit_keys = '{}' where number = $2`, pull.deliveredBranchKey, pull.number)
		}
		if pull.linked != "" {
			apitest.SeedExec(t, database, "the issue's link to the pull request", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				pull.linked, fmt.Sprintf("https://github.com/%s/pull/%d", shadowRepo, pull.number))
		}
	}

	mixed := stagingDayRow(t, database, shadowRepo, shadowAt(4, 0), tested)
	visible := stagingDayRow(t, database, shadowRepo, shadowAt(5, 0), tested[1:2])
	titled := stagingDayRow(t, database, shadowRepo, shadowAt(6, 0), []mergebot.Member{members[1],
		{Number: vaultTitlePull, Head: outsiderPullHead(vaultTitlePull), Rank: outsiderRank("HUB-1")}})
	for _, left := range slices.Concat([]outsiderLeftPull{{number: vaultRankedPull, word: "narwhal", rank: "VAULT-1"}, {number: hubRankedPull, word: "plum", rank: "HUB-1"}}, outsiderLeftPulls) {
		apitest.SeedExec(t, database, "a departure", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
			values ($1, $2, $3, $4, $5, 'own_failure', 41, $6)`, shadowRepo, mixed, left.number, outsiderPullHead(left.number), left.rank, "//left:"+left.word+"_test")
		apitest.SeedExec(t, database, "the comment that told it", `insert into merge_bot_tells (repo, staging, number, head, comment_id) values ($1, $2, $3, $4, $5)`,
			shadowRepo, mixed, left.number, outsiderPullHead(left.number), "comment-"+left.word)
	}
	for _, left := range []struct {
		staging      uuid.UUID
		number       int
		reason, test string
	}{
		{titled, hubRankedPull, mergebot.LeftCancelledThrice, "the coati job"},
		{titled, hubLeftPull, mergebot.LeftFailedAlone, "//shared:caracal_test"},
		{titled, 907106, mergebot.LeftNotReady, "the olingo check of #907111 did not pass"},
		{titled, hubBesideVault, mergebot.LeftLayerBelow, "#907111, below the plum layer"},
		{visible, hubRankedPull, mergebot.LeftCancelledThrice, "the plum_cancelled job"},
		{visible, hubLeftPull, mergebot.LeftNotReady, "#907101 waits: VAULT-1 holds the jerboa check"},
	} {
		apitest.SeedExec(t, database, "a departure of the whole batch", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
			values ($1, $2, $3, $4, '', $5, 41, $6)`, shadowRepo, left.staging, left.number, outsiderPullHead(left.number), left.reason, left.test)
	}
	for staging, word := range map[uuid.UUID]string{mixed: "numbat", visible: "plum_retry", titled: "zorilla"} {
		tests, err := json.Marshal([]string{"//shared:" + word + "_test"})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, database, "the tests that ran again", `update merge_bot_stagings set retried = $2 where id = $1`, staging, tests)
		apitest.SeedExec(t, database, "the push that ran them again", `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, retry, intended_at)
			values ($1, $2, 1, $3, 'retry', jsonb_build_array(jsonb_build_object('Target', $4::text, 'Key', 'input-key')), $5)`,
			shadowRepo, staging, "automation/merge-bot/"+staging.String()+"/1", "//shared:"+word+"_test", shadowAt(5, 0))
		apitest.SeedExec(t, database, "the work that was cancelled", `insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ($1, $2, 1, 41, $3)`,
			shadowRepo, staging, "the "+word+" job")
	}
	apitest.SeedExec(t, database, "the merge journal", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, refused_kind, refused_reason, refused_at, stack_request, layers) values
		($1, $2, 'success_posted', 'main-1', $3, '', '', null, 'request-1',
			'[{"number":907101,"head":"head-907101","commit":""},{"number":907102,"head":"head-907102","commit":""}]'),
		($1, $2, 'failure_posted', 'main-1', $3::timestamptz + interval '1 hour', 'github_refused', 'Required status check "the wombat check" must pass first', $3, '',
			'[{"number":907103,"head":"head-907103","commit":""}]'),
		($1, $2, 'failure_posted', 'main-1', $3::timestamptz + interval '2 hours', 'github_refused', 'Required status check "the plum check" is expected', $3, '',
			'[{"number":907102,"head":"head-907102","commit":""}]'),
		($1, $2, 'failure_posted', 'main-1', $3::timestamptz + interval '3 hours', 'github_refused', 'Required status check "the meerkat check" is expected', $3, '',
			'[{"number":907102,"head":"head-907102","commit":""},{"number":907108,"head":"head-907108","commit":""}]'),
		($1, $2, 'failure_posted', 'main-1', $3::timestamptz + interval '4 hours', '', 'Required status check "the tarsier check" is expected', null, '',
			'[{"number":907111,"head":"head-907111","commit":""}]')`, shadowRepo, mixed, shadowAt(5, 0))
	apitest.SeedExec(t, database, "the tested trees' checks", `insert into merge_bot_tree_checks (repo, id, kind, number, head_sha, head_ref, base_sha, members, verdict, state, intended_at) values
		($1, $2, 'merge_group', 0, 'g1', 'refs/heads/gh-readonly-queue/main/pr-907102-base1', 'base1',
			'[{"number":907101,"head":"head-907101","position":1},{"number":907102,"head":"head-907102","position":2}]', 'runs_ci', 'ci_running', $4),
		($1, $3, 'merge_group', 0, 'g2', 'refs/heads/gh-readonly-queue/main/pr-907103-base2', 'base2',
			'[{"number":907103,"head":"head-907103","position":1}]', 'runs_ci', 'ci_running', $4::timestamptz + interval '1 hour')`,
		shadowRepo, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), shadowAt(6, 0))

	return handler, func(visibility string) {
		t.Helper()
		apitest.SeedExec(t, database, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}
}

// TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages: a batch holds a pull request of
// VAULT's and one of HUB's, and leaves out eleven more that VAULT hides: one source is enough, be it
// the stored head's issue, the delivery's, the rank's own one, an issue's link, or a key in the title
// or the branch of the stored head or of the delivery. It also leaves out two of HUB's, one of which
// ranks by an issue of VAULT's and stays visible all the same, and one that names no issue. The
// staging and the shadow report hold them all, the journal five, the tested trees three. The day's first run tests a pull
// request that only the rank of the evening before ties to VAULT. Once VAULT is private, bob, whom
// its list does not name, finds on none of the five pages VAULT's key, a title, or a check or test of
// a hidden pull request, nor the words of a refusal of a merge that holds one, be it the last of its
// layers and hidden by its rank alone: a fixed sentence says that there was one, also where the
// refusal has no kind. What belongs to a whole batch goes when one of its pull requests is hidden, by
// its title alone too: a run's tests go although the run lays them to a visible one, and also where
// its batch is not known, holds an entry that GitHub did not name, was read before the hidden one
// that the run lays them to joined it, or held a hidden one by a read out of order. A branch that somebody pushed by
// hand under the merge bot's prefix is not named. A visible pull request's departure keeps
// its words where they speak of it or of the layer below it, and where a batch without a hidden one
// left together; the merge window's line on one that was not ready goes from every batch. A test
// that a run lays to a hidden and a visible pull request goes from the run and stays with the visible
// one's outcome. An agent of alice's whose token names HUB alone is answered bob's bytes, though the
// list names alice. Alice is answered the bytes of before, and so is bob while VAULT is public. The
// tested trees hold no name: that page is a guard.
func TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages(t *testing.T) {
	t.Parallel()
	handler, makeVault := mergeBotOutsiderHandler(t)
	alice, bob, agent := outsiderPerson(t, "alice"), outsiderPerson(t, "bob"), outsiderAgent(t, handler, "alice", "HUB")
	routes := []string{"groups", "staging", "journal", "tree-checks", "shadow"}
	leftWords := func(ofVault bool) (words []string) {
		for _, pull := range outsiderLeftPulls {
			if pull.namesVault == ofVault {
				words = append(words, pull.word)
			}
		}
		return words
	}
	markers := append([]string{"VAULT", "vault", "Quokka", "quokka", "Axolotl", "axolotl", "Kakapo", "kakapo",
		"narwhal", "manatee", "dugong", "quoll", "vicuna", "numbat", "zorilla", "meerkat", "must pass first",
		"bongo", "kudu", "coati", "caracal", "olingo", "jerboa", "okapi", "tarsier", "loris", "tapir"}, leftWords(true)...)
	read := func(request func(target string) *http.Request) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for _, route := range routes {
			target := "/api/v2/merge-bot/" + route + "?repo=" + shadowRepo + "&day=" + shadowDay.Format(time.DateOnly)
			answers[route] = outsiderAnswer(t, handler, request(target))
		}
		return answers
	}

	before := read(alice)
	for route, words := range map[string][]string{
		"groups": append([]string{"VAULT-1"}, slices.Concat(leftWords(true), leftWords(false))...),
		"staging": append([]string{"dispatch://VAULT-1/comment/comment-narwhal", "dispatch://HUB-1/comment/comment-plum", `"target":"//shared:numbat_test"`, `"retried":["//shared:numbat_test"]`, "the numbat job", "narwhal",
			`"target":"//shared:zorilla_test"`, `"retried":["//shared:zorilla_test"]`, "the zorilla job",
			"the coati job", "caracal", "olingo", "jerboa", "below the plum layer", "the plum_cancelled job"}, slices.Concat(leftWords(true), leftWords(false))...),
		"shadow":      append([]string{"VAULT-1", "narwhal", "manatee", "dugong", "quoll", "vicuna", "bongo", "kudu", "okapi", "loris", "tapir", "automation/merge-bot/VAULT-1-fix", "//hub:plum_test", "//hub:plum_rerun_test", "bot_ran_ci"}, slices.Concat(leftWords(true), leftWords(false))...),
		"journal":     {outsiderPullHead(vaultRankedPull), "the wombat check", "must pass first", "the plum check", "the meerkat check", "the tarsier check"},
		"tree-checks": {outsiderPullHead(vaultRankedPull)},
	} {
		for _, word := range words {
			if !strings.Contains(before[route], word) {
				t.Fatalf("%s lacks %q before VAULT is private: %s", route, word, before[route])
			}
		}
	}
	requireSameAnswers(t, "bob before VAULT is private", read(bob), before)
	requireSameAnswers(t, "alice's agent before VAULT is private", read(agent), before)

	makeVault("private")
	requireSameAnswers(t, "alice once VAULT is private", read(alice), before)
	outside := read(bob)
	requireSameAnswers(t, "alice's agent once VAULT is private", read(agent), outside)
	for route, body := range outside {
		if fields := apitest.LeakedFields(body, markers, apitest.SightCall{}); len(fields) > 0 {
			t.Errorf("%s shows bob %q of VAULT's in %s", route, apitest.HeldMarkers(markers, apitest.SightCall{}, body), strings.Join(fields, ", "))
		}
		if !strings.Contains(body, outsiderPullHead(hubRankedPull)) {
			t.Errorf("%s no longer shows bob HUB's pull request: %s", route, body)
		}
	}
	if causeTests := "runs[].cause.tests[]"; slices.Contains(apitest.LeakedFields(outside["shadow"], []string{"lychee"}, apitest.SightCall{}), causeTests) {
		t.Errorf("shadow shows bob in %s the test that a run lays to VAULT's pull request and HUB's together: %s", causeTests, outside["shadow"])
	}
	if got := strings.Count(outside["journal"], outsiderRefusal); got != 3 {
		t.Errorf("the journal tells bob of %d refusals whose words he may not see, want 3: %s", got, outside["journal"])
	}
	t.Run("the names of what is visible and the numbers, reasons and states of what is hidden stay", func(t *testing.T) {
		kept := []string{"plum", "the lychee check", `"test":"//left:lychee_test"`, `"refused_kind":"github_refused"`, `"reason":"check_not_passed"`, `"reason":"own_failure"`,
			`"kind":"left_own_failure"`, `"verdict":"leaves"`, outsiderStagingBranch, `"id":202`, fmt.Sprintf(`"number":%d`, vaultRankedPull)}
		for _, pull := range outsiderLeftPulls {
			kept = append(kept, fmt.Sprintf(`"number":%d`, pull.number))
		}
		for _, word := range kept {
			if !slices.ContainsFunc(routes, func(route string) bool { return strings.Contains(before[route], word) }) {
				t.Errorf("no page held %q before VAULT is private", word)
			}
		}
		for route, body := range outside {
			for _, word := range kept {
				if got, want := strings.Count(body, word), strings.Count(before[route], word); got != want {
					t.Errorf("%s shows bob %q %d times, want %d as before: %s", route, word, got, want, body)
				}
			}
		}
	})

	makeVault("public")
	requireSameAnswers(t, "bob once VAULT is public again", read(bob), before)
}

// TestTheMergeBotsShadowJudgesTheNightByTheEveningBefore: a run of the evening ends after midnight, so
// the day of its outcome holds neither its group nor the rank that alone ties its pull request to
// VAULT. A landing in front shortens a batch between the evening's read of the queue and the day's
// first one, so only the evening's read shows that the batch held VAULT's. A third one has waited in the
// queue for more than a day, and only the group it was put in then holds its rank. Once VAULT is
// private, bob finds the failed test of none of them, and alice reads what she read before.
func TestTheMergeBotsShadowJudgesTheNightByTheEveningBefore(t *testing.T) {
	t.Parallel()
	group := func(at time.Time, number int, issue string) mergebot.Group {
		return mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: at, BaseSHA: "base0", Size: 4, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: number, Head: outsiderPullHead(number), Rank: outsiderRank(issue)}}}
	}
	behind := func(read mergebot.QueueRead) mergebot.QueueRead {
		waiting := outsiderQueueRead(read.ReadAt, "g2", vaultWaitingPull).Groups[0]
		waiting.Entries[0].Position = len(read.Groups[0].Entries) + 1
		read.Groups = append(read.Groups, waiting)
		return read
	}
	handler, database := shadowServer(t, &shadowRecords{
		groups: []mergebot.Group{group(shadowAt(-30, 0), vaultWaitingPull, "VAULT-1"), group(shadowAt(-1, 10), vaultMidnightPull, "VAULT-1"), group(shadowAt(-1, 30), hubRankedPull, "HUB-1")},
		reads: []mergebot.QueueRead{
			outsiderQueueRead(shadowAt(-29, 0), "g0", vaultWaitingPull),
			behind(outsiderQueueRead(shadowAt(-1, 50), "g1", vaultFrontPull, hubRankedPull)),
			behind(outsiderQueueRead(shadowAt(0, 1), "g1", hubRankedPull)),
		},
		outcomes: []mergebot.Outcome{
			outsiderOutcome(vaultMidnightPull, shadowAt(0, 5), 98, "//left:pangolin_test"),
			outsiderOutcome(vaultWaitingPull, shadowAt(0, 40), 102, "//left:tamarin_test"),
		},
		causes: []mergebot.RunCause{
			{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(0, 20), Verdict: "leaves", Named: []int{hubRankedPull}, Tests: []string{"//shared:potoo_test"}},
		},
		bases: map[string]string{"g1": "base0", "g2": "base0"},
	}, []shadowRun{
		{id: 101, sha: "g1", branch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-base0", hubRankedPull), created: shadowAt(0, 2), conclusion: "failure"},
		{id: 102, sha: "g2", branch: fmt.Sprintf("gh-readonly-queue/main/pr-%d-base0", vaultWaitingPull), created: shadowAt(0, 3), conclusion: "failure"},
	}, nil)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "HUB", "VAULT")
	apitest.CreatedIssue(t, "file VAULT-1", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "VAULT", "title": "Quokka ledger", "force": true}, "alice"))
	apitest.WriteHeadOnBase(t, database, shadowRepo, vaultFrontPull, outsiderPullHead(vaultFrontPull), "open", "", "main")
	apitest.SeedExec(t, database, "the title that names VAULT", `update pull_request_heads set title = 'fix: the first words of VAULT-1' where number = $1`, vaultFrontPull)
	read := func(login string) string {
		return outsiderAnswer(t, handler, outsiderPerson(t, login)("/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly)))
	}
	markers, before := []string{"pangolin", "potoo", "tamarin"}, read("alice")
	if held := apitest.HeldMarkers(markers, apitest.SightCall{}, before); len(held) != len(markers) {
		t.Fatalf("the shadow holds %q before VAULT is private, want %q: %s", held, markers, before)
	}
	if open := read("bob"); open != before {
		t.Fatalf("the shadow answers bob before VAULT is private\n%s\nwant\n%s", open, before)
	}
	apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	if listed := read("alice"); listed != before {
		t.Errorf("the shadow answers alice once VAULT is private\n%s\nwant\n%s", listed, before)
	}
	outside := read("bob")
	if fields := apitest.LeakedFields(outside, markers, apitest.SightCall{}); len(fields) > 0 {
		t.Errorf("the shadow shows bob %q of VAULT's in %s", apitest.HeldMarkers(markers, apitest.SightCall{}, outside), strings.Join(fields, ", "))
	}
}

func outsiderAnswer(t *testing.T, handler http.Handler, request *http.Request) string {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", request.URL, response.Code, response.Body)
	}
	return response.Body.String()
}

func requireSameAnswers(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for _, target := range slices.Sorted(maps.Keys(want)) {
		if got[target] != want[target] {
			t.Errorf("%s: %s is\n%s\nwant\n%s", what, target, got[target], want[target])
		}
	}
}
