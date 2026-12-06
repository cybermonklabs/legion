package legionfacts

// This file holds main's pass under test (dispatch://INFRA-7766, the plan's "Main's statements and
// main's pass under test"). testdata/main-6fe28d84-pass.json is what main's own code, commit
// 6fe28d84 of cybermonklabs/legion, wrote over legiontest.SeedOneTree's history and
// legiontest.WriteOneTreeCases' cases: every issue_facts and issue_filings row after its whole read
// and after its narrow pass (passes, which TestAPassWritesMainsFactsAndFilings compares). It was
// recorded in a copy of that commit, not in a workspace, into which only an earlier text of this
// file, legion/legiontest/legiontest.go and four statements of main's own text were copied, so no
// production file of 6fe28d84 changed; two recordings wrote the same bytes. That earlier text also
// recorded the statements of main's narrow pass (statements), which a test since removed compared.
// The file keeps them as that test last held them, two of them rewritten from 6fe28d84's text by
// later changes (legionProjects' read in #7062, dispatch://INFRA-7788, and processes.Live's in
// dispatch://INFRA-7808), and no test reads them now.
//
// With LEGIONFACTS_RECORD_MAIN_PASS=1 (recordMainPass), TestAPassWritesMainsFactsAndFilings writes
// passes over what mainPassFile holds and keeps its statements (recordMainPassPart). A copy of
// 6fe28d84 holds no mainPassFile, and a recording there without one writes no statements.

import (
	"bytes"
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

// recordMainPass is the variable that, set to 1, makes TestAPassWritesMainsFactsAndFilings write
// its part of mainPassFile rather than compare with it. It is set only in the copy of main's
// commit the header names.
const recordMainPass = "LEGIONFACTS_RECORD_MAIN_PASS"

// mainPassCommit is the commit of cybermonklabs/legion whose pass mainPassFile holds.
const mainPassCommit = "6fe28d84"

// mainPassFile is main's pass, recorded as the header says (mainPass).
var mainPassFile = filepath.Join("testdata", "main-6fe28d84-pass.json")

// oneTreeNow is the moment SeedOneTree's history ends and the whole read runs at. The narrow pass
// runs narrowAfter on, after an event a minute before it. One clock and one build (testBuild) for
// every run, so a recording and a comparison compute each row at the same moments.
var oneTreeNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

const narrowAfter = 2 * time.Minute

// The trees of SeedOneTree's history in its order (Fixture.Roots), and the place of each issue of
// a tree after its root, in the order Seed writes them: root, implemented, reviewed, open, instant
// and untouched child. The first four trees are the ones the sampler saw, the next three it never
// saw, then Spec.PlannedTree's and Spec.CheckedTree's.
const (
	firstTree        = 0
	secondUnseenTree = 5
	thirdUnseenTree  = 6
	plannedTree      = 7

	reviewedChild  = 2
	openChild      = 3
	untouchedChild = 5
)

// treeIssue is the issue at place of the tree at index of SeedOneTree's history.
func treeIssue(fixture legiontest.Fixture, tree, place int) string {
	return fixture.Keys[slices.Index(fixture.Keys, fixture.Roots[tree])+place]
}

// mainPass is mainPassFile: the commit it was recorded at, every issue_facts and issue_filings row
// after each pass (TestAPassWritesMainsFactsAndFilings), and the statements of main's narrow pass
// that an earlier text of this file recorded, which no test reads (the header says more).
type mainPass struct {
	Commit     string       `json:"commit"`
	Passes     []passTables `json:"passes"`
	Statements []string     `json:"statements"`
}

// passTables is every row of issue_facts and of issue_filings after one pass, each with every
// column as jsonb renders it (to_jsonb), in key order.
type passTables struct {
	Pass    string            `json:"pass"`
	Facts   []json.RawMessage `json:"issue_facts"`
	Filings []json.RawMessage `json:"issue_filings"`
}

// newOneTree is a loop over SeedOneTree's history with WriteOneTreeCases' cases, on a database of
// its own, whose first pass runs at oneTreeNow. It fails the test unless the history is one tree of
// at least 54 issues, as the tree walk the scope of a pass climbs reads it (metrics.TreeLinks).
func newOneTree(t *testing.T) (*consumer, legiontest.OneTreeCases) {
	t.Helper()
	database := storetest.Open(t)
	fixture := legiontest.SeedOneTree(t, database.Pool, oneTreeNow)
	cases := legiontest.WriteOneTreeCases(t, database.Pool, fixture)
	above, err := metrics.TreeLinks(t.Context(), database.Pool, fixture.Project)
	if err != nil {
		t.Fatalf("read the tree links of %s: %v", fixture.Project, err)
	}
	root, inTree := fixture.Roots[0], 0
	for _, key := range fixture.Keys {
		top := key
		for range fixture.Keys {
			next := above[top]
			if next == "" {
				break
			}
			top = next
		}
		if top == root {
			inTree++
		}
	}
	if inTree < 54 {
		t.Fatalf("%d issues of %s stand in the tree of %s, want SeedOneTree's one tree of at least 54", inTree, fixture.Project, root)
	}
	t.Logf("%s's history: %d issues, %d of them in the one tree of %s", fixture.Project, len(fixture.Keys), inTree, root)
	return startConsumer(history{database: database, fixture: fixture, now: oneTreeNow}, testBuild, oneTreeNow), cases
}

// narrowPass moves the loop's clock narrowAfter on, writes an event of the implementer of the
// cases' Child a minute before it, and runs a pass on it. It fails the test unless the pass changed
// Child's row and read the project narrowly: a whole read moves the project's record to its own
// moment (markComputedWhole), so the record still names the moment of the read before it.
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

// computedAt is the moment of the project's record of its last whole read.
func (c *consumer) computedAt(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := c.database.Pool.QueryRow(t.Context(), `select computed_at from issue_facts_computed where project_key = $1`,
		c.fixture.Project).Scan(&at); err != nil {
		t.Fatalf("read the record of %s's whole read: %v", c.fixture.Project, err)
	}
	return at
}

// tablesAfter reads every row of issue_facts and of issue_filings after the pass named pass, each
// with every column as jsonb renders it, in key order under the C collation, in a transaction
// whose time zone is UTC, so a row reads the same whatever the server's collation and zone.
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

// onePasses runs the consumer's own pass twice on SeedOneTree's history with WriteOneTreeCases'
// cases, after change, where one is given, has changed the database: first the whole read, as the
// first pass of a build reads a project (computeProjectWork's ComputeProject), then the narrow
// pass after an event on the cases' Child (narrowPass, computeKeys). It answers every row of
// issue_facts and of issue_filings after each, and fails the test where the whole read changed no
// row.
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

// TestAPassWritesMainsFactsAndFilings (R2, ca-same): on SeedOneTree's history with
// WriteOneTreeCases' cases, the consumer's own pass, at one clock and one build, writes main's
// rows: after the whole read, and after the narrow pass that an event on a child drives, every
// column of every issue_facts row and of every issue_filings row equals what main's pass wrote at
// 6fe28d84 (mainPassFile). No column is left out: updated_at, the one column a write stamps, takes
// the pass's own clock (Row.UpdatedAt) and not the database's, and no other column holds a clock.
// A pass that computes nothing fails it (onePasses, narrowPass).
//
// Its controls each change one row before the passes, on a database of its own, that one of the
// four rewritten reads answers and that a fact holds, and each must make the comparison fail:
//
//   - (a) the delete of the pair of issue_sessions that is the only phase work of an open child
//     (its implementer's session);
//   - (b) the delete of a status mark between two marks (an open child's move to `backlog` between
//     its move to `todo` and its move back to `in_progress`);
//   - (c) the delete of an ask turn's end (a person's answer to a reviewer's ask);
//   - (d) an event of a Legion role's session on an issue with no phase work (the tester's, on a
//     follow-up a person filed), whose pair makes it phase work.
//
// The controls run only when the test compares. Control (a) deletes a row of issue_sessions, which
// main's schema does not hold, so it fails with that error until this change's table exists.
func TestAPassWritesMainsFactsAndFilings(t *testing.T) {
	got := onePasses(t, nil)
	for _, tables := range got {
		if len(tables.Facts) == 0 || len(tables.Filings) == 0 {
			t.Fatalf("after the %s pass the tables hold %d facts rows and %d filings, so the pass wrote nothing to compare",
				tables.Pass, len(tables.Facts), len(tables.Filings))
		}
		t.Logf("after the %s pass: %d issue_facts rows, %d issue_filings rows", tables.Pass, len(tables.Facts), len(tables.Filings))
	}
	if os.Getenv(recordMainPass) == "1" {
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
			difference := passesDifference(onePasses(t, control.change), want)
			if difference == "" {
				t.Fatalf("after the control's change the passes still write main's rows, so the comparison cannot see that change")
			}
			t.Logf("the control's change makes the comparison fail:\n%s", difference)
		})
	}
}

// requireOneRow runs one statement of a control's change and fails the test unless it changed one
// row, so a control that found nothing to change is never taken for one that changed it.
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

// passesDifference is how the rows after got's passes differ from want's, "" where they do not:
// a missing or an extra pass, and each pass's missing, extra and changed rows (rowsDifference).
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

// rowsDifference is how the rows got and want differ, each row known by its project and issue: a
// row one holds and the other does not, and each column of a row both hold where the two differ.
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

// readMainPass is mainPassFile, which the test fails without.
func readMainPass(t *testing.T) mainPass {
	t.Helper()
	raw, err := os.ReadFile(mainPassFile)
	if err != nil {
		t.Fatalf("read main's pass (record it as this file's header says): %v", err)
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

// recordMainPassPart writes TestAPassWritesMainsFactsAndFilings's part of mainPassFile, set, over
// what the file already holds, so a recording keeps the statements the file holds, and writes none
// where there is no file.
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

// encodeMainPass is pass as mainPassFile holds it: indented, with each row and each statement on a
// line of its own and nothing escaped for HTML, so a change of one row is a change of one line.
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
	out.WriteString(",\n  \"statements\": ")
	statements := make([]any, len(pass.Statements))
	for index, statement := range pass.Statements {
		statements[index] = statement
	}
	if err := list("  ", statements); err != nil {
		return nil, err
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}
