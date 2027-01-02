package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	evidenceVariable = "TEST_INDEX_EVIDENCE_DIR"
	processEnd       = "the end of the process"

	calibrationMode = "plans and closed tables only: no function that a control calls was executed, so no control proves what a function's body reads"
)

func evidenceDirectory() string {
	if directory := os.Getenv(evidenceVariable); directory != "" {
		return directory
	}
	return os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
}

type indexEvidence struct {
	Judged              string                     `json:"judged"`
	Error               string                     `json:"error,omitempty"`
	SentByTestsAlone    int                        `json:"sent_by_tests_alone,omitempty"`
	Calibration         calibrationEvidence        `json:"calibration"`
	Settings            map[string]string          `json:"settings"`
	Rows                map[string]int64           `json:"rows"`
	OneRow              map[string]string          `json:"one_row_by_schema"`
	Closed              []string                   `json:"closed_tables"`
	Statements          []statementEvidence        `json:"statements"`
	Faults              []faultEvidence            `json:"faults"`
	DeferredToCatalogue []deferredFunctionEvidence `json:"deferred_to_catalogue,omitempty"`
}

type calibrationEvidence struct {
	Mode          string   `json:"mode"`
	Proved        []string `json:"proved"`
	NotApplicable []string `json:"not_applicable"`
}

type statementEvidence struct {
	SQL            string             `json:"sql"`
	Role           string             `json:"role"`
	Routes         []string           `json:"routes"`
	Place          string             `json:"place"`
	Skipped        string             `json:"skipped,omitempty"`
	OwnerFunctions []string           `json:"owner_functions,omitempty"`
	Arguments      []argumentEvidence `json:"arguments,omitempty"`
	CallReads      []readEvidence     `json:"reads_of_the_call,omitempty"`
	OwnerPlans     []planEvidence     `json:"owner_plans,omitempty"`
	RequestPlans   []planEvidence     `json:"request_plans,omitempty"`
}

type readEvidence struct {
	Table        string `json:"table"`
	OneRow       string `json:"one_row_by_schema,omitempty"`
	WholeScans   int64  `json:"whole_scans"`
	IndexScans   int64  `json:"index_scans"`
	IndexEntries int64  `json:"index_entries"`
	MostInAScan  int64  `json:"most_entries_in_one_scan"`
	Inserted     int64  `json:"rows_inserted"`
}

type argumentEvidence struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type planEvidence struct {
	Bitmaps string          `json:"enable_bitmapscan"`
	Plan    json.RawMessage `json:"plan"`
}

type faultEvidence struct {
	Text       string   `json:"text"`
	Table      string   `json:"table,omitempty"`
	Function   string   `json:"function,omitempty"`
	Without    []string `json:"without,omitempty"`
	Whole      bool     `json:"whole,omitempty"`
	Check      bool     `json:"check,omitempty"`
	Closed     bool     `json:"closed,omitempty"`
	Refused    string   `json:"refused,omitempty"`
	Bitmaps    []string `json:"bitmap_scans,omitempty"`
	Statements []int    `json:"statements"`
}

type deferredFunctionEvidence struct {
	Function   string `json:"function"`
	Table      string `json:"table,omitempty"`
	Reason     string `json:"reason"`
	Statements []int  `json:"statements"`
}

func evidenceOf(statements []requestStatement, answers []statementAnswer, catalog checkCatalog, found faultList, deferred deferredList) *indexEvidence {
	evidence := &indexEvidence{}
	position := map[string]int{}
	for index, statement := range statements {
		position[statement.sql] = index
		answer := answers[index]
		kept := statementEvidence{
			SQL: statement.sql, Role: store.RequestRole, Routes: slices.Sorted(slices.Values(statement.routes)), Place: statement.place,
			Skipped: answer.owner.skipped, OwnerPlans: plansOf(answer.owner), RequestPlans: plansOf(answer.request),
		}
		for _, function := range answer.called {
			kept.OwnerFunctions = append(kept.OwnerFunctions, catalog.bodies[function].Name)
		}
		if len(answer.called) > 0 {
			kept.Arguments = argumentsOf(statement.args)
		}
		for _, table := range slices.Sorted(maps.Keys(answer.call.reads)) {
			if read := answer.call.reads[table]; read != (tableReads{}) {
				kept.CallReads = append(kept.CallReads, readEvidence{
					Table: table, OneRow: catalog.protected[table].oneRow, WholeScans: read.wholeScans, IndexScans: read.indexScans,
					IndexEntries: read.found, MostInAScan: read.widest, Inserted: read.inserted,
				})
			}
		}
		evidence.Statements = append(evidence.Statements, kept)
	}
	for _, key := range slices.Sorted(maps.Keys(found)) {
		held := found[key]
		counted := held.IndexFault
		counted.Statements = len(held.sent)
		fault := faultEvidence{
			Text: counted.String(), Table: held.Table, Function: held.Function, Without: held.Without,
			Whole: held.Whole, Check: held.Check, Closed: held.Closed, Bitmaps: held.Bitmaps,
		}
		if held.Refused != nil {
			fault.Refused = held.Refused.Error()
		}
		for sql := range held.sent {
			fault.Statements = append(fault.Statements, position[sql])
		}
		slices.Sort(fault.Statements)
		evidence.Faults = append(evidence.Faults, fault)
	}
	for _, key := range slices.Sorted(maps.Keys(deferred)) {
		held := deferred[key]
		entry := deferredFunctionEvidence{
			Function: held.function,
			Table:    held.table,
			Reason:   held.reason,
		}
		for sql := range held.sent {
			entry.Statements = append(entry.Statements, position[sql])
		}
		slices.Sort(entry.Statements)
		evidence.DeferredToCatalogue = append(evidence.DeferredToCatalogue, entry)
	}
	return evidence
}

func plansOf(searches statementSearches) []planEvidence {
	var plans []planEvidence
	for mode, plan := range searches.plans {
		if plan != nil {
			plans = append(plans, planEvidence{Bitmaps: bitmapScans[mode], Plan: plan})
		}
	}
	return plans
}

func argumentsOf(args []any) []argumentEvidence {
	var arguments []argumentEvidence
	for _, arg := range args {
		arguments = append(arguments, argumentEvidence{Type: fmt.Sprintf("%T", arg), Value: arg})
	}
	return arguments
}

func (e *indexEvidence) describe(asked askedStatements) {
	e.Calibration = calibrationEvidence{Mode: calibrationMode, Proved: asked.proved, NotApplicable: asked.notApplicable}
	e.Closed, e.Settings = asked.catalog.closed, asked.settings
	e.Rows, e.OneRow = map[string]int64{}, map[string]string{}
	for table, rows := range asked.catalog.protected {
		e.Rows[table] = rows.held
		if rows.oneRow != "" {
			e.OneRow[table] = rows.oneRow
		}
	}
}

func evidenceSettings(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	read, err := collected[struct{ Name, Setting string }](ctx, tx, `
		select name, setting from pg_settings
		where (category like 'Query Tuning%' or name in ('search_path', 'server_version', 'session_replication_role', 'work_mem'))
			and name <> 'enable_bitmapscan'`)
	if err != nil {
		return nil, fmt.Errorf("read the settings for the evidence: %w", err)
	}
	settings := map[string]string{}
	for _, setting := range read {
		settings[setting.Name] = setting.Setting
	}
	return settings, nil
}

var evidenceRun = sync.OnceValues(func() (string, error) {
	if err := os.MkdirAll(evidenceDirectory(), 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(evidenceDirectory(), fmt.Sprintf("%s-%d-*", filepath.Base(os.Args[0]), os.Getpid()))
})

var evidenceFiles atomic.Int64

func keepEvidence(judged string, report indexReport, failed error) error {
	if evidenceDirectory() == "" {
		return nil
	}
	directory, err := evidenceRun()
	if err != nil {
		return fmt.Errorf("make the directory of the evidence that %s asks for: %w", evidenceVariable, err)
	}
	evidence := report.evidence
	if evidence == nil {
		evidence = &indexEvidence{}
	}
	evidence.Judged = judged
	if failed != nil {
		evidence.Error = failed.Error()
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(evidence); err != nil {
		return fmt.Errorf("encode the evidence that %s asks for: %w", evidenceVariable, err)
	}
	name := "process.json"
	if judged != processEnd {
		name = fmt.Sprintf("test-%d.json", evidenceFiles.Add(1))
	}
	if err := os.WriteFile(filepath.Join(directory, name), text.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write the evidence that %s asks for: %w", evidenceVariable, err)
	}
	return nil
}
