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
	audit "github.com/sjawhar/envoy/internal/storeaudit"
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

func register(t testing.TB) storesites.List {
	t.Helper()
	list, err := storesites.Load()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

var builds = []build{untagged, storeaudit}

func soleRun(t testing.TB, name string) (storesites.List, storesites.Process, *cluster) {
	t.Helper()
	list := register(t)
	return list, processNamed(t, list, name), clusterOfShard(t)
}

func skipRun(t testing.TB, r run, reason string, held []string) {
	t.Helper()
	identity := builtAs(t, r.process, r.build, program(t, r.process.Command[0], r.build))
	keepRecord(t, audit.ReportRecord{Run: r.selected, Skip: &audit.Skip{Build: r.build, Identity: identity, Reason: reason, Stores: held}})
	t.Skipf("%s on the %s hub needs no process: %s", r.process.Name, r.hub, reason)
}

func (c *cluster) withGrant(t testing.TB, list storesites.List, acc *runAccount, r run, fill []string) (run, []string) {
	t.Helper()
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	held := slices.Sorted(maps.Keys(c.streamsOf(t, acc)))
	dir, reduced, less := lessAbsentGrants(t, list, release, r.process, r.settings, held)
	switch {
	case !less && r.selected.Grant == grantLessAbsent:
		skipRun(t, r, audit.SkipSameGrant, held)
	case !less:
		r.grant = grantRelease + ", which is also the grant less the absent stores' subjects: the hub lacks only stores the process needs"
	case r.selected.Grant == grantLessAbsent:
		r.grant, r.grants = grantLessAbsent, dir
		fill = append(fill, reduced)
	}
	return r, fill
}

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
		for _, site := range list.Sites {
			if res.reached[site.SiteKey] && len(reachesOf(site, res.Process, run)) == 0 {
				t.Errorf("%s %s on the %s hub %s reached %s, whose row in the register lists no reach of %s under the run's settings", res.Process, res.Build, res.Hub, res.Account, site.SiteKey, res.Process)
			}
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

func floorProblem(res *result) string {
	if res.lasted >= res.floor || floorExcuse(res) != "" {
		return ""
	}
	return fmt.Sprintf("its %d starts lasted %s together, less than the run's floor of %s", len(res.Starts), res.lasted, res.floor)
}

func floorExcuse(res *result) string {
	if res.lasted >= res.floor || res.startsServe || !res.Starts[len(res.Starts)-1].EndedItsStart() {
		return ""
	}
	return fmt.Sprintf("its floor of %s is not judged: the process ended its last start by itself before it served, so it waited for no store", res.floor)
}

func judgeNoWrites(t testing.TB, res *result) {
	t.Helper()
	for _, source := range slices.Sorted(maps.Keys(res.Writes)) {
		for _, write := range res.Writes[source] {
			t.Errorf("%s %s on the %s hub %s wrote a store, seen by the %s: %s", res.Process, res.Build, res.Hub, res.Account, source, write)
		}
	}
}

func opensOf(list storesites.List, p string, run storesites.Settings) []storesites.SiteKey {
	needed := audit.NeededStores(list, p, run)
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

const topLevelFile = "toplevel_test.go"

var update = flag.Bool("update", false, "write "+topLevelFile+", the audit's top-level tests, from the register")

type topLevel struct {
	name, call   string
	clusters     int
	ci, dispatch bool
}

var processWords = map[string]struct{ name, ident string }{
	storesites.WebhookListener:  {"TheWebhookListener", "storesites.WebhookListener"},
	storesites.DispatchListener: {"TheListenerBesideDispatch", "storesites.DispatchListener"},
	storesites.Dispatch:         {"Dispatch", "storesites.Dispatch"},
}

var scenarioWords = map[string]struct{ claim, helper string }{
	audit.ScenarioFirst:              {"NoSwitchedProcessWritesOnTheFirstHub", "noSwitchedProcessWritesOnTheFirstHub"},
	audit.ScenarioEmpty:              {"EachSwitchedProcessNamesAStoreOnTheEmptyHub", "eachSwitchedProcessNamesAStoreOnTheEmptyHub"},
	audit.ScenarioApplied:            {"TheMakersMakeEveryNeededStore", "theMakersMakeEveryNeededStore"},
	audit.ScenarioControl:            {"TheControlsSeeEachGatedWrite", "theControlsSeeEachGatedWrite"},
	audit.ScenarioWithoutAdded:       {"AddedSettingsRecordWithoutThem", "addedSettingsRecordWithoutThem"},
	audit.ScenarioOwn:                {"ServesOnItsOwnHub", "servesOnItsOwnHub"},
	audit.ScenarioMissing:            {"EachNeededStoreMissingAloneIsNamed", "eachNeededStoreMissingAloneIsNamed"},
	audit.ScenarioBesideWithoutAdded: {"AddedSettingsHideNoStore", "addedSettingsHideNoStore"},
}

var grantWords = map[string]struct{ name, ident string }{
	grantRelease:    {"UnderTheReleasesGrant", "grantRelease"},
	grantLessAbsent: {"UnderTheReducedGrant", "grantLessAbsent"},
}

var buildWords = map[build]string{untagged: "Untagged", storeaudit: "Storeaudit"}

var perMergeLacks = map[string]string{
	storesites.WebhookListener:  "KV_envoy_merge_state",
	storesites.DispatchListener: "KV_legion_agents",
	storesites.Dispatch:         "KV_envoy_webhook_redelivery",
}

func unmarkedPerMerge(tests []topLevel) []string {
	var unmarked []string
	for _, name := range audit.Switched {
		call := fmt.Sprintf("eachNeededStoreMissingAloneIsNamed(t, %s, %q, %s)", processWords[name].ident, perMergeLacks[name], untagged)
		if !slices.ContainsFunc(tests, func(test topLevel) bool { return test.ci && test.call == call }) {
			unmarked = append(unmarked, call)
		}
	}
	return unmarked
}

func topLevels(t testing.TB, list storesites.List) []topLevel {
	t.Helper()
	runs, err := audit.Runs(list)
	if err != nil {
		t.Fatal(err)
	}
	variants := map[[2]string][]string{}
	number := func(run audit.RunSelection) int {
		of := [2]string{run.Scenario, run.Process}
		if !slices.Contains(variants[of], run.Variant) {
			variants[of] = append(variants[of], run.Variant)
		}
		return slices.Index(variants[of], run.Variant) + 1
	}
	var tests []topLevel
	for _, run := range runs {
		words, process, grant := scenarioWords[run.Scenario], processWords[run.Process], grantWords[run.Grant]
		name, args := words.claim+"In"+process.name, []string{"t", process.ident}
		passes, clusters := builds, 1
		dispatch := processNamed(t, list, run.Process).Command[0] == "envoy-dispatch"
		switch run.Scenario {
		case audit.ScenarioFirst:
			dispatch = true
			name, args = name+grant.name, append(args, grant.ident)
		case audit.ScenarioWithoutAdded:
			dispatch, passes = true, []build{storeaudit}
		case audit.ScenarioBesideWithoutAdded:
			dispatch, passes, clusters = true, []build{untagged}, 2
		case audit.ScenarioOwn:
			name, args = fmt.Sprintf("%sRun%d%s", name, number(run), grant.name), append(args, strconv.Quote(run.Variant), grant.ident)
		case audit.ScenarioMissing:
			name, args = fmt.Sprintf("%sStore%d", name, number(run)), append(args, strconv.Quote(run.Variant))
		default:
			name, args = name+grant.name, append(args, grant.ident)
		}
		for _, b := range passes {
			call := args
			if len(passes) > 1 {
				call = append(slices.Clone(args), string(b))
			}
			test := topLevel{name: name + buildWords[b], call: words.helper + "(" + strings.Join(call, ", ") + ")", clusters: clusters, dispatch: dispatch}
			switch run.Scenario {
			case audit.ScenarioFirst, audit.ScenarioEmpty:
				test.ci = b == untagged && run.Grant == grantRelease
			case audit.ScenarioMissing:
				test.ci = b == untagged && run.Variant == perMergeLacks[run.Process]
			}
			tests = append(tests, test)
		}
	}
	return tests
}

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

const targetsFile = "targets.bzl"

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

func renderTargets(runless []string, tests []topLevel) []byte {
	var src bytes.Buffer
	src.WriteString("\"\"\"Generated by TestEachRunHasATopLevelTestOfItsOwn with -update. DO NOT EDIT.\"\"\"\n\nTESTS = [\n")
	for _, name := range runless {
		fmt.Fprintf(&src, "    (%q, True, 0, False),\n", name)
	}
	for _, test := range tests {
		fmt.Fprintf(&src, "    (%q, %s, %d, %s),\n", "Test"+test.name, starlarkBool(test.ci), test.clusters, starlarkBool(test.dispatch))
	}
	src.WriteString("]\n")
	return src.Bytes()
}

func starlarkBool(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

// TestEachRunHasATopLevelTestOfItsOwn holds toplevel_test.go to the register, without a hub: each
// run of topLevels falls in exactly one of its top-level tests, under the name topLevels gives it,
// and each of its tests makes one run of topLevels, so that a test fits its case cap, and the file
// is what renderTopLevels writes. Apart from topLevels, it takes from the register each process the
// variable switches, each own-hub run of it and whether it drops an added setting, and holds
// topLevels to a run of each on the first, the empty, the applied, the control and the own hub under
// the release's grant and the reduced grant, in both builds, and to a run without the added settings
// of each that drops one, compared and in the storeaudit pass. It holds targetsFile to the binary the
// same way: it lists each test of the binary once, so a run the register adds gets a target of its
// own, and ci runs the targets topLevels marks, each run of perMergeLacks among them, and those of
// the tests that make no run. Under -update it writes topLevelFile and targetsFile.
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
		if len(audit.DroppedSettings(p)) > 0 {
			calls = append(calls, fmt.Sprintf("addedSettingsHideNoStore(t, %s)", words.ident), fmt.Sprintf("addedSettingsRecordWithoutThem(t, %s)", words.ident))
		}
		for _, grant := range []string{grantRelease, grantLessAbsent} {
			for _, b := range []build{untagged, storeaudit} {
				for _, helper := range []string{"noSwitchedProcessWritesOnTheFirstHub", "eachSwitchedProcessNamesAStoreOnTheEmptyHub", "theMakersMakeEveryNeededStore", "theControlsSeeEachGatedWrite"} {
					calls = append(calls, fmt.Sprintf("%s(t, %s, %s, %s)", helper, words.ident, grantWords[grant].ident, b))
				}
				for _, own := range audit.OwnHubRuns(list, p) {
					calls = append(calls, fmt.Sprintf("servesOnItsOwnHub(t, %s, %s, %s, %s)", words.ident, strconv.Quote(own.Name), grantWords[grant].ident, b))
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
	for _, name := range audit.Switched {
		p := processNamed(t, list, name)
		grant := releaseGrant(t, p, p.Settings)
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

func noSwitchedProcessWritesOnTheFirstHub(t testing.TB, name, grant string, b build) {
	t = late{t}
	list, _, c := soleRun(t, name)
	c.firstHubRun(t, list, selectedRun(t, list, audit.ScenarioFirst, name, "", grant, b))
}

func (c *cluster) firstHubRun(t testing.TB, list storesites.List, r run) *result {
	t.Helper()
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, r, c.fillFirst(t, list, acc))
	if r.selected.Grant == grantRelease && len(audit.DroppedSettings(r.process)) == 0 {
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
			t.Errorf("%s %s on the %s hub %s reached no open site %s; the records on %s:\n%s", res.Process, res.Build, res.Hub, res.Account, site, site.Store, recordsOn(res.records, site.Store))
		}
	}
}

func judgeRequestsEachNeeded(t testing.TB, list storesites.List, res *result) {
	t.Helper()
	for _, store := range audit.NeededStores(list, res.Process, storesites.Settings(res.Settings)) {
		if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
			t.Errorf("%s %s on the %s hub %s never requested %s, a store it needs", res.Process, res.Build, res.Hub, res.Account, store)
		}
	}
}

func eachSwitchedProcessNamesAStoreOnTheEmptyHub(t testing.TB, name, grant string, b build) {
	t = late{t}
	list, p, c := soleRun(t, name)
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, selectedRun(t, list, audit.ScenarioEmpty, name, "", grant, b), nil)
	r.serving = r.window(list)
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

func theMakersMakeEveryNeededStore(t testing.TB, name, grant string, b build) {
	t = late{t}
	list, _, c := soleRun(t, name)
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, selectedRun(t, list, audit.ScenarioApplied, name, "", grant, b), c.fillApplied(t, list, acc))
	res := c.execute(t, list, acc, r, fill)
	judgeRun(t, res)
	judgeNoWrites(t, res)
	if b != untagged {
		return
	}
	judgeRequestsEachNeeded(t, list, res)
	needed, messages := audit.NeededStores(list, name, r.settings), missingMessages(t, list, name, r.settings)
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

func missingMessages(t testing.TB, list storesites.List, p string, run storesites.Settings) map[string]missingMessage {
	t.Helper()
	unset := run.With(storesites.Settings{audit.OperatorMade: ""})
	messages := map[string]missingMessage{}
	for _, store := range audit.NeededStores(list, p, run) {
		maker, _ := audit.MakerOf(list, store)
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

const (
	notMadeByTheVariable  = " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: "
	topologyJobRepair     = "the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
	sessionListenerRepair = "restart the hub's session listener (envoy-nats-listener), whose start makes it"
	variableRemoval       = ", or remove ENVOY_STREAMS_OPERATOR_MADE from this process"
	bucketsCreate         = "envoy-infra buckets create"
)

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

func waitedFor(out, store string, messages map[string]missingMessage) bool {
	lines := namingLines(out, namesOf(store))
	if message, ok := messages[store]; ok {
		return slices.ContainsFunc(lines, func(line string) bool { return namesMissing(line, map[string]missingMessage{store: message}) })
	}
	return len(waitedLines(lines, []string{store}, nil)) > 0
}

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

var waitWords = regexp.MustCompile(`(?i)\b(missing|waits?|waiting|waited|does not exist)\b`)

const leaderWait = "envoy nats stream has no leader yet, waiting"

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
	for _, write := range audit.GatedWrites(list, p, run) {
		writes[storeVerb{store: write.Store, verb: write.Verb}] = true
	}
	return writes
}

func theControlsSeeEachGatedWrite(t testing.TB, name, grant string, b build) {
	t = late{t}
	list := register(t)
	r := selectedRun(t, list, audit.ScenarioControl, name, "", grant, b)
	if len(gatedWrites(list, name, r.settings)) == 0 {
		skipRun(t, r, audit.SkipNoGatedWrite, nil)
	}
	c := clusterOfShard(t)
	r.serving = r.window(list)
	acc := c.account(t)
	r, fill := c.withGrant(t, list, acc, r, c.fillControl(t, list, acc, name, r.settings))
	res := c.execute(t, list, acc, r, fill)
	judgeRun(t, res)
	judgeControlWrites(t, list, res, r.permissions(t))
}

func (r run) permissions(t testing.TB) natsgrant.Permissions {
	t.Helper()
	if r.grants == "" {
		return releaseGrant(t, r.process, r.settings)
	}
	raw, err := os.ReadFile(filepath.Join(r.grants, r.process.Identity+".json"))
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

func controlSources(gated map[storeVerb]bool, grant natsgrant.Permissions) []string {
	for write := range gated {
		if write.allowed(grant) {
			return []string{sourceAuditEvents, sourceSubscriber}
		}
	}
	return []string{sourceViolations}
}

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
