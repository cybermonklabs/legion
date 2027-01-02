//go:build testhooks

package editcompare

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type refusedJSON struct {
	Change  int            `json:"change"`
	Refusal map[string]any `json:"refusal"`
}

var serverRefuses = []string{
	"block-removed-by-cascade", "block-removed-earlier", "emptied-only-paragraph-of-a-task-item",
	"retype-minutes-over-the-bound",
}

// The judgement of the stored text names the field that holds no new text, or the type of a retype.
var (
	serverSays  = regexp.MustCompile(`cannot write it yet\. Remove it from your markdown|would be stored as cannot be read back|is an option of the open ask`)
	storedOther = regexp.MustCompile(`would be stored as reads back otherwise`)
)

var operationPrefix = regexp.MustCompile(`^operation (\d+): `)

// refusedOf is the refusal that the editor's code gives for a recorded one of asked, or nil where the
// server alone gives it.
func refusedOf(asked edit, recorded string) (*refusedJSON, error) {
	var parts []docs.RefusalPartForTest
	if recorded == "" || slices.Contains(serverRefuses, asked.Name) {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(recorded), &parts); err != nil {
		return nil, err
	}
	stamped := operationPrefix.FindStringSubmatch(parts[0].Message)
	if stamped == nil && asked.Decision != nil {
		stamped = []string{"", "0"}
	}
	field, _ := parts[0].Fields["Field"].(string)
	if stamped == nil || serverSays.MatchString(parts[0].Message) || storedOther.MatchString(parts[0].Message) && field != "markdown" && field != "with" {
		return nil, nil
	}
	change, err := strconv.Atoi(stamped[1])
	if err != nil {
		return nil, err
	}
	refusal, err := refusalJSON(parts)
	if refusal == nil || err != nil {
		return nil, err
	}
	return &refusedJSON{Change: change, Refusal: refusal}, nil
}

func refusalJSON(parts []docs.RefusalPartForTest) (map[string]any, error) {
	fields := parts[0].Fields
	switch parts[0].Type {
	case "*docs.ErrInvalidOp":
		refusal := map[string]any{"kind": "invalid op", "field": fields["Field"], "reason": fields["Reason"]}
		if len(parts) > 1 {
			refusal["cause"] = causeJSON(parts[1:])
		}
		return refusal, nil
	case "*docs.ErrBlockNotFound":
		return lowered("block not found", fields), nil
	case "*docs.ErrQuoteNotFound":
		return lowered("quote not found", fields), nil
	case "*docs.ErrQuoteSpansBlocks":
		return lowered("quote spans blocks", fields), nil
	case "*pmdoc.ErrHeadingNotFound":
		return lowered("heading not found", fields), nil
	case "*docs.ErrAnchorAmbiguous":
		candidates := mapped(fields["Candidates"].([]any), func(candidate any) any {
			held := candidate.(map[string]any)
			at := spanJSON(held)
			at["context"] = held["Context"]
			return at
		})
		return map[string]any{"kind": "anchor ambiguous", "names": fields["Kind"], "target": fields["Target"], "candidates": candidates}, nil
	case "*docs.ErrFindCrossesSpan":
		return crossingJSON(fields), nil
	case "*docs.ErrInsertDoesNotFit":
		return misfitJSON(fields)
	case "*fmt.wrapError":
		if operationPrefix.MatchString(parts[0].Message) {
			return refusalJSON(parts[1:])
		}
		cause := causeJSON(parts)
		cause["kind"] = "error"
		return cause, nil
	case "*docs.ErrInvalidPrecondition", "*docs.ErrPreconditionMissing", "*docs.ErrPreconditionFailed":
		return nil, nil
	}
	return nil, fmt.Errorf("the editor's code has no form for a refusal of the type %s", parts[0].Type)
}

func lowered(kind string, fields map[string]any) map[string]any {
	refusal := map[string]any{"kind": kind}
	for name, value := range fields {
		if value == nil && slices.Contains([]string{"Nearest", "Cells"}, name) {
			value = []any{}
		}
		refusal[strings.ToLower(name[:1])+name[1:]] = value
	}
	return refusal
}

func causeJSON(parts []docs.RefusalPartForTest) map[string]any {
	return map[string]any{"message": parts[0].Message, "wraps": parts[len(parts)-1].Message}
}

func spanJSON(held map[string]any) map[string]any {
	place := func(name string) map[string]any { return map[string]any{"block": []int{0}, "offset": held[name]} }
	return map[string]any{"from": place("From"), "to": place("To")}
}

var crossings = map[pmdoc.Crossing]string{
	pmdoc.CrossesEdge: "edge", pmdoc.LeavesEdgeOnSpace: "edge on space", pmdoc.SplitsOnSpace: "split on space",
	pmdoc.SpellsAnotherLink: "another link", pmdoc.SpellsAnotherLinkAlone: "another link alone",
	pmdoc.RemovesAnotherLink: "removed link", pmdoc.CutsLinkWrittenAsItsText: "link written as its text",
}

func crossingJSON(fields map[string]any) map[string]any {
	refusal := map[string]any{
		"kind": "find crosses span", "quote": fields["Quote"], "span": cutSpanJSON(fields["Span"]),
		"ownSpellsMarkup": fields["OwnSpellsMarkup"], "writes": fields["Writes"],
		"cut": mapped(listOf(fields["Cut"]), cutSpanJSON), "kept": listOf(fields["Kept"]),
	}
	for name, field := range map[string]string{"another": "Another", "blocked": "Blocked"} {
		if span := cutSpanJSON(fields[field]); span != nil {
			refusal[name] = span
		}
	}
	for name, field := range map[string]string{"crossing": "Crossing", "blocking": "Blocking"} {
		if crossing := crossings[pmdoc.Crossing(fields[field].(float64))]; crossing != "" {
			refusal[name] = crossing
		}
	}
	if own := fields["Own"].(map[string]any); own["Quote"] != "" {
		named := map[string]any{"quote": own["Quote"]}
		if own["Occurrence"] != nil {
			named["occurrence"] = own["Occurrence"]
		}
		refusal["own"] = named
	}
	return refusal
}

func listOf(value any) []any {
	list, _ := value.([]any)
	return append([]any{}, list...)
}

func cutSpanJSON(value any) any {
	span := value.(map[string]any)
	mark := span["Mark"].(map[string]any)["marks"].([]any)[0].(map[string]any)
	if mark["type"] == "" {
		return nil
	}
	return map[string]any{"mark": mark, "text": span["Text"], "at": spanJSON(span["Range"].(map[string]any))}
}

func misfitJSON(fields map[string]any) (map[string]any, error) {
	refusal := map[string]any{
		"kind": "insert does not fit", "op": fields["Op"], "field": fields["Field"], "anchor": fields["Anchor"],
		"rule": fields["Rule"], "broken": fields["Broken"],
	}
	for name, block := range map[string]string{"holder": "Holder", "reading": "Reading", "outer": "Outer"} {
		if typ := fields[block+"Type"]; typ != "" || name == "holder" {
			refusal[name] = map[string]any{"type": typ, "id": fields[block+"ID"]}
		}
	}
	if fields["StandsInside"] != "" {
		refusal["standsInside"] = fields["StandsInside"]
	}
	for _, name := range []string{"AheadRefused", "OutsideRefused"} {
		if fields[name] == nil {
			continue
		}
		encoded, err := json.Marshal(fields[name])
		if err != nil {
			return nil, err
		}
		refused, err := refusedOf(edit{}, string(encoded))
		if err != nil {
			return nil, err
		}
		if refused != nil {
			refusal[strings.ToLower(strings.TrimSuffix(name, "Refused"))] = map[string]any{"is": "refused", "refused": refused}
		}
	}
	return refusal, nil
}
