//go:build testhooks

package delivery_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
	hubConflictPull   = 907118
)

type outsiderLeftPull struct {
	number                int
	word                  string
	head, delivered, rank string
	title, branch         string
	deliveredTitle        string
	deliveredBranchKey    string
	linked, linkedAt      string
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
	{number: 907119, word: "markhor", head: "HUB-1", linked: "VAULT-1", linkedAt: "/files", namesVault: true},
	{number: 907120, word: "kowari", linked: "VAULT-1", linkedAt: "#issuecomment-4001", namesVault: true},
	{number: 907121, word: "tuatara", linked: "VAULT-1", linkedAt: "#pullrequestreview-4002", namesVault: true},
	{number: 907122, word: "zebu", linked: "VAULT-1", linkedAt: "/", namesVault: true},
	{number: 907123, word: "plum_loaf", head: "HUB-1", linked: "VAULT-1", linkedAt: "0/files"},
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

func outsiderAgent(t *testing.T, broker *ciphertokentest.StubBroker, person string, projects ...string) func(target string) *http.Request {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Projects = person, projects
	token := "a-token-of-an-agent-of-" + person
	broker.Says(token, answer)
	return func(target string) *http.Request {
		t.Helper()
		return caller.Presenting(t, http.MethodGet, target, token, nil)
	}
}

func outsiderQueueRead(at time.Time, sha string, numbers ...int) mergebot.QueueRead {
	read := shadowQueueRead(at, sha, numbers...)
	for i, number := range numbers {
		read.Groups[0].Entries[i].Head = outsiderPullHead(number)
	}
	return read
}

func outsiderOutcome(number int, at time.Time, run int64, test string) mergebot.Outcome {
	outcome := shadowOutcome(number, mergebot.OutcomeLeftOwnFailure, at, run, test)
	outcome.Head = outsiderPullHead(number)
	return outcome
}

func mergeBotOutsiderHandler(t *testing.T, broker *ciphertokentest.StubBroker) (http.Handler, func(visibility string)) {
	t.Helper()
	members := []mergebot.Member{
		{Number: vaultRankedPull, Head: outsiderPullHead(vaultRankedPull), Rank: outsiderRank("VAULT-1")},
		{Number: hubRankedPull, Head: outsiderPullHead(hubRankedPull), Rank: outsiderRank("HUB-1")},
	}
	records := &shadowRecords{
		groups: []mergebot.Group{{
			Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base1", Size: 4, Mode: mergebot.ModePrint, Members: members,
		}},
		reads: []mergebot.QueueRead{
			outsiderQueueRead(shadowAt(0, 59), "g1", vaultRankedPull, hubRankedPull),
			outsiderQueueRead(shadowAt(12, 59), "g6", hubRankedPull),
		},
		outcomes: []mergebot.Outcome{
			outsiderOutcome(vaultRankedPull, shadowAt(1, 30), 101, "//vault:narwhal_test"),
			outsiderOutcome(hubRankedPull, shadowAt(13, 30), 106, "//hub:plum_test"),
		},
		causes: []mergebot.RunCause{
			{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(1, 30), Verdict: "leaves", Named: []int{vaultRankedPull}, Tests: []string{"//vault:narwhal_test"}},
			{Repo: shadowRepo, Run: 106, Attempt: 1, GroupSHA: "g6", At: shadowAt(13, 30), Verdict: "leaves", Named: []int{hubRankedPull}, Tests: []string{"//hub:plum_test"}},
		},
		bases: map[string]string{"g1": "base1", "g6": "base1"},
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
		{id: 106, sha: "g6", branch: queueBranch, created: shadowAt(13, 0), conclusion: "failure"},
	}, []shadowRun{
		{id: 201, sha: "s1", branch: outsiderStagingBranch, created: shadowAt(10, 0), conclusion: "success"},
		{id: 202, sha: "s2", branch: "automation/merge-bot/VAULT-1-fix", created: shadowAt(10, 30), conclusion: "success"},
	}, func(options *testserver.TestServerOptions) {
		options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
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
		{number: hubConflictPull, head: "HUB-1", title: "feat: plum conflict"},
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
				pull.linked, fmt.Sprintf("https://github.com/%s/pull/%d%s", shadowRepo, pull.number, pull.linkedAt))
		}
	}

	mixed := stagingDayRow(t, database, shadowRepo, shadowAt(4, 0), tested)
	visible := stagingDayRow(t, database, shadowRepo, shadowAt(5, 0), tested[1:2])
	titled := stagingDayRow(t, database, shadowRepo, shadowAt(6, 0), []mergebot.Member{members[1],
		{Number: vaultTitlePull, Head: outsiderPullHead(vaultTitlePull), Rank: outsiderRank("HUB-1")}})
	unnamed := stagingDayRow(t, database, shadowRepo, shadowAt(7, 0), []mergebot.Member{members[1], {}})
	conflicting := stagingDayRow(t, database, shadowRepo, shadowAt(8, 0), []mergebot.Member{
		{Number: hubConflictPull, Head: outsiderPullHead(hubConflictPull), Rank: outsiderRank("HUB-1")}})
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
		{titled, hubConflictPull, mergebot.LeftConflict, "docs/plum_conflict.md"},
		{unnamed, hubRankedPull, mergebot.LeftFailedAlone, "//shared:kudu_test"},
		{visible, hubRankedPull, mergebot.LeftCancelledThrice, "the plum_cancelled job"},
		{visible, hubConflictPull, mergebot.LeftOwnFailure, "//shared:plum_own_test"},
		{conflicting, hubConflictPull, mergebot.LeftFailedAlone, "//shared:plum_alone_test"},
		{visible, hubLeftPull, mergebot.LeftNotReady, "#907101 waits: VAULT-1 holds the jerboa check"},
	} {
		apitest.SeedExec(t, database, "a departure of the whole batch", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
			values ($1, $2, $3, $4, '', $5, 41, $6)`, shadowRepo, left.staging, left.number, outsiderPullHead(left.number), left.reason, left.test)
	}
	for staging, word := range map[uuid.UUID]string{mixed: "numbat", visible: "plum_retry", titled: "zorilla", unnamed: "dugong"} {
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
// VAULT's and one of HUB's, and leaves out fifteen more that VAULT hides: one source is enough, be it
// the stored head's issue, the delivery's, the rank's own one, an issue's link to it, to its files, to
// a comment or to a review of it, or a key in the title or the branch of the stored head or of the
// delivery. It also leaves out three of HUB's, one of which ranks by an issue of VAULT's and stays
// visible all the same, as does one whose number begins the number that VAULT's issue links, and one
// that names no issue. The
// staging and the shadow report hold them all, the journal five, the tested trees three. Once VAULT
// is private, bob, whom its list does not name, finds on none of the five pages VAULT's key, a title,
// or a check or test of a hidden pull request, nor the words of a refusal of a merge that holds one,
// be it the last of its layers and hidden by its rank alone: a fixed sentence says that there was
// one, also where the refusal has no kind. What belongs to a whole batch goes when one of its pull
// requests is hidden, by its title alone too, or has no number. A branch that somebody pushed by hand
// under the merge bot's prefix is not named. A visible pull request's departure keeps its words where
// they speak of it, of the files it conflicts on or of the layer below it, and where a batch without
// a hidden one left together; the merge window's line on one that was not ready goes from every
// batch. The shadow report names bob no test at all, a visible pull request's included. An agent of
// alice's whose token names HUB alone is answered bob's bytes, though the list names alice. Alice is
// answered the bytes of before, and so is bob while VAULT is public. The tested trees hold no name:
// that page is a guard.
func TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	handler, makeVault := mergeBotOutsiderHandler(t, broker)
	alice, bob, agent := outsiderPerson(t, "alice"), outsiderPerson(t, "bob"), outsiderAgent(t, broker, "alice", "HUB")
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
		"narwhal", "dugong", "numbat", "zorilla", "meerkat", "must pass first", "kudu", "coati", "caracal", "olingo", "jerboa", "tarsier"}, leftWords(true)...)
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
			`"target":"//shared:dugong_test"`, `"retried":["//shared:dugong_test"]`, "the dugong job",
			"the coati job", "caracal", "kudu", "olingo", "jerboa", "below the plum layer", "docs/plum_conflict.md", "the plum_cancelled job", "//shared:plum_alone_test", "//shared:plum_own_test"}, slices.Concat(leftWords(true), leftWords(false))...),
		"shadow":      append([]string{"VAULT-1", `"test":"//vault:narwhal_test"`, `"tests":["//vault:narwhal_test"]`, `"test":"//hub:plum_test"`, `"tests":["//hub:plum_test"]`, "automation/merge-bot/VAULT-1-fix", "bot_ran_ci"}, slices.Concat(leftWords(true), leftWords(false))...),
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
	namedTest := regexp.MustCompile(`("tests?":)("[^"]+"|\["[^\]]+\])`)
	if named := namedTest.FindAllString(outside["shadow"], -1); len(named) > 0 {
		t.Errorf("shadow names bob the tests %s", named)
	}
	if got := strings.Count(outside["journal"], outsiderRefusal); got != 3 {
		t.Errorf("the journal tells bob of %d refusals whose words he may not see, want 3: %s", got, outside["journal"])
	}
	t.Run("the names of what is visible and the numbers, reasons and states of what is hidden stay", func(t *testing.T) {
		kept := []string{"plum", "//shared:plum_own_test", "the lychee check", `"test":"//left:lychee_test"`, `"refused_kind":"github_refused"`, `"reason":"check_not_passed"`, `"reason":"own_failure"`,
			`"kind":"left_own_failure"`, `"verdict":"leaves"`, outsiderStagingBranch, `"id":202`, fmt.Sprintf(`"number":%d`, vaultRankedPull)}
		for _, pull := range outsiderLeftPulls {
			kept = append(kept, fmt.Sprintf(`"number":%d`, pull.number))
		}
		for _, word := range kept {
			if !slices.ContainsFunc(routes, func(route string) bool { return strings.Contains(before[route], word) }) {
				t.Errorf("no page held %q before VAULT is private", word)
			}
		}
		stays := maps.Clone(before)
		stays["shadow"] = namedTest.ReplaceAllString(stays["shadow"], "$1")
		for route, body := range outside {
			for _, word := range kept {
				if got, want := strings.Count(body, word), strings.Count(stays[route], word); got != want {
					t.Errorf("%s shows bob %q %d times, want %d as before: %s", route, word, got, want, body)
				}
			}
		}
	})

	makeVault("public")
	requireSameAnswers(t, "bob once VAULT is public again", read(bob), before)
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
