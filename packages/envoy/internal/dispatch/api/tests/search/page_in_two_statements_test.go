//go:build testhooks

package search_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const pageTwoJSONB = 3802

var pageTwoKeyFields = []string{"block_id", "covers", "id", "kind", "labeled", "own_lead", "passage_id", "passage_score", "place", "score", "unmatched", "updated_at"}

func (w *pageTwoWorld) requireRankedKeys(t *testing.T, what string, sent pageTwoSent) int {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), sent.sql, sent.args...)
	if err != nil {
		t.Errorf("%s: run the step that ranks keys again: %v", what, err)
		return 0
	}
	defer rows.Close()
	var described []string
	for _, field := range rows.FieldDescriptions() {
		described = append(described, fmt.Sprintf("%s (type %d)", field.Name, field.DataTypeOID))
	}
	if fields := rows.FieldDescriptions(); len(fields) != 1 || fields[0].DataTypeOID != pageTwoJSONB {
		t.Errorf("%s: the step that ranks keys answers the columns %v, want one of type jsonb", what, described)
	}
	answered, elements := 0, 0
	for rows.Next() {
		answered++
		values, err := rows.Values()
		if err != nil {
			t.Errorf("%s: read the keys: %v", what, err)
			return 0
		}
		keys, _ := values[0].([]any)
		for _, element := range keys {
			object, _ := element.(map[string]any)
			if got := slices.Sorted(maps.Keys(object)); !slices.Equal(got, pageTwoKeyFields) {
				t.Errorf("%s: an element of the keys holds the fields %v, want exactly %v", what, got, pageTwoKeyFields)
			}
			elements++
		}
	}
	if err := rows.Err(); err != nil || answered != 1 {
		t.Errorf("%s: the step that ranks keys answers %d rows (%v), want one", what, answered, err)
	}
	return elements
}

// TestTheStepThatRanksKeysAnswersOneJSONColumnOfKeysNumbersAndMarks: each step that ranks a search page's keys as the tables'
// owner, of a search with the one keyword list and with the lists of each kind, without and with the meaning arms, of words,
// of a kind, of a project and of a run number, answers one row of one column of type jsonb. Each element of it holds the
// fields kind, id, score, passage_id, block_id, covers, place, own_lead, passage_score, updated_at, unmatched and labeled,
// and no other field: no title, name, slug, text or headline.
//
// Control: each search sends such a step, a search with the meaning arms sends a step of the meaning pages, and the steps
// answer some elements.
func TestTheStepThatRanksKeysAnswersOneJSONColumnOfKeysNumbersAndMarks(t *testing.T) {
	t.Parallel()
	w := newPageTwoWorld(t, false)
	w.fillEquality(t)
	meaningArms := map[string]string{searchkit.MeaningVectorArmsHeader: "on"}
	var searches, steps, meant, elements int
	for _, one := range []bool{false, true} {
		w.lists(one)
		for _, headers := range []map[string]string{nil, meaningArms} {
			for _, query := range []string{"q=lantern", "q=harbour+lantern", "q=" + pageTwoRunNumber, "q=lantern&kind=comment", "q=lantern&project=HOME"} {
				what := fmt.Sprintf("%s with one keyword list %t, meaning arms %t", query, one, headers != nil)
				mark := w.recorder.mark()
				answer := w.search(t, pageTwoFull, query, headers)
				searches++
				meant += answer.meant
				keyword, meaning := searchkit.SearchRankKeysTextsForTest()
				sent := 0
				for _, statement := range w.recorder.since(mark) {
					if slices.Contains(keyword, statement.sql) || slices.Contains(meaning, statement.sql) {
						sent++
						elements += w.requireRankedKeys(t, what, statement)
					}
				}
				if sent == 0 {
					t.Errorf("control: %s sends no step that ranks keys", what)
				}
				steps += sent
			}
		}
	}
	if steps < searches || meant == 0 || elements == 0 {
		t.Errorf("control: %d searches sent %d steps that rank keys, %d of the meaning pages, with %d elements; want one for each search, some and some",
			searches, steps, meant, elements)
	}
}

// TestTheStepThatReadsThePageByKeyScansNoLargeTableWhole: a full member's searches beside the request pool, of words, of
// each kind, of a project and of a run number, with the one keyword list and with the lists of each kind, without and with
// the meaning arms and reranked, send each text of the step that reads a search page by its keys, and the caller's screen
// with keys of issues, documents, comments and asks, as the role of requests. On PostgreSQL 18.7 and later the index check
// of a request's statements, which plans each under the generic plan as the tables' owner and as the role of requests under
// the row policies, finds none of these texts reading issues, artifacts, asks, comments, messages or events whole or
// without an index condition of the owner's plan, and proves each of them.
//
// Control: each of these texts went as the role of requests, and the searches of words found issues, documents, comments
// and asks.
func TestTheStepThatReadsThePageByKeyScansNoLargeTableWhole(t *testing.T) {
	t.Parallel()
	w := newPageTwoWorld(t, true)
	w.fillEquality(t)
	var statements *storetest.RequestStatements
	w.judged, statements = storetest.WithOwnRequestStatements(t.Context())
	queries := []string{"q=lantern", "q=harbour+lantern", "q=" + pageTwoRunNumber, "q=lantern&kind=issue", "q=lantern&kind=document",
		"q=lantern&kind=comment", "q=lantern&kind=ask", "q=lantern&project=HOME"}
	arms := []map[string]string{nil, {searchkit.MeaningVectorArmsHeader: "on"}, {searchkit.RerankerHeader: "on"}}
	for _, one := range []bool{false, true} {
		w.lists(one)
		for _, headers := range arms {
			for _, query := range queries {
				answer := w.search(t, pageTwoFull, query, headers)
				if query != "q=lantern" || headers != nil {
					continue
				}
				for _, kind := range []string{"issue", "document", "comment", "ask"} {
					if !strings.Contains(answer.body, `"kind":"`+kind+`"`) {
						t.Errorf("control: %s with one keyword list %t finds no %s: %s", query, one, kind, answer.body)
					}
				}
			}
		}
	}
	judged := append(searchkit.SearchKeyedPageTextsForTest(), searchkit.SearchCallerSeesTextForTest())
	sent := statements.Texts()
	for _, text := range judged {
		if !slices.Contains(sent, text) {
			t.Errorf("control: no statement went as %s with the text\n%s", store.RequestRole, text)
		}
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, w.database.Pool)
	if !loses {
		t.Logf("the index check of the page's statements is not applicable here: PostgreSQL %s keeps the index conditions that leaky forms lose on PostgreSQL 18.7 and later", server)
		return
	}
	watched := []string{"issues", "artifacts", "asks", "comments", "messages", "events"}
	for _, fault := range statements.LostIndexes(t) {
		if !slices.Contains(judged, fault.SQL) {
			continue
		}
		t.Logf("index fault: %s", fault)
		if fault.Check || fault.Closed || (fault.Refused == nil && !slices.Contains(watched, fault.Table)) {
			continue
		}
		t.Errorf("a text of the page or of the caller's screen as %s loses an index or is not proved (PostgreSQL %s): %s", store.RequestRole, server, fault)
	}
}
