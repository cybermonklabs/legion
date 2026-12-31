//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	givenFileEnv     = "EDIT_TIME_GIVEN"
	givenEdits       = 8
	givenWordInACell = "word-in-a-cell"
	givenRow         = "row"
	givenOutside     = "word-outside-the-table"
)

var (
	namedIssue        = regexp.MustCompile(`dispatch://([A-Z]+)-([0-9]+)`)
	servedRequirement = regexp.MustCompile(`serves="dispatch://([A-Z]+-[0-9]+)/spec#b-([^"]+)"`)
)

func (s *editServer) namedIssues(t *testing.T, markdown string) int {
	t.Helper()
	named := make(map[string]map[int]bool)
	for _, match := range namedIssue.FindAllStringSubmatch(markdown, -1) {
		number, err := strconv.Atoi(match[2])
		if err != nil {
			t.Fatalf("read an issue's number: %v", err)
		}
		if named[match[1]] == nil {
			named[match[1]] = make(map[int]bool)
		}
		named[match[1]][number] = true
	}
	specs := make(map[string]string)
	written := make(map[string]bool)
	for _, match := range servedRequirement.FindAllStringSubmatch(markdown, -1) {
		if !written[match[2]] {
			written[match[2]] = true
			specs[match[1]] += fmt.Sprintf(":::requirement{#%s}\nA requirement that the document serves.\n:::\n\n", match[2])
		}
	}
	created := 0
	for project, numbers := range named {
		apitest.SeedExec(t, s.database, "a named project", `insert into projects (key, name, default_assignee) values ($1, 'Named', 'alice') on conflict do nothing`, project)
		for _, number := range slices.Sorted(maps.Keys(numbers)) {
			apitest.SeedExec(t, s.database, "the number of a named issue", `update projects set next_number = $2 where key = $1`, project, number)
			response := apitest.DispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": fmt.Sprintf("Named issue %d", number), "spec": "An issue that the document names.\n\n" + specs[fmt.Sprintf("%s-%d", project, number)], "force": true,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create a named issue: status=%d body=%s", response.Code, response.Body.String())
			}
			created++
		}
	}
	return created
}

func (s *editServer) uploadOnItsIssue(t *testing.T, markdown string) editedDocument {
	t.Helper()
	served := servedRequirement.FindStringSubmatch(markdown)
	if served == nil {
		return s.upload(t, measuredDocument, markdown)
	}
	return editedDocument{issue: served[1], id: testserver.UploadIssueDocument(t, s.handler, served[1], measuredDocument, markdown).ID}
}

func givenDocument(t *testing.T, history, markdown string) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "a given document: " + history, Fill: func(_ context.Context, database *store.Store) error {
		start := time.Now()
		server := newEditServer(t, database, nil)
		issues := server.namedIssues(t, markdown)
		server.uploadWarmUp(t)
		document := server.uploadOnItsIssue(t, markdown)
		server.index(t)
		if history == "grown" {
			server.replaceStored(t, document, grownState(t, server.stored(t, document), grownStateBytes))
			server.index(t)
		}
		var links int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from block_refs where artifact_id = $1`, document.id).Scan(&links); err != nil {
			t.Fatalf("count the references of the document's blocks: %v", err)
		}
		tree := treeOf(t, decodedState(t, server.stored(t, document)))
		fmt.Printf("GIVEN-SHAPE history=%s stored=%d markdown=%d blocks=%d named-issues=%d block-references=%d took=%.1fs\n", history,
			server.storedBytes(t, document), len(markdownOf(t, tree)), len(tree.Children), issues, links, time.Since(start).Seconds())
		server.stop()
		return nil
	}}
}

func givenPlaces(t *testing.T, state []byte) (cells editPlaces, outside []editPlace) {
	t.Helper()
	tree := treeOf(t, decodedState(t, state))
	markdown := markdownOf(t, tree)
	var table *pmdoc.Node
	for _, block := range tree.Children {
		if block.Type == "table" && (table == nil || len(block.Children) > len(table.Children)) {
			table = block
		}
		outside = appendPlace(outside, givenEdits, markdown, block, true)
	}
	if table == nil || len(outside) == 0 {
		t.Fatalf("the document has %d places outside its table", len(outside))
	}
	cells = rowPlaces(t, markdown, table)
	fmt.Printf("GIVEN-PLACES rows=%d columns=%d cells=%d outside=%d\n", len(table.Children)-1, cells.columns, len(cells.change), len(outside))
	return cells, outside
}

func givenEdit(t *testing.T, operation string, number int, cells editPlaces, outside []editPlace) (op model.EditOp, place editPlace, first bool) {
	t.Helper()
	places := cells.change
	if operation == givenOutside {
		places = outside
	}
	if len(places) == 0 {
		t.Fatalf("the document has no place for %s", operation)
	}
	place = places[(number-1)%len(places)]
	if operation != givenRow {
		return model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " again"}, place, number <= len(places)
	}
	row := slices.Repeat([]string{"open"}, cells.columns)
	row[0], row[cells.columns-1] = fmt.Sprintf("Added %05d", number), editWords(number, 200)
	return model.EditOp{Op: "insert", After: place.phrase, Markdown: "| " + strings.Join(row, " | ") + " |"}, place, number <= len(places)
}

//nolint:paralleltest // it times the work of the whole process, which a test beside it would change.
func TestEditsOfAGivenDocument(t *testing.T) {
	if servesEditPage(t) {
		return
	}
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skipf("%s names no file", givenFileEnv)
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatalf("read the given document: %v", err)
	}
	runs, err := strconv.Atoi(os.Getenv(editTimeRunsEnv))
	if err != nil || runs < 1 {
		t.Fatalf("%s names no number of runs", editTimeRunsEnv)
	}
	for _, history := range []string{"uploaded", "grown"} {
		filled := givenDocument(t, history, string(text))
		for _, operation := range []string{givenWordInACell, givenRow, givenOutside} {
			for _, situation := range []string{situationNone, situationPage} {
				name := fmt.Sprintf("history=%s operation=%s situation=%s", history, operation, situation)
				var holds, requests [givenEdits][]time.Duration
				for run := 1; run <= runs+1; run++ {
					t.Run(fmt.Sprintf("%s/%s/%s/%d", history, operation, situation, run), func(t *testing.T) {
						rig := newEditRig(t, storetest.OpenFilled(t, filled))
						warmUp(t, rig, rig.named(t, warmUpDocument))
						document := rig.named(t, measuredDocument)
						cells, outside := givenPlaces(t, rig.stored(t, document))
						if situation == situationPage {
							defer rig.openPage(t, document)()
						}
						profiled := run > runs
						if profiled {
							profile, err := os.Create(filepath.Join(os.Getenv(editTimeProfileEnv), fmt.Sprintf("given-%s-%s-%s.pprof", history, operation, situation)))
							if err != nil {
								t.Fatalf("make the profile: %v", err)
							}
							defer profile.Close()
							if err := pprof.StartCPUProfile(profile); err != nil {
								t.Fatalf("start the profile: %v", err)
							}
							defer pprof.StopCPUProfile()
						}
						for number := 1; number <= givenEdits; number++ {
							op, place, first := givenEdit(t, operation, number, cells, outside)
							edit := editRequest{ops: []model.EditOp{op}}
							if first {
								edit.guard = rig.guard(t, document, place)
							}
							stored := rig.storedBytes(t, document)
							timed := rig.edit(t, document, edit)
							var database time.Duration
							statements := 0
							for _, statement := range timed.statements {
								if statement.own && statement.phase == underTheLock {
									database += statement.took
									statements++
								}
							}
							fmt.Printf("GIVEN %s run=%d edit=%d profiled=%t stored=%d hold=%.3f database=%.3f request=%.3f statements=%d rendered-under-the-lock=%d decoded-under-the-lock=%d\n",
								name, run, number, profiled, stored, timed.hold.Seconds(), database.Seconds(), timed.request.Seconds(), statements,
								timed.bytes(workRender, underTheLock), timed.bytes(workDecode, underTheLock))
							if !profiled {
								holds[number-1], requests[number-1] = append(holds[number-1], timed.hold), append(requests[number-1], timed.request)
							}
						}
					})
				}
				for number := range givenEdits {
					if len(holds[number]) > 0 {
						fmt.Printf("GIVEN-MEDIAN %s edit=%d hold=%.3f request=%.3f\n", name, number+1, medianSeconds(holds[number]), medianSeconds(requests[number]))
					}
				}
			}
		}
	}
}
