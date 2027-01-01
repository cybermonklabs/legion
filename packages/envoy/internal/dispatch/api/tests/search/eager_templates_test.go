//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var (
	walkTwinBaseUsers = []string{
		"TestAColdGraphsWalkEndsAtItsShare",
		"TestASearchThatLosesItsTransactionToAnItemAnswersByKeywords",
		"TestATimedOutItemRunsOnTheFirstHelper",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultAfterADelete",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	walkTwinHiddenUsers = []string{
		"TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultAfterADelete",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	filteredBaseUsers = []string{
		"TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss",
		"TestAFilteredSearchsMarksTellNothingOfAStatusCommentsHiddenLines",
		"TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead",
		"TestAPrivateProjectsRowsChangeTheFilteredSearchMarksOfItsOwner",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestFilteredFallbackCannotRefreshItsAllowance",
		"TestFilteredPassAndExactReadTimeoutsRecover",
		"TestFilteredSearchAdmissionCoversBothKindsAndReleases",
		"TestFilteredSliceUsesRemainingDeadlineShare",
		"TestFilteredSlicesShareOnePreparationPass",
		"TestHiddenRowsNearestTheQueryMoveNoPlaceOfAJoinedList",
		"TestItemsThatAreNotLiveTakeNoneOfTheFilteredPasssRows",
		"TestTheFilteredPassFindsAnAuthorsItemsByTheAuthorInItsIndex",
		"TestTheFilteredPassReadsOneEntryPastItsRowLimit",
		"TestTheFilteredPassVisitsNoItemOfAnotherProject",
	}
	keptBaseUsers = []string{
		"TestAFilterIsReadFromItsItemsUpToTheWalksBreakEven",
		"TestAFilterPastTheBoundReadsNoVectorOfItsItems",
		"TestAFilterThatKeepsFewItemsReadsThoseItemsAlone",
		"TestAFiltersItemsPastTheRowLimitAnswerTheNearest",
		"TestAListIsWholeFromWhicheverSetItStarts",
		"TestAListLeavesTheWalkAfterItTimeAndThePlannersSettings",
		"TestAListThatPassesItsBoundLeavesAColdGraphItsWalk",
		"TestAReadOfAFiltersItemsThatTimesOutLeavesTheArmComplete",
		"TestASearchForABareNumberReadsAFiltersItemsAlone",
		"TestItemsAReaderMayNotReadMoveNoBoundOfTheirSearch",
		"TestTheItemsOfAnAuthorOfNearlyAllAreReadInTheirProjectAlone",
		"TestTheReadOfAFiltersItemsVisitsNoItemOfAnotherProject",
		"TestTheRecordNamesOneListWithItsOwnTime",
		"TestWorkBeforeAColdGraphsWalkTakesNoneOfItsTime",
	}
	readerCostUsers = []string{
		"TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt",
		"TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForItOnTheOneKeywordList",
	}
	cutReadsCorpusUsers = []string{
		"TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail",
		"TestASearchAtACutTakesTheTimeOfItsWordsFromItsBound",
		"TestASearchAtACutWalksNoVectorIndex",
		"TestASearchAtACutWhoseWordsRunOutOfTimeRecordsItsShape",
		"TestTheComparisonOfOneProjectReadsNoTextOfAnother",
		"TestTheRankingAtACutReadsNoVersionOfAnotherKindOrProject",
	}
	hiddenRowsBaseUsers = []string{
		"TestAHiddenProjectMovesNoCheckOfAListedProject",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswers",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped",
		"TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone",
	}
	hiddenRowsVectorUsers = []string{
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswers",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped",
	}
	searchResultsUsers = []string{
		"TestJoinedMeaningPlansKeepOwnerLookupsBounded",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForAsks",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForComments",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForDocuments",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForKeywords",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForMessages",
	}
)

type madeTemplate struct {
	filled storetest.Filled
	users  []string
}

func eagerTemplates() []storetest.Filled {
	if !flag.Parsed() {
		flag.Parse()
	}
	base := filledInMain(walkTwinBaseFilled)
	hidden := filledInMain(func(t testing.TB) storetest.Filled { return walkTwinHiddenFilled(t, base) })
	filtered := filledInMain(filteredBaseFilled)
	kept := filledInMain(keptBaseFilled)
	readerCost := filledInMain(readerCostFilled)
	return selectedTemplates([]madeTemplate{{base, walkTwinBaseUsers}, {hidden, walkTwinHiddenUsers}, {filtered, filteredBaseUsers}, {kept, keptBaseUsers}, {readerCost, readerCostUsers}})
}

func besideTemplates() []storetest.Filled {
	if !flag.Parsed() {
		flag.Parse()
	}
	cutReads := filledInMain(func(t testing.TB) storetest.Filled {
		return cutReadsCorpusFilled(t, cutReadsCounts, cutReadsCorpusOptions{})
	})
	hiddenRows := filledInMain(hiddenRowsBaseFilled)
	hiddenRowsVector := filledInMain(func(t testing.TB) storetest.Filled { return hiddenRowsVectorBaseFilled(t, hiddenRows) })
	searchResults := filledInMain(searchResultsFilled)
	return selectedTemplates([]madeTemplate{{cutReads, cutReadsCorpusUsers}, {hiddenRows, hiddenRowsBaseUsers}, {hiddenRowsVector, hiddenRowsVectorUsers}, {searchResults, searchResultsUsers}})
}

func selectedTemplates(templates []madeTemplate) []storetest.Filled {
	var made []storetest.Filled
	for _, template := range templates {
		if slices.ContainsFunc(template.users, selectedTopLevel) {
			made = append(made, template.filled)
		}
	}
	return made
}

func requireEagerUser(t testing.TB, users []string) {
	t.Helper()
	if _, filling := t.(*fillTB); filling {
		return
	}
	if top, _, _ := strings.Cut(t.Name(), "/"); !slices.Contains(users, top) {
		t.Fatalf("%s opens a template the binary makes only for the tests named beside it in eager_templates_test.go: name %s there", top, top)
	}
}

func selectedTopLevel(name string) bool {
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	if shard, listed := shardTests(); listed && !shard[name] {
		return false
	}
	if run := flag.Lookup("test.run").Value.String(); run != "" && !slices.ContainsFunc(testNamePatterns(run), func(elements []string) bool {
		return nameMatches(elements[0], name)
	}) {
		return false
	}
	skip := flag.Lookup("test.skip").Value.String()
	return skip == "" || !slices.ContainsFunc(testNamePatterns(skip), func(elements []string) bool {
		return len(elements) == 1 && nameMatches(elements[0], name)
	})
}

var shardTests = sync.OnceValues(func() (map[string]bool, bool) {
	path := os.Getenv("GO_TEST_SHARD_TESTS")
	if path == "" {
		return nil, false
	}
	listed, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: read this shard's tests from %s: %v; the binary makes the templates of every test the flags select, in any shard\n", path, err)
		return nil, false
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(listed)) {
		names[name] = true
	}
	return names, true
})

func testNamePatterns(pattern string) [][]string {
	var alternatives [][]string
	var elements []string
	brackets, parentheses := 0, 0
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '[':
			brackets++
		case ']':
			brackets = max(brackets-1, 0)
		case '(':
			if brackets == 0 {
				parentheses++
			}
		case ')':
			if brackets == 0 {
				parentheses--
			}
		case '\\':
			i++
		case '/', '|':
			if brackets == 0 && parentheses == 0 {
				elements = append(elements, pattern[:i])
				if pattern[i] == '|' {
					alternatives, elements = append(alternatives, elements), nil
				}
				pattern, i = pattern[i+1:], 0
				continue
			}
		}
		i++
	}
	return append(alternatives, append(elements, pattern))
}

func nameMatches(pattern, name string) bool {
	matched, err := regexp.MatchString(pattern, name)
	return err == nil && matched
}

func filledInMain(filled func(testing.TB) storetest.Filled) storetest.Filled {
	tb := new(fillTB)
	made := filled(tb)
	tb.name = fmt.Sprintf("the Fill of template %q", made.Key)
	fill := made.Fill
	made.Fill = func(ctx context.Context, database *store.Store) error {
		return tb.run(func() error { return fill(ctx, database) })
	}
	return made
}

type fillTB struct {
	testing.TB
	name string

	mu       sync.Mutex
	ctx      context.Context
	cleanups []func()
	failed   bool
	failures []string
	log      bytes.Buffer
}

func (f *fillTB) run(fill func() error) error {
	ctx, cancel := context.WithCancel(context.Background())
	f.mu.Lock()
	f.ctx = ctx
	f.mu.Unlock()
	var err error
	onGoroutine(func() { err = fill() })
	cancel()
	for cleanup := f.lastCleanup(); cleanup != nil; cleanup = f.lastCleanup() {
		onGoroutine(cleanup)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil && !f.failed {
		return nil
	}
	fmt.Fprintf(os.Stderr, "dispatch api tests: %s failed; it logged:\n%s", f.name, f.log.Bytes())
	if f.failed {
		err = errors.Join(err, fmt.Errorf("%s failed: %s", f.name, strings.Join(f.failures, "; ")))
	}
	return err
}

func onGoroutine(body func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		body()
	}()
	<-done
}

func (f *fillTB) lastCleanup() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cleanups) == 0 {
		return nil
	}
	last := f.cleanups[len(f.cleanups)-1]
	f.cleanups = f.cleanups[:len(f.cleanups)-1]
	return last
}

func (f *fillTB) write(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.WriteString(strings.TrimSuffix(text, "\n") + "\n")
}

func (f *fillTB) failWith(text string) {
	f.write(text)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
	f.failures = append(f.failures, strings.TrimSuffix(text, "\n"))
}

func (f *fillTB) Name() string { return f.name }
func (f *fillTB) Helper()      {}

func (f *fillTB) Context() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ctx
}

func (f *fillTB) Cleanup(cleanup func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanups = append(f.cleanups, cleanup)
}

func (f *fillTB) Log(args ...any)                 { f.write(fmt.Sprintln(args...)) }
func (f *fillTB) Logf(format string, args ...any) { f.write(fmt.Sprintf(format, args...)) }
func (f *fillTB) Attr(key, value string)          { f.Logf("%s: %s", key, value) }
func (f *fillTB) Output() io.Writer               { return fillOutput{f} }

func (f *fillTB) Error(args ...any)                 { f.failWith(fmt.Sprintln(args...)) }
func (f *fillTB) Errorf(format string, args ...any) { f.failWith(fmt.Sprintf(format, args...)) }

func (f *fillTB) Fail() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
}

func (f *fillTB) FailNow() {
	f.Fail()
	runtime.Goexit()
}

func (f *fillTB) Failed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

func (f *fillTB) Fatal(args ...any) {
	f.Error(args...)
	f.FailNow()
}

func (f *fillTB) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	f.FailNow()
}

func (f *fillTB) Skip(args ...any) {
	f.Fatal(append([]any{"a template's Fill cannot skip:"}, args...)...)
}
func (f *fillTB) Skipf(format string, args ...any) {
	f.Fatalf("a template's Fill cannot skip: "+format, args...)
}
func (f *fillTB) SkipNow()      { f.Fatal("a template's Fill cannot skip") }
func (f *fillTB) Skipped() bool { return false }

func (f *fillTB) Setenv(key, _ string) {
	f.Fatalf("a template's Fill cannot set %s: the environment is every test's", key)
}

func (f *fillTB) Chdir(dir string) {
	f.Fatalf("a template's Fill cannot change the working directory to %s: it is every test's", dir)
}

func (f *fillTB) TempDir() string {
	dir, err := os.MkdirTemp("", "dispatch-api-fill-")
	if err != nil {
		f.Fatalf("make a temporary directory: %v", err)
	}
	f.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			f.Errorf("remove the temporary directory %s: %v", dir, err)
		}
	})
	return dir
}

func (f *fillTB) ArtifactDir() string { return f.TempDir() }

type fillOutput struct{ tb *fillTB }

func (o fillOutput) Write(p []byte) (int, error) {
	o.tb.mu.Lock()
	defer o.tb.mu.Unlock()
	return o.tb.log.Write(p)
}
