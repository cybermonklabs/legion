package legionfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const recordMainPass = "LEGIONFACTS_RECORD_MAIN_PASS"

const mainPassCommit = "6fe28d84"

var mainPassFile = filepath.Join("testdata", "main-6fe28d84-pass.json")

var oneTreeNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

const narrowAfter = 2 * time.Minute

const (
	firstTree        = 0
	secondUnseenTree = 5
	thirdUnseenTree  = 6
	plannedTree      = 7

	reviewedChild  = 2
	openChild      = 3
	untouchedChild = 5
)

func treeIssue(fixture legiontest.Fixture, tree, place int) string {
	return fixture.Keys[slices.Index(fixture.Keys, fixture.Roots[tree])+place]
}

type mainPass struct {
	Commit string       `json:"commit"`
	Passes []passTables `json:"passes"`
}

type passTables struct {
	Pass    string            `json:"pass"`
	Facts   []json.RawMessage `json:"issue_facts"`
	Filings []json.RawMessage `json:"issue_filings"`
}

func newOneTree(t *testing.T) (*consumer, legiontest.OneTreeCases) {
	t.Helper()
	return newOneTreeAs(t, testBuild)
}

func newOneTreeAs(t *testing.T, build string) (*consumer, legiontest.OneTreeCases) {
	t.Helper()
	database := storetest.Open(t)
	fixture := legiontest.SeedOneTree(t, database.Pool, oneTreeNow)
	cases := legiontest.WriteOneTreeCases(t, database.Pool, fixture)
	whole, err := metrics.ReadProject(t.Context(), database.Pool, fixture.Project, oneTreeNow)
	if err != nil {
		t.Fatalf("read %s whole: %v", fixture.Project, err)
	}
	root, inTree := fixture.Roots[0], 0
	for _, key := range fixture.Keys {
		if whole.TreeRoot(key) == root {
			inTree++
		}
	}
	if inTree < 54 {
		t.Fatalf("%d issues of %s stand in the tree of %s, want SeedOneTree's one tree of at least 54", inTree, fixture.Project, root)
	}
	t.Logf("%s's history: %d issues, %d of them in the one tree of %s", fixture.Project, len(fixture.Keys), inTree, root)
	return startConsumer(history{database: database, fixture: fixture, now: oneTreeNow}, build, oneTreeNow), cases
}

func narrowPass(t *testing.T, run *consumer, cases legiontest.OneTreeCases) {
	t.Helper()
	computed := run.computedAt(t)
	run.at = run.at.Add(narrowAfter)
	run.writeEvent(t, cases.Child, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	if changed := run.pass(t); !slices.Contains(changed, cases.Child) {
		t.Fatalf("the pass after an event on %s changed %v, which does not hold it, so it computed nothing to compare", cases.Child, changed)
	}
	if after := run.computedAt(t); !after.Equal(computed) {
		t.Fatalf("the pass after an event on %s read %s whole (its record moved from %s to %s), so it is no narrow pass",
			cases.Child, run.fixture.Project, computed.UTC(), after.UTC())
	}
}

func (c *consumer) computedAt(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := c.database.Pool.QueryRow(t.Context(), `select computed_at from issue_facts_computed where project_key = $1`,
		c.fixture.Project).Scan(&at); err != nil {
		t.Fatalf("read the record of %s's whole read: %v", c.fixture.Project, err)
	}
	return at
}

func (c *consumer) tablesAfter(t *testing.T, pass string) passTables {
	t.Helper()
	ctx := t.Context()
	tables := passTables{Pass: pass}
	read := func(tx pgx.Tx, statement string) ([]json.RawMessage, error) {
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found := []json.RawMessage{}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				return nil, err
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, []byte(row)); err != nil {
				return nil, err
			}
			found = append(found, compact.Bytes())
		}
		return found, rows.Err()
	}
	if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local time zone 'UTC'`); err != nil {
			return err
		}
		var err error
		if tables.Facts, err = read(tx, `select to_jsonb(f)::text from issue_facts f order by f.project_key collate "C", f.issue_key collate "C"`); err != nil {
			return fmt.Errorf("read issue_facts: %w", err)
		}
		if tables.Filings, err = read(tx, `select to_jsonb(f)::text from issue_filings f order by f.issue_key collate "C"`); err != nil {
			return fmt.Errorf("read issue_filings: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the rows after the %s pass: %v", pass, err)
	}
	return tables
}

func onePasses(t *testing.T, change func(t *testing.T, run *consumer)) []passTables {
	t.Helper()
	run, cases := newOneTree(t)
	if change != nil {
		change(t, run)
	}
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row, so it computed nothing to compare", run.fixture.Project)
	}
	whole := run.tablesAfter(t, "whole")
	narrowPass(t, run, cases)
	return []passTables{whole, run.tablesAfter(t, "narrow")}
}

func TestAPassWritesMainsFactsAndFilings(t *testing.T) {
	record := os.Getenv(recordMainPass) == "1"
	if !record {
		t.Parallel()
	}
	got := onePasses(t, nil)
	for _, tables := range got {
		if len(tables.Facts) == 0 || len(tables.Filings) == 0 {
			t.Fatalf("after the %s pass the tables hold %d facts rows and %d filings, so the pass wrote nothing to compare",
				tables.Pass, len(tables.Facts), len(tables.Filings))
		}
		t.Logf("after the %s pass: %d issue_facts rows, %d issue_filings rows", tables.Pass, len(tables.Facts), len(tables.Filings))
	}
	if record {
		recordMainPassPart(t, func(pass *mainPass) { pass.Passes = got })
		return
	}
	want := readMainPass(t).Passes
	if difference := passesDifference(got, want); difference != "" {
		t.Errorf("this head's passes write rows main's passes did not write (%s):\n%s", mainPassFile, difference)
	}

	for _, control := range []struct {
		name   string
		change func(t *testing.T, run *consumer)
	}{
		{"(a) a pair that is an issue's only phase work", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, secondUnseenTree, openChild)
			requireOneRow(t, run, "delete the pair of "+issue+"'s implementer",
				`delete from issue_sessions where issue_key = $1 and session_id = ($2::jsonb)->>'id'`,
				issue, legiontest.SessionActor("implementer", issue))
		}},
		{"(b) a status mark between two marks", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, plannedTree, openChild)
			requireOneRow(t, run, "delete "+issue+"'s move to backlog",
				`delete from events where issue_key = $1 and type = 'issue.updated' and payload->>'status' = 'backlog'`, issue)
		}},
		{"(c) an ask turn", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, thirdUnseenTree, reviewedChild)
			requireOneRow(t, run, "delete the answer to "+issue+"'s ask",
				`delete from events where issue_key = $1 and type = 'ask.answered'`, issue)
		}},
		{"(d) a pair of a Legion role of an issue with no phase work", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, firstTree, untouchedChild)
			if !slices.Contains(run.fixture.NoPhaseWork, issue) {
				t.Fatalf("%s carries phase work, and this control needs an issue with none", issue)
			}
			run.writeEvent(t, issue, "tester", "comment.created", `{}`, oneTreeNow.Add(-5*time.Hour))
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			difference := passesDifference(onePasses(t, control.change), want)
			if difference == "" {
				t.Fatalf("after the control's change the passes still write main's rows, so the comparison cannot see that change")
			}
			t.Logf("the control's change makes the comparison fail:\n%s", difference)
		})
	}
}

func requireOneRow(t *testing.T, run *consumer, what, statement string, args ...any) {
	t.Helper()
	tag, err := run.database.Pool.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("%s: changed %d rows, want 1", what, tag.RowsAffected())
	}
}

type passStatementCounter struct {
	storetest.StatementCounter
}

func (c *passStatementCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *passStatementCounter) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchQueryData) {
	c.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{})
}

func (c *passStatementCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAPassKeepsMainsOtherStatements(t *testing.T) {
	t.Parallel()
	run, cases := newOneTree(t)
	run.pass(t)
	counter := &passStatementCounter{}
	run.deps.Pool = storetest.Traced(t, run.database.Pool, counter, nil)
	narrowPass(t, run, cases)
	const wantStatements int64 = 49
	if sent := counter.Count(); sent != wantStatements {
		t.Errorf("the narrow pass sent %d statements, want %d", sent, wantStatements)
	}
}

func passesDifference(got, want []passTables) string {
	var lines []string
	if len(got) != len(want) {
		lines = append(lines, fmt.Sprintf("%d passes, main's file holds %d", len(got), len(want)))
	}
	for index := range min(len(got), len(want)) {
		if got[index].Pass != want[index].Pass {
			lines = append(lines, fmt.Sprintf("pass %d is the %s pass, main's file's is the %s pass", index, got[index].Pass, want[index].Pass))
			continue
		}
		lines = append(lines, rowsDifference(got[index].Pass+" pass, issue_facts", got[index].Facts, want[index].Facts)...)
		lines = append(lines, rowsDifference(got[index].Pass+" pass, issue_filings", got[index].Filings, want[index].Filings)...)
	}
	return strings.Join(lines, "\n")
}

func rowsDifference(what string, got, want []json.RawMessage) []string {
	byKey := func(rows []json.RawMessage) (map[string]map[string]json.RawMessage, []string, error) {
		keyed := map[string]map[string]json.RawMessage{}
		var order []string
		for _, row := range rows {
			var columns map[string]json.RawMessage
			if err := json.Unmarshal(row, &columns); err != nil {
				return nil, nil, fmt.Errorf("%s: a row that is no JSON object: %s", what, row)
			}
			var project, issue string
			_ = json.Unmarshal(columns["project_key"], &project)
			_ = json.Unmarshal(columns["issue_key"], &issue)
			key := project + "/" + issue
			keyed[key] = columns
			order = append(order, key)
		}
		return keyed, order, nil
	}
	gotRows, gotOrder, err := byKey(got)
	if err != nil {
		return []string{err.Error()}
	}
	wantRows, wantOrder, err := byKey(want)
	if err != nil {
		return []string{err.Error()}
	}
	var lines []string
	for _, key := range wantOrder {
		if _, held := gotRows[key]; !held {
			lines = append(lines, fmt.Sprintf("%s: no row of %s, which main wrote", what, key))
		}
	}
	for _, key := range gotOrder {
		columns, held := wantRows[key]
		if !held {
			lines = append(lines, fmt.Sprintf("%s: a row of %s, which main did not write", what, key))
			continue
		}
		for _, column := range slices.Sorted(maps.Keys(columns)) {
			if value, held := gotRows[key][column]; !held || !bytes.Equal(value, columns[column]) {
				lines = append(lines, fmt.Sprintf("%s: %s's %s is %s, main's is %s", what, key, column, value, columns[column]))
			}
		}
		for column, value := range gotRows[key] {
			if _, held := columns[column]; !held {
				lines = append(lines, fmt.Sprintf("%s: %s has the column %s (%s), which main's row lacks", what, key, column, value))
			}
		}
	}
	if len(lines) == 0 && !slices.Equal(gotOrder, wantOrder) {
		lines = append(lines, fmt.Sprintf("%s: the rows come in the order %v, main's in %v", what, gotOrder, wantOrder))
	}
	return lines
}

func readMainPass(t *testing.T) mainPass {
	t.Helper()
	raw, err := os.ReadFile(mainPassFile)
	if err != nil {
		t.Fatalf("read main's pass: %v", err)
	}
	var pass mainPass
	if err := json.Unmarshal(raw, &pass); err != nil {
		t.Fatalf("decode %s: %v", mainPassFile, err)
	}
	if pass.Commit != mainPassCommit {
		t.Fatalf("%s was recorded at %q, want %s", mainPassFile, pass.Commit, mainPassCommit)
	}
	return pass
}

func recordMainPassPart(t *testing.T, set func(pass *mainPass)) {
	t.Helper()
	var pass mainPass
	raw, err := os.ReadFile(mainPassFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		t.Fatalf("read %s: %v", mainPassFile, err)
	default:
		if err := json.Unmarshal(raw, &pass); err != nil {
			t.Fatalf("decode %s: %v", mainPassFile, err)
		}
	}
	set(&pass)
	pass.Commit = mainPassCommit
	encoded, err := encodeMainPass(pass)
	if err != nil {
		t.Fatalf("encode %s: %v", mainPassFile, err)
	}
	if err := os.MkdirAll(filepath.Dir(mainPassFile), 0o755); err != nil {
		t.Fatalf("make %s: %v", filepath.Dir(mainPassFile), err)
	}
	if err := os.WriteFile(mainPassFile, encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", mainPassFile, err)
	}
	t.Logf("recorded %s at %s", mainPassFile, mainPassCommit)
}

func encodeMainPass(pass mainPass) ([]byte, error) {
	var out bytes.Buffer
	value := func(v any) error {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(v); err != nil {
			return err
		}
		out.Write(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
		return nil
	}
	list := func(indent string, items []any) error {
		if len(items) == 0 {
			out.WriteString("[]")
			return nil
		}
		out.WriteString("[\n")
		for index, item := range items {
			out.WriteString(indent + "  ")
			if err := value(item); err != nil {
				return err
			}
			if index < len(items)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString(indent + "]")
		return nil
	}
	rows := func(raw []json.RawMessage) []any {
		items := make([]any, len(raw))
		for index, row := range raw {
			items[index] = row
		}
		return items
	}
	out.WriteString("{\n  \"commit\": ")
	if err := value(pass.Commit); err != nil {
		return nil, err
	}
	out.WriteString(",\n  \"passes\": ")
	if len(pass.Passes) == 0 {
		out.WriteString("[]")
	} else {
		out.WriteString("[\n")
		for index, tables := range pass.Passes {
			out.WriteString("    {\n      \"pass\": ")
			if err := value(tables.Pass); err != nil {
				return nil, err
			}
			out.WriteString(",\n      \"issue_facts\": ")
			if err := list("      ", rows(tables.Facts)); err != nil {
				return nil, err
			}
			out.WriteString(",\n      \"issue_filings\": ")
			if err := list("      ", rows(tables.Filings)); err != nil {
				return nil, err
			}
			out.WriteString("\n    }")
			if index < len(pass.Passes)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString("  ]")
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}
