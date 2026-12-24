//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// swapWordIndexDefinition is search_items_search as the head builds it, written as pg_get_indexdef
// writes it.
const swapWordIndexDefinition = "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)"

const swapProject = "SWAPIX"

// TestMeasureTheWordIndexAcrossARollback prints, as INDEX_SWAP_MEASUREMENT JSON lines, the indexes
// of search_items with each one's pg_get_indexdef and oid: on a database the base built, whose word
// index is gin (search) as search_items_search; after a boot of the head's server whose build of
// the search indexes has ended; and after a boot of the base's server on that database, as a
// rollback boots it. It fails only where a phase cannot be reached; the verdict is read from the
// lines.
//
//nolint:paralleltest // it starts one process at a time with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestMeasureTheWordIndexAcrossARollback(t *testing.T) {
	base := openMeasureBase(t)
	current := twoBuildCurrentBeside(t, base)
	builds := twoBuildsOn(t, base, current, soloDatabase(t, base.executable()))
	db := builds.database
	lines := map[string][]searchItemsIndex{}
	emit := func(phase string, indexes []searchItemsIndex, extra map[string]any) {
		t.Helper()
		lines[phase] = indexes
		line := map[string]any{"phase": phase, "base_build": base.commit, "indexes": indexes}
		for key, value := range extra {
			line[key] = value
		}
		emitMeasurement(t, "INDEX_SWAP_MEASUREMENT", line)
	}

	seeding := builds.startPrevious(t, map[string]string{"PGAPPNAME": "index swap base seed"})
	seeding.createProject(t, swapProject, "Rows the word index holds")
	issue, _ := seeding.createIssueIn(t, swapProject, "Swap ledger aurora", "- The swap ledger holds tidewater rows.\n")
	seeding.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]string{"body": "A comment holding aurora and tidewater."}), http.StatusCreated)
	testwait.Until(t, "the base's worker to write the seeded rows into search_items", func() (withOutput[string], bool) {
		var queued, held int64
		if err := db.Pool.QueryRow(testwait.Context(t), `
			select (select count(*) from search_items_queue), (select count(*) from search_items where project_key = $1)`,
			swapProject).Scan(&queued, &held); err != nil {
			t.Fatalf("could not reach the phase: read the queue and search_items: %v", err)
		}
		return readWith(fmt.Sprintf("search_items_queue holds %d rows, search_items %d rows of %s", queued, held, swapProject), seeding.Output), queued == 0 && held >= 3
	})
	seedLines := outputLinesHolding(seeding.Output, "search index")
	seedCommit := defectsServerCommit(t, seeding)
	stop(t, seeding)
	emit("base-database", readSearchItemsIndexes(t, db), map[string]any{
		"base_healthz_commit": seedCommit, "base_index_lines": seedLines,
	})

	// A boot with DISPATCH_MIGRATE_STEP off, its default, migrates and builds the search indexes
	// itself (buildSearchIndexesAtBoot): before it serves where search_items is small, else in the
	// background once it is ready.
	options := builds.options(map[string]string{"PGAPPNAME": "index swap head boot"})
	options.WebDist = lanePage(t)
	head := builds.executable.start(t, builds.databaseURL(t), options)
	waitTwoBuildReady(t, head)
	testwait.Until(t, "the head's boot to end its build of the search indexes", func() (withOutput[string], bool) {
		ready, err := db.SearchIndexesReady(testwait.Context(t))
		if err != nil {
			t.Fatalf("could not reach the phase: read whether the head's search indexes are built: %v", err)
		}
		return readWith(fmt.Sprintf("SearchIndexesReady answers %t", ready), head.Output), ready
	})
	awaitNoIndexBuild(t, "the head's index build to release its lock", db, head.Output, 0)
	afterHead := readSearchItemsIndexes(t, db)
	headCommit := defectsServerCommit(t, head)
	headLines := outputLinesHolding(head.Output, "search index")
	stop(t, head)
	emit("after-head-boot", afterHead, map[string]any{"head_healthz_commit": headCommit, "head_index_lines": headLines})

	rollback := builds.startPrevious(t, map[string]string{"PGAPPNAME": "index swap base rollback"})
	awaitNoIndexBuild(t, "the base's boot to leave no index build running", db, rollback.Output, 5*time.Second)
	afterBase := readSearchItemsIndexes(t, db)
	rollbackCommit := defectsServerCommit(t, rollback)
	rollbackLines := outputLinesHolding(rollback.Output, "search index")
	stop(t, rollback)
	emit("after-base-boot", afterBase, map[string]any{"base_healthz_commit": rollbackCommit, "base_index_lines": rollbackLines})

	var wordIndex string
	var ginOnSearch []string
	for _, index := range afterHead {
		if index.Name == "search_items_search" {
			wordIndex = index.Definition
		}
		if index.Method == "gin" && index.OnSearch {
			ginOnSearch = append(ginOnSearch, index.Name)
		}
	}
	emitMeasurement(t, "INDEX_SWAP_MEASUREMENT", map[string]any{
		"phase":                       "readings",
		"base_build":                  base.commit,
		"head_healthz_commit":         headCommit,
		"word_index_after_head":       wordIndex,
		"word_index_wanted":           swapWordIndexDefinition,
		"word_index_is_wanted":        wordIndex == swapWordIndexDefinition,
		"gin_on_search_after_head":    ginOnSearch,
		"only_gin_on_search_is_word":  slices.Equal(ginOnSearch, []string{"search_items_search"}),
		"base_boot_differences":       swapIndexDifferences(afterHead, afterBase),
		"base_boot_left_set_and_oids": slices.Equal(afterHead, afterBase),
		"base_database_word_index":    swapIndexNamed(lines["base-database"], "search_items_search"),
		"head_boot_differences":       swapIndexDifferences(lines["base-database"], afterHead),
	})
}

func swapIndexNamed(indexes []searchItemsIndex, name string) string {
	for _, index := range indexes {
		if index.Name == name {
			return index.Definition
		}
	}
	return ""
}

// swapIndexDifferences names each index that before and after do not hold alike: by name, its
// oid, its definition or its state.
func swapIndexDifferences(before, after []searchItemsIndex) []string {
	differ := []string{}
	held := map[string]searchItemsIndex{}
	for _, index := range before {
		held[index.Name] = index
	}
	for _, index := range after {
		was, ok := held[index.Name]
		switch {
		case !ok:
			differ = append(differ, fmt.Sprintf("%s added: oid %d, %s", index.Name, index.OID, index.Definition))
		case was != index:
			differ = append(differ, fmt.Sprintf("%s changed: oid %d -> %d, %s -> %s, valid %t -> %t", index.Name, was.OID, index.OID, was.Definition, index.Definition, was.Valid, index.Valid))
		}
		delete(held, index.Name)
	}
	for _, index := range before {
		if _, gone := held[index.Name]; gone {
			differ = append(differ, fmt.Sprintf("%s dropped: oid %d, %s", index.Name, index.OID, index.Definition))
		}
	}
	return differ
}
