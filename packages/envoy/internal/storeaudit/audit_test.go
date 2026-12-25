package storeaudit_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	gobuild "go/build"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		return runShard(storetest.Run, func() int { return testwait.Run(m) })
	}))
}

func servingExits(starts []startReport) []string {
	var problems []string
	for i, start := range starts {
		if start.ReadinessRead && start.ServedAfter != "" && start.Exited {
			problems = append(problems, fmt.Sprintf("start %d served after %s and exited with code %d before the target stopped it", i+1, start.ServedAfter, start.ExitCode))
		}
	}
	return problems
}

// register is the register the audit holds the processes to.
func register(t testing.TB) storesites.List {
	t.Helper()
	list, err := storesites.Load()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// builds are the two passes of each run: the untagged build the audit judges, then the storeaudit
// build, which records each request's site.
var builds = []build{untagged, storeaudit}

func soleRun(t testing.TB, name string) (storesites.List, storesites.Process, *cluster) {
	t.Helper()
	list := register(t)
	return list, processNamed(t, list, name), clusterOfShard(t)
}

// withGrant gives r, a run on acc, its grant, and answers it with fill and the line of what the
// grant takes out: the release's grant, or under grantLessAbsent the release's less every subject on
// a store acc lacks now, but the stores p needs under r's settings (lessAbsentGrants). Where that
// takes out no subject, as on a hub that lacks only stores p needs, the run under the release's
// grant is the reduced-grant run too: its grant says so, and the run under grantLessAbsent skips t.
func (c *cluster) withGrant(t testing.TB, list storesites.List, acc *runAccount, r run, grant string, fill []string) (run, []string) {
	t.Helper()
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	dir, reduced, less := lessAbsentGrants(t, list, release, r.process, r.settings, slices.Collect(maps.Keys(c.streamsOf(t, acc))))
	switch {
	case !less && grant == grantLessAbsent:
		t.Skipf("%s on the %s hub lacks only stores it needs, so its run under the release's grant is its run under the grant less the absent stores' subjects", r.process.Name, r.hub)
	case !less:
		r.grant = grantRelease + ", which is also the grant less the absent stores' subjects: the hub lacks only stores the process needs"
	case grant == grantLessAbsent:
		r.grant, r.grants = grantLessAbsent, dir
		fill = append(fill, reduced)
	}
	return r, fill
}

// judgeRun fails t on what fails every run. On both passes it fails a start whose readiness the run
// read and that exited before the target stopped it; each request a server observation shows that
// the rig cannot classify or tie to a connection; a connection the account read refuses, and a start
// it holds no connection of; a start whose output lacks its process's warning that the rig's timing
// setting caps its periods; on a hub that holds every store the process needs at its start, a start
// that reached no serving point; and starts that lasted less than the run's floor together
// (floorProblem). The storeaudit pass records sites, so beside those it judges only them: a store
// request a server showed that no confirmed record of the same connection answers for, and a record
// from a path the register lists no site of (judgeNoWrites judges the pass's writes). On the
// untagged pass it judges the rest: a start that served and whose readiness the run read not once
// though it reads it; a readiness read after a serving point that did not pass as production's probe
// passes it; and a store requested that the register names for no site the process reaches under
// the run's settings.
func judgeRun(t testing.TB, res *result) {
	t.Helper()
	list := register(t)
	run := storesites.Settings(res.Settings)
	for _, problem := range servingExits(res.Starts) {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for _, problem := range res.ObservationProblems {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for _, problem := range res.AccountProblems {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for i, start := range res.Starts {
		if start.PeriodCapLine == "" {
			t.Errorf("%s %s on the %s hub %s warned at start %d of no cap on its periods, which its timing setting %v sets", res.Process, res.Build, res.Hub, res.Account, i+1, res.Timing)
		}
		if res.startsServe && start.ServedAfter == "" {
			t.Errorf("%s %s on the %s hub %s reached no serving point at start %d, on a hub that lacks no store its start waits for", res.Process, res.Build, res.Hub, res.Account, i+1)
		}
	}
	if problem := floorProblem(res); problem != "" {
		t.Errorf("%s %s on the %s hub %s: %s", res.Process, res.Build, res.Hub, res.Account, problem)
	}
	if res.Build == storeaudit {
		for _, request := range res.Unrecorded {
			t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, request)
		}
		for _, path := range res.Unlisted {
			t.Errorf("%s %s on %s sent a request from a path the register lists no site of: %s", res.Process, res.Build, res.Account, path)
		}
		return
	}
	if res.readsJudged {
		for i, start := range res.Starts {
			if start.ServedAfter != "" && start.ReadinessReads == 0 {
				t.Errorf("%s %s on the %s hub %s served after %s at start %d, and the run read its readiness not once", res.Process, res.Build, res.Hub, res.Account, start.ServedAfter, i+1)
			}
		}
	}
	for _, failure := range res.Readiness {
		t.Errorf("%s %s on the %s hub %s failed a readiness read: %s", res.Process, res.Build, res.Hub, res.Account, failure)
	}
	for request := range res.requested {
		if !slices.ContainsFunc(list.Sites, func(site storesites.Site) bool {
			return site.Store == request.store && len(reachesOf(site, res.Process, run)) > 0
		}) {
			t.Errorf("%s %s on the %s hub %s requested %s, a store the register names for no site %s reaches under the run's settings", res.Process, res.Build, res.Hub, res.Account, request, res.Process)
		}
	}
}

// floorProblem is how res's starts fell short of the run's floor together, "" where they did not.
// The last start runs on until the floor is met, so a process that lives through it always meets
// it. One that ended that start by itself before it served, on a hub that lacks a store it needs at
// its start, stopped rather than waited for a store, as it may, so no floor holds it.
func floorProblem(res *result) string {
	if res.lasted >= res.floor || !res.startsServe && res.Starts[len(res.Starts)-1].endedItsStart() {
		return ""
	}
	return fmt.Sprintf("its %d starts lasted %s together, less than the run's floor of %s", len(res.Starts), res.lasted, res.floor)
}

// judgeNoWrites fails t on each write from each of the three sources.
func judgeNoWrites(t testing.TB, res *result) {
	t.Helper()
	for _, source := range slices.Sorted(maps.Keys(res.Writes)) {
		for _, write := range res.Writes[source] {
			t.Errorf("%s %s on the %s hub %s wrote a store, seen by the %s: %s", res.Process, res.Build, res.Hub, res.Account, source, write)
		}
	}
}

// opensOf are p's sites of use open of a store it needs under run that can send a read: a site
// whose every verb writes is reached only by a write, which a run with the variable must not send.
func opensOf(list storesites.List, p string, run storesites.Settings) []storesites.SiteKey {
	needed := neededStores(list, p, run)
	var keys []storesites.SiteKey
	for _, site := range list.Sites {
		if !slices.Contains(needed, site.Store) || !slices.ContainsFunc(site.Verbs, func(v storesites.Verb) bool { return !v.Write() }) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool {
			return r.Process == p && r.Use == storesites.UseOpen && r.Settings.Satisfied(run)
		}) {
			keys = append(keys, site.SiteKey)
		}
	}
	return keys
}

// topLevelFile is the file of the audit's top-level tests, which TestEachRunHasATopLevelTestOfItsOwn
// holds to the register and writes under -update.
const topLevelFile = "toplevel_test.go"

var update = flag.Bool("update", false, "write "+topLevelFile+", the audit's top-level tests, from the register")

// topLevel is one top-level test of the audit, by its name after Test and its body, the call of its
// scenario's helper: one run of one scenario in one build, and clusters, how many of the process's
// clusters its runs take a run account of, one each, as it makes that many runs at once; ci is
// whether the ci job runs its target (targetsFile), and dispatch whether a process of its runs or of
// its hub's fill is Dispatch's program, which takes a database of storetest's template
// (dispatchDatabase).
type topLevel struct {
	name, call   string
	clusters     int
	ci, dispatch bool
}

// processWords are how a top-level test's name and its call name each switched process.
var processWords = map[string]struct{ name, ident string }{
	storesites.WebhookListener:  {"TheWebhookListener", "storesites.WebhookListener"},
	storesites.DispatchListener: {"TheListenerBesideDispatch", "storesites.DispatchListener"},
	storesites.Dispatch:         {"Dispatch", "storesites.Dispatch"},
}

// grantWords are how a top-level test's name and its call name each grant.
var grantWords = map[string]struct{ name, ident string }{
	grantRelease:    {"UnderTheReleasesGrant", "grantRelease"},
	grantLessAbsent: {"UnderTheReducedGrant", "grantLessAbsent"},
}

// buildWords are how a top-level test's name names each build; its call names it by its constant.
var buildWords = map[build]string{untagged: "Untagged", storeaudit: "Storeaudit"}

// perMergeLacks is, for each switched process, the store without which the ci job runs it on each
// merge. It names the store, since a store the register adds moves the numbers of the tests' names.
var perMergeLacks = map[string]string{
	storesites.WebhookListener:  "KV_envoy_merge_state",
	storesites.DispatchListener: "KV_legion_agents",
	storesites.Dispatch:         "KV_envoy_webhook_redelivery",
}

func unmarkedPerMerge(tests []topLevel) []string {
	var unmarked []string
	for _, name := range switched {
		call := fmt.Sprintf("eachNeededStoreMissingAloneIsNamed(t, %s, %q, %s)", processWords[name].ident, perMergeLacks[name], untagged)
		if !slices.ContainsFunc(tests, func(test topLevel) bool { return test.ci && test.call == call }) {
			unmarked = append(unmarked, call)
		}
	}
	return unmarked
}

// topLevels are the audit's top-level tests, one for each run in each build: each switched
// process's run on the first hub, the empty hub, the applied hub and its control hub under each
// grant; its run without its added settings, where it drops one, beside its untagged run on the
// first hub under the release's grant, which the test compares, and in the storeaudit pass in a
// test of its own; its own-hub runs (ownHubRuns) under each grant; and its run of each store
// missing alone (missingAloneStores). A case cap holds each top-level test to 60 s, so none makes
// two runs but that first-hub pair, which runs its two at once, each on a cluster of its own. They
// are in the order toplevel_test.go holds them, which deals them over the targets, one a target
// (BUILD.bazel).
func topLevels(t testing.TB, list storesites.List) []topLevel {
	t.Helper()
	var tests []topLevel
	// add adds the test of process; firstHub is whether its hub is a first hub, whose fill runs
	// each switched process (fillFirst), Dispatch's program among them.
	add := func(process string, firstHub bool, name, helper string, args ...string) {
		dispatch := firstHub || processNamed(t, list, process).Command[0] == "envoy-dispatch"
		tests = append(tests, topLevel{name: name, call: helper + "(" + strings.Join(append([]string{"t"}, args...), ", ") + ")", clusters: 1, dispatch: dispatch})
	}
	dropping := func(name string) bool { return len(droppedSettings(processNamed(t, list, name))) > 0 }
	for _, scenario := range []struct{ claim, helper string }{
		{"NoSwitchedProcessWritesOnTheFirstHub", "noSwitchedProcessWritesOnTheFirstHub"},
		{"EachSwitchedProcessNamesAStoreOnTheEmptyHub", "eachSwitchedProcessNamesAStoreOnTheEmptyHub"},
		{"TheMakersMakeEveryNeededStore", "theMakersMakeEveryNeededStore"},
		{"TheControlsSeeEachGatedWrite", "theControlsSeeEachGatedWrite"},
	} {
		firstHub := scenario.helper == "noSwitchedProcessWritesOnTheFirstHub"
		for _, name := range switched {
			for _, grant := range grants {
				for _, b := range builds {
					add(name, firstHub, scenario.claim+"In"+processWords[name].name+grantWords[grant].name+buildWords[b],
						scenario.helper, processWords[name].ident, grantWords[grant].ident, string(b))
					if firstHub && grant == grantRelease && b == untagged && dropping(name) {
						tests[len(tests)-1].clusters = 2
					}
					if (firstHub || scenario.helper == "eachSwitchedProcessNamesAStoreOnTheEmptyHub") && grant == grantRelease && b == untagged {
						tests[len(tests)-1].ci = true
					}
				}
			}
		}
	}
	for _, name := range switched {
		if dropping(name) {
			add(name, true, "AddedSettingsRecordWithoutThemIn"+processWords[name].name+buildWords[storeaudit], "addedSettingsRecordWithoutThem", processWords[name].ident)
		}
	}
	for _, name := range switched {
		p := processNamed(t, list, name)
		for i, hr := range ownHubRuns(list, p) {
			for _, grant := range grants {
				for _, b := range builds {
					add(name, false, fmt.Sprintf("ServesOnItsOwnHubIn%sRun%d%s%s", processWords[name].name, i+1, grantWords[grant].name, buildWords[b]),
						"servesOnItsOwnHub", processWords[name].ident, strconv.Quote(hr.name), grantWords[grant].ident, string(b))
				}
			}
		}
	}
	for _, name := range switched {
		for i, store := range missingAloneStores(t, list, name) {
			for _, b := range builds {
				add(name, false, fmt.Sprintf("EachNeededStoreMissingAloneIsNamedIn%sStore%d%s", processWords[name].name, i+1, buildWords[b]),
					"eachNeededStoreMissingAloneIsNamed", processWords[name].ident, strconv.Quote(store), string(b))
				tests[len(tests)-1].ci = b == untagged && store == perMergeLacks[name]
			}
		}
	}
	return tests
}

// renderTopLevels is toplevel_test.go holding tests.
func renderTopLevels(t testing.TB, tests []topLevel) []byte {
	t.Helper()
	var src bytes.Buffer
	src.WriteString("// Code generated by TestEachRunHasATopLevelTestOfItsOwn with -update. DO NOT EDIT.\n\n")
	src.WriteString("package storeaudit_test\n\nimport (\n\t\"testing\"\n\n\t\"github.com/sjawhar/envoy/internal/storesites\"\n)\n")
	for _, test := range tests {
		fmt.Fprintf(&src, "\nfunc Test%s(t *testing.T) {\n\t%s\n}\n", test.name, test.call)
	}
	formatted, err := format.Source(src.Bytes())
	if err != nil {
		t.Fatalf("format %s: %v", topLevelFile, err)
	}
	return formatted
}

// fileTests are the top-level tests of src, a test file, each name after Test with each statement
// of its body.
func fileTests(t testing.TB, src []byte) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, topLevelFile, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string][]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !strings.HasPrefix(fn.Name.Name, "Test") {
			continue
		}
		var body []string
		for _, stmt := range fn.Body.List {
			var statement strings.Builder
			if err := format.Node(&statement, fset, stmt); err != nil {
				t.Fatal(err)
			}
			body = append(body, statement.String())
		}
		tests[strings.TrimPrefix(fn.Name.Name, "Test")] = body
	}
	return tests
}

// targetsFile is each test of the binary with whether the ci job runs its target, which BUILD.bazel
// makes one a test; TestEachRunHasATopLevelTestOfItsOwn writes it under -update and holds it to the
// binary's tests.
const targetsFile = "targets.bzl"

const buildFile = "BUILD.bazel"

// targetRules are the parts of buildFile by which the tests of targetsFile each run in a target of
// their own: the first in storeaudit_test, each other in a shard, and none left out. A Go test
// cannot evaluate the file, and a target it stopped making would run nowhere, with nothing failing.
var targetRules = []string{
	`    args = [
        "-test.run",
        anchored([TESTS[0][0]]),
    ],`,
	`    go_test_part(
        name = "storeaudit_test_shard_%d" % (n + 1),
        of = "storeaudit_test",
        args = [
            "-test.run",
            anchored([test]),
        ],`,
	`([] if ci else ["manual"])`,
	`    for n, (test, ci, clusters) in enumerate(TESTS)
    if n > 0
]`,
}

// runlessTests are the package's tests that make no run, those of each test file the build takes
// but topLevelFile, in file name order and each file in source order: each function named Test, or
// Test then no lower-case letter, but TestMain, as go test finds a test.
func runlessTests(t testing.TB) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var tests []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") || name == topLevelFile {
			continue
		}
		if taken, err := gobuild.Default.MatchFile(".", name); err != nil {
			t.Fatal(err)
		} else if !taken {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" {
				continue
			}
			if rest, ok := strings.CutPrefix(fn.Name.Name, "Test"); ok {
				if next, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLower(next) {
					tests = append(tests, fn.Name.Name)
				}
			}
		}
	}
	return tests
}

// renderTargets is targetsFile holding runless, the tests that make no run, then tests, each as its
// name, whether the ci job runs its target and how many clusters its runs take: the ci job runs each
// test that makes no run, which starts no cluster, and each top-level test topLevels marks ci; the
// build service runs the rest, which BUILD.bazel tags manual.
func renderTargets(runless []string, tests []topLevel) []byte {
	var src bytes.Buffer
	src.WriteString("\"\"\"Generated by TestEachRunHasATopLevelTestOfItsOwn with -update. DO NOT EDIT.\"\"\"\n\nTESTS = [\n")
	for _, name := range runless {
		fmt.Fprintf(&src, "    (%q, True, 0),\n", name)
	}
	for _, test := range tests {
		ci := "False"
		if test.ci {
			ci = "True"
		}
		fmt.Fprintf(&src, "    (%q, %s, %d),\n", "Test"+test.name, ci, test.clusters)
	}
	src.WriteString("]\n")
	return src.Bytes()
}

// TestEachRunHasATopLevelTestOfItsOwn holds toplevel_test.go to the register, without a hub: each
// run of topLevels falls in exactly one of its top-level tests, under the name topLevels gives it,
// and each of its tests makes one run of topLevels, so that a test fits its case cap, and the file
// is what renderTopLevels writes. Apart from topLevels, it takes from the register each process the
// variable switches and each own-hub run of it, and holds topLevels to a run of each on the first,
// the empty, the applied, the control and the own hub under the release's grant and the reduced
// grant, in both builds. It holds targetsFile to the binary the same way: it lists each test of the
// binary once, so a run the register adds gets a target of its own, and ci runs the targets
// topLevels marks, each run of perMergeLacks among them, and those of the tests that make no run. It
// holds buildFile to the text that makes a target of each test targetsFile lists (targetRules).
// Under -update it writes topLevelFile and targetsFile.
func TestEachRunHasATopLevelTestOfItsOwn(t *testing.T) {
	list := register(t)
	want := topLevels(t, list)
	rendered := renderTopLevels(t, want)
	targets := renderTargets(runlessTests(t), want)
	for _, call := range unmarkedPerMerge(want) {
		t.Errorf("the ci job runs %s on each merge (perMergeLacks), and no top-level test of the register's makes it for ci", call)
	}
	if *update {
		if err := os.WriteFile(topLevelFile, rendered, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(targetsFile, targets, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if listed, err := os.ReadFile(targetsFile); err != nil {
		t.Fatal(err)
	} else if !bytes.Equal(listed, targets) {
		t.Errorf("%s is not the file the register and the binary's tests give: go test -run '^TestEachRunHasATopLevelTestOfItsOwn$' ./internal/storeaudit/ -update writes it", targetsFile)
	}
	rules, err := os.ReadFile(buildFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range targetRules {
		if n := strings.Count(string(rules), rule); n != 1 {
			t.Errorf("%s holds this text %d times, want once, so it no longer makes each test of %s a target that runs it alone:\n%s", buildFile, n, targetsFile, rule)
		}
	}
	got, err := os.ReadFile(topLevelFile)
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]string{}
	for _, test := range want {
		if runs[test.call] != "" {
			t.Errorf("Test%s and Test%s make one run, %s", runs[test.call], test.name, test.call)
		}
		runs[test.call] = test.name
	}
	for _, call := range grantedRuns(t, list) {
		if runs[call] == "" {
			t.Errorf("the register calls for the run %s, of which topLevels makes no top-level test", call)
		}
	}
	have := fileTests(t, got)
	made := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(have)) {
		if len(have[name]) != 1 {
			t.Errorf("Test%s makes %d runs, where a top-level test makes one: %q", name, len(have[name]), have[name])
		}
		for _, call := range have[name] {
			made[call] = append(made[call], name)
			if runs[call] == "" {
				t.Errorf("Test%s makes %s, which is no run of the register", name, call)
			}
		}
	}
	for _, test := range want {
		switch tests := made[test.call]; {
		case len(tests) == 0:
			t.Errorf("the run %s falls in no top-level test", test.call)
		case len(tests) > 1:
			t.Errorf("the run %s falls in %d top-level tests: %v", test.call, len(tests), tests)
		case tests[0] != test.name:
			t.Errorf("the run %s falls in Test%s, which topLevels names Test%s", test.call, tests[0], test.name)
		}
	}
	if !bytes.Equal(got, rendered) {
		t.Errorf("%s is not the file the register gives: go test -run '^TestEachRunHasATopLevelTestOfItsOwn$' ./internal/storeaudit/ -update writes it", topLevelFile)
	}
}

func grantedRuns(t testing.TB, list storesites.List) []string {
	t.Helper()
	var calls []string
	for _, p := range list.Processes {
		if p.MakerOnly {
			continue
		}
		words, ok := processWords[p.Name]
		if !ok {
			t.Errorf("the register's process %s, which the variable switches, has no words of a top-level test", p.Name)
			continue
		}
		for _, grant := range []string{grantRelease, grantLessAbsent} {
			for _, b := range []build{untagged, storeaudit} {
				for _, helper := range []string{"noSwitchedProcessWritesOnTheFirstHub", "eachSwitchedProcessNamesAStoreOnTheEmptyHub", "theMakersMakeEveryNeededStore", "theControlsSeeEachGatedWrite"} {
					calls = append(calls, fmt.Sprintf("%s(t, %s, %s, %s)", helper, words.ident, grantWords[grant].ident, b))
				}
				for _, hr := range ownHubRuns(list, p) {
					calls = append(calls, fmt.Sprintf("servesOnItsOwnHub(t, %s, %s, %s, %s)", words.ident, strconv.Quote(hr.name), grantWords[grant].ident, b))
				}
			}
		}
	}
	return calls
}

// TestNoProcessMaySubscribeOnTheTargetsInboxes holds targetInbox to the release, without a hub: the
// grant it renders for each process the variable switches allows no subscription that a reply
// under targetInbox matches, so no process gets an answer there, and the request subscriber, which
// leaves out each request whose reply has it, leaves out no request of a process.
func TestNoProcessMaySubscribeOnTheTargetsInboxes(t *testing.T) {
	list := register(t)
	for _, name := range switched {
		p := processNamed(t, list, name)
		grant := releaseGrant(t, identityOf(p, p.Settings))
		if len(grant.Subscribe) == 0 {
			t.Errorf("%s's grant allows every subscription", name)
		}
		for _, subject := range grant.Subscribe {
			if server.SubjectsCollide(subject, targetInbox+".>") {
				t.Errorf("%s's grant allows the subscription %s, which a reply under %s matches", name, subject, targetInbox)
			}
		}
	}
}

// noSwitchedProcessWritesOnTheFirstHub: on a hub whose stores the owning code made with the
// variable unset, with the settings an owning process writes back changed by the hub's admin, the
// process with the variable writes no store, from any of the three sources, and opens each store
// it needs under production's settings, under grant, in build b: in the untagged pass each start
// serves and the run requests each such store, and in the storeaudit pass it reaches each open site
// of each. In the untagged pass under the release's grant, a process that drops an added setting
// runs with its added settings and without them at once, as two subtests each on a first hub of its
// own on a cluster of its own, and the second is held to the first (addedSettingsHideNoStore).
func noSwitchedProcessWritesOnTheFirstHub(t *testing.T, name, grant string, b build) {
	list, p, c := soleRun(t, name)
	if b != untagged || grant != grantRelease || len(droppedSettings(p)) == 0 {
		c.firstHubRun(late{t}, list, p, grant, b)
		return
	}
	addedSettingsHideNoStore(t, list, p, c, clusterOfShardAt(t, 1))
}

// firstHubRun runs p on a first hub of its own under grant in build b, judges it as
// noSwitchedProcessWritesOnTheFirstHub says (judgeFirstHub), and answers its result.
func (c *cluster) firstHubRun(t testing.TB, list storesites.List, p storesites.Process, grant string, b build) *result {
	t.Helper()
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, productionRun(p, firstHub, b, true), grant, c.fillFirst(t, list, acc))
	if grant == grantRelease && len(droppedSettings(p)) == 0 {
		r.notes = append(r.notes, "its run without its added settings is this run: each setting it adds is one a run without them keeps")
	}
	res := c.execute(t, list, acc, r, fill)
	judgeFirstHub(t, list, res)
	return res
}

func judgeFirstHub(t testing.TB, list storesites.List, res *result) {
	t.Helper()
	judgeRun(t, res)
	judgeNoWrites(t, res)
	if res.Build != storeaudit {
		judgeRequestsEachNeeded(t, list, res)
		return
	}
	for _, site := range opensOf(list, res.Process, storesites.Settings(res.Settings)) {
		if !res.reached[site] {
			t.Errorf("%s on the first hub reached no open site %s; the records on %s:\n%s", res.Process, site, site.Store, recordsOn(res.records, site.Store))
		}
	}
}

func judgeRequestsEachNeeded(t testing.TB, list storesites.List, res *result) {
	t.Helper()
	for _, store := range neededStores(list, res.Process, storesites.Settings(res.Settings)) {
		if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
			t.Errorf("%s %s on the %s hub %s never requested %s, a store it needs", res.Process, res.Build, res.Hub, res.Account, store)
		}
	}
}

// eachSwitchedProcessNamesAStoreOnTheEmptyHub: on a hub that holds no store, the process with the
// variable writes no store, and each start of it stops or waits and names a store it needs with the
// message of that store's maker's repair (missingMessages), under grant, in build b: a start that
// ends with no such line crashed rather than stopped. The run lasts two retry intervals of each store it waits for (waitFloor). It
// reads no readiness probe: a process may stop on a hub that lacks a store it needs at its start.
func eachSwitchedProcessNamesAStoreOnTheEmptyHub(t testing.TB, name, grant string, b build) {
	t = late{t}
	list, p, c := soleRun(t, name)
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, productionRun(p, emptyHub, b, true), grant, nil)
	r.serving = r.window(list)
	r.unread = true
	floor, notes := waitFloor(t, list, p, r.settings, nil)
	r.floor, r.notes = floor, append(r.notes, notes...)
	res := c.execute(t, list, acc, r, fill)
	judgeRun(t, res)
	judgeNoWrites(t, res)
	for i, start := range res.Starts {
		if start.ServedAfter != "" {
			t.Errorf("%s %s on the empty hub served its point at start %d, %s after it: it neither stopped nor waited", name, b, i+1, start.ServedAfter)
		}
	}
	for _, problem := range unnamedStarts(res, missingMessages(t, list, name, r.settings)) {
		t.Errorf("%s %s on the empty hub: %s", name, b, problem)
	}
}

// unnamedStarts are the starts of res none of whose lines names a store of messages with that
// store's message.
func unnamedStarts(res *result, messages map[string]missingMessage) []string {
	var problems []string
	for i, lines := range res.waitedEach {
		if !slices.ContainsFunc(lines, func(line string) bool { return namesMissing(line, messages) }) {
			problems = append(problems, fmt.Sprintf("start %d named no store it needs with the message of its maker's repair %q (exited by itself: %t, exit code %d); its lines that name a store:\n%s",
				i+1, messages, res.Starts[i].Exited, res.Starts[i].ExitCode, strings.Join(lines, "\n")))
		}
	}
	return problems
}

// theMakersMakeEveryNeededStore: on an account `envoy-infra buckets create`, the table's Apply and
// the session listener filled with the variable unset, the process with the variable writes no
// store, and in the untagged pass it opens each store it needs and waits for none, under grant, in
// build b: no line of its output names a store it needs as missing or waited for, but, in the first
// start, a store one of its events deleted and made again (the ci-state-recreated event's).
func theMakersMakeEveryNeededStore(t testing.TB, name, grant string, b build) {
	t = late{t}
	list, p, c := soleRun(t, name)
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, productionRun(p, appliedHub, b, true), grant, c.fillApplied(t, list, acc))
	res := c.execute(t, list, acc, r, fill)
	judgeRun(t, res)
	judgeNoWrites(t, res)
	if b != untagged {
		return
	}
	judgeRequestsEachNeeded(t, list, res)
	needed, messages := neededStores(list, name, r.settings), missingMessages(t, list, name, r.settings)
	for i, lines := range res.waitedEach {
		stores := needed
		if i == 0 {
			stores = slices.DeleteFunc(slices.Clone(needed), func(store string) bool { return slices.Contains(res.remade, store) })
		}
		for _, line := range waitedLines(lines, stores, messages) {
			t.Errorf("%s %s on the applied hub named a store it needs as missing or waited for at start %d: %s", name, b, i+1, line)
		}
	}
}

// missingMessages are the messages p with the variable gives each store it needs under run that is
// missing, by store, in the words of the spec's Design, "The messages", chosen by the store's maker
// in the register: for a copied bucket, the command that makes it, which main's messages name; for
// a store of a row or of the session listener's start, the message that names that maker's repair,
// and the variable's removal too where p makes the store with the variable unset, followed by the
// server's answer. A store an operator step makes keeps the message of its own code, which names no
// repair, so it has none.
func missingMessages(t testing.TB, list storesites.List, p string, run storesites.Settings) map[string]missingMessage {
	t.Helper()
	unset := run.With(storesites.Settings{operatorMade: ""})
	messages := map[string]missingMessage{}
	for _, store := range neededStores(list, p, run) {
		maker, _ := makerOf(list, store)
		switch maker.Kind {
		case storesites.MakerBucketsCreate:
			messages[store] = missingMessage{text: bucketsCreate}
		case storesites.MakerRow:
			messages[store] = missingMessage{text: store + notMadeByTheVariable + topologyJobRepair, answered: true}
		case storesites.MakerSessionListener:
			text := store + notMadeByTheVariable + sessionListenerRepair
			if createsStore(list, p, unset, store) {
				text += variableRemoval
			}
			messages[store] = missingMessage{text: text, answered: true}
		}
	}
	return messages
}

// The words of the spec's Design, "The messages": a missing store's message is its name, then
// notMadeByTheVariable, then its maker's repair, a copied bucket's naming bucketsCreate.
const (
	notMadeByTheVariable  = " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: "
	topologyJobRepair     = "the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
	sessionListenerRepair = "restart the hub's session listener (envoy-nats-listener), whose start makes it"
	variableRemoval       = ", or remove ENVOY_STREAMS_OPERATOR_MADE from this process"
	bucketsCreate         = "envoy-infra buckets create"
)

// missingMessage is the message a process gives a missing store, and whether the server's answer
// follows it as " (<answer>)".
type missingMessage struct {
	text     string
	answered bool
}

func (m missingMessage) String() string {
	if m.answered {
		return m.text + " (<the server's answer>)"
	}
	return m.text
}

// waitedFor is whether out holds a line that names store as missing or waited for: with its
// maker's message where messages holds one (namesMissing), and otherwise with a word of waitWords.
func waitedFor(out, store string, messages map[string]missingMessage) bool {
	lines := namingLines(out, namesOf(store))
	if message, ok := messages[store]; ok {
		return slices.ContainsFunc(lines, func(line string) bool { return namesMissing(line, map[string]missingMessage{store: message}) })
	}
	return len(waitedLines(lines, []string{store}, nil)) > 0
}

// namesMissing is whether line names one of the stores of messages and holds that store's message
// whole, not as the head of the longer message that names the variable's removal too, and, where
// the message has one, the server's answer after it.
func namesMissing(line string, messages map[string]missingMessage) bool {
	for store, message := range messages {
		if len(namingLines(line, namesOf(store))) == 0 {
			continue
		}
		if !message.answered {
			if strings.Contains(line, message.text) && !strings.Contains(line, message.text+", or remove") {
				return true
			}
			continue
		}
		_, after, found := strings.Cut(line, message.text+" (")
		answer, _, closed := strings.Cut(after, ")")
		if found && closed && answer != "" {
			return true
		}
	}
	return false
}

// waitWords are the words with which a process's output names a store as missing or waited for.
var waitWords = regexp.MustCompile(`(?i)\b(missing|waits?|waiting|waited|does not exist)\b`)

// leaderWait is the message with which internal/bus's awaitStreamLeader names a stream that the hub
// holds and that has no leader yet, as one just made or raised has none for a moment.
const leaderWait = "envoy nats stream has no leader yet, waiting"

// waitedLines are the lines of named, lines that name a store, that name one of stores as missing or
// waited for. A store with a message in messages is named so by the head of that message, whatever
// repair follows it: a process whose table lacks the store's row names another repair than the
// register's maker, and a line about another failure of an open can hold a word of waitWords. Any
// other store is named so by such a word, but in a wait for the leader of a stream the hub holds
// (leaderWait).
func waitedLines(named, stores []string, messages map[string]missingMessage) []string {
	names := func(line, store string) bool {
		if len(namingLines(line, namesOf(store))) == 0 {
			return false
		}
		message, ok := messages[store]
		switch {
		case !ok:
			return waitWords.MatchString(line) && !strings.Contains(line, leaderWait)
		case message.answered:
			return strings.Contains(line, store+notMadeByTheVariable)
		default:
			return strings.Contains(line, message.text)
		}
	}
	var lines []string
	for _, line := range named {
		if slices.ContainsFunc(stores, func(store string) bool { return names(line, store) }) {
			lines = append(lines, line)
		}
	}
	return lines
}

func gatedWrites(list storesites.List, p string, run storesites.Settings) map[storeVerb]bool {
	writes := map[storeVerb]bool{}
	for _, site := range list.Sites {
		if !slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == p && r.Settings.Satisfied(run) }) {
			continue
		}
		for _, verb := range site.Verbs {
			if verb == storesites.VerbCreate || verb == storesites.VerbUpdate {
				writes[storeVerb{store: site.Store, verb: verb}] = true
			}
		}
	}
	return writes
}

// theControlsSeeEachGatedWrite: the process alone with the variable unset, on an account holding
// each store it needs at which the register names no create site of it, sends at least one create
// or update that a site the register lists for it under the run's settings sends, which each source
// that its grant can show one in sees (judgeControlWrites), under grant, in build b; a process whose
// register names no create or update site is skipped by name. It reads no readiness probe: the hub
// lacks the stores the process makes at its start.
func theControlsSeeEachGatedWrite(t testing.TB, name, grant string, b build) {
	t = late{t}
	list := register(t)
	p := processNamed(t, list, name)
	if production := productionRun(p, controlHub, untagged, false); len(gatedWrites(list, name, production.settings)) == 0 {
		t.Skipf("%s: the register names no create or update site of it under its production settings, so it has no control to see", name)
	}
	c := clusterOfShard(t)
	r := productionRun(p, controlHub, b, false)
	r.serving = r.window(list)
	r.unread = true
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, r, grant, c.fillControl(t, list, acc, name, r.settings))
	res := c.execute(t, list, acc, r, fill)
	judgeRun(t, res)
	judgeControlWrites(t, list, res, r.permissions(t))
}

func (r run) permissions(t testing.TB) natsgrant.Permissions {
	t.Helper()
	id := identityOf(r.process, r.settings)
	if r.grants == "" {
		return releaseGrant(t, id)
	}
	raw, err := os.ReadFile(filepath.Join(r.grants, id.kind+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var grant natsgrant.Permissions
	if err := json.Unmarshal(raw, &grant); err != nil {
		t.Fatal(err)
	}
	return grant
}

func (s storeVerb) allowed(grant natsgrant.Permissions) bool {
	subject := "$JS.API.STREAM." + string(s.verb) + "." + s.store
	matches := func(filter string) bool { return server.SubjectsCollide(filter, subject) }
	return (len(grant.Publish) == 0 || slices.ContainsFunc(grant.Publish, matches)) && !slices.ContainsFunc(grant.PublishDeny, matches)
}

// controlSources are the sources that must each show one of gated, the creates and updates the
// listed sites of a control's process send, under grant. A write the grant permits reaches
// JetStream, so an audit event and the request subscriber show it, and no violations line does; a
// write it refuses shows in a violations line alone. A grant that permits any of gated is held to
// the first two alone, whatever else it refuses: the register says that a site can send a write,
// not that a control's run comes to it.
func controlSources(gated map[storeVerb]bool, grant natsgrant.Permissions) []string {
	for write := range gated {
		if write.allowed(grant) {
			return []string{sourceAuditEvents, sourceSubscriber}
		}
	}
	return []string{sourceViolations}
}

// judgeControlWrites fails t on each source that grant, the grant of res's run, a control's, can
// show a write in (controlSources) and that saw no create or update a listed site of its process
// sends: a source that sees none there would see none in a run with the variable either.
func judgeControlWrites(t testing.TB, list storesites.List, res *result, grant natsgrant.Permissions) {
	t.Helper()
	gated := gatedWrites(list, res.Process, storesites.Settings(res.Settings))
	named := func(writes map[storeVerb]bool) []string {
		var names []string
		for write := range writes {
			names = append(names, write.String())
		}
		slices.Sort(names)
		return names
	}
	for _, source := range controlSources(gated, grant) {
		seen := res.written[source]
		if !slices.ContainsFunc(slices.Collect(maps.Keys(seen)), func(write storeVerb) bool { return gated[write] }) {
			t.Errorf("%s %s with the variable unset: the %s saw no create or update its listed sites send, %v; the writes they saw: %v", res.Process, res.Build, source, named(gated), named(seen))
		}
	}
}
