package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The benchmark extracts SQL from the pinned Route D checkout and does not
// read testdata. This test checks the parser against that revision's dueNeeds
// declaration even when the candidate no longer has the old query.

func cieventsFile(file string) string {
	return filepath.Join("..", "..", "..", "internal", "dispatch", "cievents", file)
}

func TestTheStepsQueryIsReadFromDueNeeds(t *testing.T) {
	query, err := stepQuery(filepath.Join("testdata", "route-d-6530bfbe-repair.go"))
	if err != nil {
		t.Fatalf("read the step's query: %v", err)
	}
	if !strings.HasPrefix(query, stepQueryPrefix) {
		t.Errorf("the step's query begins %.60q, want the prefix pg_stat_statements is matched by, %q", query, stepQueryPrefix)
	}
	at := time.Unix(0, 0).UTC()
	args := stepArgs(query, at, at)
	if len(args) != 7 || args[6] != at.Add(-12*time.Hour) || !strings.Contains(query, "ci_receipt_uncovered") {
		t.Errorf("the Route D query no longer carries its receipt arbitration and seventh cutoff bind: %v", args)
	}
}

// The step's query takes the copies' expiry cutoff as $7 where its source has one (route D's
// receipts), so the run's EXPLAIN and backlog readings give it one; a query of six binds gets six.
func TestTheStepsArgumentsFollowItsBinds(t *testing.T) {
	at := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	six := stepArgs(`select 1 where $1::bigint > 0 and $6::bigint > 0`, at, at)
	if len(six) != 6 {
		t.Errorf("a query of six binds gets %d arguments, want 6", len(six))
	}
	seven := stepArgs(`select 1 where $1::bigint > 0 and $7::timestamptz < $4`, at, at)
	if len(seven) != 7 {
		t.Fatalf("a query of seven binds gets %d arguments, want 7", len(seven))
	}
	if got, want := seven[6], at.Add(-12*time.Hour); got != want {
		t.Errorf("the seventh argument is %v, want the cutoff less the copies' 12 hours, %v", got, want)
	}
}

func TestTheGaveUpGapsQueryIsReadFromReadGaveUp(t *testing.T) {
	query, err := gaveUpQuery(cieventsFile("record.go"))
	if err != nil {
		t.Fatalf("read the gave-up gap's query: %v", err)
	}
	for _, want := range []string{"ci_repair_needs", "gave_up_at"} {
		if !strings.Contains(query, want) {
			t.Errorf("the gave-up gap's query %.80q does not name %q", query, want)
		}
	}
}

func TestAQueryOfANameTheSourceDoesNotHoldIsAnError(t *testing.T) {
	if _, err := queryIn(cieventsFile("record.go"), "noSuchFunction", "ci_repair_needs"); err == nil {
		t.Error("a function the source does not hold read as a query")
	}
}

// A Query call names its SQL as a string literal or as a constant of the same file, as
// record.go's readGaveUp does with headGaveUp. The reader follows both. A constant the file does
// not hold is an error, never an empty query read as one.
func TestAQueryNamedByAConstantOfTheSameFileIsRead(t *testing.T) {
	dir := t.TempDir()
	source := `package p

const held = ` + "`select 1 from ci_repair_needs where gave_up_at <= now()`" + `

func byConstant(q Q) { q.Query(ctx, held, repo) }

func byLiteral(q Q) { q.Query(ctx, ` + "`select 2 from ci_repair_needs`" + `, repo) }

func byMissingConstant(q Q) { q.Query(ctx, absent, repo) }
`
	path := filepath.Join(dir, "source.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ fn, want string }{
		{"byConstant", "select 1 from ci_repair_needs where gave_up_at <= now()"},
		{"byLiteral", "select 2 from ci_repair_needs"},
	} {
		query, err := queryIn(path, c.fn, "ci_repair_needs")
		if err != nil || query != c.want {
			t.Errorf("%s's query is %q (%v), want %q", c.fn, query, err, c.want)
		}
	}
	if query, err := queryIn(path, "byMissingConstant", "ci_repair_needs"); err == nil {
		t.Errorf("a Query call naming a constant the file does not hold read as %q, want an error", query)
	}
}

// sim query prints the SQL a function of the source runs (its first Query call's literal or
// constant) or a named constant's, so a preflight EXPLAINs the code's own query by name, never a
// copy: route D's expiredReceiptNeeds passes its constant dueReceiptDebts to a helper, not to Query.
// A name the source does not hold is an error.
func TestTheQueryCommandPrintsAFunctionsOrAConstantsSQL(t *testing.T) {
	dir := t.TempDir()
	source := `package p

const debts = ` + "`select 3 from ci_receipt_debts limit $2`" + `

func byLiteral(q Q) { q.Query(ctx, ` + "`select 2 from ci_repair_needs`" + `, repo) }
`
	path := filepath.Join(dir, "source.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-source", path, "-func", "byLiteral"}, "select 2 from ci_repair_needs\n"},
		{[]string{"-source", path, "-const", "debts"}, "select 3 from ci_receipt_debts limit $2\n"},
	} {
		var out strings.Builder
		if err := queryCmd(c.args, &out); err != nil || out.String() != c.want {
			t.Errorf("query %v printed %q (%v), want %q", c.args, out.String(), err, c.want)
		}
	}
	for _, args := range [][]string{{"-source", path, "-const", "absent"}, {"-source", path, "-func", "absent"}, {"-source", path}} {
		if err := queryCmd(args, &strings.Builder{}); err == nil {
			t.Errorf("query %v printed no error", args)
		}
	}
}
