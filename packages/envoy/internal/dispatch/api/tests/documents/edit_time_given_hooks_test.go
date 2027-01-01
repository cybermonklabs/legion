//go:build !race && testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
	givenSpecEnv     = "EDIT_TIME_GIVEN_SPEC"
	givenShortEnv    = "EDIT_TIME_GIVEN_SHORT"
	givenEdits       = 8
	givenWordInACell = "word-in-a-cell"
	givenCells       = "word-in-each-of-five-cells"
	givenRow         = "row"
	givenOutside     = "word-outside-the-table"
	givenLongest     = "word-in-the-longest-paragraph"
	givenMany        = "many-"
	givenShortest    = "shortest-"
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
			if fmt.Sprintf("%s-%d", project, number) == os.Getenv(givenSpecEnv) {
				continue
			}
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

func (s *editServer) given(t *testing.T) editedDocument {
	t.Helper()
	var document editedDocument
	if err := s.database.Pool.QueryRow(context.Background(), `select a.issue_key, a.id from artifacts a join issues i on i.key = a.issue_key
		where a.name = $1 or a.is_primary and i.title = $1`, measuredDocument).Scan(&document.issue, &document.id); err != nil {
		t.Fatalf("find the given document: %v", err)
	}
	return document
}

func (s *editServer) uploadOnItsIssue(t *testing.T, markdown string) editedDocument {
	t.Helper()
	if key := os.Getenv(givenSpecEnv); key != "" {
		project, number, _ := strings.Cut(key, "-")
		apitest.SeedExec(t, s.database, "the project of the given spec", `insert into projects (key, name, default_assignee) values ($1, 'Named', 'alice') on conflict do nothing`, project)
		apitest.SeedExec(t, s.database, "the number of the given spec's issue", `update projects set next_number = $2::text::integer where key = $1`, project, number)
		response := apitest.DispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": measuredDocument, "spec": markdown, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue of the given spec: status=%d body=%s", response.Code, response.Body.String())
		}
		return s.given(t)
	}
	served := servedRequirement.FindStringSubmatch(markdown)
	if served == nil {
		return s.upload(t, measuredDocument, markdown)
	}
	return editedDocument{issue: served[1], id: testserver.UploadIssueDocument(t, s.handler, served[1], measuredDocument, markdown).ID}
}

func givenDocument(t *testing.T, history, markdown string) storetest.Filled {
	t.Helper()
	return givenDocumentOf(t, history, history, markdown)
}

func givenDocumentOf(t *testing.T, name, history, markdown string) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "a given document: " + name, Fill: func(_ context.Context, database *store.Store) error {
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
		fmt.Printf("GIVEN-SHAPE history=%q stored=%d markdown=%d blocks=%d named-issues=%d block-references=%d took=%.1fs\n", history,
			server.storedBytes(t, document), len(markdownOf(t, tree)), len(tree.Children), issues, links, time.Since(start).Seconds())
		server.stop()
		return nil
	}}
}

type givenPlacesOf struct {
	cells                  editPlaces
	outside, longest, many []editPlace
	shortest               []editPlace
}

func manyPlaces(markdown string, tree *pmdoc.Node, wanted, order int) (places []editPlace) {
	var texts []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" {
			texts = append(texts, plainTextOf(node))
		}
		return true
	})
	slices.SortStableFunc(texts, func(a, b string) int { return order * (len(b) - len(a)) })
	for _, text := range texts {
		fields := strings.Fields(text)
	paragraph:
		for words := 6; words >= 3; words-- {
			for first := 0; first+words <= len(fields); first++ {
				if phrase := strings.Join(fields[first:first+words], " "); strings.Contains(text, phrase) && strings.Count(markdown, phrase) == 1 {
					places = append(places, editPlace{phrase: phrase, text: text})
					break paragraph
				}
			}
		}
		if len(places) == wanted {
			break
		}
	}
	return places
}

func givenPlaces(t *testing.T, state []byte) (places givenPlacesOf) {
	t.Helper()
	tree := treeOf(t, decodedState(t, state))
	markdown := markdownOf(t, tree)
	var table *pmdoc.Node
	longest := 0
	for _, block := range tree.Children {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type == "table" {
				if table == nil || len(node.Children) > len(table.Children) {
					table = node
				}
				return false
			}
			places.outside = appendPlace(places.outside, givenEdits, markdown, node, true)
			if length := len(plainTextOf(node)); node.Type == "paragraph" && length > longest {
				if place := appendPlace(nil, 1, markdown, node, true); len(place) == 1 {
					places.longest, longest = place, length
				}
			}
			return true
		})
	}
	if table == nil || len(places.outside) == 0 {
		t.Fatalf("the document has %d places outside its table", len(places.outside))
	}
	places.cells = rowPlaces(t, markdown, table)
	places.many, places.shortest = manyPlaces(markdown, tree, 71, 1), manyPlaces(markdown, tree, 71, -1)
	fmt.Printf("GIVEN-PLACES rows=%d columns=%d cells=%d outside=%d longest-paragraph=%d many=%d many-longest=%d many-shortest=%d shortest=%d shortest-longest=%d\n", len(table.Children)-1, places.cells.columns, len(places.cells.change), len(places.outside), longest,
		len(places.many), len(places.many[0].text), len(places.many[len(places.many)-1].text),
		len(places.shortest), len(places.shortest[len(places.shortest)-1].text))
	return places
}

func givenEdit(t *testing.T, operation string, number int, given givenPlacesOf) (ops []model.EditOp, place editPlace, first bool) {
	t.Helper()
	places := given.cells.change
	from := given.many
	size, batch := strings.CutPrefix(operation, givenMany)
	if !batch {
		size, batch = strings.CutPrefix(operation, givenShortest)
		from = given.shortest
	}
	if batch {
		count, err := strconv.Atoi(size)
		if err != nil || count > len(from) {
			t.Fatalf("%s wants more places than the %d of the document", operation, len(from))
		}
		for _, place := range from[:count] {
			ops = append(ops, model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " again"})
		}
		return ops, editPlace{}, false
	}
	switch operation {
	case givenOutside:
		places = given.outside
	case givenLongest:
		places = given.longest
	}
	if len(places) == 0 {
		t.Fatalf("the document has no place for %s", operation)
	}
	place = places[(number-1)%len(places)]
	if operation != givenRow {
		count := 1
		if operation == givenCells {
			count = min(5, len(places))
		}
		for cell := range count {
			phrase := places[(number-1+cell)%len(places)].phrase
			ops = append(ops, model.EditOp{Op: "replace", Find: phrase, With: phrase + " again"})
		}
		return ops, place, count == 1 && number <= len(places)
	}
	row := slices.Repeat([]string{"open"}, given.cells.columns)
	row[0], row[given.cells.columns-1] = fmt.Sprintf("Added %05d", number), editWords(number, 200)
	return []model.EditOp{{Op: "insert", After: place.phrase, Markdown: "| " + strings.Join(row, " | ") + " |"}}, place, number <= len(places)
}

//nolint:paralleltest // it times the work of the whole process, which a test beside it would change.
func (s *editServer) logPosition(t *testing.T) (position int64) {
	t.Helper()
	if err := s.database.Pool.QueryRow(context.Background(), `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`).Scan(&position); err != nil {
		t.Fatalf("read the position of the database's log: %v", err)
	}
	return position
}

func printSlowestStatements(name string, run, number int, statements []editStatement) {
	type numbered struct {
		editStatement
		at int
	}
	var own []numbered
	for _, statement := range statements {
		if statement.own && statement.phase == underTheLock {
			own = append(own, numbered{statement, len(own) + 1})
		}
	}
	slices.SortStableFunc(own, func(a, b numbered) int { return int(b.took - a.took) })
	for _, statement := range own[:min(12, len(own))] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		fmt.Printf("GIVEN-STATEMENT %s run=%d edit=%d at=%d took=%.1fms sql=%s\n", name, run, number, statement.at, float64(statement.took.Microseconds())/1000, sql[:min(110, len(sql))])
	}
}

const realChangeMark = "\n<<<THE REAL CHANGE>>>\n"

var refusedOperation = regexp.MustCompile(`operation (\d+)`)

func (r *editRig) tryHoldingTheDocument(t *testing.T, document editedDocument, ops []model.EditOp) (timedEdit, error) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": ops, "summary": "The real change", "precondition": apitest.UploadBase(t, r.handler, document.id),
	}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	trace := &editTrace{lockKey: store.IssueOwner(document.issue).LockKey(), phase: beforeTheLock}
	if !r.tracer.current.CompareAndSwap(nil, trace) {
		return timedEdit{}, errors.New("another edit is timed")
	}
	defer r.tracer.current.Store(nil)
	response := httptest.NewRecorder()
	start := time.Now()
	r.handler.ServeHTTP(response, request.WithContext(context.WithValue(context.Background(), editRequestKey{}, trace)))
	took := time.Since(start)
	if response.Code != http.StatusOK {
		return timedEdit{request: took}, fmt.Errorf("answered %d: %s", response.Code, response.Body.String())
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return timedEdit{hold: trace.committed.Sub(trace.granted), request: took, statements: trace.statements, work: trace.work}, nil
}

func timeTheRealChange(t *testing.T, document, changes string) {
	var batches map[string][]model.EditOp
	if err := json.Unmarshal([]byte(changes), &batches); err != nil {
		t.Fatalf("read the operations: %v", err)
	}
	filled := givenDocument(t, "uploaded", document)
	for _, batch := range slices.Sorted(maps.Keys(batches)) {
		ops, refused := batches[batch], 0
		for run := 1; run <= 2; run++ {
			t.Run(fmt.Sprintf("%s/%d", batch, run), func(t *testing.T) {
				rig := newEditRig(t, storetest.OpenFilled(t, filled))
				warmUp(t, rig, rig.named(t, warmUpDocument))
				spec := rig.given(t)
				if _, err := rig.database.Pool.Exec(context.Background(), "vacuum (analyze)"); err != nil {
					t.Fatalf("vacuum before the edit: %v", err)
				}
				if run == 2 {
					profile, err := os.Create(filepath.Join(os.Getenv(editTimeProfileEnv), "given-real-"+batch+".pprof"))
					if err != nil {
						t.Fatalf("make the profile: %v", err)
					}
					defer profile.Close()
					if err := pprof.StartCPUProfile(profile); err != nil {
						t.Fatalf("start the profile: %v", err)
					}
					defer pprof.StopCPUProfile()
				}
				for {
					timed, err := rig.tryHoldingTheDocument(t, spec, ops)
					if err != nil {
						named := refusedOperation.FindStringSubmatch(err.Error())
						if named == nil || refused == 60 {
							t.Fatalf("after %d refused operations: %.400s", refused, err)
						}
						at, err := strconv.Atoi(named[1])
						if err != nil || at >= len(ops) {
							t.Fatalf("a refusal names operation %s of %d", named[1], len(ops))
						}
						ops = slices.Delete(slices.Clone(ops), at, at+1)
						refused++
						continue
					}
					var database time.Duration
					statements, found := 0, 0
					for _, statement := range timed.statements {
						if statement.own && statement.phase == underTheLock {
							database += statement.took
							statements++
						}
					}
					for _, op := range ops {
						found += len(op.Find)
					}
					fmt.Printf("GIVEN-REAL batch=%s run=%d operations=%d refused=%d found-bytes=%d hold=%.3f database=%.3f request=%.3f statements=%d rendered-under-the-lock=%d decoded-under-the-lock=%d\n",
						batch, run, len(ops), refused, found, timed.hold.Seconds(), database.Seconds(), timed.request.Seconds(), statements,
						timed.bytes(workRender, underTheLock), timed.bytes(workDecode, underTheLock))
					return
				}
			})
		}
	}
}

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
	if document, changes, real := strings.Cut(string(text), realChangeMark); real {
		timeTheRealChange(t, document, changes)
		return
	}
	runs, err := strconv.Atoi(os.Getenv(editTimeRunsEnv))
	if err != nil || runs < 1 {
		t.Fatalf("%s names no number of runs", editTimeRunsEnv)
	}
	histories, situations, edits := []string{"uploaded", "grown"}, []string{situationNone, situationPage}, givenEdits
	if os.Getenv(givenShortEnv) != "" {
		histories, situations, edits = histories[:1], situations[:1], 2
	}
	operations := []string{givenWordInACell, givenCells, givenRow, givenOutside, givenLongest}
	if os.Getenv(givenShortEnv) == "many" {
		operations, edits = []string{givenMany + "1", givenMany + "10", givenMany + "35", givenMany + "71"}, 1
	}
	if os.Getenv(givenShortEnv) == "shortest" {
		operations, edits = []string{givenShortest + "10", givenShortest + "71"}, 1
	}
	turns := os.Getenv(givenShortEnv) == "turns"
	if turns {
		operations = []string{givenOutside, givenMany + "10", givenMany + "71", givenShortest + "10", givenShortest + "71"}
	}
	oneByOne := os.Getenv(givenShortEnv) == "one"
	if oneByOne {
		histories, operations, edits, turns = []string{"uploaded", "grown"}, []string{givenOutside}, givenEdits, true
	}
	for _, history := range histories {
		filled := givenDocument(t, history, string(text))
		for _, operation := range operations {
			for _, situation := range situations {
				name := fmt.Sprintf("history=%s operation=%s situation=%s", history, operation, situation)
				var holds, requests [givenEdits][]time.Duration
				for run := 1; run <= runs+1; run++ {
					t.Run(fmt.Sprintf("%s/%s/%s/%d", history, operation, situation, run), func(t *testing.T) {
						rig := newEditRig(t, storetest.OpenFilled(t, filled))
						warmUp(t, rig, rig.named(t, warmUpDocument))
						document := rig.given(t)
						places := givenPlaces(t, rig.stored(t, document))
						if situation == situationPage {
							defer rig.openPage(t, document)()
						}
						if turns {
							if _, err := rig.database.Pool.Exec(context.Background(), "vacuum (analyze)"); err != nil {
								t.Fatalf("vacuum before the edits: %v", err)
							}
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
						for number := 1; number <= edits; number++ {
							ops, place, first := givenEdit(t, operation, number, places)
							edit := editRequest{ops: ops}
							if first {
								edit.guard = rig.guard(t, document, place)
							}
							stored := rig.storedBytes(t, document)
							logBefore := rig.logPosition(t)
							if oneByOne {
								at := 0
								report := func(sql string, arguments int, took time.Duration, logged int64) {
									if at++; took >= 2*time.Millisecond || logged >= 8192 {
										sql = strings.Join(strings.Fields(sql), " ")
										fmt.Printf("GIVEN-ONE history=%s run=%d edit=%d at=%d took=%.1fms arguments=%d logged=%d sql=%s\n", history, run, number, at, float64(took.Microseconds())/1000, arguments, logged, sql[:min(170, len(sql))])
									}
								}
								store.OneByOne.Store(&report)
							}
							timed := rig.edit(t, document, edit)
							if oneByOne {
								store.OneByOne.Store(nil)
								var version, size int64
								if err := rig.database.Pool.QueryRow(context.Background(), `select version, octet_length(update) from doc_updates where artifact_id = $1 order by version desc limit 1`, document.id).Scan(&version, &size); err != nil {
									t.Fatalf("read the edit's update: %v", err)
								}
								fmt.Printf("GIVEN-UPDATE history=%s run=%d edit=%d version=%d bytes=%d\n", history, run, number, version, size)
							}
							logged := rig.logPosition(t) - logBefore
							var database time.Duration
							statements := 0
							for _, statement := range timed.statements {
								if statement.own && statement.phase == underTheLock {
									database += statement.took
									statements++
								}
							}
							fmt.Printf("GIVEN %s run=%d edit=%d profiled=%t stored=%d hold=%.3f database=%.3f request=%.3f statements=%d rendered-under-the-lock=%d decoded-under-the-lock=%d logged=%d\n",
								name, run, number, profiled, stored, timed.hold.Seconds(), database.Seconds(), timed.request.Seconds(), statements,
								timed.bytes(workRender, underTheLock), timed.bytes(workDecode, underTheLock), logged)
							if turns {
								printSlowestStatements(name, run, number, timed.statements)
							}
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
