package storesites

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// listed is the register of the rules tree whole: each site a root's closure holds, the
// watcher's once for the one bucket it reads, and the helper the listener's opener interface
// hides.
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
	found, _ := linttest.Diagnostics(t, filepath.Join(analysistest.TestData(), "rules"), newAnalyzer(list, testRoots), "github.com/sjawhar/envoy/...")
	return found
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
		testListener+` cmd/listener/main.go:29: storesites: `+testListener+` twice calls `+streamInfo+` on T [INFO], which internal/storesites/sites.json does not list: add {"package":"`+testListener+`","function":"twice","call":"`+streamInfo+`","store":"T","ordinal":1,`)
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
		testDispatch+` [`+testDispatch+`.test] cmd/dispatch/main.go:1`+bus,
		testDispatch+` cmd/dispatch/main.go:1`+bus,
		testListener+` cmd/listener/main.go:1: storesites: internal/storesites/sites.json lists `+testListener+` gone `+streamInfo+` T #0, and no call of `+testListener+` matches it any more`,
		testListener+` cmd/listener/main.go:1`+bus,
	)
}

// A helper's own call, whose store is its parameter, is no site: the helper's call is, with the
// store its argument folds to.
func TestAHelpersOwnCallIsNoSite(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Call == ensure })
	linttest.Expect(t, diagnostics(t, list),
		testListener+` cmd/listener/main.go:20: storesites: `+testListener+` main calls `+ensure+` on KV_envoy_b [CREATE INFO UPDATE], which internal/storesites/sites.json does not list`)
}

// A call whose store folds to no constant, in a function that is no helper, is reported by each
// root whose closure holds it until the register lists the stores it can take.
func TestAStoreThatFoldsToNoConstantIsReported(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Function == "Watcher.Read" })
	read := ` internal/bus/bus.go:42: storesites: ` + testBus + ` Watcher.Read calls ` + status + ` on a store that folds to no constant [INFO]: list it once for each store it can take`
	linttest.Expect(t, diagnostics(t, list),
		testDispatch+` [`+testDispatch+`.test]`+read,
		testDispatch+read,
		testListener+read,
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
		testListener+` cmd/listener/main.go:28: storesites: `+testListener+` twice calls `+streamInfo+` on T, which sends [INFO], and internal/storesites/sites.json lists [CREATE] for `+testListener+` twice `+streamInfo+` T #0: write the call's verbs`)
}

// The recorder's package is skipped by its path: its call is no site, and an entry naming it is
// stale.
func TestTheRecorderPackageIsSkipped(t *testing.T) {
	t.Parallel()
	recorded := ` cmd/listener/main.go:1: storesites: internal/storesites/sites.json lists ` + recorder + ` Record ` + streamInfo + ` RECORDED #0`
	list := listed()
	list.Sites = append(list.Sites, site(recorder, "Record", streamInfo, "RECORDED", 0, register.VerbInfo))
	linttest.Expect(t, diagnostics(t, list), testListener+recorded)
}

// A run built with a tag judges the files a build with no tag selects alone: the site of a file
// only the tag compiles is no site.
func TestAFileOnlyATaggedBuildSelectsIsNotJudged(t *testing.T) {
	// Not parallel: it sets GOFLAGS, which the package loader passes to go list (t.Setenv).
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
		testListener+` cmd/listener/main.go:14: storesites: `+opened+` reaches (github.com/sjawhar/envoy/internal/bus.Opener).Open, which takes its store from its parameter 0, and the rule follows no call through it: list {"call":"`+opened+`","param":0,"names":"bucket","verbs":["INFO"]} among the helpers of internal/storesites/sites.json`)
}

// Each call of a helper the register lists is a site, with the store of its parameter.
func TestARegisterHelperMakesItsCallsSites(t *testing.T) {
	t.Parallel()
	list := without(listed(), func(s register.Site) bool { return s.Call == opened })
	linttest.Expect(t, diagnostics(t, list),
		testListener+` cmd/listener/main.go:22: storesites: `+testListener+` main calls `+opened+` on KV_envoy_o [INFO], which internal/storesites/sites.json does not list`)
}

// Each package the rule reads by its path is a package of the module: the two roots, whose passes
// judge it. Were one moved, the rule would judge nothing and pass.
func TestEveryRootIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, roots...)
}
