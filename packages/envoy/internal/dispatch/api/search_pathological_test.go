package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/insncounttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSavingAPathologicalBodyIsBounded holds the two defects that made saving a pathological body
// quadratic to the work each one does, which a busy machine cannot move.
//
// Postgres's text-search parser rescans a whitespace-free run from every point where letters or
// digits meet an underscore, so a run of `a_` cost time quadratic in its length: 64 KiB of it saved
// in 46 s. search_text (migration 0056) breaks a run after its sixteenth underscore-joined segment.
// The parser's work reaches no count a test can read; its input does. The row's server runs on
// connections whose search_path puts a schema of recording functions ahead of pg_catalog, one for
// each form pg_proc lists of the functions parserFunctionNames names
// (recordPathologicalParserInput). A call that names one of those functions by its bare name, and
// resolves it through the connection's search_path when it is planned, passes the recorder first:
// every save must hand the recorder exactly parserCallsPerSave texts, at least as many characters
// as the text it saved and at most parserCharactersAllowed of that, and no run of more than
// searchTextSegments segments. Beside that, the catalogs assertParserReachedByBareName scans must
// keep no call of the parser. Those two are what the row holds of the parser's input, and all it
// holds. With search_text answering its input unchanged, the 1 KiB document of `a_` hands it a run
// of 507; a trigger that parses the text once more, or once for every so many characters of it,
// makes more calls; one that hands search_vector the text repeated once for every so many of its
// characters hands it more characters. A run joined again after search_text, as the ask-block
// removal of the documents trigger can join one, is held by the row of the change that moves that
// removal ahead of search_text, not by this one: no document here holds an ask block.
//
// A write that reads a fragment's children once for each block it replaces does work that grows
// with the square of the blocks, since each read walks every child of the fragment; so does one
// that inserts a run one block at a time into an element no document holds yet, as the seed's
// quote is, since such an element copies the children it buffers on every insert. Update reads and
// changes a fragment's children through one struct as it writes them, and the row reads each call
// its own writes make (pmdoc.RecordChildEditsForTest): every read of a fragment's children and
// every positional delete and insert, in the order ygo receives them. Each of its two writes of a
// document, the seed and the replacement, must make exactly the positional calls seedChanges and
// replacementChanges name, and as many reads at 5,461 and 21,840 replaced blocks as at 682. A
// write that deletes or inserts the run one block at a time, or reads the quote's children once
// for each block, makes a call for each block. Each of these documents begins with a paragraph
// that names it, which no other test writes (manyBlocksMarker), and the recorder takes the calls
// of that document's writes alone (recordChildEdits). So the tests beside this one, which write
// documents of their own, add no call to its counts, where pmdoc's UpdateWork, which counts the
// items those same calls reach for the whole process, counts theirs too.
//
// The largest save of each ladder is the most a caller can send, or near it: a mebibyte of
// document, contracts.DispatchBlockUnits characters of comment, and a quote of 21,842 blocks beside
// the paragraph that names its document, 65,533 of the 65,536 elements one write may make
// (pmdoc.MaxDocumentElements). Each document's run is a code block's text, which the document
// stores and search indexes whole: written as paragraph text, the larger runs make more elements
// than one write may (TestUploadRefusesADocumentTooLargeToStore). The `a_b*` and `)_` documents
// leave no long run whatever search_text does, so for them the row holds only that each save is
// answered 201 and hands the parser its text.
//
// What no count here holds: a change inside ygo; a change in pmdoc that reaches the fragment around
// that struct, or makes more than one ygo call inside one of its methods, among them the read of
// the whole document a write makes when it would create an element this build may not create yet
// (heldInFragment), which none of these writes makes; a parser call whose name is resolved other
// than through the connection's search_path - by a qualified name, after the search_path changes
// at run time (set_config, SET LOCAL), or as an operator's function - or that is stored in a
// catalog the check does not scan; a parser entry point parserFunctionNames does not name, such as
// the text @@ operators, whose C functions call the parser directly; and a save that costs more CPU
// inside Postgres without making another call or handing the parser another text, more characters
// or a longer run: the counter below reads this process alone.
//
// Beside those counts, "counted saves" holds every save of main's ladders to a growth bound on the
// instructions the save executes, which a loaded machine does not move. A save's window runs from
// just before the handler's ServeHTTP is called to its return, on the test's goroutine, and is
// counted under QEMU's user mode with the insnwin plugin, in a child of this test that
// internal/insncounttest starts (a test that cannot find the counter fails); the collector is
// collected before each window and held off inside it until the window has allocated the helper's
// headroom, and the count is every thread's, so work a save hands to another goroutine is counted
// too.
// growsLinearly reads each ladder as main's check reads its times: the first rung three times
// before the second and three times after, the least of the six kept, and each later rung held to
// growthAllowance times the first per unit of input growth. The largest rung must also exceed the
// first by more than the square root of the input's growth, which a count that does not follow
// the save cannot (checkGrowsWithItsInput). The ladders are main's: documents of `a_`, `a_b*` and
// `)_`, a comment at a thirty-second, a quarter and all of the block bound, and a quote of 2,184,
// 10,922 and 21,844 headings replaced with as many rules, each seed written and its base read
// before the replacement's window opens. In the child the mention sender's claim refreshes run on
// a held clock and the compaction queue is paused with its worker's own word that it waits, so no
// background work runs in a window. A race build's instrumentation would be counted, so a race
// build saves those ladders natively and checks each answer alone; the bound is checked in the
// race-off part api_pathological_counted_test.
//
// Settlement is held off, so no settlement writes a document while a save is read; the test
// server's shutdown settles each document still loaded, after every count is read. A related-terms
// refresh runs on the recorded pool during the first save ("search term statistics refreshed for a
// project the related-item check found without them") and hands the parser nothing today; a
// refresh that called a recorded function during a save would change that save's count and fail
// it. The database, its recorder and the server are this test's own, and it holds no bound on
// time.
func TestSavingAPathologicalBodyIsBounded(t *testing.T) {
	// Not parallel: it writes through another package's test hook (pmdoc.RecordChildEditsForTest),
	// which docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md
	// keeps out of the parallel tests, though its recorder takes only this test's own documents.
	database := storetest.Open(t)
	assertParserReachedByBareName(t, database)
	recorded, parsed := recordPathologicalParserInput(t, database)
	handler, _, deps := newTestServer(t, testServerOptions{settle: time.Hour, store: recorded, mentionRefreshClock: clocktest.Held()})
	issue := createArtifactIssue(t, handler)
	// save runs one save and holds what it handed the parser (parserInput) against the text it
	// saved, read back from the row the save's 201 answer names (savedRow).
	save := func(t *testing.T, what string, write func() savedRow) {
		t.Helper()
		var row savedRow
		input := parsed(func() { row = write() })
		var saved int64
		if err := database.Pool.QueryRow(context.Background(), row.query, row.args...).Scan(&saved); err != nil {
			t.Fatalf("read the length of what %s saved: %v", what, err)
		}
		t.Logf("%s saved %d characters and handed the parser %s", what, saved, input)
		switch {
		case input.calls != parserCallsPerSave:
			t.Fatalf("%s handed the parser %d texts, want %d: search_vector parses the vector's head and its body once each, and a save that reached the parser by no recorded call hands it none this row can read",
				what, input.calls, parserCallsPerSave)
		case input.characters < saved:
			t.Fatalf("%s handed the parser %d characters, fewer than the %d it saved: the text was parsed by a route this row does not read",
				what, input.characters, saved)
		case input.characters > parserCharactersAllowed(saved):
			t.Fatalf("%s handed the parser %d characters, more than the %d allowed for the %d it saved: the parser reads its text once for each time it is handed it",
				what, input.characters, parserCharactersAllowed(saved), saved)
		case input.longest > searchTextSegments:
			t.Fatalf("%s handed the parser a run of %d underscore-joined segments, want at most %d: the text-search parser rescans a run to its end from every segment",
				what, input.longest, searchTextSegments)
		}
	}
	documents := 0
	for _, test := range []struct {
		shape string
		sizes []int
	}{
		{"a_", []int{1 << 10, 64 << 10, 1 << 20}},
		{"a_b*", []int{2 << 10, 128 << 10, 1 << 20}},
		{")_", []int{256, 16 << 10, 256 << 10}},
	} {
		t.Run("document "+test.shape, func(t *testing.T) {
			for _, size := range test.sizes {
				const fence = "```\n"
				body := fence + strings.Repeat(test.shape, (size-2*len(fence)-1)/len(test.shape)) + "\n" + fence
				documents++
				fields := map[string]string{"name": fmt.Sprintf("pathological-%d.md", documents)}
				save(t, fmt.Sprintf("a document of %s of `%s`", sizeText(size), test.shape), func() savedRow {
					response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", fields, "body.md", "text/markdown", []byte(body), "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("upload %s of %q: status=%d body=%.200s", sizeText(size), test.shape, response.Code, response.Body.String())
					}
					return savedDocument(t, response)
				})
			}
		})
	}
	// A comment's whole body is one search_text run, as a document's is, so the same shape is held
	// at the longest block a caller may send, and at a thirty-second and a quarter of it.
	t.Run("comment a_", func(t *testing.T) {
		const shape = "a_"
		for _, size := range []int{contracts.DispatchBlockUnits / 32, contracts.DispatchBlockUnits / 4, contracts.DispatchBlockUnits} {
			body := strings.Repeat(shape, size/len(shape))
			save(t, fmt.Sprintf("a comment of %s of `%s`", sizeText(size), shape), func() savedRow {
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": body,
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("comment of %s of %q: status=%d body=%.200s", sizeText(size), shape, response.Code, response.Body.String())
				}
				return savedComment(t, response)
			})
		}
	})
	// The seed and the replacement each make one run of positional calls, which the row counts with
	// the reads of the fragment's children.
	t.Run("replacing many blocks", func(t *testing.T) {
		const kept, from, to = "> ***\n> ***\n", "> #\n", "> ***\n"
		owner := "/api/v1/issues/" + issue.Key + "/artifacts"
		// firstReads is how many reads each write made at the first size, which it must make at
		// every size.
		firstReads := map[string]int{}
		for _, blocks := range []int{682, 5_461, 21_840} {
			documents++
			name := fmt.Sprintf("many-blocks-%d.md", documents)
			marker := manyBlocksMarker(documents)
			for _, write := range []struct {
				kind, what  string
				body        string
				fields      func() map[string]string
				wantChanges []pmdoc.ChildEdit
			}{
				{
					kind:        "the seed",
					what:        fmt.Sprintf("writing a quote of 2 rules and %d headings into a new document", blocks),
					body:        marker + "\n\n" + kept + strings.Repeat(from, blocks),
					fields:      func() map[string]string { return map[string]string{"name": name} },
					wantChanges: seedChanges(blocks),
				},
				{
					kind: "the replacement",
					what: fmt.Sprintf("replacing the %d headings after its 2 kept rules with as many rules", blocks),
					body: marker + "\n\n" + kept + strings.Repeat(to, blocks),
					fields: func() map[string]string {
						return map[string]string{"name": name, "precondition": encodeUploadBase(t, uploadBaseNamed(t, handler, owner, name))}
					},
					wantChanges: replacementChanges(blocks),
				},
			} {
				fields := write.fields()
				var edits []pmdoc.ChildEdit
				save(t, write.what, func() savedRow {
					var row savedRow
					edits = recordChildEdits(marker, func() {
						response := multipartRequest(t, handler, owner, fields, "body.md", "text/markdown", []byte(write.body), "alice")
						if response.Code != http.StatusCreated {
							t.Fatalf("%s: status=%d body=%.200s", write.what, response.Code, response.Body.String())
						}
						row = savedDocument(t, response)
					})
					return row
				})
				t.Logf("%s made %s", write.what, childEditsText(edits))
				reads, changes := 0, []pmdoc.ChildEdit{}
				for _, edit := range edits {
					if edit.Kind == pmdoc.ChildRead {
						reads++
						continue
					}
					changes = append(changes, edit)
				}
				if !slices.Equal(changes, write.wantChanges) {
					t.Fatalf("%s deleted and inserted by %s, want %s: a run written one block at a time makes a call for each block",
						write.what, childEditsText(changes), childEditsText(write.wantChanges))
				}
				// Equal reads at each size keep read work linear in the number of children.
				first, seen := firstReads[write.kind]
				if !seen {
					firstReads[write.kind] = reads
					continue
				}
				if reads != first {
					t.Fatalf("%s read a fragment's children %d times, and %s at 682 blocks %d: a read walks every child of the fragment it reads",
						write.what, reads, write.kind, first)
				}
			}
		}
	})
	// The growth bound on the instructions of every save of main's ladders (countedSaves).
	t.Run("counted saves", func(t *testing.T) {
		switch {
		case raceEnabled:
			t.Logf("a race build's instrumentation would be counted, so this run saves main's ladders natively and checks each answer alone: " +
				"their growth bound is checked under the counter by the race-off part api_pathological_counted_test")
			countedSaves(t, handler, issue, nil)
		case !insncounttest.Child():
			insncounttest.Run(t, "^TestSavingAPathologicalBodyIsBounded$/^counted_saves$")
		default:
			resume, err := deps.Docs.(*docs.Service).PauseCompactionForTest(testwait.Context(t))
			if err != nil {
				t.Fatalf("pause the compaction queue until its worker waits: %v", err)
			}
			defer resume()
			countedSaves(t, handler, issue, func(save func()) uint64 { return insncounttest.Count(t, save).All })
		}
	})
}

// countedSaves saves main's ladders of TestSavingAPathologicalBodyIsBounded through handler, each
// save answered 201. With count, each save is one window, count answers its instructions, and
// each ladder is held to growsLinearly's bound; with no count (a race build) each save runs
// natively and nothing is bounded.
func countedSaves(t *testing.T, handler http.Handler, issue model.Issue, count func(save func()) uint64) {
	t.Helper()
	// send runs one save through a handler: the window of its ServeHTTP alone when counting.
	send := func(save func(http.Handler)) uint64 {
		if count == nil {
			save(handler)
			return 0
		}
		var counted uint64
		save(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counted = count(func() { handler.ServeHTTP(w, r) })
		}))
		return counted
	}
	ladder := func(t *testing.T, what string, sizes []int, counted func(size int) uint64) {
		t.Helper()
		if count == nil {
			for _, size := range sizes {
				counted(size)
			}
			return
		}
		growsLinearly(t, what, sizes, counted)
	}
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	documents := 0
	for _, test := range []struct {
		shape string
		sizes []int
	}{
		{"a_", []int{1 << 10, 64 << 10, 1 << 20}},
		{"a_b*", []int{2 << 10, 128 << 10, 1 << 20}},
		{")_", []int{256, 16 << 10, 256 << 10}},
	} {
		t.Run("document "+test.shape, func(t *testing.T) {
			ladder(t, "saving a document of `"+test.shape+"`", test.sizes, func(size int) uint64 {
				documents++
				const fence = "```\n"
				body := fence + strings.Repeat(test.shape, (size-2*len(fence)-1)/len(test.shape)) + "\n" + fence
				fields := map[string]string{"name": fmt.Sprintf("counted-%d.md", documents)}
				return send(func(handler http.Handler) {
					response := multipartRequest(t, handler, owner, fields, "body.md", "text/markdown", []byte(body), "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("upload %s of %q: status=%d body=%.200s", sizeText(size), test.shape, response.Code, response.Body.String())
					}
				})
			})
		})
	}
	t.Run("comment a_", func(t *testing.T) {
		const shape = "a_"
		sizes := []int{contracts.DispatchBlockUnits / 32, contracts.DispatchBlockUnits / 4, contracts.DispatchBlockUnits}
		ladder(t, "writing a comment of `"+shape+"`", sizes, func(size int) uint64 {
			body := strings.Repeat(shape, size/len(shape))
			return send(func(handler http.Handler) {
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": body}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("comment of %s of %q: status=%d body=%.200s", sizeText(size), shape, response.Code, response.Body.String())
				}
			})
		})
	})
	t.Run("replacing many blocks", func(t *testing.T) {
		const from, to = "> #\n", "> ***\n"
		ladder(t, "replacing a quote of headings with a quote of rules", []int{2_184 * len(to), 10_922 * len(to), 21_844 * len(to)}, func(size int) uint64 {
			blocks := size / len(to)
			documents++
			name := fmt.Sprintf("counted-blocks-%d.md", documents)
			upload := func(handler http.Handler, fields map[string]string, body string) {
				response := multipartRequest(t, handler, owner, fields, "body.md", "text/markdown", []byte(body), "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("upload %d blocks of %q: status=%d body=%.200s", blocks, body[:len(from)], response.Code, response.Body.String())
				}
			}
			upload(handler, map[string]string{"name": name}, strings.Repeat(from, blocks))
			fields := map[string]string{"name": name, "precondition": encodeUploadBase(t, uploadBaseNamed(t, handler, owner, name))}
			return send(func(handler http.Handler) { upload(handler, fields, strings.Repeat(to, blocks)) })
		})
	})
}

// growthAllowance is the permitted variation in instructions per input byte from the first rung,
// main's allowance for time per byte: a linear save executes no more instructions per input byte
// as it grows, so each later rung may execute four times the first rung's per byte. Quadratic
// growth exceeds that headroom across these ladders' input ratios.
const growthAllowance = 4

// growsLinearly counts a three-rung ladder and compares each later rung with the first, as main's
// check compares times. The first size, where the request's own work is most of the count, is
// counted three times before the second size and three times after it, and the least of the six
// kept, so the first save's one-time work does not count as that work. A rung over the bound is
// counted again and keeps the lesser count. The largest rung is then held to a floor as well
// (checkGrowsWithItsInput).
func growsLinearly(t *testing.T, what string, sizes []int, counted func(size int) uint64) {
	t.Helper()
	firstSize, secondSize, thirdSize := sizes[0], sizes[1], sizes[2]
	first := func() uint64 { return min(counted(firstSize), counted(firstSize), counted(firstSize)) }
	firstCount := first()

	secondCount := counted(secondSize)
	firstCount = min(firstCount, first())
	checkLinearGrowth(t, what, firstSize, firstCount, secondSize, secondCount, counted)

	thirdCount := checkLinearGrowth(t, what, firstSize, firstCount, thirdSize, counted(thirdSize), counted)
	checkGrowsWithItsInput(t, what, firstSize, firstCount, thirdSize, thirdCount)
}

// checkLinearGrowth holds count, at size, to growthAllowance times the first rung's count per unit
// of input growth, and answers the count it kept.
func checkLinearGrowth(t *testing.T, what string, firstSize int, firstCount uint64, size int, count uint64, counted func(size int) uint64) uint64 {
	t.Helper()
	growth := size / firstSize
	bound := uint64(growthAllowance*growth) * firstCount
	if count > bound {
		t.Logf("%s: %d instructions at %s against %d at %s is over the bound; counting it again", what, count, sizeText(size), firstCount, sizeText(firstSize))
		count = min(count, counted(size))
	}
	ratio := float64(count) / float64(firstCount)
	if count > bound {
		t.Fatalf("%s executed %d instructions at %s, %.0f times the %d it executed at %s: the input grew %d times, and a save linear in it may grow %d times at most (growthAllowance)",
			what, count, sizeText(size), ratio, firstCount, sizeText(firstSize), growth, growthAllowance*growth)
	}
	t.Logf("%s: %d instructions at %s, %d at %s, %.1f times for an input %d times larger (at most %d)", what, firstCount, sizeText(firstSize), count, sizeText(size), ratio, growth, growthAllowance*growth)
	return count
}

// checkGrowsWithItsInput holds the largest rung's count above the first rung's times the square
// root of the input's growth. Under a counter that answers a constant, or counts nothing, every
// ratio passes growthAllowance's bound, so that bound alone would pass a count that does not
// follow the save; this floor fails it. The floor is far below linear, so a save that does the
// work of its input clears it with room: the ladder nearest it, the `)_` document, whose first
// rung is mostly the request's fixed work, read 78 to 81 times the first rung on arm64 and 99 to
// 105 on x86_64 for 1,024 times the input, against a floor of 32.
func checkGrowsWithItsInput(t *testing.T, what string, firstSize int, firstCount uint64, size int, count uint64) {
	t.Helper()
	growth := size / firstSize
	floor := math.Sqrt(float64(growth))
	if float64(count) <= floor*float64(firstCount) {
		t.Fatalf("%s executed %d instructions at %s and %d at %s, %.1f times: the input grew %d times, and a save that does the work of its input executes more than %.1f times as many (the square root of the growth), so this count does not follow the save",
			what, count, sizeText(size), firstCount, sizeText(firstSize), float64(count)/float64(firstCount), growth, floor)
	}
}

// manyBlocksMarker is the text of the paragraph that begins the row's document number n of many
// blocks, which no other test writes, so it is the one fact that tells that document's writes from
// every other write in the process (recordChildEdits).
func manyBlocksMarker(n int) string { return fmt.Sprintf("pathological row document %d", n) }

// seedChanges is every positional call writing the row's document of a quote of 2 rules and blocks
// headings makes: it inserts the marker's text into the paragraph it builds, then the quote's 2 +
// blocks children into the quote it builds, neither of which a document holds yet, and then the
// paragraph and the quote into the document. An empty heading and a rule have no children to
// insert. It is exact on purpose, as replacementChanges is: a change to Update's writing that makes
// other positional calls for this write must change it, and show that the number of calls it makes
// does not grow with blocks.
func seedChanges(blocks int) []pmdoc.ChildEdit {
	return []pmdoc.ChildEdit{
		{Kind: pmdoc.ChildInsert, Index: 0, Count: 1},
		{Kind: pmdoc.ChildInsert, Index: 0, Count: 2 + blocks},
		{Kind: pmdoc.ChildInsert, Index: 0, Count: 2},
	}
}

// replacementChanges is every positional call rewriting that quote's blocks headings as rules
// makes: it deletes the run of headings at index 2, after the two kept rules, and inserts as many
// rules there.
func replacementChanges(blocks int) []pmdoc.ChildEdit {
	return []pmdoc.ChildEdit{
		{Kind: pmdoc.ChildDelete, Index: 2, Count: blocks},
		{Kind: pmdoc.ChildInsert, Index: 2, Count: blocks},
	}
}

// savedRow is the statement that reads back the length of the text one save stored, and its
// arguments: the row the save's 201 answer names, so no clock decides which row is read.
type savedRow struct {
	query string
	args  []any
}

// savedDocument reads a document upload's 201 answer for the artifact and the version number it
// stored.
func savedDocument(t *testing.T, response *httptest.ResponseRecorder) savedRow {
	t.Helper()
	uploaded := decodeBody[artifactUploadResponse](t, response)
	if uploaded.Artifact.ID == "" || uploaded.Version.Number == 0 {
		t.Fatalf("read the version an upload stored: %.200s", response.Body.String())
	}
	return savedRow{
		query: `select length(markdown) from artifact_versions where artifact_id = $1 and number = $2`,
		args:  []any{uploaded.Artifact.ID, uploaded.Version.Number},
	}
}

// savedComment reads a comment's 201 answer for the comment it stored.
func savedComment(t *testing.T, response *httptest.ResponseRecorder) savedRow {
	t.Helper()
	created := decodeBody[model.Comment](t, response)
	if created.ID == "" {
		t.Fatalf("read the comment a post stored: %.200s", response.Body.String())
	}
	return savedRow{query: `select length(body) from comments where id = $1`, args: []any{created.ID}}
}

// recordChildEdits runs write and answers every call that the writes of the document marker begins
// made to a fragment's children while it ran, reads and positional deletes and inserts, in the
// order ygo received them (pmdoc.RecordChildEditsForTest), and no call of any other document's
// write, so the writes of the tests beside this one add none. It restores the recorder however
// write ends.
func recordChildEdits(marker string, write func()) []pmdoc.ChildEdit {
	var mu sync.Mutex
	var edits []pmdoc.ChildEdit
	restore := pmdoc.RecordChildEditsForTest(func(written *pmdoc.Node) bool {
		return beginsWithParagraph(written, marker)
	}, func(edit pmdoc.ChildEdit) {
		mu.Lock()
		defer mu.Unlock()
		edits = append(edits, edit)
	})
	defer restore()
	write()
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(edits)
}

// beginsWithParagraph is whether written's first block is a paragraph of text alone.
func beginsWithParagraph(written *pmdoc.Node, text string) bool {
	if len(written.Children) == 0 {
		return false
	}
	first := written.Children[0]
	return first.Type == "paragraph" && len(first.Children) == 1 && first.Children[0].Type == "text" && first.Children[0].Text == text
}

// childEditsText writes edits as a failure names them: every call when there are at most 16, else
// the count and the first three and the last.
func childEditsText(edits []pmdoc.ChildEdit) string {
	if len(edits) <= 16 {
		return fmt.Sprintf("%d calls, %v", len(edits), edits)
	}
	return fmt.Sprintf("%d calls, %v … %v", len(edits), edits[:3], edits[len(edits)-1])
}

// searchTextSegments is the most underscore-joined segments search_text (migration 0056) leaves
// in one run before it breaks the run with a space, which bounds the parser's rescans of it.
const searchTextSegments = 16

// parserCallsPerSave is how many texts each save of this row hands the parser: its trigger calls
// search_vector once, which parses the vector's head, empty for a document or a comment, and its
// body (migration 0087), once each. A body too long for one vector would make search_vector parse
// cuts of it as well; no save here is one. It is exact on purpose: a save that parses its text once
// more is what the row exists to catch, so a change to search_vector or to a search trigger that
// hands the parser another number of texts for these saves must change it, with the number
// measured.
const parserCallsPerSave = 2

// parserCharactersAllowed is the most characters a save of saved characters may hand the parser:
// 17/16 of what it saved, and 64 more. search_text adds a space after each sixteenth
// underscore-joined segment, and search_vector hands the parser the vector's head, empty here,
// and the body once each, so every save of this row hands it at most 33/32 of what it saved (1,054
// characters for the 1,023-character `a_` document, 33,000 for the 32,000-character comment,
// 2026-11-21). A trigger that hands search_vector the text repeated once for every so many of its
// characters hands it a count that grows with the square of the text, and fails this at the
// ladders' larger sizes; one that adds a fixed text passes it, within the 64.
func parserCharactersAllowed(saved int64) int64 { return saved*17/16 + 64 }

// parserInput is what Postgres's text-search parser was handed during one save, as
// recordPathologicalParserInput reads it: how many texts, how many characters in all, and the most
// underscore-joined segments in one run of any of them, read only where some run had more than
// searchTextSegments (0 otherwise). A segment is letters, digits, `.` and `-` ending in `_`, the
// run search_text breaks.
type parserInput struct{ calls, characters, longest int64 }

func (p parserInput) String() string {
	run := fmt.Sprintf("no run of more than %d segments", searchTextSegments)
	if p.longest > 0 {
		run = fmt.Sprintf("a run of %d segments", p.longest)
	}
	return fmt.Sprintf("%d texts of %d characters in all, %s", p.calls, p.characters, run)
}

// parserFunctionNames names the functions of pg_catalog this row treats as the text-search
// parser's entry points: each takes a text, or a json or jsonb it reads as text, and hands it to
// the parser. The recorder shadows every form pg_proc lists of each (recordPathologicalParserInput),
// and the catalog check looks for a stored call of any of those forms and of parserTriggerNames'
// (assertParserReachedByBareName). Both read the forms from pg_proc, so neither keeps a list of its
// own. An entry point not named here, such as the C functions of the text @@ operators, which call
// the parser directly, is in neither.
var parserFunctionNames = []string{
	"to_tsvector", "json_to_tsvector", "jsonb_to_tsvector", "ts_parse", "ts_debug", "ts_headline",
	"to_tsquery", "plainto_tsquery", "phraseto_tsquery", "websearch_to_tsquery",
}

// parserTriggerNames names the trigger functions of pg_catalog that parse a row's columns. No call
// names them, so the recorder cannot shadow them; the catalog check fails a trigger that runs one.
var parserTriggerNames = []string{"tsvector_update_trigger", "tsvector_update_trigger_column"}

// recordPathologicalParserInput answers a store on database whose connections put a schema of
// recording functions ahead of pg_catalog in search_path, one for each form pg_proc lists of
// parserFunctionNames, and a function that runs a save and answers what the recorder was handed
// while it ran (parserInput). Each recording function records its text, json and jsonb arguments,
// joined by spaces, and then calls pg_catalog's form with every argument. It records a call that
// names a shadowed function by its bare name and resolves it through the connection's search_path
// when the call is planned, and no other: not a call by a qualified name, not one planned after
// the search_path changes at run time, not an operator's function, not a parser call made inside
// a function written in C. The recorder keeps its counts in three sequences, which no rollback
// undoes, so a call whose subtransaction rolls back, as search_vector's does for a vector too long,
// is counted too. The store is storetest.Reopened's, every pool of it closed when t ends, before
// database is dropped.
func recordPathologicalParserInput(t *testing.T, database *store.Store) (*store.Store, func(save func()) parserInput) {
	t.Helper()
	ctx := context.Background()
	statements := []string{
		`create schema pathological_parser`,
		`create sequence pathological_parser.calls minvalue 0`,
		`create sequence pathological_parser.characters minvalue 0`,
		`create sequence pathological_parser.longest_run minvalue 0`,
		fmt.Sprintf(`create function pathological_parser.record(body text) returns void language plpgsql volatile strict as $$
		 declare
		   longest bigint;
		 begin
		   perform nextval('pathological_parser.calls');
		   perform setval('pathological_parser.characters', (select last_value from pathological_parser.characters) + length(body));
		   if body ~ '(?:[A-Za-z0-9.-]+_){%d}' then
		     select coalesce(max(length(run[1]) - length(replace(run[1], '_', ''))), 0) into longest
		       from regexp_matches(body, '((?:[A-Za-z0-9.-]+_)+)', 'g') as run;
		     perform setval('pathological_parser.longest_run', greatest(longest, (select last_value from pathological_parser.longest_run)));
		   end if;
		 end $$`, searchTextSegments+1),
	}
	rows, err := database.Pool.Query(ctx, `
		select p.proname, pg_get_function_arguments(p.oid), pg_get_function_result(p.oid), p.proretset, p.proisstrict, p.pronargs,
		       coalesce((select array_agg(a.n::int order by a.n) from unnest(p.proargtypes::oid[]) with ordinality as a(type, n)
		                  where a.type in ('text'::regtype, 'json'::regtype, 'jsonb'::regtype)), '{}')
		  from pg_proc p
		 where p.pronamespace = 'pg_catalog'::regnamespace and p.prokind = 'f' and p.proname = any($1)
		 order by p.proname, p.oid`, parserFunctionNames)
	if err != nil {
		t.Fatalf("read the parser's forms: %v", err)
	}
	forms := 0
	for rows.Next() {
		var name, arguments, result string
		var setOf, strict bool
		var inputs int16
		var texts []int32
		if err := rows.Scan(&name, &arguments, &result, &setOf, &strict, &inputs, &texts); err != nil {
			t.Fatalf("read a parser form: %v", err)
		}
		recorded := make([]string, len(texts))
		for i, position := range texts {
			recorded[i] = fmt.Sprintf("$%d::text", position)
		}
		passed := make([]string, inputs)
		for i := range passed {
			passed[i] = fmt.Sprintf("$%d", i+1)
		}
		answer := fmt.Sprintf("return pg_catalog.%s(%s)", name, strings.Join(passed, ", "))
		if setOf {
			answer = fmt.Sprintf("return query select * from pg_catalog.%s(%s)", name, strings.Join(passed, ", "))
		}
		nulls := "called on null input"
		if strict {
			nulls = "strict"
		}
		statements = append(statements, fmt.Sprintf(`create function pathological_parser.%s(%s) returns %s language plpgsql volatile %s as $$
		 begin
		   perform pathological_parser.record(concat_ws(' ', %s));
		   %s;
		 end $$`, name, arguments, result, nulls, strings.Join(recorded, ", "), answer))
		forms++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parser's forms: %v", err)
	}
	if forms < len(parserFunctionNames) {
		t.Fatalf("pg_proc lists %d forms of the %d parser functions this row names: not every one was read", forms, len(parserFunctionNames))
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the parser's input: %s: %v", statement, err)
		}
	}
	// This database belongs to this test. Preserve each routine's configured schema order
	// while giving its bare parser calls the same recorder as the reopened connections.
	if _, err := database.Pool.Exec(ctx, `do $$
	declare
	  routine record;
	  recorder_path text;
	begin
	  perform pg_catalog.set_config('search_path', 'pg_catalog', true);
	  for routine in
	    select p.oid::regprocedure::text as signature, substring(s.setting from 13) as path
	      from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	      cross join lateral unnest(p.proconfig) as s(setting)
	     where n.nspname not in ('pg_catalog', 'information_schema', 'pathological_parser')
	       and n.nspname !~ '^pg_toast' and s.setting like 'search_path=%'
	  loop
	    perform pg_catalog.set_config('search_path', routine.path, true);
	    recorder_path := 'pathological_parser' ||
	      case when 'pg_catalog' = any(pg_catalog.current_schemas(false)) then '' else ', pg_catalog' end ||
	      case when routine.path = '' then '' else ', ' || routine.path end;
	    perform pg_catalog.set_config('search_path', recorder_path, true);
	    execute pg_catalog.format('alter routine %s set search_path from current', routine.signature);
	  end loop;
	end $$`); err != nil {
		t.Fatalf("enable parser recording in routines with a configured search path: %v", err)
	}
	recorded := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "pathological_parser, pg_catalog, public"
	})
	return recorded, func(save func()) parserInput {
		if _, err := database.Pool.Exec(ctx, `select setval('pathological_parser.calls', 0, true),
			setval('pathological_parser.characters', 0, true), setval('pathological_parser.longest_run', 0, true)`); err != nil {
			t.Fatalf("reset the parser's recorder: %v", err)
		}
		save()
		var input parserInput
		if err := database.Pool.QueryRow(ctx, `select (select last_value from pathological_parser.calls),
			(select last_value from pathological_parser.characters), (select last_value from pathological_parser.longest_run)`).Scan(&input.calls, &input.characters, &input.longest); err != nil {
			t.Fatalf("read the parser's recorder: %v", err)
		}
		return input
	}
}

// assertParserReachedByBareName fails t where the catalogs it scans keep a call of the parser: a
// stored node tree - a column's default or generated value, an index's expression or predicate, a
// check constraint, the body of a SQL function written BEGIN ATOMIC, a policy, a rule, a trigger's
// WHEN clause - that calls a form of parserFunctionNames or parserTriggerNames by its id, as a
// function or as an operator's function (`:funcid` or `:opfuncid` and the id); a trigger that runs
// a form of parserTriggerNames. It scans the objects outside pg_catalog and information_schema. A stored tree
// elsewhere, such as an argument's default, a type's default or an operator's definition, is not
// read.
func assertParserReachedByBareName(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		with parser as (
			select oid from pg_proc where pronamespace = 'pg_catalog'::regnamespace and proname = any($1)
		), ours(namespace) as (
			select oid from pg_namespace where nspname not in ('pg_catalog', 'information_schema') and nspname !~ '^pg_toast'
		), stored(what, tree) as (
			select format('the default or generated value of %s.%s', d.adrelid::regclass, a.attname), d.adbin::text
			  from pg_attrdef d join pg_attribute a on (a.attrelid, a.attnum) = (d.adrelid, d.adnum)
			  join pg_class c on c.oid = d.adrelid where c.relnamespace in (select namespace from ours)
			union all
			select format('index %s', i.indexrelid::regclass), coalesce(i.indexprs::text, '') || coalesce(i.indpred::text, '')
			  from pg_index i join pg_class c on c.oid = i.indexrelid where c.relnamespace in (select namespace from ours)
			union all
			select format('constraint %s', c.conname), c.conbin::text
			  from pg_constraint c where c.conbin is not null and c.connamespace in (select namespace from ours)
			union all
			select format('the SQL body of %s', p.oid::regprocedure), p.prosqlbody::text
			  from pg_proc p where p.prosqlbody is not null and p.pronamespace in (select namespace from ours)
			union all
			select format('policy %s on %s', p.polname, p.polrelid::regclass), coalesce(p.polqual::text, '') || coalesce(p.polwithcheck::text, '')
			  from pg_policy p
			union all
			select format('rule %s on %s', r.rulename, r.ev_class::regclass), coalesce(r.ev_action::text, '') || coalesce(r.ev_qual::text, '')
			  from pg_rewrite r join pg_class c on c.oid = r.ev_class where c.relnamespace in (select namespace from ours)
			union all
			select format('the WHEN clause of trigger %s on %s', t.tgname, t.tgrelid::regclass), t.tgqual::text
			  from pg_trigger t join pg_class c on c.oid = t.tgrelid where t.tgqual is not null and c.relnamespace in (select namespace from ours)
		)
		select 0::bigint, 0::bigint, what from stored where exists (select 1 from parser where stored.tree ~ (':(op)?funcid ' || parser.oid || '\M'))
		union all
		select 0, 0, format('trigger %s on %s runs %s', t.tgname, t.tgrelid::regclass, t.tgfoid::regproc)
		  from pg_trigger t where t.tgfoid in (select oid from parser)
		union all
		select (select count(*) from parser), (select count(*) from stored), ''`,
		append(slices.Clone(parserFunctionNames), parserTriggerNames...))
	if err != nil {
		t.Fatalf("read the calls of the parser the database keeps: %v", err)
	}
	var found []string
	var parsers, trees int64
	for rows.Next() {
		var parserCount, treeCount int64
		var what string
		if err := rows.Scan(&parserCount, &treeCount, &what); err != nil {
			t.Fatalf("read a call of the parser the database keeps: %v", err)
		}
		if what == "" {
			parsers, trees = parserCount, treeCount
			continue
		}
		found = append(found, what)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the calls of the parser the database keeps: %v", err)
	}
	if parsers < int64(len(parserFunctionNames)+len(parserTriggerNames)) || trees == 0 {
		t.Fatalf("read %d parser functions and %d stored expressions: not every one was read", parsers, trees)
	}
	if len(found) > 0 {
		slices.Sort(found)
		t.Fatalf("the database calls the parser where a session's search_path cannot route the call through this row's recorder:\n%s",
			strings.Join(found, "\n"))
	}
}

// sizeText writes a size in bytes as a failure names it.
func sizeText(size int) string {
	switch {
	case size >= 1<<20 && size%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", size>>20)
	case size >= 1<<10:
		return fmt.Sprintf("%d KiB", size>>10)
	}
	return fmt.Sprintf("%d B", size)
}

// Ordinary text is searched through search_text: a title, a document, a comment, an ask
// with its answer and a message are each found by a word they hold. A word joined to others by
// underscores is still found by itself, and the snippet marks the match.
func TestSearchFindsOrdinaryAndUnderscoredTextAfterSearchText(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	corpus := seedSearchCorpus(t, handler)
	// All writes finish before the independent searches run.
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+corpus.issueKey+"/messages", map[string]any{
		"body": "set LEGION_E2E_MODEL_GATEWAY_URL and the pod_safety_overlay_name_for_each_role_in_the_bundle_of_prompts_the_daemon_snapshots_at_boot_time first",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create underscored message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := decodeBody[model.Message](t, message).ID
	for _, test := range []struct {
		query, kind, id string
		marked          bool
	}{
		{"astrolabe", "document", corpus.primaryArtifactID, false},
		{"sextant", "comment", corpus.commentID, false},
		{"alidade", "ask", corpus.askID, false},
		{"compass calibration", "message", corpus.messageID, false},
		{"navigation instruments", "issue", corpus.issueKey, false},
		{"legion_e2e_model_gateway_url", "message", messageID, true},
		{"gateway", "message", messageID, true},
		{"snapshots", "message", messageID, true},
		{"boot", "message", messageID, true},
	} {
		t.Run(test.query, func(t *testing.T) {
			t.Parallel()
			results := searchResponse(t, handler, "q="+url.QueryEscape(test.query)).Results
			for _, result := range results {
				if result.Kind == test.kind && result.ID == test.id && (!test.marked || strings.Contains(result.Snippet, "<mark>")) {
					return
				}
			}
			t.Errorf("search %q: no %s %s (marked snippet required: %t) among %d results", test.query, test.kind, test.id, test.marked, len(results))
		})
	}
}

// Each pair of `)_` repetitions makes an emphasis node and two text nodes. Use just over
// the limit, with an extra pair so the input remains over it at either end of a line.
func markdownPastElementLimit() string {
	return strings.Repeat(")_", 2*(pmdoc.MaxDocumentElements/3+2))
}

// A document whose markdown makes more elements than one write may hold is refused as too large
// to store, naming the limit, on a new document (SeedText) and on a replacement (ReplaceText),
// never a 500.
func TestUploadRefusesADocumentTooLargeToStore(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createArtifactIssue(t, handler)
	body := []byte(markdownPastElementLimit())
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	t.Run("new document", func(t *testing.T) {
		t.Parallel()
		response := multipartRequest(t, handler, owner, map[string]string{"name": "too-large.md"}, "body.md", "text/markdown", body, "alice")
		if !refusedTooLarge(t, response) || !strings.Contains(response.Body.String(), "more than 65536 elements") {
			t.Fatalf("seed of a document too large to store: status=%d body=%.400s, want 413 CAP_EXCEEDED naming the 65536-element limit, as the document service words it", response.Code, response.Body.String())
		}
		if listing := dispatchRequest(t, handler, http.MethodGet, owner, nil, "alice"); strings.Contains(listing.Body.String(), "too-large") {
			t.Fatalf("the refused seed left an artifact behind: %.300s", listing.Body.String())
		}
	})
	t.Run("replacement", func(t *testing.T) {
		t.Parallel()
		if first := multipartRequest(t, handler, owner, map[string]string{"name": "notes.md"}, "body.md", "text/markdown", []byte("# Notes\n"), "alice"); first.Code != http.StatusCreated {
			t.Fatalf("seed notes.md: status=%d body=%.300s", first.Code, first.Body.String())
		}
		response := multipartRequest(t, handler, owner, map[string]string{"name": "notes.md", "precondition": encodeUploadBase(t, uploadBaseNamed(t, handler, owner, "notes.md"))}, "body.md", "text/markdown", body, "alice")
		if !refusedTooLarge(t, response) || !strings.Contains(response.Body.String(), "more than 65536 elements") {
			t.Fatalf("replacement by a document too large to store: status=%d body=%.400s, want 413 CAP_EXCEEDED naming the 65536-element limit, as the document service words it", response.Code, response.Body.String())
		}
		text := dispatchRequest(t, handler, http.MethodGet, owner+"/notes-md/text", nil, "alice")
		if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Notes\n"`) {
			t.Fatalf("notes.md after the refused replacement: status=%d body=%.300s, want its first version", text.Code, text.Body.String())
		}
	})
}

// Every route that writes a caller's markdown refuses markdown past the element limit as 413
// CAP_EXCEEDED naming the limit, and writes nothing: a spec at issue creation, an issue's and a
// project's document upload as JSON, and an edit's insert and replace.
func TestEveryMarkdownWriteRefusesMarkdownPastTheElementLimit(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "Element limit", "Before.\n")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "DOCS", "name": "Docs"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	heavy := markdownPastElementLimit()
	refuse := func(t *testing.T, path string, body any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) || !strings.Contains(response.Body.String(), "more than 65536 elements") {
			t.Errorf("status=%d body=%.300s, want 413 CAP_EXCEEDED naming the element limit", response.Code, response.Body.String())
		}
	}
	t.Run("a spec at issue creation", func(t *testing.T) {
		t.Parallel()
		refuse(t, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Too heavy", "spec": heavy})
		if listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice"); strings.Contains(listed.Body.String(), "Too heavy") {
			t.Errorf("the refused issue was created: %.300s", listed.Body.String())
		}
	})
	for _, upload := range []struct{ name, path string }{
		{"an issue's document upload", "/api/v1/issues/" + issue.Key + "/artifacts"},
		{"a project's document upload", "/api/v1/projects/DOCS/artifacts"},
	} {
		t.Run(upload.name, func(t *testing.T) {
			t.Parallel()
			refuse(t, upload.path, map[string]string{"name": "heavy.md", "content": heavy})
			if listed := dispatchRequest(t, handler, http.MethodGet, upload.path, nil, "alice"); strings.Contains(listed.Body.String(), "heavy") {
				t.Errorf("a refused upload left a document behind: %.300s", listed.Body.String())
			}
		})
	}
	// Edits share a document. Keep them sequential so each verdict reads its own result.
	for _, edit := range []struct {
		name string
		op   map[string]string
	}{
		{"an edit's insert", map[string]string{"op": "insert", "after": "end", "markdown": heavy}},
		{"an edit's replace", map[string]string{"op": "replace", "find": "Before.", "with": heavy}},
	} {
		t.Run(edit.name, func(t *testing.T) {
			refuse(t, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": []map[string]string{edit.op}})
			if text := documentMarkdown(t, handler, issue.PrimaryArtifactID); text != "Before.\n" {
				t.Errorf("the spec after the refused edit = %.300q, want it unchanged", text)
			}
		})
	}
}
