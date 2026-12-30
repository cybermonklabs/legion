package sidebyside

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ComparisonWindow is a request or boot span measured by the caller.
type ComparisonWindow struct {
	Started, Finished time.Time
}

// ComparisonAnswer carries a response and its authenticated question-map state. A caller that
// receives a qm3. ETag must obtain QuestionMapState through OpenQuestionMapTag before comparing it.
type ComparisonAnswer struct {
	Status            int
	Header            http.Header
	Body              []byte
	Started, Finished time.Time
	QuestionMapState  json.RawMessage
}

// SetWindow records a request through its settle. AnswersAt preserves these wider spans.
func (c *ComparisonContext) SetWindow(s ComparisonSide, at int, span ComparisonWindow) {
	c.window(s, at, span.Started, span.Finished)
}

// SetBootWindow records one side's startup through its first settle.
func (c *ComparisonContext) SetBootWindow(s ComparisonSide, span ComparisonWindow) {
	c.bootWindow(s, span.Started, span.Finished)
}

// SetRequest selects the route and index whose replies and stored rows are being compared.
func (c *ComparisonContext) SetRequest(route string, at int) {
	c.route, c.request = route, at
}

// Answers compares sequential logical pairs, numbered from zero, and installs their response spans.
// Retain one context across the sequence. Do not mix this mode with AnswersAt on that context:
// its private request counter does not follow the explicit indices and could replace their windows.
func (c *ComparisonContext) Answers(route string, left, right ComparisonAnswer) ([]ComparisonDifference, error) {
	l, r, err := comparisonAnswers(left, right)
	if err != nil {
		return nil, err
	}
	at := c.nextRequest
	c.nextRequest++
	c.SetRequest(route, at)
	c.SetWindow(ComparisonBase, at, ComparisonWindow{left.Started, left.Finished})
	c.SetWindow(ComparisonHead, at, ComparisonWindow{right.Started, right.Finished})
	c.pairTokens(l, r)
	return c.answers(at, l, r), nil
}

// AnswersAt compares a pair at the selected route and an explicit request index. Callers install
// settle windows with SetWindow and control token and row learning. Do not mix this explicit-index
// mode with Answers on the same context.
func (c *ComparisonContext) AnswersAt(at int, left, right ComparisonAnswer) ([]ComparisonDifference, error) {
	l, r, err := comparisonAnswers(left, right)
	if err != nil {
		return nil, err
	}
	return c.answers(at, l, r), nil
}

func comparisonAnswers(left, right ComparisonAnswer) (answer, answer, error) {
	l, err := comparisonAnswer(left)
	if err != nil {
		return answer{}, answer{}, fmt.Errorf("the base answer: %w", err)
	}
	r, err := comparisonAnswer(right)
	if err != nil {
		return answer{}, answer{}, fmt.Errorf("the head answer: %w", err)
	}
	return l, r, nil
}

func comparisonAnswer(got ComparisonAnswer) (answer, error) {
	converted := answer{Status: got.Status, Header: got.Header, Body: got.Body,
		asked: window{start: got.Started, end: got.Finished}}
	var tags []string
	for name, values := range got.Header {
		if strings.EqualFold(name, "ETag") {
			tags = append(tags, values...)
		}
	}
	sealed := false
	for _, tag := range tags {
		sealed = sealed || IsQuestionMapTag(tag)
	}
	if !sealed {
		return converted, nil
	}
	if len(tags) != 1 {
		return answer{}, errors.New("the question-map answer has more than one ETag")
	}
	if len(got.QuestionMapState) == 0 {
		return answer{}, errors.New("the question-map ETag has no authenticated state")
	}
	state, err := decodeJSON(got.QuestionMapState)
	if err != nil {
		return answer{}, errors.New("the authenticated question-map state is malformed")
	}
	if _, ok := state.(map[string]any); !ok {
		return answer{}, errors.New("the authenticated question-map state is not an object")
	}
	converted.questionMap = state
	return converted, nil
}

// PairTokens learns token-prefix and token-hash mappings before stored rows are compared.
func (c *ComparisonContext) PairTokens(left, right ComparisonAnswer) {
	c.pairTokens(answer{Body: left.Body}, answer{Body: right.Body})
}

// Published compares the ordered bus lanes using this context's existing mappings.
func (c *ComparisonContext) Published(at int, left, right Published) []ComparisonDifference {
	return c.published(at, left, right)
}

// Lists compares complete id-ordered lists and their response pages with the same context.
func (c *ComparisonContext) Lists(at int, left, right ComparisonAnswer, leftItems, rightItems []any) ([]ComparisonDifference, error) {
	l, r, err := comparisonAnswers(left, right)
	if err != nil {
		return nil, err
	}
	return c.lists(at, comparisonList{answer: l, list: leftItems}, comparisonList{answer: r, list: rightItems}), nil
}

type comparisonList struct {
	answer answer
	list   []any
}

// Rows compares complete typed row changes, including sequence domains and row/event ordering.
func (c *ComparisonContext) Rows(at int, shapes map[string]ComparisonTable, left, right []ComparisonChange) []ComparisonDifference {
	return c.rows(at, shapes, left, right)
}

// PairRows learns row identities without yet producing the final difference list.
func (c *ComparisonContext) PairRows(at int, shapes map[string]ComparisonTable, left, right []ComparisonChange) []*ComparisonPairing {
	return c.pairUp(at, shapes, left, right)
}

// RowDifferences checks paired rows after all available identity mappings have been learned.
func (c *ComparisonContext) RowDifferences(pairs []*ComparisonPairing) []ComparisonDifference {
	return c.unlike(pairs)
}

// ByWrite compares individual writes and marks those replaced later in the same transaction.
func (c *ComparisonContext) ByWrite(ended, written []*ComparisonPairing) []ComparisonDifference {
	return c.byWrite(ended, written)
}

// FoldComparisonRows folds writes of one row in one transaction to their final image.
func FoldComparisonRows(shapes map[string]ComparisonTable, changes []ComparisonChange) ([]ComparisonChange, map[string][]int) {
	return ends(shapes, changes)
}

// SteppedOtherwise reports paired final rows written in different intermediate steps.
func (c *ComparisonContext) SteppedOtherwise(at int, pairs []*ComparisonPairing, undone [2]map[string][]int) []ComparisonRewrite {
	return c.steppedOtherwise(at, pairs, undone)
}

// OpenRows authenticates stored GitHub tokens before their existing row comparison.
func (c *ComparisonContext) OpenRows(changes []ComparisonChange) []ComparisonChange {
	return c.opened(changes)
}

// SetGitHubTokenKey supplies the fixture's key for the stored-token comparison.
func (c *ComparisonContext) SetGitHubTokenKey(key []byte) {
	c.gitHubTokenKey = key
}

// SetRowAcceptance delegates the subject's accepted-row policy to the command. A nil callback
// accepts no extra row. The engine does not validate or persist subject approvals.
func (c *ComparisonContext) SetRowAcceptance(accept func(string, ComparisonChange) bool) {
	c.acceptRow = accept
}

func (c *ComparisonContext) acceptsRow(table string, written ComparisonChange) bool {
	return c.acceptRow != nil && c.acceptRow(table, written)
}

// HoldsValues applies the accepted-row value and request-time rules without changing mappings.
func (c *ComparisonContext) HoldsValues(row, given map[string]any) bool {
	for column := range given {
		if _, held := row[column]; !held {
			return false
		}
	}
	for column, value := range row {
		want, named := given[column]
		if !named {
			if c.request < 0 || c.request >= len(c.windows[ComparisonHead]) {
				return false
			}
			text, _ := value.(string)
			made, ok := parseTime(text)
			if during := c.windows[ComparisonHead][c.request]; !ok || made.Before(during.start.Add(-windowSlack)) || made.After(during.end.Add(windowSlack)) {
				return false
			}
			continue
		}
		if text, ok := value.(string); ok && render(want) != render(value) {
			if held, bytes := decodedBytes(text); bytes {
				value, _ = decodeJSON(held)
			}
		}
		if render(want) != render(value) {
			return false
		}
	}
	return true
}

// Spans returns the boot and request windows used to place timestamps.
func (c *ComparisonContext) Spans() map[string]any { return c.spans() }

// DecodeComparisonJSON retains JSON numbers exactly as the comparison engine does.
func DecodeComparisonJSON(body []byte) (any, error) { return decodeJSON(body) }

// RenderComparisonValue formats a value as it appears in comparison evidence.
func RenderComparisonValue(value any) string { return render(value) }

// PlainComparisonValue leaves a string unquoted and otherwise renders JSON.
func PlainComparisonValue(value any) string { return plain(value) }

// ComparisonPointerStep escapes one JSON-pointer member name.
func ComparisonPointerStep(name string) string { return pointerStep(name) }

// ComparisonPointer replaces array indices with the report's wildcard notation.
func ComparisonPointer(pointer string) string { return anyIndex.ReplaceAllString(pointer, "/*$1") }

// ComparisonTextSegment is a literal, generated identity, page token or timestamp within a string.
type ComparisonTextSegment struct {
	Text, Kind string
}

// ComparisonTextSegments splits text with the same generated-value matcher as comparison.
func ComparisonTextSegments(text string) []ComparisonTextSegment {
	parts := segments(text)
	found := make([]ComparisonTextSegment, len(parts))
	for k, part := range parts {
		found[k] = ComparisonTextSegment{Text: part.text, Kind: part.kind}
	}
	return found
}

// ComparisonListOf returns a successful list response's items and remaining members.
func ComparisonListOf(got ComparisonAnswer) ([]any, map[string]any, bool) {
	return listOf(answer{Status: got.Status, Header: got.Header, Body: got.Body})
}

// ComparisonBase and ComparisonHead name the two servers whose behavior is compared.
const (
	ComparisonBase = base
	ComparisonHead = head
)

const (
	ComparisonAtBoot      = atBoot
	ComparisonAbsent      = absent
	ComparisonEventsTable = eventsTable
)
