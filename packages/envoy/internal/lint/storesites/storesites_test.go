package storesites

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	testListener = "github.com/sjawhar/envoy/cmd/listener"
	testDispatch = "github.com/sjawhar/envoy/cmd/dispatch"
	testBus      = "github.com/sjawhar/envoy/internal/bus"
)

var testRoots = []string{testListener, testDispatch}

func site(pkg, function, call, store string, ordinal int, verbs ...register.Verb) register.Site {
	return register.Site{SiteKey: register.SiteKey{Package: pkg, Function: function, Call: call, Store: store, Ordinal: ordinal}, Verbs: verbs}
}

const (
	streamInfo = "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo"
	status     = "(github.com/nats-io/nats.go.KeyValue).Status"
	ensure     = "github.com/sjawhar/envoy/internal/bus.EnsureKeyValue"
	opened     = "(github.com/sjawhar/envoy/cmd/listener.opener).Open"
)

func listed() register.List {
	return register.List{
		Sites: []register.Site{
			site(testBus, "StreamExists", streamInfo, "ENVOY_NOTIFICATIONS", 0, register.VerbInfo),
			site(testBus, "Watcher.Read", status, "KV_envoy_w", 0, register.VerbInfo),
			site(testListener, "twice", streamInfo, "T", 0, register.VerbInfo),
			site(testListener, "twice", streamInfo, "T", 1, register.VerbInfo),
			site(testListener, "main", ensure, "KV_envoy_b", 0, register.VerbCreate, register.VerbInfo, register.VerbUpdate),
			site(testListener, "main", opened, "KV_envoy_o", 0, register.VerbInfo),
		},
		Helpers: []register.Helper{{Call: opened, Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo}}},
	}
}

func without(list register.List, drop func(register.Site) bool) register.List {
	list.Sites = slices.DeleteFunc(slices.Clone(list.Sites), drop)
	return list
}

func diagnostics(t *testing.T, list register.List) []string {
	t.Helper()
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	return linttest.Reported(t, filepath.Join(analysistest.TestData(), "rules"), newAnalyzer(list, testRoots), every, "github.com/sjawhar/envoy/...")
}

// Each unlisted call that sends a $JS.API.STREAM. request is reported where it is, with the entry
// to add: a legacy and a jetstream method of the table, a raw request on a subject concatenated
// from a constant, one on a subject a module builder writes (its fact), a helper's call with the
// store in its configuration's Bucket, a subscribe that looks its stream up (a bound one is none),
// and a module interface's call with a nats.Msg whose subject folds to the prefix; a helper whose
// stream configuration a function of its package returns in a field; a helper taken as a value,
// the site of each call through the value, whose store folds to no constant; and a store named by
// a fmt.Sprintf whose format holds no value, which folds to no constant.
func TestAnUnlistedStreamCallIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{testListener}), testListener)
}

// A register that lists each site of the closures of both roots leaves nothing to report: not the
// recorder's site, not one in a file only a tagged build selects, nor one of a package that no
// root imports or that only a root's test file imports.
func TestAListedCallIsNotReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, diagnostics(t, listed()))
}

// Two calls of one callee on one store in one function are two sites, told apart by their
// ordinal.
func TestTwoCallsOfOneCalleeAndStoreInOneFunctionAreTwoSites(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Function == "twice" && s.Ordinal == 1 })
	linttest.Expect(t, diagnostics(t, list),
		`cmd/listener: cmd/listener/main.go:29: storesites: `+testListener+` twice calls `+streamInfo+` on T [INFO], which internal/storesites/sites.json does not list: add {"package":"`+testListener+`","function":"twice","call":"`+streamInfo+`","store":"T","ordinal":1,`)
}

// An entry whose call is gone is reported at each root whose closure holds its package; an entry
// of a package no root reaches is not judged.
func TestAStaleEntryIsReported(t *testing.T) {
	t.Parallel()
	list := listed()
	list.Sites = append(list.Sites,
		site(testBus, "Gone", streamInfo, "ENVOY_NOTIFICATIONS", 0, register.VerbInfo),
		site(testListener, "gone", streamInfo, "T", 0, register.VerbInfo),
		site("github.com/sjawhar/envoy/internal/unimported", "Gone", streamInfo, "UNIMPORTED", 0, register.VerbInfo),
	)
	bus := `: storesites: internal/storesites/sites.json lists ` + testBus + ` Gone ` + streamInfo + ` ENVOY_NOTIFICATIONS #0, and no call of ` + testBus + ` matches it any more`
	linttest.Expect(t, diagnostics(t, list),
		`cmd/dispatch [cmd/dispatch.test]: cmd/dispatch/main.go:1`+bus,
		`cmd/dispatch: cmd/dispatch/main.go:1`+bus,
		`cmd/listener: cmd/listener/main.go:1: storesites: internal/storesites/sites.json lists `+testListener+` gone `+streamInfo+` T #0, and no call of `+testListener+` matches it any more`,
		`cmd/listener: cmd/listener/main.go:1`+bus,
	)
}

// A helper's own call, whose store is its parameter, is no site: the helper's call is, with the
// store its argument folds to.
func TestAHelpersOwnCallIsNoSite(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Call == ensure })
	linttest.Expect(t, diagnostics(t, list),
		`cmd/listener: cmd/listener/main.go:20: storesites: `+testListener+` main calls `+ensure+` on KV_envoy_b [CREATE INFO UPDATE], which internal/storesites/sites.json does not list`)
}

// A call whose store folds to no constant, in a function that is no helper, is reported by each
// root whose closure holds it until the register lists the stores it can take.
func TestAStoreThatFoldsToNoConstantIsReported(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Function == "Watcher.Read" })
	read := ` internal/bus/bus.go:42: storesites: ` + testBus + ` Watcher.Read calls ` + status + ` on a store that folds to no constant [INFO]: list it once for each store it can take`
	linttest.Expect(t, diagnostics(t, list),
		`cmd/dispatch [cmd/dispatch.test]:`+read,
		`cmd/dispatch:`+read,
		`cmd/listener:`+read,
	)
}

// The closure is what the roots' non-test files import: entries of a package no root imports and
// of one only a root's test file imports are neither judged nor stale.
func TestAPackageNoRootImportsIsNotJudged(t *testing.T) {
	t.Parallel()
	list := listed()
	list.Sites = append(list.Sites,
		site("github.com/sjawhar/envoy/internal/unimported", "Read", streamInfo, "ELSEWHERE", 0, register.VerbInfo),
		site("github.com/sjawhar/envoy/internal/fixture", "Read", streamInfo, "ELSEWHERE", 0, register.VerbInfo),
	)
	linttest.Expect(t, diagnostics(t, list))
}

// An entry whose verbs are not those the call sends is reported at the call.
func TestAnEntryWhoseVerbsDifferFromTheCodeIsReported(t *testing.T) {
	t.Parallel()
	list := listed()
	list.Sites[2].Verbs = []register.Verb{register.VerbCreate}
	linttest.Expect(t, diagnostics(t, list),
		`cmd/listener: cmd/listener/main.go:28: storesites: `+testListener+` twice calls `+streamInfo+` on T, which sends [INFO], and internal/storesites/sites.json lists [CREATE] for `+testListener+` twice `+streamInfo+` T #0: write the call's verbs`)
}

// The recorder's package is skipped by its path: its call is no site, and an entry naming it is
// stale.
func TestTheRecorderPackageIsSkipped(t *testing.T) {
	t.Parallel()
	recorded := ` cmd/listener/main.go:1: storesites: internal/storesites/sites.json lists ` + recorder + ` Record ` + streamInfo + ` RECORDED #0`
	list := listed()
	list.Sites = append(list.Sites, site(recorder, "Record", streamInfo, "RECORDED", 0, register.VerbInfo))
	linttest.Expect(t, diagnostics(t, list), `cmd/listener:`+recorded)
}

// A run built with a tag judges the files a build with no tag selects alone: the site of a file
// only the tag compiles is no site.
func TestAFileOnlyATaggedBuildSelectsIsNotJudged(t *testing.T) {
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -tags=storeaudit"))
	linttest.Expect(t, diagnostics(t, listed()))
}

// A helper that an interface method reaches is reported at the interface's method until the
// register lists that method among its helpers, since the rule follows no call through it.
func TestAHelperAnInterfaceHidesIsReported(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Call == opened })
	list.Helpers = nil
	linttest.Expect(t, diagnostics(t, list),
		`cmd/listener: cmd/listener/main.go:14: storesites: `+opened+` reaches (github.com/sjawhar/envoy/internal/bus.Opener).Open, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+opened+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
}

// Each call of a helper the register lists is a site, with the store of its parameter.
func TestARegisterHelperMakesItsCallsSites(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Call == opened })
	linttest.Expect(t, diagnostics(t, list),
		`cmd/listener: cmd/listener/main.go:22: storesites: `+testListener+` main calls `+opened+` on KV_envoy_o [INFO], which internal/storesites/sites.json does not list`)
}

func TestEveryObjectStoreStreamCallIsReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objectcalls"
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), root)
}

func TestObjectStoreHelpersHiddenByInterfacesAreReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objecthidden"
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), root)
}

func TestListedObjectStoreCallsResolveTheirNames(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objectlisted"
	legacyManager := "(github.com/nats-io/nats.go.ObjectStoreManager)."
	modernManager := "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager)."
	legacyHandle := "(github.com/nats-io/nats.go.ObjectStore)."
	modernHandle := "(github.com/nats-io/nats.go/jetstream.ObjectStore)."
	hidden := "(" + root + "."
	list := register.List{
		Sites: []register.Site{
			site(root, "legacy", legacyManager+"ObjectStore", "OBJ_legacy", 0, register.VerbInfo),
			site(root, "legacy", legacyManager+"CreateObjectStore", "OBJ_created", 0, register.VerbCreate),
			site(root, "legacy", legacyHandle+"Status", "OBJ_legacy", 0, register.VerbInfo),
			site(root, "legacy", legacyHandle+"Seal", "OBJ_created", 0, register.VerbInfo, register.VerbUpdate),
			site(root, "legacy", legacyHandle+"GetInfo", "OBJ_legacy", 0, register.VerbMsgGet),
			site(root, "modern", modernManager+"ObjectStore", "OBJ_modern", 0, register.VerbInfo),
			site(root, "modern", modernManager+"CreateObjectStore", "OBJ_created", 0, register.VerbCreate),
			site(root, "modern", modernManager+"UpdateObjectStore", "OBJ_updated", 0, register.VerbUpdate),
			site(root, "modern", modernManager+"CreateOrUpdateObjectStore", "OBJ_upserted", 0, register.VerbCreate, register.VerbUpdate),
			site(root, "modern", modernHandle+"Status", "OBJ_modern", 0, register.VerbInfo),
			site(root, "modern", modernHandle+"Seal", "OBJ_created", 0, register.VerbInfo, register.VerbUpdate),
			site(root, "modern", modernHandle+"GetInfo", "OBJ_updated", 0, register.VerbMsgGet),
			site(root, "modern", modernHandle+"Delete", "OBJ_upserted", 0, register.VerbMsgGet, register.VerbPurge),
			site(root, "modern", modernHandle+"List", "OBJ_modern", 0, register.VerbMsgGet),
			site(root, "helpers", testBus+".OpenLegacyObject", "OBJ_helper_old", 0, register.VerbInfo),
			site(root, "helpers", testBus+".CreateLegacyObject", "OBJ_helper_created_old", 0, register.VerbCreate),
			site(root, "helpers", testBus+".OpenModernObject", "OBJ_helper_new", 0, register.VerbInfo),
			site(root, "helpers", testBus+".CreateModernObject", "OBJ_helper_created_new", 0, register.VerbCreate),
			site(root, "helpers", legacyManager+"ObjectStore", "OBJ_handle_old", 0, register.VerbInfo),
			site(root, "helpers", testBus+".ReadLegacyObject", "OBJ_handle_old", 0, register.VerbInfo),
			site(root, "helpers", modernManager+"ObjectStore", "OBJ_handle_new", 0, register.VerbInfo),
			site(root, "helpers", testBus+".ReadModernObject", "OBJ_handle_new", 0, register.VerbMsgGet),
			site(root, "hidden", hidden+"legacyOpener).OpenLegacy", "OBJ_hidden_old", 0, register.VerbInfo),
			site(root, "hidden", hidden+"legacyCreator).CreateLegacy", "OBJ_hidden_created_old", 0, register.VerbCreate),
			site(root, "hidden", hidden+"modernOpener).OpenModern", "OBJ_hidden_new", 0, register.VerbInfo),
			site(root, "hidden", hidden+"modernCreator).CreateModern", "OBJ_hidden_created_new", 0, register.VerbCreate),
		},
		Helpers: []register.Helper{
			{Call: hidden + "legacyOpener).OpenLegacy", Param: 0, Names: register.Form("object"), Verbs: []register.Verb{register.VerbInfo}},
			{Call: hidden + "legacyCreator).CreateLegacy", Param: 0, Names: register.Form("object-config"), Verbs: []register.Verb{register.VerbCreate}},
			{Call: hidden + "modernOpener).OpenModern", Param: 1, Names: register.Form("object"), Verbs: []register.Verb{register.VerbInfo}},
			{Call: hidden + "modernCreator).CreateModern", Param: 1, Names: register.Form("object-config"), Verbs: []register.Verb{register.VerbCreate}},
		},
	}
	for index := range list.Sites {
		list.Sites[index].Mode = register.ModeNotReached
	}
	data, err := list.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	list, err = register.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), root)
}

func TestObjectStoreGetRequiresLinkedStoreNames(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objectlinks"
	list := register.List{
		Sites: []register.Site{
			site(root, "legacy", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
			site(root, "modern", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
		},
	}
	for _, api := range []struct{ function, pkg string }{
		{"legacy", "github.com/nats-io/nats.go"},
		{"modern", "github.com/nats-io/nats.go/jetstream"},
	} {
		for _, method := range []string{"Get", "GetBytes", "GetString", "GetFile"} {
			list.Sites = append(list.Sites, site(root, api.function, "("+api.pkg+".ObjectStore)."+method, "OBJ_source", 0, register.VerbMsgGet))
		}
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), root)
}

func TestListedObjectStoreLinkTargetsAreNotReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objectlinklisted"
	list := register.List{
		Sites: []register.Site{
			site(root, "legacy", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
			site(root, "modern", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
		},
	}
	for _, api := range []struct{ function, pkg string }{
		{"legacy", "github.com/nats-io/nats.go"},
		{"modern", "github.com/nats-io/nats.go/jetstream"},
	} {
		for _, method := range []string{"Get", "GetBytes", "GetString", "GetFile"} {
			call := "(" + api.pkg + ".ObjectStore)." + method
			list.Sites = append(list.Sites,
				site(root, api.function, call, "OBJ_source", 0, register.VerbMsgGet),
				site(root, api.function, call, "OBJ_target", 0, register.VerbInfo, register.VerbMsgGet),
			)
		}
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), root)
}

func TestADependencyInvertedInterfaceHelperIsReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/invertedhidden"
	call := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	through := "(github.com/sjawhar/envoy/internal/adapter.Opener).Open"
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root)
	linttest.Expect(t, got,
		`cmd/invertedhidden: internal/contract/contract.go:4: storesites: `+call+` reaches `+through+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+call+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
}

func TestARegisteredDependencyInvertedInterfaceHelperTracksItsCalls(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/invertedhidden"
	call := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	helper := register.Helper{Call: call, Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo}}
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	run := func(list register.List) []string {
		return linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), every, root)
	}

	linttest.Expect(t, run(register.List{Helpers: []register.Helper{helper}}),
		`cmd/invertedhidden: cmd/invertedhidden/main.go:13: storesites: `+root+` main calls `+call+` on KV_envoy_b [INFO], which internal/storesites/sites.json does not list`)
	linttest.Expect(t, run(register.List{
		Sites:   []register.Site{site(root, "main", call, "KV_envoy_b", 0, register.VerbCreate)},
		Helpers: []register.Helper{helper},
	}),
		`cmd/invertedhidden: cmd/invertedhidden/main.go:13: storesites: `+root+` main calls `+call+` on KV_envoy_b, which sends [INFO], and internal/storesites/sites.json lists [CREATE] for `+root+` main `+call+` KV_envoy_b #0: write the call's verbs`)
	linttest.Expect(t, run(register.List{
		Sites:   []register.Site{site(root, "main", call, "KV_envoy_b", 0, register.VerbInfo)},
		Helpers: []register.Helper{helper},
	}))
}

func TestAnInstantiatedGenericInterfaceHelperIsReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/invertedgeneric"
	call := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	through := "(github.com/sjawhar/envoy/internal/genericadapter.Opener[T]).Open"
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root)
	linttest.Expect(t, got,
		`cmd/invertedgeneric: internal/contract/contract.go:4: storesites: `+call+` reaches `+through+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+call+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
}

func TestAnUnexportedDependencyInvertedInterfaceHelperIsReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/invertedprivate"
	call := "(github.com/sjawhar/envoy/internal/privateconsumer.opener).Open"
	through := "(github.com/sjawhar/envoy/internal/adapter.Opener).Open"
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root)
	linttest.Expect(t, got,
		`cmd/invertedprivate: internal/privateconsumer/consumer.go:4: storesites: `+call+` reaches `+through+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+call+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
}

func TestARegisteredUnexportedInterfaceHelperTracksItsCalls(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/invertedprivate"
	consumer := "github.com/sjawhar/envoy/internal/privateconsumer"
	call := "(" + consumer + ".opener).Open"
	helper := register.Helper{Call: call, Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo}}
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	run := func(list register.List) []string {
		return linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), every, root)
	}

	linttest.Expect(t, run(register.List{Helpers: []register.Helper{helper}}),
		`cmd/invertedprivate: internal/privateconsumer/consumer.go:8: storesites: `+consumer+` Run calls `+call+` on KV_envoy_private [INFO], which internal/storesites/sites.json does not list`)
	linttest.Expect(t, run(register.List{
		Sites:   []register.Site{site(consumer, "Run", call, "KV_envoy_private", 0, register.VerbInfo)},
		Helpers: []register.Helper{helper},
	}))
}

func TestAHelperBoundThroughAConstraintOrARangeIsReported(t *testing.T) {
	t.Parallel()
	constrained := "(github.com/sjawhar/envoy/internal/constrainedconsumer.opener).Open"
	contract := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	through := "(github.com/sjawhar/envoy/internal/adapter.Opener).Open"
	for _, test := range []struct{ name, root, at, call string }{
		{"inferred type argument", "cmd/constraintinferred", "internal/constrainedconsumer/consumer.go:4", constrained},
		{"explicit type argument", "cmd/constraintexplicit", "internal/constrainedconsumer/consumer.go:4", constrained},
		{"range assignment", "cmd/rangeinterface", "internal/contract/contract.go:4", contract},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := "github.com/sjawhar/envoy/" + test.root
			every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
			got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root)
			linttest.Expect(t, got,
				test.root+`: `+test.at+`: storesites: `+test.call+` reaches `+through+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+test.call+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
		})
	}
}

func TestAnUnrelatedInterfaceIsNotReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/unrelatedinterface"
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), root)
}

// A helper that builds its stream-API subject from its parameters sends the request wherever it is
// called, so a call the rule cannot follow, through an interface or a value, is reported. One that
// passes its caller's whole subject on is not: the caller's own argument names the request.
func TestAHelperThatBuildsItsSubjectIsReportedWhereItsCallsAreHidden(t *testing.T) {
	t.Parallel()
	sender := "(github.com/sjawhar/envoy/internal/subjecthelper.Sender)"
	for _, test := range []struct {
		root string
		want []string
	}{
		{"cmd/subjectinterface", []string{
			`cmd/subjectinterface: cmd/subjectinterface/main.go:18: storesites: github.com/sjawhar/envoy/cmd/subjectinterface main calls (github.com/sjawhar/envoy/cmd/subjectinterface.publisher).Publish on PASSED [DELETE], which internal/storesites/sites.json does not list`,
			`cmd/subjectinterface: cmd/subjectinterface/main.go:6: storesites: (github.com/sjawhar/envoy/cmd/subjectinterface.caller).Call reaches ` + sender + `.Call, which sends a $JS.API.STREAM. request, and the rule follows no call through it: name the method's parameter that gives its store among the helpers of internal/storesites/sites.json`,
		}},
		{"cmd/subjectvalue", []string{
			`cmd/subjectvalue: cmd/subjectvalue/main.go:6: storesites: github.com/sjawhar/envoy/cmd/subjectvalue main takes ` + sender + `.Call as a value, which builds the stream-API subject $JS.API.STREAM.{0}.{1} from its parameters, and the rule follows no call through the value: call it directly`,
		}},
	} {
		t.Run(test.root, func(t *testing.T) {
			t.Parallel()
			root := "github.com/sjawhar/envoy/" + test.root
			every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
			linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root), test.want...)
		})
	}
}

// An interface written in place has no name an entry could give its method, so the rule asks for
// one, even of a register that lists the method's unqualified name. One declared in a function has
// a name.
func TestAStreamCallThroughAnInterfaceOfNoPackageScopeIsReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/unnamedinterface"
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	unnamed := `cmd/unnamedinterface: cmd/unnamedinterface/main.go:11: storesites: an unnamed interface's StreamInfo reaches (github.com/nats-io/nats.go.JetStreamManager).StreamInfo, which sends a $JS.API.STREAM. request, and no entry of internal/storesites/sites.json can name its method: declare the interface as a type`
	opener := "(" + root + ".opener).Open"
	run := func(list register.List) []string {
		return linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), every, root)
	}
	linttest.Expect(t, run(register.List{}), unnamed,
		`cmd/unnamedinterface: cmd/unnamedinterface/main.go:19: storesites: `+opener+` reaches (github.com/sjawhar/envoy/internal/adapter.Opener).Open, which takes its store from its parameter 0, and the rule follows no call through it`)
	linttest.Expect(t, run(register.List{
		Sites: []register.Site{site(root, "open", opener, "KV_envoy_probe", 0, register.VerbInfo), site(root, "read", "(interface).StreamInfo", "PROBE", 0, register.VerbInfo)},
		Helpers: []register.Helper{
			{Call: opener, Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo}},
			{Call: "(interface).StreamInfo", Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
		},
	}), unnamed)
}

func TestARegisteredInterfaceHelperRequiresTheSecondHop(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/interfacehop"
	consumer := "github.com/sjawhar/envoy/internal/privateconsumer"
	source := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	target := "(" + consumer + ".opener).Open"
	sourceHelper := register.Helper{Call: source, Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo}}
	targetHelper := sourceHelper
	targetHelper.Call = target
	every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
	run := func(list register.List) []string {
		return linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), every, root)
	}
	list := register.List{
		Sites:   []register.Site{site(root, "main", source, "KV_envoy_direct", 0, register.VerbInfo)},
		Helpers: []register.Helper{sourceHelper},
	}
	linttest.Expect(t, run(list),
		`cmd/interfacehop: internal/privateconsumer/consumer.go:4: storesites: `+target+` reaches `+source+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+target+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
	list.Helpers = append(list.Helpers, targetHelper)
	linttest.Expect(t, run(list),
		`cmd/interfacehop: internal/privateconsumer/consumer.go:8: storesites: `+consumer+` Run calls `+target+` on KV_envoy_private [INFO], which internal/storesites/sites.json does not list`)
	list.Sites = append(list.Sites, site(consumer, "Run", target, "KV_envoy_private", 0, register.VerbCreate))
	linttest.Expect(t, run(list),
		`cmd/interfacehop: internal/privateconsumer/consumer.go:8: storesites: `+consumer+` Run calls `+target+` on KV_envoy_private, which sends [INFO], and internal/storesites/sites.json lists [CREATE]`)
	list.Sites[1].Verbs = []register.Verb{register.VerbInfo}
	linttest.Expect(t, run(list))
}

func TestAnUnwiredRegisteredInterfaceHelperIsNotReported(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/unwiredhop"
	list := register.List{Helpers: []register.Helper{{
		Call: "(github.com/sjawhar/envoy/internal/contract.Opener).Open", Param: 0, Names: register.FormBucket, Verbs: []register.Verb{register.VerbInfo},
	}}}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), root)
}

func TestObjectHelperReturnsKeepIndependentObligations(t *testing.T) {
	t.Parallel()
	root := "github.com/sjawhar/envoy/cmd/objecthelperreturns"
	legacy := "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	modern := "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	calls := []struct {
		function string
		call     string
		line     string
	}{
		{"legacy", legacy, "15"},
		{"modern", modern, "20"},
		{"legacyUnknown", legacy, "25"},
		{"modernUnknown", modern, "30"},
	}
	for _, test := range []struct {
		name     string
		receiver []register.Verb
		target   []register.Verb
	}{
		{"combined receiver only", []register.Verb{register.VerbInfo, register.VerbMsgGet}, nil},
		{"receiver only", []register.Verb{register.VerbMsgGet}, nil},
		{"separate complete", []register.Verb{register.VerbMsgGet}, []register.Verb{register.VerbInfo, register.VerbMsgGet}},
		{"independent verb checks", []register.Verb{register.VerbInfo}, []register.Verb{register.VerbMsgGet}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			list := register.List{Sites: []register.Site{
				site(root, "legacy", testBus+".OpenLegacyObject", "OBJ_source", 0, register.VerbInfo),
				site(root, "modern", testBus+".OpenModernObject", "OBJ_source", 0, register.VerbInfo),
			}}
			var want []string
			for _, call := range calls {
				list.Sites = append(list.Sites, site(root, call.function, call.call, "OBJ_source", 0, test.receiver...))
				prefix := `cmd/objecthelperreturns: cmd/objecthelperreturns/main.go:` + call.line + `: storesites: ` + root + ` ` + call.function + ` calls ` + call.call
				if test.name == "combined receiver only" || test.name == "independent verb checks" {
					want = append(want, prefix+` on OBJ_source, which sends [MSG.GET], and internal/storesites/sites.json lists `)
				}
				if test.target == nil {
					want = append(want, prefix+` on a store that folds to no constant [INFO MSG.GET]: list it once for each store it can take, as {"package":"`+root+`","function":"`+call.function+`","call":"`+call.call+`","store":"<store>","ordinal":1,`)
				} else {
					list.Sites = append(list.Sites, site(root, call.function, call.call, "OBJ_target", 1, test.target...))
					if test.name == "independent verb checks" {
						want = append(want, prefix+` on OBJ_target, which sends [INFO MSG.GET], and internal/storesites/sites.json lists [MSG.GET]`)
					}
				}
			}
			slices.Sort(want)
			every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
			got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(list, []string{root}), every, root)
			linttest.Expect(t, got, want...)
		})
	}
}

func TestConstrainedVisitorBindingsRequireHelpers(t *testing.T) {
	t.Parallel()
	call := "(github.com/sjawhar/envoy/internal/contract.Opener).Open"
	through := "(github.com/sjawhar/envoy/internal/adapter.Opener).Open"
	for _, name := range []string{
		"constrainedslice",
		"constrainedpointerarray",
		"constrainedmap",
		"constrainedchannel",
		"constrainedyield",
		"constrainediterator",
		"constrainedcall",
		"constrainedliteral",
		"constrainedsend",
		"constrainedintersection",
		"constrainednamed",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := "github.com/sjawhar/envoy/cmd/" + name
			every := func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }
			got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "unlisted"), newAnalyzer(register.List{}, []string{root}), every, root)
			linttest.Expect(t, got,
				`cmd/`+name+`: internal/contract/contract.go:4: storesites: `+call+` reaches `+through+`, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+call+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
		})
	}
}
