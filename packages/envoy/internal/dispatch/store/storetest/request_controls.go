package storetest

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

//go:embed testdata/index-sweep-control.jsonl
var indexControlLines string

var indexControlTables = map[string]string{
	"1": "graph_tuples", "2": "graph_tuples", "3": "graph_tuples",
	"4": "document_search", "5": "document_search", "10": "search_text_versions",
	"6": "issues", "7": "issues", "8": "issues", "9": "issues", "11": "issues", "12": "issues", "13": "issues",
	"14": "", "15": closedControlTable, "16": closedControlTable,
}

// closedControlTable is the table of the server alone that controls 15 and 16 read, one directly and one through a function
// of its owner.
const closedControlTable = "meaning_vectors_owner_repairs"

type indexControl struct{ sql, at, table, answer string }

func indexControls() ([]indexControl, error) {
	var controls []indexControl
	for line := range strings.Lines(indexControlLines) {
		var read struct{ SQL, At string }
		if err := json.Unmarshal([]byte(line), &read); err != nil {
			return nil, fmt.Errorf("read a control of the check: %w", err)
		}
		number, _, _ := strings.Cut(read.At, " ")
		table, known := indexControlTables[number]
		_, answer, answered := strings.Cut(read.At, ": must ")
		if !known || !answered {
			return nil, fmt.Errorf("the control %q names no answer, or no table is given for it", read.At)
		}
		controls = append(controls, indexControl{sql: read.SQL, at: read.At, table: table, answer: answer})
	}
	if len(controls) != len(indexControlTables) {
		return nil, fmt.Errorf("the check has %d controls, not %d", len(controls), len(indexControlTables))
	}
	return controls, nil
}

func proveControls(ctx context.Context, tx pgx.Tx, catalog checkCatalog) (proved, notApplicable []string, err error) {
	controls, err := indexControls()
	if err != nil {
		return nil, nil, err
	}
	var applicable []indexControl
	var statements []requestStatement
	reading := 0
	for _, control := range controls {
		if control.table != "" && !slices.Contains(catalog.policies, control.table) {
			notApplicable = append(notApplicable, fmt.Sprintf("the control %q is not applicable here: no policy on %s", control.at, control.table))
			continue
		}
		if control.table != "" {
			reading++
		}
		applicable = append(applicable, control)
		statements = append(statements, requestStatement{sql: control.sql, place: "the check's control"})
	}
	if reading == 0 {
		return nil, nil, errors.New("no control that reads a table is applicable here, so the check proves nothing: " + strings.Join(notApplicable, "; "))
	}
	answers, err := askStatements(ctx, tx, statements, catalog, false)
	if err != nil {
		return nil, nil, fmt.Errorf("judge the check's controls: %w", err)
	}
	report := judgeAnswers(statements, answers, catalog, false, nil)
	var wrong []string
	for _, fault := range report.faults {
		if fault.Refused != nil || fault.Check {
			wrong = append(wrong, fault.String())
		}
	}
	for _, control := range applicable {
		if answer := report.answerTo(control.sql); answer != control.answer {
			wrong = append(wrong, fmt.Sprintf("the control %q did %s", control.at, answer))
		}
		proved = append(proved, control.at)
	}
	if len(wrong) > 0 {
		return nil, nil, errors.New("the check's controls give another answer in its database, so nothing was judged: " + strings.Join(wrong, "; "))
	}
	return proved, notApplicable, nil
}

func (r indexReport) answerTo(sql string) string {
	answers := func(is func(IndexFault) bool) bool {
		return slices.ContainsFunc(r.faults, func(f IndexFault) bool { return f.SQL == sql && is(f) })
	}
	switch {
	case slices.ContainsFunc(r.skipped, func(s skippedStatements) bool { return s.first.sql == sql }):
		return "be SKIPPED"
	case answers(func(f IndexFault) bool { return f.Closed }):
		return "be CLOSED"
	case answers(func(f IndexFault) bool { return f.Refused == nil && !f.Check }):
		return "be LOST"
	}
	return "pass"
}
