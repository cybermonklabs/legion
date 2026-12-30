// Package githubanswers holds the inventory of the places where the module's GitHub components
// send a request or read an answer, and checks that each GitHub answer among them goes through the
// shared refusal rule (TestEveryGitHubAnswerGoesThroughTheSharedRule).
package githubanswers

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ruleDir is the directory, under the module root, of the shared refusal rule's package
// (githubrate).
const ruleDir = "githubrate"

// refusalStatuses are the statuses the shared rule reads as a refusal (githubrate's
// isRuleRefusalStatus, rulePredicate), each as an integer literal and as net/http's constant. An
// observing item that compares a status with one of them, or has a case of one, decides by a
// predicate of its own.
var refusalStatuses = []struct{ literal, constant string }{
	{"401", "StatusUnauthorized"},
	{"403", "StatusForbidden"},
	{"422", "StatusUnprocessableEntity"},
	{"429", "StatusTooManyRequests"},
}

// rulePredicate is the shared rule's one status predicate, in ruleDir: the statuses it names are
// refusalStatuses.
const rulePredicate = "isRuleRefusalStatus"

// ruleEntries are the shared rule's entry points that another package calls through its import of
// githubrate: ReadAnswer and ReadTextAnswer for a body that streams, LogRefusal for a body
// already read, ReadBody for a body already read whole, where that function exists, and HoldOf,
// the shared hold rule, which reads the answer by ReadBody and nothing else.
var ruleEntries = []string{"ReadAnswer", "ReadTextAnswer", "LogRefusal", "LogHTTPAnswer", "ReadBody", "HoldOf"}

// observerMethod is Dispatch's observer ((*githubrate.QuotaObserver).ObserveResponse), an entry
// point wherever a method of that name is called.
const observerMethod = "ObserveResponse"

// ruleInternals are the entry points inside githubrate itself: the rule's own readers (readRefusal,
// readRuleAnswer), which the counter's observer (observeCounterRefusal) calls, and the exported
// entry points called by their bare names.
var ruleInternals = []string{"readRefusal", "readRuleAnswer", "ReadAnswer", "ReadTextAnswer", "LogRefusal", "LogHTTPAnswer", "ReadBody", observerMethod}

// The dispositions a row gives an item.
const (
	observes          = "observes"
	wrapsPre          = "wraps "
	notGitHub         = "not GitHub: "
	countingRT        = "githubrate/githubrate.go: countingTransport.RoundTrip"
	boundRT           = "internal/cipher/proxy/bound.go: boundStatusTransport.RoundTrip"
	ownerCall         = "internal/cipher/proxy/github_owner.go: RoundTrip call in Server.askRepositoryOwner"
	mergeBotTransport = "cmd/merge-bot-check/github_request.go: githubAnswerTransport.RoundTrip"
)

// row is the disposition of one item of the inventory: its key, how many of it the key names (1
// where count is 0), and is: observes, wraps <key> or not GitHub: <reason>.
type row struct {
	key   string
	count int
	is    string
}

// gitHubAnswerPaths is the inventory: each item the discovery finds (TestEveryGitHubAnswerGoesThroughTheSharedRule),
// with its disposition.
var gitHubAnswerPaths = []row{
	// Dispatch's ci-backfill builds its githubapp client on this client, and githubapp.New, given the
	// process's rate counter, puts the counter's transport above its transport (buildREST).
	{key: "cmd/dispatch/ci_backfill.go: http.Client literal in runCIBackfill", is: wrapsPre + countingRT},
	{key: "cmd/dispatch/ci_backfill_pace.go: backfillWire.RoundTrip", is: wrapsPre + countingRT},
	{key: mergeBotTransport, is: observes},
	{key: "cmd/merge-bot-check/github_stack.go: writeRecorder.RoundTrip", is: wrapsPre + mergeBotTransport},
	{key: "cmd/merge-bot-check/main.go: http.Client literal in run", is: wrapsPre + mergeBotTransport},
	{key: "cmd/merge-bot-check/scratch_repository.go: http.Client literal in apiClient.refuseWriteRedirects", is: wrapsPre + mergeBotTransport},
	// The counter: each answer it counts is observed by the rule (Counter.count,
	// QuotaObserver.observeCounterRefusal).
	{key: countingRT, is: observes},
	// The counter's receipt transport, beneath countingTransport: it notes the moment the answer
	// arrived, and countingTransport hands the answer to the rule.
	{key: "githubrate/githubrate.go: receiptTransport.RoundTrip", is: wrapsPre + countingRT},
	{key: "internal/cipher/proxy/azure.go: RoundTrip call in Server.exchangeAt", is: notGitHub + "the Azure token exchange, sent to Microsoft's token endpoint"},
	// The Airlock's carried and cut calls: the one place each of their answers is read.
	{key: boundRT, is: observes},
	// Each layer serveBound puts above or beneath boundStatusTransport: every answer it handles
	// passes boundStatusTransport.
	{key: "internal/cipher/proxy/dpop.go: mintedTransport.RoundTrip", is: wrapsPre + boundRT},
	{key: "internal/cipher/proxy/github_calls.go: githubCallTransport.RoundTrip", is: wrapsPre + boundRT},
	{key: "internal/cipher/proxy/github_conditional.go: githubConditionalTransport.RoundTrip", is: wrapsPre + boundRT},
	{key: "internal/cipher/proxy/github_events.go: eventSubscriptionTransport.RoundTrip", is: wrapsPre + boundRT},
	// The Airlock's repository-owner lookup, GET /repositories/{id}: the one place its answer is read.
	{key: ownerCall, is: observes},
	{key: "internal/cipher/proxy/intermediate.go: http.Client literal in Pool.create", is: notGitHub + "the CA pool that issues the proxy's intermediate certificate"},
	{key: "internal/cipher/proxy/slack.go: RoundTrip call in Server.slackChannelLookup", is: notGitHub + "Slack's conversations.info, asked whether a post's channel is a channel"},
	{key: "internal/cipher/secrets/githubapp_operation.go: http.Client literal in GitHubApp.withoutRedirects", is: wrapsPre + "internal/cipher/appops: Executor.Do"},
	{key: "internal/cipher/secrets/kubernetes.go: http.Client literal in KubernetesAPI.connect", is: notGitHub + "the Kubernetes API"},
	{key: "internal/cipher/secrets/mintcall.go: http.Client literal in var ownClient", is: wrapsPre + "internal/cipher/secrets: GitHubApp.gitHubCall"},
	// Dispatch's API test support (apitest): a test's own transports and clients, which carry no
	// answer of GitHub's.
	{key: "internal/dispatch/api/apitest/forward_merges.go: RoundTripFunc.RoundTrip", is: notGitHub + "a test's function as a transport, built with the testhooks tag alone, which answers itself or sends the request on to the test's own server"},
	{key: "internal/dispatch/api/apitest/keyed_detached.go: http.Client literal in KeyedPostContext", is: notGitHub + "a keyed POST to the test's own Dispatch server (httptest)"},
	{key: "internal/dispatch/api/apitest/session_program.go: http.Client literal in var unsubscribeClient", is: notGitHub + "the test's own session listener and Dispatch server"},
	{key: "internal/dispatch/api/apitest/workflow_joined_merger.go: JoinedContentGitTransport.RoundTrip", is: notGitHub + "a test fixture of GitHub's git API on a loopback host, answered from a local repository or passed to that loopback host; it refuses any other host"},
	// Beneath githubapp's counted transport (buildREST): every answer it handles passes the counter.
	{key: "internal/dispatch/accesslog/accesslog.go: gitHubTransport.RoundTrip", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/artifact.go: RoundTrip call in Client.ArtifactZip", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/artifact.go: RoundTrip call in Client.fromStorage", is: notGitHub + "the storage location GitHub's redirect names for an artifact, sent uncounted (githubrate.WithoutCounting)"},
	{key: "internal/dispatch/githubapp/client.go: http.Client literal in Client.configureREST", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/client.go: userAgentTransport.RoundTrip", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/conditional.go: RoundTrip call in Client.conditionalRoundTrip", count: 2, is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/request_counter.go: requestObserverTransport.RoundTrip", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/rest.go: restTransport.RoundTrip", is: wrapsPre + countingRT},
	{key: "internal/dispatch/githubapp/rest.go: RoundTrip call in Client.buildREST", count: 3, is: wrapsPre + countingRT},
	{key: "internal/dispatch/routes/rum.go: http.Client literal in var rumClient", is: notGitHub + "Datadog's RUM intake"},
}

// gitHubObservers are the functions, by package directory and name, that read the answers of a
// client listed above and hand each to the rule, each with why: a row that wraps a client names
// one of them.
var gitHubObservers = map[string]string{
	// The broker's mints: watchedMintCall hands each answer it did not want to the refused
	// callback, which gitHubCall gives githubrate.LogRefusal.
	"internal/cipher/secrets: GitHubApp.gitHubCall": "the broker's mint calls to GitHub, through watchedMintCall's refused callback into githubrate.LogRefusal",
	// App operations: Executor.Do relays each answer GitHubApp.AppOperation gives and writes it by
	// githubrate.LogRefusal; AppOperation writes the 401 it replaces itself.
	"internal/cipher/appops: Executor.Do": "the App operations the broker relays, each answer written by githubrate.LogRefusal",
}

// TestEveryGitHubAnswerGoesThroughTheSharedRule is the inventory of the places the module's GitHub
// components send a request or read an answer, and it checks that each GitHub answer among them is
// classified by the one shared refusal rule (githubrate) at arrival, in one place per transport,
// and that no such place keeps a status predicate of its own.
//
// It reads the syntax of every non-test .go file of the module from the runfiles (go/parser, no
// type loading), leaving out testdata, vendor, node_modules, directories whose name starts with .
// or _, and each directory that holds a go.mod of its own (another module; a file of another
// module that the runfiles carry without its go.mod is read like the module's own, which can only
// widen the inventory).
//
// Discovery rule. A package (one directory's non-test files) addresses GitHub when it is the shared
// rule's own package (githubrate), or when one of its non-test files imports githubrate: each
// component whose GitHub answers the refusal census counts imports it, and a component cannot hand
// an answer to the rule without importing it. In those packages, and nowhere else, the discovery
// finds, with no list of files: (i) each method RoundTrip(*http.Request) (*http.Response, error),
// keyed "<file>: <Type>.RoundTrip"; (ii) each http.Client composite literal, keyed "<file>:
// http.Client literal in <function>" (or "var <name>" at package level); (iii) each call of a
// method named RoundTrip outside a method of (i), keyed "<file>: RoundTrip call in <function>". A
// GitHub client in a package that imports nothing of githubrate is outside the inventory, as it is
// outside the census.
//
// Each item has a row in gitHubAnswerPaths: observes (its body reaches an entry point of the rule:
// githubrate.ReadAnswer, ReadTextAnswer, LogRefusal, ReadBody or HoldOf, a method named ObserveResponse,
// or, inside githubrate, the rule's own readers; through the functions of its package it calls,
// matched by name, a match that can only make an item look observing; a call of RoundTrip, the
// transport beneath, is not followed), wraps <item> (it hands the answers it handles on to, or
// takes them from, a listed item that observes, or a function of gitHubObservers), or not GitHub:
// <reason>. It fails when an item has no row, when a row names an item the discovery no longer
// finds or a count it does not find, when an observing item reaches no entry point, and when an
// observing item breaks the rule in its own body: it calls isRefusalStatus, compares a status with
// 401, 403, 422 or 429 (or http.StatusUnauthorized, http.StatusForbidden,
// http.StatusUnprocessableEntity, http.StatusTooManyRequests) or has a case of one, or copies the
// rule's reading piecemeal, calling Class() or NonRate() on it rather than handing the whole reading
// and the moment its answer arrived to its line.
//
// Its controls: the statuses it holds an item to are those the rule's own predicate
// (isRuleRefusalStatus) names; the discovery finds the known items (boundStatusTransport,
// countingTransport and the owner lookup's RoundTrip call) in a walk of at least 1000 files; and,
// in a fixture module, it finds each kind of item, leaves out a package that does not import the
// rule, and refuses each break of the rule, a comparison with 422 among them, while it passes the
// item that keeps it. The named reverts: githubanswers-check-ignores-isrefusalstatus (the check
// reads no call of isRefusalStatus, which the fixture's control catches),
// proxy-owner-lookup-copies-the-class-alone, githubrate-counting-transport-403-429-only and
// githubrate-rule-drops-the-422-branch (the predicate names no 422, which the first control
// catches).
func TestEveryGitHubAnswerGoesThroughTheSharedRule(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	m, err := loadModule(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.read < 1000 {
		t.Fatalf("UNKNOWN: the walk of %s read %d Go files, and the module has thousands: the inventory saw too little to say anything", root, m.read)
	}
	found := m.discover()
	table := tableOf(t, gitHubAnswerPaths)
	t.Run("control: the statuses are those the rule's predicate names", func(t *testing.T) {
		var named []string
		for _, fn := range m.packages[ruleDir].funcs[rulePredicate] {
			ast.Inspect(fn.body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if fn.file.http != "" && isIdent(n.X, fn.file.http) && strings.HasPrefix(n.Sel.Name, "Status") {
						named = append(named, n.Sel.Name)
					}
				case *ast.BasicLit:
					if n.Kind == token.INT {
						named = append(named, n.Value)
					}
				}
				return true
			})
		}
		var want []string
		for _, status := range refusalStatuses {
			want = append(want, status.constant)
		}
		slices.Sort(named)
		switch {
		case len(named) == 0:
			t.Errorf("UNKNOWN: the walk finds no status in %s's %s; the inventory cannot say which statuses the rule reads", ruleDir, rulePredicate)
		case !slices.Equal(named, slices.Sorted(slices.Values(want))):
			t.Errorf("the rule's predicate %s names the statuses %q; the inventory holds each item to %q", rulePredicate, named, want)
		}
	})
	t.Run("control: the discovery finds the known answer paths", func(t *testing.T) {
		if !m.packages[ruleDir].addresses {
			t.Errorf("the discovery takes the rule's own package, %s, to address no GitHub", ruleDir)
		}
		for _, key := range []string{boundRT, countingRT, ownerCall} {
			if found[key] == nil {
				t.Errorf("the discovery does not find %s (it found %d items in %d files)", key, len(found), m.read)
			}
		}
	})
	t.Run("control: the checks refuse each break of the rule in a fixture module", func(t *testing.T) {
		checkFixture(t)
	})
	for _, key := range slices.Sorted(maps.Keys(unionKeys(found, table))) {
		t.Run(key, func(t *testing.T) {
			listed, inTable := table[key]
			for _, problem := range m.problems(key, found[key], listed, inTable, found, table, gitHubObservers) {
				t.Error(problem)
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(gitHubObservers)) {
		t.Run("observer "+name, func(t *testing.T) {
			if problem := m.observerProblem(name); problem != "" {
				t.Error(problem)
			}
		})
	}
}

// rateStatuses are the statuses of a rate refusal, 403 and 429, each as an integer literal and as
// net/http's constant. A predicate on them outside the shared rule, such as one that takes a 403 or a
// 429 with no request remaining for a refusal and nothing else, is a second rule.
var rateStatuses = []struct{ literal, constant string }{
	{"403", "StatusForbidden"},
	{"429", "StatusTooManyRequests"},
}

// allowedStatus is the row of one site of the status scan (statusSites): its key, how many
// comparisons or cases it holds (1 where count is 0), and the reason it decides no rate refusal.
type allowedStatus struct {
	key    string
	count  int
	reason string
}

// rateStatusSites are the sites of the packages of the inventory, outside the rule's own, that
// compare a status with 403 or 429 or have a case of one, each with the reason it decides no rate
// refusal of its own.
var rateStatusSites = []allowedStatus{
	{key: "cmd/merge-bot-check/github_request.go: goalBudget.refused", count: 2, reason: "admits the goal command's existing retries; the transport alone records the answer's disposition"},
	{key: "cmd/merge-bot-check/github_stack_record.go: judgedStatus", count: 2, reason: "a merge call's answer of no status, 401, 403, 404, 429 or 5xx judges no stack; the check holds and counts nothing by it"},
	{key: "cmd/merge-bot-check/verdict_time_rate.go: verdictReadBudget.retry", count: 3, reason: "admits the verdict command's existing retries; the transport alone records the answer's disposition"},
	{key: "internal/cipher/proxy/bound.go: Server.carryRead", reason: "the 403 the Airlock's own grantRefusal answers for a grant it refused, no GitHub answer"},
	{key: "internal/cipher/secrets/mintcall.go: rateLimited", count: 3, reason: "a GitHub answer the rule reads (githubrate.ReadBody) counts rate_limited by the rule's class, an unclassified one for a 429 alone, since a 429 is always a refusal, and only where the mint's own reading (named) names a rate limit too; its other 429s are the Kubernetes API's and that reading's"},
	{key: "internal/cipher/secrets/slacklogin.go: SlackLogin.exchange", count: 2, reason: "Slack's 429 to a token refresh, no GitHub answer"},
	{key: "internal/dispatch/api/apitest/architecture_source.go: FakeGitHubApp.Handler", reason: "the tests' fake GitHub App, which writes the status a test sets, a Retry-After beside a 429; it answers, and reads no answer"},
	{key: "internal/dispatch/api/apitest/caller_share.go: ServeAndReadDBms", reason: "a test's check that Dispatch's own handler answered no 429, no GitHub answer"},
	{key: "internal/dispatch/api/apitest/contract.go: ContractRig.ApproveMachineLogin", reason: "a test's check of Dispatch's own 403 CODE_MISMATCH, no GitHub answer"},
	{key: "internal/dispatch/api/apitest/read_only_token.go: NotTheGatesRefusal", reason: "a test's check of Dispatch's own 403 gate refusal, no GitHub answer"},
	{key: "internal/dispatch/api/apitest/role_route_reply.go: ReplyRefused", reason: "a test's check of Dispatch's own 403 REPLY_FORBIDDEN, no GitHub answer"},
	{key: "internal/dispatch/api/apitest/session_person.go: RequireSessionOfAnotherPersonRefused", reason: "a test's check of Dispatch's own 403 ACTOR_SESSION_MISMATCH, no GitHub answer"},
	{key: "internal/dispatch/api/core/going_plan_caller.go: Server.ServeGoingWrite", reason: "Dispatch's own 429 EDIT_QUEUE_FULL to a going write, whose Retry-After paces the agent's next write, no GitHub answer"},
	{key: "internal/dispatch/api/request_keys.go: storedAnswer", reason: "Dispatch's own 403 answer, kept for the replay of its idempotency key, no GitHub answer"},
	{key: "internal/dispatch/api/settings_delivery.go: server.putDeliverySettings", reason: "a 403 that githubapp.AsRateLimit, the case before it, did not take for a rate limit: the App cannot read the workflows"},
	{key: "internal/dispatch/cireconcile/heads.go: Reconciler.readRerunJobs", reason: "an Actions page's 403 that githubapp's read did not take for a rate limit (that is a RateLimitError, not an ActionsPageStatusError) ends the retries"},
	{key: "internal/dispatch/delivery/github_runs.go: classifyActionsRead", reason: "a 403 that githubapp.AsRateLimit, read before it, did not take for a rate limit is the run's refusal"},
	{key: "internal/dispatch/githubapp/cancel_client.go: CancelClient.refused", reason: "drops a token of a 401 or of a 403 that is no rate limit, as its caller's reading by the rule (limited) says"},
	{key: "internal/dispatch/githubapp/client.go: Client.send", reason: "notes a query's failure for a 401 or an outage status but 429, which the rule reads after it (graphQLRateLimitAt)"},
	{key: "internal/dispatch/githubapp/commits.go: checkRepositoryResponseAt", reason: "after rateRefusalAt read the answer by the rule: a rate limit behind a 403 is returned without the target"},
	{key: "internal/dispatch/githubapp/commits.go: checkRepositoryStatus", reason: "a 403 or a 404 that its callers' rate check (rateRefusalAt) did not take for a rate limit makes the repository unreadable"},
	{key: "internal/dispatch/githubapp/deliveries.go: classifyLimitAt", count: 2, reason: "reads the decoded text for the existing REST hold on a refused response, independently of census classification"},
	{key: "internal/dispatch/githubapp/deliveries.go: cutOffGraphQLRateLimitAt", count: 2, reason: "keeps the existing GraphQL pacing decision on cut-off 403 and 429 bodies; only the shared rule emits a census disposition"},
	{key: "internal/dispatch/githubapp/file_at.go: Client.FileAtRefs", reason: "a 401, 403 or 404 that graphQLAs did not return as a rate limit makes the repository unreadable"},
	{key: "internal/dispatch/githubapp/repository_authority.go: Client.RepositoryAuthorityREST", reason: "a 401, 403 or 404 that readREST did not return as a rate limit makes the repository unreadable"},
	{key: "internal/dispatch/mergebot/mergebotgithub/land_writes.go: grantCall.mergeFailure", reason: "a 4xx merge answer that githubapp.AsRateLimit did not take for a rate limit is the merge's refusal, but a 429 or a 407, which stay a failure"},
	{key: "internal/dispatch/mergewindow/evaluator.go: Evaluator.post", reason: "a check run's 403 of \"Invalid app_id\", after the case of a rate limit (isLimited) before it"},
}

// TestNoGitHubPackageKeepsARateStatusPredicate checks that no package of the inventory (each that
// addresses GitHub, by the discovery rule of TestEveryGitHubAnswerGoesThroughTheSharedRule) but the
// rule's own tells a rate refusal by a status predicate of its own. Only the shared rule
// (githubrate) does: a 429 is always a refusal, and a 403 is one unless its top-level message is one
// of GitHub's non-rate messages and its body holds no rate evidence. The scan (statusSites) reads
// every function and variable at package level of those packages' non-test files, and each
// comparison of a status with 403 or 429 (or http.StatusForbidden, http.StatusTooManyRequests), and
// each case of one, fails unless rateStatusSites lists its function with its count and the reason
// it decides no rate refusal. A row whose function holds none fails too.
//
// Its controls: the walk reads at least 1000 files, every row names a site the scan finds, and, in
// the fixture module, the scan finds the sites of a package that imports the rule and none of the
// rule's own package or of a package that does not import it, and the check fails the site with
// no row and the row of a gone site while it passes the site its row allows.
func TestNoGitHubPackageKeepsARateStatusPredicate(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	m, err := loadModule(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.read < 1000 {
		t.Fatalf("UNKNOWN: the walk of %s read %d Go files, and the module has thousands: the scan saw too little to say anything", root, m.read)
	}
	found := m.statusSites()
	allowed := allowedOf(t, rateStatusSites)
	t.Run("control: the status check refuses a site with no row in a fixture module", func(t *testing.T) {
		checkStatusFixture(t)
	})
	keys := map[string]bool{}
	for key := range found {
		keys[key] = true
	}
	for key := range allowed {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		t.Run(key, func(t *testing.T) {
			row, inTable := allowed[key]
			for _, problem := range statusProblems(key, found[key], row, inTable) {
				t.Error(problem)
			}
		})
	}
}

// moduleRoot is the directory of the module's go.mod, above this package's: the module directory
// under go test, the runfiles' copy of it, which //packages/envoy:go_tree fills, under Bazel.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

func tableOf(t *testing.T, rows []row) map[string]row {
	t.Helper()
	table := map[string]row{}
	for _, r := range rows {
		if _, twice := table[r.key]; twice {
			t.Fatalf("the inventory lists %s twice", r.key)
		}
		if r.count == 0 {
			r.count = 1
		}
		table[r.key] = r
	}
	return table
}

func unionKeys(found map[string]*answerPath, table map[string]row) map[string]bool {
	keys := map[string]bool{}
	for key := range found {
		keys[key] = true
	}
	for key := range table {
		keys[key] = true
	}
	return keys
}

// goFile is one parsed non-test file: its path under the module root, slash-separated, and the
// names it imports net/http and githubrate under ("" for none, or for a blank or dot import).
type goFile struct {
	path   string
	syntax *ast.File
	http   string
	rule   string
	// imported is every name the file imports a package under, so a call through one of them is
	// a call into another package.
	imported map[string]bool
}

// goPackage is one directory's non-test files, whether the package addresses GitHub, and each of
// its function and method bodies, by name alone (a method's without its receiver), and by
// qualified name (Type.Method).
type goPackage struct {
	dir       string
	files     []*goFile
	addresses bool
	funcs     map[string][]funcBody
	qualified map[string]funcBody
}

type funcBody struct {
	file *goFile
	body *ast.BlockStmt
}

type module struct {
	path     string
	fset     *token.FileSet
	packages map[string]*goPackage
	read     int
}

// answerPath is one item the discovery finds: how many places its key names, where each is, and
// the body its disposition is checked in (the method's own, or the enclosing function's), nil for
// a literal at package level.
type answerPath struct {
	count int
	at    []string
	pkg   *goPackage
	file  *goFile
	body  *ast.BlockStmt
}

func loadModule(root string) (*module, error) {
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	m := &module{fset: token.NewFileSet(), packages: map[string]*goPackage{}}
	for line := range strings.Lines(string(mod)) {
		if written, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			m.path = strings.Trim(strings.TrimSpace(written), `"`)
			break
		}
	}
	if m.path == "" {
		return nil, fmt.Errorf("%s names no module", filepath.Join(root, "go.mod"))
	}
	ruleImport := m.path + "/" + ruleDir
	err = filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if at == root {
				return nil
			}
			if name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(at, "go.mod")); statErr == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		syntax, err := parser.ParseFile(m.fset, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		f := &goFile{path: filepath.ToSlash(rel), syntax: syntax, http: importName(syntax, "net/http"), rule: importName(syntax, ruleImport), imported: map[string]bool{}}
		importsRule := false
		for _, spec := range syntax.Imports {
			written, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			importsRule = importsRule || written == ruleImport
			if spec.Name != nil {
				f.imported[spec.Name.Name] = true
			} else {
				f.imported[path.Base(written)] = true
			}
		}
		dir := path.Dir(f.path)
		p := m.packages[dir]
		if p == nil {
			p = &goPackage{dir: dir, funcs: map[string][]funcBody{}, qualified: map[string]funcBody{}}
			m.packages[dir] = p
		}
		p.files = append(p.files, f)
		p.addresses = p.addresses || dir == ruleDir || importsRule
		for _, decl := range syntax.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				body := funcBody{file: f, body: fn.Body}
				p.funcs[fn.Name.Name] = append(p.funcs[fn.Name.Name], body)
				p.qualified[funcName(fn)] = body
			}
		}
		m.read++
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	return m, nil
}

// importName is the name syntax imports importPath under, "" where it does not import it or
// imports it blank or into its own scope.
func importName(syntax *ast.File, importPath string) string {
	for _, spec := range syntax.Imports {
		if written, err := strconv.Unquote(spec.Path.Value); err != nil || written != importPath {
			continue
		}
		if spec.Name == nil {
			return path.Base(importPath)
		}
		if spec.Name.Name == "_" || spec.Name.Name == "." {
			return ""
		}
		return spec.Name.Name
	}
	return ""
}

// funcName is a function's name, or a method's as Type.Method.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch r := receiver.(type) {
		case *ast.StarExpr:
			receiver = r.X
		case *ast.ParenExpr:
			receiver = r.X
		case *ast.IndexExpr:
			receiver = r.X
		case *ast.IndexListExpr:
			receiver = r.X
		case *ast.Ident:
			return r.Name + "." + fn.Name.Name
		default:
			return fn.Name.Name
		}
	}
}

func (m *module) position(pos token.Pos) string {
	at := m.fset.Position(pos)
	return fmt.Sprintf("%s:%d", filepath.Base(at.Filename), at.Line)
}

// discover finds the items of every package that addresses GitHub, by key.
func (m *module) discover() map[string]*answerPath {
	found := map[string]*answerPath{}
	add := func(p *goPackage, f *goFile, key string, body *ast.BlockStmt, pos token.Pos) {
		item := found[key]
		if item == nil {
			item = &answerPath{pkg: p, file: f, body: body}
			found[key] = item
		}
		item.count++
		item.at = append(item.at, m.position(pos))
	}
	for _, p := range m.packages {
		if !p.addresses {
			continue
		}
		for _, f := range p.files {
			for _, decl := range f.syntax.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					name := funcName(d)
					method := d.Recv != nil && d.Name.Name == "RoundTrip" && roundTripSignature(d.Type, f.http)
					if method {
						add(p, f, f.path+": "+name, d.Body, d.Pos())
					}
					if d.Body != nil {
						literalsAndCalls(d.Body, f, name, !method, func(key string, pos token.Pos) { add(p, f, key, d.Body, pos) })
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if value, ok := spec.(*ast.ValueSpec); ok {
							var names []string
							for _, name := range value.Names {
								names = append(names, name.Name)
							}
							literalsAndCalls(value, f, "var "+strings.Join(names, ", "), true, func(key string, pos token.Pos) { add(p, f, key, nil, pos) })
						}
					}
				}
			}
		}
	}
	return found
}

// literalsAndCalls finds each http.Client composite literal in node, and, where calls, each call of
// a method named RoundTrip, in the function or variable named in.
func literalsAndCalls(node ast.Node, f *goFile, in string, calls bool, add func(key string, pos token.Pos)) {
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if selector, ok := n.Type.(*ast.SelectorExpr); ok && f.http != "" && selector.Sel.Name == "Client" && isIdent(selector.X, f.http) {
				add(f.path+": http.Client literal in "+in, n.Pos())
			}
		case *ast.CallExpr:
			if selector, ok := n.Fun.(*ast.SelectorExpr); ok && calls && selector.Sel.Name == "RoundTrip" {
				add(f.path+": RoundTrip call in "+in, n.Pos())
			}
		}
		return true
	})
}

// roundTripSignature is whether fn is func(*http.Request) (*http.Response, error), net/http
// imported as httpName.
func roundTripSignature(fn *ast.FuncType, httpName string) bool {
	if httpName == "" || fn.Params == nil || fn.Results == nil {
		return false
	}
	params, results := fieldTypes(fn.Params), fieldTypes(fn.Results)
	return len(params) == 1 && isHTTPPointer(params[0], httpName, "Request") &&
		len(results) == 2 && isHTTPPointer(results[0], httpName, "Response") && isIdent(results[1], "error")
}

func fieldTypes(fields *ast.FieldList) []ast.Expr {
	var types []ast.Expr
	for _, field := range fields.List {
		for range max(len(field.Names), 1) {
			types = append(types, field.Type)
		}
	}
	return types
}

func isHTTPPointer(e ast.Expr, httpName, name string) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	selector, ok := star.X.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == name && isIdent(selector.X, httpName)
}

func isIdent(e ast.Expr, name string) bool {
	ident, ok := e.(*ast.Ident)
	return ok && ident.Name == name
}

// problems is what is wrong with one key of the inventory: the item the discovery found under it
// (nil for none) and its row (listed, where inTable).
func (m *module) problems(key string, item *answerPath, listed row, inTable bool, found map[string]*answerPath, table map[string]row, observers map[string]string) []string {
	switch {
	case item == nil:
		return []string{fmt.Sprintf("the inventory lists %s, which the discovery no longer finds; remove its row", key)}
	case !inTable:
		return []string{fmt.Sprintf("%s (%s) is a GitHub answer path the inventory does not list: give it a row, observes, wraps <item> or not GitHub: <reason>", key, strings.Join(item.at, ", "))}
	}
	var problems []string
	if item.count != listed.count {
		problems = append(problems, fmt.Sprintf("the discovery finds %d of %s (%s); its row says %d", item.count, key, strings.Join(item.at, ", "), listed.count))
	}
	if target, wraps := strings.CutPrefix(listed.is, wrapsPre); wraps {
		if _, observer := observers[target]; !observer && (table[target].is != observes || found[target] == nil) {
			problems = append(problems, fmt.Sprintf("%s wraps %s, which is no listed item that observes and no function of gitHubObservers", key, target))
		}
		return problems
	}
	if reason, other := strings.CutPrefix(listed.is, notGitHub); other {
		if strings.TrimSpace(reason) == "" {
			problems = append(problems, fmt.Sprintf("%s is not GitHub, and its row gives no reason", key))
		}
		return problems
	}
	if listed.is != observes {
		return append(problems, fmt.Sprintf("%s has the disposition %q; want observes, wraps <item> or not GitHub: <reason>", key, listed.is))
	}
	if item.body == nil {
		return append(problems, fmt.Sprintf("%s (%s) observes, but is a literal at package level, with no body to hand the answer to the rule in", key, strings.Join(item.at, ", ")))
	}
	if _, reached := m.reaches(item.pkg, funcBody{file: item.file, body: item.body}); !reached {
		problems = append(problems, fmt.Sprintf("%s (%s) observes, but its body reaches no entry point of the shared rule (githubrate's %s, or a method %s)",
			key, strings.Join(item.at, ", "), strings.Join(ruleEntries, ", "), observerMethod))
	}
	for _, breach := range m.breaches(item) {
		problems = append(problems, fmt.Sprintf("%s (%s) observes, but %s", key, strings.Join(item.at, ", "), breach))
	}
	return problems
}

// observerProblem is what is wrong with one function of gitHubObservers: that it is not found, or
// that its body reaches no entry point of the rule.
func (m *module) observerProblem(name string) string {
	dir, function, ok := strings.Cut(name, ": ")
	if !ok {
		return fmt.Sprintf("the observer %q names no package directory and function as <dir>: <function>", name)
	}
	p := m.packages[dir]
	if p == nil {
		return fmt.Sprintf("the observer %s names the package %s, which the walk did not read", name, dir)
	}
	body, found := p.qualified[function]
	if !found {
		return fmt.Sprintf("the observer %s names %s, which %s does not declare", name, function, dir)
	}
	if _, reached := m.reaches(p, body); !reached {
		return fmt.Sprintf("the observer %s reaches no entry point of the shared rule", name)
	}
	return ""
}

// reaches is the first entry point of the rule start's body calls, itself or through the functions
// of its package it calls, matched by name, and whether there is one. A call of RoundTrip, the
// transport beneath, is not followed.
func (m *module) reaches(p *goPackage, start funcBody) (string, bool) {
	seen := map[*ast.BlockStmt]bool{}
	queue := []funcBody{start}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next.body] {
			continue
		}
		seen[next.body] = true
		entry := ""
		ast.Inspect(next.body, func(n ast.Node) bool {
			if entry != "" {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := entryPoint(call, next.file, p.dir == ruleDir); ok {
				entry = name
				return false
			}
			if name := samePackageCall(call, next.file); name != "" && name != "RoundTrip" {
				queue = append(queue, p.funcs[name]...)
			}
			return true
		})
		if entry != "" {
			return entry, true
		}
	}
	return "", false
}

// entryPoint is the entry point of the rule call is, if it is one: githubrate's ReadAnswer,
// ReadTextAnswer, LogRefusal, ReadBody or HoldOf through f's import of githubrate, a method
// ObserveResponse, or, inside githubrate (inRule), one of ruleInternals.
func entryPoint(call *ast.CallExpr, f *goFile, inRule bool) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if f.rule != "" && isIdent(fun.X, f.rule) && slices.Contains(ruleEntries, fun.Sel.Name) {
			return f.rule + "." + fun.Sel.Name, true
		}
		if fun.Sel.Name == observerMethod || inRule && slices.Contains(ruleInternals, fun.Sel.Name) {
			return fun.Sel.Name, true
		}
	case *ast.Ident:
		if inRule && slices.Contains(ruleInternals, fun.Name) {
			return fun.Name, true
		}
	}
	return "", false
}

// samePackageCall is the name call calls, where it may be a function or a method of f's own
// package: a bare name, or a method of a value; "" for a call through an imported package.
func samePackageCall(call *ast.CallExpr, f *goFile) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if ident, ok := fun.X.(*ast.Ident); ok && f.imported[ident.Name] {
			return ""
		}
		return fun.Sel.Name
	}
	return ""
}

// breaches is each way the body of an observing item decides by a rule of its own: a call of
// isRefusalStatus, a comparison with a refusal status or a case of one, or a piecemeal copy of
// the rule's reading (Class(), NonRate()).
func (m *module) breaches(item *answerPath) []string {
	var found []string
	ast.Inspect(item.body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			name := ""
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
				if (name == "Class" || name == "NonRate") && len(n.Args) == 0 {
					found = append(found, fmt.Sprintf("copies the rule's reading piecemeal: it calls %s() at %s, where it should hand the whole reading and the moment its answer arrived to its line", name, m.position(n.Pos())))
				}
			}
			if name == "isRefusalStatus" {
				found = append(found, fmt.Sprintf("calls isRefusalStatus at %s, a status predicate of its own", m.position(n.Pos())))
			}
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				for _, operand := range []ast.Expr{n.X, n.Y} {
					if status := refusalStatus(operand, item.file.http); status != "" {
						found = append(found, fmt.Sprintf("compares a status with %s at %s, a status predicate of its own", status, m.position(n.Pos())))
					}
				}
			}
		case *ast.CaseClause:
			for _, value := range n.List {
				if status := refusalStatus(value, item.file.http); status != "" {
					found = append(found, fmt.Sprintf("has a case of %s at %s, a status predicate of its own", status, m.position(value.Pos())))
				}
			}
		}
		return true
	})
	return found
}

// refusalStatus is e written as one of refusalStatuses, "" where it is none.
func refusalStatus(e ast.Expr, httpName string) string {
	return statusIn(e, httpName, refusalStatuses)
}

// statusIn is e written as one of statuses, as its integer literal or as net/http's constant
// (net/http imported as httpName), "" where it is none.
func statusIn(e ast.Expr, httpName string, statuses []struct{ literal, constant string }) string {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return statusIn(e.X, httpName, statuses)
	case *ast.BasicLit:
		for _, status := range statuses {
			if e.Kind == token.INT && e.Value == status.literal {
				return status.literal
			}
		}
	case *ast.SelectorExpr:
		for _, status := range statuses {
			if httpName != "" && isIdent(e.X, httpName) && e.Sel.Name == status.constant {
				return httpName + "." + status.constant
			}
		}
	}
	return ""
}

// statusSite is one function, or one variable at package level, of a package of the inventory but
// the rule's own that compares a status with 403 or 429 or has a case of one: how many such places
// it holds, and each of them.
type statusSite struct {
	count int
	at    []string
}

// statusSites finds, in every package that addresses GitHub (the discovery rule of
// TestEveryGitHubAnswerGoesThroughTheSharedRule) but the rule's own, each comparison (== or !=) of
// which an operand is one of rateStatuses, and each case of one, keyed "<file>: <function>" (a
// method's as Type.Method) or "<file>: var <name>" at package level.
func (m *module) statusSites() map[string]*statusSite {
	found := map[string]*statusSite{}
	for _, p := range m.packages {
		if !p.addresses || p.dir == ruleDir {
			continue
		}
		for _, f := range p.files {
			scan := func(node ast.Node, in string) {
				add := func(what string, pos token.Pos) {
					key := f.path + ": " + in
					site := found[key]
					if site == nil {
						site = &statusSite{}
						found[key] = site
					}
					site.count++
					site.at = append(site.at, fmt.Sprintf("%s at %s", what, m.position(pos)))
				}
				ast.Inspect(node, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.BinaryExpr:
						if n.Op == token.EQL || n.Op == token.NEQ {
							for _, operand := range []ast.Expr{n.X, n.Y} {
								if status := statusIn(operand, f.http, rateStatuses); status != "" {
									add("compares a status with "+status, n.Pos())
								}
							}
						}
					case *ast.CaseClause:
						for _, value := range n.List {
							if status := statusIn(value, f.http, rateStatuses); status != "" {
								add("has a case of "+status, value.Pos())
							}
						}
					}
					return true
				})
			}
			for _, decl := range f.syntax.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Body != nil {
						scan(d.Body, funcName(d))
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if value, ok := spec.(*ast.ValueSpec); ok {
							var names []string
							for _, name := range value.Names {
								names = append(names, name.Name)
							}
							scan(value, "var "+strings.Join(names, ", "))
						}
					}
				}
			}
		}
	}
	return found
}

func allowedOf(t *testing.T, rows []allowedStatus) map[string]allowedStatus {
	t.Helper()
	table := map[string]allowedStatus{}
	for _, r := range rows {
		if _, twice := table[r.key]; twice {
			t.Fatalf("rateStatusSites lists %s twice", r.key)
		}
		if r.count == 0 {
			r.count = 1
		}
		table[r.key] = r
	}
	return table
}

// statusProblems is what is wrong with one key of the status scan: the site found under it (nil for
// none) and its row (allowed, where inTable).
func statusProblems(key string, site *statusSite, allowed allowedStatus, inTable bool) []string {
	switch {
	case site == nil:
		return []string{fmt.Sprintf("rateStatusSites allows %s, which the scan no longer finds; remove its row", key)}
	case !inTable:
		return []string{fmt.Sprintf("%s %s: a status predicate of its own on a rate status, outside the shared rule; hand the answer to the rule (githubrate's HoldOf, ReadBody or LogRefusal), or give the site a row in rateStatusSites with the reason it decides no rate refusal",
			key, strings.Join(site.at, ", "))}
	}
	var problems []string
	if site.count != allowed.count {
		problems = append(problems, fmt.Sprintf("the scan finds %d comparisons with 403 or 429 in %s (%s); its row says %d", site.count, key, strings.Join(site.at, ", "), allowed.count))
	}
	if strings.TrimSpace(allowed.reason) == "" {
		problems = append(problems, fmt.Sprintf("rateStatusSites allows %s with no reason", key))
	}
	return problems
}

// checkStatusFixture is the control of the status scan: in fixtureFiles, it finds the comparison
// with http.StatusForbidden and the case of 429 of tap, which imports the rule, and nothing of the
// rule's own package or of other, which imports nothing of the rule, though each compares a status
// with 403 or 429; and the check fails the site that has no row and a row whose site is gone, while
// it passes the site its row allows.
func checkStatusFixture(t *testing.T) {
	m := loadFixture(t)
	found := m.statusSites()
	want := []string{"tap/tap.go: casedTransport.RoundTrip", "tap/tap.go: comparingTransport.RoundTrip"}
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
		t.Errorf("in the fixture, the status scan finds %q; want %q, and nothing of githubrate (the rule's own) or of other (which imports no rule)", got, want)
	}
	allowed := allowedOf(t, []allowedStatus{
		{key: "tap/tap.go: comparingTransport.RoundTrip", reason: "the fixture's allowed site"},
		{key: "tap/tap.go: goneFunction", reason: "a site the fixture does not hold"},
	})
	refused := map[string]string{
		"tap/tap.go: casedTransport.RoundTrip": "a status predicate of its own",
		"tap/tap.go: goneFunction":             "no longer finds",
	}
	keys := map[string]bool{}
	for key := range found {
		keys[key] = true
	}
	for key := range allowed {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		row, inTable := allowed[key]
		problems := statusProblems(key, found[key], row, inTable)
		want, refuses := refused[key]
		switch {
		case !refuses && len(problems) != 0:
			t.Errorf("in the fixture, the status check refuses %s, which its row allows: %q", key, problems)
		case refuses && !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }):
			t.Errorf("in the fixture, the status check does not refuse %s for %q: %q", key, want, problems)
		}
	}
}

// fixtureFiles is a module whose rule package is example.com/fixture/githubrate, one package that
// imports it with an item of each kind and each break of the rule, and one package that does not
// import it, whose RoundTrip method the discovery leaves out. The rule's package and the package
// that does not import it each compare a status with 403 or 429, which the status scan leaves out.
// The files are parsed, never built.
var fixtureFiles = map[string]string{
	"go.mod": "module example.com/fixture\n",
	"githubrate/rule.go": `package githubrate

func ReadAnswer(status int, header any, body any, graphQL bool) (any, any) { return body, nil }

func held(status int) bool { return status == 429 }
`,
	"tap/tap.go": `package tap

import (
	"net/http"

	rule "example.com/fixture/githubrate"
)

type predicateTransport struct{ base http.RoundTripper }

func (t predicateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil && isRefusalStatus(answer.StatusCode) {
		observe(answer)
	}
	return answer, err
}

type comparingTransport struct{ base http.RoundTripper }

func (t comparingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil && answer.StatusCode == http.StatusForbidden {
		observe(answer)
	}
	return answer, err
}

type casedTransport struct{ base http.RoundTripper }

func (t casedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil {
		switch answer.StatusCode {
		case 429:
			observe(answer)
		}
	}
	return answer, err
}

type unprocessableTransport struct{ base http.RoundTripper }

func (t unprocessableTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil && answer.StatusCode == http.StatusUnprocessableEntity {
		observe(answer)
	}
	return answer, err
}

type casedUnprocessableTransport struct{ base http.RoundTripper }

func (t casedUnprocessableTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil {
		switch answer.StatusCode {
		case 422:
			observe(answer)
		}
	}
	return answer, err
}

type cleanTransport struct{ base http.RoundTripper }

func (t cleanTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil && answer.StatusCode != http.StatusNotModified {
		observe(answer)
	}
	return answer, err
}

type silentTransport struct{ base http.RoundTripper }

func (t silentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(r)
}

func observe(answer *http.Response) {
	answer.Body, _ = rule.ReadAnswer(answer.StatusCode, answer.Header, answer.Body, false)
}

func piecemeal(base http.RoundTripper, r *http.Request) string {
	answer, _ := base.RoundTrip(r)
	_, reading := rule.ReadAnswer(answer.StatusCode, answer.Header, answer.Body, false)
	class, _ := reading.Class()
	return class
}

var client = &http.Client{Transport: cleanTransport{}}
`,
	"other/other.go": `package other

import "net/http"

type plainTransport struct{ base http.RoundTripper }

func (t plainTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(r)
}

var client = http.Client{}

func refused(answer *http.Response) bool { return answer.StatusCode == http.StatusForbidden }
`,
}

// checkFixture is the control of the discovery and of each check: in fixtureFiles, the discovery
// finds each item of tap and nothing of other, and the checks refuse each break of the rule, an
// observing item that reaches no entry point and a row-less item, while they pass the item that
// keeps the rule and the client that wraps it.
func checkFixture(t *testing.T) {
	m := loadFixture(t)
	found := m.discover()
	want := []string{
		"tap/tap.go: RoundTrip call in piecemeal",
		"tap/tap.go: casedTransport.RoundTrip",
		"tap/tap.go: casedUnprocessableTransport.RoundTrip",
		"tap/tap.go: cleanTransport.RoundTrip",
		"tap/tap.go: comparingTransport.RoundTrip",
		"tap/tap.go: http.Client literal in var client",
		"tap/tap.go: predicateTransport.RoundTrip",
		"tap/tap.go: silentTransport.RoundTrip",
		"tap/tap.go: unprocessableTransport.RoundTrip",
	}
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
		t.Errorf("in the fixture, the discovery finds %q; want %q, and nothing of other, which imports no rule", got, want)
	}
	table := tableOf(t, []row{
		{key: "tap/tap.go: RoundTrip call in piecemeal", is: observes},
		{key: "tap/tap.go: casedTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: casedUnprocessableTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: cleanTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: comparingTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: http.Client literal in var client", is: wrapsPre + "tap/tap.go: cleanTransport.RoundTrip"},
		{key: "tap/tap.go: silentTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: unprocessableTransport.RoundTrip", is: observes},
		{key: "tap/tap.go: goneTransport.RoundTrip", is: observes},
	})
	delete(table, "tap/tap.go: predicateTransport.RoundTrip")
	refused := map[string]string{
		"tap/tap.go: predicateTransport.RoundTrip":          "the inventory does not list",
		"tap/tap.go: RoundTrip call in piecemeal":           "calls Class()",
		"tap/tap.go: casedTransport.RoundTrip":              "has a case of 429",
		"tap/tap.go: casedUnprocessableTransport.RoundTrip": "has a case of 422",
		"tap/tap.go: comparingTransport.RoundTrip":          "compares a status with http.StatusForbidden",
		"tap/tap.go: unprocessableTransport.RoundTrip":      "compares a status with http.StatusUnprocessableEntity",
		"tap/tap.go: silentTransport.RoundTrip":             "reaches no entry point",
		"tap/tap.go: goneTransport.RoundTrip":               "no longer finds",
	}
	for _, key := range slices.Sorted(maps.Keys(unionKeys(found, table))) {
		listed, inTable := table[key]
		problems := m.problems(key, found[key], listed, inTable, found, table, nil)
		want, refuses := refused[key]
		switch {
		case !refuses && len(problems) != 0:
			t.Errorf("in the fixture, the checks refuse %s, which keeps the rule: %q", key, problems)
		case refuses && !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }):
			t.Errorf("in the fixture, the checks do not refuse %s for %q: %q", key, want, problems)
		}
	}
	// The row-less predicateTransport is refused for having no row; listed as observing, it is
	// refused for its own predicate.
	listed := row{key: "tap/tap.go: predicateTransport.RoundTrip", count: 1, is: observes}
	problems := m.problems(listed.key, found[listed.key], listed, true, found, table, nil)
	if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "calls isRefusalStatus") }) {
		t.Errorf("in the fixture, the checks do not refuse predicateTransport, which observes, for its call of isRefusalStatus: %q", problems)
	}
}

// loadFixture writes fixtureFiles to a new directory and reads them as a module.
func loadFixture(t *testing.T) *module {
	t.Helper()
	root := t.TempDir()
	for name, text := range fixtureFiles {
		at := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := loadModule(root)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
